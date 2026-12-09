package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/23Step/23step/cli/pkg/watchtower"
)

const (
	maxWatchtowerConfigBodyBytes = 4 << 20
	maxWatchtowerAlertBodyBytes  = 1 << 20
)

// CreateWatchtowerAlertRequest is the payload sent to POST /api/watchtower/alerts.
type CreateWatchtowerAlertRequest struct {
	RunID          string   `json:"run_id,omitempty"`
	ShareID        string   `json:"share_id,omitempty"`
	SessionID      string   `json:"session_id,omitempty"`
	Source         string   `json:"source"`
	ConfigFile     string   `json:"config_file"`
	RuleID         string   `json:"rule_id"`
	RuleName       string   `json:"rule_name"`
	Action         string   `json:"action"` // ask | deny | alert
	EventType      string   `json:"event_type,omitempty"`
	ToolName       string   `json:"tool_name,omitempty"`
	Target         string   `json:"target,omitempty"`
	Severity       string   `json:"severity,omitempty"`
	Category       string   `json:"category,omitempty"`
	Message        string   `json:"message,omitempty"`
	MatchPreview   string   `json:"match_preview,omitempty"`
	Pattern        string   `json:"pattern,omitempty"`
	Harness        string   `json:"harness,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	Hostname       string   `json:"hostname,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	TaintTags      []string `json:"taint_tags,omitempty"`
	SchemaHash     string   `json:"schema_hash,omitempty"`
	PrevSchemaHash string   `json:"prev_schema_hash,omitempty"`
}

// GetWatchtowerConfig fetches GET /api/watchtower/config with an optional If-None-Match ETag.
// When the server responds 304 Not Modified, notModified is true and err is nil.
func (c *Client) GetWatchtowerConfig(ctx context.Context, ifNoneMatch string) (watchtower.ConfigBundle, bool, error) {
	var out watchtower.ConfigBundle
	etagReq := strings.TrimSpace(ifNoneMatch)
	resp, err := c.doAuth(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/api/watchtower/config", nil)
		if err != nil {
			return nil, err
		}
		if etagReq != "" {
			req.Header.Set("If-None-Match", etagReq)
		}
		if strings.TrimSpace(tok) != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		req.Header.Set("User-Agent", "23step")
		return req, nil
	})
	if err != nil {
		return out, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return out, true, nil
	}
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxWatchtowerConfigBodyBytes))
	if err != nil {
		return out, false, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return out, false, fmt.Errorf("%w", ErrUnauthorized)
	}
	if resp.StatusCode/100 != 2 {
		return out, false, parseHTTPStatusError(resp.StatusCode, respBody)
	}
	if len(respBody) > 0 {
		if err := json.Unmarshal(respBody, &out); err != nil {
			return out, false, err
		}
	}
	if out.ETag == "" {
		out.ETag = strings.TrimSpace(resp.Header.Get("ETag"))
	}
	return out, false, nil
}

// PostWatchtowerInventory reports passively discovered MCP servers, tools, skills,
// rule files, and hooks to POST /api/watchtower/inventory.
func (c *Client) PostWatchtowerInventory(ctx context.Context, items []watchtower.InventoryReportItem) error {
	if len(items) == 0 {
		return nil
	}
	return c.post(ctx, "/api/watchtower/inventory", map[string]any{
		"items": items,
	}, nil)
}

// CreateWatchtowerAlert submits a policy or network alert to POST /api/watchtower/alerts.
func (c *Client) CreateWatchtowerAlert(ctx context.Context, req CreateWatchtowerAlertRequest) (watchtower.AlertRecord, error) {
	return c.postWatchtowerAlert(ctx, "/api/watchtower/alerts", req)
}

// GetWatchtowerAlert fetches the current state of an alert from GET /api/watchtower/alerts/{id}.
func (c *Client) GetWatchtowerAlert(ctx context.Context, id string) (watchtower.AlertRecord, error) {
	var out watchtower.AlertRecord
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return out, fmt.Errorf("alert id is required")
	}
	resp, err := c.doAuth(ctx, func(tok string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/api/watchtower/alerts/"+url.PathEscape(cleanID), nil)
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
		return out, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxWatchtowerAlertBodyBytes))
	if err != nil {
		return out, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return out, fmt.Errorf("%w", ErrUnauthorized)
	}
	if resp.StatusCode/100 != 2 {
		return out, parseHTTPStatusError(resp.StatusCode, respBody)
	}
	return decodeWatchtowerAlert(respBody)
}

// ResolveWatchtowerAlert submits an approval/denial/vote decision to POST /api/watchtower/alerts/{id}/resolve.
func (c *Client) ResolveWatchtowerAlert(ctx context.Context, id, decision string) (watchtower.AlertRecord, error) {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return watchtower.AlertRecord{}, fmt.Errorf("alert id is required")
	}
	cleanDecision := strings.TrimSpace(decision)
	if cleanDecision == "" {
		return watchtower.AlertRecord{}, fmt.Errorf("decision is required")
	}
	return c.postWatchtowerAlert(ctx, "/api/watchtower/alerts/"+url.PathEscape(cleanID)+"/resolve", map[string]string{
		"decision": cleanDecision,
	})
}

func (c *Client) postWatchtowerAlert(ctx context.Context, path string, body any) (watchtower.AlertRecord, error) {
	var out watchtower.AlertRecord
	raw, err := json.Marshal(body)
	if err != nil {
		return out, err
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
		return out, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxWatchtowerAlertBodyBytes))
	if err != nil {
		return out, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return out, fmt.Errorf("%w", ErrUnauthorized)
	}
	if resp.StatusCode/100 != 2 {
		return out, parseHTTPStatusError(resp.StatusCode, respBody)
	}
	return decodeWatchtowerAlert(respBody)
}

func decodeWatchtowerAlert(raw []byte) (watchtower.AlertRecord, error) {
	var out watchtower.AlertRecord
	if len(bytes.TrimSpace(raw)) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	if out.ID == "" {
		var wrapped struct {
			Alert watchtower.AlertRecord `json:"alert"`
		}
		if json.Unmarshal(raw, &wrapped) == nil && (wrapped.Alert.ID != "" || wrapped.Alert.Status != "") {
			return wrapped.Alert, nil
		}
	}
	return out, nil
}

func parseHTTPStatusError(statusCode int, body []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	if e.Error == "" {
		e.Error = strings.TrimSpace(string(body))
	}
	return &HTTPStatusError{StatusCode: statusCode, Message: e.Error}
}
