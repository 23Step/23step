package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/storage"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"

	"github.com/23Step/23step/cli/pkg/contract"
)

// gcsStore keeps run metadata and images in one private bucket.
// PUTs from the daemon go to a V4 signed URL. Signing uses IAM Credentials
// signBlob as the runtime service account, so no JSON key is required.
type gcsStore struct {
	client     *storage.Client
	bucket     string
	distBucket string
	email      string
	ts         oauth2.TokenSource
}

func newGCSStore(ctx context.Context, bucket, distBucket, email string) (*gcsStore, error) {
	if bucket == "" {
		return nil, errors.New("STEP23_BUCKET is required")
	}
	client, err := storage.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	ts, err := google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("token source: %w", err)
	}
	if email == "" {
		email, err = metadataEmail(ctx)
		if err != nil {
			client.Close()
			return nil, fmt.Errorf("STEP23_SA_EMAIL is not set and the metadata server email is unavailable: %w", err)
		}
	}
	return &gcsStore{client: client, bucket: bucket, distBucket: distBucket, email: email, ts: ts}, nil
}

func (s *gcsStore) Close() error { return s.client.Close() }

// CheckHealth verifies GCS bucket reachability using storage.objects.list
// (granted by roles/storage.objectUser, without requiring bucket-level IAM).
func (s *gcsStore) CheckHealth(ctx context.Context) error {
	q := &storage.Query{Prefix: "__status_probe__"}
	_ = q.SetAttrSelection([]string{"Name"})
	it := s.client.Bucket(s.bucket).Objects(ctx, q)
	it.PageInfo().MaxSize = 1
	_, err := it.Next()
	if errors.Is(err, iterator.Done) {
		return nil
	}
	return err
}

func (s *gcsStore) object(key string) *storage.ObjectHandle {
	return s.client.Bucket(s.bucket).Object(key)
}

func (s *gcsStore) writeNew(ctx context.Context, key, contentType string, body []byte) (bool, error) {
	w := s.object(key).If(storage.Conditions{DoesNotExist: true}).NewWriter(ctx)
	w.ContentType = contentType
	if _, err := w.Write(body); err != nil {
		_ = w.Close()
		return false, err
	}
	if err := w.Close(); err != nil {
		if isPrecondition(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *gcsStore) write(ctx context.Context, key, contentType string, body []byte) error {
	w := s.object(key).NewWriter(ctx)
	w.ContentType = contentType
	if _, err := w.Write(body); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

func (s *gcsStore) read(ctx context.Context, key string) ([]byte, error) {
	rc, err := s.object(key).NewReader(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotExist) {
			return nil, errNotFound
		}
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func (s *gcsStore) PutBytes(ctx context.Context, key string, body []byte) error {
	return s.write(ctx, key, "application/json", body)
}

func (s *gcsStore) GetBytes(ctx context.Context, key string) ([]byte, error) {
	return s.read(ctx, key)
}

func (s *gcsStore) ListRunAnnotations(ctx context.Context, id string) (map[string][]byte, error) {
	if !contract.ValidRunID(id) {
		return nil, errors.New("bad run id")
	}
	topPrefix := "runs/" + id + "/"
	promptKey := contract.PromptAnnotationKey(id)
	commentsKey := contract.CommentsKey(id)
	annPrefix := topPrefix + "annotations/"
	cmdAnnPrefix := topPrefix + "command-annotations/"
	evAnnPrefix := topPrefix + "event-annotations/"
	framesPrefix := topPrefix + "frames/"

	var topNames []string
	var subPrefixes []string
	it := s.client.Bucket(s.bucket).Objects(ctx, &storage.Query{Prefix: topPrefix, Delimiter: "/"})
	for {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, err
		}
		if attrs.Name == promptKey || attrs.Name == commentsKey {
			topNames = append(topNames, attrs.Name)
		}
		switch attrs.Prefix {
		case annPrefix, cmdAnnPrefix, evAnnPrefix, framesPrefix:
			subPrefixes = append(subPrefixes, attrs.Prefix)
		}
	}

	if len(subPrefixes) > 0 {
		type listRes struct {
			names []string
			err   error
		}
		listed := make([]listRes, len(subPrefixes))
		var lwg sync.WaitGroup
		for idx, pfx := range subPrefixes {
			lwg.Add(1)
			go func(idx int, pfx string) {
				defer lwg.Done()
				suffix := ".json"
				q := &storage.Query{Prefix: pfx}
				if pfx == framesPrefix {
					suffix = ".annotations.json"
					q.Delimiter = "/"
				}
				_ = q.SetAttrSelection([]string{"Name"})
				subIt := s.client.Bucket(s.bucket).Objects(ctx, q)
				var found []string
				for {
					attrs, err := subIt.Next()
					if err == iterator.Done {
						break
					}
					if err != nil {
						listed[idx] = listRes{err: err}
						return
					}
					if strings.HasSuffix(attrs.Name, suffix) {
						found = append(found, attrs.Name)
					}
				}
				listed[idx] = listRes{names: found}
			}(idx, pfx)
		}
		lwg.Wait()
		for _, lr := range listed {
			if lr.err != nil {
				return nil, lr.err
			}
			topNames = append(topNames, lr.names...)
		}
	}

	if len(topNames) == 0 {
		return map[string][]byte{}, nil
	}
	present := make(map[string]bool, len(topNames))
	for _, name := range topNames {
		present[name] = true
	}
	names := make([]string, 0, len(topNames))
	seen := make(map[string]bool, len(topNames))
	for _, name := range topNames {
		if seen[name] {
			continue
		}
		if strings.HasPrefix(name, framesPrefix) && strings.HasSuffix(name, ".annotations.json") {
			seqPart := strings.TrimSuffix(strings.TrimPrefix(name, framesPrefix), ".annotations.json")
			if present[annPrefix+seqPart+".json"] {
				continue
			}
		}
		seen[name] = true
		names = append(names, name)
	}
	if len(names) == 0 {
		return map[string][]byte{}, nil
	}

	const maxWorkers = 8
	workers := maxWorkers
	if workers > len(names) {
		workers = len(names)
	}
	jobs := make(chan string, len(names))
	for _, name := range names {
		jobs <- name
	}
	close(jobs)
	type got struct {
		name string
		b    []byte
		err  error
	}
	results := make(chan got, len(names))
	var wg sync.WaitGroup
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range jobs {
				b, err := s.read(ctx, name)
				results <- got{name: name, b: b, err: err}
			}
		}()
	}
	wg.Wait()
	close(results)
	out := make(map[string][]byte, len(names))
	var first error
	for res := range results {
		if errors.Is(res.err, errNotFound) {
			continue
		}
		if res.err != nil {
			if first == nil {
				first = res.err
			}
			continue
		}
		out[res.name] = res.b
	}
	if first != nil {
		return nil, first
	}
	return out, nil
}

func (s *gcsStore) DeleteRunMedia(ctx context.Context, runID string) error {
	if !contract.ValidRunID(runID) {
		return errors.New("bad run id")
	}
	prefix := "runs/" + runID + "/"
	it := s.client.Bucket(s.bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	var firstErr error
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return firstErr
		}
		if err != nil {
			return err
		}
		low := strings.ToLower(attrs.Name)
		if !strings.HasSuffix(low, ".png") && !strings.HasSuffix(low, ".jpg") && !strings.HasSuffix(low, ".jpeg") && !strings.HasSuffix(low, ".webp") {
			continue
		}
		if derr := s.object(attrs.Name).Delete(ctx); derr != nil && !errors.Is(derr, storage.ErrObjectNotExist) && firstErr == nil {
			firstErr = derr
		}
	}
}

func (s *gcsStore) DeleteTree(ctx context.Context, runID, shareID string) error {
	if !contract.ValidRunID(runID) {
		return errors.New("bad run id")
	}
	if shareID != "" {
		if !contract.ValidShareID(shareID) {
			return errors.New("bad share id")
		}
		err := s.object(contract.ShareKey(shareID)).Delete(ctx)
		if err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
			return err
		}
	}
	return s.deletePrefix(ctx, "runs/"+runID+"/")
}

func (s *gcsStore) deletePrefix(ctx context.Context, prefix string) error {
	if prefix == "" || strings.Contains(prefix, "..") || !strings.HasPrefix(prefix, "runs/") {
		return errors.New("bad object key")
	}
	it := s.client.Bucket(s.bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	var names []string
	for {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return err
		}
		names = append(names, attrs.Name)
	}
	for _, name := range names {
		err := s.client.Bucket(s.bucket).Object(name).Delete(ctx)
		if err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
			return err
		}
	}
	return nil
}

func (s *gcsStore) CreateRun(ctx context.Context, run contract.Run) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	created, err := s.writeNew(ctx, contract.RunKey(run.RunID), "application/json", raw)
	if err != nil {
		return err
	}
	if !created {
		return errExists
	}
	return nil
}

func (s *gcsStore) GetRun(ctx context.Context, id string) (contract.Run, error) {
	var run contract.Run
	b, err := s.read(ctx, contract.RunKey(id))
	if err != nil {
		return run, err
	}
	err = json.Unmarshal(b, &run)
	return run, err
}

func (s *gcsStore) PutSidecar(ctx context.Context, id string, seq int, body []byte) (bool, error) {
	return s.PutFrameSidecar(ctx, id, "", seq, body)
}

func (s *gcsStore) PutFrameSidecar(ctx context.Context, id, branch string, seq int, body []byte) (bool, error) {
	return s.writeNew(ctx, contract.FrameSidecar(id, branch, seq), "application/json", body)
}

func (s *gcsStore) ListSidecars(ctx context.Context, id string) ([][]byte, error) {
	prefix := "runs/" + id + "/frames/"
	it := s.client.Bucket(s.bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	var names []string
	for {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, err
		}
		if contract.IsFrameSidecar(attrs.Name) {
			names = append(names, attrs.Name)
		}
	}
	branchIt := s.client.Bucket(s.bucket).Objects(ctx, &storage.Query{Prefix: "runs/" + id + "/branches/"})
	for {
		attrs, err := branchIt.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, err
		}
		if contract.IsFrameSidecar(attrs.Name) {
			names = append(names, attrs.Name)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	const maxWorkers = 8
	workers := maxWorkers
	if workers > len(names) {
		workers = len(names)
	}
	jobs := make(chan int, len(names))
	for i := range names {
		jobs <- i
	}
	close(jobs)
	type got struct {
		i   int
		b   []byte
		err error
	}
	results := make(chan got, len(names))
	var wg sync.WaitGroup
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				b, err := s.read(ctx, names[i])
				results <- got{i: i, b: b, err: err}
			}
		}()
	}
	wg.Wait()
	close(results)
	out := make([][]byte, len(names))
	var first error
	for res := range results {
		if res.err != nil && first == nil {
			first = res.err
		}
		out[res.i] = res.b
	}
	if first != nil {
		return nil, first
	}
	return out, nil
}

func (s *gcsStore) OpenDist(ctx context.Context, name string) (io.ReadCloser, error) {
	if s.distBucket == "" {
		return nil, errNotFound
	}
	rc, err := s.client.Bucket(s.distBucket).Object(name).NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, errNotFound
	}
	return rc, err
}

func (s *gcsStore) PutManifest(ctx context.Context, id string, body []byte) error {
	return s.write(ctx, contract.ManifestKey(id), "application/json", body)
}

func (s *gcsStore) HasManifest(ctx context.Context, id string) (bool, error) {
	_, err := s.object(contract.ManifestKey(id)).Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *gcsStore) DeleteManifest(ctx context.Context, id string) error {
	err := s.object(contract.ManifestKey(id)).Delete(ctx)
	if err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
		return err
	}
	return nil
}

func (s *gcsStore) ImageSize(ctx context.Context, id, branch string, seq int) (int64, error) {
	attrs, err := s.object(contract.FramePNG(id, branch, seq)).Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return 0, errNotFound
	}
	if err != nil {
		return 0, err
	}
	return attrs.Size, nil
}

func (s *gcsStore) OpenImage(ctx context.Context, id string, seq int) (io.ReadCloser, error) {
	return s.OpenFrame(ctx, id, "", seq)
}

func (s *gcsStore) OpenFrame(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error) {
	rc, err := s.object(contract.FramePNG(id, branch, seq)).NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, errNotFound
	}
	return rc, err
}

func (s *gcsStore) SaveImage(ctx context.Context, id string, seq int, r io.Reader, generationZero bool) error {
	return s.SaveFrame(ctx, id, "", seq, r, generationZero)
}

func (s *gcsStore) SaveFrame(ctx context.Context, id, branch string, seq int, r io.Reader, generationZero bool) error {
	body, err := io.ReadAll(io.LimitReader(r, (32<<20)+1))
	if err != nil {
		return err
	}
	if len(body) > 32<<20 {
		return errors.New("frame image exceeds 32 MiB")
	}
	key := contract.FramePNG(id, branch, seq)
	if generationZero {
		created, err := s.writeNew(ctx, key, contract.ImageContentType, body)
		if err != nil {
			return err
		}
		if !created {
			return errExists
		}
		return nil
	}
	return s.write(ctx, key, contract.ImageContentType, body)
}

func (s *gcsStore) ThumbSize(ctx context.Context, id, branch string, seq int) (int64, error) {
	attrs, err := s.object(contract.FrameThumb(id, branch, seq)).Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return 0, errNotFound
	}
	if err != nil {
		return 0, err
	}
	return attrs.Size, nil
}

func (s *gcsStore) OpenThumb(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error) {
	rc, err := s.object(contract.FrameThumb(id, branch, seq)).NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, errNotFound
	}
	return rc, err
}

func (s *gcsStore) SaveThumb(ctx context.Context, id, branch string, seq int, body []byte, generationZero bool) error {
	key := contract.FrameThumb(id, branch, seq)
	if generationZero {
		created, err := s.writeNew(ctx, key, contract.ThumbContentType, body)
		if err != nil {
			return err
		}
		if !created {
			return errExists
		}
		return nil
	}
	return s.write(ctx, key, contract.ThumbContentType, body)
}

func (s *gcsStore) ThumbUploadURL(ctx context.Context, r *http.Request, id string, seq int, orgID, branch string) (string, error) {
	return storage.SignedURL(s.bucket, contract.FrameThumb(id, branch, seq), &storage.SignedURLOptions{
		Scheme:         storage.SigningSchemeV4,
		Method:         "PUT",
		Expires:        time.Now().Add(contract.SignedURLTTL),
		ContentType:    contract.ThumbContentType,
		GoogleAccessID: s.email,
		Headers:        []string{contract.GenerationMatchHeader + ":" + contract.GenerationMatchValue},
		SignBytes: func(b []byte) ([]byte, error) {
			return s.signBlob(ctx, b)
		},
	})
}

func (s *gcsStore) UploadURL(ctx context.Context, r *http.Request, id string, seq int, orgID, branch string) (string, error) {
	return storage.SignedURL(s.bucket, contract.FramePNG(id, branch, seq), &storage.SignedURLOptions{
		Scheme:         storage.SigningSchemeV4,
		Method:         "PUT",
		Expires:        time.Now().Add(contract.SignedURLTTL),
		ContentType:    contract.ImageContentType,
		GoogleAccessID: s.email,
		Headers:        []string{contract.GenerationMatchHeader + ":" + contract.GenerationMatchValue},
		SignBytes: func(b []byte) ([]byte, error) {
			return s.signBlob(ctx, b)
		},
	})
}

var gcsSignHTTPClient = &http.Client{
	Timeout: 10 * time.Second,
}

func (s *gcsStore) signBlob(ctx context.Context, payload []byte) ([]byte, error) {
	tok, err := s.ts.Token()
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{
		"payload": base64.StdEncoding.EncodeToString(payload),
	})
	if err != nil {
		return nil, err
	}
	endpoint := "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" + url.PathEscape(s.email) + ":signBlob"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := gcsSignHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("signBlob status %d", resp.StatusCode)
	}
	var out struct {
		SignedBlob string `json:"signedBlob"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.SignedBlob)
}

func metadataEmail(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/email", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("metadata status %d", resp.StatusCode)
	}
	email := strings.TrimSpace(string(b))
	if email == "" {
		return "", errors.New("empty metadata email")
	}
	return email, nil
}

func isPrecondition(err error) bool {
	var ge *googleapi.Error
	return errors.As(err, &ge) && ge.Code == http.StatusPreconditionFailed
}
