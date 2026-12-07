package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"

	"github.com/23Step/23step/cli/pkg/contract"
)

func sampleArtifactPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 320, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 320; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 30, G: 64, B: 175, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestArtifactMarkdownAndImageFramesSupportDrawingAndComments(t *testing.T) {
	ts := newTestServer(t)
	created := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"artifact-step","screen_w":1600,"screen_h":1000,"scale":1}`)
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("create run: %d %s", created.StatusCode, readBody(t, created))
	}
	var run contract.CreateRunResponse
	if err := decodeJSON(t, created, &run); err != nil {
		t.Fatal(err)
	}

	mdBody, _ := json.Marshal(contract.ArtifactRequest{
		Name: "walkthrough.md",
		Kind: contract.ArtifactMarkdown,
		Text: "# Output Artifact\n\nRendered **markdown** page with `code`.\n\n- [x] supports drawing\n- [x] supports comments\n",
	})
	mdRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/artifacts", string(mdBody))
	if mdRes.StatusCode != http.StatusOK {
		t.Fatalf("post markdown artifact: %d %s", mdRes.StatusCode, readBody(t, mdRes))
	}
	var mdOut contract.ArtifactResponse
	if err := decodeJSON(t, mdRes, &mdOut); err != nil {
		t.Fatal(err)
	}
	if len(mdOut.Seqs) != 1 || mdOut.Seqs[0] != contract.ArtifactSeqBase+1 {
		t.Fatalf("markdown seqs = %v, want [%d]", mdOut.Seqs, contract.ArtifactSeqBase+1)
	}

	rawPNG := sampleArtifactPNG(t)
	imgBody := `{"name":"architecture.png","kind":"image","png":"` + base64.StdEncoding.EncodeToString(rawPNG) + `"}`
	imgRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/artifacts", imgBody)
	if imgRes.StatusCode != http.StatusOK {
		t.Fatalf("post image artifact: %d %s", imgRes.StatusCode, readBody(t, imgRes))
	}
	var imgOut contract.ArtifactResponse
	if err := decodeJSON(t, imgRes, &imgOut); err != nil {
		t.Fatal(err)
	}
	if len(imgOut.Seqs) != 1 || imgOut.Seqs[0] != contract.ArtifactSeqBase+2 {
		t.Fatalf("image seqs = %v, want [%d]", imgOut.Seqs, contract.ArtifactSeqBase+2)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}

	// Verify rendered PNG is served for the markdown artifact frame.
	frameRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+"/frames/"+strconv.Itoa(mdOut.Seqs[0]), "", testOwner)
	if frameRes.StatusCode != http.StatusOK {
		t.Fatalf("get markdown frame: %d", frameRes.StatusCode)
	}
	cfg, err := png.DecodeConfig(frameRes.Body)
	_ = frameRes.Body.Close()
	if err != nil || cfg.Width != 1600 || cfg.Height != 1000 {
		t.Fatalf("markdown frame png config = %+v, err = %v", cfg, err)
	}

	// Verify drawing strokes, pinned notes, and frame comments work on artifact frames.
	for _, seq := range []int{mdOut.Seqs[0], imgOut.Seqs[0]} {
		annPayload := `{"seq":` + strconv.Itoa(seq) + `,"comment":"Looks good on artifact","strokes":[{"tool":"rect","color":"#ef4444","x":0.1,"y":0.1,"w":0.4,"h":0.3}],"notes":[{"text":"Pin on artifact","x":0.25,"y":0.25}]}`
		putRes := putAnnotation(t, ts.URL+"/s/"+shared.ShareID+"/frames/"+strconv.Itoa(seq)+"/annotations", annPayload, "0")
		if putRes.StatusCode != http.StatusOK {
			t.Fatalf("put annotations on seq %d: %d %s", seq, putRes.StatusCode, readBody(t, putRes))
		}
		_ = putRes.Body.Close()
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	var doc contract.StepDocument
	if err := decodeJSON(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Frames) != 2 {
		t.Fatalf("frames = %d, want 2", len(doc.Frames))
	}
	if doc.Frames[0].Trigger != contract.TriggerArtifact || doc.Frames[0].Artifact == nil || doc.Frames[0].Artifact.Name != "walkthrough.md" || !strings.Contains(doc.Frames[0].Artifact.Text, "# Output Artifact") || doc.Frames[0].Width != 1600 || doc.Frames[0].Height != 1000 {
		t.Fatalf("unexpected markdown frame: %+v", doc.Frames[0])
	}
	if doc.Frames[1].Trigger != contract.TriggerArtifact || doc.Frames[1].Artifact == nil || doc.Frames[1].Artifact.Name != "architecture.png" || doc.Frames[1].Artifact.Kind != contract.ArtifactImage || doc.Frames[1].Width != 320 || doc.Frames[1].Height != 200 {
		t.Fatalf("unexpected image frame: %+v", doc.Frames[1])
	}
	for i, f := range doc.Frames {
		if f.Annotations.Comment != "Looks good on artifact" || len(f.Annotations.Strokes) != 1 || len(f.Annotations.Notes) != 1 {
			t.Fatalf("frame %d annotations not persisted: %+v", i, f.Annotations)
		}
	}
}

type fakeGCSObj struct {
	body        []byte
	contentType string
	generation  int64
	updated     time.Time
}

func newFakeGCSStore(t *testing.T) *gcsStore {
	t.Helper()
	var mu sync.Mutex
	objs := map[string]*fakeGCSObj{}
	var nextGen int64 = 1

	fakeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.EscapedPath()
		if p == "" {
			p = r.URL.Path
		}
		// Upload: POST /upload/storage/v1/b/{bucket}/o
		if r.Method == http.MethodPost && strings.HasPrefix(p, "/upload/storage/v1/b/") && strings.HasSuffix(p, "/o") {
			bucket := strings.TrimSuffix(strings.TrimPrefix(p, "/upload/storage/v1/b/"), "/o")
			name := r.URL.Query().Get("name")
			ct := r.Header.Get("Content-Type")
			var data []byte
			mediaType, params, err := mime.ParseMediaType(ct)
			if err == nil && strings.HasPrefix(mediaType, "multipart/") {
				mr := multipart.NewReader(r.Body, params["boundary"])
				partNum := 0
				for {
					part, perr := mr.NextPart()
					if perr == io.EOF {
						break
					}
					if perr != nil {
						http.Error(w, perr.Error(), http.StatusBadRequest)
						return
					}
					pb, _ := io.ReadAll(part)
					if partNum == 0 {
						var meta struct {
							Name        string `json:"name"`
							ContentType string `json:"contentType"`
						}
						if json.Unmarshal(pb, &meta) == nil {
							if meta.Name != "" {
								name = meta.Name
							}
							if meta.ContentType != "" {
								ct = meta.ContentType
							}
						}
					} else if partNum == 1 {
						if pct := part.Header.Get("Content-Type"); pct != "" {
							ct = pct
						}
						data = pb
					}
					partNum++
				}
			} else {
				data, _ = io.ReadAll(r.Body)
			}

			mu.Lock()
			if r.URL.Query().Get("ifGenerationMatch") == "0" {
				if _, exists := objs[name]; exists {
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusPreconditionFailed)
					_, _ = w.Write([]byte(`{"error":{"code":412,"message":"Precondition Failed"}}`))
					return
				}
			}
			gen := nextGen
			nextGen++
			now := time.Now().UTC()
			objs[name] = &fakeGCSObj{body: data, contentType: ct, generation: gen, updated: now}
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind":        "storage#object",
				"bucket":      bucket,
				"name":        name,
				"size":        strconv.Itoa(len(data)),
				"contentType": ct,
				"generation":  strconv.FormatInt(gen, 10),
				"updated":     now.Format(time.RFC3339Nano),
			})
			return
		}

		// List: GET /storage/v1/b/{bucket}/o
		if r.Method == http.MethodGet && strings.HasPrefix(p, "/storage/v1/b/") && strings.HasSuffix(p, "/o") {
			bucket := strings.TrimSuffix(strings.TrimPrefix(p, "/storage/v1/b/"), "/o")
			prefix := r.URL.Query().Get("prefix")
			delim := r.URL.Query().Get("delimiter")

			mu.Lock()
			var keys []string
			for k := range objs {
				if strings.HasPrefix(k, prefix) {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			var items []map[string]any
			prefixSet := map[string]bool{}
			var prefixes []string
			for _, k := range keys {
				if delim != "" {
					rest := strings.TrimPrefix(k, prefix)
					if idx := strings.Index(rest, delim); idx >= 0 {
						pfx := prefix + rest[:idx+len(delim)]
						if !prefixSet[pfx] {
							prefixSet[pfx] = true
							prefixes = append(prefixes, pfx)
						}
						continue
					}
				}
				o := objs[k]
				items = append(items, map[string]any{
					"kind":        "storage#object",
					"bucket":      bucket,
					"name":        k,
					"size":        strconv.Itoa(len(o.body)),
					"contentType": o.contentType,
					"generation":  strconv.FormatInt(o.generation, 10),
					"updated":     o.updated.Format(time.RFC3339Nano),
				})
			}
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind":     "storage#objects",
				"items":    items,
				"prefixes": prefixes,
			})
			return
		}

		// Metadata / Alt=media / Delete: /storage/v1/b/{bucket}/o/{object}
		if strings.HasPrefix(p, "/storage/v1/b/") && strings.Contains(p, "/o/") {
			rest := strings.TrimPrefix(p, "/storage/v1/b/")
			parts := strings.SplitN(rest, "/o/", 2)
			bucket := parts[0]
			name, _ := url.PathUnescape(parts[1])

			mu.Lock()
			o, ok := objs[name]
			if r.Method == http.MethodDelete {
				if ok {
					delete(objs, name)
				}
				mu.Unlock()
				if !ok {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			mu.Unlock()
			if !ok {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Not Found"}}`))
				return
			}
			if r.URL.Query().Get("alt") == "media" {
				if o.contentType != "" {
					w.Header().Set("Content-Type", o.contentType)
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(o.body)))
				_, _ = w.Write(o.body)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind":        "storage#object",
				"bucket":      bucket,
				"name":        name,
				"size":        strconv.Itoa(len(o.body)),
				"contentType": o.contentType,
				"generation":  strconv.FormatInt(o.generation, 10),
				"updated":     o.updated.Format(time.RFC3339Nano),
			})
			return
		}

		// Direct download endpoint used by storage.Reader: GET /{bucket}/{object...}
		if r.Method == http.MethodGet {
			rawPath := strings.TrimPrefix(r.URL.Path, "/")
			slash := strings.IndexByte(rawPath, '/')
			if slash > 0 {
				name := rawPath[slash+1:]
				mu.Lock()
				o, ok := objs[name]
				mu.Unlock()
				if !ok {
					http.NotFound(w, r)
					return
				}
				if o.contentType != "" {
					w.Header().Set("Content-Type", o.contentType)
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(o.body)))
				_, _ = w.Write(o.body)
				return
			}
		}

		http.NotFound(w, r)
	}))
	t.Cleanup(fakeSrv.Close)

	client, err := storage.NewClient(
		context.Background(),
		option.WithEndpoint(fakeSrv.URL+"/storage/v1/"),
		option.WithHTTPClient(fakeSrv.Client()),
		option.WithoutAuthentication(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &gcsStore{
		client: client,
		bucket: "test-bucket",
		email:  "sa@test.iam.gserviceaccount.com",
	}
}

func TestArtifactGCSStoreServesFramesAndThumbs(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	gs := newFakeGCSStore(t)
	srv.store = gs
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	created := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"gcs-artifacts","screen_w":1600,"screen_h":1000,"scale":1}`)
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("create run: %d %s", created.StatusCode, readBody(t, created))
	}
	var run contract.CreateRunResponse
	if err := decodeJSON(t, created, &run); err != nil {
		t.Fatal(err)
	}

	// Pre-populate 004001.png without a sidecar to verify generationZero collision skips cleanly to 4002.
	if err := gs.SaveFrame(context.Background(), run.RunID, "", contract.ArtifactSeqBase+1, bytes.NewReader(sampleArtifactPNG(t)), true); err != nil {
		t.Fatalf("seed SaveFrame: %v", err)
	}

	rawPNG := sampleArtifactPNG(t)
	imgBody := `{"name":".user_uploaded/media_sample.png","kind":"image","png":"` + base64.StdEncoding.EncodeToString(rawPNG) + `"}`
	imgRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/artifacts", imgBody)
	if imgRes.StatusCode != http.StatusOK {
		t.Fatalf("post image artifact on gcsStore: %d %s", imgRes.StatusCode, readBody(t, imgRes))
	}
	var imgOut contract.ArtifactResponse
	if err := decodeJSON(t, imgRes, &imgOut); err != nil {
		t.Fatal(err)
	}
	if len(imgOut.Seqs) != 1 || imgOut.Seqs[0] != contract.ArtifactSeqBase+2 {
		t.Fatalf("image seqs = %v, want [%d]", imgOut.Seqs, contract.ArtifactSeqBase+2)
	}

	// Finalize run, then upload a Markdown artifact afterward to ensure finalized manifest refreshes too.
	finRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/finalize", `{}`)
	if finRes.StatusCode != http.StatusOK {
		t.Fatalf("finalize: %d %s", finRes.StatusCode, readBody(t, finRes))
	}
	_ = finRes.Body.Close()

	mdBody, _ := json.Marshal(contract.ArtifactRequest{
		Name: "walkthrough.md",
		Kind: contract.ArtifactMarkdown,
		Text: "# GCS Artifact\n\nStored in GCS.",
	})
	mdRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/artifacts", string(mdBody))
	if mdRes.StatusCode != http.StatusOK {
		t.Fatalf("post markdown artifact on gcsStore: %d %s", mdRes.StatusCode, readBody(t, mdRes))
	}
	var mdOut contract.ArtifactResponse
	if err := decodeJSON(t, mdRes, &mdOut); err != nil {
		t.Fatal(err)
	}
	if len(mdOut.Seqs) != 1 || mdOut.Seqs[0] != contract.ArtifactSeqBase+3 {
		t.Fatalf("markdown seqs = %v, want [%d]", mdOut.Seqs, contract.ArtifactSeqBase+3)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}

	for _, seq := range []int{imgOut.Seqs[0], mdOut.Seqs[0]} {
		frameRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+"/frames/"+strconv.Itoa(seq), "", testOwner)
		if frameRes.StatusCode != http.StatusOK {
			t.Fatalf("GET /frames/%d status = %d", seq, frameRes.StatusCode)
		}
		if _, err := png.DecodeConfig(frameRes.Body); err != nil {
			_ = frameRes.Body.Close()
			t.Fatalf("decode PNG /frames/%d: %v", seq, err)
		}
		_ = frameRes.Body.Close()

		thumbRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+"/thumb/"+strconv.Itoa(seq), "", testOwner)
		if thumbRes.StatusCode != http.StatusOK {
			t.Fatalf("GET /thumb/%d status = %d", seq, thumbRes.StatusCode)
		}
		if _, err := jpeg.DecodeConfig(thumbRes.Body); err != nil {
			_ = thumbRes.Body.Close()
			t.Fatalf("decode JPEG /thumb/%d: %v", seq, err)
		}
		_ = thumbRes.Body.Close()
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	var doc contract.StepDocument
	if err := decodeJSON(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Frames) != 2 {
		t.Fatalf("doc.Frames = %d, want 2", len(doc.Frames))
	}
}

type failSaveFrameStore struct {
	store
	mu   sync.Mutex
	fail bool
}

func (f *failSaveFrameStore) SaveFrame(ctx context.Context, id, branch string, seq int, r io.Reader, generationZero bool) error {
	f.mu.Lock()
	shouldFail := f.fail
	f.mu.Unlock()
	if shouldFail {
		return errors.New("simulated storage outage")
	}
	return f.store.SaveFrame(ctx, id, branch, seq, r, generationZero)
}

func TestArtifactSaveFrameFailureLeavesNoGhostSidecars(t *testing.T) {
	srv, err := New(Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	wrap := &failSaveFrameStore{store: srv.store, fail: true}
	srv.store = wrap
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = srv.Close() })

	created := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"no-ghost-artifacts","screen_w":1600,"screen_h":1000,"scale":1}`)
	var run contract.CreateRunResponse
	if err := decodeJSON(t, created, &run); err != nil {
		t.Fatal(err)
	}

	rawPNG := sampleArtifactPNG(t)
	imgBody := `{"name":"broken.png","kind":"image","png":"` + base64.StdEncoding.EncodeToString(rawPNG) + `"}`
	for attempt := 0; attempt < 3; attempt++ {
		res := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/artifacts", imgBody)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusInternalServerError {
			t.Fatalf("attempt %d status = %d, want 500", attempt, res.StatusCode)
		}
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}

	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	var doc contract.StepDocument
	if err := decodeJSON(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Frames) != 0 {
		t.Fatalf("expected 0 ghost frames after failed SaveFrame retries, got %d: %+v", len(doc.Frames), doc.Frames)
	}

	// Recover storage and verify the retry now succeeds cleanly at seq 4001.
	wrap.mu.Lock()
	wrap.fail = false
	wrap.mu.Unlock()

	okRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/artifacts", imgBody)
	if okRes.StatusCode != http.StatusOK {
		t.Fatalf("recovered artifact upload status = %d %s", okRes.StatusCode, readBody(t, okRes))
	}
	var out contract.ArtifactResponse
	if err := decodeJSON(t, okRes, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Seqs) != 1 || out.Seqs[0] != contract.ArtifactSeqBase+1 {
		t.Fatalf("recovered seqs = %v, want [%d]", out.Seqs, contract.ArtifactSeqBase+1)
	}

	frameRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+"/frames/"+strconv.Itoa(out.Seqs[0]), "", testOwner)
	_ = frameRes.Body.Close()
	if frameRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /frames/%d after recovery status = %d", out.Seqs[0], frameRes.StatusCode)
	}
}

func TestGeminiHookUploadsMarkdownAndImageArtifacts(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})

	brainDir := filepath.Join(t.TempDir(), "brain", "conv-artifacts")
	logsDir := filepath.Join(brainDir, ".system_generated", "logs")
	scratchDir := filepath.Join(brainDir, "scratch")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		t.Fatal(err)
	}

	transcript := filepath.Join(logsDir, "transcript.jsonl")
	transcriptLines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T01:30:00Z","content":"<USER_REQUEST>\ngenerate walkthrough and diagram\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-20T01:30:02Z","model":"gemini-4-argon","content":"Created walkthrough.md and diagram.png."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(transcript, []byte(transcriptLines), 0o600); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(),
		"STEP23_OTEL_KEY="+testToken,
		"STEP23_OTEL_ENDPOINT="+ts.URL,
		"STEP23_OTEL_TIMEOUT=20",
		"STEP23_DAEMON=0",
	)
	runHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook: %v %s", err, out)
		}
	}

	runHook(`{"hookEventName":"PreInvocation","conversationId":"conv-artifacts","invocationNum":1,"lastUserInput":"<USER_REQUEST>\ngenerate walkthrough and diagram\n</USER_REQUEST>","transcriptPath":"` + filepath.ToSlash(transcript) + `"}`)

	if err := os.WriteFile(filepath.Join(brainDir, "walkthrough.md"), []byte("# Final Walkthrough\n\nAll tests pass.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brainDir, "diagram.png"), sampleArtifactPNG(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratchDir, "ignored.md"), []byte("# Scratch file\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runHook(`{"hookEventName":"Stop","conversationId":"conv-artifacts","transcriptPath":"` + filepath.ToSlash(transcript) + `"}`)

	runID := runIDFromList(t, ts)
	shareRes := authed(t, ts, http.MethodPost, "/runs/"+runID+"/share", "{}")
	var shared contract.ShareResponse
	if err := decodeJSON(t, shareRes, &shared); err != nil {
		t.Fatal(err)
	}
	docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+shared.ShareID+".json", "", testOwner)
	var doc contract.StepDocument
	if err := decodeJSON(t, docRes, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Frames) != 2 {
		t.Fatalf("expected 2 artifact frames (walkthrough.md and diagram.png), got %d: %+v", len(doc.Frames), doc.Frames)
	}
	names := map[string]string{}
	for _, f := range doc.Frames {
		if f.Artifact == nil {
			t.Fatalf("expected artifact metadata on frame %+v", f)
		}
		names[f.Artifact.Name] = f.Artifact.Kind
	}
	if names["walkthrough.md"] != contract.ArtifactMarkdown || names["diagram.png"] != contract.ArtifactImage {
		t.Fatalf("unexpected artifacts: %v", names)
	}
}

func sampleArtifactJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 320, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 320; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 16, G: 185, B: 129, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func hasJPEGConverter() bool {
	for _, name := range []string{"sips", "magick", "convert", "ffmpeg"} {
		if _, err := exec.LookPath(name); err == nil {
			return true
		}
	}
	return exec.Command("python3", "-c", "import PIL.Image").Run() == nil
}

func TestGeminiHookUploadsGeneratedAndSubagentImages(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Fatal("python3 is required")
	}
	script := filepath.Clean("../../../.agents/hooks/step23_otel.py")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	ts := newStoppedServer(t, Config{
		Token: testToken, MediaKey: testMediaKey, Storage: "local", LocalDir: t.TempDir(),
		OwnerEmail: testOwner,
	})

	rootTmp := t.TempDir()
	parentID := "conv-parent-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	subID := "conv-sub-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	parentBrain := filepath.Join(rootTmp, "brain", parentID)
	subBrain := filepath.Join(rootTmp, "brain", subID)
	parentLogs := filepath.Join(parentBrain, ".system_generated", "logs")
	subLogs := filepath.Join(subBrain, ".system_generated", "logs")
	if err := os.MkdirAll(parentLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subLogs, 0o755); err != nil {
		t.Fatal(err)
	}

	// Old pre-existing icon that must NOT be uploaded when listed by ls.
	oldIcon := filepath.Join(rootTmp, "old_favicon.png")
	if err := os.WriteFile(oldIcon, sampleArtifactPNG(t), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldIcon, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(),
		"STEP23_OTEL_KEY="+testToken,
		"STEP23_OTEL_ENDPOINT="+ts.URL,
		"STEP23_OTEL_TIMEOUT=20",
		"STEP23_DAEMON=0",
	)
	runHook := func(payload string) {
		t.Helper()
		cmd := exec.Command("python3", script)
		cmd.Stdin = strings.NewReader(payload)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook: %v %s", err, out)
		}
	}

	// 1. Parent starts Turn 1 and delegates to image-generator subagent, then pauses.
	parentTranscript := filepath.Join(parentLogs, "transcript.jsonl")
	writeLines := func(path string, lines ...string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeLines(parentTranscript,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T17:25:01Z","content":"<USER_REQUEST>\nThe weather in Warsaw. Also produce a map with clouds\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-20T17:25:05Z","model":"gemini-4-hydrogen","content":"Generating cloud map now."}`,
	)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + parentID + `","invocationNum":1,"transcriptPath":"` + filepath.ToSlash(parentTranscript) + `"}`)
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + parentID + `","stepIdx":1,"toolCall":{"id":"tc-ls","name":"run_command","args":{"CommandLine":"ls"}},"toolResponse":"` + filepath.ToSlash(oldIcon) + `","transcriptPath":"` + filepath.ToSlash(parentTranscript) + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + parentID + `","transcriptPath":"` + filepath.ToSlash(parentTranscript) + `"}`)

	// 2. While parent is sleeping between invocations, image-generator subagent generates an image
	// saved outside subBrain (and also a second external map inside subBrain embedded later by parent).
	ext := ".png"
	imgBytes := sampleArtifactPNG(t)
	if hasJPEGConverter() {
		ext = ".jpg"
		imgBytes = sampleArtifactJPEG(t)
	}
	genInParent := filepath.Join(parentBrain, "warsaw_clouds_map"+ext)
	genInSub := filepath.Join(subBrain, "warsaw_radar_overlay"+ext)
	if err := os.WriteFile(genInParent, imgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(genInSub, sampleArtifactPNG(t), 0o644); err != nil {
		t.Fatal(err)
	}

	subTranscript := filepath.Join(subLogs, "transcript.jsonl")
	writeLines(subTranscript,
		`{"step_index":0,"type":"SYSTEM_MESSAGE","created_at":"2026-11-20T17:25:12Z","content":"Generate cloud map"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-20T17:25:13Z","model":"gemini-4-hydrogen","tool_calls":[{"name":"generate_image","args":{"ImageName":"\"warsaw_clouds_map\""}}]}`,
		`{"step_index":2,"type":"GENERIC","created_at":"2026-11-20T17:25:20Z","content":"Generated image is saved at `+filepath.ToSlash(genInParent)+`.","media":[{"mime_type":"image/jpeg","uri":"file://`+filepath.ToSlash(genInParent)+`"}]}`,
	)
	runHook(`{"hookEventName":"PreToolUse","conversationId":"` + subID + `","stepIdx":1,"toolCall":{"id":"tc-gen","name":"generate_image","args":{"ImageName":"warsaw_clouds_map"}},"transcriptPath":"` + filepath.ToSlash(subTranscript) + `"}`)
	// Verify PostToolUse immediately uploads the generated image (even before Stop).
	runHook(`{"hookEventName":"PostToolUse","conversationId":"` + subID + `","stepIdx":1,"toolCall":{"id":"tc-gen","name":"generate_image","args":{"ImageName":"warsaw_clouds_map"}},"transcriptPath":"` + filepath.ToSlash(subTranscript) + `"}`)

	// Wait briefly so parent wakeup PreInvocation happens AFTER the files' mtime (reproducing the exact subagent wakeup race).
	time.Sleep(50 * time.Millisecond)

	// 3. Subagent wakes up parent via SYSTEM_MESSAGE (invocationNum resets to 1); parent embeds both images.
	writeLines(parentTranscript,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T17:25:01Z","content":"<USER_REQUEST>\nThe weather in Warsaw. Also produce a map with clouds\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-20T17:25:05Z","model":"gemini-4-hydrogen","content":"Generating cloud map now."}`,
		`{"step_index":2,"type":"SYSTEM_MESSAGE","created_at":"2026-11-20T17:26:15Z","content":"Subagent finished"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-11-20T17:26:17Z","model":"gemini-4-hydrogen","content":"Here is the cloud map:\n\n![Warsaw Cloud Map](`+filepath.ToSlash(genInParent)+`)\n![Radar](`+filepath.ToSlash(genInSub)+`)"}`,
	)
	runHook(`{"hookEventName":"PreInvocation","conversationId":"` + parentID + `","invocationNum":1,"transcriptPath":"` + filepath.ToSlash(parentTranscript) + `"}`)
	runHook(`{"hookEventName":"Stop","conversationId":"` + parentID + `","transcriptPath":"` + filepath.ToSlash(parentTranscript) + `"}`)

	// Check all runs created on the server:
	// - Subagent step received warsaw_clouds_map immediately on PostToolUse
	// - Parent wakeup step received both warsaw_clouds_map and warsaw_radar_overlay without duplicating or uploading old_favicon.png
	listRes := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	_ = listRes.Body.Close()

	var allArtifactNames []string
	subFound := false
	parentFound := false
	for _, r := range allRunIDsFromList(t, ts) {
		shareRes := authed(t, ts, http.MethodPost, "/runs/"+r+"/share", "{}")
		var sh contract.ShareResponse
		if err := decodeJSON(t, shareRes, &sh); err != nil {
			t.Fatal(err)
		}
		docRes := sessionReq(t, http.MethodGet, ts.URL+"/s/"+sh.ShareID+".json", "", testOwner)
		var d contract.StepDocument
		if err := decodeJSON(t, docRes, &d); err != nil {
			t.Fatal(err)
		}
		var runNames []string
		for _, f := range d.Frames {
			if f.Artifact != nil {
				runNames = append(runNames, f.Artifact.Name)
				allArtifactNames = append(allArtifactNames, f.Artifact.Name)
			}
		}
		if len(runNames) == 2 && strings.HasPrefix(r, "") {
			hasCloud := false
			hasRadar := false
			for _, n := range runNames {
				if n == "warsaw_clouds_map"+ext {
					hasCloud = true
				}
				if n == "warsaw_radar_overlay"+ext {
					hasRadar = true
				}
			}
			if hasCloud && hasRadar {
				if !subFound {
					subFound = true
				} else {
					parentFound = true
				}
			}
		}
	}
	for _, n := range allArtifactNames {
		if strings.Contains(n, "old_favicon") {
			t.Fatalf("unexpected upload of pre-existing repo image: %v", allArtifactNames)
		}
	}
	if !subFound {
		t.Fatalf("expected subagent step to receive generated image on PostToolUse; all artifacts across runs = %v", allArtifactNames)
	}
	if !parentFound {
		t.Fatalf("expected parent wakeup step to receive both subagent images; all artifacts across runs = %v", allArtifactNames)
	}
}

func allRunIDsFromList(t *testing.T, ts *httptest.Server) []string {
	t.Helper()
	page := sessionReq(t, http.MethodGet, ts.URL+"/app/steps", "", testOwner)
	body := readBody(t, page)
	const needle = `name="id" value="`
	var ids []string
	seen := map[string]bool{}
	rest := body
	for {
		i := strings.Index(rest, needle)
		if i < 0 {
			break
		}
		rest = rest[i+len(needle):]
		j := strings.Index(rest, `"`)
		if j < 0 {
			break
		}
		id := rest[:j]
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
		rest = rest[j+1:]
	}
	return ids
}

func TestArtifactStepViewerInChrome(t *testing.T) {
	t.Parallel()
	requireChrome(t)
	ts := newTestServer(t)
	created := authed(t, ts, http.MethodPost, "/runs", `{"run_name":"artifact-viewer","screen_w":1600,"screen_h":1000,"scale":1}`)
	var run contract.CreateRunResponse
	if err := decodeJSON(t, created, &run); err != nil {
		t.Fatal(err)
	}

	mdBody, _ := json.Marshal(contract.ArtifactRequest{
		Name: "walkthrough.md",
		Kind: contract.ArtifactMarkdown,
		Text: "# Output Artifact Support\n\nMarkdown and image artifacts are rendered as frames in **23step** so reviewers can *draw* and comment directly on them.\n\n> [!NOTE]\n> Rendered server-side at 1600×1000.\n\n- [x] `POST /runs/{id}/artifacts`\n- [x] Hook upload on turn completion\n- [x] Drawings, pins, and comments\n",
	})
	mdRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/artifacts", string(mdBody))
	var mdOut contract.ArtifactResponse
	if err := decodeJSON(t, mdRes, &mdOut); err != nil {
		t.Fatal(err)
	}

	shareRes := authed(t, ts, http.MethodPost, "/runs/"+run.RunID+"/share", "{}")
	var share contract.ShareResponse
	if err := decodeJSON(t, shareRes, &share); err != nil {
		t.Fatal(err)
	}

	seq := mdOut.Seqs[0]
	annPayload := `{"seq":` + strconv.Itoa(seq) + `,"comment":"Reviewed markdown artifact","strokes":[{"tool":"rect","color":"#f43f5e","x":0.05,"y":0.18,"w":0.55,"h":0.22}],"notes":[{"text":"Check this section","x":0.62,"y":0.28}]}`
	putRes := putAnnotation(t, ts.URL+"/s/"+share.ShareID+"/frames/"+strconv.Itoa(seq)+"/annotations", annPayload, "0")
	_ = putRes.Body.Close()

	port, ws, logBuf := launchChrome(t, devToolsLoopbackArgs()...)
	cdpCall(t, ws, "Network.setCookie", map[string]any{
		"name": sessionCookie, "value": stepCookie(testOwner).Value, "url": ts.URL,
	})
	cdpCall(t, ws, "Page.navigate", map[string]any{"url": ts.URL + "/s/" + share.ShareID})
	time.Sleep(300 * time.Millisecond)
	ws = waitPage(t, port, logBuf)
	waitJS(t, ws, `document.getElementById('chips') !== null && document.getElementById('chips').textContent.indexOf('walkthrough.md') >= 0`)
	time.Sleep(1100 * time.Millisecond)

	// Switch to Text view and expand the Markdown source disclosure.
	_ = evalJS(t, ws, `(function(){
		var btn = document.getElementById('mode-text');
		if (btn) btn.click();
		var det = document.querySelector('details.artifact-src');
		if (det) det.open = true;
		return 'ok';
	})()`)
	waitJS(t, ws, `document.body.textContent.indexOf('ARTIFACT #4001') >= 0 && document.body.textContent.indexOf('# Output Artifact Support') >= 0`)
	time.Sleep(1100 * time.Millisecond)
}
