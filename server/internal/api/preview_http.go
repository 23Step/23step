package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
	"github.com/23Step/23step/server/internal/preview"
)

type previewItem struct {
	at  time.Time
	src preview.Source
}

type previewCache struct {
	Fingerprint string   `json:"fingerprint"`
	MIME        string   `json:"mime"`
	Seqs        []int    `json:"seqs"`
	Kinds       []string `json:"kinds"`
	DurationMS  int      `json:"duration_ms"`
}

func (s *Server) stepPreview(w http.ResponseWriter, r *http.Request) {
	s.servePreview(w, r, false)
}

func (s *Server) stepPreviewThumb(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	width := preview.CardW
	if r.URL.Query().Get("w") == "1440" {
		width = preview.CardW2
	}
	png, err := s.ensureCardThumb(r.Context(), share.RunID, width)
	if err != nil {
		if err == errNotFound {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private")
	_, _ = w.Write(png)
}

func (s *Server) stepThumb(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq {
		http.NotFound(w, r)
		return
	}
	body, mime, err := s.ensureFrameThumb(r.Context(), share.RunID, r.URL.Query().Get("branch"), seq)
	if err != nil {
		if err == errNotFound {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	if mime == "" {
		mime = contract.ThumbContentType
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(body)
}

func (s *Server) stepTile(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 1 || seq > contract.MaxSeq {
		http.NotFound(w, r)
		return
	}
	width := preview.TileW
	if r.URL.Query().Get("w") == "720" {
		width = preview.TileW2
	}
	body, mime, err := s.ensureTile(r.Context(), share.RunID, r.URL.Query().Get("branch"), seq, width)
	if err != nil {
		if err == errNotFound {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	if mime == "" {
		mime = "image/jpeg"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private")
	_, _ = w.Write(body)
}

func (s *Server) stepPreviewFrame(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	rep, err := s.representativeFrameSource(r.Context(), share.RunID)
	if err != nil || len(rep.PNG) == 0 {
		if err != nil && err != errNotFound {
			s.fail(w, err)
			return
		}
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private")
	_, _ = w.Write(rep.PNG)
}

func (s *Server) servePreview(w http.ResponseWriter, r *http.Request, thumb bool) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	res, err := s.ensurePreview(r.Context(), share.RunID)
	if err != nil {
		if err == errNotFound {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private")
	if thumb {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(res.Thumb)
		return
	}
	mime := res.MIME
	if mime == "" {
		mime = "image/png"
	}
	w.Header().Set("Content-Type", mime)
	_, _ = w.Write(res.Image)
}

func (s *Server) ensurePreview(ctx context.Context, runID string) (preview.Result, error) {
	sources, err := s.previewSources(ctx, runID)
	if err != nil {
		return preview.Result{}, err
	}
	if len(sources) == 0 {
		return preview.Result{}, errNotFound
	}
	fp := preview.Fingerprint(sources, allIndexes(len(sources)))
	if cached, ok := s.readPreviewCache(ctx, runID, fp); ok {
		return cached, nil
	}
	res, err := preview.Build(sources)
	if err != nil {
		return preview.Result{}, err
	}
	res.Fingerprint = fp
	meta, _ := json.Marshal(previewCache{Fingerprint: fp, MIME: res.MIME, Seqs: res.Seqs, Kinds: res.Kinds, DurationMS: res.DurationMS})
	_ = s.store.PutBytes(ctx, contract.PreviewKey(runID), res.Image)
	_ = s.store.PutBytes(ctx, contract.PreviewThumbKey(runID), res.Thumb)
	_ = s.store.PutBytes(ctx, contract.PreviewMetaKey(runID), meta)
	return res, nil
}

func (s *Server) readPreviewCache(ctx context.Context, runID, fp string) (preview.Result, bool) {
	raw, err := s.store.GetBytes(ctx, contract.PreviewMetaKey(runID))
	if err != nil {
		return preview.Result{}, false
	}
	var meta previewCache
	if json.Unmarshal(raw, &meta) != nil || meta.Fingerprint != fp {
		return preview.Result{}, false
	}
	img, err := s.store.GetBytes(ctx, contract.PreviewKey(runID))
	if err != nil {
		return preview.Result{}, false
	}
	thumb, err := s.store.GetBytes(ctx, contract.PreviewThumbKey(runID))
	if err != nil {
		return preview.Result{}, false
	}
	mime := meta.MIME
	if mime == "" {
		mime = "image/png"
	}
	return preview.Result{Image: img, MIME: mime, Thumb: thumb, Seqs: meta.Seqs, Kinds: meta.Kinds, DurationMS: meta.DurationMS, Fingerprint: fp}, true
}

func (s *Server) previewSources(ctx context.Context, runID string) ([]preview.Source, error) {
	man, err := s.manifest(ctx, runID)
	if err != nil {
		return nil, err
	}
	var items []previewItem
	for _, f := range man.Frames {
		rc, err := s.openFrameResolved(ctx, runID, f.Branch, f.Seq)
		var png []byte
		if err == nil {
			png, _ = io.ReadAll(io.LimitReader(rc, 8<<20))
			rc.Close()
		}
		stamp := previewAt(f.Ts)
		spaceW, spaceH := man.ScreenW, man.ScreenH
		if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 {
			spaceW, spaceH = f.Monitor.W, f.Monitor.H
		}
		items = append(items, previewItem{at: stamp.at, src: preview.Source{
			Kind: "frame", Seq: f.Seq, Trigger: f.Trigger, PNG: png,
			X: f.X, Y: f.Y, ScreenW: spaceW, ScreenH: spaceH,
			AtMS: stamp.ms, HasAt: stamp.ok,
		}})
	}
	org := s.runOrgID(ctx, runID)
	if cmds, err := s.accounts.ListCommands(ctx, org, runID); err == nil {
		for _, c := range cmds {
			stamp := previewAt(c.StartedAt)
			items = append(items, previewItem{at: stamp.at, src: preview.Source{
				Kind: "command", Seq: c.Seq, Text: c.Command, AtMS: stamp.ms, HasAt: stamp.ok,
			}})
		}
	}
	if traces, err := s.accounts.ListTraceEvents(ctx, org, runID); err == nil {
		var tEntries []preview.TimelineEntry
		for _, ev := range traces {
			tEntries = append(tEntries, preview.TimelineEntry{
				Kind: ev.Kind, ID: ev.ID, Ts: ev.Ts, TsUnixNano: ev.TsUnix, DurationMS: ev.DurationMS,
				ToolName: ev.ToolName, Harness: ev.Harness, Model: ev.Model, Status: ev.Status,
				Text: ev.Text, Args: ev.Args, Result: ev.Result,
				InputTokens: ev.InputTokens, OutputTokens: ev.OutputTokens,
				CacheReadTokens: ev.CacheReadTokens, TotalTokens: ev.TotalTokens,
				Redacted: ev.Redacted, Truncated: ev.Truncated,
			})
		}
		for _, cell := range preview.BuildSheetCells(tEntries) {
			var at time.Time
			if cell.HasAt {
				at = time.UnixMilli(cell.AtMS).UTC()
			}
			items = append(items, previewItem{at: at, src: cell.Source})
		}
	}
	sortPreview(items)
	out := make([]preview.Source, len(items))
	for i := range items {
		out[i] = items[i].src
	}
	return out, nil
}

func parsePreviewTime(s string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return at
}

type previewStamp struct {
	at time.Time
	ms int64
	ok bool
}

func previewAt(s string) previewStamp {
	at := parsePreviewTime(s)
	if at.IsZero() {
		return previewStamp{}
	}
	return previewStamp{at: at, ms: at.UnixMilli(), ok: true}
}

func sortPreview(items []previewItem) {
	for i := 1; i < len(items); i++ {
		j := i
		for j > 0 && items[j].at.Before(items[j-1].at) {
			items[j], items[j-1] = items[j-1], items[j]
			j--
		}
	}
}

func allIndexes(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func (s *Server) warmPreview(ctx context.Context, runID string, man contract.Manifest) {
	if len(man.Frames) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if chosen := s.pickPreviewFrame(ctx, runID, man.Frames); chosen != nil {
		if _, _, terr := s.ensureFrameThumb(ctx, runID, chosen.Branch, chosen.Seq); terr != nil && terr != errNotFound {
			log.Printf("frame thumb %s/%d: %v", runID, chosen.Seq, terr)
		}
	}
}

type cardThumbMeta struct {
	Fingerprint string `json:"fingerprint"`
	Widths      []int  `json:"widths"`
}

func (s *Server) ensureCardThumb(ctx context.Context, runID string, width int) ([]byte, error) {
	rep, err := s.representativeFrameSource(ctx, runID)
	if err != nil {
		return nil, err
	}
	fp := preview.CardFingerprint(rep)
	if png, ok := s.readCardThumb(ctx, runID, fp, width); ok {
		return png, nil
	}
	png, err := preview.CardImage(rep, width)
	if err != nil {
		return nil, err
	}
	if len(png) == 0 {
		return nil, errNotFound
	}
	if err := s.store.PutBytes(ctx, contract.CardThumbKey(runID, width), png); err != nil {
		return png, nil
	}
	meta := cardThumbMeta{Fingerprint: fp}
	if raw, err := s.store.GetBytes(ctx, contract.CardMetaKey(runID)); err == nil {
		var prev cardThumbMeta
		if json.Unmarshal(raw, &prev) == nil && prev.Fingerprint == fp {
			meta.Widths = prev.Widths
		}
	}
	seen := false
	for _, w := range meta.Widths {
		if w == width {
			seen = true
			break
		}
	}
	if !seen {
		meta.Widths = append(meta.Widths, width)
	}
	if raw, err := json.Marshal(meta); err == nil {
		_ = s.store.PutBytes(ctx, contract.CardMetaKey(runID), raw)
	}
	return png, nil
}

type tileCacheItem struct {
	Fingerprint string `json:"fingerprint"`
	MIME        string `json:"mime"`
}

type tileCacheMeta struct {
	Items map[string]tileCacheItem `json:"items"`
}

func tileCacheID(branch string, seq, width int) string {
	if branch == "" || branch == "main" {
		branch = "main"
	}
	return branch + "/" + strconv.Itoa(seq) + "/" + strconv.Itoa(width)
}

func (s *Server) ensureTile(ctx context.Context, runID, branch string, seq, width int) ([]byte, string, error) {
	if body, mime, ok := s.readTileFast(ctx, runID, branch, seq, width); ok {
		return body, mime, nil
	}
	man, err := s.cachedManifestForRunID(ctx, runID)
	if err != nil {
		return nil, "", err
	}
	var frame *contract.StoredFrame
	for i := range man.Frames {
		f := &man.Frames[i]
		if f.Seq != seq || !sameBranch(f.Branch, branch) {
			continue
		}
		frame = f
		break
	}
	if frame == nil {
		return nil, "", errNotFound
	}
	rc, err := s.openFrameResolved(ctx, runID, frame.Branch, frame.Seq)
	if err != nil {
		return nil, "", err
	}
	png, readErr := io.ReadAll(io.LimitReader(rc, 8<<20))
	rc.Close()
	if readErr != nil {
		return nil, "", readErr
	}
	if len(png) == 0 {
		return nil, "", errNotFound
	}
	spaceW, spaceH := man.ScreenW, man.ScreenH
	if frame.Monitor != nil && frame.Monitor.W > 0 && frame.Monitor.H > 0 {
		spaceW, spaceH = frame.Monitor.W, frame.Monitor.H
	}
	src := preview.Source{
		Kind: "frame", Seq: frame.Seq, Trigger: frame.Trigger, PNG: png,
		X: frame.X, Y: frame.Y, ScreenW: spaceW, ScreenH: spaceH,
	}
	fp := preview.CardFingerprint(src)
	if body, mime, ok := s.readTile(ctx, runID, branch, seq, width, fp); ok {
		return body, mime, nil
	}
	body, mime, err := preview.TileImage(src, width)
	if err != nil {
		return nil, "", err
	}
	if len(body) == 0 {
		return nil, "", errNotFound
	}
	if err := s.store.PutBytes(ctx, contract.TileKey(runID, branch, seq, width), body); err != nil {
		return body, mime, nil
	}
	unlockTile := s.tileMu.lock(runID)
	meta := tileCacheMeta{Items: map[string]tileCacheItem{}}
	if raw, err := s.store.GetBytes(ctx, contract.TileMetaKey(runID)); err == nil {
		var prev tileCacheMeta
		if json.Unmarshal(raw, &prev) == nil && prev.Items != nil {
			meta.Items = prev.Items
		}
	}
	meta.Items[tileCacheID(branch, seq, width)] = tileCacheItem{Fingerprint: fp, MIME: mime}
	if raw, err := json.Marshal(meta); err == nil {
		_ = s.store.PutBytes(ctx, contract.TileMetaKey(runID), raw)
	}
	unlockTile()
	return body, mime, nil
}

func (s *Server) readTileFast(ctx context.Context, runID, branch string, seq, width int) ([]byte, string, bool) {
	raw, err := s.store.GetBytes(ctx, contract.TileMetaKey(runID))
	if err != nil {
		return nil, "", false
	}
	var meta tileCacheMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Items == nil {
		return nil, "", false
	}
	item, ok := meta.Items[tileCacheID(branch, seq, width)]
	if !ok || item.Fingerprint == "" || item.MIME == "" {
		return nil, "", false
	}
	body, err := s.store.GetBytes(ctx, contract.TileKey(runID, branch, seq, width))
	if err != nil || len(body) == 0 {
		return nil, "", false
	}
	return body, item.MIME, true
}

func (s *Server) readTile(ctx context.Context, runID, branch string, seq, width int, fp string) ([]byte, string, bool) {
	raw, err := s.store.GetBytes(ctx, contract.TileMetaKey(runID))
	if err != nil {
		return nil, "", false
	}
	var meta tileCacheMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Items == nil {
		return nil, "", false
	}
	item, ok := meta.Items[tileCacheID(branch, seq, width)]
	if !ok || item.Fingerprint != fp || item.MIME == "" {
		return nil, "", false
	}
	body, err := s.store.GetBytes(ctx, contract.TileKey(runID, branch, seq, width))
	if err != nil || len(body) == 0 {
		return nil, "", false
	}
	return body, item.MIME, true
}

type sheetItem struct {
	N               int      `json:"n"`
	Seqs            []int    `json:"seqs"`
	Kinds           []string `json:"kinds,omitempty"`
	Labels          []string `json:"labels,omitempty"`
	TimelineIndexes []int    `json:"timeline_indexes,omitempty"`
	URL             string   `json:"url"`
	Width           int      `json:"width"`
	Height          int      `json:"height"`
	Bytes           int      `json:"bytes"`
}

func (s *Server) runOrgID(ctx context.Context, runID string) string {
	if run, err := s.cachedStoredRun(ctx, runID); err == nil && run.OrgID != "" {
		return run.OrgID
	}
	return ""
}

func (s *Server) stepSheets(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	cells, err := s.runSheetCells(r.Context(), share.RunID)
	if err != nil {
		s.fail(w, err)
		return
	}
	count := preview.SheetCount(len(cells))
	items := make([]sheetItem, 0, count)
	for n := 1; n <= count; n++ {
		body, _, slice, err := s.ensureSheet(r.Context(), share.RunID, cells, n, preview.SheetW)
		if err != nil {
			s.fail(w, err)
			return
		}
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
		items = append(items, sheetItem{
			N: n, Seqs: seqs, Kinds: kinds, Labels: labels, TimelineIndexes: tIdx,
			URL:   "/s/" + share.ShareID + "/sheets/" + strconv.Itoa(n),
			Width: preview.SheetW, Height: preview.SheetH, Bytes: len(body),
		})
	}
	w.Header().Set("Cache-Control", "private")
	writeJSON(w, http.StatusOK, map[string]any{"count": count, "sheets": items})
}

func (s *Server) stepSheet(w http.ResponseWriter, r *http.Request) {
	share, _, ok := s.permit(w, r, r.PathValue("id"), false, false)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 1 {
		http.NotFound(w, r)
		return
	}
	cells, err := s.runSheetCells(r.Context(), share.RunID)
	if err != nil {
		s.fail(w, err)
		return
	}
	width := preview.SheetW
	if r.URL.Query().Get("w") == strconv.Itoa(preview.SheetPhoneW) {
		width = preview.SheetPhoneW
	}
	body, mime, _, err := s.ensureSheet(r.Context(), share.RunID, cells, n, width)
	if err != nil {
		if err == errNotFound {
			http.NotFound(w, r)
			return
		}
		s.fail(w, err)
		return
	}
	if mime == "" {
		mime = "image/webp"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private")
	_, _ = w.Write(body)
}

func (s *Server) runSheetCells(ctx context.Context, runID string) ([]preview.Cell, error) {
	man, err := s.manifest(ctx, runID)
	if err != nil {
		return nil, err
	}
	org := s.runOrgID(ctx, runID)
	cmds, err := s.accounts.ListCommands(ctx, org, runID)
	if err != nil {
		return nil, err
	}
	traces, err := s.accounts.ListTraceEvents(ctx, org, runID)
	if err != nil {
		return nil, err
	}
	entries := make([]preview.TimelineEntry, 0, len(man.Frames)+len(cmds)+len(traces))
	for _, f := range man.Frames {
		spaceW, spaceH := man.ScreenW, man.ScreenH
		if f.Monitor != nil && f.Monitor.W > 0 && f.Monitor.H > 0 {
			spaceW, spaceH = f.Monitor.W, f.Monitor.H
		}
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
			Trigger: f.Trigger, X: f.X, Y: f.Y, ScreenW: spaceW, ScreenH: spaceH, Mark: mark,
		})
	}
	for _, c := range cmds {
		dur := int64(0)
		if c.DurationMS != nil {
			dur = int64(*c.DurationMS)
		}
		entries = append(entries, preview.TimelineEntry{
			Kind: "command", Branch: c.BranchID, Seq: c.Seq, Ts: c.StartedAt,
			Command: c.Command, Cwd: c.Cwd, Shell: c.Shell, ExitCode: c.ExitCode,
			DurationMS: dur, Note: c.Note, Redacted: c.Redacted, Truncated: c.Truncated,
		})
	}
	for _, ev := range traces {
		entries = append(entries, preview.TimelineEntry{
			Kind: ev.Kind, ID: ev.ID, Ts: ev.Ts, TsUnixNano: ev.TsUnix, DurationMS: ev.DurationMS,
			ToolName: ev.ToolName, Harness: ev.Harness, Status: ev.Status,
			Text: ev.Text, Args: ev.Args, Result: ev.Result,
			Redacted: ev.Redacted, Truncated: ev.Truncated,
		})
	}
	return preview.BuildSheetCells(entries), nil
}

func (s *Server) ensureSheet(ctx context.Context, runID string, allCells []preview.Cell, n, width int) ([]byte, string, []preview.Cell, error) {
	count := preview.SheetCount(len(allCells))
	if n < 1 || n > count {
		return nil, "", nil, errNotFound
	}
	unlockSheet := s.sheetMu.lock(runID)
	defer unlockSheet()
	start := (n - 1) * preview.FramesPerSheet
	end := start + preview.FramesPerSheet
	if end > len(allCells) {
		end = len(allCells)
	}
	cells := make([]preview.Cell, end-start)
	copy(cells, allCells[start:end])
	for i := range cells {
		if cells[i].Kind != "frame" || len(cells[i].PNG) > 0 {
			continue
		}
		rc, err := s.openFrameResolved(ctx, runID, cells[i].Branch, cells[i].Seq)
		if err != nil {
			return nil, "", nil, err
		}
		png, readErr := io.ReadAll(io.LimitReader(rc, 8<<20))
		rc.Close()
		if readErr != nil {
			return nil, "", nil, readErr
		}
		cells[i].PNG = png
	}
	fp := sheetFingerprint(cells)
	if body, mime, ok := s.readSheet(ctx, runID, n, width, fp); ok {
		return body, mime, cells, nil
	}
	body, mime, err := preview.Sheet(cells, width)
	if err != nil {
		return nil, "", nil, err
	}
	if len(body) == 0 {
		return nil, "", nil, errNotFound
	}
	if err := s.store.PutBytes(ctx, contract.SheetKey(runID, n, width), body); err != nil {
		return body, mime, cells, nil
	}
	meta := tileCacheMeta{Items: map[string]tileCacheItem{}}
	if raw, err := s.store.GetBytes(ctx, contract.SheetMetaKey(runID)); err == nil {
		var prev tileCacheMeta
		if json.Unmarshal(raw, &prev) == nil && prev.Items != nil {
			meta.Items = prev.Items
		}
	}
	meta.Items[strconv.Itoa(n)+"/"+strconv.Itoa(width)] = tileCacheItem{Fingerprint: fp, MIME: mime}
	if raw, err := json.Marshal(meta); err == nil {
		_ = s.store.PutBytes(ctx, contract.SheetMetaKey(runID), raw)
	}
	return body, mime, cells, nil
}

func sheetFingerprint(cells []preview.Cell) string {
	h := sha256.New()
	for _, c := range cells {
		h.Write([]byte(preview.CardFingerprint(c.Source)))
		h.Write([]byte(c.Title))
		h.Write([]byte{0})
		h.Write([]byte(c.Mark))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Server) readSheet(ctx context.Context, runID string, n, width int, fp string) ([]byte, string, bool) {
	raw, err := s.store.GetBytes(ctx, contract.SheetMetaKey(runID))
	if err != nil {
		return nil, "", false
	}
	var meta tileCacheMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Items == nil {
		return nil, "", false
	}
	item, ok := meta.Items[strconv.Itoa(n)+"/"+strconv.Itoa(width)]
	if !ok || item.Fingerprint != fp || item.MIME == "" {
		return nil, "", false
	}
	body, err := s.store.GetBytes(ctx, contract.SheetKey(runID, n, width))
	if err != nil || len(body) == 0 {
		return nil, "", false
	}
	return body, item.MIME, true
}

func sameBranch(a, b string) bool {
	if a == "" || a == "main" {
		a = "main"
	}
	if b == "" || b == "main" {
		b = "main"
	}
	return a == b
}

func (s *Server) readCardThumb(ctx context.Context, runID, fp string, width int) ([]byte, bool) {
	raw, err := s.store.GetBytes(ctx, contract.CardMetaKey(runID))
	if err != nil {
		return nil, false
	}
	var meta cardThumbMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Fingerprint != fp {
		return nil, false
	}
	have := false
	for _, w := range meta.Widths {
		if w == width {
			have = true
			break
		}
	}
	if !have {
		return nil, false
	}
	png, err := s.store.GetBytes(ctx, contract.CardThumbKey(runID, width))
	if err != nil || len(png) == 0 {
		return nil, false
	}
	return png, true
}
