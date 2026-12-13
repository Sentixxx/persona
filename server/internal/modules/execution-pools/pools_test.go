package executionpools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModuleManifest(t *testing.T) {
	var m Module
	info := m.Info()
	if info.ID != "execution-pools" || info.Feature != "module.execution-pools" {
		t.Fatalf("manifest = %+v", info)
	}
	if err := m.Register(nil); err != nil {
		t.Fatalf("Register = %v", err)
	}
}

func TestPoolsCRUDRollbackAndLegacyRef(t *testing.T) {
	h := newFakeHost(t)
	ctx := context.Background()
	if err := h.settings.PutSetting(ctx, execPoolsKey, []storedExecutionPool{{proto.ExecutionPoolConfig{
		ID: "dev", Launcher: "codex", LegacyRef: "tier:dev", Source: proto.PoolSourceExplicit,
	}}}); err != nil {
		t.Fatal(err)
	}
	svc := New(h)

	// Reserved IDs are rejected.
	for _, bad := range []string{"slots", "rollback", "resolve"} {
		if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/pools/"+bad, `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != 400 {
			t.Errorf("PUT reserved %q = %d %s, want 400", bad, code, body)
		}
	}

	// Read role is forbidden from mutating.
	if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "read"); code != http.StatusForbidden {
		t.Fatalf("read role PUT = %d %s, want 403", code, body)
	}

	// LegacyRef is server-owned: existing kept, client-supplied dropped on new pool.
	savedCustom, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{ID: "custom", Launcher: "codex", LegacyRef: "tier:x", Source: "other"}, nil)
	if err != nil || savedCustom.LegacyRef != "" || savedCustom.Source != proto.PoolSourceExplicit {
		t.Fatalf("savedCustom = %+v, err=%v", savedCustom, err)
	}
	savedDev, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{ID: "dev", Launcher: "codex", LegacyRef: "tier:other"}, nil)
	if err != nil || savedDev.LegacyRef != "tier:dev" {
		t.Fatalf("savedDev = %+v, err=%v", savedDev, err)
	}

	// Optimistic revision conflict, delete, rollback, undo rollback.
	rev := int64(99)
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{ID: "custom", Launcher: "codex"}, &rev); err != errPoolRevision {
		t.Fatalf("stale save err = %v, want errPoolRevision", err)
	}
	if err := svc.deleteExecutionPool(ctx, "custom", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.lookupEffectivePool(ctx, "custom"); ok {
		t.Fatal("deleted pool still found")
	}
	if err := svc.rollbackExecutionPools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.lookupEffectivePool(ctx, "custom"); !ok {
		t.Fatal("rollback did not restore custom pool")
	}
	if err := svc.rollbackExecutionPools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.lookupEffectivePool(ctx, "custom"); ok {
		t.Fatal("second rollback did not undo restore")
	}
}

func TestTopologyAndProjectPlacement(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)

	if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/topology", `{
		"revision": 0,
		"zones": [{"id":"empty","name":"Empty","machines":[]}, {"id":"office","name":"Office","machines":["m2"]}],
		"project_routes": [{"id":"secret","name":"Secret","zone":"empty"}, {"id":"site","name":"Site","zone":"office"}]
	}`, "full"); code != 200 {
		t.Fatalf("PUT topology = %d %s", code, body)
	}
	if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/topology", `{"revision":0}`, "full"); code != 409 {
		t.Fatalf("stale topology PUT = %d %s, want 409", code, body)
	}
	if code, body := callRoute(t, svc, "PUT", "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != 200 {
		t.Fatalf("PUT pool = %d %s", code, body)
	}

	resEmpty, err := svc.resolveExecutionPool(context.Background(), proto.ExecutionPoolResolveRequest{Pool: "coding", Project: "secret"}, i18n.En)
	if err != nil || resEmpty.Machine != "" || resEmpty.Reason != poolReasonNoReadyMachine {
		t.Fatalf("empty zone resolve = %+v, err=%v", resEmpty, err)
	}
	resOffice, err := svc.resolveExecutionPool(context.Background(), proto.ExecutionPoolResolveRequest{Pool: "coding", Project: "site"}, i18n.En)
	if err != nil || resOffice.Machine != "m2" {
		t.Fatalf("office zone resolve = %+v, err=%v", resOffice, err)
	}
}

func TestReserveConcurrentAtomicCapAndTTLExpiry(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "capped",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
		MaxConcurrentTasks: 2,
	}, nil); err != nil {
		t.Fatal(err)
	}

	const workers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	var granted []assistantwire.ExecutionPoolReservationID
	var saturated int
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, id, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "capped"}, i18n.En)
			if err != nil {
				t.Errorf("reserve: %v", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if res.Saturated {
				if id != "" {
					t.Errorf("saturated result minted id %q", id)
				}
				saturated++
				return
			}
			granted = append(granted, id)
		}()
	}
	close(start)
	wg.Wait()
	if len(granted) != 2 || saturated != workers-2 {
		t.Fatalf("granted=%d saturated=%d", len(granted), saturated)
	}
	if !svc.releaseExecutionPoolSlot(granted[0]) || svc.releaseExecutionPoolSlot(granted[0]) {
		t.Fatal("release idempotency failed")
	}
	svc.releaseExecutionPoolSlot(granted[1])

	// TTL automatic reclamation and late-release safety.
	svc.reservationTTL = 40 * time.Millisecond
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "one",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
		MaxConcurrentTasks: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}
	res1, id1, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "one"}, i18n.En)
	if err != nil || res1.Saturated || id1 == "" {
		t.Fatalf("initial reserve = %+v id=%q err=%v", res1, id1, err)
	}
	resBusy, idBusy, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "one"}, i18n.En)
	if err != nil || !resBusy.Saturated || idBusy != "" {
		t.Fatalf("expected saturated before TTL: %+v id=%q err=%v", resBusy, idBusy, err)
	}
	timeout := time.After(2 * time.Second)
	for h.GroupClaims("pool:one") > 0 {
		select {
		case <-h.claimFreed:
		case <-timeout:
			t.Fatal("timed out waiting for reservation TTL expiry")
		}
	}
	if got := h.GroupClaims("pool:one"); got != 0 {
		t.Fatalf("groupClaims did not expire to 0, got %d", got)
	}
	res2, id2, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "one"}, i18n.En)
	if err != nil || res2.Saturated || id2 == "" {
		t.Fatalf("reclaimed reserve = %+v id=%q err=%v", res2, id2, err)
	}
	if svc.releaseExecutionPoolSlot(id1) {
		t.Fatalf("late release of expired id %q returned true", id1)
	}
	if got := h.GroupClaims("pool:one"); got != 1 {
		t.Fatalf("groupClaims after late expired release = %d, want 1", got)
	}
	svc.releaseExecutionPoolSlot(id2)
	if got := h.GroupClaims("pool:one"); got != 0 {
		t.Fatalf("groupClaims after release = %d, want 0", got)
	}
}

func TestAdmissionLimitAndHandleBus(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "coding",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1", "m2"},
		Spec:               proto.ExecutionSpec{Runtime: "codex", Channel: "gw", Model: "m1"},
		MaxConcurrentTasks: 3,
	}, nil); err != nil {
		t.Fatal(err)
	}
	name, launchers, capVal, ok := svc.AdmissionLimit(ctx, "coding", "gw-codex")
	if !ok || name != "pool:coding" || capVal != 3 || !slices.Contains(launchers, "gw-codex") {
		t.Fatalf("AdmissionLimit = (%q, %v, %d, %v)", name, launchers, capVal, ok)
	}

	raw, _ := json.Marshal(assistantwire.ExecutionPoolResolveParams{
		Request: proto.ExecutionPoolResolveRequest{Pool: "coding", StickyMachine: "box-2"},
		Lang:    "en",
	})
	out, err := svc.HandleBus(ctx, assistantwire.MethodExecutionPoolReserve, func(v any) error { return json.Unmarshal(raw, v) })
	if err != nil {
		t.Fatalf("HandleBus reserve: %v", err)
	}
	rr := out.(assistantwire.ExecutionPoolReserveResult)
	if rr.Result.Machine != "m2" || !rr.Result.StickyHit || rr.ReservationID == "" {
		t.Fatalf("HandleBus reserve = %+v", rr)
	}
	relRaw, _ := json.Marshal(assistantwire.ExecutionPoolReleaseParams{ReservationID: rr.ReservationID})
	relOut, err := svc.HandleBus(ctx, assistantwire.MethodExecutionPoolRelease, func(v any) error { return json.Unmarshal(relRaw, v) })
	if err != nil || !relOut.(assistantwire.ExecutionPoolReleaseResult).Released {
		t.Fatalf("HandleBus release = %+v, err=%v", relOut, err)
	}
}

func TestDefaultPoolFallbackAllowedMachinesAndHTTPGuards(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	// 1a. Invalid or reserved ProjectRoute.DefaultPool is rejected on topology save.
	for _, badPool := range []string{"../bad", "rollback"} {
		body := `{"zones":[{"id":"office","machines":["m2"]}],"project_routes":[{"id":"site","zone":"office","default_pool":"` + badPool + `"}]}`
		if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", body, "full"); code != http.StatusBadRequest {
			t.Fatalf("PUT topology with default_pool=%q = %d %s, want 400", badPool, code, resp)
		}
	}

	// 1b. Valid ProjectRoute.DefaultPool resolves when Pool is omitted, and blank AllowedMachines fails closed.
	if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT pool = %d %s", code, resp)
	}
	if code, resp := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", `{
		"zones": [{"id":"office","machines":["m2"]}],
		"project_routes": [{"id":"site","zone":"office","default_pool":"coding"}]
	}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT topology = %d %s", code, resp)
	}
	resProj, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Project: "site"}, i18n.En)
	if err != nil || resProj.PoolID != "coding" || resProj.Machine != "m2" || resProj.MatchedProject != "site" {
		t.Fatalf("resolveExecutionPool via DefaultPool = %+v, err=%v", resProj, err)
	}
	resBlankAllow, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool:            "coding",
		AllowedMachines: []string{"   "},
	}, i18n.En)
	if err != nil || resBlankAllow.Machine != "" || resBlankAllow.Reason != poolReasonNoReadyMachine {
		t.Fatalf("blank AllowedMachines fell open: %+v, err=%v", resBlankAllow, err)
	}

	// 2. Multi-value RoleHeader cannot bypass fullRole; blank/duplicate ?revision= fails with 400.
	mux := http.NewServeMux()
	svc.Routes(func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) })
	for _, roles := range [][]string{{"", "read"}, {"full", "read"}} {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/execution/pools/coding", strings.NewReader(`{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`))
		req.Header[assistantwire.RoleHeader] = roles
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("roles=%v: status=%d, want 403", roles, rec.Code)
		}
	}
	for _, badQuery := range []string{"?revision=", "?revision=1&revision=1"} {
		if code, resp := callRoute(t, svc, http.MethodDelete, "/api/v1/execution/pools/coding"+badQuery, "", "full"); code != http.StatusBadRequest {
			t.Fatalf("DELETE %s = %d %s, want 400", badQuery, code, resp)
		}
	}

	// 3. Trailing JSON tokens fail with 400; chunked empty body (ContentLength == -1) on rollback succeeds.
	if code, resp := callRoute(t, svc, http.MethodPost, "/api/v1/execution/pools/rollback", `{"revision":1}{}`, "full"); code != http.StatusBadRequest {
		t.Fatalf("trailing JSON rollback = %d %s, want 400", code, resp)
	}
	chunkedReq := httptest.NewRequest(http.MethodPost, "/api/v1/execution/pools/rollback", io.NopCloser(strings.NewReader("")))
	chunkedReq.ContentLength = -1
	chunkedReq.Header.Set(assistantwire.RoleHeader, "full")
	chunkedRec := httptest.NewRecorder()
	mux.ServeHTTP(chunkedRec, chunkedReq)
	if chunkedRec.Code != http.StatusOK {
		t.Fatalf("chunked empty rollback = %d %s, want 200", chunkedRec.Code, chunkedRec.Body.String())
	}
}

func TestCountPoolActiveTasksRespectsLauncherScope(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "gw-pool",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Launcher:           "gw-claude",
		MaxConcurrentTasks: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "native-pool",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude", Channel: "native:claude"},
		MaxConcurrentTasks: 1,
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
		ID:                 "any-claude",
		Kind:               proto.ExecutionPoolNode,
		MemberMode:         proto.PoolMembersExplicit,
		Machines:           []string{"m1"},
		Spec:               proto.ExecutionSpec{Runtime: "claude"},
		MaxConcurrentTasks: 2,
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Native claude sessions (explicit or empty launcher) must not saturate a gw-claude pool.
	h.sessions["m1"] = []proto.Session{
		{State: proto.StateWorking, Launcher: "claude", Agent: "claude"},
		{State: proto.StateWorking, Launcher: "", Agent: "claude"},
	}
	res, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "gw-pool"}, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if res.ActiveTasks != 0 || res.Saturated {
		t.Fatalf("gw-pool counted sessions from other launchers: active=%d saturated=%v", res.ActiveTasks, res.Saturated)
	}
	reserved, resID, err := svc.reserveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "gw-pool"}, i18n.En)
	if err != nil || reserved.Saturated || resID == "" {
		t.Fatalf("gw-pool reserve blocked by other launcher: %+v id=%q err=%v", reserved, resID, err)
	}
	svc.releaseExecutionPoolSlot(resID)

	// A gw-claude session must not saturate native-pool, while a blank-launcher native session still counts.
	h.sessions["m1"] = []proto.Session{
		{State: proto.StateWorking, Launcher: "gw-claude", Agent: "claude"},
	}
	resNative, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "native-pool"}, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if resNative.ActiveTasks != 0 || resNative.Saturated {
		t.Fatalf("native-pool counted gw-claude session: active=%d saturated=%v", resNative.ActiveTasks, resNative.Saturated)
	}

	h.sessions["m1"] = []proto.Session{
		{State: proto.StateWorking, Launcher: "gw-claude", Agent: "claude"},
		{State: proto.StateWorking, Launcher: "", Agent: "claude"},
	}
	resNative, err = svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "native-pool"}, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if resNative.ActiveTasks != 1 || !resNative.Saturated {
		t.Fatalf("native-pool missed blank-launcher native session: active=%d saturated=%v", resNative.ActiveTasks, resNative.Saturated)
	}

	// A runtime-only pool (no launcher) still counts working sessions across all launchers of that runtime.
	resAny, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{Pool: "any-claude"}, i18n.En)
	if err != nil {
		t.Fatal(err)
	}
	if resAny.ActiveTasks != 2 || !resAny.Saturated {
		t.Fatalf("runtime-only pool count = %d saturated=%v, want 2 true", resAny.ActiveTasks, resAny.Saturated)
	}
}

type hookSettings struct {
	base *fakeSettings
	on   func(key string)
}

func (hs *hookSettings) Setting(ctx context.Context, key string, out any) (bool, error) {
	ok, err := hs.base.Setting(ctx, key, out)
	if hs.on != nil {
		hs.on(key)
	}
	return ok, err
}

func (hs *hookSettings) PutSetting(ctx context.Context, key string, v any) error {
	return hs.base.PutSetting(ctx, key, v)
}

type hookHost struct {
	*fakeHost
	store settingsStore
}

func (hh *hookHost) Settings() settingsStore { return hh.store }

func TestPoolCatalogStaleReadDoesNotOverwriteNewerWrite(t *testing.T) {
	h := newFakeHost(t)
	ctx := context.Background()
	if err := h.settings.PutSetting(ctx, execPoolsKey, []storedExecutionPool{{proto.ExecutionPoolConfig{
		ID: "stale-pool", Launcher: "codex", Source: proto.PoolSourceExplicit,
	}}}); err != nil {
		t.Fatal(err)
	}

	readCaptured := make(chan struct{})
	releaseRead := make(chan struct{})
	var (
		hookMu  sync.Mutex
		blocked bool
	)
	hs := &hookSettings{
		base: h.settings,
		on: func(key string) {
			if key != execPoolsKey {
				return
			}
			hookMu.Lock()
			if blocked {
				hookMu.Unlock()
				return
			}
			blocked = true
			hookMu.Unlock()
			close(readCaptured)
			<-releaseRead
		},
	}
	svc := New(&hookHost{fakeHost: h, store: hs})

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		_, _ = svc.lookupEffectivePool(ctx, "stale-pool")
	}()

	<-readCaptured
	if err := svc.deleteExecutionPool(ctx, "stale-pool", nil); err != nil {
		t.Fatalf("deleteExecutionPool: %v", err)
	}
	close(releaseRead)
	<-readerDone

	if p, ok := svc.lookupEffectivePool(ctx, "stale-pool"); ok {
		t.Fatalf("stale catalog read overwrote newer delete in cache: got %+v", p.config)
	}
}

func TestExecutionPoolCatalogViewConsistentWithConcurrentMutations(t *testing.T) {
	h := newFakeHost(t)
	ctx := context.Background()
	hs := &hookSettings{
		base: h.settings,
		on: func(key string) {
			if key == execPoolStateKey {
				runtime.Gosched()
			}
		},
	}
	svc := New(&hookHost{fakeHost: h, store: hs})

	const rounds = 80
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			view, err := svc.executionPoolCatalogView(ctx)
			if err != nil {
				t.Errorf("executionPoolCatalogView: %v", err)
				return
			}
			wantPools := int(view.Revision % 2)
			if len(view.Pools) != wantPools {
				t.Errorf("torn catalog view: revision=%d has %d pools, want %d", view.Revision, len(view.Pools), wantPools)
				return
			}
		}
	}()

	for range rounds {
		if _, err := svc.saveExecutionPool(ctx, proto.ExecutionPoolConfig{
			ID: "toggle", Launcher: "codex",
		}, nil); err != nil {
			t.Fatalf("saveExecutionPool: %v", err)
		}
		if err := svc.deleteExecutionPool(ctx, "toggle", nil); err != nil {
			t.Fatalf("deleteExecutionPool: %v", err)
		}
	}
	close(done)
	wg.Wait()
}

func TestResolveProjectPlacementPrefersMostSpecificMatch(t *testing.T) {
	h := newFakeHost(t)
	svc := New(h)
	ctx := context.Background()

	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/pools/coding", `{"spec":{"runtime":"codex","channel":"gw","model":"m1"}}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT pool = %d %s", code, body)
	}
	if code, body := callRoute(t, svc, http.MethodPut, "/api/v1/execution/topology", `{
		"revision": 0,
		"zones": [
			{"id": "general", "name": "General", "machines": ["m1"]},
			{"id": "secure", "name": "Secure", "machines": ["m2"]}
		],
		"project_routes": [
			{"id": "work-secret", "name": "Work Secret", "match": "/repo/work/secret", "zone": "secure"},
			{"id": "work", "name": "Work", "match": "/repo/work", "zone": "general"}
		]
	}`, "full"); code != http.StatusOK {
		t.Fatalf("PUT topology = %d %s", code, body)
	}

	// Child path must match the more specific /repo/work/secret route instead of being shadowed by "work".
	resSecret, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool:    "coding",
		Project: "/repo/work/secret/service",
	}, i18n.En)
	if err != nil || resSecret.MatchedProject != "work-secret" || resSecret.Machine != "m2" {
		t.Fatalf("child path resolve = %+v, err=%v; want MatchedProject=work-secret Machine=m2", resSecret, err)
	}

	// Sibling path under parent still resolves to the broader parent route.
	resGeneral, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool:    "coding",
		Project: "/repo/work/public",
	}, i18n.En)
	if err != nil || resGeneral.MatchedProject != "work" || resGeneral.Machine != "m1" {
		t.Fatalf("parent path resolve = %+v, err=%v; want MatchedProject=work Machine=m1", resGeneral, err)
	}

	// Exact route ID match continues to take precedence.
	resExact, err := svc.resolveExecutionPool(ctx, proto.ExecutionPoolResolveRequest{
		Pool:    "coding",
		Project: "work",
	}, i18n.En)
	if err != nil || resExact.MatchedProject != "work" || resExact.Machine != "m1" {
		t.Fatalf("exact id resolve = %+v, err=%v; want MatchedProject=work Machine=m1", resExact, err)
	}
}
