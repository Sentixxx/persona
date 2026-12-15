package repomirrors

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func openMirrorStore(t *testing.T) (*Component, fakeHost, *memRepoMirrorStore) {
	store := newMemRepoMirrorStore()
	host := newTestHost(t, store)
	return New(host), host, store
}

func TestDefaultPolicyAPIAndLegacySettingsWrite(t *testing.T) {
	c, _, st := openMirrorStore(t)
	mux := mirrorMux(t, c)
	read := func(method, body string) repositorywire.RepoMirrorDefaultPolicy {
		t.Helper()
		w := mirrorRequest(mux, "", method, assistantwire.RepoMirrorDefaultsPath, body)
		var got struct {
			Manager string
			Policy  repositorywire.RepoMirrorDefaultPolicy
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Manager != "manager-test" {
			t.Fatalf("%s defaults: %d %s", method, w.Code, w.Body)
		}
		return got.Policy
	}
	if got := read(http.MethodGet, ""); got != repositorywire.DefaultRepoMirrorPolicy() || got.Mode != repositorywire.RepoMirrorOnDemand {
		t.Fatalf("fresh settings = %+v", got)
	}
	for _, bad := range []string{`{}`, `{"mode":"manual"}`, `{"mode":"auto_sync","sync_interval_minutes":14}`, `{"mode":"off","sync_interval_minutes":1441}`} {
		if w := mirrorRequest(mux, "", http.MethodPut, assistantwire.RepoMirrorDefaultsPath, bad); w.Code != 400 {
			t.Fatalf("PUT %s: %d %s", bad, w.Code, w.Body)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if w := mirrorRequest(mux, "read", method, assistantwire.RepoMirrorDefaultsPath, ""); w.Code != 403 {
			t.Fatalf("read-only %s: %d %s", method, w.Code, w.Body)
		}
	}

	if err := st.PutSetting(t.Context(), "assistant", map[string]string{"timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	want := read(http.MethodPut, `{"mode":"on_demand","sync_interval_minutes":1440}`)
	if want.Mode != repositorywire.RepoMirrorOnDemand || want.SyncIntervalMinutes != 1440 {
		t.Fatalf("saved policy = %+v", want)
	}
	// An older Manager knows only its entire settings document.
	legacy := map[string]string{"timezone": "Asia/Tokyo"}
	if err := st.PutSetting(t.Context(), "assistant", legacy); err != nil {
		t.Fatal(err)
	}
	if got := read(http.MethodGet, ""); got != want {
		t.Fatalf("legacy rewrite changed mirror defaults: %+v", got)
	}
	var saved map[string]string
	if ok, err := st.Setting(t.Context(), "assistant", &saved); err != nil || !ok || len(saved) != 1 || saved["timezone"] != legacy["timezone"] {
		t.Fatalf("assistant settings = %v, found = %v, err = %v", saved, ok, err)
	}
	rec, err := c.enroll(t.Context(), st, "dev1", "repo_use")
	if err != nil || rec == nil || !rec.Enabled || rec.AutoSync || rec.ManualOnly || !rec.NextSyncAt.IsZero() || rec.SyncIntervalMinutes != 1440 {
		t.Fatalf("on-demand enrollment = %+v, %v", rec, err)
	}
	read(http.MethodPut, `{"mode":"off"}`)
	if rec, err := c.enroll(t.Context(), st, "dev1", "repo_off"); err != nil || rec != nil {
		t.Fatalf("off enrollment = %+v, %v", rec, err)
	}
}

func TestWorkspaceMirrorSelectionRespectsOverridesAndNodeSupport(t *testing.T) {
	c, host, st := openMirrorStore(t)
	mux := mirrorMux(t, c)
	put := func(path, body string) {
		t.Helper()
		if w := mirrorRequest(mux, "", http.MethodPut, path, body); w.Code != 200 {
			t.Fatalf("PUT %s: %d %s", path, w.Code, w.Body)
		}
	}
	const repo = "/api/v1/assistant/repositories/"
	put(assistantwire.RepoMirrorDefaultsPath, `{"mode":"off","sync_interval_minutes":60}`)
	put(repo+"manual/mirrors/dev1", `{"enabled":true,"manual_only":true}`)
	put(repo+"legacy/mirrors/dev1", `{"enabled":true,"auto_sync":false}`)
	put(repo+"disabled/mirrors/dev1", `{"enabled":false}`)

	for _, bad := range []string{`{"enabled":true,"auto_sync":true,"manual_only":true}`, `{"enabled":false,"manual_only":true}`} {
		if response := mirrorRequest(mux, "", http.MethodPut, repo+"manual/mirrors/dev1", bad); response.Code != 400 {
			t.Fatalf("PUT %s: %d %s", bad, response.Code, response.Body)
		}
	}
	host.HandleCalls(func(_ context.Context, _ string, method string, _ any) (any, error) {
		t.Fatalf("unexpected RPC: %s", method)
		return nil, nil
	})
	req := workspaceRequest(registeredRepo("manual"), registeredRepo("legacy"), registeredRepo("disabled"), registeredRepo("new"))
	result, err := c.PrepareWorkspace(t.Context(), req, true, func(_ context.Context, sent taskworkspace.Request) (taskworkspace.Record, error) {
		if !sent.InlineMirrorRefresh || !slices.Equal(sent.MirrorRepos, []string{"legacy"}) || !slices.Equal(sent.MirrorCacheOnlyRepos, []string{"manual"}) {
			t.Fatalf("mirror selection = %v, cache-only selection = %v", sent.MirrorRepos, sent.MirrorCacheOnlyRepos)
		}
		// The DELETE cannot get in front of a refresh authorized in this prepare.
		if w := mirrorRequest(mux, "", http.MethodDelete, repo+"legacy/mirrors/dev1", ""); w.Code != 409 {
			t.Fatalf("DELETE during prepare: %d %s", w.Code, w.Body)
		}
		return taskworkspace.Record{Error: taskworkspace.Failure(taskworkspace.MirrorSyncRequired, "source", "", "manual", "")}, nil
	})
	if err != nil || result.Error == nil || result.Error.Code != taskworkspace.MirrorSyncRequired || result.Error.Reason == "" {
		t.Fatalf("manual-only cache miss: %+v, %v", result.Error, err)
	}
	if rec, err := st.RepoMirror(t.Context(), "dev1", "new"); err != nil || rec != nil {
		t.Fatalf("the off policy admitted a new mirror: %+v, %v", rec, err)
	}
	_, err = c.PrepareWorkspace(t.Context(), req, false, func(context.Context, taskworkspace.Request) (taskworkspace.Record, error) {
		t.Fatal("prepare was sent to a Node incapable of enforcing manual-only")
		return taskworkspace.Record{}, nil
	})
	var problem *taskworkspace.Problem
	if !errors.As(err, &problem) || problem.Code != "unsupported" || problem.RepoID != "manual" {
		t.Fatalf("unsupported cache-only prepare returned %v", err)
	}

	// An older Node returns its observation through the separate ensure RPC.
	legacy := workspaceRequest(registeredRepo("legacy"))
	syncedAt := time.Now().UTC().Truncate(time.Microsecond)
	host.HandleCalls(func(_ context.Context, _ string, method string, raw any) (any, error) {
		if in, ok := raw.(repositorywire.MirrorEnsureRequest); !ok || method != repositorywire.MethodRepoMirrorEnsure || in.RepoID != "legacy" {
			t.Fatalf("unexpected legacy RPC: %s %+v", method, raw)
		}
		return repositorywire.MirrorInfo{RepoID: "legacy", Exists: true, LastSyncedAt: syncedAt, Fetched: true}, nil
	})
	_, err = c.PrepareWorkspace(t.Context(), legacy, false, func(_ context.Context, sent taskworkspace.Request) (taskworkspace.Record, error) {
		if sent.InlineMirrorRefresh || !slices.Equal(sent.MirrorRepos, []string{"legacy"}) || len(sent.MirrorCacheOnlyRepos) != 0 {
			t.Fatalf("legacy prepare got %+v", sent)
		}
		return taskworkspace.Record{State: "ready"}, nil
	})
	if rec, readErr := st.RepoMirror(t.Context(), "dev1", "legacy"); err != nil || readErr != nil || rec == nil || !rec.LastSyncedAt.Equal(syncedAt) {
		t.Fatalf("legacy prepare lost the ensure result: %+v, %v, %v", rec, readErr, err)
	}
}

func TestRepoMirrorQueuedSyncRechecksMachinePolicy(t *testing.T) {
	service, host, store := openMirrorStore(t)
	now := time.Now().UTC()
	service.now = func() time.Time { return now }
	host.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		t.Fatalf("stale sync issued %s", method)
		return nil, nil
	})
	mux := mirrorMux(t, service)
	const path = "/api/v1/assistant/repositories/repo_web/mirrors/dev1"
	put := func(body string) {
		t.Helper()
		if response := mirrorRequest(mux, "", http.MethodPut, path, body); response.Code != 200 {
			t.Fatalf("PUT %s: %d %s", body, response.Code, response.Body)
		}
	}
	for _, edit := range []string{`{"enabled":false}`, `{"enabled":true,"manual_only":true}`} {
		put(`{"enabled":true,"auto_sync":true}`)
		due, err := store.ListDueAutoSyncRepoMirrors(t.Context(), now)
		if err != nil || len(due) != 1 {
			t.Fatalf("queued mirrors: %+v, %v", due, err)
		}
		put(edit)
		if next := service.syncDueMirror(t.Context(), store, due[0]); !next.IsZero() {
			t.Fatalf("stale mirror rescheduled for %v", next)
		}
		if due, err := store.ListDueAutoSyncRepoMirrors(t.Context(), now.Add(24*time.Hour)); err != nil || len(due) != 0 {
			t.Fatalf("edited mirror still queued: %+v, %v", due, err)
		}
	}
}

func TestRepoMirrorLateInlineSyncCannotOverridePolicy(t *testing.T) {
	for _, manual := range []bool{true, false} {
		service, _, st := openMirrorStore(t)
		mux := mirrorMux(t, service)
		now := time.Now().UTC()
		service.now = func() time.Time { return now }
		if err := st.PutSetting(t.Context(), defaultPolicyKey, repositorywire.RepoMirrorDefaultPolicy{Mode: repositorywire.RepoMirrorAutoSync, SyncIntervalMinutes: 30}); err != nil {
			t.Fatal(err)
		}
		var req taskworkspace.Request
		req.Plan.Source.MachineID = "dev1"
		req.Plan.Source.Repositories.Repositories = []repositorywire.PreparationRepository{{RepoID: "repo_web", SourceSnapshot: repositorywire.SourceSnapshot{CatalogRevision: 1}}}
		result, err := service.PrepareWorkspace(t.Context(), req, true, func(_ context.Context, sent taskworkspace.Request) (taskworkspace.Record, error) {
			if !sent.InlineMirrorRefresh || !slices.Equal(sent.MirrorRepos, []string{"repo_web"}) {
				t.Fatalf("expected inline refresh: %+v", sent)
			}
			body := `{"enabled":false}`
			if manual {
				body = `{"enabled":true,"manual_only":true}`
			}
			if response := mirrorRequest(mux, "", http.MethodPut, "/api/v1/assistant/repositories/repo_web/mirrors/dev1", body); response.Code != 200 {
				t.Fatalf("PUT during sync: %d %s", response.Code, response.Body)
			}
			return taskworkspace.Record{MirrorSyncResults: []repositorywire.MirrorInfo{{RepoID: "repo_web", HeadCommit: "late", LastSyncedAt: now}}}, nil
		})
		if err != nil || len(result.MirrorSyncResults) != 0 {
			t.Fatalf("inline prepare = %+v, %v", result, err)
		}
		rec, err := service.enroll(t.Context(), st, "dev1", "repo_web")
		if err != nil || rec == nil || rec.Enabled != manual || rec.ManualOnly != manual || rec.AutoSync || !rec.NextSyncAt.IsZero() || !rec.LastSyncedAt.IsZero() || rec.LastHeadCommit != "" {
			t.Fatalf("late sync changed policy: %+v, %v", rec, err)
		}
	}
}
