package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// hubAPI is the narrow HTTP projection contract this extension reads and controls.
// It intentionally depends only on stable Hub HTTP projections so storage/kernel
// refactors underneath Core do not break native mobile views.
type hubAPI interface {
	ListSessionTrees(ctx context.Context, view string) (sessionTreeListResponse, error)
	ResumeSessionTree(ctx context.Context, machineID, sessionID string) error
	CancelSessionTree(ctx context.Context, machineID, sessionID string) error
	ListExecutionPools(ctx context.Context) (executionPoolCatalogView, error)
	GetExecutionTopology(ctx context.Context) (executionTopologyView, error)
	ResolveExecutionPool(ctx context.Context, poolID string) (executionPoolResolveResult, error)
}

type httpHubAPI struct {
	baseURL string
	token   string
	client  *http.Client
}

func newHTTPHubAPI(baseURL, token string) *httpHubAPI {
	return &httpHubAPI{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		client:  &http.Client{Timeout: 12 * time.Second},
	}
}

func (c *httpHubAPI) doJSON(ctx context.Context, method, path string, query url.Values, body, out any) error {
	if c == nil || c.baseURL == "" {
		return errors.New("hub base URL is empty")
	}
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &apiErr)
		msg := strings.TrimSpace(apiErr.Message)
		if msg == "" {
			msg = strings.TrimSpace(apiErr.Error)
		}
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("hub %s %s: %d %s", method, path, resp.StatusCode, msg)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

func (c *httpHubAPI) ListSessionTrees(ctx context.Context, view string) (sessionTreeListResponse, error) {
	q := url.Values{}
	if v := strings.TrimSpace(view); v != "" && v != "all" {
		q.Set("view", v)
	}
	var out sessionTreeListResponse
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/sessions/tree", q, nil, &out)
	return out, err
}

func (c *httpHubAPI) ResumeSessionTree(ctx context.Context, machineID, sessionID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/tree/resume", nil, map[string]string{
		"machine_id": machineID,
		"session_id": sessionID,
	}, nil)
}

func (c *httpHubAPI) CancelSessionTree(ctx context.Context, machineID, sessionID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v1/sessions/tree/cancel", nil, map[string]string{
		"machine_id": machineID,
		"session_id": sessionID,
	}, nil)
}

func (c *httpHubAPI) ListExecutionPools(ctx context.Context) (executionPoolCatalogView, error) {
	var out executionPoolCatalogView
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/execution/pools", nil, nil, &out)
	return out, err
}

func (c *httpHubAPI) GetExecutionTopology(ctx context.Context) (executionTopologyView, error) {
	var out executionTopologyView
	err := c.doJSON(ctx, http.MethodGet, "/api/v1/execution/topology", nil, nil, &out)
	return out, err
}

func (c *httpHubAPI) ResolveExecutionPool(ctx context.Context, poolID string) (executionPoolResolveResult, error) {
	var out executionPoolResolveResult
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/execution/pools/resolve", nil, map[string]string{
		"pool": poolID,
	}, &out)
	return out, err
}

// --- Wire DTOs mirroring stable Hub HTTP projections ---

type sessionTreeListCounts struct {
	Total     int `json:"total"`
	Active    int `json:"active"`
	Running   int `json:"running"`
	Attention int `json:"attention"`
	NeedsYou  int `json:"needs_you"`
	Unread    int `json:"unread"`
	Trees     int `json:"trees"`
	History   int `json:"history"`
}

type sessionTreeListResponse struct {
	Trees  []sessionTreeView     `json:"trees"`
	Counts sessionTreeListCounts `json:"counts"`
}

type sessionTreeRollup struct {
	Total     int `json:"total"`
	Active    int `json:"active,omitempty"`
	Waiting   int `json:"waiting,omitempty"`
	NeedsYou  int `json:"needs_you,omitempty"`
	Working   int `json:"working,omitempty"`
	Unread    int `json:"unread,omitempty"`
	Error     int `json:"error,omitempty"`
	Attention int `json:"attention,omitempty"`
}

type sessionTreeProjection struct {
	OwnStatus            string `json:"own_status"`
	Status               string `json:"status"`
	Bucket               string `json:"bucket"`
	Title                string `json:"title,omitempty"`
	Preview              string `json:"preview,omitempty"`
	Activity             string `json:"activity,omitempty"`
	ProjectName          string `json:"project_name,omitempty"`
	PlaceLabel           string `json:"place_label,omitempty"`
	Branch               string `json:"branch,omitempty"`
	Agent                string `json:"agent,omitempty"`
	Model                string `json:"model,omitempty"`
	ContextPct           *int   `json:"context_pct,omitempty"`
	Host                 string `json:"host,omitempty"`
	Unread               bool   `json:"unread,omitempty"`
	NeedsYou             bool   `json:"needs_you,omitempty"`
	HasError             bool   `json:"has_error,omitempty"`
	Hibernated           bool   `json:"hibernated,omitempty"`
	EffectiveDefaultPool string `json:"effective_default_pool,omitempty"`
}

type sessionTreeNode struct {
	MachineID   string `json:"machine_id"`
	SessionID   string `json:"session_id"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Repo        string `json:"repo,omitempty"`
	DefaultPool string `json:"default_pool,omitempty"`
	Zone        string `json:"zone,omitempty"`
	TodoID      string `json:"todo_id,omitempty"`
	State       string `json:"state"`
	Hibernated  bool   `json:"hibernated,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

type sessionTreeView struct {
	Node       sessionTreeNode        `json:"node"`
	Rollup     sessionTreeRollup      `json:"rollup"`
	Projection *sessionTreeProjection `json:"projection,omitempty"`
	Children   []sessionTreeView      `json:"children,omitempty"`
}

type executionPoolView struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name,omitempty"`
	Kind               string   `json:"kind"`
	Strategy           string   `json:"strategy,omitempty"`
	Description        string   `json:"description,omitempty"`
	Disabled           bool     `json:"disabled,omitempty"`
	MaxConcurrentTasks int      `json:"max_concurrent_tasks,omitempty"`
	ReadyMachines      []string `json:"ready_machines"`
	ActiveTasks        int      `json:"active_tasks"`
	AvailableSlots     int      `json:"available_slots"`
}

type executionPoolCatalogView struct {
	Revision int64               `json:"revision"`
	Pools    []executionPoolView `json:"pools"`
}

type executionTopologyZone struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	Machines    []string `json:"machines,omitempty"`
}

type executionTopologyView struct {
	Revision int64                   `json:"revision"`
	Zones    []executionTopologyZone `json:"zones,omitempty"`
}

type executionSpec struct {
	Agent string `json:"agent,omitempty"`
	Model string `json:"model,omitempty"`
}

type executionPoolResolveResult struct {
	PoolID   string        `json:"pool_id"`
	PoolName string        `json:"pool_name,omitempty"`
	Machine  string        `json:"machine,omitempty"`
	Launcher string        `json:"launcher,omitempty"`
	Spec     executionSpec `json:"spec"`
	Reason   string        `json:"reason"`
	Verdict  string        `json:"verdict"`
}
