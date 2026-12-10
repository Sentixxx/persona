package capbridge

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func openTestLocal(t *testing.T, path string, upstream *HTTPBackend) *LocalBackend {
	t.Helper()
	b, err := NewLocalBackend(path, upstream)
	mustLocal(t, err)
	return b
}

func mustLocal(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func nodeResult(t *testing.T, raw json.RawMessage, err error) proto.SessionTreeNode {
	t.Helper()
	mustLocal(t, err)
	var out struct {
		Node proto.SessionTreeNode `json:"node"`
	}
	mustLocal(t, json.Unmarshal(raw, &out))
	return out.Node
}

func TestLocalPoolCRUDAndSlotPersistence(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	b := openTestLocal(t, path, nil)
	handler := (&bridge{backend: b}).routes()
	request(t, handler, "PUT", "/pools/coding", `{"name":"Coding","machines":["desk"],"max_concurrent_tasks":3}`, 200)
	request(t, handler, "PUT", "/pools/api", `{"kind":"api"}`, 200)
	request(t, handler, "POST", "/actions/pools/slot", `{"slot_id":"agent","pool_id":"coding"}`, 200)
	request(t, handler, "POST", "/actions/pools/toggle", `{"slot_id":"agent","enabled":false}`, 200)
	request(t, handler, "POST", "/actions/pools/slot", `{"slot_id":"agent","pool_id":"api"}`, 400)
	request(t, handler, "PUT", "/pools/coding", `{"kind":"api"}`, 409)

	b = openTestLocal(t, path, nil)
	slots, err := b.Slots(ctx)
	mustLocal(t, err)
	if len(slots) != 1 || slots[0].pool != "coding" || slots[0].enabled {
		t.Fatalf("reloaded slots: %+v", slots)
	}
	handler = (&bridge{backend: b}).routes()
	request(t, handler, "POST", "/actions/pools/toggle", `{"slot_id":"agent","enabled":true}`, 200)
	request(t, handler, "PUT", "/pools/coding", `{"name":"Updated","max_concurrent_tasks":2}`, 200)
	catalog := parseJSON[proto.ExecutionPoolCatalogView](t, request(t, handler, "GET", "/pools", "", 200))
	if len(catalog.Pools) != 2 || catalog.Pools[1].Name != "Updated" || catalog.Pools[1].AvailableSlots != 2 {
		t.Fatalf("updated catalog: %+v", catalog)
	}
	request(t, handler, "DELETE", "/pools/coding", "", 200)
	request(t, handler, "POST", "/actions/pools/toggle", `{"slot_id":"agent","enabled":true}`, 400)
	request(t, handler, "DELETE", "/pools/coding", "", 404)
	b = openTestLocal(t, path, nil)
	slots, err = b.Slots(ctx)
	mustLocal(t, err)
	if slots[0].pool != "" || slots[0].enabled {
		t.Fatalf("cleared binding: %+v", slots[0])
	}
	info, err := os.Stat(path)
	mustLocal(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode: %v", info.Mode())
	}
}

func TestLocalSessionTreeLifecycle(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.json")
	b := openTestLocal(t, path, nil)
	handler := (&bridge{backend: b}).routes()
	request(t, handler, "POST", "/tree/roots", `{"machine_id":"desk","session_id":"root","title":"Project"}`, 200)
	in := proto.SessionTreeSpawnRequest{ParentMachineID: "desk", ParentSessionID: "root", Title: "Work", IdempotencyKey: "first"}
	raw, err := b.Spawn(ctx, in)
	child := nodeResult(t, raw, err)
	if child.ParentSessionID != "root" || child.Depth != 1 || child.RootSessionID != "root" || child.SessionID == "" {
		t.Fatalf("spawned node: %+v", child)
	}
	b = openTestLocal(t, path, nil)
	raw, err = b.Spawn(ctx, in)
	if duplicate := nodeResult(t, raw, err); duplicate.SessionID != child.SessionID {
		t.Fatalf("spawn retry duplicated the child: %+v", duplicate)
	}
	in.Title = "Different request"
	_, err = b.Spawn(ctx, in)
	if !statusIs(err, http.StatusConflict) {
		t.Fatalf("changed idempotency request: %v", err)
	}
	ref := proto.SessionTreeResumeRequest{Machine: "desk", Session: child.SessionID}
	state := NodeStateUpdate{SessionTreeStateRequest: proto.SessionTreeStateRequest{
		MachineID: ref.Machine, SessionID: ref.Session, State: proto.SessionTreeStateWaiting,
	}, Hibernated: new(true)}
	_, err = b.SetNodeState(ctx, state)
	mustLocal(t, err)
	b = openTestLocal(t, path, nil)
	raw, err = b.Resume(ctx, ref)
	if resumed := nodeResult(t, raw, err); resumed.Hibernated || resumed.State != proto.SessionTreeStateActive {
		t.Fatalf("resumed node: %+v", resumed)
	}
	state.State, state.Hibernated = proto.SessionTreeStateError, nil
	_, err = b.SetNodeState(ctx, state)
	mustLocal(t, err)
	raw, err = b.Retry(ctx, ref, "", "Try again", "again")
	retry := nodeResult(t, raw, err)
	if retry.SessionID == child.SessionID || retry.PredecessorRef != child.EntityRef() || retry.RetryCount != 1 {
		t.Fatalf("retry: %+v", retry)
	}
	state.SessionID, state.State = retry.SessionID, proto.SessionTreeStateInReview
	_, err = b.SetNodeState(ctx, state)
	mustLocal(t, err)
	b = openTestLocal(t, path, nil)
	retryRef := proto.SessionTreeResumeRequest{Machine: "desk", Session: retry.SessionID}
	raw, err = b.Approve(ctx, retryRef)
	if done := nodeResult(t, raw, err); done.State != proto.SessionTreeStateCompleted {
		t.Fatalf("approved node: %+v", done)
	}
	b = openTestLocal(t, path, nil)
	tree, err := b.Tree(ctx)
	mustLocal(t, err)
	if len(tree.Trees) != 1 || len(tree.Trees[0].Children) != 2 || tree.Trees[0].Rollup.Completed != 1 {
		t.Fatalf("reloaded tree: %+v", tree)
	}
	events, err := b.Events(ctx, retry.EntityRef())
	mustLocal(t, err)
	if len(events) != 3 || events[2].ReportKind != "approved" {
		t.Fatalf("reloaded events: %+v", events)
	}
	handler = (&bridge{backend: b}).routes()
	request(t, handler, "PUT", "/tree/config", `{"machine_id":"desk","session_id":"root","title":"Renamed"}`, 200)
	request(t, handler, "DELETE", "/tree?machine_id=desk&session_id=root", "", 409)
	request(t, handler, "DELETE", "/tree?machine_id=desk&session_id="+retry.SessionID, "", 200)
	request(t, handler, "GET", "/tree?machine_id=desk&session_id="+retry.SessionID, "", 404)
}

func TestLocalWorktreeAllocationSurvivesFailedStart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.json")
	var allocations, starts int
	var op string
	savedCheckout := "/work/checkouts/review"
	statusPath := savedCheckout
	hub := newTestBackend(t, func(r *http.Request) (int, string) {
		switch r.URL.Path {
		case machinePath("desk") + "/worktree/add":
			allocations++
			return 200, `{"path":"/work/checkouts/review","branch":"review","workspace_id":"checkout"}`
		case machinePath("desk") + "/worktree/status":
			var in map[string]string
			mustLocal(t, json.NewDecoder(r.Body).Decode(&in))
			if in["cwd"] != savedCheckout {
				t.Errorf("checking wrong checkout: %q", in["cwd"])
			}
			body, err := json.Marshal(proto.WorktreeStatus{Worktree: true, Ours: true, Path: statusPath, Root: "/work/repo"})
			mustLocal(t, err)
			return 200, string(body)
		case sessionsPath:
			starts++
			var start sessionStart
			mustLocal(t, json.NewDecoder(r.Body).Decode(&start))
			if starts == 1 {
				op = start.ClientMsgID
				stored := openTestLocal(t, path, nil).state.Load()
				if receipt := stored.Launches[op]; receipt.Checkout == nil || receipt.Checkout.Path != savedCheckout ||
					receipt.Node != "" || len(stored.Nodes) != 1 {
					t.Fatalf("checkout was not saved before dispatch: %+v", receipt)
				}
				return 502, `{}`
			}
			if start.ClientMsgID != op || start.Cwd != savedCheckout || start.WorkspaceID != "checkout" || start.Permission != "plan" {
				t.Fatalf("retry did not reuse the launch: %+v", start)
			}
			return 200, `{"session":{"machine_id":"desk","session_id":"child","cwd":"/work/checkouts/review"}}`
		default:
			t.Fatalf("unexpected request %s", r.URL)
			return 404, ""
		}
	})

	b := openTestLocal(t, path, hub)
	_, err := b.Root(ctx, proto.SessionTreeRootRequest{MachineID: "desk", SessionID: "root", Workspace: proto.SessionWorkspaceBinding{Path: "/work/repo"}})
	mustLocal(t, err)
	req := proto.SessionTreeSpawnRequest{ParentMachineID: "desk", ParentSessionID: "root", CreateWorktree: true}
	_, err = b.Spawn(ctx, req)
	if !statusIs(err, http.StatusBadGateway) {
		t.Fatalf("first start: %v", err)
	}
	b = openTestLocal(t, path, hub)
	raw, err := b.Spawn(ctx, req)
	child := nodeResult(t, raw, err)
	if allocations != 1 || starts != 2 || child.Workspace.Path != savedCheckout {
		t.Fatalf("allocations=%d starts=%d child=%+v", allocations, starts, child)
	}
	ref := proto.SessionTreeResumeRequest{Machine: "desk", Session: child.SessionID}
	_, err = b.SetNodeState(ctx, NodeStateUpdate{
		SessionTreeStateRequest: proto.SessionTreeStateRequest{MachineID: ref.Machine, SessionID: ref.Session, State: proto.SessionTreeStateWaiting},
		Hibernated:              new(true),
	})
	mustLocal(t, err)
	statusPath = "/work/checkouts/different"
	_, err = b.Resume(ctx, ref)
	if !statusIs(err, http.StatusConflict) || starts != 2 {
		t.Fatalf("resumed with an invalid saved checkout: %v, starts=%d", err, starts)
	}
}

func TestLocalWriterRequiresStrictStart(t *testing.T) {
	ctx := t.Context()
	hub := newTestBackend(t, func(r *http.Request) (int, string) {
		t.Fatalf("writer reached ordinary Hub endpoint %s", r.URL)
		return 500, ""
	})
	b := openTestLocal(t, filepath.Join(t.TempDir(), "state.json"), hub)
	_, err := b.Root(ctx, proto.SessionTreeRootRequest{MachineID: "desk", SessionID: "root"})
	mustLocal(t, err)
	_, err = b.Spawn(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: "desk", ParentSessionID: "root", CreateWorktree: true,
		Policy:    &proto.SessionTreePolicy{AllowWrite: true},
		Workspace: proto.SessionWorkspaceBinding{BaseCWD: "/work/repo"},
	})
	if !errors.Is(err, errStandaloneWriter) {
		t.Fatalf("spawn writer: %v", err)
	}
}

func TestHybridLocalLaunchAndRecovery(t *testing.T) {
	var mode atomic.Int32
	mode.Store(http.StatusServiceUnavailable)
	var starts []sessionStart
	hub := newTestBackend(t, func(r *http.Request) (int, string) {
		if r.URL.Path == sessionsPath && r.Method == http.MethodPost {
			var start sessionStart
			mustLocal(t, json.NewDecoder(r.Body).Decode(&start))
			if r.Header.Get("X-Persona-Op-Id") != start.ClientMsgID || start.ClientMsgID == "" {
				t.Errorf("missing Hub operation receipt: %+v", start)
			}
			starts = append(starts, start)
			return 200, `{"session":{"machine_id":"desk","session_id":"hub-session","cwd":"/work"}}`
		}
		if mode.Load() == 200 && r.URL.Path == poolsPath {
			return 200, `{"pools":[{"id":"upstream"}]}`
		}
		if mode.Load() == 200 {
			return 200, `{"trees":[]}`
		}
		if mode.Load() == http.StatusServiceUnavailable {
			return 503, `{"code":"assistant_offline"}`
		}
		return int(mode.Load()), ""
	})
	path := filepath.Join(t.TempDir(), "state.json")
	local := openTestLocal(t, path, hub)
	b := NewHybridBackend(hub, local)
	ctx := t.Context()
	mustLocal(t, b.SavePool(ctx, proto.ExecutionPoolConfig{ID: "coding", Machines: []string{"desk"}, Launcher: "codex"}))
	pool := proto.ExecutionPoolID("coding")
	mustLocal(t, b.SetSlot(ctx, "agent", &pool, nil))
	raw, err := b.Root(ctx, proto.SessionTreeRootRequest{MachineID: "desk", SessionID: "root", DefaultPool: "coding",
		Workspace: proto.SessionWorkspaceBinding{Path: "/work"}})
	nodeResult(t, raw, err)
	raw, err = b.Spawn(ctx, proto.SessionTreeSpawnRequest{ParentMachineID: "desk", ParentSessionID: "root", Prompt: "Review", IdempotencyKey: "request"})
	child := nodeResult(t, raw, err)
	if child.SessionID != "hub-session" || len(starts) != 1 || starts[0].Pool != "" || starts[0].Launcher != "codex" ||
		starts[0].ParentSession != "root" || starts[0].Cwd != "/work" || starts[0].Permission != "plan" {
		t.Fatalf("standalone launch: node=%+v starts=%+v", child, starts)
	}
	_, err = b.SetNodeState(ctx, NodeStateUpdate{SessionTreeStateRequest: proto.SessionTreeStateRequest{
		MachineID: "desk", SessionID: child.SessionID, State: proto.SessionTreeStateWaiting,
	}, Hibernated: new(true)})
	mustLocal(t, err)
	mode.Store(http.StatusNotFound)
	b = NewHybridBackend(hub, openTestLocal(t, path, hub))
	raw, err = b.Resume(ctx, proto.SessionTreeResumeRequest{Machine: "desk", Session: child.SessionID})
	if resumed := nodeResult(t, raw, err); resumed.Hibernated || len(starts) != 2 || starts[1].ResumeID != child.SessionID {
		t.Fatalf("standalone resume: node=%+v starts=%+v", resumed, starts)
	}
	catalog, err := b.Pools(ctx)
	mustLocal(t, err)
	if len(catalog.Pools) != 1 || catalog.Pools[0].ID != "coding" {
		t.Fatalf("fallback catalog: %+v", catalog)
	}
	mode.Store(http.StatusOK)
	catalog, err = b.Pools(ctx)
	mustLocal(t, err)
	if len(catalog.Pools) != 1 || catalog.Pools[0].ID != "coding" {
		t.Fatalf("upstream recovery hid persisted local state: %+v", catalog)
	}
}

func TestHybridKeepsUpstreamAuthorityThroughErrors(t *testing.T) {
	ctx := t.Context()
	var code int
	hub := newTestBackend(t, func(r *http.Request) (int, string) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == poolsPath || r.URL.Path == treePath) &&
			r.URL.Query().Get("session_id") == "":
			return 200, `{}`
		case code == http.StatusServiceUnavailable:
			return code, `{"code":"assistant_offline"}`
		default:
			return code, `{}`
		}
	})
	path := filepath.Join(t.TempDir(), "state.json")
	local := openTestLocal(t, path, nil)
	b := NewHybridBackend(hub, local)
	for _, failure := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusServiceUnavailable} {
		code = failure
		_, err := b.Root(ctx, proto.SessionTreeRootRequest{MachineID: "desk", SessionID: "root"})
		if !statusIs(err, failure) {
			t.Fatalf("root after HTTP %d: %v", failure, err)
		}
	}
	b = NewHybridBackend(hub, openTestLocal(t, path, nil))
	code = http.StatusNotFound
	_, err := b.Node(ctx, proto.SessionTreeResumeRequest{Machine: "desk", Session: "root"})
	if !statusIs(err, http.StatusNotFound) || len(b.local.state.Load().Nodes) != 0 {
		t.Fatalf("upstream pin lost after restart: %v", err)
	}
}

func TestHybridDialFailureAndAtomicCommit(t *testing.T) {
	client := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return nil, &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	})}
	hub, err := NewHTTPBackend("http://hub.example", "test-api-token", client)
	mustLocal(t, err)
	path := filepath.Join(t.TempDir(), "state.json")
	b := openTestLocal(t, path, nil)
	hybrid := NewHybridBackend(hub, b)
	var parallel sync.WaitGroup
	for _, id := range []proto.ExecutionPoolID{"first", "second"} {
		parallel.Go(func() { mustLocal(t, hybrid.SavePool(t.Context(), proto.ExecutionPoolConfig{ID: id})) })
	}
	parallel.Wait()
	reloaded := openTestLocal(t, path, nil)
	pools, err := reloaded.Pools(t.Context())
	mustLocal(t, err)
	if len(pools.Pools) != 2 {
		t.Fatalf("parallel writes: %+v", pools)
	}
	broken := openTestLocal(t, filepath.Join(t.TempDir(), "state.json"), nil)
	mustLocal(t, os.Mkdir(broken.path, 0o700))
	err = broken.SavePool(context.Background(), proto.ExecutionPoolConfig{ID: "unwritten"})
	if err == nil || !strings.Contains(err.Error(), "rename") {
		t.Fatalf("expected atomic write failure, got %v", err)
	}
	pools, err = broken.Pools(t.Context())
	mustLocal(t, err)
	if len(pools.Pools) != 0 {
		t.Fatalf("failed write changed snapshot: %+v", pools)
	}
}
