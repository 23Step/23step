package api

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/23Step/23step/cli/pkg/contract"
)

var errNotFound = errors.New("not found")
var errExists = errors.New("exists")

// store is the object layout shared by local disk and GCS.
// Object names are owned by the server. See contract.PNGKey.
type store interface {
	CreateRun(ctx context.Context, run contract.Run) error
	GetRun(ctx context.Context, id string) (contract.Run, error)
	// PutSidecar creates the sidecar only when it is absent.
	// created is false when this seq was already registered.
	PutSidecar(ctx context.Context, id string, seq int, body []byte) (created bool, err error)
	PutFrameSidecar(ctx context.Context, id, branch string, seq int, body []byte) (created bool, err error)
	ListSidecars(ctx context.Context, id string) ([][]byte, error)
	PutManifest(ctx context.Context, id string, body []byte) error
	HasManifest(ctx context.Context, id string) (bool, error)
	DeleteManifest(ctx context.Context, id string) error
	OpenImage(ctx context.Context, id string, seq int) (io.ReadCloser, error)
	OpenFrame(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error)
	// ImageSize is the stored PNG size. Callers use it to meter a read before opening the object.
	ImageSize(ctx context.Context, id, branch string, seq int) (int64, error)
	// SaveImage writes the PNG. generationZero reports whether the caller sent
	// x-goog-if-generation-match: 0. An existing object then returns errExists.
	SaveImage(ctx context.Context, id string, seq int, r io.Reader, generationZero bool) error
	SaveFrame(ctx context.Context, id, branch string, seq int, r io.Reader, generationZero bool) error
	// OpenThumb, ThumbSize, SaveThumb, and ThumbUploadURL manage the compressed,
	// resized JPEG thumbnail copy stored alongside each frame.
	OpenThumb(ctx context.Context, id, branch string, seq int) (io.ReadCloser, error)
	ThumbSize(ctx context.Context, id, branch string, seq int) (int64, error)
	SaveThumb(ctx context.Context, id, branch string, seq int, body []byte, generationZero bool) error
	ThumbUploadURL(ctx context.Context, r *http.Request, id string, seq int, orgID, branch string) (string, error)
	// UploadURL is a fresh PUT target for this seq. Local mode returns an
	// unguessable capability URL. GCS mode returns a V4 signed URL.
	UploadURL(ctx context.Context, r *http.Request, id string, seq int, orgID, branch string) (string, error)
	// PutBytes and GetBytes store share records and per-frame annotations.
	PutBytes(ctx context.Context, key string, body []byte) error
	GetBytes(ctx context.Context, key string) ([]byte, error)
	// ListRunAnnotations returns all existing annotation and thread-comment JSON
	// blobs for run id keyed by their object key.
	ListRunAnnotations(ctx context.Context, id string) (map[string][]byte, error)
	// DeleteRunMedia deletes screenshot/frame image blobs (PNGs, thumbs, tiles, sheets,
	// previews) for runID while preserving run.json, manifest.json, sidecars, and annotations.
	DeleteRunMedia(ctx context.Context, runID string) error
	// DeleteTree removes the run directory and its share record.
	// A missing object is not an error.
	DeleteTree(ctx context.Context, runID, shareID string) error
}
