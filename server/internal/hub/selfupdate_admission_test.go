package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func prepareControlledAttempt(t *testing.T, dir string) (installupgrade.InstallState, update.Pending) {
	t.Helper()
	root := filepath.Dir(dir)
	store := installState(dir)
	p := update.Pending{FromBuild: 1, ToBuild: 2, Target: filepath.Join(root, "program"), Prev: filepath.Join(root, "previous")}
	intent, err := installupgrade.NewSwitchIntent(installupgrade.NewCandidateID(), filepath.Join(root, "backup"), []string{"hub"}, []string{p.Prev})
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.Begin(intent)
	if err != nil {
		t.Fatal(err)
	}
	p.ControlledAttempt = id.String()
	if err := update.Save(update.PendingPath(dir), p); err != nil {
		t.Fatal(err)
	}
	return store, p
}

func TestHubUpgradeRecoveryBlocksAllUpdateTriggers(t *testing.T) {
	h := newTestHub(t)
	u := h.upd
	u.dir = filepath.Join(t.TempDir(), "update")
	store, p := prepareControlledAttempt(t, u.dir)
	id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
	if err := store.MarkMayCommit(id); err != nil {
		t.Fatal(err)
	}
	app := wsApp(t, h)
	if _, err := u.check(t.Context()); !errors.Is(err, errUpgradeRecovery) {
		t.Fatalf("scheduled check: %v", err)
	}
	u.install(t.Context(), true)
	if u.running || u.now {
		t.Fatal("the scheduler reserved an update")
	}
	live := testUpdateEvent(t, nextTyped(t, app, "hub_update"))
	if live.Upgrade == nil || live.Upgrade.Attempt.Phase != proto.HubUpgradePhaseRecoveryBlocked {
		t.Fatalf("event: %+v", live)
	}

	api := http.NewServeMux()
	u.routes(api)
	for _, route := range []struct{ path, body string }{
		{"/api/v1/hub/update/check", `{}`},
		{"/api/v1/hub/update/check", `{"preview":true}`},
		{"/api/v1/hub/update", `{}`},
		{"/api/v1/hub/update", `{"now":true}`},
		{"/api/v1/hub/update", `{"target":"latest"}`},
		{"/api/v1/hub/update/backups/snapshot/apply", `{}`},
	} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.body)))
		var got updateView
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &got) != nil ||
			got.Upgrade == nil || got.Upgrade.Attempt.Phase != proto.HubUpgradePhaseRecoveryBlocked || got.State != "failed" || got.CanUpdate ||
			strings.Contains(w.Body.String(), p.Prev) {
			t.Fatalf("%s %s: %d %s", route.path, route.body, w.Code, w.Body)
		}
	}
	if _, err := u.boot(); !errors.Is(err, installupgrade.ErrInstallState) {
		t.Fatalf("database startup gate: %v", err)
	}
}

func TestEdgeControlledRollbackBoundary(t *testing.T) {
	for _, phase := range []string{"ordinary", "prepared", "may_commit", "damaged", "unknown"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "update")
			p := update.Pending{FromBuild: 1, ToBuild: 2, Target: filepath.Join(root, "program"), Prev: filepath.Join(root, "previous")}
			if phase == "ordinary" {
				if err := update.Save(update.PendingPath(dir), p); err != nil {
					t.Fatal(err)
				}
			} else {
				store, pending := prepareControlledAttempt(t, dir)
				p = pending
				if phase == "may_commit" {
					id, _ := installupgrade.ParseAttemptID(p.ControlledAttempt)
					if err := store.MarkMayCommit(id); err != nil {
						t.Fatal(err)
					}
				}
				if phase == "damaged" || phase == "unknown" {
					data := map[string]string{"damaged": "{", "unknown": `{"version":100}`}[phase]
					path := filepath.Join(filepath.Dir(store.DiagnosticPath()), "attempt.json")
					if err := os.WriteFile(path, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			for path, body := range map[string]string{p.Target: "candidate", p.Prev: "previous"} {
				if err := os.WriteFile(path, []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
			}
			path, rolledBack, err := restoreUpdateIn(dir, p.ToBuild, nil)
			data, readErr := os.ReadFile(p.Target)
			switch phase {
			case "ordinary", "prepared":
				if !rolledBack || err != nil || path != p.Target || readErr != nil || string(data) != "previous" {
					t.Fatalf("pre-commit rollback: %q %v %v, program %q %v", path, rolledBack, err, data, readErr)
				}
				if err := admitEdgeStart(dir, path, 0); err != nil {
					t.Fatal(err)
				}
			default:
				if rolledBack || !errors.Is(err, installupgrade.ErrInstallState) || readErr != nil || string(data) != "candidate" {
					t.Fatalf("unsafe rollback: %q %v %v, program %q %v", path, rolledBack, err, data, readErr)
				}
				if err := admitEdgeStart(dir, p.Prev, 0); err == nil {
					t.Fatal("Edge allowed a fallback start")
				}
				if _, err := os.Stat(installState(dir).DiagnosticPath()); err != nil {
					t.Fatalf("local checklist: %v", err)
				}
			}
		})
	}
}
