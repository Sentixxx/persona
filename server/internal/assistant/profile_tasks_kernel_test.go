package assistant

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestTasksKernelSettingsLifecycle(t *testing.T) {
	store := &memStore{}
	hub := newFakeHub().withMachine()
	service := newServiceOn(t, hub, store)
	service.id = "example-manager"
	check := func(s *Service, method, body string, wantKernel, wantTodosV2 bool) string {
		t.Helper()
		response, state := permissionSettingsRequest(t, s, method, "/api/v1/assistant", s.id, "full", body)
		var wire struct {
			TasksKernel json.RawMessage `json:"tasks_kernel"`
		}
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s: got %d %s, want 200", method, body, response.Code, response.Body)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &wire); err != nil {
			t.Fatal(err)
		}
		if string(wire.TasksKernel) != strconv.FormatBool(wantKernel) || state.TodosV2 != wantTodosV2 {
			t.Fatalf("%s %s: got tasks_kernel=%q and todos_v2=%t, want %t and %t", method, body, wire.TasksKernel, state.TodosV2, wantKernel, wantTodosV2)
		}
		if method == http.MethodPut {
			snapshot := hub.lastSnapshot()
			if snapshot.Seq == 0 || snapshot.TasksKernel != wantKernel {
				t.Fatalf("%s %s: snapshot %d has tasks_kernel=%t, want %t", method, body, snapshot.Seq, snapshot.TasksKernel, wantKernel)
			}
		}
		return state.SettingsRevision
	}

	defaultRevision := check(service, http.MethodGet, "", false, true)
	if got := check(service, http.MethodPut, `{"tasks_kernel":true}`, true, true); got != defaultRevision {
		t.Fatalf("enabling tasks_kernel changed the to-do settings revision to %q, want %q", got, defaultRevision)
	}
	if !slices.Contains(hub.events, string(assistantwire.SettingsChangedEventType)) {
		t.Fatal("enabling tasks_kernel did not broadcast a settings change")
	}

	reloaded := newServiceOn(t, hub, store)
	reloaded.id = service.id
	check(reloaded, http.MethodGet, "", true, true)
	check(reloaded, http.MethodPut, `{"tasks_kernel":null}`, true, true)
	todosOptOutRevision := check(reloaded, http.MethodPut, `{"todos_v2":false}`, true, false)
	if got := check(reloaded, http.MethodPut, `{"tasks_kernel":false}`, false, false); got != todosOptOutRevision {
		t.Fatalf("disabling tasks_kernel changed the to-do settings revision to %q, want %q", got, todosOptOutRevision)
	}
	check(reloaded, http.MethodPut, `{"todos_v2":true}`, false, true)

	var stored map[string]json.RawMessage
	if ok, err := store.Setting(t.Context(), settingsKey, &stored); err != nil || !ok || string(stored["tasks_kernel"]) != "false" {
		t.Fatalf("explicit false was not persisted: tasks_kernel=%s, found=%t, err=%v", stored["tasks_kernel"], ok, err)
	}
}

func TestTasksKernelManagerHelloNamesWireSupport(t *testing.T) {
	b := NewBusHub(BusOptions{})
	params := b.client.HelloParams().(map[string]any)
	if caps := params["capabilities"].([]string); !slices.Contains(caps, assistantwire.CapabilityTaskContracts) {
		t.Fatalf("manager.hello omitted %q from %v", assistantwire.CapabilityTaskContracts, caps)
	}
}

func TestTasksKernelSettingsValidation(t *testing.T) {
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})
	manager := s.managerIdentity()
	for _, tc := range []struct {
		name, target, role, body string
		status                   int
	}{
		{"string", manager, "full", `{"tasks_kernel":"true","todos_v2":false}`, http.StatusBadRequest},
		{"number", manager, "full", `{"tasks_kernel":1}`, http.StatusBadRequest},
		{"missing manager", "", "full", `{"tasks_kernel":true}`, http.StatusBadRequest},
		{"other manager", "another", "full", `{"tasks_kernel":true}`, http.StatusForbidden},
		{"read-only role", manager, "read", `{"tasks_kernel":true}`, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, _ := permissionSettingsRequest(t, s, http.MethodPut, "/api/v1/assistant", tc.target, tc.role, tc.body)
			if response.Code != tc.status {
				t.Fatalf("PUT returned %d %s, want %d", response.Code, response.Body, tc.status)
			}
		})
	}
	if saved, ok := s.savedSettings(t.Context()); !ok || saved.TasksKernel.isSet() || saved.TodosV2 != nil {
		t.Fatal("a rejected patch changed the saved preferences")
	}
}
