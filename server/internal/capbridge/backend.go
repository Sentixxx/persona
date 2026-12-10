package capbridge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrUnavailable means an optional upstream capability cannot currently be used.
var ErrUnavailable = errors.New("workspace capability unavailable")

// Backend reads projections and delegates workspace mutations to the source of truth.
type Backend interface {
	Pools(context.Context) (proto.ExecutionPoolCatalogView, error)
	SavePool(context.Context, proto.ExecutionPoolConfig) error
	DeletePool(context.Context, proto.ExecutionPoolID) error
	Slots(context.Context) ([]Slot, error)
	SetSlot(ctx context.Context, id string, pool *proto.ExecutionPoolID, enabled *bool) error
	Tree(context.Context) (proto.SessionTreeListResponse, error)
	Node(context.Context, proto.SessionTreeResumeRequest) (proto.SessionTreeView, error)
	Root(context.Context, proto.SessionTreeRootRequest) (json.RawMessage, error)
	ConfigureNode(context.Context, proto.SessionTreeConfigRequest) (json.RawMessage, error)
	SetNodeState(context.Context, NodeStateUpdate) (json.RawMessage, error)
	DeleteNode(context.Context, proto.SessionTreeResumeRequest) error
	Events(context.Context, proto.EntityRef) ([]proto.SessionTreeEvent, error)
	Worktree(context.Context, proto.SessionTreeNode) ([]proto.SessionTreeDiffFile, error)
	Spawn(context.Context, proto.SessionTreeSpawnRequest) (json.RawMessage, error)
	Resume(context.Context, proto.SessionTreeResumeRequest) (json.RawMessage, error)
	Retry(ctx context.Context, ref proto.SessionTreeResumeRequest, pool proto.ExecutionPoolID, prompt, key string) (json.RawMessage, error)
	Approve(context.Context, proto.SessionTreeResumeRequest) (json.RawMessage, error)
}

// Slot describes a binding control and the kind of pool it accepts.
type Slot struct {
	id, title string
	kind      proto.ExecutionPoolKind
	pool      proto.ExecutionPoolID
	enabled   bool
}

// NewSlot creates a binding for a Backend's workspace projection.
func NewSlot(id, title string, kind proto.ExecutionPoolKind, pool proto.ExecutionPoolID, enabled bool) Slot {
	return Slot{id: id, title: title, kind: kind, pool: pool, enabled: enabled}
}

// HTTPBackend calls the Hub's authenticated REST endpoints.
type HTTPBackend struct {
	hub, token string
	client     http.Client
}

// NewHTTPBackend constructs the REST adapter. The token is a Hub API credential.
func NewHTTPBackend(hub, token string, client *http.Client) (*HTTPBackend, error) {
	base, err := url.Parse(hub)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" ||
		!slices.Contains([]string{"http", "https", "ws", "wss"}, base.Scheme) {
		return nil, errors.New("a valid Hub URL is required")
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("a Hub API token is required")
	}
	c := *cmp.Or(client, http.DefaultClient)
	if c.Timeout == 0 {
		c.Timeout = 15 * time.Second
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &HTTPBackend{hub: hub, token: strings.TrimSpace(token), client: c}, nil
}

const (
	poolsPath       = "/api/v1/execution-pools"
	legacyPoolsPath = "/api/v1/execution/pools"
	slotsPath       = poolsPath + "/slots"
	treePath        = "/api/v1/sessions/tree"
	sessionsPath    = "/api/v1/sessions"
	modelConfigPath = "/api/v1/model-config"
)

type upstreamError struct {
	status int
	code   string
}

func (e *upstreamError) Error() string { return fmt.Sprintf("Hub returned HTTP %d", e.status) }

func statusIs(err error, status int) bool {
	e, ok := errors.AsType[*upstreamError](err)
	return ok && e.status == status
}

func unavailable(err error) bool {
	return errors.Is(err, ErrUnavailable) || statusIs(err, http.StatusNotFound) || statusIs(err, http.StatusServiceUnavailable)
}

func canSelectLocal(err error) bool {
	e, ok := errors.AsType[*upstreamError](err)
	return errors.Is(err, ErrUnavailable) ||
		ok && (e.status == http.StatusNotImplemented ||
			e.status == http.StatusServiceUnavailable && e.code == assistantwire.CodeAssistantOffline)
}

func (b *HTTPBackend) call(ctx context.Context, method, path string, query url.Values, body, out any) error {
	endpoint, err := bus.HTTPURL(b.hub, path)
	if err != nil {
		return err
	}
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Accept", "application/json")
	if lang := i18n.From(ctx); lang != "" {
		req.Header.Set("Accept-Language", string(lang))
	}
	if reader != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if start, ok := body.(sessionStart); ok && start.ClientMsgID != "" {
		req.Header.Set("X-Persona-Op-Id", start.ClientMsgID)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		e, network := errors.AsType[*net.OpError](err)
		// Probe reads can fall back on transport failures. A failed write can
		// only be known undelivered if the connection could not be opened.
		if ctx.Err() == nil && (network && e.Op == "dial" ||
			method == http.MethodGet && (network || errors.Is(err, io.EOF) || errors.Is(err, context.DeadlineExceeded))) {
			return errors.Join(ErrUnavailable, err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var problem struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&problem)
		return &upstreamError{status: resp.StatusCode, code: problem.Code}
	}
	const limit = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if len(raw) > limit {
		return errors.New("Hub response is too large")
	}
	if out == nil || len(raw) == 0 && resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (b *HTTPBackend) Pools(ctx context.Context) (proto.ExecutionPoolCatalogView, error) {
	var out proto.ExecutionPoolCatalogView
	err := b.call(ctx, http.MethodGet, poolsPath, nil, nil, &out)
	if statusIs(err, http.StatusNotFound) {
		err = b.call(ctx, http.MethodGet, legacyPoolsPath, nil, nil, &out)
	}
	return out, err
}

func (b *HTTPBackend) writePool(ctx context.Context, method string, id proto.ExecutionPoolID, body any) error {
	// Select the collection first. A missing pool on a live collection is a
	// normal resource error and should not select another upstream endpoint.
	var catalog proto.ExecutionPoolCatalogView
	path := poolsPath
	err := b.call(ctx, http.MethodGet, path, nil, nil, &catalog)
	if statusIs(err, http.StatusNotFound) {
		path = legacyPoolsPath
		err = b.call(ctx, http.MethodGet, path, nil, nil, &catalog)
	}
	if err != nil {
		return err
	}
	return b.call(ctx, method, path+"/"+url.PathEscape(string(id)), nil, body, nil)
}

func (b *HTTPBackend) SavePool(ctx context.Context, pool proto.ExecutionPoolConfig) error {
	return b.writePool(ctx, http.MethodPut, pool.ID, pool)
}

func (b *HTTPBackend) DeletePool(ctx context.Context, id proto.ExecutionPoolID) error {
	return b.writePool(ctx, http.MethodDelete, id, nil)
}

type purposeBinding struct {
	ID       string                `json:"id"`
	Name     string                `json:"name"`
	Kind     string                `json:"kind"`
	Revision int64                 `json:"revision"`
	Pool     proto.ExecutionPoolID `json:"pool"`
}

func (b *HTTPBackend) purposes(ctx context.Context) ([]purposeBinding, error) {
	var out struct {
		Purposes []purposeBinding `json:"purposes"`
	}
	err := b.call(ctx, http.MethodGet, modelConfigPath, nil, nil, &out)
	return out.Purposes, err
}

func (b *HTTPBackend) Slots(ctx context.Context) ([]Slot, error) {
	var out struct {
		Slots []struct {
			ID      string                  `json:"id"`
			Title   string                  `json:"title"`
			Kind    proto.ExecutionPoolKind `json:"kind"`
			Pool    proto.ExecutionPoolID   `json:"pool_id"`
			Enabled *bool                   `json:"enabled"`
		} `json:"slots"`
	}
	err := b.call(ctx, http.MethodGet, slotsPath, nil, nil, &out)
	if !statusIs(err, http.StatusNotFound) {
		slots := make([]Slot, 0, len(out.Slots))
		for _, s := range out.Slots {
			enabled := s.Pool != ""
			if s.Enabled != nil {
				enabled = *s.Enabled
			}
			slots = append(slots, NewSlot(s.ID, s.Title, s.Kind, s.Pool, enabled))
		}
		return slots, err
	}
	// Older Hubs store one binding per model purpose, with a revision for safe updates.
	purposes, err := b.purposes(ctx)
	slots := make([]Slot, 0, len(purposes))
	for _, p := range purposes {
		kind := proto.ExecutionPoolNode
		if p.Kind == "api" {
			kind = proto.ExecutionPoolAPI
		}
		slots = append(slots, NewSlot(p.ID, p.Name, kind, p.Pool, p.Pool != ""))
	}
	return slots, err
}

func (b *HTTPBackend) SetSlot(ctx context.Context, id string, pool *proto.ExecutionPoolID, enabled *bool) error {
	input := struct {
		ID      string                 `json:"slot_id"`
		Pool    *proto.ExecutionPoolID `json:"pool_id,omitempty"`
		Enabled *bool                  `json:"enabled,omitempty"`
	}{id, pool, enabled}
	// Probe the collection for legacy compatibility before sending a mutation.
	// A 404 from PUT can mean the requested slot does not exist.
	err := b.call(ctx, http.MethodGet, slotsPath, nil, nil, nil)
	if err == nil {
		return b.call(ctx, http.MethodPut, slotsPath, nil, input, nil)
	}
	if !statusIs(err, http.StatusNotFound) {
		return err
	}
	purposes, err := b.purposes(ctx)
	if err != nil {
		return err
	}
	for _, p := range purposes {
		if p.ID != id {
			continue
		}
		selected := p.Pool
		if pool != nil {
			selected = *pool
		}
		if enabled != nil && !*enabled {
			selected = ""
		} else if enabled != nil && selected == "" {
			return &upstreamError{status: http.StatusBadRequest}
		}
		if selected == p.Pool {
			return nil
		}
		patch := map[string]any{"revision": p.Revision, "pool": nil}
		if selected != "" {
			patch["pool"] = selected
		}
		return b.call(ctx, http.MethodPatch, modelConfigPath+"/purposes/"+url.PathEscape(p.ID), nil, patch, nil)
	}
	return &upstreamError{status: http.StatusNotFound}
}

func (b *HTTPBackend) Tree(ctx context.Context) (proto.SessionTreeListResponse, error) {
	var out proto.SessionTreeListResponse
	err := b.call(ctx, http.MethodGet, treePath, url.Values{"scope": {"all"}}, nil, &out)
	return out, err
}

func (b *HTTPBackend) Node(ctx context.Context, ref proto.SessionTreeResumeRequest) (proto.SessionTreeView, error) {
	var out proto.SessionTreeView
	err := b.call(ctx, http.MethodGet, treePath, url.Values{"machine_id": {ref.Machine}, "session_id": {ref.Session}}, nil, &out)
	return out, err
}

func (b *HTTPBackend) Events(ctx context.Context, ref proto.EntityRef) ([]proto.SessionTreeEvent, error) {
	const recentLimit = 12
	query := url.Values{"node_ref": {string(ref)}, "limit": {"200"}}
	var recent []proto.SessionTreeEvent
	for cursor := int64(0); ; {
		var page struct {
			Events []proto.SessionTreeEvent `json:"events"`
			Next   int64                    `json:"next_after_id"`
			More   bool                     `json:"has_more"`
		}
		if err := b.call(ctx, http.MethodGet, treePath+"/events", query, nil, &page); err != nil {
			return recent, err
		}
		recent = append(recent, page.Events...)
		if len(recent) > recentLimit {
			recent = slices.Clone(recent[len(recent)-recentLimit:])
		}
		if !page.More || page.Next <= cursor {
			return recent, nil
		}
		cursor = page.Next
		query.Set("after_id", strconv.FormatInt(cursor, 10))
	}
}

func (b *HTTPBackend) Worktree(ctx context.Context, node proto.SessionTreeNode) ([]proto.SessionTreeDiffFile, error) {
	if node.Workspace.Mode != proto.WorkspaceModeIsolatedWorktree || node.Workspace.Path == "" {
		return nil, nil
	}
	var out struct {
		Files []proto.SessionTreeDiffFile `json:"files"`
	}
	err := b.call(ctx, http.MethodGet, "/api/v1/machines/"+url.PathEscape(node.MachineID)+"/git/status",
		url.Values{"cwd": {node.Workspace.Path}}, nil, &out)
	return out.Files, err
}

func (b *HTTPBackend) mutate(ctx context.Context, path string, body any) (json.RawMessage, error) {
	var out json.RawMessage
	err := b.call(ctx, http.MethodPost, path, nil, body, &out)
	return out, err
}

func (b *HTTPBackend) Root(ctx context.Context, req proto.SessionTreeRootRequest) (json.RawMessage, error) {
	return b.mutate(ctx, treePath+"/roots", req)
}

func (b *HTTPBackend) ConfigureNode(ctx context.Context, req proto.SessionTreeConfigRequest) (json.RawMessage, error) {
	var out json.RawMessage
	err := b.call(ctx, http.MethodPut, treePath+"/config", nil, req, &out)
	return out, err
}

func (b *HTTPBackend) SetNodeState(ctx context.Context, req NodeStateUpdate) (json.RawMessage, error) {
	if req.Hibernated != nil {
		return nil, ErrUnavailable
	}
	return b.mutate(ctx, treePath+"/state", req.SessionTreeStateRequest)
}

func (b *HTTPBackend) DeleteNode(ctx context.Context, ref proto.SessionTreeResumeRequest) error {
	err := b.call(ctx, http.MethodDelete, treePath, url.Values{"machine_id": {ref.Machine}, "session_id": {ref.Session}}, nil, nil)
	if statusIs(err, http.StatusMethodNotAllowed) {
		return ErrUnavailable
	}
	return err
}

func (b *HTTPBackend) Spawn(ctx context.Context, input proto.SessionTreeSpawnRequest) (json.RawMessage, error) {
	input.LaunchRequired = true
	return b.mutate(ctx, treePath+"/spawn", input)
}

func (b *HTTPBackend) Resume(ctx context.Context, ref proto.SessionTreeResumeRequest) (json.RawMessage, error) {
	return b.mutate(ctx, treePath+"/resume", ref)
}

func (b *HTTPBackend) Approve(ctx context.Context, ref proto.SessionTreeResumeRequest) (json.RawMessage, error) {
	return b.mutate(ctx, assistantwire.SessionTreeApprovePath, ref)
}

type sessionStart struct {
	Machine        string                `json:"machine_id,omitempty"`
	Cwd            string                `json:"cwd,omitempty"`
	Pool           proto.ExecutionPoolID `json:"pool,omitempty"`
	StickyMachine  string                `json:"sticky_machine,omitempty"`
	MachineDirs    map[string]string     `json:"machine_dirs,omitempty"`
	Prompt         string                `json:"prompt,omitempty"`
	ClientMsgID    string                `json:"client_msg_id,omitempty"`
	ResumeID       string                `json:"resume_session_id,omitempty"`
	WorkspaceID    string                `json:"workspace_id,omitempty"`
	Launcher       string                `json:"launcher,omitempty"`
	Runtime        string                `json:"runtime,omitempty"`
	Channel        string                `json:"channel,omitempty"`
	Model          string                `json:"model,omitempty"`
	Effort         string                `json:"effort,omitempty"`
	Speed          string                `json:"speed,omitempty"`
	Permission     string                `json:"permission_mode,omitempty"`
	TabName        string                `json:"tab_name,omitempty"`
	Host           string                `json:"host,omitempty"`
	ParentMachine  string                `json:"parent_machine_id,omitempty"`
	ParentSession  string                `json:"parent_session_id,omitempty"`
	SubagentOrigin string                `json:"subagent_origin,omitempty"`
}

func (b *HTTPBackend) Retry(ctx context.Context, ref proto.SessionTreeResumeRequest, pool proto.ExecutionPoolID, prompt, key string) (json.RawMessage, error) {
	view, err := b.Node(ctx, ref)
	if err != nil {
		return nil, err
	}
	n := view.Node
	if !retryableNode(view) {
		return nil, &upstreamError{status: http.StatusConflict}
	}
	if pool == "" && hibernated(view) {
		return b.Resume(ctx, ref)
	}
	pool = cmp.Or(pool, proto.ExecutionPoolID(defaultPool(view)))
	prompt = cmp.Or(prompt, n.Instructions, n.Description)
	if n.ParentEntityRef() != "" {
		return b.Spawn(ctx, proto.SessionTreeSpawnRequest{
			IdempotencyKey: key, ParentMachineID: n.ParentMachineID, ParentSessionID: n.ParentSessionID,
			Title: n.Title, Description: n.Description, Instructions: n.Instructions, Prompt: prompt,
			DefaultPool: string(pool), Directories: n.Directories, Policy: &n.Policy,
			Workspace:      proto.SessionWorkspaceBinding{Mode: n.Workspace.Mode},
			CreateWorktree: n.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree,
		})
	}
	start := sessionStart{Machine: n.MachineID, Cwd: cmp.Or(n.Workspace.BaseCWD, n.Workspace.Path), Prompt: prompt, ClientMsgID: key}
	if pool != "" {
		start.Pool, start.StickyMachine, start.Machine, start.Cwd = pool, n.MachineID, "", ""
		start.MachineDirs = n.MachineDirs()
		if view.Projection != nil && len(view.Projection.EffectiveDirectories) > 0 {
			inherited := proto.SessionTreeNode{Directories: view.Projection.EffectiveDirectories}
			start.MachineDirs = inherited.MachineDirs()
		}
		if cwd := cmp.Or(n.Workspace.BaseCWD, n.Workspace.Path); start.MachineDirs[n.MachineID] == "" && cwd != "" {
			start.MachineDirs[n.MachineID] = cwd
		}
	}
	return b.mutate(ctx, sessionsPath, start)
}
