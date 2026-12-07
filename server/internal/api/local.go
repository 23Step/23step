package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/23Step/23step/cli/pkg/contract"
)

type localStore struct {
	root string
	// absolute builds URLs from the incoming request when publicBase is empty.
	publicBase string
}

func newLocalStore(dir, publicBase string) (*localStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &localStore{root: dir, publicBase: strings.TrimRight(publicBase, "/")}, nil
}

func (s *localStore) path(key string) (string, error) {
	if key == "" || strings.Contains(key, "..") || strings.HasPrefix(key, "/") {
		return "", errors.New("bad object key")
	}
	p := filepath.Join(s.root, filepath.FromSlash(key))
	rel, err := filepath.Rel(s.root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("bad object key")
	}
	return p, nil
}

func (s *localStore) writeNew(key string, body []byte) (bool, error) {
	p, err := s.path(key)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, werr := f.Write(body)
	cerr := f.Close()
	if werr != nil {
		return false, werr
	}
	return true, cerr
}

func (s *localStore) write(key string, body []byte) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (s *localStore) read(key string) ([]byte, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNotFound
	}
	return b, err
}

func (s *localStore) PutBytes(ctx context.Context, key string, body []byte) error {
	return s.write(key, body)
}

func (s *localStore) GetBytes(ctx context.Context, key string) ([]byte, error) {
	return s.read(key)
}

func (s *localStore) ListRunAnnotations(ctx context.Context, id string) (map[string][]byte, error) {
	if !contract.ValidRunID(id) {
		return nil, errors.New("bad run id")
	}
	out := make(map[string][]byte)
	for _, key := range []string{contract.PromptAnnotationKey(id), contract.CommentsKey(id)} {
		b, err := s.read(key)
		if err == nil {
			out[key] = b
		} else if !errors.Is(err, errNotFound) {
			return nil, err
		}
	}
	subDirs := []struct {
		rel    string
		suffix string
	}{
		{rel: "annotations", suffix: ".json"},
		{rel: "command-annotations", suffix: ".json"},
		{rel: "event-annotations", suffix: ".json"},
		{rel: "frames", suffix: ".annotations.json"},
	}
	for _, sd := range subDirs {
		keyPrefix := "runs/" + id + "/" + sd.rel
		dir, err := s.path(keyPrefix)
		if err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), sd.suffix) {
				continue
			}
			if sd.rel == "frames" {
				seqPart := strings.TrimSuffix(e.Name(), ".annotations.json")
				if _, hasModern := out["runs/"+id+"/annotations/"+seqPart+".json"]; hasModern {
					continue
				}
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			out[keyPrefix+"/"+e.Name()] = b
		}
	}
	return out, nil
}

func (s *localStore) DeleteRunMedia(ctx context.Context, runID string) error {
	if !contract.ValidRunID(runID) {
		return errors.New("bad run id")
	}
	dir, err := s.path("runs/" + runID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			if errors.Is(werr, os.ErrNotExist) {
				return nil
			}
			return werr
		}
		if d.IsDir() {
			return nil
		}
		low := strings.ToLower(p)
		if strings.HasSuffix(low, ".png") || strings.HasSuffix(low, ".jpg") || strings.HasSuffix(low, ".jpeg") || strings.HasSuffix(low, ".webp") {
			if rerr := os.Remove(p); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				return rerr
			}
		}
		return nil
	})
}

func (s *localStore) DeleteTree(ctx context.Context, runID, shareID string) error {
	if !contract.ValidRunID(runID) {
		return errors.New("bad run id")
	}
	dir, err := s.path("runs/" + runID)
	if err != nil {
		return err
	}
	if shareID != "" {
		if !contract.ValidShareID(shareID) {
			return errors.New("bad share id")
		}
		p, err := s.path(contract.ShareKey(shareID))
		if err != nil {
			return err
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.RemoveAll(dir)
}

func (s *localStore) CreateRun(ctx context.Context, run contract.Run) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	created, err := s.writeNew(contract.RunKey(run.RunID), raw)
	if err != nil {
		return err
	}
	if !created {
		return errExists
	}
	return nil
}

func (s *localStore) GetRun(ctx context.Context, id string) (contract.Run, error) {
	var run contract.Run
	b, err := s.read(contract.RunKey(id))
	if err != nil {
		return run, err
	}
	err = json.Unmarshal(b, &run)
	return run, err
}

func (s *localStore) PutSidecar(ctx context.Context, id string, seq int, body []byte) (bool, error) {
	return s.PutFrameSidecar(ctx, id, "", seq, body)
}

func (s *localStore) PutFrameSidecar(ctx context.Context, id, branch string, seq int, body []byte) (bool, error) {
	return s.writeNew(contract.FrameSidecar(id, branch, seq), body)
}

func (s *localStore) ListSidecars(ctx context.Context, id string) ([][]byte, error) {
	dir, err := s.path("runs/" + id + "/frames")
	if err != nil {
		return nil, err
	}
	var out [][]byte
	readDir := func(dir string) error {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.IsDir() || !contract.IsFrameSidecar(e.Name()) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				return err
			}
			out = append(out, b)
		}
		return nil
	}
	if err := readDir(dir); err != nil {
		return nil, err
	}
	branchRoot, err := s.path("runs/" + id + "/branches")
	if err != nil {
		return nil, err
	}
	branches, err := os.ReadDir(branchRoot)
	if err == nil {
		for _, b := range branches {
			if !b.IsDir() {
				continue
			}
			if err := readDir(filepath.Join(branchRoot, b.Name(), "frames")); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func (s *localStore) PutManifest(ctx context.Context, id string, body []byte) error {
	return s.write(contract.ManifestKey(id), body)
}

func (s *localStore) HasManifest(ctx context.Context, id string) (bool, error) {
	_, err := s.read(contract.ManifestKey(id))
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *localStore) DeleteManifest(ctx context.Context, id string) error {
	p, err := s.path(contract.ManifestKey(id))
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *localStore) ImageSize(ctx context.Context, id, branch string, seq int) (int64, error) {
	p, err := s.path(contract.FramePNG(id, branch, seq))
	if err != nil {
		return 0, err
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, errNotFound
		}
		return 0, err
	}
	return st.Size(), nil
}

func (s *localStore) OpenImage(ctx context.Context, id string, seq int) (io.ReadCloser, error) {
	return s.OpenFrame(ctx, id, "", seq)
}

func (s *localStore) OpenFrame(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error) {
	b, err := s.read(contract.FramePNG(id, branch, seq))
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s *localStore) SaveImage(ctx context.Context, id string, seq int, r io.Reader, generationZero bool) error {
	return s.SaveFrame(ctx, id, "", seq, r, generationZero)
}

func (s *localStore) SaveFrame(ctx context.Context, id, branch string, seq int, r io.Reader, generationZero bool) error {
	body, err := io.ReadAll(io.LimitReader(r, (32<<20)+1))
	if err != nil {
		return err
	}
	if len(body) > 32<<20 {
		return errors.New("frame image exceeds 32 MiB")
	}
	key := contract.FramePNG(id, branch, seq)
	if generationZero {
		created, err := s.writeNew(key, body)
		if err != nil {
			return err
		}
		if !created {
			return errExists
		}
		return nil
	}
	return s.write(key, body)
}

func (s *localStore) ThumbSize(ctx context.Context, id, branch string, seq int) (int64, error) {
	p, err := s.path(contract.FrameThumb(id, branch, seq))
	if err != nil {
		return 0, err
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, errNotFound
		}
		return 0, err
	}
	return st.Size(), nil
}

func (s *localStore) OpenThumb(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error) {
	b, err := s.read(contract.FrameThumb(id, branch, seq))
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (s *localStore) SaveThumb(ctx context.Context, id, branch string, seq int, body []byte, generationZero bool) error {
	key := contract.FrameThumb(id, branch, seq)
	if generationZero {
		created, err := s.writeNew(key, body)
		if err != nil {
			return err
		}
		if !created {
			return errExists
		}
		return nil
	}
	return s.write(key, body)
}

func (s *localStore) ThumbUploadURL(ctx context.Context, r *http.Request, id string, seq int, orgID, branch string) (string, error) {
	tok, err := randomToken()
	if err != nil {
		return "", err
	}
	if err := s.write(thumbTokenKey(id, branch, seq), []byte(orgID+"\n"+tok+"\n"+branch)); err != nil {
		return "", err
	}
	path := fmt.Sprintf("/upload/%s/%d?t=%s&kind=thumb", id, seq, tok)
	if branch != "" && branch != "main" {
		path += "&b=" + branch
	}
	return s.base(r) + path, nil
}

func (s *localStore) UploadURL(ctx context.Context, r *http.Request, id string, seq int, orgID, branch string) (string, error) {
	tok, err := randomToken()
	if err != nil {
		return "", err
	}
	if err := s.write(tokenKey(id, branch, seq), []byte(orgID+"\n"+tok+"\n"+branch)); err != nil {
		return "", err
	}
	path := fmt.Sprintf("/upload/%s/%d?t=%s", id, seq, tok)
	if branch != "" && branch != "main" {
		path += "&b=" + branch
	}
	return s.base(r) + path, nil
}

func (s *localStore) checkToken(id string, seq int, got, branch string) (string, bool) {
	return s.checkTokenAtKey(tokenKey(id, branch, seq), got)
}

func (s *localStore) checkThumbToken(id string, seq int, got, branch string) (string, bool) {
	return s.checkTokenAtKey(thumbTokenKey(id, branch, seq), got)
}

func (s *localStore) checkTokenAtKey(key, got string) (string, bool) {
	b, err := s.read(key)
	if err != nil {
		return "", false
	}
	parts := strings.Split(string(b), "\n")
	if len(parts) < 2 || parts[0] == "" {
		return "", false
	}
	sum := func(v string) [32]byte { return sha256.Sum256([]byte(v)) }
	a, c := sum(got), sum(strings.TrimSpace(parts[1]))
	if subtle.ConstantTimeCompare(a[:], c[:]) != 1 {
		return "", false
	}
	return parts[0], true
}

func tokenKey(id, branch string, seq int) string {
	if branch != "" && branch != "main" {
		return "runs/" + id + "/branches/" + branch + "/frames/" + padSeq(seq) + ".token"
	}
	return "runs/" + id + "/frames/" + padSeq(seq) + ".token"
}

func thumbTokenKey(id, branch string, seq int) string {
	if branch != "" && branch != "main" {
		return "runs/" + id + "/branches/" + branch + "/frames/" + padSeq(seq) + ".thumb.token"
	}
	return "runs/" + id + "/frames/" + padSeq(seq) + ".thumb.token"
}

func (s *localStore) CheckHealth(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(s.root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("storage root is not a directory")
	}
	return nil
}

func (s *localStore) base(r *http.Request) string {
	if s.publicBase != "" {
		return s.publicBase
	}
	scheme := "http"
	if r != nil && r.TLS != nil {
		scheme = "https"
	}
	if r != nil {
		if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
			scheme = p
		}
		return scheme + "://" + r.Host
	}
	return ""
}

func randomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func padSeq(seq int) string {
	return fmt.Sprintf("%06d", seq)
}
