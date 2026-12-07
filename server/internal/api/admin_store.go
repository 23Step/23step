package api

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
)

type StoredObject struct {
	Key         string    `json:"key"`
	Size        int64     `json:"size"`
	ContentType string    `json:"content_type"`
	UpdatedAt   time.Time `json:"updated_at"`
	RunID       string    `json:"run_id,omitempty"`
	OrphanRun   bool      `json:"orphan_run,omitempty"`
}

type ObjectPage struct {
	Backend    string         `json:"backend"`
	Location   string         `json:"location"`
	Prefix     string         `json:"prefix"`
	Objects    []StoredObject `json:"objects"`
	NextCursor string         `json:"next_cursor,omitempty"`
	Truncated  bool           `json:"truncated"`
}

type adminObjectStore interface {
	StorageInfo() (backend, location string)
	ListObjects(ctx context.Context, prefix, startAfter string, limit int) (ObjectPage, error)
	ReadObject(ctx context.Context, key string, maxBytes int64) ([]byte, string, error)
	DeleteObject(ctx context.Context, key string) error
	DeleteObjectsByPrefix(ctx context.Context, prefix string, maxDelete int) (int, error)
}

func cleanAdminObjectKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" || strings.HasPrefix(key, "/") || strings.Contains(key, "..") || strings.ContainsAny(key, "\\\x00\r\n") {
		return "", errors.New("invalid object key")
	}
	return key, nil
}

func cleanAdminObjectPrefix(prefix string) (string, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return "", nil
	}
	if strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") || strings.ContainsAny(prefix, "\\\x00\r\n") {
		return "", errors.New("invalid object prefix")
	}
	return prefix, nil
}

func runIDFromObjectKey(key string) string {
	if !strings.HasPrefix(key, "runs/") {
		return ""
	}
	rest := strings.TrimPrefix(key, "runs/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		return ""
	}
	return rest[:slash]
}

func inferContentType(key string) string {
	ext := strings.ToLower(filepath.Ext(key))
	switch ext {
	case ".json":
		return "application/json"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".token":
		return "text/plain; charset=utf-8"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// --- GCS implementation ---

func (s *gcsStore) StorageInfo() (string, string) {
	return "gcs", s.bucket
}

func (s *gcsStore) ListObjects(ctx context.Context, prefix, startAfter string, limit int) (ObjectPage, error) {
	cleanPrefix, err := cleanAdminObjectPrefix(prefix)
	if err != nil {
		return ObjectPage{}, err
	}
	if limit < 1 || limit > 500 {
		limit = 100
	}
	q := &storage.Query{Prefix: cleanPrefix}
	startAfter = strings.TrimSpace(startAfter)
	if startAfter != "" {
		q.StartOffset = startAfter
	}
	it := s.client.Bucket(s.bucket).Objects(ctx, q)
	page := ObjectPage{
		Backend:  "gcs",
		Location: s.bucket,
		Prefix:   cleanPrefix,
		Objects:  []StoredObject{},
	}
	for {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return page, err
		}
		if startAfter != "" && attrs.Name <= startAfter {
			continue
		}
		if len(page.Objects) >= limit {
			page.Truncated = true
			page.NextCursor = page.Objects[len(page.Objects)-1].Key
			break
		}
		ct := attrs.ContentType
		if ct == "" {
			ct = inferContentType(attrs.Name)
		}
		page.Objects = append(page.Objects, StoredObject{
			Key:         attrs.Name,
			Size:        attrs.Size,
			ContentType: ct,
			UpdatedAt:   attrs.Updated.UTC(),
			RunID:       runIDFromObjectKey(attrs.Name),
		})
	}
	return page, nil
}

func (s *gcsStore) ReadObject(ctx context.Context, key string, maxBytes int64) ([]byte, string, error) {
	cleanKey, err := cleanAdminObjectKey(key)
	if err != nil {
		return nil, "", err
	}
	if maxBytes <= 0 || maxBytes > 16<<20 {
		maxBytes = 8 << 20
	}
	obj := s.object(cleanKey)
	attrs, err := obj.Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, "", errNotFound
	}
	if err != nil {
		return nil, "", err
	}
	rc, err := obj.NewReader(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil, "", errNotFound
	}
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, maxBytes))
	if err != nil {
		return nil, "", err
	}
	ct := attrs.ContentType
	if ct == "" {
		ct = inferContentType(cleanKey)
	}
	return body, ct, nil
}

func (s *gcsStore) DeleteObject(ctx context.Context, key string) error {
	cleanKey, err := cleanAdminObjectKey(key)
	if err != nil {
		return err
	}
	err = s.object(cleanKey).Delete(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return nil
	}
	return err
}

func (s *gcsStore) DeleteObjectsByPrefix(ctx context.Context, prefix string, maxDelete int) (int, error) {
	cleanPrefix, err := cleanAdminObjectPrefix(prefix)
	if err != nil || len(cleanPrefix) < 3 {
		return 0, errors.New("prefix must be at least 3 characters")
	}
	if maxDelete < 1 || maxDelete > 2000 {
		maxDelete = 500
	}
	it := s.client.Bucket(s.bucket).Objects(ctx, &storage.Query{Prefix: cleanPrefix})
	var names []string
	for len(names) < maxDelete {
		attrs, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return 0, err
		}
		names = append(names, attrs.Name)
	}
	deleted := 0
	for _, name := range names {
		err := s.object(name).Delete(ctx)
		if err != nil && !errors.Is(err, storage.ErrObjectNotExist) {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

// --- Local disk implementation ---

func (s *localStore) StorageInfo() (string, string) {
	return "local", s.root
}

func (s *localStore) ListObjects(ctx context.Context, prefix, startAfter string, limit int) (ObjectPage, error) {
	cleanPrefix, err := cleanAdminObjectPrefix(prefix)
	if err != nil {
		return ObjectPage{}, err
	}
	if limit < 1 || limit > 500 {
		limit = 100
	}
	startAfter = strings.TrimSpace(startAfter)
	page := ObjectPage{
		Backend:  "local",
		Location: s.root,
		Prefix:   cleanPrefix,
		Objects:  []StoredObject{},
	}

	var all []StoredObject
	walkErr := filepath.WalkDir(s.root, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(s.root, full)
		if rerr != nil {
			return nil
		}
		key := filepath.ToSlash(rel)
		if key == "meta.db" || strings.HasPrefix(key, "meta.db-") || strings.HasSuffix(key, ".tmp") {
			return nil
		}
		if cleanPrefix != "" && !strings.HasPrefix(key, cleanPrefix) {
			return nil
		}
		if startAfter != "" && key <= startAfter {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		all = append(all, StoredObject{
			Key:         key,
			Size:        info.Size(),
			ContentType: inferContentType(key),
			UpdatedAt:   info.ModTime().UTC(),
			RunID:       runIDFromObjectKey(key),
		})
		return nil
	})
	if walkErr != nil {
		return page, walkErr
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	if len(all) > limit {
		page.Objects = all[:limit]
		page.Truncated = true
		page.NextCursor = page.Objects[len(page.Objects)-1].Key
	} else {
		page.Objects = all
	}
	return page, nil
}

func (s *localStore) ReadObject(ctx context.Context, key string, maxBytes int64) ([]byte, string, error) {
	cleanKey, err := cleanAdminObjectKey(key)
	if err != nil || cleanKey == "meta.db" || strings.HasPrefix(cleanKey, "meta.db-") {
		return nil, "", errNotFound
	}
	if maxBytes <= 0 || maxBytes > 16<<20 {
		maxBytes = 8 << 20
	}
	p, err := s.path(cleanKey)
	if err != nil {
		return nil, "", err
	}
	f, err := os.Open(p)
	if os.IsNotExist(err) {
		return nil, "", errNotFound
	}
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, "", err
	}
	return body, inferContentType(cleanKey), nil
}

func (s *localStore) DeleteObject(ctx context.Context, key string) error {
	cleanKey, err := cleanAdminObjectKey(key)
	if err != nil || cleanKey == "meta.db" || strings.HasPrefix(cleanKey, "meta.db-") {
		return errors.New("invalid object key")
	}
	p, err := s.path(cleanKey)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	s.pruneEmptyParents(filepath.Dir(p))
	return nil
}

func (s *localStore) DeleteObjectsByPrefix(ctx context.Context, prefix string, maxDelete int) (int, error) {
	cleanPrefix, err := cleanAdminObjectPrefix(prefix)
	if err != nil || len(cleanPrefix) < 3 {
		return 0, errors.New("prefix must be at least 3 characters")
	}
	if maxDelete < 1 || maxDelete > 2000 {
		maxDelete = 500
	}
	listed, err := s.ListObjects(ctx, cleanPrefix, "", maxDelete)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, obj := range listed.Objects {
		if err := s.DeleteObject(ctx, obj.Key); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

func (s *localStore) pruneEmptyParents(dir string) {
	rootClean := filepath.Clean(s.root)
	cur := filepath.Clean(dir)
	for cur != rootClean && strings.HasPrefix(cur, rootClean+string(filepath.Separator)) {
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			return
		}
		if os.Remove(cur) != nil {
			return
		}
		cur = filepath.Dir(cur)
	}
}
