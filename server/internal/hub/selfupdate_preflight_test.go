package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

func TestUndeclaredCandidatePreflightDoesNoWork(t *testing.T) {
	// A bare updater has no network, configuration, client inventory, executable or database.
	u := new(updater)
	r := &update.Published{Manifest: &update.Manifest{Protocol: 99}}
	ctx := t.Context()
	if findings, reason := u.candidatePreflight(ctx, r, ""); len(findings) != 0 || reason != "" {
		t.Fatalf("ordinary update: %v %q", findings, reason)
	}
	if n := testing.AllocsPerRun(100, func() { _, _ = u.candidatePreflight(ctx, r, "") }); n != 0 {
		t.Fatalf("ordinary update allocated %g times", n)
	}
}

func TestExplicitClientFloorBlocksInitiatingDeviceAndLeavesControlsReachable(t *testing.T) {
	commit := strings.Repeat("a", 40)
	p := newPublisherWith(t, "v2.0.0", 202611021700, func(m *update.Manifest) {
		m.MinAppBuild, m.Commit = 20, commit
	})
	h, _, target, execs := updatingHub(t, p, update.Release)
	h.build.Commit = commit
	u := h.upd
	h.apps.byCred = map[string]assistantwire.ClientApp{
		"from-request": {Platform: "ios", Version: "1.2", Build: "12"},
		"offline":      {Platform: "android", Version: "1.1", Build: "5"},
	}
	var downloads atomic.Int64
	p.asked = func(path string) {
		if strings.HasSuffix(path, ".gz") {
			downloads.Add(1)
		}
	}
	api := http.NewServeMux()
	u.routes(api)
	ctx := context.WithValue(t.Context(), principalKey{}, principal{ID: "from-request", Role: roleFull, registeredDevice: true})
	ctx = context.WithValue(ctx, requestClientKey{}, requestClient{Platform: "ios-app", Version: "1.2+12"})
	check := httptest.NewRequest(http.MethodPost, "/api/v1/hub/update/check", strings.NewReader(`{}`)).WithContext(ctx)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, check)
	var v updateView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Upgrade == nil || v.CanUpdate || u.wantsAuto() {
		t.Fatalf("active floor was not enforced: %d %s", w.Code, w.Body)
	}
	findings := v.Upgrade.Checks
	if len(findings) != 2 || findings[0].Affected[0] != proto.HubUpgradeAffectedInitiatingClient ||
		findings[0].Severity != proto.HubUpgradeSeverityBlocking || findings[1].Severity != proto.HubUpgradeSeverityWarning ||
		findings[1].Affected[0] != proto.HubUpgradeAffectedOfflineClients {
		t.Fatalf("client findings: %+v", findings)
	}
	for _, body := range []string{`{}`, `{"now":true}`} {
		w = httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/hub/update", strings.NewReader(body)).WithContext(ctx))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "client_incompatible") {
			t.Fatalf("%s switched despite active client: %d %s", body, w.Code, w.Body)
		}
	}
	if data, err := os.ReadFile(target); err != nil || !strings.Contains(string(data), "echo old") || len(execs()) != 0 || downloads.Load() != 0 {
		t.Fatalf("initiating client's check did not preserve the installed program: %v", err)
	}
	app := wsApp(t, h)
	if app == nil {
		t.Fatal("could not receive hello")
	}
	w = httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/hub/update", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("update status: %d %s", w.Code, w.Body)
	}
}

func TestBlockingCandidateAtFinalSwitchCannotBeBypassedByNow(t *testing.T) {
	p := newPublisherWith(t, "v2.0.0", 202611021700, func(m *update.Manifest) { m.MinAppBuild = 20 })
	h, _, target, execs := updatingHub(t, p, update.Release)
	u := h.upd
	r, err := update.CheckFeed(t.Context(), p.srv.Client(), p.srv.URL+"/dl", update.ThisEdition)
	if err != nil {
		t.Fatal(err)
	}
	u.release = r // a checked selection with no prior findings
	ctx := context.WithValue(t.Context(), requestClientKey{}, requestClient{Platform: "ios-app", Version: "1.2+12"})
	if err := u.begin(ctx, true); err != nil {
		t.Fatal(err)
	}
	waitForUpdate(t, u, "preflight refusal", func() bool { return u.view().State == "failed" })
	v := u.view()
	if v.Upgrade == nil || !preflightBlocked(v.Upgrade.Checks) || len(execs()) != 0 {
		t.Fatalf("switch ignored a blocking finding: %+v", v)
	}
	if data, err := os.ReadFile(target); err != nil || !strings.Contains(string(data), "echo old") {
		t.Fatalf("switch changed the installed program: %q %v", data, err)
	}
}

func TestOptInReleaseRejectsInvalidCandidateProcessOutput(t *testing.T) {
	p := newPublisherWith(t, "v2.0.0", 202611021700, func(m *update.Manifest) {
		m.HubPreflight = json.RawMessage(`{"format":1,"client":{"min_app_build":1}}`)
	})
	h, _, _, execs := updatingHub(t, p, update.Release)
	if _, err := h.upd.check(t.Context()); err != nil {
		t.Fatal(err)
	}
	found := h.upd.view().Upgrade
	// This verified fixture answers version -v, but has no candidate preflight command.
	if found == nil || len(found.Checks) != 1 || found.Checks[0].Code != proto.HubUpgradeCodeCheckRequired ||
		found.Checks[0].Severity != proto.HubUpgradeSeverityBlocking || h.upd.wantsAuto() || len(execs()) != 0 {
		t.Fatalf("invalid protocol reply allowed switching: %+v", found)
	}
}
