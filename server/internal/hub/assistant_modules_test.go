package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestAssistantModulesOverBus(t *testing.T) {
	h, srv, _ := newBusHub(t)
	ctx := t.Context()
	builtin := managerDB(t, h)
	if err := builtin.PutSetting(ctx, "modules", nil); err != nil {
		t.Fatal(err)
	}
	dialAssistantWithStore(t, h, srv.URL, false, builtin)

	const manager = "labs-manager"
	dsn, drop, err := dbtest.Own(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.PutSetting(ctx, "modules", assistant.ModuleSwitch{Disabled: []string{"glasses"}}); err != nil {
		t.Fatal(err)
	}
	bus := assistant.NewBusHub(assistant.BusOptions{ID: manager, Hub: srv.URL, Token: busToken(t, h, manager, "Labs manager")})
	svc := assistant.New(assistant.Options{ID: manager, Hub: bus, Store: func() assistant.Store { return store },
		ModulesOff: assistant.ReadModuleSwitch(ctx, store, t.Logf)})
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = bus.Serve(run, svc)
	}()
	t.Cleanup(func() { stop(); <-done })
	eventually(t, 10*time.Second, "the selected manager is online", func() bool { return h.busConnOf(manager) != nil })

	request := func(method, selector, body string, want int) assistantwire.ModuleSwitchView {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, method, srv.URL+assistantwire.ModulesPath, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		r.Header.Set(assistantwire.ManagerHeader, selector)
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %q = %d %s (%v), want %d", method, selector, resp.StatusCode, data, err, want)
		}
		var v assistantwire.ModuleSwitchView
		if want == http.StatusOK {
			if err := json.Unmarshal(data, &v); err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
	const enable = `{"module":"glasses","state":"enabled"}`
	request(http.MethodPut, "", enable, http.StatusBadRequest)
	if got := request(http.MethodGet, "", "", http.StatusOK); len(got.Disabled) != 0 || len(got.Enabled) != 0 {
		t.Fatalf("default manager switch = %+v", got)
	}
	if got := request(http.MethodPut, manager, enable, http.StatusOK); !got.RestartRequired || len(got.Disabled) != 0 {
		t.Fatalf("selected manager switch = %+v", got)
	}
	if got := request(http.MethodGet, manager, "", http.StatusOK); !got.RestartRequired || len(got.Disabled) != 0 {
		t.Fatalf("selected manager read = %+v", got)
	}
	if got := request(http.MethodPut, manager, `{"module":"glasses","state":"disabled"}`, http.StatusOK); got.RestartRequired ||
		!slices.Equal(got.Disabled, []string{"glasses"}) {
		t.Fatalf("selected manager reverted its switch = %+v", got)
	}
	if got := request(http.MethodGet, assistantwire.AssistantID, "", http.StatusOK); len(got.Disabled) != 0 {
		t.Fatalf("write reached the built-in manager: %+v", got)
	}
	var saved assistant.ModuleSwitch
	if found, err := store.Setting(ctx, "modules", &saved); err != nil || !found ||
		!slices.Equal(saved.Disabled, []string{"glasses"}) {
		t.Fatalf("database switch = %+v, found %v, err %v", saved, found, err)
	}
}
