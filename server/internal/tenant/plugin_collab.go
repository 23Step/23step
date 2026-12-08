package tenant

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/23Step/23step/cli/pkg/contract"
)

const (
	MaxPluginCommentRunes      = 4000
	MaxPluginSelectedTextRunes = 4000
	MaxPluginAnchorIDRunes     = 200
	MaxPluginAnchorLabelRunes  = 160
	MaxPluginResolutionRunes   = 1000

	PluginAuthorHuman = "human"
	PluginAuthorMCP   = "mcp"

	PluginAnchorDoc   = ""
	PluginAnchorText  = "text"
	PluginAnchorMedia = "media"
)

// AllCollabPluginIDs lists every Session Marketplace plugin supporting MCP + human collaboration.
var AllCollabPluginIDs = []string{
	PluginLastLook,
	PluginAegis,
	PluginAttest,
	PluginLore,
	PluginStride,
	PluginDebtRadar,
	PluginPolygraph,
	PluginGuideCraft,
	PluginSchemaWatch,
	PluginTestForge,
	PluginShipLog,
	PluginTechRadar,
	PluginSkilled,
}

// ValidCollabPluginID normalizes and validates a Session Marketplace plugin identifier.
func ValidCollabPluginID(raw string) (string, bool) {
	id := strings.ToLower(strings.TrimSpace(raw))
	if id == "adr" {
		return PluginLore, true
	}
	switch id {
	case PluginLastLook, PluginAegis, PluginAttest, PluginLore,
		PluginStride, PluginDebtRadar, PluginPolygraph, PluginGuideCraft,
		PluginSchemaWatch, PluginTestForge, PluginShipLog, PluginTechRadar, PluginSkilled:
		return id, true
	default:
		return "", false
	}
}

// PluginCommentAnchor describes where on a plugin document a comment is pinned:
// either a text selection (Kind="text") or an image/diagram coordinate (Kind="media").
type PluginCommentAnchor struct {
	Kind           string  `json:"anchor_kind,omitempty"`
	ID             string  `json:"anchor_id,omitempty"`
	Label          string  `json:"anchor_label,omitempty"`
	SelectedText   string  `json:"selected_text,omitempty"`
	SelectionStart int     `json:"selection_start,omitempty"`
	SelectionEnd   int     `json:"selection_end,omitempty"`
	X              float64 `json:"x,omitempty"`
	Y              float64 `json:"y,omitempty"`
}

// PluginComment represents one human or MCP comment on a plugin document,
// specific task, inline text selection, or image/diagram pin.
type PluginComment struct {
	ID             string  `json:"id"`
	OrgID          string  `json:"org_id,omitempty"`
	PluginID       string  `json:"plugin_id"`
	TargetID       string  `json:"target_id"`
	TaskID         string  `json:"task_id,omitempty"`
	AnchorKind     string  `json:"anchor_kind,omitempty"`
	AnchorID       string  `json:"anchor_id,omitempty"`
	AnchorLabel    string  `json:"anchor_label,omitempty"`
	SelectedText   string  `json:"selected_text,omitempty"`
	SelectionStart int     `json:"selection_start,omitempty"`
	SelectionEnd   int     `json:"selection_end,omitempty"`
	X              float64 `json:"x,omitempty"`
	Y              float64 `json:"y,omitempty"`
	Author         string  `json:"author"`
	AuthorKind     string  `json:"author_kind"` // "human" or "mcp"
	Text           string  `json:"text"`
	CreatedAt      string  `json:"created_at"`
	CreatedUnix    int64   `json:"created_unix"`
}

// PluginMediaAnnotation stores drawn pen, arrow, rectangle, and text strokes
// anchored to one image or diagram (MediaKey) on a plugin document.
type PluginMediaAnnotation struct {
	OrgID       string            `json:"org_id,omitempty"`
	PluginID    string            `json:"plugin_id"`
	TargetID    string            `json:"target_id"`
	MediaKey    string            `json:"media_key"`
	MediaLabel  string            `json:"media_label,omitempty"`
	Strokes     []contract.Stroke `json:"strokes"`
	Version     int               `json:"version"`
	UpdatedBy   string            `json:"updated_by,omitempty"`
	UpdatedAt   string            `json:"updated_at"`
	UpdatedUnix int64             `json:"updated_unix"`
}

// PluginTaskState stores completion state and optional resolution note for an identified plugin task.
type PluginTaskState struct {
	OrgID          string `json:"org_id,omitempty"`
	PluginID       string `json:"plugin_id"`
	TargetID       string `json:"target_id"`
	TaskID         string `json:"task_id"`
	Done           bool   `json:"done"`
	ResolutionNote string `json:"resolution_note,omitempty"`
	UpdatedBy      string `json:"updated_by,omitempty"`
	UpdatedByKind  string `json:"updated_by_kind,omitempty"` // "human" or "mcp"
	UpdatedAt      string `json:"updated_at"`
	UpdatedUnix    int64  `json:"updated_unix"`
}

// PluginActorLabel derives the stored author display string and author_kind ("human" vs "mcp").
func PluginActorLabel(p Principal, viaMCP bool) (author string, kind string) {
	email := strings.ToLower(strings.TrimSpace(p.Email))
	isHumanUI := !viaMCP && p.Session
	if isHumanUI {
		if email != "" {
			return email, PluginAuthorHuman
		}
		if p.UserID != "" {
			return p.UserID, PluginAuthorHuman
		}
		return "member", PluginAuthorHuman
	}
	if p.KeyID != "" && email != "" {
		return email + " (" + p.KeyID + ")", PluginAuthorMCP
	}
	if p.KeyID != "" {
		return p.KeyID, PluginAuthorMCP
	}
	if email != "" {
		return email, PluginAuthorMCP
	}
	return "mcp-agent", PluginAuthorMCP
}

func cleanTaskIDToken(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > 160 {
		s = s[:160]
	}
	return contract.CleanMetaText(s, 160)
}

func cleanAnchorID(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > MaxPluginAnchorIDRunes {
		s = s[:MaxPluginAnchorIDRunes]
	}
	return contract.CleanMetaText(s, MaxPluginAnchorIDRunes)
}

func cleanAnchorLabel(raw string) string {
	s := strings.TrimSpace(raw)
	return contract.CleanMetaText(s, MaxPluginAnchorLabelRunes)
}

func validNormCoord(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1
}

// ListPluginComments returns comments on (orgID, pluginID, targetID), oldest first.
func (d *DB) ListPluginComments(ctx context.Context, orgID, pluginID, targetID string) ([]PluginComment, error) {
	orgID = strings.TrimSpace(orgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	targetID = strings.TrimSpace(targetID)
	if !ok || orgID == "" || targetID == "" {
		return []PluginComment{}, nil
	}
	out := []PluginComment{}
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT id, org_id, plugin_id, target_id, task_id,
			       anchor_kind, anchor_id, anchor_label, selected_text,
			       selection_start, selection_end, anchor_x, anchor_y,
			       author, author_kind, text, created_at, created_unix
			FROM plugin_comments
			WHERE org_id = ? AND plugin_id = ? AND target_id = ?
			ORDER BY created_unix ASC, id ASC
			LIMIT 500`), orgID, pluginID, targetID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c PluginComment
			if err := rows.Scan(
				&c.ID, &c.OrgID, &c.PluginID, &c.TargetID, &c.TaskID,
				&c.AnchorKind, &c.AnchorID, &c.AnchorLabel, &c.SelectedText,
				&c.SelectionStart, &c.SelectionEnd, &c.X, &c.Y,
				&c.Author, &c.AuthorKind, &c.Text, &c.CreatedAt, &c.CreatedUnix,
			); err != nil {
				return err
			}
			if c.AuthorKind != PluginAuthorMCP {
				c.AuthorKind = PluginAuthorHuman
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// CountPluginCommentsBatch returns target_id -> total comment count for a batch of targets in (orgID, pluginID).
func (d *DB) CountPluginCommentsBatch(ctx context.Context, orgID, pluginID string, targetIDs []string) map[string]int {
	out := map[string]int{}
	orgID = strings.TrimSpace(orgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	if d == nil || !ok || orgID == "" || len(targetIDs) == 0 {
		return out
	}
	dedup := dedupTrimmedStrings(targetIDs)
	if len(dedup) == 0 {
		return out
	}
	var ph strings.Builder
	args := make([]any, 0, len(dedup)+2)
	args = append(args, orgID, pluginID)
	for i, id := range dedup {
		if i > 0 {
			ph.WriteString(", ")
		}
		ph.WriteString("?")
		args = append(args, id)
	}
	_ = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT target_id, COUNT(1)
			FROM plugin_comments
			WHERE org_id = ? AND plugin_id = ? AND target_id IN (`+ph.String()+`)
			GROUP BY target_id`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var tid string
			var cnt int
			if err := rows.Scan(&tid, &cnt); err != nil {
				return err
			}
			out[tid] = cnt
		}
		return rows.Err()
	})
	return out
}

// AddPluginComment appends a redacted human or MCP comment to (docOrgID, pluginID, targetID) and optional taskID.
func (d *DB) AddPluginComment(ctx context.Context, docOrgID string, p Principal, pluginID, targetID, taskID, rawText string, viaMCP bool) (PluginComment, error) {
	return d.AddPluginCommentAnchored(ctx, docOrgID, p, pluginID, targetID, taskID, rawText, PluginCommentAnchor{}, viaMCP)
}

// AddPluginCommentAnchored appends a redacted human or MCP comment with optional text-selection
// or image/diagram pin anchor metadata.
func (d *DB) AddPluginCommentAnchored(ctx context.Context, docOrgID string, p Principal, pluginID, targetID, taskID, rawText string, anchor PluginCommentAnchor, viaMCP bool) (PluginComment, error) {
	docOrgID = strings.TrimSpace(docOrgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	targetID = strings.TrimSpace(targetID)
	taskID = cleanTaskIDToken(taskID)
	if !ok || docOrgID == "" || targetID == "" {
		return PluginComment{}, ErrNotFound
	}
	trimmed := strings.TrimSpace(rawText)
	if trimmed == "" {
		return PluginComment{}, fmt.Errorf("%w: comment text is required", ErrInvalidName)
	}
	if utf8.RuneCountInString(trimmed) > MaxPluginCommentRunes {
		return PluginComment{}, fmt.Errorf("comment exceeds %d character limit", MaxPluginCommentRunes)
	}
	redactPII := d.OrgRedactPII(ctx, docOrgID)
	cleaned := contract.CleanMultilineTextPII(trimmed, MaxPluginCommentRunes, redactPII)
	if cleaned == "" {
		return PluginComment{}, fmt.Errorf("%w: comment text is empty", ErrInvalidName)
	}

	kindRaw := strings.ToLower(strings.TrimSpace(anchor.Kind))
	var cleanAnchor PluginCommentAnchor
	switch kindRaw {
	case "", "doc":
		cleanAnchor.Kind = PluginAnchorDoc
	case PluginAnchorText:
		selTrim := strings.TrimSpace(anchor.SelectedText)
		if selTrim == "" {
			return PluginComment{}, fmt.Errorf("%w: selected_text is required for text comments", ErrInvalidName)
		}
		cleanSel := contract.CleanMultilineTextPII(selTrim, MaxPluginSelectedTextRunes, redactPII)
		if cleanSel == "" {
			return PluginComment{}, fmt.Errorf("%w: selected_text is empty", ErrInvalidName)
		}
		start := anchor.SelectionStart
		end := anchor.SelectionEnd
		if start < 0 {
			start = 0
		}
		if end < start {
			start = 0
			end = 0
		}
		cleanAnchor = PluginCommentAnchor{
			Kind:           PluginAnchorText,
			ID:             cleanAnchorID(anchor.ID),
			Label:          cleanAnchorLabel(anchor.Label),
			SelectedText:   cleanSel,
			SelectionStart: start,
			SelectionEnd:   end,
		}
	case PluginAnchorMedia:
		mid := cleanAnchorID(anchor.ID)
		if mid == "" {
			return PluginComment{}, fmt.Errorf("%w: anchor_id is required for media pin comments", ErrInvalidName)
		}
		if !validNormCoord(anchor.X) || !validNormCoord(anchor.Y) {
			return PluginComment{}, fmt.Errorf("pin coordinates must be between 0 and 1")
		}
		cleanAnchor = PluginCommentAnchor{
			Kind:  PluginAnchorMedia,
			ID:    mid,
			Label: cleanAnchorLabel(anchor.Label),
			X:     anchor.X,
			Y:     anchor.Y,
		}
	default:
		return PluginComment{}, fmt.Errorf("anchor_kind must be empty, text, or media")
	}

	author, kind := PluginActorLabel(p, viaMCP)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	nowUnix := now.UnixNano()
	id := "pcm_" + hex.EncodeToString(mustRand(8))

	if err := d.execOrg(ctx, docOrgID, `
		INSERT INTO plugin_comments (
			id, org_id, plugin_id, target_id, task_id,
			anchor_kind, anchor_id, anchor_label, selected_text,
			selection_start, selection_end, anchor_x, anchor_y,
			author, author_kind, text, created_at, created_unix
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, docOrgID, pluginID, targetID, taskID,
		cleanAnchor.Kind, cleanAnchor.ID, cleanAnchor.Label, cleanAnchor.SelectedText,
		cleanAnchor.SelectionStart, cleanAnchor.SelectionEnd, cleanAnchor.X, cleanAnchor.Y,
		author, kind, cleaned, nowStr, nowUnix,
	); err != nil {
		return PluginComment{}, err
	}
	if p.OrgID == docOrgID {
		outcome := kind
		if cleanAnchor.Kind != "" {
			outcome += ":" + cleanAnchor.Kind
		} else if taskID != "" {
			outcome += ":" + taskID
		}
		_ = d.Audit(ctx, p, "plugin_comment", pluginID+":"+targetID, outcome, len(cleaned))
	}
	return PluginComment{
		ID:             id,
		OrgID:          docOrgID,
		PluginID:       pluginID,
		TargetID:       targetID,
		TaskID:         taskID,
		AnchorKind:     cleanAnchor.Kind,
		AnchorID:       cleanAnchor.ID,
		AnchorLabel:    cleanAnchor.Label,
		SelectedText:   cleanAnchor.SelectedText,
		SelectionStart: cleanAnchor.SelectionStart,
		SelectionEnd:   cleanAnchor.SelectionEnd,
		X:              cleanAnchor.X,
		Y:              cleanAnchor.Y,
		Author:         author,
		AuthorKind:     kind,
		Text:           cleaned,
		CreatedAt:      nowStr,
		CreatedUnix:    nowUnix,
	}, nil
}

// DeletePluginComment deletes commentID on (docOrgID, pluginID, targetID) if caller p authored it or manages docOrgID.
func (d *DB) DeletePluginComment(ctx context.Context, docOrgID string, p Principal, pluginID, targetID, commentID string) error {
	docOrgID = strings.TrimSpace(docOrgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	targetID = strings.TrimSpace(targetID)
	commentID = strings.TrimSpace(commentID)
	if !ok || docOrgID == "" || targetID == "" || commentID == "" {
		return ErrNotFound
	}
	var existingAuthor string
	err := d.queryOrg(ctx, docOrgID, func(qx sqlExec) error {
		return qx.QueryRowContext(ctx, d.rebind(`
			SELECT author FROM plugin_comments
			WHERE id = ? AND org_id = ? AND plugin_id = ? AND target_id = ?`),
			commentID, docOrgID, pluginID, targetID).Scan(&existingAuthor)
	})
	if err != nil {
		return ErrNotFound
	}

	canDelete := false
	email := strings.ToLower(strings.TrimSpace(p.Email))
	if p.OrgID == docOrgID && email != "" && d.CanManageOrg(ctx, docOrgID, email) {
		canDelete = true
	}
	if !canDelete {
		humanActor, _ := PluginActorLabel(p, false)
		mcpActor, _ := PluginActorLabel(p, true)
		if strings.EqualFold(existingAuthor, humanActor) || strings.EqualFold(existingAuthor, mcpActor) {
			canDelete = true
		} else if email != "" && (strings.EqualFold(existingAuthor, email) || strings.HasPrefix(strings.ToLower(existingAuthor), email+" (")) {
			canDelete = true
		} else if p.KeyID != "" && strings.Contains(existingAuthor, p.KeyID) {
			canDelete = true
		}
	}
	if !canDelete {
		return ErrForbidden
	}

	if err := d.execOrg(ctx, docOrgID, `
		DELETE FROM plugin_comments
		WHERE id = ? AND org_id = ? AND plugin_id = ? AND target_id = ?`,
		commentID, docOrgID, pluginID, targetID); err != nil {
		return err
	}
	if p.OrgID == docOrgID {
		_ = d.Audit(ctx, p, "plugin_comment_delete", pluginID+":"+targetID, commentID, 0)
	}
	return nil
}

// ListPluginMediaAnnotations returns all saved image/diagram stroke annotations for (orgID, pluginID, targetID).
func (d *DB) ListPluginMediaAnnotations(ctx context.Context, orgID, pluginID, targetID string) ([]PluginMediaAnnotation, error) {
	orgID = strings.TrimSpace(orgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	targetID = strings.TrimSpace(targetID)
	if !ok || orgID == "" || targetID == "" {
		return []PluginMediaAnnotation{}, nil
	}
	out := []PluginMediaAnnotation{}
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, plugin_id, target_id, media_key, media_label,
			       strokes_json, version, updated_by, updated_at, updated_unix
			FROM plugin_media_annotations
			WHERE org_id = ? AND plugin_id = ? AND target_id = ?
			ORDER BY media_key ASC
			LIMIT 200`), orgID, pluginID, targetID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ma PluginMediaAnnotation
			var rawStrokes string
			if err := rows.Scan(
				&ma.OrgID, &ma.PluginID, &ma.TargetID, &ma.MediaKey, &ma.MediaLabel,
				&rawStrokes, &ma.Version, &ma.UpdatedBy, &ma.UpdatedAt, &ma.UpdatedUnix,
			); err != nil {
				return err
			}
			_ = json.Unmarshal([]byte(rawStrokes), &ma.Strokes)
			if ma.Strokes == nil {
				ma.Strokes = []contract.Stroke{}
			}
			out = append(out, ma)
		}
		return rows.Err()
	})
	return out, err
}

// SavePluginMediaAnnotation validates and saves drawn strokes on one image/diagram (mediaKey).
// When expectedVersion >= 0, optimistic concurrency is enforced and ErrConflict is returned
// along with the latest stored annotation if the version does not match.
func (d *DB) SavePluginMediaAnnotation(ctx context.Context, docOrgID string, p Principal, pluginID, targetID, mediaKey, mediaLabel string, strokes []contract.Stroke, expectedVersion int, viaMCP bool) (PluginMediaAnnotation, error) {
	docOrgID = strings.TrimSpace(docOrgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	targetID = strings.TrimSpace(targetID)
	mediaKey = cleanAnchorID(mediaKey)
	mediaLabel = cleanAnchorLabel(mediaLabel)
	if !ok || docOrgID == "" || targetID == "" || mediaKey == "" {
		return PluginMediaAnnotation{}, ErrInvalidName
	}

	validated, err := contract.ValidateAnnotation(contract.Annotation{Seq: 0, Strokes: strokes}, 0)
	if err != nil {
		return PluginMediaAnnotation{}, err
	}
	redactPII := d.OrgRedactPII(ctx, docOrgID)
	for i := range validated.Strokes {
		if validated.Strokes[i].Tool == "text" {
			validated.Strokes[i].Text = contract.CleanMultilineTextPII(validated.Strokes[i].Text, 280, redactPII)
			if strings.TrimSpace(validated.Strokes[i].Text) == "" {
				return PluginMediaAnnotation{}, fmt.Errorf("text note is empty")
			}
		}
		if !contract.ValidObjectID(validated.Strokes[i].ID) {
			id, err := contract.NewObjectID()
			if err != nil {
				return PluginMediaAnnotation{}, err
			}
			validated.Strokes[i].ID = id
		}
	}

	rawStrokes, err := json.Marshal(validated.Strokes)
	if err != nil {
		return PluginMediaAnnotation{}, err
	}
	if len(rawStrokes) > contract.MaxAnnotationBytes {
		return PluginMediaAnnotation{}, fmt.Errorf("annotation is too large")
	}

	actor, _ := PluginActorLabel(p, viaMCP)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	nowUnix := now.UnixNano()

	var result PluginMediaAnnotation
	var conflict bool
	err = d.queryOrg(ctx, docOrgID, func(qx sqlExec) error {
		var cur PluginMediaAnnotation
		var curRaw string
		have := 0
		scanErr := qx.QueryRowContext(ctx, d.rebind(`
			SELECT org_id, plugin_id, target_id, media_key, media_label,
			       strokes_json, version, updated_by, updated_at, updated_unix
			FROM plugin_media_annotations
			WHERE org_id = ? AND plugin_id = ? AND target_id = ? AND media_key = ?`),
			docOrgID, pluginID, targetID, mediaKey,
		).Scan(
			&cur.OrgID, &cur.PluginID, &cur.TargetID, &cur.MediaKey, &cur.MediaLabel,
			&curRaw, &cur.Version, &cur.UpdatedBy, &cur.UpdatedAt, &cur.UpdatedUnix,
		)
		if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
			return scanErr
		}
		if scanErr == nil {
			have = cur.Version
			_ = json.Unmarshal([]byte(curRaw), &cur.Strokes)
			if cur.Strokes == nil {
				cur.Strokes = []contract.Stroke{}
			}
			if mediaLabel == "" {
				mediaLabel = cur.MediaLabel
			}
		}
		if expectedVersion >= 0 && expectedVersion != have {
			if scanErr != nil {
				cur = PluginMediaAnnotation{
					OrgID:      docOrgID,
					PluginID:   pluginID,
					TargetID:   targetID,
					MediaKey:   mediaKey,
					MediaLabel: mediaLabel,
					Strokes:    []contract.Stroke{},
					Version:    0,
				}
			}
			result = cur
			conflict = true
			return nil
		}
		nextVer := have + 1
		if _, err := qx.ExecContext(ctx, d.rebind(`
			INSERT INTO plugin_media_annotations (
				org_id, plugin_id, target_id, media_key, media_label,
				strokes_json, version, updated_by, updated_at, updated_unix
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (org_id, plugin_id, target_id, media_key) DO UPDATE SET
				media_label = CASE WHEN excluded.media_label <> '' THEN excluded.media_label ELSE plugin_media_annotations.media_label END,
				strokes_json = excluded.strokes_json,
				version = excluded.version,
				updated_by = excluded.updated_by,
				updated_at = excluded.updated_at,
				updated_unix = excluded.updated_unix`),
			docOrgID, pluginID, targetID, mediaKey, mediaLabel,
			string(rawStrokes), nextVer, actor, nowStr, nowUnix,
		); err != nil {
			return err
		}
		result = PluginMediaAnnotation{
			OrgID:       docOrgID,
			PluginID:    pluginID,
			TargetID:    targetID,
			MediaKey:    mediaKey,
			MediaLabel:  mediaLabel,
			Strokes:     validated.Strokes,
			Version:     nextVer,
			UpdatedBy:   actor,
			UpdatedAt:   nowStr,
			UpdatedUnix: nowUnix,
		}
		return nil
	})
	if err != nil {
		return PluginMediaAnnotation{}, err
	}
	if conflict {
		return result, ErrConflict
	}
	if p.OrgID == docOrgID {
		_ = d.Audit(ctx, p, "plugin_media_annotation", pluginID+":"+targetID, mediaKey, len(validated.Strokes))
	}
	return result, nil
}

// ListPluginTaskStates returns task_id -> PluginTaskState for (orgID, pluginID, targetID).
func (d *DB) ListPluginTaskStates(ctx context.Context, orgID, pluginID, targetID string) (map[string]PluginTaskState, error) {
	out := map[string]PluginTaskState{}
	orgID = strings.TrimSpace(orgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	targetID = strings.TrimSpace(targetID)
	if !ok || orgID == "" || targetID == "" {
		return out, nil
	}
	err := d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, plugin_id, target_id, task_id, done, resolution_note, updated_by, updated_by_kind, updated_at, updated_unix
			FROM plugin_task_states
			WHERE org_id = ? AND plugin_id = ? AND target_id = ?`),
			orgID, pluginID, targetID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var st PluginTaskState
			var doneInt int
			if err := rows.Scan(&st.OrgID, &st.PluginID, &st.TargetID, &st.TaskID, &doneInt, &st.ResolutionNote, &st.UpdatedBy, &st.UpdatedByKind, &st.UpdatedAt, &st.UpdatedUnix); err != nil {
				return err
			}
			st.Done = doneInt != 0
			out[st.TaskID] = st
		}
		return rows.Err()
	})
	return out, err
}

// ListPluginTaskStatesBatch returns target_id -> task_id -> PluginTaskState for a batch of targets.
func (d *DB) ListPluginTaskStatesBatch(ctx context.Context, orgID, pluginID string, targetIDs []string) map[string]map[string]PluginTaskState {
	out := map[string]map[string]PluginTaskState{}
	orgID = strings.TrimSpace(orgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	if d == nil || !ok || orgID == "" || len(targetIDs) == 0 {
		return out
	}
	dedup := dedupTrimmedStrings(targetIDs)
	if len(dedup) == 0 {
		return out
	}
	var ph strings.Builder
	args := make([]any, 0, len(dedup)+2)
	args = append(args, orgID, pluginID)
	for i, id := range dedup {
		if i > 0 {
			ph.WriteString(", ")
		}
		ph.WriteString("?")
		args = append(args, id)
	}
	_ = d.queryOrg(ctx, orgID, func(qx sqlExec) error {
		rows, err := qx.QueryContext(ctx, d.rebind(`
			SELECT org_id, plugin_id, target_id, task_id, done, resolution_note, updated_by, updated_by_kind, updated_at, updated_unix
			FROM plugin_task_states
			WHERE org_id = ? AND plugin_id = ? AND target_id IN (`+ph.String()+`)`), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var st PluginTaskState
			var doneInt int
			if err := rows.Scan(&st.OrgID, &st.PluginID, &st.TargetID, &st.TaskID, &doneInt, &st.ResolutionNote, &st.UpdatedBy, &st.UpdatedByKind, &st.UpdatedAt, &st.UpdatedUnix); err != nil {
				return err
			}
			st.Done = doneInt != 0
			m := out[st.TargetID]
			if m == nil {
				m = map[string]PluginTaskState{}
				out[st.TargetID] = m
			}
			m[st.TaskID] = st
		}
		return rows.Err()
	})
	return out
}

// SetPluginTaskState marks an identified plugin task as done or reopened with an optional redacted resolution note.
func (d *DB) SetPluginTaskState(ctx context.Context, docOrgID string, p Principal, pluginID, targetID, taskID string, done bool, resolutionNote string, viaMCP bool) (PluginTaskState, error) {
	docOrgID = strings.TrimSpace(docOrgID)
	pluginID, ok := ValidCollabPluginID(pluginID)
	targetID = strings.TrimSpace(targetID)
	taskID = cleanTaskIDToken(taskID)
	if !ok || docOrgID == "" || targetID == "" || taskID == "" {
		return PluginTaskState{}, ErrInvalidName
	}
	trimmedNote := strings.TrimSpace(resolutionNote)
	if utf8.RuneCountInString(trimmedNote) > MaxPluginResolutionRunes {
		return PluginTaskState{}, fmt.Errorf("resolution note exceeds %d character limit", MaxPluginResolutionRunes)
	}
	redactPII := d.OrgRedactPII(ctx, docOrgID)
	cleanNote := ""
	if trimmedNote != "" {
		cleanNote = contract.CleanMultilineTextPII(trimmedNote, MaxPluginResolutionRunes, redactPII)
	}
	actor, kind := PluginActorLabel(p, viaMCP)
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	nowUnix := now.UnixNano()
	doneInt := boolInt(done)

	if err := d.execOrg(ctx, docOrgID, `
		INSERT INTO plugin_task_states (org_id, plugin_id, target_id, task_id, done, resolution_note, updated_by, updated_by_kind, updated_at, updated_unix)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, plugin_id, target_id, task_id) DO UPDATE SET
			done = excluded.done,
			resolution_note = CASE WHEN excluded.done = 0 AND ? = '' THEN '' WHEN ? <> '' THEN excluded.resolution_note ELSE plugin_task_states.resolution_note END,
			updated_by = excluded.updated_by,
			updated_by_kind = excluded.updated_by_kind,
			updated_at = excluded.updated_at,
			updated_unix = excluded.updated_unix`,
		docOrgID, pluginID, targetID, taskID, doneInt, cleanNote, actor, kind, nowStr, nowUnix,
		cleanNote, cleanNote,
	); err != nil {
		return PluginTaskState{}, err
	}
	if p.OrgID == docOrgID {
		action := "plugin_task_done"
		if !done {
			action = "plugin_task_reopen"
		}
		_ = d.Audit(ctx, p, action, pluginID+":"+targetID, taskID, len(cleanNote))
	}
	states, _ := d.ListPluginTaskStates(ctx, docOrgID, pluginID, targetID)
	if saved, exists := states[taskID]; exists {
		return saved, nil
	}
	return PluginTaskState{
		OrgID:          docOrgID,
		PluginID:       pluginID,
		TargetID:       targetID,
		TaskID:         taskID,
		Done:           done,
		ResolutionNote: cleanNote,
		UpdatedBy:      actor,
		UpdatedByKind:  kind,
		UpdatedAt:      nowStr,
		UpdatedUnix:    nowUnix,
	}, nil
}

func dedupTrimmedStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
