package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"image/png"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/preview"
)

// maxArtifactBody bounds POST /runs/{id}/artifacts. Images arrive as base64.
const maxArtifactBody = 44 << 20

// maxArtifactImageSide keeps a single artifact image at a sane size.
const maxArtifactImageSide = 8192

// postArtifact stores an agent output artifact as frames on the main timeline.
// Markdown is rendered server-side into fixed-size pages; an image is stored as
// is. Each frame then supports drawings, pins, and comments like a screenshot.
func (s *Server) postArtifact(w http.ResponseWriter, r *http.Request) {
	if !s.auth(w, r) {
		return
	}
	id := r.PathValue("id")
	if !contract.ValidRunID(id) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	var in contract.ArtifactRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxArtifactBody))
	if err := dec.Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	name := contract.CleanArtifactName(in.Name)
	if name == "" {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	var pages [][]byte
	var pageW, pageH int
	switch in.Kind {
	case contract.ArtifactMarkdown:
		if len(in.Text) > contract.MaxArtifactText {
			writeErr(w, http.StatusRequestEntityTooLarge, "markdown is too large")
			return
		}
		if strings.TrimSpace(in.Text) == "" {
			writeErr(w, http.StatusBadRequest, "markdown is empty")
			return
		}
		var err error
		pages, err = preview.MarkdownPages(path.Base(name), in.Text)
		if err != nil {
			s.fail(w, err)
			return
		}
		pageW, pageH = preview.MarkdownPageW, preview.MarkdownPageH
	case contract.ArtifactImage:
		if len(in.PNG) > 32<<20 {
			writeErr(w, http.StatusRequestEntityTooLarge, "image is too large")
			return
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(in.PNG))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "png is not a valid PNG image")
			return
		}
		if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxArtifactImageSide || cfg.Height > maxArtifactImageSide {
			writeErr(w, http.StatusBadRequest, "image is too large")
			return
		}
		pages = [][]byte{in.PNG}
		pageW, pageH = cfg.Width, cfg.Height
	default:
		writeErr(w, http.StatusBadRequest, "kind must be markdown or image")
		return
	}
	if !s.ownRun(w, r, id) {
		return
	}
	if _, err := s.store.GetRun(r.Context(), id); err != nil {
		if errors.Is(err, errNotFound) {
			writeErr(w, http.StatusNotFound, "not found")
			return
		}
		s.fail(w, err)
		return
	}
	ts := strings.TrimSpace(in.Ts)
	if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
		ts = time.Now().UTC().Format(time.RFC3339Nano)
	}

	unlockArt := s.artMu.lock(id)
	defer unlockArt()
	next, err := s.nextArtifactSeq(r, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if next+len(pages)-1 > contract.MaxSeq {
		writeErr(w, http.StatusRequestEntityTooLarge, "artifact limit reached for this step")
		return
	}
	out := contract.ArtifactResponse{Seqs: make([]int, 0, len(pages))}
	p := s.caller(r)
	redactPII := s.redactPII(r.Context(), p.OrgID)
	cleanupKeys := func(keys ...string) {
		if deleter, ok := s.store.(adminObjectStore); ok {
			for _, k := range keys {
				_ = deleter.DeleteObject(r.Context(), k)
			}
		}
	}
	for i, img := range pages {
		art := &contract.Artifact{Name: name, Kind: in.Kind}
		if len(pages) > 1 {
			art.Page, art.Pages = i+1, len(pages)
		}
		if i == 0 && in.Kind == contract.ArtifactMarkdown {
			art.Text = in.Text
		}
		f, err := contract.ValidateFramePII(contract.Frame{
			Seq: next, Trigger: contract.TriggerArtifact, Ts: ts,
			WindowTitle: name, App: "Artifact", Source: "artifact", Hostname: in.Hostname, Artifact: art,
			Width: pageW, Height: pageH,
		}, redactPII)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		thumb, _ := contract.EncodeThumbnail(img)
		// Persist the PNG and thumbnail before publishing the sidecar so a failed
		// storage write never leaves a ghost frame and live viewers never 404.
		var allocated bool
		var stored contract.StoredFrame
		for tries := 0; tries < 50 && next <= contract.MaxSeq; tries++ {
			f.Seq = next
			pngKey := contract.FramePNG(id, "", f.Seq)
			thumbKey := contract.FrameThumb(id, "", f.Seq)
			err := s.store.SaveFrame(r.Context(), id, "", f.Seq, bytes.NewReader(img), true)
			if errors.Is(err, errExists) {
				next++
				continue
			}
			if err != nil {
				s.fail(w, err)
				return
			}
			if len(thumb) > 0 {
				_ = s.store.SaveThumb(r.Context(), id, "", f.Seq, thumb, true)
			}
			stored = contract.StoredFrame{
				Frame:       f,
				Object:      pngKey,
				ThumbObject: thumbKey,
				ReceivedAt:  time.Now().UTC().Format(time.RFC3339Nano),
			}
			body, err := json.Marshal(stored)
			if err != nil {
				cleanupKeys(pngKey, thumbKey)
				s.fail(w, err)
				return
			}
			created, err := s.store.PutFrameSidecar(r.Context(), id, "", f.Seq, body)
			if err != nil {
				cleanupKeys(pngKey, thumbKey)
				s.fail(w, err)
				return
			}
			if created {
				allocated = true
				break
			}
			next++
		}
		if !allocated {
			writeErr(w, http.StatusConflict, "could not allocate an artifact seq")
			return
		}
		if err := s.accounts.IndexFrame(r.Context(), p, id, f.Seq, f.App, f.URL, f.WindowTitle, f.Description, f.NoteOrigin, "", f.Hostname); err != nil {
			cleanupKeys(contract.FrameSidecar(id, "", f.Seq), contract.FramePNG(id, "", f.Seq), contract.FrameThumb(id, "", f.Seq))
			s.fail(w, err)
			return
		}
		s.recordLiveFrameCache(id, stored)
		if f.Hostname != "" {
			s.backfillRunHostname(r.Context(), p, id, f.Hostname)
		}
		if s.runCache != nil {
			s.runCache.markReady(id, "", f.Seq)
		}
		out.Seqs = append(out.Seqs, f.Seq)
		next++
	}
	if hasMan, err := s.store.HasManifest(r.Context(), id); err == nil && hasMan {
		if man, merr := s.manifest(r.Context(), id); merr == nil {
			if raw, jerr := json.Marshal(man); jerr == nil {
				_ = s.store.PutManifest(r.Context(), id, raw)
				s.syncFinalizedManifest(r.Context(), p.OrgID, id, man)
			}
		}
	}
	s.notifyLive(p.OrgID, "screenshot", id)
	writeJSON(w, http.StatusOK, out)
}

// nextArtifactSeq is one past the highest artifact seq on the main timeline.
func (s *Server) nextArtifactSeq(r *http.Request, id string) (int, error) {
	blobs, err := s.store.ListSidecars(r.Context(), id)
	if err != nil {
		return 0, err
	}
	high := contract.ArtifactSeqBase
	for _, b := range blobs {
		var sf contract.StoredFrame
		if json.Unmarshal(b, &sf) != nil {
			continue
		}
		if contract.NormalizeBranch(sf.Branch) == "" && sf.Seq > high {
			high = sf.Seq
		}
	}
	return high + 1, nil
}
