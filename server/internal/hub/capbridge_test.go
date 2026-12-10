package hub

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/capbridge"
	"github.com/nwverse/persona/server/internal/component"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type workspaceRelayBackend struct {
	capbridge.Backend
}

func (workspaceRelayBackend) SetSlot(_ context.Context, id string, pool *proto.ExecutionPoolID, _ *bool) error {
	if id != "agent" || pool == nil || *pool != "test-pool" {
		return capbridge.ErrUnavailable
	}
	return nil
}

func TestCapabilityWorkspaceComponentRelay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const base, id = "http://hub.example", "workspace"
	const prefix = "/api/v1/cap-workspace"
	h := newTestHub(t)
	h.cfg.Assistant.External = true
	store := newMemManagerStore()
	h.bus.idents = store
	token := busTokenPrefix + "test-workspace"
	requireNoError(t, store.SaveBusIdentity(ctx, db.BusIdentity{ID: id, Role: bus.RoleComponent}, hashToken(token)))
	mux := h.routes()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "127.0.0.1:12345"
		mux.ServeHTTP(w, r)
	})}
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		out, in := net.Pipe()
		go func() { _ = server.Serve(newOneConnListener(in)) }()
		return out, nil
	}}
	defer server.Close()
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	backend, err := capbridge.NewHTTPBackend(base, h.cfg.Token, client)
	requireNoError(t, err)
	c, err := capbridge.New(base, token, id, "", workspaceRelayBackend{backend}, component.WithHTTPClient(client))
	requireNoError(t, err)
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			requireEqual(t, err, context.Canceled, "component stopped")
		case <-time.After(5 * time.Second):
			t.Error("component did not stop")
		}
	}()
	eventually(t, 4*time.Second, "workspace component registered", func() bool { return h.componentOwner("cap-workspace") == id })

	call := func(method, path, body, credential string, status int, out any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		requireNoError(t, err)
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(extwire.HeaderRole, "answer")
		resp, err := client.Do(req)
		requireNoError(t, err)
		defer resp.Body.Close()
		requireEqual(t, resp.StatusCode, status, path)
		if out != nil {
			requireNoError(t, json.NewDecoder(resp.Body).Decode(out))
		} else {
			_, _ = io.Copy(io.Discard, resp.Body)
		}
	}
	var registry struct {
		Components []component.Declaration `json:"components"`
	}
	call("GET", "/api/v1/components", "", h.cfg.Token, 200, &registry)
	requireEqual(t, len(registry.Components), 1, "one registered component")
	decl := registry.Components[0]
	requireEqual(t, decl.ID, id, "component ID")
	if !slices.Equal(decl.Capabilities, []string{"workspace_sdui_v1", "execution_pools", "session_tree"}) ||
		!slices.Equal(decl.WSEvents, []string{"cap.workspace.changed", "cap.pools.changed", "cap.tree.changed"}) ||
		len(decl.UIEntries) != 3 || decl.UIEntries[0].Path != "/w/home" ||
		decl.UIEntries[1].Path != "/w/session_trees" || decl.UIEntries[2].Path != "/w/exec_pools" {
		t.Fatalf("workspace declaration: %+v", decl)
	}
	var manifest struct {
		Revision   int    `json:"revision"`
		DefaultTab string `json:"default_tab"`
	}
	call("GET", prefix+"/manifest", "", token, 401, nil)
	call("GET", prefix+"/manifest", "", h.cfg.Token, 200, &manifest)
	requireEqual(t, manifest.DefaultTab, "home", "default tab")
	var degraded struct {
		Status string `json:"status"`
	}
	call("GET", prefix+"/ui/tree-node/session:desk%2Freview", "", h.cfg.Token, 200, &degraded)
	requireEqual(t, degraded.Status, "unavailable", "tree detail with no Assistant")

	app, _, err := websocket.Dial(ctx, "ws://hub.example/api/v1/ws", &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer " + h.cfg.Token}},
	})
	requireNoError(t, err)
	defer app.CloseNow()
	requireNoError(t, app.Write(ctx, websocket.MessageText, []byte(`{"type":"client_hello","features":["ws_notify"]}`)))
	awaitEvent := func(name string) map[string]any {
		t.Helper()
		for {
			var message map[string]any
			requireNoError(t, wsjson.Read(ctx, app, &message))
			if message["type"] == name {
				return message
			}
		}
	}
	awaitEvent("client_hello_ack")
	call("PUT", prefix+"/layout", `{"revision":1,"tabs":[{"key":"exec_pools","order":0}]}`, h.cfg.Token, 200, &manifest)
	requireEqual(t, manifest.Revision, 2, "updated manifest revision")
	requireEqual(t, awaitEvent("cap.workspace.changed")[ManagerQuery], id, "workspace event sender")
	call("POST", prefix+"/actions/pools/slot", `{"slot_id":"agent","pool_id":"test-pool"}`, h.cfg.Token, 200, nil)
	requireEqual(t, awaitEvent("cap.pools.changed")[ManagerQuery], id, "pools event sender")
	call("POST", prefix+"/actions/tree/notify-test", `{"route":"/w/session_trees"}`, h.cfg.Token, 200, nil)
	requireEqual(t, awaitEvent("notify")["route"], "/w/session_trees", "notification deep link")
	requireEqual(t, awaitEvent("cap.tree.changed")[ManagerQuery], id, "tree event sender")
}
