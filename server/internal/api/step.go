package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/cli/pkg/viewer"
	"github.com/23Step/23step/server/internal/preview"
	"github.com/23Step/23step/server/internal/tenant"
)

func sheetViews(base, shareID string, frames []contract.StepFrame, commands []contract.CommandEntry, events []contract.TraceEvent) []contract.StepSheet {
	if shareID == "" {
		return nil
	}
	entries := make([]preview.TimelineEntry, 0, len(frames)+len(commands)+len(events))
	for _, f := range frames {
		mark := ""
		if f.Trigger == contract.TriggerKey {
			if f.Element != nil {
				mark = "focus"
			} else {
				mark = "pointer"
			}
		}
		entries = append(entries, preview.TimelineEntry{
			Kind: "frame", Branch: f.Branch, Seq: f.Seq, Ts: f.Ts,
			Trigger: f.Trigger, X: f.X, Y: f.Y, Mark: mark,
		})
	}
	for _, c := range commands {
		dur := int64(0)
		if c.DurationMS != nil {
			dur = int64(*c.DurationMS)
		}
		entries = append(entries, preview.TimelineEntry{
			Kind: "command", Branch: c.Branch, Seq: c.Seq, Ts: c.StartedAt,
			Command: c.Command, Cwd: c.Cwd, Shell: c.Shell, ExitCode: c.ExitCode,
			DurationMS: dur, Note: c.Note, Redacted: c.Redacted, Truncated: c.Truncated,
		})
	}
	for _, ev := range events {
		entries = append(entries, preview.TimelineEntry{
			Kind: ev.Kind, ID: ev.ID, Ts: ev.Ts, DurationMS: ev.DurationMS,
			ToolName: ev.ToolName, Harness: ev.Harness, Model: ev.Model, Status: ev.Status,
			Text: ev.Text, Args: ev.Args, Result: ev.Result,
			InputTokens: ev.InputTokens, OutputTokens: ev.OutputTokens,
			CacheReadTokens: ev.CacheReadTokens, TotalTokens: ev.TotalTokens,
			Redacted: ev.Redacted, Truncated: ev.Truncated,
		})
	}
	cells := preview.BuildSheetCells(entries)
	n := preview.SheetCount(len(cells))
	if n == 0 {
		return nil
	}
	out := make([]contract.StepSheet, 0, n)
	for i := 0; i < n; i++ {
		start := i * preview.FramesPerSheet
		end := start + preview.FramesPerSheet
		if end > len(cells) {
			end = len(cells)
		}
		slice := cells[start:end]
		seqs := make([]int, 0, len(slice))
		kinds := make([]string, 0, len(slice))
		labels := make([]string, 0, len(slice))
		tIdx := make([]int, 0, len(slice))
		for _, c := range slice {
			seqs = append(seqs, c.Seq)
			kinds = append(kinds, c.Kind)
			labels = append(labels, c.Title)
			tIdx = append(tIdx, c.TimelineIndex)
		}
		out = append(out, contract.StepSheet{
			N: i + 1, Seqs: seqs, Kinds: kinds, Labels: labels, TimelineIndexes: tIdx,
			URL:    base + "/s/" + shareID + "/sheets/" + strconv.Itoa(i+1),
			Width:  preview.SheetW,
			Height: preview.SheetH,
		})
	}
	return out
}

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	runID := r.PathValue("id")
	if !contract.ValidRunID(runID) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if !s.ownRun(w, r, runID) {
		return
	}
	if _, err := s.store.GetRun(r.Context(), runID); err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}
	p := s.caller(r)
	share, err := s.ensureShare(r.Context(), runID, p.Email, s.runDefaultVisibility(r.Context(), p, runID))
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.accounts.BindShare(r.Context(), p, runID, share.ShareID, share.Visibility); err != nil {
		s.fail(w, err)
		return
	}
	share = s.effectiveShare(r.Context(), share)
	shareURL := s.stepURL(r, share.ShareID)
	writeJSON(w, http.StatusCreated, contract.ShareResponse{
		ShareID:    share.ShareID,
		RunURL:     shareURL,
		StepURL:    shareURL,
		Visibility: share.Visibility,
		Owner:      share.OwnerEmail,
	})
}

func (s *Server) shareOwner(ctx context.Context, runID, fallback string) string {
	if email := s.storedRunOwner(ctx, runID); email != "" {
		return email
	}
	if email := strings.ToLower(strings.TrimSpace(fallback)); email != "" {
		return email
	}
	return strings.ToLower(strings.TrimSpace(s.ownerEmail))
}

func (s *Server) ensureShare(ctx context.Context, runID, ownerEmail, defaultVis string) (contract.Share, error) {
	var share contract.Share
	if b, err := s.store.GetBytes(ctx, contract.RunShareKey(runID)); err == nil {
		if json.Unmarshal(b, &share) == nil && contract.ValidShareID(share.ShareID) {
			return share, nil
		}
	} else if !errors.Is(err, errNotFound) {
		return share, err
	}
	id, err := contract.NewShareID()
	if err != nil {
		return share, err
	}
	if !contract.ValidVisibility(defaultVis) {
		defaultVis = contract.VisPrivate
	}
	share = contract.Share{
		ShareID:    id,
		RunID:      runID,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		OwnerEmail: s.shareOwner(ctx, runID, ownerEmail),
		Visibility: defaultVis,
	}
	raw, err := json.Marshal(share)
	if err != nil {
		return share, err
	}
	if err := s.store.PutBytes(ctx, contract.ShareKey(id), raw); err != nil {
		return share, err
	}
	if err := s.store.PutBytes(ctx, contract.RunShareKey(runID), raw); err != nil {
		return share, err
	}
	return share, nil
}

func (s *Server) stepPage(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("id")
	format := "html"
	id := raw
	switch {
	case strings.HasSuffix(raw, ".json"):
		format = "json"
		id = strings.TrimSuffix(raw, ".json")
	case strings.HasSuffix(raw, ".md"):
		format = "md"
		id = strings.TrimSuffix(raw, ".md")
	case wantsJSON(r):
		format = "json"
	}
	share, email, canWrite, canManage, ok := s.permitWithAccess(w, r, id, false, format == "html")
	if !ok {
		return
	}
	doc, err := s.stepDocumentResolvedWithOptions(r, share, email, canWrite, canManage, format != "html")
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		if format == "html" {
			s.failPage(w, r, err)
		} else {
			s.fail(w, err)
		}
		return
	}
	switch format {
	case "json":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		var out any = doc
		if r.URL.Query().Get("delta") == "1" {
			pdig := strings.TrimSpace(r.URL.Query().Get("pdig"))
			fc, fcErr := strconv.Atoi(r.URL.Query().Get("fc"))
			cc, ccErr := strconv.Atoi(r.URL.Query().Get("cc"))
			ec, ecErr := strconv.Atoi(r.URL.Query().Get("ec"))
			if pdig != "" && fcErr == nil && ccErr == nil && ecErr == nil {
				if gotPdig, ok := contract.StepPrefixDigest(doc, fc, cc, ec); ok && gotPdig == pdig {
					out = contract.BuildStepDelta(doc, fc, cc, ec)
				}
			}
		}
		body, err := json.Marshal(out)
		if err != nil {
			s.fail(w, err)
			return
		}
		writeEncoded(w, r, 0, append(body, '\n'))
	case "md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, stepMarkdown(doc))
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", s.stepCSP())
		if !strings.EqualFold(strings.TrimSpace(doc.Visibility), contract.VisPublic) || share.CodeStamp {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		compressHTML(w)
		pageTitle, seoHead := buildStepPageSEO(s.base(r), doc)
		uiEmail, _, _, _, uiOK := s.uiSessionParts(r)
		signedIn := strings.TrimSpace(email) != "" || (uiOK && strings.TrimSpace(uiEmail) != "")
		headerClass := ""
		brand := brandHTML
		nav := s.orgSwitcherHTML(r) + s.navSlot(r, "")
		account := s.accountSlot(r, false)
		publicBanner := ""
		if !signedIn {
			headerClass = " public-viewer-topbar"
			brand = publicBrandHTML
			nav = publicNavLinks()
			account = publicAccountCTA(r.URL.RequestURI())
			if strings.EqualFold(strings.TrimSpace(doc.Visibility), contract.VisPublic) {
				demoOrg := s.resolveShareOrg(r.Context(), r, share.RunID)
				demoSessID := effectiveLastLookSessionID(doc.SessionID, doc.RunID)
				publicBanner = publicDemoBannerHTML(
					"Public replay",
					"Record your own AI coding agent runs with visual replay, search, and automated code review — free tier, no card required.",
					true,
				) + s.buildPublicDemoWizardScript(r.Context(), "step", demoOrg, demoSessID, "/s/"+url.PathEscape(doc.ShareID))
			}
		}
		stepPluginsJSON := "null"
		launchControl := ""
		if s.accounts != nil {
			pStep, hasPStep := s.optionalPrincipal(r)
			if hasPStep && !pStep.Session && !pStep.Has(tenant.ScopeRead) {
				hasPStep = false
				pStep = tenant.Principal{}
			}
			srcOrg := s.resolveSourceOrgForRun(r.Context(), share.RunID)
			var pubVis []tenant.RunMeta
			if (!hasPStep || pStep.OrgID != srcOrg) && strings.EqualFold(strings.TrimSpace(doc.Visibility), contract.VisPublic) {
				if _, _, pr, perr := s.resolveExternalPublicRuns(r.Context(), share); perr == nil {
					pubVis = pr
				}
			}
			stepPluginsJSON = string(marshalSafeScriptJSON(s.buildStepPluginsState(r.Context(), r, share, doc, hasPStep, pStep, srcOrg, pubVis)))
			effectiveEmail := firstNonEmptyLaunch(email, pStep.Email, uiEmail)
			if signedIn && hasPStep && pStep.OrgID != "" && (srcOrg == "" || pStep.OrgID == srcOrg) && pStep.UploadRun == "" && effectiveEmail != "" {
				isMine := doc.Owner != "" && strings.EqualFold(effectiveEmail, strings.TrimSpace(doc.Owner))
				if isMine && doc.SessionID != "" && !strings.HasPrefix(doc.SessionID, "run:") {
					if sRuns, serr := s.accounts.SessionRuns(r.Context(), pStep, doc.SessionID); serr == nil && len(sRuns) > 0 {
						isMine = allRunsOwnedBy(sRuns, effectiveEmail)
					}
				}
				launchesDisabled := s.accounts.OrgLaunchesDisabled(r.Context(), pStep.OrgID)
				_, _, inPersp := s.activePerspective(r)
				if !launchesDisabled && !inPersp {
					var fu contract.FollowUpAction
					if isMine && contract.CanonicalLaunchHarness(doc.Harness).ID == "antigravity-app" {
						sidecarOnline, daemonOnline := s.accounts.OnlineUserHostWorkers(r.Context(), pStep, effectiveEmail)
						hk := tenant.NormalizeLaunchHostname(doc.Hostname)
						cliAvail := len(daemonOnline) > 0
						fu = contract.BuildFollowUpActionWithOptions(
							doc.SessionID, doc.ConversationID, doc.RunID, doc.Harness, doc.Hostname, cleanLocalWorkspacePath(doc.Workspace), isMine,
							contract.FollowUpOptions{
								SidecarStatusKnown:   true,
								SidecarOnline:        hk != "" && sidecarOnline[hk],
								SidecarSetupCmd:      cloudSidecarSetupCmd(s.launchAPIHintURL(r)),
								CLIFallbackAvailable: &cliAvail,
							},
						)
					} else {
						fu = contract.BuildFollowUpAction(doc.SessionID, doc.ConversationID, doc.RunID, doc.Harness, doc.Hostname, cleanLocalWorkspacePath(doc.Workspace), isMine)
					}
					if fu.Available {
						doc.FollowUp = &fu
					}
				}
				commitControl := ""
				if doc.CommitReady && isMine && !launchesDisabled {
					if ca := contract.BuildCommitActionLinks(true, doc.SessionID, doc.RunID, doc.Harness, doc.Hostname, cleanLocalWorkspacePath(doc.Workspace), doc.CommitBranch, true); ca.Ready {
						commitControl = string(viewer.RenderCommitReadyMenuHTML(ca, "btn-sm"))
					}
				}
				if ll := contract.BuildLaunchResumeLink(doc.SessionID, doc.ConversationID, doc.RunID, doc.Harness, doc.Hostname, isMine); ll.Href != "" {
					cls := "ghost btn btn-sm launch-resume-btn"
					if ll.NativeResume {
						cls += " is-native-resume"
					}
					launchControl = commitControl + `<a id="launch-resume-btn" class="` + cls + `" href="` + html.EscapeString(ll.Href) + `" title="` + html.EscapeString(ll.Title) + `" data-launch-resume>` + string(launchResumeIcon()) + `<span>` + html.EscapeString(ll.Label) + `</span></a>`
				} else if commitControl != "" {
					launchControl = commitControl
				}
			}
		}
		replayAgentInstr := viewer.CloudReplayAgentInstructions(s.agentMCPEndpoint(r), "run", doc.ShareID)
		page := insertSmartlook(stepHTML)
		page = strings.ReplaceAll(page, "__AGENT_META__", viewer.AgentMCPMetaTag(replayAgentInstr))
		page = strings.ReplaceAll(page, "__AGENT_HINT__", viewer.AgentMCPHiddenBlock(replayAgentInstr))
		page = strings.ReplaceAll(page, "__LAUNCH_CONTROL__", launchControl)
		page = strings.ReplaceAll(page, "__PAGE_TITLE__", html.EscapeString(pageTitle))
		page = strings.ReplaceAll(page, "__SEO_HEAD__", string(seoHead))
		page = strings.ReplaceAll(page, "__SHARE_ID__", doc.ShareID)
		page = strings.ReplaceAll(page, "__CLIENT_ID__", s.googleClientID)
		page = strings.ReplaceAll(page, "__HEADER_CLASS__", headerClass)
		page = strings.ReplaceAll(page, "__BRAND__", brand)
		page = strings.ReplaceAll(page, "__NAV__", nav)
		page = strings.ReplaceAll(page, "__ACCOUNT__", account)
		page = strings.ReplaceAll(page, "__PUBLIC_BANNER__", publicBanner)
		page = strings.ReplaceAll(page, "__STEP_PLUGINS__", stepPluginsJSON)
		if realEmail, _, _, realOK := s.realSessionParts(r); realOK {
			if targetEmail, targetOrg, pOK := s.perspectiveStatus(r); pOK {
				page = strings.Replace(page, "</header>", "</header>"+s.perspectiveBannerHTML(r.Context(), realEmail, targetEmail, targetOrg), 1)
			}
		}
		htmlDoc := trimStepDocForHTML(doc)
		payload, err := json.Marshal(htmlDoc)
		if err != nil {
			s.fail(w, err)
			return
		}
		page = strings.ReplaceAll(page, "__PAYLOAD__", string(payload))
		_, _ = io.WriteString(w, page)
	}
}

// permit loads the share and enforces visibility. html selects the sign-in page.
func (s *Server) permit(w http.ResponseWriter, r *http.Request, id string, write, html bool) (contract.Share, string, bool) {
	share, email, _, _, ok := s.permitWithAccess(w, r, id, write, html)
	return share, email, ok
}

func (s *Server) permitWithAccess(w http.ResponseWriter, r *http.Request, id string, write, html bool) (contract.Share, string, bool, bool, bool) {
	share, err := s.shareByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return share, "", false, false, false
		}
		if html && !write {
			s.failPage(w, r, err)
		} else {
			s.fail(w, err)
		}
		return share, "", false, false, false
	}
	share = s.effectiveShare(r.Context(), share)
	email, view, canWrite, canManage := s.accessEffectiveForStep(r.Context(), r, share, !html)
	if (write && !canWrite) || (!write && !view) {
		s.denyStepForShare(w, r, share, email, html && !write)
		return share, email, false, false, false
	}
	return share, email, canWrite, canManage, true
}

func (s *Server) stepFrame(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq {
		http.NotFound(w, r)
		return
	}
	rc, err := s.openFrameResolved(r.Context(), share.RunID, r.URL.Query().Get("branch"), seq)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", contract.ImageContentType)
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = io.Copy(w, rc)
}

func (s *Server) putStepAnnotations(w http.ResponseWriter, r *http.Request) {
	share, email, ok := s.permit(w, r, r.PathValue("id"), true, false)
	if !ok {
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.store.GetBytes(r.Context(), contract.SidecarKey(share.RunID, seq)); err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}
	if !s.annLimit.allow(share.ShareID, time.Now()) {
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, "too many annotation writes for this step link")
		return
	}
	match, ok := parseMatch(r.Header.Get("If-Match"))
	if !ok {
		writeErr(w, http.StatusPreconditionRequired, "If-Match version is required")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, contract.MaxAnnotationBytes+1))
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(body) > contract.MaxAnnotationBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "annotation is too large")
		return
	}
	var ann contract.Annotation
	if err := json.Unmarshal(body, &ann); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	ann, err = contract.ValidateAnnotation(ann, seq)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	unlockAnn := s.annMu.lock(share.RunID)
	defer unlockAnn()
	current, found, err := s.readAnnotation(r.Context(), share.RunID, seq)
	if err != nil {
		s.fail(w, err)
		return
	}
	have := 0
	if found {
		have = current.Version
	}
	if match != have {
		if !found {
			current = contract.Annotation{Seq: seq, Strokes: []contract.Stroke{}}
		}
		writeJSON(w, http.StatusPreconditionFailed, current)
		return
	}
	if s.beforeAnnotation != nil {
		s.beforeAnnotation()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	pins, err := contract.ReconcilePins(current.Notes, ann.Notes, email, now)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ann.Notes = pins
	for i := range ann.Strokes {
		if !contract.ValidObjectID(ann.Strokes[i].ID) {
			id, err := contract.NewObjectID()
			if err != nil {
				s.fail(w, err)
				return
			}
			ann.Strokes[i].ID = id
		}
	}
	ann.Version = have + 1
	raw, err := json.Marshal(ann)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.PutBytes(r.Context(), contract.AnnotationKey(share.RunID, seq), raw); err != nil {
		s.fail(w, err)
		return
	}
	s.invalidateRunAnnotationsCache(share.RunID)
	s.bumpAndNotifyFeedback(r.Context(), r, share.RunID)
	w.Header().Set("ETag", strconv.Itoa(ann.Version))
	writeJSON(w, http.StatusOK, ann)
}

func parseMatch(h string) (int, bool) {
	h = strings.TrimSpace(h)
	h = strings.Trim(h, `"`)
	if h == "" {
		return 0, false
	}
	n, err := strconv.Atoi(h)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (s *Server) readStoredAnnotation(ctx context.Context, key string) (contract.Annotation, bool, error) {
	var ann contract.Annotation
	b, err := s.store.GetBytes(ctx, key)
	if errors.Is(err, errNotFound) {
		return ann, false, nil
	}
	if err != nil {
		return ann, false, err
	}
	if err := json.Unmarshal(b, &ann); err != nil {
		return ann, false, err
	}
	if ann.Strokes == nil {
		ann.Strokes = []contract.Stroke{}
	}
	if ann.Notes == nil {
		ann.Notes = []contract.Pin{}
	}
	return ann, true, nil
}

func (s *Server) readCommandAnnotation(ctx context.Context, runID string, seq int) (contract.Annotation, bool, error) {
	return s.readStoredAnnotation(ctx, contract.CommandAnnotationKey(runID, seq))
}

func (s *Server) readEventAnnotation(ctx context.Context, runID, eventID string) (contract.Annotation, bool, error) {
	return s.readStoredAnnotation(ctx, contract.EventAnnotationKey(runID, eventID))
}

func (s *Server) readPromptAnnotation(ctx context.Context, runID string) (contract.Annotation, bool, error) {
	return s.readStoredAnnotation(ctx, contract.PromptAnnotationKey(runID))
}

func (s *Server) resolveShareOrg(ctx context.Context, r *http.Request, runID string) string {
	if p, ok := s.optionalPrincipal(r); ok && p.OrgID != "" {
		return p.OrgID
	}
	if storedRun, err := s.cachedStoredRun(ctx, runID); err == nil {
		return storedRun.OrgID
	}
	return ""
}

func (s *Server) writeValidatedAnnotation(w http.ResponseWriter, r *http.Request, share contract.Share, email, storeKey string, seq int, flexSeq bool) {
	if !s.annLimit.allow(share.ShareID, time.Now()) {
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusTooManyRequests, "too many annotation writes for this step link")
		return
	}
	match, ok := parseMatch(r.Header.Get("If-Match"))
	if !ok {
		writeErr(w, http.StatusPreconditionRequired, "If-Match version is required")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, contract.MaxAnnotationBytes+1))
	if err != nil {
		s.fail(w, err)
		return
	}
	if len(body) > contract.MaxAnnotationBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "annotation is too large")
		return
	}
	var ann contract.Annotation
	if err := json.Unmarshal(body, &ann); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	expectSeq := seq
	if flexSeq {
		if ann.Seq < 0 || ann.Seq > contract.MaxSeq {
			writeErr(w, http.StatusBadRequest, "seq out of range")
			return
		}
		expectSeq = ann.Seq
	}
	ann, err = contract.ValidateAnnotation(ann, expectSeq)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	unlockAnn := s.annMu.lock(share.RunID)
	defer unlockAnn()
	current, found, err := s.readStoredAnnotation(r.Context(), storeKey)
	if err != nil {
		s.fail(w, err)
		return
	}
	have := 0
	if found {
		have = current.Version
	}
	if match != have {
		if !found {
			current = contract.Annotation{Seq: expectSeq, Strokes: []contract.Stroke{}, Notes: []contract.Pin{}}
		}
		writeJSON(w, http.StatusPreconditionFailed, current)
		return
	}
	if s.beforeAnnotation != nil {
		s.beforeAnnotation()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	pins, err := contract.ReconcilePins(current.Notes, ann.Notes, email, now)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := contract.ValidateTextFramePins(pins); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ann.Notes = pins
	for i := range ann.Strokes {
		if !contract.ValidObjectID(ann.Strokes[i].ID) {
			id, err := contract.NewObjectID()
			if err != nil {
				s.fail(w, err)
				return
			}
			ann.Strokes[i].ID = id
		}
	}
	ann.Version = have + 1
	raw, err := json.Marshal(ann)
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.PutBytes(r.Context(), storeKey, raw); err != nil {
		s.fail(w, err)
		return
	}
	s.invalidateRunAnnotationsCache(share.RunID)
	s.bumpAndNotifyFeedback(r.Context(), r, share.RunID)
	w.Header().Set("ETag", strconv.Itoa(ann.Version))
	writeJSON(w, http.StatusOK, ann)
}

func (s *Server) putCommandAnnotations(w http.ResponseWriter, r *http.Request) {
	share, email, ok := s.permit(w, r, r.PathValue("id"), true, false)
	if !ok {
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	orgID := s.resolveShareOrg(r.Context(), r, share.RunID)
	cmds, err := s.accounts.ListCommands(r.Context(), orgID, share.RunID)
	if err != nil {
		s.fail(w, err)
		return
	}
	foundCmd := false
	for _, c := range cmds {
		if c.Seq == seq {
			foundCmd = true
			break
		}
	}
	if !foundCmd {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	s.writeValidatedAnnotation(w, r, share, email, contract.CommandAnnotationKey(share.RunID, seq), seq, false)
}

func (s *Server) putEventAnnotations(w http.ResponseWriter, r *http.Request) {
	share, email, ok := s.permit(w, r, r.PathValue("id"), true, false)
	if !ok {
		return
	}
	eid := strings.TrimSpace(r.PathValue("eid"))
	if eid == "" || len(eid) > 200 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	orgID := s.resolveShareOrg(r.Context(), r, share.RunID)
	traces, err := s.accounts.ListTraceEvents(r.Context(), orgID, share.RunID)
	if err != nil {
		s.fail(w, err)
		return
	}
	foundEv := false
	for _, ev := range traces {
		if ev.ID == eid {
			foundEv = true
			break
		}
	}
	if !foundEv {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	s.writeValidatedAnnotation(w, r, share, email, contract.EventAnnotationKey(share.RunID, eid), 0, true)
}

func (s *Server) putPromptAnnotations(w http.ResponseWriter, r *http.Request) {
	share, email, ok := s.permit(w, r, r.PathValue("id"), true, false)
	if !ok {
		return
	}
	s.writeValidatedAnnotation(w, r, share, email, contract.PromptAnnotationKey(share.RunID), 0, true)
}

func (s *Server) readAnnotation(ctx context.Context, runID string, seq int) (contract.Annotation, bool, error) {
	var ann contract.Annotation
	keys := []string{contract.AnnotationKey(runID, seq), contract.LegacyAnnotationKey(runID, seq)}
	for _, key := range keys {
		b, err := s.store.GetBytes(ctx, key)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			return ann, false, err
		}
		if err := json.Unmarshal(b, &ann); err != nil {
			return ann, false, err
		}
		if ann.Strokes == nil {
			ann.Strokes = []contract.Stroke{}
		}
		return ann, true, nil
	}
	return ann, false, nil
}

func (s *Server) stepDocument(r *http.Request, share contract.Share, email string) (contract.StepDocument, error) {
	return s.stepDocumentWithOptions(r, share, email, true)
}

func (s *Server) stepDocumentWithoutSheets(r *http.Request, share contract.Share, email string) (contract.StepDocument, error) {
	return s.stepDocumentWithOptions(r, share, email, false)
}

func (s *Server) stepDocumentWithOptions(r *http.Request, share contract.Share, email string, includeSheets bool) (contract.StepDocument, error) {
	ctx := r.Context()
	share = s.effectiveShare(ctx, share)
	_, view, write, manage := s.accessEffective(ctx, r, share)
	if !view {
		return contract.StepDocument{}, errNotFound
	}
	return s.stepDocumentResolvedWithOptions(r, share, email, write, manage, includeSheets)
}

func (s *Server) stepDocumentResolved(r *http.Request, share contract.Share, email string, write, manage bool) (contract.StepDocument, error) {
	return s.stepDocumentResolvedWithOptions(r, share, email, write, manage, true)
}

func (s *Server) stepDocumentResolvedWithOptions(r *http.Request, share contract.Share, email string, write, manage, includeSheets bool) (contract.StepDocument, error) {
	var doc contract.StepDocument
	ctx := r.Context()
	storedRun, err := s.cachedStoredRun(ctx, share.RunID)
	if err != nil {
		return doc, err
	}
	now := time.Now().UTC()
	orgID := ""
	principal, hasPrincipal := s.optionalPrincipal(r)
	if hasPrincipal {
		orgID = principal.OrgID
	}
	lookupOrg := orgID
	if lookupOrg == "" && storedRun.OrgID != "" {
		lookupOrg = storedRun.OrgID
	}
	runMeta, runErr := s.accounts.GetRun(ctx, tenant.Principal{OrgID: lookupOrg, Scopes: map[string]bool{tenant.ScopeRead: true}}, share.RunID)
	if runErr != nil && orgID != "" && storedRun.OrgID != "" && storedRun.OrgID != orgID {
		runMeta, runErr = s.accounts.GetRun(ctx, tenant.Principal{OrgID: storedRun.OrgID, Scopes: map[string]bool{tenant.ScopeRead: true}}, share.RunID)
	}
	hasRunMeta := runErr == nil
	eventOrg := ""
	if hasRunMeta && runMeta.OrgID != "" {
		eventOrg = runMeta.OrgID
	}
	if eventOrg == "" && storedRun.OrgID != "" {
		eventOrg = storedRun.OrgID
	}
	if eventOrg == "" {
		eventOrg = orgID
	}

	var (
		man       contract.Manifest
		manErr    error
		annBundle runAnnotationBundle
		annErr    error
		notes     map[int]tenant.FrameNote
		notesErr  error
		stored    []tenant.Command
		cmdErr    error
		traces    []tenant.TraceEvent
		traceErr  error

		visible    []tenant.RunMeta
		chainStats []runStats
		hasChain   bool
		org        tenant.Org
		hasOrg     bool
	)

	var wg sync.WaitGroup
	wg.Add(5)
	go func() {
		defer wg.Done()
		man, manErr = s.loadStepManifest(ctx, share.RunID, storedRun, hasRunMeta, runMeta, now)
	}()
	go func() {
		defer wg.Done()
		annBundle, annErr = s.loadRunAnnotations(ctx, share.RunID)
	}()
	go func() {
		defer wg.Done()
		notes, notesErr = s.accounts.FrameNotes(ctx, eventOrg, share.RunID)
	}()
	go func() {
		defer wg.Done()
		stored, cmdErr = s.accounts.ListCommands(ctx, eventOrg, share.RunID)
	}()
	go func() {
		defer wg.Done()
		traces, traceErr = s.accounts.ListTraceEvents(ctx, eventOrg, share.RunID)
	}()
	if hasRunMeta {
		wg.Add(2)
		go func() {
			defer wg.Done()
			chainKey := ""
			if s.runCache != nil && runMeta.OrgID != "" {
				chainKey = share.RunID + "\x00" + orgID + "\x00" + strings.ToLower(strings.TrimSpace(email)) + "\x00" + strconv.FormatBool(hasPrincipal)
				if cVis, cStats, cOK := s.runCache.getChainView(chainKey, now); cOK {
					visible = cVis
					chainStats = cStats
					hasChain = true
					return
				}
			}
			chain, cerr := s.accounts.PromptChain(ctx, runMeta)
			if cerr != nil {
				return
			}
			hasChain = true
			viewer := tenant.Principal{OrgID: orgID, Email: email}
			if hasPrincipal {
				viewer = principal
				if email != "" {
					viewer.Email = email
					viewer.Session = true
				}
			}
			for _, step := range chain {
				if s.accounts.CanViewPromptChain(ctx, viewer, step) {
					visible = append(visible, step)
				}
			}
			if len(visible) > 0 && runMeta.OrgID != "" {
				s.backfillShares(ctx, tenant.Principal{OrgID: runMeta.OrgID, Email: runMeta.OwnerEmail, Scopes: map[string]bool{tenant.ScopeWrite: true}}, visible)
			}
			if len(visible) > 1 && runMeta.OrgID != "" {
				chainStats, _ = s.buildRunListStatsBatchMode(ctx, runMeta.OrgID, visible, now, false)
			}
			if s.runCache != nil && chainKey != "" {
				s.runCache.putChainView(runMeta.OrgID, chainKey, visible, chainStats, now)
			}
		}()
		go func() {
			defer wg.Done()
			if o, oerr := s.accounts.Org(ctx, runMeta.OrgID); oerr == nil {
				org = o
				hasOrg = true
			}
		}()
	}
	wg.Wait()

	if manErr != nil {
		return doc, manErr
	}
	if annErr != nil {
		log.Printf("stepDocument annotations degraded (%s): %v", share.RunID, annErr)
		annBundle = runAnnotationBundle{runID: share.RunID}
	}
	if notesErr != nil {
		log.Printf("stepDocument frame notes degraded (%s): %v", share.RunID, notesErr)
		notes = nil
	}
	if cmdErr != nil {
		return doc, cmdErr
	}
	if traceErr != nil {
		return doc, traceErr
	}

	if !man.Finalized && s.staleRunTimeout > 0 {
		reapRun := runMeta
		haveReapRun := hasRunMeta && reapRun.OrgID != ""
		if !haveReapRun {
			ownerOrg := eventOrg
			if ownerOrg == "" {
				ownerOrg = s.resolveShareOrg(ctx, r, share.RunID)
			}
			if ownerOrg != "" {
				if rm, rerr := s.accounts.GetRun(ctx, tenant.Principal{OrgID: ownerOrg, Scopes: map[string]bool{tenant.ScopeRead: true}}, share.RunID); rerr == nil {
					reapRun = rm
					haveReapRun = true
				}
			}
		}
		if haveReapRun {
			if reaped, ok := s.maybeReapSingleRunWithData(ctx, reapRun, man, stored, traces, now); ok {
				man = reaped
			}
		}
	}

	comments := annBundle.comments()
	base := s.base(r)
	doc = contract.StepDocument{
		Schema:          contract.StepSchema,
		ShareID:         share.ShareID,
		RunURL:          base + "/s/" + share.ShareID,
		StepURL:         base + "/s/" + share.ShareID,
		RunID:           share.RunID,
		RunName:         man.RunName,
		Hostname:        man.Hostname,
		ScreenW:         man.ScreenW,
		ScreenH:         man.ScreenH,
		Scale:           man.Scale,
		CreatedAt:       man.CreatedAt,
		Finalized:       man.Finalized,
		FinalizedAt:     man.FinalizedAt,
		Killed:          man.Killed,
		Source:          man.Source,
		Visibility:      share.Visibility,
		Discoverability: contract.DiscHidden,
		Owner:           share.OwnerEmail,
		Viewer:          email,
		CanWrite:        write,
		CanManage:       manage,
		Comments:        comments,
		Frames:          make([]contract.StepFrame, 0, len(man.Frames)),
		PreviewURL:      base + "/s/" + share.ShareID + "/preview",
	}
	if hasRunMeta {
		run := runMeta
		if doc.CreatedAt == "" {
			doc.CreatedAt = run.CreatedAt
		}
		if doc.Hostname == "" && run.Hostname != "" {
			doc.Hostname = run.Hostname
		}
		if run.Finalized {
			doc.Finalized = true
		}
		if run.Discoverability != "" {
			doc.Discoverability = run.Discoverability
		}
		if run.Visibility != "" {
			doc.Visibility = run.Visibility
		}
		doc.CorrelationID = run.CorrelationID
		doc.Prompt = run.Prompt
		doc.PromptRedacted = run.PromptRedacted
		doc.PromptTruncated = run.PromptTruncated
		doc.SessionID = run.SessionID
		doc.ConversationID = run.ConversationID
		doc.SessionTitle = run.SessionTitle
		doc.AgentName = run.AgentName
		doc.AgentRole = run.AgentRole
		if run.Killed {
			doc.Killed = true
		}
		doc.GitRepo = run.GitRepo
		doc.GitBranch = run.GitBranch
		doc.Workspace = run.Workspace
		doc.IsBackground = run.IsBackground
		doc.BackgroundKind = run.BackgroundKind
		if s.accounts != nil && run.OrgID != "" && email != "" && s.accounts.IsMember(ctx, run.OrgID, email) {
			rawUIPrefs, _ := s.accounts.MemberUIPrefs(ctx, run.OrgID, email)
			parsedPrefs, _ := sanitizeWebUIPrefs(json.RawMessage(rawUIPrefs))
			askOn := parsedPrefs.AskIn23step
			doc.AskIn23step = &askOn
			if qs, qerr := s.accounts.ListRunUserQuestions(ctx, run.OrgID, run.ID); qerr == nil && len(qs) > 0 {
				viewerP := tenant.Principal{OrgID: run.OrgID, Email: email, Session: true}
				visQs := make([]contract.UserQuestionRecord, 0, len(qs))
				for _, q := range qs {
					if s.canViewUserQuestion(ctx, viewerP, q) {
						visQs = append(visQs, q)
					}
				}
				if len(visQs) > 0 {
					doc.UserQuestions = visQs
				}
			}
		}
		if hasChain {
			doc.Session, doc.PreviousStepID, doc.NextStepID, doc.PreviousURL, doc.NextURL = sessionViewFromVisible(base, run.ID, visible, chainStats)
			doc.PreviousRunID = doc.PreviousStepID
			doc.NextRunID = doc.NextStepID
			if len(visible) > 0 && (doc.SessionID != "" || len(visible) > 1) {
				doc.SessionRunCount = len(visible)
				if grouped := tenant.GroupRunsIntoSessions(visible); len(grouped) > 0 {
					doc.SessionVisibility = grouped[0].Visibility
					doc.SessionDiscoverability = grouped[0].Discoverability
					doc.SessionMixedVisibility = grouped[0].MixedVisibility
				}
			}
		}
		if hasOrg {
			nowLocal := time.Now()
			orgDays, orgForever, _ := org.EffectiveDays(nowLocal)
			_, maxRetDays, _, allowForever := org.PlanRetentionLimits()
			doc.RetentionMaxDays = maxRetDays
			doc.CanKeepForever = allowForever
			if orgForever {
				doc.OrgRetentionForever = true
			} else {
				d := orgDays
				doc.OrgRetentionDays = &d
			}
			mode, customDays := org.StepRetentionMode(run)
			doc.RetentionMode = mode
			doc.RetentionDays = customDays
			if label, at, left, ok := org.RunExpiry(run, nowLocal); ok {
				doc.ExpiresLabel = label
				doc.ExpiresAt = at
				n := left
				doc.ExpiresInDays = &n
			}
			doc.CanChangeRetention, doc.RetentionDisabledReason = s.stepRetentionAccess(ctx, org, run.OrgID, email, manage)
		}
	}
	if n, ok := notes[0]; ok && n.Description != "" {
		doc.AgentNote = n.Description
	}
	for _, f := range man.Frames {
		ann := contract.Annotation{Seq: f.Seq, Strokes: []contract.Stroke{}, Notes: []contract.Pin{}}
		if got, ok, err := annBundle.frame(f.Seq); err != nil {
			return doc, err
		} else if ok {
			ann = got
		}
		desc := f.Description
		if f.Branch == "" || f.Branch == "main" {
			if n, ok := notes[f.Seq]; ok && n.Description != "" {
				desc = n.Description
			}
		}
		imageURL := base + "/s/" + share.ShareID + "/frames/" + strconv.Itoa(f.Seq)
		thumbURL := base + "/s/" + share.ShareID + "/thumb/" + strconv.Itoa(f.Seq)
		if f.Branch != "" && f.Branch != "main" {
			q := "?branch=" + f.Branch
			imageURL += q
			thumbURL += q
		}
		if doc.Hostname == "" && f.Hostname != "" {
			doc.Hostname = f.Hostname
		}
		doc.Frames = append(doc.Frames, contract.StepFrame{
			Seq: f.Seq, Trigger: f.Trigger, Ts: f.Ts, X: f.X, Y: f.Y,
			WindowTitle: f.WindowTitle, App: f.App, URL: f.URL, Hostname: f.Hostname,
			Button: f.Button, KeyCategory: f.KeyCategory, Source: f.Source,
			Description: desc,
			ImageURL:    imageURL,
			ThumbURL:    thumbURL,
			Annotations: ann,
			Branch:      f.Branch, ParentBranch: f.ParentBranch, ForkKind: f.ForkKind,
			ForkSeq: f.ForkSeq, ForkBranch: f.ForkBranch, Join: f.Join, ReceivedAt: f.ReceivedAt,
			Monitor: f.Monitor, Element: f.Element, Artifact: f.Artifact,
			Width: f.Width, Height: f.Height, SHA256: f.SHA256, PHash: f.PHash,
			IdenticalToSeq: f.IdenticalToSeq, DOMSnapshot: f.DOMSnapshot,
		})
	}
	doc.Events = make([]contract.TraceEvent, 0, len(traces))
	var totalIn, totalOut, totalCache, totalAll int64
	for _, ev := range traces {
		evTotal := contract.ResolveTotalTokens(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens)
		totalIn += ev.InputTokens
		totalOut += ev.OutputTokens
		totalCache += ev.CacheReadTokens
		totalAll += evTotal
		var evAnn *contract.Annotation
		if got, ok, err := annBundle.event(ev.ID); err != nil {
			return doc, err
		} else if ok {
			cp := got
			evAnn = &cp
		}
		if doc.Hostname == "" && ev.Hostname != "" {
			doc.Hostname = ev.Hostname
		}
		doc.Events = append(doc.Events, contract.TraceEvent{
			ID: ev.ID, Kind: ev.Kind, Ts: ev.Ts, DurationMS: ev.DurationMS,
			ToolName: ev.ToolName, Harness: ev.Harness, Model: ev.Model, Hostname: ev.Hostname, Status: ev.Status,
			Text: ev.Text, Args: ev.Args, Result: ev.Result,
			InputTokens: ev.InputTokens, OutputTokens: ev.OutputTokens,
			CacheReadTokens: ev.CacheReadTokens, TotalTokens: evTotal,
			Truncated: ev.Truncated, Redacted: ev.Redacted,
			Annotations: evAnn,
		})
	}
	if got, ok, err := annBundle.prompt(); err != nil {
		return doc, err
	} else if ok {
		cp := got
		doc.PromptAnnotations = &cp
	}
	if totalAll > 0 {
		doc.TokenUsage = &contract.TokenUsage{
			InputTokens:     totalIn,
			OutputTokens:    totalOut,
			CacheReadTokens: totalCache,
			TotalTokens:     totalAll,
		}
	}
	doc.Commands = make([]contract.CommandEntry, 0, len(stored))
	for _, c := range stored {
		ann := contract.Annotation{Seq: c.Seq, Strokes: []contract.Stroke{}, Notes: []contract.Pin{}}
		if got, ok, err := annBundle.command(c.Seq); err != nil {
			return doc, err
		} else if ok {
			ann = got
		}
		if doc.Hostname == "" && c.Hostname != "" {
			doc.Hostname = c.Hostname
		}
		doc.Commands = append(doc.Commands, contract.CommandEntry{
			Seq: c.Seq, Kind: "command", Command: c.Command, Truncated: c.Truncated, Redacted: c.Redacted,
			Cwd: c.Cwd, Shell: c.Shell, Hostname: c.Hostname, ExitCode: c.ExitCode, StartedAt: c.StartedAt, DurationMS: c.DurationMS,
			Note: c.Note, Annotations: ann,
			Branch: c.BranchID, ParentBranch: c.ParentBranch, ForkKind: c.ForkKind,
			ForkSeq: c.ForkSeq, ForkBranch: c.ForkBranch, Join: c.Join, ReceivedAt: c.ReceivedAt,
		})
	}
	if includeSheets {
		doc.Sheets = sheetViews(base, share.ShareID, doc.Frames, doc.Commands, doc.Events)
	}
	doc.Branches = journeyBranches(doc.Frames, doc.Commands)
	var maxFrameNS, maxCmdNS int64
	spans := make([]contract.EntrySpan, 0, len(doc.Frames)+len(doc.Commands)+len(doc.Events))
	for _, f := range doc.Frames {
		if sp, ok := contract.EntrySpanFromTS(f.Ts, 0); ok {
			spans = append(spans, sp)
			if u := sp.Start.UnixNano(); u > maxFrameNS {
				maxFrameNS = u
			}
		}
	}
	for _, c := range doc.Commands {
		dur := int64(0)
		if c.DurationMS != nil {
			dur = int64(*c.DurationMS)
		}
		if sp, ok := contract.EntrySpanFromTS(c.StartedAt, dur); ok {
			spans = append(spans, sp)
			if u := sp.Start.UnixNano(); u > maxCmdNS {
				maxCmdNS = u
			}
		}
	}
	for _, ev := range doc.Events {
		if sp, ok := contract.EntrySpanFromTS(ev.Ts, ev.DurationMS); ok {
			spans = append(spans, sp)
		}
	}
	if hasRunMeta && strings.TrimSpace(runMeta.Harness) != "" {
		doc.Harness = strings.TrimSpace(runMeta.Harness)
	}
	if doc.Harness == "" {
		if trHarness, _ := tenant.ResolveTraceHarnessAndModel(traces); trHarness != "" {
			doc.Harness = trHarness
		}
	}
	if hasChain {
		for i, vr := range visible {
			sameOwner := doc.Owner != "" && strings.EqualFold(strings.TrimSpace(vr.OwnerEmail), strings.TrimSpace(doc.Owner))
			if doc.ConversationID == "" && sameOwner && strings.TrimSpace(vr.ConversationID) != "" {
				doc.ConversationID = strings.TrimSpace(vr.ConversationID)
			}
			if doc.Harness == "" {
				if strings.TrimSpace(vr.Harness) != "" {
					doc.Harness = strings.TrimSpace(vr.Harness)
				} else if i < len(chainStats) && strings.TrimSpace(chainStats[i].Harness) != "" {
					doc.Harness = strings.TrimSpace(chainStats[i].Harness)
				}
			}
			if doc.Hostname == "" && sameOwner {
				if strings.TrimSpace(vr.Hostname) != "" {
					doc.Hostname = strings.TrimSpace(vr.Hostname)
				} else if i < len(chainStats) && strings.TrimSpace(chainStats[i].Hostname) != "" {
					doc.Hostname = strings.TrimSpace(chainStats[i].Hostname)
				}
			}
		}
	}
	doc.Running = !doc.Finalized
	doc.StepStatus, doc.StepStatusLabel, doc.StepStatusDetail = resolveRunStatusAt(doc.Finalized, doc.Killed, man.Outcome, man.OutcomeDetail, doc.Events, maxFrameNS, maxCmdNS)
	doc.RunStatus = doc.StepStatus
	doc.RunStatusLabel = doc.StepStatusLabel
	doc.DurationMS, doc.LiveStartMS = contract.ComputeStepTiming(doc.CreatedAt, doc.Finalized, doc.FinalizedAt, spans, now)
	doc.DurationLabel = contract.FormatStepDuration(doc.DurationMS, doc.Running)
	if !doc.IsBackground && doc.Finalized && cloudRunStatusAllowsCommitReady(doc.StepStatus, doc.Killed) {
		cr, cb := false, ""
		if hasRunMeta {
			cr, cb = runMeta.CommitReadyState()
		}
		if !cr {
			agentNote := ""
			for _, c := range doc.Comments {
				if strings.EqualFold(strings.TrimSpace(c.Author), "agent") {
					agentNote = c.Text
				}
			}
			cr, cb = contract.ReduceCommitReadyEvents(doc.Events, agentNote)
		}
		if cr {
			superseded := false
			if hasChain {
				for _, vr := range visible {
					if !vr.Finalized {
						superseded = true
						break
					}
				}
			}
			if !superseded && s.accounts != nil && eventOrg != "" && doc.SessionID != "" && !strings.HasPrefix(doc.SessionID, "run:") {
				latestFg := s.accounts.LatestForegroundRunIDs(ctx, eventOrg, []string{doc.SessionID})
				if lid := latestFg[doc.SessionID]; lid != "" && lid != doc.RunID {
					superseded = true
				}
			}
			if !superseded {
				doc.CommitReady = true
				doc.CommitBranch = firstNonEmptyLaunch(cb, contract.CleanCommitBranch(doc.GitBranch))
			}
		}
	}

	if hasPrincipal && principal.OrgID != "" && principal.OrgID == eventOrg && s.accounts != nil {
		if lastlookSub, cerr := s.accounts.GetPluginSubscription(ctx, eventOrg, tenant.PluginLastLook); cerr == nil && lastlookSub.Active(now) {
			lastlookSid := effectiveLastLookSessionID(doc.SessionID, doc.RunID)
			doc.LastLookSubscribed = true
			doc.LastLookSessionID = lastlookSid
			doc.LastLookURL = "/app/marketplace/lastlook/" + url.PathEscape(lastlookSid)
			ownerEmail := doc.Owner
			if ownerEmail == "" && hasRunMeta {
				ownerEmail = runMeta.OwnerEmail
			}
			en, _ := s.accounts.IsPluginEnabledForUser(ctx, eventOrg, tenant.PluginLastLook, ownerEmail, now)
			if en && principal.Email != "" && !strings.EqualFold(principal.Email, ownerEmail) && !s.accounts.CanManageAnyTeam(ctx, eventOrg, principal.Email) {
				en, _ = s.accounts.IsPluginEnabledForUser(ctx, eventOrg, tenant.PluginLastLook, principal.Email, now)
			}
			doc.LastLookEnabled = en
			if cDoc, derr := s.accounts.GetLastLookDocument(ctx, principal, lastlookSid); derr == nil {
				doc.LastLookStatus = cDoc.Status
				doc.LastLookVerdict = cDoc.Verdict
			}
		}
	} else if strings.EqualFold(strings.TrimSpace(doc.Visibility), contract.VisPublic) && s.accounts != nil {
		authorLastLookSid := effectiveLastLookSessionID(doc.SessionID, doc.RunID)
		canonicalShareID := canonicalPublicShareFromVisible(share, visible)
		extSid := tenant.ExternalSessionID(canonicalShareID)
		lookupIDs := []string{extSid}
		if share.ShareID != canonicalShareID {
			lookupIDs = append(lookupIDs, tenant.ExternalSessionID(share.ShareID))
		}
		own, authorPub := s.lookupLastLookStepPluginDoc(ctx, principal, hasPrincipal && principal.OrgID != "", lookupIDs, authorLastLookSid, true, now)
		if own.Found {
			doc.LastLookSubscribed = true
			doc.LastLookEnabled = true
			doc.LastLookSessionID = own.SessionID
			doc.LastLookURL = own.URL
			doc.LastLookStatus = own.Status
			doc.LastLookVerdict = own.Verdict
		} else if authorPub.Found {
			doc.LastLookSubscribed = true
			doc.LastLookSessionID = extSid
			doc.LastLookURL = authorPub.URL
			doc.LastLookStatus = authorPub.Status
			doc.LastLookVerdict = authorPub.Verdict
		} else if hasPrincipal && principal.OrgID != "" {
			if allowed, _ := s.accounts.IsExternalPluginReviewAllowed(ctx, principal.OrgID, tenant.PluginLastLook, principal.Email, now); allowed {
				doc.LastLookSubscribed = true
				doc.LastLookEnabled = true
				doc.LastLookSessionID = extSid
				doc.LastLookURL = "/app/marketplace/lastlook/" + url.PathEscape(extSid)
			}
		}
	}
	return doc, nil
}

func journeyBranches(frames []contract.StepFrame, commands []contract.CommandEntry) []contract.Branch {
	var nodes []contract.BranchNode
	for _, f := range frames {
		nodes = append(nodes, contract.BranchNode{
			Kind: "frame", Branch: f.Branch, ParentBranch: f.ParentBranch,
			ForkKind: f.ForkKind, ForkBranch: f.ForkBranch, ForkSeq: f.ForkSeq, Join: f.Join,
		})
	}
	for _, c := range commands {
		nodes = append(nodes, contract.BranchNode{
			Kind: "command", Branch: c.Branch, ParentBranch: c.ParentBranch,
			ForkKind: c.ForkKind, ForkBranch: c.ForkBranch, ForkSeq: c.ForkSeq, Join: c.Join,
		})
	}
	return contract.BuildBranches(nodes)
}

func (s *Server) shareByID(ctx context.Context, id string) (contract.Share, error) {
	var share contract.Share
	if !contract.ValidShareID(id) {
		return share, errNotFound
	}
	if s.runCache != nil {
		if cached, ok := s.runCache.getShare(id); ok {
			if err := s.runStillRecorded(ctx, cached.RunID); err != nil {
				return share, err
			}
			return cached, nil
		}
	}
	b, err := s.store.GetBytes(ctx, contract.ShareKey(id))
	if err != nil {
		return share, err
	}
	if err := json.Unmarshal(b, &share); err != nil || share.RunID == "" {
		return share, errNotFound
	}
	if err := s.runStillRecorded(ctx, share.RunID); err != nil {
		return share, err
	}
	if s.runCache != nil {
		s.runCache.putShare(share)
	}
	return share, nil
}

// runStillRecorded hides a share whose run row is already gone. Leftover
// objects are not enough to keep the link alive.
func (s *Server) runStillRecorded(ctx context.Context, runID string) error {
	if s.accounts == nil || runID == "" {
		return nil
	}
	_, _, exists, err := s.lookupRunOwnerState(ctx, runID)
	if err != nil {
		return err
	}
	if !exists {
		return errNotFound
	}
	return nil
}

func wantsJSON(r *http.Request) bool {
	accept := r.Header.Get("Accept")
	j := strings.Index(accept, "application/json")
	if j < 0 {
		return false
	}
	h := strings.Index(accept, "text/html")
	return h < 0 || j < h
}

func sessionView(base string, canSee func(tenant.RunMeta) bool, current string, chain []tenant.RunMeta) (steps []contract.SessionStep, prevID, nextID, prevURL, nextURL string) {
	var visible []tenant.RunMeta
	for _, run := range chain {
		if canSee == nil || !canSee(run) {
			continue
		}
		visible = append(visible, run)
	}
	return sessionViewFromVisible(base, current, visible, nil)
}

func sessionViewFromVisible(base, current string, visible []tenant.RunMeta, stats []runStats) (steps []contract.SessionStep, prevID, nextID, prevURL, nextURL string) {
	idxByID := make(map[string]int, len(visible))
	for i, run := range visible {
		idxByID[run.ID] = i
	}
	steps = make([]contract.SessionStep, 0, len(visible))
	at := -1
	for i, run := range visible {
		stepURL := ""
		if run.ShareID != "" {
			stepURL = base + "/s/" + run.ShareID
		} else if run.ID != "" {
			stepURL = base + "/runs/" + run.ID + "/view"
		}
		parentID := ""
		if run.PreviousRunID != "" {
			if _, ok := idxByID[run.PreviousRunID]; ok {
				parentID = run.PreviousRunID
			}
		}
		stCode := ""
		stLabel := ""
		durLabel := ""
		if i < len(stats) {
			stCode = stats[i].StepStatus
			stLabel = stats[i].StepStatusLabel
			durLabel = contract.FormatStepDuration(stats[i].DurationMS, !run.Finalized)
		} else {
			stCode, stLabel, _ = contract.ResolveRunStatus(run.Finalized, run.Killed, "", "", nil)
		}
		steps = append(steps, contract.SessionStep{
			ID:              run.ID,
			ShareID:         run.ShareID,
			Name:            run.Name,
			Hostname:        run.Hostname,
			Prompt:          run.Prompt,
			RunURL:          stepURL,
			URL:             stepURL,
			Current:         run.ID == current,
			PreviousRunID:   parentID,
			PreviousStepID:  parentID,
			IsBackground:    run.IsBackground,
			BackgroundKind:  run.BackgroundKind,
			Visibility:      run.Visibility,
			Discoverability: run.Discoverability,
			AgentName:       run.AgentName,
			AgentRole:       run.AgentRole,
			Killed:          run.Killed,
			Finalized:       run.Finalized,
			RunStatus:       stCode,
			RunStatusLabel:  stLabel,
			StepStatus:      stCode,
			StepStatusLabel: stLabel,
			DurationLabel:   durLabel,
		})
		if run.ID == current {
			at = i
		}
	}
	if at >= 0 {
		curRun := visible[at]
		if curRun.PreviousRunID != "" {
			if pIdx, ok := idxByID[curRun.PreviousRunID]; ok {
				prevID = steps[pIdx].ID
				prevURL = steps[pIdx].URL
			}
		} else if at > 0 && !curRun.IsBackground {
			for j := at - 1; j >= 0; j-- {
				if !visible[j].IsBackground {
					prevID = steps[j].ID
					prevURL = steps[j].URL
					break
				}
			}
		}
		for j := 0; j < len(visible); j++ {
			if j != at && visible[j].PreviousRunID == current && !visible[j].IsBackground {
				nextID = steps[j].ID
				nextURL = steps[j].URL
				break
			}
		}
		if nextID == "" {
			for j := 0; j < len(visible); j++ {
				if j != at && visible[j].PreviousRunID == current {
					nextID = steps[j].ID
					nextURL = steps[j].URL
					break
				}
			}
		}
		if nextID == "" && !curRun.IsBackground {
			for j := at + 1; j < len(visible); j++ {
				if !visible[j].IsBackground && visible[j].PreviousRunID == "" {
					nextID = steps[j].ID
					nextURL = steps[j].URL
					break
				}
			}
		}
	}
	return steps, prevID, nextID, prevURL, nextURL
}

func stepMarkdown(doc contract.StepDocument) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Run %s\n\n", doc.ShareID)
	if doc.Prompt != "" {
		fmt.Fprintf(&b, "## Prompt\n\n%s\n\n", strings.ReplaceAll(doc.Prompt, "```", "'''"))
		if doc.PromptRedacted {
			fmt.Fprintf(&b, "- prompt_redacted: true\n")
		}
		if doc.PromptTruncated {
			fmt.Fprintf(&b, "- prompt_truncated: true\n")
		}
		fmt.Fprintf(&b, "\n")
	}
	if doc.SessionID != "" || doc.ConversationID != "" || doc.SessionTitle != "" || doc.PreviousStepID != "" || doc.NextStepID != "" {
		fmt.Fprintf(&b, "## Session\n\n")
		if doc.SessionTitle != "" {
			fmt.Fprintf(&b, "- session_title: %s\n", md(doc.SessionTitle))
		}
		if doc.SessionID != "" {
			fmt.Fprintf(&b, "- session_id: %s\n", doc.SessionID)
		}
		if doc.ConversationID != "" && doc.ConversationID != doc.SessionID {
			fmt.Fprintf(&b, "- conversation_id: %s\n", doc.ConversationID)
		}
		if doc.PreviousStepID != "" {
			fmt.Fprintf(&b, "- previous_run_id: %s\n", doc.PreviousStepID)
			fmt.Fprintf(&b, "- previous_step_id: %s\n", doc.PreviousStepID)
		}
		if doc.NextStepID != "" {
			fmt.Fprintf(&b, "- next_run_id: %s\n", doc.NextStepID)
			fmt.Fprintf(&b, "- next_step_id: %s\n", doc.NextStepID)
		}
		for _, step := range doc.Session {
			title := step.Name
			if title == "" {
				title = contract.PromptTitle(step.Prompt)
			}
			if title == "" {
				title = step.ID
			}
			fmt.Fprintf(&b, "- %s", md(title))
			if step.IsBackground {
				if step.BackgroundKind != "" && step.BackgroundKind != "background" {
					fmt.Fprintf(&b, " [background:%s]", md(step.BackgroundKind))
				} else {
					fmt.Fprintf(&b, " [background]")
				}
			}
			if step.AgentName != "" {
				fmt.Fprintf(&b, " [agent:%s]", md(step.AgentName))
			}
			if step.URL != "" {
				fmt.Fprintf(&b, " %s", step.URL)
			}
			if step.Current {
				fmt.Fprintf(&b, " (current)")
			}
			fmt.Fprintln(&b)
		}
		fmt.Fprintf(&b, "\n")
	}
	fmt.Fprintf(&b, "- run_url: %s\n", doc.StepURL)
	fmt.Fprintf(&b, "- step_url: %s\n", doc.StepURL)
	fmt.Fprintf(&b, "- schema: %s\n", doc.Schema)
	fmt.Fprintf(&b, "- screen: %d×%d scale %g\n", doc.ScreenW, doc.ScreenH, doc.Scale)
	fmt.Fprintf(&b, "- finalized: %t\n", doc.Finalized)
	if doc.Killed {
		fmt.Fprintf(&b, "- killed: true\n")
	}
	if doc.AgentName != "" {
		fmt.Fprintf(&b, "- agent_name: %s\n", md(doc.AgentName))
	}
	if doc.AgentRole != "" {
		fmt.Fprintf(&b, "- agent_role: %s\n", md(doc.AgentRole))
	}
	if doc.GitRepo != "" {
		fmt.Fprintf(&b, "- git_repo: %s\n", md(doc.GitRepo))
	}
	if doc.GitBranch != "" {
		fmt.Fprintf(&b, "- git_branch: %s\n", md(doc.GitBranch))
	}
	if doc.Workspace != "" {
		fmt.Fprintf(&b, "- workspace: %s\n", md(doc.Workspace))
	}
	if doc.StepStatusLabel != "" {
		if doc.StepStatusDetail != "" && !strings.EqualFold(doc.StepStatusDetail, doc.StepStatusLabel) {
			fmt.Fprintf(&b, "- status: %s (%s)\n", md(doc.StepStatusLabel), md(doc.StepStatusDetail))
		} else {
			fmt.Fprintf(&b, "- status: %s\n", md(doc.StepStatusLabel))
		}
	}
	if doc.DurationLabel != "" {
		fmt.Fprintf(&b, "- duration: %s\n", doc.DurationLabel)
	}
	fmt.Fprintf(&b, "- visibility: %s\n", doc.Visibility)
	if doc.Discoverability != "" {
		fmt.Fprintf(&b, "- discoverability: %s\n", doc.Discoverability)
	}
	if doc.Source != "" {
		fmt.Fprintf(&b, "- source: %s\n", doc.Source)
	}
	if doc.Hostname != "" {
		fmt.Fprintf(&b, "- hostname: %s\n", md(doc.Hostname))
	}
	if doc.Owner != "" {
		fmt.Fprintf(&b, "- owner: %s\n", doc.Owner)
	}
	fmt.Fprintf(&b, "- frames: %d\n", len(doc.Frames))
	for _, sheet := range doc.Sheets {
		allFrames := true
		for _, k := range sheet.Kinds {
			if k != "" && k != "frame" {
				allFrames = false
				break
			}
		}
		if allFrames {
			fmt.Fprintf(&b, "- sheet %d (frames", sheet.N)
			for _, seq := range sheet.Seqs {
				fmt.Fprintf(&b, " %d", seq)
			}
			fmt.Fprintf(&b, "): %s\n", sheet.URL)
		} else {
			fmt.Fprintf(&b, "- sheet %d (%s): %s\n", sheet.N, strings.Join(sheet.Labels, ", "), sheet.URL)
		}
	}
	fmt.Fprintf(&b, "- commands: %d\n", len(doc.Commands))
	fmt.Fprintf(&b, "- events: %d\n", len(doc.Events))
	if doc.TokenUsage != nil && doc.TokenUsage.TotalTokens > 0 {
		fmt.Fprintf(&b, "- tokens: %s\n", contract.FormatTokenBreakdown(
			doc.TokenUsage.InputTokens,
			doc.TokenUsage.CacheReadTokens,
			doc.TokenUsage.OutputTokens,
			doc.TokenUsage.TotalTokens,
		))
	}
	for _, ev := range doc.Events {
		fmt.Fprintf(&b, "\n## %s\n\n", md(ev.Kind))
		if ev.Harness != "" {
			fmt.Fprintf(&b, "- harness: %s\n", md(ev.Harness))
		}
		if ev.Model != "" {
			fmt.Fprintf(&b, "- model: %s\n", md(ev.Model))
		}
		if ev.Hostname != "" {
			fmt.Fprintf(&b, "- hostname: %s\n", md(ev.Hostname))
		}
		if ev.ToolName != "" {
			fmt.Fprintf(&b, "- tool: %s\n", md(ev.ToolName))
		}
		if ev.Status != "" {
			fmt.Fprintf(&b, "- status: %s\n", md(ev.Status))
		}
		if ev.TotalTokens > 0 {
			fmt.Fprintf(&b, "- tokens: %s\n", contract.FormatTokenBreakdown(ev.InputTokens, ev.CacheReadTokens, ev.OutputTokens, ev.TotalTokens))
		}
		if ev.Text != "" {
			fmt.Fprintf(&b, "\n%s\n", strings.ReplaceAll(ev.Text, "```", "'''"))
		}
		if ev.Args != "" {
			fmt.Fprintf(&b, "\nargs:\n\n%s\n", strings.ReplaceAll(ev.Args, "```", "'''"))
		}
		if ev.Result != "" {
			fmt.Fprintf(&b, "\nresult:\n\n%s\n", strings.ReplaceAll(ev.Result, "```", "'''"))
		}
	}
	if doc.PreviewURL != "" {
		fmt.Fprintf(&b, "- preview: %s\n", doc.PreviewURL)
	}
	if doc.CorrelationID != "" {
		fmt.Fprintf(&b, "- correlation: %s\n", doc.CorrelationID)
	}
	if doc.AgentNote != "" {
		fmt.Fprintf(&b, "- agent_note: %s\n", md(doc.AgentNote))
	}
	if doc.ExpiresAt != "" {
		fmt.Fprintf(&b, "- expires_at: %s\n", doc.ExpiresAt)
		fmt.Fprintf(&b, "- expires: %s\n", doc.ExpiresLabel)
	}
	for _, br := range doc.Branches {
		fmt.Fprintf(&b, "- branch: %s", br.ID)
		if br.Parent != "" {
			fmt.Fprintf(&b, " parent %s", br.Parent)
		}
		if br.Fork != nil {
			fmt.Fprintf(&b, " fork %s %s:%d", br.Fork.Kind, br.Fork.Branch, br.Fork.Seq)
		}
		fmt.Fprintln(&b)
	}
	fmt.Fprintf(&b, "- json: %s.json\n\n", doc.StepURL)
	fmt.Fprintf(&b, "## Comments\n\n")
	if len(doc.Comments) == 0 {
		fmt.Fprintf(&b, "None.\n\n")
	}
	for _, c := range doc.Comments {
		fmt.Fprintf(&b, "- %s (%s): %s\n", c.Author, c.CreatedAt, md(c.Text))
	}
	fmt.Fprintf(&b, "\n")
	for _, c := range doc.Commands {
		fmt.Fprintf(&b, "## Command %d\n\n", c.Seq)
		fmt.Fprintf(&b, "- kind: command\n")
		fmt.Fprintf(&b, "- started_at: %s\n", c.StartedAt)
		if c.Cwd != "" {
			fmt.Fprintf(&b, "- cwd: %s\n", md(c.Cwd))
		}
		if c.Shell != "" {
			fmt.Fprintf(&b, "- shell: %s\n", md(c.Shell))
		}
		if c.Hostname != "" {
			fmt.Fprintf(&b, "- hostname: %s\n", md(c.Hostname))
		}
		if c.ExitCode != nil {
			fmt.Fprintf(&b, "- exit_code: %d\n", *c.ExitCode)
		}
		if c.DurationMS != nil {
			fmt.Fprintf(&b, "- duration_ms: %d\n", *c.DurationMS)
		}
		if c.Redacted {
			fmt.Fprintf(&b, "- redacted: true\n")
		}
		if c.Truncated {
			fmt.Fprintf(&b, "- truncated: true\n")
		}
		fmt.Fprintf(&b, "\n```\n%s\n```\n\n", strings.ReplaceAll(c.Command, "```", "'''"))
	}
	for _, f := range doc.Frames {
		fmt.Fprintf(&b, "## Frame %d\n\n", f.Seq)
		fmt.Fprintf(&b, "- trigger: %s\n", f.Trigger)
		fmt.Fprintf(&b, "- timestamp: %s\n", f.Ts)
		fmt.Fprintf(&b, "- app: %s\n", md(f.App))
		fmt.Fprintf(&b, "- window_title: %s\n", md(f.WindowTitle))
		if f.URL != "" {
			fmt.Fprintf(&b, "- url: %s\n", f.URL)
		}
		if f.Hostname != "" {
			fmt.Fprintf(&b, "- hostname: %s\n", md(f.Hostname))
		}
		if f.Button != nil {
			fmt.Fprintf(&b, "- button: %d\n", *f.Button)
		}
		if f.KeyCategory != "" {
			fmt.Fprintf(&b, "- key_category: %s\n", f.KeyCategory)
		}
		if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 {
			fmt.Fprintf(&b, "- monitor: %s index %d at %d,%d %dx%d\n", md(f.Monitor.Name), f.Monitor.Index, f.Monitor.X, f.Monitor.Y, f.Monitor.W, f.Monitor.H)
		}
		if f.Source != "" {
			fmt.Fprintf(&b, "- source: %s\n", f.Source)
		}
		if f.Description != "" {
			fmt.Fprintf(&b, "- agent_note: %s\n", md(f.Description))
		}
		fmt.Fprintf(&b, "- pointer: %d,%d\n", f.X, f.Y)
		fmt.Fprintf(&b, "- image: %s\n", f.ImageURL)
		if f.Annotations.Comment != "" {
			fmt.Fprintf(&b, "- comment: %s\n", md(f.Annotations.Comment))
		}
		fmt.Fprintf(&b, "- strokes: %d\n", len(f.Annotations.Strokes))
		if len(f.Annotations.Notes) == 0 {
			fmt.Fprintf(&b, "- pins: 0\n\n")
			continue
		}
		fmt.Fprintf(&b, "- pins:\n")
		for _, n := range f.Annotations.Notes {
			if n.SelectedText != "" {
				fmt.Fprintf(&b, "  - id %s on %q by %s (%s): %s\n", n.ID, md(n.SelectedText), n.Author, n.CreatedAt, md(n.Text))
			} else {
				fmt.Fprintf(&b, "  - id %s at (%.4f, %.4f) by %s (%s): %s\n", n.ID, n.X, n.Y, n.Author, n.CreatedAt, md(n.Text))
			}
		}
		fmt.Fprintf(&b, "\n")
	}
	return b.String()
}

func md(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

const (
	htmlToolDeferTotalBytes = 24 * 1024
	htmlToolPreviewMaxBytes = 512
	htmlToolArgFieldMaxByte = 200
)

func trimUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes || maxBytes <= 0 {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func hasEventAnnotation(ann *contract.Annotation) bool {
	if ann == nil {
		return false
	}
	return strings.TrimSpace(ann.Comment) != "" || len(ann.Notes) > 0 || len(ann.Strokes) > 0
}

func trimToolArgsForHTML(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil && len(obj) > 0 && len(obj) <= 32 {
			slim := make(map[string]any, len(obj))
			for k, v := range obj {
				switch val := v.(type) {
				case string:
					if len(val) > htmlToolArgFieldMaxByte {
						slim[k] = trimUTF8Bytes(val, 180) + "…"
					} else {
						slim[k] = val
					}
				case nil, bool, float64:
					slim[k] = val
				default:
					if sub, err := json.Marshal(val); err == nil {
						if len(sub) <= htmlToolArgFieldMaxByte {
							slim[k] = val
						} else {
							slim[k] = trimUTF8Bytes(string(sub), 160) + "…"
						}
					}
				}
			}
			if encoded, err := json.Marshal(slim); err == nil && len(encoded) < len(raw) && len(encoded) <= maxBytes*2 {
				return string(encoded)
			}
		}
	}
	return trimUTF8Bytes(raw, maxBytes)
}

// trimStepDocForHTML produces a fast-loading inline #step-data copy for HTML
// rendering without mutating doc's slices. It omits sheet indexes unused by
// step.js, drops unused frame hashes/DOM snapshots, and trims bulky tool_call
// and tool_result args/result payloads (>512 B) when total tool payload exceeds
// 24 KB. Full payloads hydrate seamlessly on demand via /s/{id}/trace-events.
func trimStepDocForHTML(doc contract.StepDocument) contract.StepDocument {
	doc.Sheets = nil
	if len(doc.Frames) > 0 {
		frames := make([]contract.StepFrame, len(doc.Frames))
		for i, f := range doc.Frames {
			f.SHA256 = ""
			f.PHash = ""
			f.DOMSnapshot = ""
			frames[i] = f
		}
		doc.Frames = frames
	}
	if len(doc.Events) == 0 {
		return doc
	}
	totalToolBytes := 0
	for _, ev := range doc.Events {
		if ev.Kind == "tool_call" || ev.Kind == "tool_result" {
			totalToolBytes += len(ev.Args) + len(ev.Result)
		}
	}
	if totalToolBytes <= htmlToolDeferTotalBytes {
		return doc
	}
	events := make([]contract.TraceEvent, len(doc.Events))
	anyDeferred := false
	for i, ev := range doc.Events {
		if (ev.Kind == "tool_call" || ev.Kind == "tool_result") && !hasEventAnnotation(ev.Annotations) {
			keepArgs := strings.Contains(strings.ToLower(ev.ToolName), "ask")
			if !keepArgs && len(ev.Args) > htmlToolPreviewMaxBytes {
				ev.ArgsBytes = len(ev.Args)
				ev.Args = trimToolArgsForHTML(ev.Args, htmlToolPreviewMaxBytes)
				ev.ArgsDeferred = true
				anyDeferred = true
			}
			if len(ev.Result) > htmlToolPreviewMaxBytes {
				ev.ResultBytes = len(ev.Result)
				ev.Result = trimUTF8Bytes(ev.Result, htmlToolPreviewMaxBytes)
				ev.ResultDeferred = true
				anyDeferred = true
			}
		}
		events[i] = ev
	}
	doc.Events = events
	doc.EventsDeferred = anyDeferred
	return doc
}

type traceEventPayloadItem struct {
	ID     string `json:"id"`
	Args   string `json:"args,omitempty"`
	Result string `json:"result,omitempty"`
}

func (s *Server) traceEventOrgForShare(ctx context.Context, r *http.Request, runID string) (string, error) {
	storedRun, err := s.cachedStoredRun(ctx, runID)
	if err != nil {
		return "", err
	}
	if storedRun.OrgID != "" {
		return storedRun.OrgID, nil
	}
	return s.resolveShareOrg(ctx, r, runID), nil
}

func (s *Server) stepTraceEvents(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	ctx := r.Context()
	eventOrg, err := s.traceEventOrgForShare(ctx, r, share.RunID)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	traces, err := s.accounts.ListTraceEvents(ctx, eventOrg, share.RunID)
	if err != nil {
		s.fail(w, err)
		return
	}
	items := make([]traceEventPayloadItem, 0, len(traces))
	for _, ev := range traces {
		if ev.Args == "" && ev.Result == "" {
			continue
		}
		items = append(items, traceEventPayloadItem{
			ID:     ev.ID,
			Args:   ev.Args,
			Result: ev.Result,
		})
	}
	body, err := json.Marshal(struct {
		Events []traceEventPayloadItem `json:"events"`
	}{Events: items})
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	writeEncoded(w, r, 0, append(body, '\n'))
}

func (s *Server) stepTraceEventByID(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	eid := strings.TrimSpace(r.PathValue("eid"))
	if eid == "" {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	ctx := r.Context()
	eventOrg, err := s.traceEventOrgForShare(ctx, r, share.RunID)
	if err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	ev, found, err := s.accounts.GetTraceEvent(ctx, eventOrg, share.RunID, eid)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	body, err := json.Marshal(traceEventPayloadItem{
		ID:     ev.ID,
		Args:   ev.Args,
		Result: ev.Result,
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, max-age=300")
	writeEncoded(w, r, 0, append(body, '\n'))
}
