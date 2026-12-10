package capbridge

import (
	"context"
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/component"
)

func TestImportGuard(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("list Go files: %v (%d files)", err, len(files))
	}
	const internal = "github.com/nwverse/persona/server/internal/"
	for _, name := range files {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, root := range []string{"assistant", "extmgr", "ai"} {
				if path == internal+root || strings.HasPrefix(path, internal+root+"/") {
					t.Errorf("%s imports %s", name, path)
				}
			}
		}
	}
}

func request(t *testing.T, handler http.Handler, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, api+path, strings.NewReader(body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != status || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") || !json.Valid(w.Body.Bytes()) {
		t.Fatalf("%s %s: got HTTP %d, want JSON HTTP %d: %s", method, path, w.Code, status, w.Body.String())
	}
	return w
}

func parseJSON[T any](t *testing.T, r *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestManifestAndLayout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "layout.json")
	layout, err := openLayout(path)
	if err != nil {
		t.Fatal(err)
	}
	b := bridge{layout: layout, broadcast: func(topic string, payload any) error {
		if topic != workspaceChanged || !reflect.DeepEqual(payload, map[string]uint64{"revision": 2}) {
			t.Errorf("broadcast %s %#v", topic, payload)
		}
		return nil
	}}
	h := languageHandler(b.routes())
	initial := parseJSON[workspaceManifest](t, request(t, h, "GET", "/manifest", "", 200))
	if initial.Version != 1 || initial.Revision != 1 || initial.DefaultTab != "home" || len(initial.Routes) != 3 ||
		len(initial.Tabs) != 3 || initial.Tabs[0].Title != "Command Center" {
		t.Fatalf("manifest: %+v", initial)
	}
	block := initial.Routes["home"][0]
	if block.Key != "pools-strip" || block.Source != api+"/ui/pools-strip" || block.Title != "Execution Pools" ||
		!slices.Equal(block.Topics, []string{poolsChanged}) || !block.Enabled {
		t.Fatalf("block: %+v", block)
	}
	update := `{"version":1,"revision":1,"tabs":[{"key":"exec_pools","order":1},{"key":"session_trees","enabled":false}],"routes":{"home":[{"key":"decisions-queue","order":1},{"key":"pools-strip","enabled":false,"source":"/other"}]}}`
	saved := parseJSON[workspaceManifest](t, request(t, h, "PUT", "/layout", update, 200))
	if saved.Revision != 2 || saved.Tabs[0].Key != "exec_pools" || saved.Tabs[2].Enabled ||
		saved.Routes["home"][0].Key != "decisions-queue" || saved.Routes["home"][1].Enabled ||
		saved.Routes["home"][1].Source != block.Source {
		t.Fatalf("updated manifest: %+v", saved)
	}
	request(t, h, "PUT", "/layout", update, 409)
	request(t, h, "PUT", "/layout", `{"routes":{"home":[{"key":"not-registered","enabled":true}]}}`, 400)
	request(t, h, "PUT", "/layout", `{"tabs":[{"key":"home","enabled":false}]}`, 400)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("layout mode: %v, %v", info, err)
	}
	reopened, err := openLayout(path)
	if err != nil {
		t.Fatal(err)
	}
	b.layout = reopened
	if got := parseJSON[workspaceManifest](t, request(t, h, "GET", "/manifest", "", 200)); !reflect.DeepEqual(got, saved) {
		t.Fatalf("reopened: %+v, want %+v", got, saved)
	}
	r := httptest.NewRequest("GET", api+"/manifest", nil)
	r.Header.Set("Accept-Language", "ja")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := parseJSON[workspaceManifest](t, w); got.Tabs[0].Title != "実行プール" {
		t.Fatalf("Japanese manifest: %+v", got)
	}
	b.layout.path = filepath.Join(t.TempDir(), "missing", "layout.json")
	request(t, h, "PUT", "/layout", `{"tabs":[{"key":"exec_pools","order":3}]}`, 500)
	if got := b.layout.read(); got.Revision != saved.Revision {
		t.Fatalf("failed write published revision %d", got.Revision)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (fn roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func newTestBackend(t *testing.T, fn func(*http.Request) (int, string)) *HTTPBackend {
	t.Helper()
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer test-api-token" || r.URL.Host != "hub.example" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		code, body := fn(r)
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	b, err := NewHTTPBackend("http://hub.example", "test-api-token", client)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const testNode = `{"node":{"machine_id":"desk","session_id":"review","title":"Review changes","parent_machine_id":"desk","parent_session_id":"root","state":"in_review","artifact_summary":"Report | 1 file changed (+7/-2)","workspace":{"mode":"isolated_worktree","path":"/work/example"}},"ancestors":[{"machine_id":"desk","session_id":"root","title":"Example root"}]}`

func TestUIViewContracts(t *testing.T) {
	backend := newTestBackend(t, func(r *http.Request) (int, string) {
		switch r.URL.Path {
		case poolsPath:
			return 200, `{"pools":[{"id":"main","name":"Main pool","kind":"node","ready_machines":["desk"],"max_concurrent_tasks":4,"active_tasks":2,"available_slots":2},{"id":"api","kind":"api","available_slots":-1}]}`
		case slotsPath:
			return 200, `{"slots":[{"id":"agent","title":"Agent","kind":"node","pool_id":"main","enabled":true}]}`
		case treePath:
			if r.URL.Query().Get("session_id") == "review" && r.URL.Query().Get("machine_id") == "desk" {
				return 200, testNode
			}
			return 200, `{"trees":[{"node":{"machine_id":"desk","session_id":"root","state":"active"},"projection":{"status":"needs_you","own_status":"working"},"children":[` + testNode + `,{"node":{"machine_id":"desk","session_id":"failed","state":"error"}},{"node":{"machine_id":"desk","session_id":"sleeping","state":"needs_you","hibernated":true}},{"node":{"machine_id":"desk","session_id":"offline","state":"active"},"projection":{"own_status":"offline"}}]}]}`
		case treePath + "/events":
			if r.URL.Query().Get("node_ref") != "session:desk/review" {
				t.Errorf("unexpected events query: %s", r.URL)
			}
			if r.URL.Query().Get("after_id") == "" {
				return 200, `{"events":[{"event_key":"old","kind":"spawned"}],"has_more":true,"next_after_id":5}`
			}
			return 200, `{"events":[{"event_key":"recent","kind":"report","text":"Changes ready"}]}`
		case "/api/v1/machines/desk/git/status":
			if r.URL.Query().Get("cwd") != "/work/example" {
				t.Errorf("unexpected worktree: %s", r.URL)
			}
			return 200, `{"files":[{"path":"example.go","added":7,"deleted":2}]}`
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			return 404, ""
		}
	})
	b := bridge{backend: backend}
	h := languageHandler(b.routes())
	for _, tc := range []struct {
		path   string
		tokens []string
	}{
		{"/ui/pools-strip", []string{`"type":"statGrid"`, `"type":"progress"`, `"type":"row"`, `"max":4`}},
		{"/ui/pools-page", []string{`"type":"card"`, `"type":"picker"`, `"type":"toggle"`, `"value":"main"`, `"value_key":"enabled"`}},
		{"/ui/decisions-queue", []string{`"status":"in_review"`, `"status":"blocked"`, `"status":"error"`, `"status":"needs_you"`,
			`"files_changed":1`, `"type":"open_sheet"`, "/tree/retry", "/tree/resume", "/tree/approve"}},
		{"/ui/tree-page", []string{`"type":"filterChips"`, `"type":"disclosureList"`, `"parent_id":"session:desk/root"`, `"value":"hibernated"`}},
		{"/ui/tree-node/" + url.PathEscape("session:desk/review"), []string{
			`"type":"breadcrumb"`, `"type":"statGrid"`, `"type":"fileTree"`, `"path":"example.go"`, "Changes ready",
			"Example root", "/tree/spawn", "/s/desk/review"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := request(t, h, "GET", tc.path, "", 200)
			for _, token := range tc.tokens {
				if !strings.Contains(w.Body.String(), token) {
					t.Errorf("missing %s in %s", token, w.Body)
				}
			}
		})
	}
	filtered := request(t, h, "GET", "/ui/tree-page?filter=in_review", "", 200).Body.String()
	if strings.Contains(filtered, "session:desk/failed") || !strings.Contains(filtered, `"parent_id":"session:desk/root"`) {
		t.Fatalf("filtered hierarchy: %s", filtered)
	}
}

func TestActionsDispatch(t *testing.T) {
	seen := make([]string, 0)
	backend := newTestBackend(t, func(r *http.Request) (int, string) {
		if r.Method == "GET" && r.URL.Path == slotsPath {
			return 200, `{"slots":[]}`
		}
		if r.Method == "GET" && r.URL.Path == treePath {
			if r.URL.Query().Get("session_id") == "failed" {
				return 200, `{"node":{"machine_id":"desk","session_id":"failed","state":"error","workspace":{"base_cwd":"/work/example"}}}`
			}
			return 200, testNode
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case slotsPath:
			if body["slot_id"] != "agent" || body["pool_id"] != "main" && body["enabled"] != false {
				t.Errorf("slot update: %#v", body)
			}
		case treePath + "/spawn":
			if body["parent_session_id"] != "root" || body["launch_required"] != true {
				t.Errorf("spawn request: %#v", body)
			}
			return 200, testNode
		case treePath + "/resume":
			if body["session_id"] != "review" {
				t.Errorf("resume request: %#v", body)
			}
		case sessionsPath:
			if body["pool"] != "main" || body["machine_id"] != nil || body["sticky_machine"] != "desk" ||
				r.Header.Get("X-Persona-Op-Id") != "test-operation" {
				t.Errorf("retry request: %#v", body)
			}
		case treePath + "/approve":
			if body["machine_id"] != "desk" || body["session_id"] != "review" {
				t.Errorf("approval request: %#v", body)
			}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			return 404, ""
		}
		return 200, `{"ok":true}`
	})
	var broadcasts, notifications []string
	b := bridge{backend: backend, broadcast: func(topic string, payload any) error {
		broadcasts = append(broadcasts, topic+"/"+payload.(map[string]string)["action"])
		return nil
	}, notify: func(_ context.Context, n component.NotifyRequest) (component.NotifyResult, error) {
		notifications = append(notifications, n.Route)
		return component.NotifyResult{Sent: true}, nil
	}}
	h := languageHandler(b.routes())
	for _, tc := range []struct{ action, body string }{
		{"pools/slot", `{"slot_id":"agent","pool_id":"main"}`},
		{"pools/toggle", `{"slot_id":"agent","enabled":false}`},
		{"tree/spawn", `{"parent_machine_id":"desk","parent_session_id":"root","notify":true}`},
		{"tree/resume", `{"machine_id":"desk","session_id":"review"}`},
		{"tree/retry", `{"machine_id":"desk","session_id":"failed","pool_id":"main","idempotency_key":"test-operation"}`},
		{"tree/approve", `{"machine_id":"desk","session_id":"review"}`},
		{"tree/notify-test", `{"route":"/w/home"}`},
		{"tree/notify-test", `{"route":"/w/session_trees/session:desk%2Freview"}`},
	} {
		request(t, h, "POST", "/actions/"+tc.action, tc.body, 200)
	}
	request(t, h, "POST", "/actions/tree/notify-test", `{"route":"/w/%2e%2e/home"}`, 400)
	request(t, h, "POST", "/actions/tree/notify-test", `{"route":"/w/session_trees/session:desk%2F.."}`, 400)
	request(t, h, "POST", "/actions/pools/toggle", `{"slot_id":"agent"}`, 400)
	request(t, h, "POST", "/actions/tree/unknown", `{}`, 404)
	want := []string{"PUT " + slotsPath, "PUT " + slotsPath, "POST " + treePath + "/spawn",
		"POST " + treePath + "/resume", "POST " + sessionsPath, "POST " + treePath + "/approve"}
	if !slices.Equal(seen, want) {
		t.Fatalf("upstream mutations %v, want %v", seen, want)
	}
	want = []string{poolsChanged + "/slot", poolsChanged + "/toggle", treeChanged + "/spawn", treeChanged + "/resume",
		treeChanged + "/retry", treeChanged + "/approve", treeChanged + "/notify-test", treeChanged + "/notify-test"}
	if !slices.Equal(broadcasts, want) || !slices.Equal(notifications, []string{"/w/session_trees/session:desk%2Freview", "/w/home", "/w/session_trees/session:desk%2Freview"}) {
		t.Fatalf("broadcasts %v, notifications %v", broadcasts, notifications)
	}
}

func TestDegradedViewsAndMutations(t *testing.T) {
	for _, code := range []int{404, 503} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			b := bridge{backend: newTestBackend(t, func(*http.Request) (int, string) { return code, "" }),
				layout: &layoutStore{current: defaultLayout()}, broadcast: func(string, any) error {
					t.Error("failed mutations must not broadcast")
					return nil
				}}
			h := languageHandler(b.routes())
			request(t, h, "GET", "/manifest", "", 200)
			for _, path := range []string{"/ui/pools-strip", "/ui/pools-page", "/ui/tree-page", "/ui/decisions-queue", "/ui/tree-node/session:desk%2Freview"} {
				if w := request(t, h, "GET", path, "", 200); !strings.Contains(w.Body.String(), `"status":"unavailable"`) {
					t.Errorf("degraded response: %s", w.Body)
				}
			}
			request(t, h, "POST", "/actions/tree/resume", `{"machine_id":"desk","session_id":"review"}`, code)
		})
	}
}

func TestCurrentHubPoolRoutes(t *testing.T) {
	backend := newTestBackend(t, func(r *http.Request) (int, string) {
		switch r.URL.Path {
		case poolsPath, slotsPath:
			return 404, ""
		case "/api/v1/execution/pools":
			return 200, `{"pools":[{"id":"main"}]}`
		case modelConfigPath:
			return 200, `{"purposes":[{"id":"agent.new","name":"Agent","kind":"launcher","pool":"main","revision":7}]}`
		case modelConfigPath + "/purposes/agent.new":
			raw, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPatch || string(raw) != `{"pool":null,"revision":7}` {
				t.Errorf("purpose patch %s %s", r.Method, raw)
			}
			return 200, "{}"
		default:
			t.Errorf("unexpected endpoint %s", r.URL)
			return 404, ""
		}
	})
	catalog, err := backend.Pools(t.Context())
	if err != nil || len(catalog.Pools) != 1 {
		t.Fatalf("pool catalog: %+v, %v", catalog, err)
	}
	slots, err := backend.Slots(t.Context())
	if err != nil || len(slots) != 1 || slots[0].pool != "main" || !slots[0].enabled {
		t.Fatalf("slots: %+v, %v", slots, err)
	}
	disabled := false
	if err := backend.SetSlot(t.Context(), "agent.new", nil, &disabled); err != nil {
		t.Fatal(err)
	}
}
