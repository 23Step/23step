// Package client is the daemon's API client.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/23Step/23step/cli/pkg/contract"
)

// ErrUnauthorized is returned when the API rejects the bearer token.
var ErrUnauthorized = errors.New("unauthorized")

// ErrFinalized is returned when the run is already closed.
var ErrFinalized = errors.New("run is finalized")

// HTTPStatusError captures non-2xx HTTP responses while retaining the "http N: msg" string format.
type HTTPStatusError struct {
	StatusCode int
	Message    string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("http %d: %s", e.StatusCode, e.Message)
}

// IsUnsupportedStatus reports whether err represents a 404, 405, or 501 response from an older server.
func IsUnsupportedStatus(err error) bool {
	var se *HTTPStatusError
	if !errors.As(err, &se) {
		return false
	}
	return se.StatusCode == http.StatusNotFound || se.StatusCode == http.StatusMethodNotAllowed || se.StatusCode == http.StatusNotImplemented
}

// TokenSource yields bearer tokens and refreshes on expiry or HTTP 401.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
	ForceRefresh(ctx context.Context, failedToken string) (string, error)
}

// Client talks to the 23step API. The token is sent only on API calls, never
// on the subsequent PUT to the upload URL.
type Client struct {
	Base        string
	Token       string
	TokenSource TokenSource
	HTTP        *http.Client
}

func New(base, token string) *Client {
	return &Client{
		Base:  strings.TrimRight(base, "/"),
		Token: token,
		HTTP:  &http.Client{Timeout: 45 * time.Second},
	}
}

// NewWithSource constructs a Client backed by a dynamic/auto-refreshing TokenSource.
func NewWithSource(base string, src TokenSource) *Client {
	return &Client{
		Base:        strings.TrimRight(base, "/"),
		TokenSource: src,
		HTTP:        &http.Client{Timeout: 45 * time.Second},
	}
}

func (c *Client) bearerToken(ctx context.Context) (string, error) {
	if c.TokenSource != nil {
		return c.TokenSource.Token(ctx)
	}
	return c.Token, nil
}

// doAuth executes an authenticated HTTP request and retries once with a refreshed
// OAuth token when the server responds 401 Unauthorized.
func (c *Client) doAuth(ctx context.Context, build func(token string) (*http.Request, error)) (*http.Response, error) {
	tok, err := c.bearerToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := build(tok)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized || c.TokenSource == nil {
		return resp, nil
	}
	refreshed, rerr := c.TokenSource.ForceRefresh(ctx, tok)
	if rerr != nil || strings.TrimSpace(refreshed) == "" || refreshed == tok {
		return resp, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	retryReq, err := build(refreshed)
	if err != nil {
		return nil, err
	}
	return c.HTTP.Do(retryReq)
}

func (c *Client) CreateRun(ctx context.Context, in contract.CreateRunRequest) (contract.CreateRunResponse, error) {
	var out contract.CreateRunResponse
	err := c.post(ctx, "/runs", in, &out)
	return out, err
}

func (c *Client) Share(ctx context.Context, runID string) (contract.ShareResponse, error) {
	var out contract.ShareResponse
	err := c.post(ctx, "/runs/"+runID+"/share", map[string]string{}, &out)
	return out, err
}

func (c *Client) PostFrame(ctx context.Context, runID string, frame contract.Frame) (contract.FrameUpload, error) {
	var out contract.FrameUpload
	err := c.post(ctx, "/runs/"+runID+"/frames", frame, &out)
	return out, err
}

func (c *Client) PostNote(ctx context.Context, runID string, seq int, text, origin string) error {
	return c.post(ctx, "/runs/"+runID+"/frames/"+strconv.Itoa(seq)+"/note", map[string]string{
		"text": text, "origin": origin,
	}, nil)
}

func (c *Client) Finalize(ctx context.Context, runID string) (contract.FinalizeResponse, error) {
	return c.FinalizeWith(ctx, runID, contract.FinalizeRequest{})
}

func (c *Client) FinalizeWith(ctx context.Context, runID string, in contract.FinalizeRequest) (contract.FinalizeResponse, error) {
	var out contract.FinalizeResponse
	err := c.post(ctx, "/runs/"+runID+"/finalize", in, &out)
	return out, err
}

func (c *Client) GetFeedback(ctx context.Context, runID string, includeSession bool) (contract.FeedbackResponse, error) {
	out, _, _, err := c.GetFeedbackSince(ctx, runID, includeSession, -1)
	return out, err
}

// GetFeedbackSince polls GET /runs/{id}/feedback with an optional since_seq
// watermark. When the server responds 304 Not Modified, modified is false and
// err is nil.
func (c *Client) GetFeedbackSince(ctx context.Context, runID string, includeSession bool, sinceSeq int64) (contract.FeedbackResponse, int64, bool, error) {
	out, serverSeq, _, modified, err := c.GetFeedbackWithPRSyncState(ctx, runID, includeSession, sinceSeq, "")
	return out, serverSeq, modified, err
}

// GetFeedbackWithPRSyncState polls GET /runs/{id}/feedback with optional
// since_seq and pr_sync_state watermarks, returning the X-Step23-PR-Sync state
// header alongside the response so mid-session web toggle changes propagate immediately.
func (c *Client) GetFeedbackWithPRSyncState(ctx context.Context, runID string, includeSession bool, sinceSeq int64, prSyncState string) (contract.FeedbackResponse, int64, string, bool, error) {
	var out contract.FeedbackResponse
	path := "/runs/" + runID + "/feedback"
	params := make([]string, 0, 3)
	if includeSession {
		params = append(params, "include_session=1")
	}
	if sinceSeq >= 0 {
		params = append(params, fmt.Sprintf("since_seq=%d", sinceSeq))
	}
	if st := strings.TrimSpace(prSyncState); st != "" {
		params = append(params, "pr_sync_state="+url.QueryEscape(st))
	}
	if len(params) > 0 {
		path += "?" + strings.Join(params, "&")
	}
	resp, err := c.doAuth(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(tok) != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set("User-Agent", "23step")
		return req, nil
	})
	if err != nil {
		return out, -1, "", false, err
	}
	defer resp.Body.Close()
	serverSeq := int64(-1)
	if rawSeq := strings.TrimSpace(resp.Header.Get("X-Step23-Feedback-Seq")); rawSeq != "" {
		if parsed, perr := parseSeqInt64(rawSeq); perr == nil && parsed >= 0 {
			serverSeq = parsed
		}
	}
	serverPRState := strings.TrimSpace(resp.Header.Get("X-Step23-PR-Sync"))
	if resp.StatusCode == http.StatusNotModified {
		return out, serverSeq, serverPRState, false, nil
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return out, serverSeq, serverPRState, false, fmt.Errorf("%w", ErrUnauthorized)
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBody, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(respBody))
		}
		return out, serverSeq, serverPRState, false, fmt.Errorf("http %d: %s", resp.StatusCode, e.Error)
	}
	if len(respBody) == 0 {
		return out, serverSeq, serverPRState, true, nil
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return out, serverSeq, serverPRState, false, err
	}
	return out, serverSeq, serverPRState, true, nil
}

func parseSeqInt64(s string) (int64, error) {
	var n int64
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("invalid seq")
		}
		n = n*10 + int64(s[i]-'0')
	}
	return n, nil
}

func (c *Client) OpenReconcileRuns(ctx context.Context, hostname string) (contract.OpenReconcileRunsResponse, error) {
	var out contract.OpenReconcileRunsResponse
	path := "/runs/reconcile/open"
	if strings.TrimSpace(hostname) != "" {
		path += "?hostname=" + url.QueryEscape(strings.TrimSpace(hostname))
	}
	err := c.get(ctx, path, &out)
	return out, err
}

func (c *Client) Reconcile(ctx context.Context, in contract.ReconcileRequest) (contract.ReconcileResponse, error) {
	var out contract.ReconcileResponse
	err := c.post(ctx, "/runs/reconcile", in, &out)
	return out, err
}

// ClaimSessionLaunches heartbeats this host daemon and atomically claims pending CLI launch jobs.
func (c *Client) ClaimSessionLaunches(ctx context.Context, in contract.ClaimSessionLaunchesRequest) (contract.ClaimSessionLaunchesResponse, error) {
	var out contract.ClaimSessionLaunchesResponse
	err := c.post(ctx, "/sessions/launches/claim", in, &out)
	return out, err
}

// OpenSSE opens an authenticated Server-Sent Events stream using a no-timeout
// streaming HTTP client (reusing transport settings and auto-refreshing OAuth on 401).
// Callers are responsible for closing the returned response body.
func (c *Client) OpenSSE(ctx context.Context, path string) (*http.Response, error) {
	streamHTTP := &http.Client{Timeout: 0}
	if c.HTTP != nil && c.HTTP.Transport != nil {
		streamHTTP.Transport = c.HTTP.Transport
	}
	build := func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(tok) != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Cache-Control", "no-cache")
		req.Header.Set("User-Agent", "23step")
		return req, nil
	}
	tok, err := c.bearerToken(ctx)
	if err != nil {
		return nil, err
	}
	req, err := build(tok)
	if err != nil {
		return nil, err
	}
	resp, err := streamHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.TokenSource != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		fresh, rerr := c.TokenSource.ForceRefresh(ctx, tok)
		if rerr == nil && fresh != "" {
			req2, berr := build(fresh)
			if berr != nil {
				return nil, berr
			}
			resp, err = streamHTTP.Do(req2)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, ErrUnauthorized
		}
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, ErrUnauthorized
	}
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, &HTTPStatusError{StatusCode: resp.StatusCode, Message: strings.TrimSpace(string(body))}
	}
	return resp, nil
}

// UpdateSessionLaunchStatus reports progress or completion for a claimed session launch job.
func (c *Client) UpdateSessionLaunchStatus(ctx context.Context, launchID string, in contract.UpdateSessionLaunchStatusRequest) error {
	id := strings.TrimSpace(launchID)
	if id == "" {
		return fmt.Errorf("launch id is required")
	}
	return c.post(ctx, "/sessions/launches/"+url.PathEscape(id)+"/status", in, nil)
}

func (c *Client) get(ctx context.Context, path string, dest any) error {
	resp, err := c.doAuth(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+path, nil)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(tok) != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set("User-Agent", "23step")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w", ErrUnauthorized)
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBody, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(respBody))
		}
		return &HTTPStatusError{StatusCode: resp.StatusCode, Message: e.Error}
	}
	if dest == nil || len(respBody) == 0 {
		return nil
	}
	return json.Unmarshal(respBody, dest)
}

func (c *Client) post(ctx context.Context, path string, body any, dest any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := c.doAuth(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Base+path, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if strings.TrimSpace(tok) != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set("User-Agent", "23step")
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w", ErrUnauthorized)
	}
	if resp.StatusCode == http.StatusConflict && strings.Contains(strings.ToLower(string(respBody)), "run is finalized") {
		return fmt.Errorf("%w", ErrFinalized)
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(respBody, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(respBody))
		}
		return &HTTPStatusError{StatusCode: resp.StatusCode, Message: e.Error}
	}
	if dest == nil || len(respBody) == 0 {
		return nil
	}
	return json.Unmarshal(respBody, dest)
}

// Heartbeat tells the API this daemon is still recording runID.
func (c *Client) Heartbeat(ctx context.Context, runID string) error {
	return c.post(ctx, "/runs/"+runID+"/heartbeat", map[string]string{}, nil)
}

// PutImage uploads a PNG to a signed URL or the local-mode upload URL.
// It does not send the bearer token. 412 means the object already exists.
func PutImage(ctx context.Context, httpClient *http.Client, uploadURL string, png []byte) error {
	return PutBlob(ctx, httpClient, uploadURL, contract.ImageContentType, png)
}

// PutThumb uploads a compressed JPEG thumbnail to a signed URL or the local-mode upload URL.
// It does not send the bearer token. 412 means the object already exists.
func PutThumb(ctx context.Context, httpClient *http.Client, uploadURL string, thumbJPEG []byte) error {
	return PutBlob(ctx, httpClient, uploadURL, contract.ThumbContentType, thumbJPEG)
}

// PutBlob uploads image bytes with an explicit Content-Type and generation-match header.
func PutBlob(ctx context.Context, httpClient *http.Client, uploadURL, contentType string, data []byte) error {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set(contract.GenerationMatchHeader, contract.GenerationMatchValue)
	req.ContentLength = int64(len(data))
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusPreconditionFailed {
		return nil
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("put status %d", resp.StatusCode)
	}
	return nil
}
