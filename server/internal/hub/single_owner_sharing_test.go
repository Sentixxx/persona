package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// TestHubSingleOwnerSelfClaimAndConcurrency exercises Part A (#25193) end to end
// through Hub -> bus -> real devices manager -> mock nodes -> real Postgres:
//   - single-owner self-claim allowed for local CLI and Antigravity CLI sessions
//   - refused for multi-owner, unenrolled device, watch/answer device, mesh machine,
//     already attributed session, old node (missing projection / agy projection), member hub
//   - race-safe against concurrent CreateOwnerSubject via owner_subjects SHARE fence
//   - Hub Admin audit views surface owner_self_claim without leaking secrets
func TestHubSingleOwnerSelfClaimAndConcurrency(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h, store, issuer, subjA, credA, tokA := setupDelegationHub(t)

	// Add an unenrolled full device and an answer-only watch device.
	tokUnenrolled := "tok-unenrolled-" + rand.Text()
	credUnenrolled := "dev-unenrolled-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credUnenrolled, Name: "Unenrolled Browser", Kind: "web", Role: roleFull}, hashToken(tokUnenrolled)); err != nil {
		t.Fatal(err)
	}
	tokWatch := "tok-watch-" + rand.Text()
	credWatch := "dev-watch-" + rand.Text()
	if err := store.CreateDeviceToken(ctx, db.DeviceToken{ID: credWatch, Name: "Watch", Kind: "watch", Role: roleAnswer}, hashToken(tokWatch)); err != nil {
		t.Fatal(err)
	}

	// Admin session for checking Hub Admin overview & sessions endpoints.
	adminRaw := "adm-raw-" + rand.Text()
	adminHash := hashToken(adminRaw)
	adminCSRF := "csrf-" + rand.Text()
	if err := store.CreateAdminSession(ctx, db.AdminSession{
		IDHash:    adminHash,
		CSRF:      adminCSRF,
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	const (
		machineMain = "m-so-main"
		machineMesh = "m-so-mesh"
		machineOld  = "m-so-old"
	)
	routeMain, err := store.ShareRouting(ctx, issuer, machineMain, devicesOwner)
	if err != nil {
		t.Fatal(err)
	}
	routeOld, err := store.ShareRouting(ctx, issuer, machineOld, devicesOwner)
	if err != nil {
		t.Fatal(err)
	}

	cliSID := "sess-cli-" + rand.Text()
	agySID := "agy-d0000000-0000-4000-8000-000000000001"
	raceSID := "sess-race-" + rand.Text()

	h.cfg.Machines = []MachineConfig{
		{ID: machineMain, Name: "Workstation", Kind: "local"},
		{ID: machineMesh, Name: "Mesh Box", Kind: "local"},
		{ID: machineOld, Name: "Old Laptop", Kind: "local"},
	}
	h.byID[machineMain] = &Machine{
		hub: h,
		cfg: MachineConfig{ID: machineMain, Name: "Workstation"},
		sessions: []proto.Session{
			{SessionID: cliSID, Title: "CLI Work", Agent: "claude"},
			{SessionID: agySID, Title: "CLI Work", Agent: "agy"},
			{SessionID: raceSID, Title: "Race Work", Agent: "claude"},
		},
	}
	h.byID[machineMesh] = &Machine{hub: h, cfg: MachineConfig{ID: machineMesh, Name: "Mesh Box"}, derived: true}
	h.byID[machineOld] = &Machine{hub: h, cfg: MachineConfig{ID: machineOld, Name: "Old Laptop"}}

	claudeRaw := []byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":"CLI prompt"}}
{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":"CLI verified reply"}}
{"type":"system","subtype":"turn_duration","uuid":"a1-end","parentUuid":"a1"}
`)
	agyRaw := []byte(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-02-01T00:00:00Z","content":"<USER_REQUEST>\nDesktop prompt\n</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-02-01T00:00:01Z","content":"Desktop verified reply"}
`)

	var (
		pauseMu        sync.Mutex
		pauseConfirm   bool
		confirmEntered = make(chan struct{}, 4)
		confirmRelease = make(chan struct{})
	)

	readyMain := make(chan struct{}, 1)
	readyOld := make(chan struct{}, 1)
	devMgr := devices.New(devices.Options{
		Store: store,
		Hub:   receiptIntegrationHost{hub: h},
		DialNode: func(mid string) func(context.Context) (net.Conn, error) {
			return func(c context.Context) (net.Conn, error) {
				managerSide, nodeSide := net.Pipe()
				p := rpc.New("synthetic-so-node-"+mid, nodeSide)
				p.OnRequest = func(c context.Context, method string, params json.RawMessage) (any, error) {
					switch method {
					case "node.info":
						caps := []string{nodeproto.Sessions}
						if mid == machineMain {
							caps = []string{nodeproto.Sessions, devicewire.CreationCapability, devicewire.ProjectionCapability, devicewire.AgyProjectionCapability}
						}
						return proto.NodeInfo{OS: "linux", Arch: "amd64", Home: "/synthetic", Protocol: nodeproto.Version, Capabilities: caps}, nil
					case "sessions.list":
						if mid == machineMain {
							select {
							case readyMain <- struct{}{}:
							default:
							}
							return map[string]any{"sessions": []proto.Session{
								{SessionID: cliSID, Title: "CLI Work", Agent: "claude"},
								{SessionID: agySID, Title: "CLI Work", Agent: "agy"},
								{SessionID: raceSID, Title: "Race Work", Agent: "claude"},
							}}, nil
						}
						select {
						case readyOld <- struct{}{}:
						default:
						}
						return map[string]any{"sessions": []proto.Session{}}, nil
					case devicewire.ProjectionMethod:
						var req devicewire.ShareProjectionRequest
						if err := json.Unmarshal(params, &req); err != nil {
							return nil, err
						}
						if req.SessionID == agySID {
							projected, err := transcript.ProjectShareBytes(c, agyRaw, "src:"+string(req.SessionID), req.Incarnation, req.Previous)
							projected.AgyConversation = strings.TrimPrefix(req.SessionID, "agy-")
							return projected, err
						}
						return transcript.ProjectShareBytes(c, claudeRaw, "src:"+string(req.SessionID), req.Incarnation, req.Previous)
					}
					return map[string]any{}, nil
				}
				go func() { _ = p.Serve(c, nodeSide); _ = nodeSide.Close() }()
				return managerSide, nil
			}
		},
	})
	rawMain, _ := json.Marshal(devices.MachineConfig{ID: machineMain, Kind: "local"})
	rawOld, _ := json.Marshal(devices.MachineConfig{ID: machineOld, Kind: "local"})
	devMgr.Configure(devicewire.Config{
		Machines: []json.RawMessage{rawMain, rawOld},
		ShareAuthorities: map[string]devicewire.ShareAuthority{
			machineMain: routeMain.Authority,
			machineOld:  routeOld.Authority,
		},
		SharePublicOrigin:  "https://share.example.test",
		ShareRoutingHandle: routeMain.Handle,
	})
	mgrDone := make(chan struct{})
	go func() { defer close(mgrDone); _ = devMgr.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-mgrDone:
		case <-time.After(10 * time.Second):
			t.Error("devices manager shutdown timed out")
		}
	})
	for name, ch := range map[string]chan struct{}{"main": readyMain, "old": readyOld} {
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
			t.Fatalf("synthetic %s node connection timed out", name)
		}
	}

	devMux := devMgr.Handler(http.NotFoundHandler())

	// Connect Hub <-> devices manager over bus RPC pipe.
	hubIn, mgrOut := io.Pipe()
	mgrIn, hubOut := io.Pipe()
	hp, mp := rpc.New("hub", hubOut), rpc.New("mgr", mgrOut)
	mp.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return nil, &rpc.Error{Code: "method_not_found", Message: "unknown method"}
		}
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		if req.Method == http.MethodPost && strings.HasSuffix(req.Path, "/"+raceSID+"/ownership-claim") {
			pauseMu.Lock()
			shouldPause := pauseConfirm
			pauseMu.Unlock()
			if shouldPause {
				confirmEntered <- struct{}{}
				<-confirmRelease
			}
		}
		fullURL := req.Path
		if req.Query != "" {
			fullURL += "?" + req.Query
		}
		httpReq := httptest.NewRequest(req.Method, fullURL, bytes.NewReader(req.Body))
		for k, vals := range req.Header {
			for _, v := range vals {
				httpReq.Header.Add(k, v)
			}
		}
		if req.Caller != nil {
			rctx = devicewire.WithCaller(rctx, *req.Caller)
		}
		if req.ShareAuthority != nil {
			rctx = devicewire.WithShareAuthority(rctx, *req.ShareAuthority)
		}
		httpReq = httpReq.WithContext(rctx)
		rec := &shareAuthorityRecorder{ResponseRecorder: httptest.NewRecorder()}
		devMux.ServeHTTP(rec, httpReq)
		return assistantwire.HTTPResponse{
			Status:         rec.Code,
			Body:           rec.Body.Bytes(),
			ShareAuthority: rec.authority,
		}, nil
	}
	go hp.Serve(ctx, hubIn)
	go mp.Serve(ctx, mgrIn)
	t.Cleanup(func() {
		cancel()
		hp.Close(io.EOF)
		mp.Close(io.EOF)
		_ = hubIn.Close()
		_ = mgrIn.Close()
		_ = hubOut.Close()
		_ = mgrOut.Close()
	})
	h.bus.current = map[string]*busConn{
		devicesOwner: {peer: hp, presence: busPresence{Capabilities: []string{devicewire.SharingCapability}}},
	}

	routes := h.routes()
	callDevice := func(method, path, token string, body any) (int, map[string]any, string) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, "https://app.example.test"+path, bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(ManagerHeader, devicesOwner)
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Body.String()
	}

	// 1. Unenrolled full device and answer-only watch are refused (403).
	for _, bad := range []struct {
		name     string
		token    string
		wantCode string
	}{
		{"unenrolled", tokUnenrolled, "owner_enrollment_required"},
		{"watch", tokWatch, "forbidden"},
	} {
		code, out, _ := callDevice(http.MethodGet, "/api/v1/sessions/"+machineMain+"/"+cliSID+"/ownership-claim", bad.token, nil)
		if code != http.StatusForbidden || out["code"] != bad.wantCode {
			t.Fatalf("%s GET ownership-claim = %d %+v, want 403 %s", bad.name, code, out, bad.wantCode)
		}
	}

	// 2. Mesh machine and old node are refused cleanly.
	code, out, _ := callDevice(http.MethodGet, "/api/v1/sessions/"+machineMesh+"/"+cliSID+"/ownership-claim", tokA, nil)
	if code != http.StatusConflict || out["code"] != "mesh_machine_unsupported" {
		t.Fatalf("mesh GET ownership-claim = %d %+v, want 409 mesh_machine_unsupported", code, out)
	}
	code, out, _ = callDevice(http.MethodGet, "/api/v1/sessions/"+machineOld+"/"+cliSID+"/share-catalog", tokA, nil)
	if code != http.StatusOK || out["reason"] != proto.CodeNodeOutdated || out["can_claim"] == true {
		t.Fatalf("old node share-catalog = %d %+v, want node_outdated without can_claim", code, out)
	}
	code, out, _ = callDevice(http.MethodGet, "/api/v1/sessions/"+machineOld+"/"+cliSID+"/ownership-claim", tokA, nil)
	if code != http.StatusConflict || out["code"] != proto.CodeNodeOutdated {
		t.Fatalf("old node GET ownership-claim = %d %+v, want 409 node_outdated", code, out)
	}

	// 3. Single-owner self-claim succeeds for both local CLI and Antigravity CLI sessions.
	for _, sid := range []string{cliSID, agySID} {
		base := "/api/v1/sessions/" + machineMain + "/" + sid
		code, cat, _ := callDevice(http.MethodGet, base+"/share-catalog", tokA, nil)
		if code != http.StatusOK || cat["can_share"] != false || cat["reason"] != "ownership_unbound" || cat["can_claim"] != true || cat["claim_kind"] != "single_owner" {
			t.Fatalf("single-owner %s catalog = %d %+v", sid, code, cat)
		}
		code, insp, _ := callDevice(http.MethodGet, base+"/ownership-claim", tokA, nil)
		if code != http.StatusOK {
			t.Fatalf("single-owner %s GET ownership-claim = %d %+v", sid, code, insp)
		}
		code, confirmed, _ := callDevice(http.MethodPost, base+"/ownership-claim", tokA, map[string]any{
			"verification_id":      insp["verification_id"],
			"verification_version": insp["verification_version"],
			"confirmed":            true,
		})
		if code != http.StatusOK || confirmed["owner_subject"] != subjA || confirmed["audit_id"] == "" {
			t.Fatalf("single-owner %s POST ownership-claim = %d %+v", sid, code, confirmed)
		}
		// Already attributed -> 409 ownership_conflict.
		code, again, _ := callDevice(http.MethodPost, base+"/ownership-claim", tokA, map[string]any{
			"verification_id":      insp["verification_id"],
			"verification_version": insp["verification_version"],
			"confirmed":            true,
		})
		if code != http.StatusConflict || again["code"] != "ownership_conflict" {
			t.Fatalf("already attributed %s = %d %+v, want 409 ownership_conflict", sid, code, again)
		}
		// Now share-catalog allows sharing!
		code, ready, _ := callDevice(http.MethodGet, base+"/share-catalog", tokA, nil)
		if code != http.StatusOK || ready["can_share"] != true {
			t.Fatalf("post-claim %s catalog = %d %+v, want can_share=true", sid, code, ready)
		}
	}

	// 4. Hub Admin overview & sessions surface owner_self_claim provenance and audit rows without leaking admin hashes or tokens.
	adminGet := func(path string) (int, map[string]any, string) {
		r := httptest.NewRequest(http.MethodGet, "https://app.example.test"+path, nil)
		r.AddCookie(&http.Cookie{Name: "__Host-persona_admin", Value: adminRaw})
		r.RemoteAddr = "127.0.0.1:12345"
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Body.String()
	}
	code, ov, rawOv := adminGet("/api/v1/admin/owner-subjects/overview")
	if code != http.StatusOK {
		t.Fatalf("admin overview = %d %s", code, rawOv)
	}
	if strings.Contains(rawOv, adminHash) || strings.Contains(rawOv, tokA) {
		t.Fatalf("admin overview leaked sensitive admin hash or bearer token")
	}
	attrAudits, _ := ov["attribution_audits"].([]any)
	foundSelf := 0
	for _, raw := range attrAudits {
		row := raw.(map[string]any)
		if row["actor_kind"] == db.AttributionActorOwnerSelfClaim && row["credential_id"] == credA && row["device_name"] == "Owner Mac" {
			foundSelf++
		}
	}
	if foundSelf < 2 {
		t.Fatalf("expected >=2 owner_self_claim entries in admin overview attribution_audits, got %d: %+v", foundSelf, attrAudits)
	}
	code, sessResp, rawSess := adminGet("/api/v1/admin/sessions?machine_id=" + machineMain)
	if code != http.StatusOK {
		t.Fatalf("admin sessions = %d %s", code, rawSess)
	}
	sessRows, _ := sessResp["sessions"].([]any)
	foundSelfRow := 0
	for _, raw := range sessRows {
		row := raw.(map[string]any)
		if row["attribution_actor_kind"] == db.AttributionActorOwnerSelfClaim && row["attribution_device_name"] == "Owner Mac" {
			foundSelfRow++
		}
	}
	if foundSelfRow < 2 {
		t.Fatalf("expected >=2 self-claimed rows in /api/v1/admin/sessions, got %d: %+v", foundSelfRow, sessRows)
	}

	// 5. Real concurrency test: pause POST /ownership-claim for raceSID while adding a second owner_subject via Hub Admin.
	//    The second owner creation MUST wait for the owner_subjects SHARE fence, and once committed,
	//    any subsequent self-claim (even reusing a pre-existing verification_id!) is refused.
	raceBase := "/api/v1/sessions/" + machineMain + "/" + raceSID
	code, raceInsp, _ := callDevice(http.MethodGet, raceBase+"/ownership-claim", tokA, nil)
	if code != http.StatusOK {
		t.Fatalf("race GET ownership-claim = %d %+v", code, raceInsp)
	}
	// Also capture an inspection on another session BEFORE the 2nd owner exists, to prove stale pre-multi-owner preview cannot confirm later.
	staleSID := "sess-stale-after-multi-" + rand.Text()
	code, staleInsp, _ := callDevice(http.MethodGet, "/api/v1/sessions/"+machineMain+"/"+staleSID+"/ownership-claim", tokA, nil)
	if code != http.StatusOK {
		t.Fatalf("stale GET ownership-claim = %d %+v", code, staleInsp)
	}

	pauseMu.Lock()
	pauseConfirm = true
	pauseMu.Unlock()

	claimDone := make(chan int, 1)
	go func() {
		c, _, _ := callDevice(http.MethodPost, raceBase+"/ownership-claim", tokA, map[string]any{
			"verification_id":      raceInsp["verification_id"],
			"verification_version": raceInsp["verification_version"],
			"confirmed":            true,
		})
		claimDone <- c
	}()

	select {
	case <-confirmEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("POST ownership-claim did not reach manager")
	}

	// Start adding a second owner via Hub Admin while POST /ownership-claim holds the SHARE fence.
	secondOwnerDone := make(chan int, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, "https://app.example.test/api/v1/admin/owner-subjects",
			strings.NewReader(`{"label":"Owner B","reason":"concurrent second owner"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("X-Persona-CSRF", adminCSRF)
		r.AddCookie(&http.Cookie{Name: "__Host-persona_admin", Value: adminRaw})
		r.RemoteAddr = "127.0.0.1:12345"
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		secondOwnerDone <- w.Code
	}()

	select {
	case c := <-secondOwnerDone:
		close(confirmRelease)
		t.Fatalf("second owner creation succeeded (status=%d) while POST ownership-claim fence was held", c)
	case <-time.After(150 * time.Millisecond):
		// Expected: blocked on owner_subjects SHARE lock until claim completes.
	}

	close(confirmRelease)
	if c := <-claimDone; c != http.StatusOK {
		t.Fatalf("in-flight single-owner claim failed: %d", c)
	}
	if c := <-secondOwnerDone; c != http.StatusCreated {
		t.Fatalf("second owner creation after claim release = %d, want 201", c)
	}

	// Now the hub is multi-owner: stale pre-multi-owner preview MUST be refused, and share-catalog MUST NOT offer can_claim.
	code, multiCat, _ := callDevice(http.MethodGet, "/api/v1/sessions/"+machineMain+"/"+staleSID+"/share-catalog", tokA, nil)
	if code != http.StatusOK || multiCat["can_claim"] == true {
		t.Fatalf("multi-owner catalog leaked can_claim: %d %+v", code, multiCat)
	}
	code, _, _ = callDevice(http.MethodPost, "/api/v1/sessions/"+machineMain+"/"+staleSID+"/ownership-claim", tokA, map[string]any{
		"verification_id":      staleInsp["verification_id"],
		"verification_version": staleInsp["verification_version"],
		"confirmed":            true,
	})
	if code != http.StatusNotFound {
		t.Fatalf("multi-owner confirm of pre-multi-owner preview = %d, want 404", code)
	}
}

type shareAuthorityRecorder struct {
	*httptest.ResponseRecorder
	authority *devicewire.ShareAuthority
}

func (r *shareAuthorityRecorder) SetShareAuthority(a devicewire.ShareAuthority) {
	cp := a
	r.authority = &cp
}
