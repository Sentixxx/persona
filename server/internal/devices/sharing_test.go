package devices

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }
func TestSharePreparedHTTPContract(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner := db.SessionShareOwnership{Machine: "synthetic-share-machine", SessionID: "synthetic-share-session", Issuer: "synthetic-share-authority", Subject: "10000000-0000-4000-8000-000000000001", Incarnation: "synthetic-incarnation", Generation: "synthetic-generation"}
	owner, err = store.AttributeSession(ctx, owner, "synthetic-admin", "Synthetic acceptance", "synthetic-checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	a := devicewire.ShareAuthority{Issuer: owner.Issuer, Machine: owner.Machine, Generation: owner.Generation}
	handle := make([]byte, 16)
	if _, err = rand.Read(handle); err != nil {
		t.Fatal(err)
	}
	d := New(Options{Store: store})
	d.cfg = devicewire.Config{ShareAuthorities: map[string]devicewire.ShareAuthority{owner.Machine: a}, SharePublicOrigin: "http://share.example.test:18661", ShareRoutingHandle: handle}
	caller := devicewire.Caller{Kind: "device", Issuer: owner.Issuer, OwnerSubject: owner.Subject, CredentialID: "synthetic-device-one", BindingRevision: 1, AdmissionID: "synthetic-admission"}
	snap := shareSnapshot{Machine: owner.Machine, Session: owner.SessionID, Owner: owner, Authority: a, Version: "synthetic-snapshot-version", Expires: time.Now().Add(5 * time.Minute), Projection: devicewire.ShareProjection{Complete: true, Messages: []devicewire.ShareProjectionMessage{{Identity: "synthetic-human", Message: devicewire.PublicShareMessage{ID: "selection-one", Role: "user", Text: "Synthetic input"}}, {Identity: "synthetic-turn", Message: devicewire.PublicShareMessage{ID: "selection-two", Role: "assistant", Text: "Synthetic answer", Execution: []devicewire.ShareExecution{{Kind: "tool", ToolID: "native-tool", Name: "command", Arguments: "Synthetic argument", Results: []devicewire.ShareResult{{Text: "Synthetic result"}}}}}}}}}
	if err = store.ShareTransaction(ctx, func(tx *db.ShareTx) error {
		return tx.PutObject("synthetic-snapshot", "snapshot", shareActor(caller), snap.Expires, snap)
	}); err != nil {
		t.Fatal(err)
	}
	mux := d.Handler(http.NotFoundHandler())
	call := func(c devicewire.Caller, method, path string, body any) (int, map[string]any, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(devicewire.WithCaller(r.Context(), c))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("invalid response %d", w.Code)
		}
		return w.Code, out, w.Body.String()
	}
	policy := sharePolicy{Operation: "create", SnapshotID: "synthetic-snapshot", SnapshotVersion: snap.Version, Selection: &devicewire.ShareSelection{Mode: "all"}, Days: 3}
	sessionPath := "/api/v1/sessions/" + owner.Machine + "/" + owner.SessionID
	code, preview, _ := call(caller, "POST", sessionPath+"/share-preview", policy)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, preview)
	}
	if preview["requires_insecure_transport_ack"] != true {
		t.Fatal("HTTP preview did not warn")
	}
	req := shareCreateRequest{RequestID: "20000000-0000-4000-8000-000000000001", Machine: owner.Machine, Session: owner.SessionID, SnapshotID: "synthetic-snapshot", SnapshotVersion: snap.Version, Selection: devicewire.ShareSelection{Mode: "all"}, Days: 3, Ack: shareAck{Sensitive: true, Policy: 1, Preview: preview["preview_id"].(string)}}
	code, out, _ := call(caller, "POST", "/api/v1/agent-shares", req)
	if code != 409 || out["code"] != "insecure_transport_ack_required" {
		t.Fatalf("insecure ack: %d %v", code, out)
	}
	req.Ack.Insecure = true
	code, out, raw := call(caller, "POST", "/api/v1/agent-shares", req)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	token := strings.TrimPrefix(out["public_url"].(string), d.cfg.SharePublicOrigin+"/share/")
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 48 {
		t.Fatal("invalid capability entropy envelope")
	}
	meta := out["share"].(map[string]any)
	id := meta["share_id"].(string)
	if meta["include_future"] != false || meta["show_tools"] != false || meta["publication_status"] != "frozen" {
		t.Fatal("unsafe defaults")
	}
	code, out, replay := call(caller, "POST", "/api/v1/agent-shares", req)
	if code != 409 || out["code"] != "creation_already_committed" || strings.Contains(replay, token) {
		t.Fatal("creation replay leaked capability or lost receipt")
	}
	req.Days = 7
	code, out, _ = call(caller, "POST", "/api/v1/agent-shares", req)
	if code != 409 || out["code"] != "idempotency_conflict" {
		t.Fatal("idempotency mutation accepted")
	}
	anonymous := devicewire.Caller{Kind: "anonymous"}
	if status, metadata, _ := call(anonymous, "GET", "/api/public/agent-shares/"+token+"?meta=1", nil); status != 200 || len(metadata) != 0 {
		t.Fatalf("availability probe returned content or failed: %d", status)
	}
	code, out, public := call(anonymous, "GET", "/api/public/agent-shares/"+token, nil)
	if code != 200 || strings.Contains(public, "execution") || strings.Contains(public, "native-tool") || strings.Contains(public, "selection-one") {
		t.Fatalf("public whitelist: %d", code)
	}
	other := caller
	other.OwnerSubject = "10000000-0000-4000-8000-000000000002"
	code, _, otherListed := call(other, "GET", "/api/v1/agent-shares", nil)
	if code != 200 || strings.Contains(otherListed, id) || strings.Contains(otherListed, token) {
		t.Fatal("different subject saw share or link in list")
	}
	code, _, _ = call(other, "GET", "/api/v1/agent-shares/"+id, nil)
	if code != 404 {
		t.Fatal("different subject managed share")
	}
	code, _, _ = call(other, "POST", "/api/v1/agent-shares/"+id+"/link", map[string]any{})
	if code != 404 {
		t.Fatal("different subject issued link")
	}
	second := caller
	second.CredentialID = "synthetic-device-two"
	code, _, listed := call(second, "GET", "/api/v1/agent-shares", nil)
	wantURL := d.cfg.SharePublicOrigin + "/share/" + token
	if code != 200 || !strings.Contains(listed, id) || !strings.Contains(listed, wantURL) {
		t.Fatal("same-subject list did not return active share public_url")
	}
	code, out, _ = call(second, "GET", "/api/v1/agent-shares/"+id+"/messages", nil)
	if code != 200 {
		t.Fatal("editor unavailable")
	}
	messages := out["messages"].([]any)
	editorID := messages[0].(map[string]any)["message_id"].(string)
	delete(d.cfg.ShareAuthorities, owner.Machine)
	if status, _, _ := call(anonymous, "GET", "/api/public/agent-shares/"+token+"?meta=1", nil); status != 404 {
		t.Fatal("availability probe ignored lost authority")
	}
	code, _, _ = call(anonymous, "GET", "/api/public/agent-shares/"+token, nil)
	if code != 404 {
		t.Fatal("lost authority served sealed content")
	}
	code, _, _ = call(second, "PATCH", "/api/v1/agent-shares/"+id, sharePatchRequest{Revision: 1, Remove: []string{editorID}})
	if code != 200 {
		t.Fatal("offline narrowing failed")
	}
	d.cfg.ShareAuthorities[owner.Machine] = a
	code, out, _ = call(anonymous, "GET", "/api/public/agent-shares/"+token+"?limit=1", nil)
	if code != 200 || len(out["messages"].([]any)) != 1 {
		t.Fatal("narrowing did not seal selection")
	}
	code, _, _ = call(second, "DELETE", "/api/v1/agent-shares/"+id, map[string]any{"expected_revision": 2})
	if code != 200 {
		t.Fatal("revoke failed")
	}
	code, _, listedAfterRevoke := call(second, "GET", "/api/v1/agent-shares", nil)
	if code != 200 || strings.Contains(listedAfterRevoke, token) {
		t.Fatal("revoked share still exposed link in list")
	}
	code, _, detailAfterRevoke := call(second, "GET", "/api/v1/agent-shares/"+id, nil)
	if code != 200 || strings.Contains(detailAfterRevoke, token) {
		t.Fatal("revoked share still exposed link in detail")
	}
	code, _, _ = call(anonymous, "GET", "/api/public/agent-shares/"+token+"?cursor=invalid", nil)
	if code != 404 {
		t.Fatal("revoked cursor exposed details")
	}
	if status, _, _ := call(anonymous, "GET", "/api/public/agent-shares/"+token+"?meta=1", nil); status != 404 {
		t.Fatal("availability probe accepted a revoked link")
	}
	// A second share selects only the assistant turn with tools on: execution is
	// public, native tool identity is not, and the user message stays private.
	toolsPolicy := sharePolicy{Operation: "create", SnapshotID: "synthetic-snapshot", SnapshotVersion: snap.Version, Selection: &devicewire.ShareSelection{Mode: "individual", MessageIDs: []string{"selection-two"}}, Tools: new(bool), Days: 1}
	*toolsPolicy.Tools = true
	code, preview, _ = call(caller, "POST", sessionPath+"/share-preview", toolsPolicy)
	if code != 200 {
		t.Fatalf("tools preview: %d %v", code, preview)
	}
	toolsReq := shareCreateRequest{RequestID: "20000000-0000-4000-8000-000000000002", Machine: owner.Machine, Session: owner.SessionID, SnapshotID: "synthetic-snapshot", SnapshotVersion: snap.Version, Selection: *toolsPolicy.Selection, Tools: true, Days: 1, Ack: shareAck{Sensitive: true, Policy: 1, Preview: preview["preview_id"].(string), Insecure: true}}
	code, out, _ = call(caller, "POST", "/api/v1/agent-shares", toolsReq)
	if code != 201 {
		t.Fatalf("tools create: %d %v", code, out)
	}
	toolsToken := strings.TrimPrefix(out["public_url"].(string), d.cfg.SharePublicOrigin+"/share/")
	toolsID := out["share"].(map[string]any)["share_id"].(string)
	if toolsToken == token {
		t.Fatal("capability reused")
	}
	code, _, public = call(anonymous, "GET", "/api/public/agent-shares/"+toolsToken, nil)
	if code != 200 || !strings.Contains(public, "Synthetic result") || strings.Contains(public, "native-tool") || strings.Contains(public, "Synthetic input") {
		t.Fatalf("tools-on selection: %d", code)
	}
	code, _, _ = call(caller, "PATCH", "/api/v1/agent-shares/"+toolsID, sharePatchRequest{Revision: 1, Tools: new(bool)})
	if code != 200 {
		t.Fatal("tools-off narrowing failed")
	}
	code, _, public = call(anonymous, "GET", "/api/public/agent-shares/"+toolsToken, nil)
	if code != 200 || strings.Contains(public, "Synthetic result") || strings.Contains(public, "execution") {
		t.Fatal("tools-off still exposed execution")
	}
	// Expiry: once the deadline passes the capability answers exactly like an
	// unknown or revoked one, before any cursor is considered.
	if err = store.ShareTransaction(ctx, func(tx *db.ShareTx) error {
		row, s, err := loadSealed(tx, toolsID)
		if err != nil {
			return err
		}
		s.Meta.Expires = time.Now().Add(-time.Second)
		return saveSealed(tx, row, s)
	}); err != nil {
		t.Fatal(err)
	}
	_, _, expired := call(anonymous, "GET", "/api/public/agent-shares/"+toolsToken+"?cursor=stale", nil)
	code, _, _ = call(anonymous, "GET", "/api/public/agent-shares/"+toolsToken, nil)
	if code != 404 {
		t.Fatal("expired share still readable")
	}
	_, _, revoked := call(anonymous, "GET", "/api/public/agent-shares/"+token, nil)
	bogus := make([]byte, 48)
	copy(bogus, handle)
	_, _, unknown := call(anonymous, "GET", "/api/public/agent-shares/"+base64.RawURLEncoding.EncodeToString(bogus), nil)
	_, _, malformed := call(anonymous, "GET", "/api/public/agent-shares/not-a-token", nil)
	if expired != revoked || revoked != unknown || unknown != malformed {
		t.Fatal("expired, revoked, unknown and malformed capabilities are distinguishable")
	}
	if err = store.ShareTransaction(ctx, func(tx *db.ShareTx) error {
		row, err := tx.Share(id)
		if err != nil {
			return err
		}
		if strings.Contains(string(row.Body), token) || strings.Contains(string(row.Header), token) || row.Hash == token || row.TokenSealed != "" || strings.Contains(string(row.Body), raw) {
			t.Fatal("raw capability persisted or sealed token retained after revoke")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Log("synthetic prepared API: HTTP acknowledgement, exact preview, entropy, hash-only persistence, one-time create, tokenless replay, two subjects/two devices, tools-off, tools-on selection, tools-off narrowing, authority fence, offline narrowing, revoke, expiry, uniform 404 PASS")
}

func TestShareFutureWindowAndCoherentSource(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner := db.SessionShareOwnership{Machine: "synthetic-future-machine", SessionID: "synthetic-future-session", Issuer: "synthetic-future-authority", Subject: "40000000-0000-4000-8000-000000000001", Incarnation: "synthetic-future-incarnation", Generation: "synthetic-future-generation"}
	owner, err = store.AttributeSession(ctx, owner, "synthetic-admin", "Synthetic future acceptance", "synthetic-checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	a := devicewire.ShareAuthority{Issuer: owner.Issuer, Machine: owner.Machine, Generation: owner.Generation}
	var mu sync.Mutex
	data := []byte(`{"type":"assistant","uuid":"historical","message":{"role":"assistant","content":"Historical answer"}}
{"type":"system","subtype":"turn_duration","uuid":"historical-end","parentUuid":"historical"}
`)
	managerConn, nodeConn := net.Pipe()
	node := rpc.New("synthetic-node", nodeConn)
	manager := rpc.New("synthetic-manager", managerConn)
	node.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		var req devicewire.ShareProjectionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		captured := append([]byte(nil), data...)
		mu.Unlock()
		return transcript.ProjectShareBytes(ctx, captured, "synthetic-source", req.Incarnation, req.Previous)
	}
	go node.Serve(ctx, nodeConn)
	go manager.Serve(ctx, managerConn)
	defer node.Close(nil)
	defer manager.Close(nil)
	d := New(Options{Store: store})
	d.cfg = devicewire.Config{ShareAuthorities: map[string]devicewire.ShareAuthority{owner.Machine: a}}
	d.byID[owner.Machine] = &Machine{cfg: MachineConfig{ID: owner.Machine}, d: d, peer: manager, info: proto.NodeInfo{Capabilities: []string{devicewire.ProjectionCapability}}}
	s := sealedShare{Owner: owner, Authority: a, Excluded: map[string]bool{}, Meta: shareMetadata{ID: "synthetic-future-share", Revision: 1, ContentVersion: 1, Status: "active", Future: true, Created: time.Now(), Expires: time.Now().Add(time.Hour)}}
	if err := d.enableShareFuture(ctx, &s); err != nil {
		t.Fatal(err)
	}
	row := db.ShareRow{ID: s.Meta.ID, Issuer: owner.Issuer, Subject: owner.Subject, Machine: owner.Machine, Session: owner.SessionID, Hash: shareHash([]byte("synthetic-future-hash"))}
	persist := func() {
		t.Helper()
		if err := store.ShareTransaction(ctx, func(tx *db.ShareTx) error { return saveSealed(tx, row, s) }); err != nil {
			t.Fatal(err)
		}
	}
	persist()
	read := func() {
		t.Helper()
		if err := store.ShareTransaction(ctx, func(tx *db.ShareTx) error { var err error; row, s, err = loadSealed(tx, row.ID); return err }); err != nil {
			t.Fatal(err)
		}
	}
	appendData := func(text string) { mu.Lock(); data = append(data, []byte(text)...); mu.Unlock() }
	appendData(`{"type":"assistant","uuid":"new-turn","message":{"role":"assistant","content":"Pending future answer"}}` + "\n")
	if err := d.ingestShare(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	read()
	if len(s.Messages) != 0 {
		t.Fatal("unfinished answer published")
	}
	appendData(`{"type":"system","subtype":"turn_duration","uuid":"new-end","parentUuid":"new-turn"}` + "\n")
	if err := d.ingestShare(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	read()
	if len(s.Messages) != 1 || s.Messages[0].Message.Text != "Pending future answer" {
		t.Fatal("future pending answer lost first-seen eligibility")
	}
	appendData(`{"type":"assistant","uuid":"old-partial","message":{"role":"assistant","content":"Old partial`)
	s.Meta.Future = false
	s.Meta.Publication = "frozen"
	persist()
	if err := d.enableShareFuture(ctx, &s); err != nil {
		t.Fatal(err)
	}
	s.Meta.Future = true
	persist()
	appendData(` answer"}}` + "\n" + `{"type":"system","subtype":"turn_duration","uuid":"old-partial-end","parentUuid":"old-partial"}` + "\n")
	if err := d.ingestShare(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	read()
	if len(s.Messages) != 1 {
		t.Fatal("pre-existing partial row was backfilled")
	}
	mu.Lock()
	data[20] = 'X'
	mu.Unlock()
	if err := d.ingestShare(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	read()
	if s.Meta.Publication != "paused" || len(s.Messages) != 1 {
		t.Fatal("source rewrite did not pause with sealed history")
	}
	t.Log("synthetic node RPC + Postgres future ingestion: disabled gap, partial EOF, pending first-seen completion, same-length rewrite pause, sealed history retention PASS")
}

func TestShareCommonClientFixture(t *testing.T) {
	raw, err := os.ReadFile("../../../spec/fixtures/agent-sharing.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	for key, target := range map[string]any{"create_request": new(shareCreateRequest), "create_preview_request": new(sharePolicy), "share": new(shareMetadata), "tool_message": new(devicewire.PublicShareMessage), "narrow_patch": new(sharePatchRequest)} {
		decoder := json.NewDecoder(bytes.NewReader(fixture[key]))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(target); err != nil {
			t.Fatalf("common client fixture %s: %v", key, err)
		}
	}
	var req shareCreateRequest
	_ = json.Unmarshal(fixture["create_request"], &req)
	if !shareRequestUUID(req.RequestID) || !req.Ack.Insecure || req.Future || req.Tools || req.Days != 3 {
		t.Fatal("fixture changed safe defaults or HTTP acknowledgement")
	}
}

func TestShareSelectionAndExpiryUnions(t *testing.T) {
	messages := []devicewire.ShareProjectionMessage{{Message: devicewire.PublicShareMessage{ID: "a"}}, {Message: devicewire.PublicShareMessage{ID: "b"}}, {Message: devicewire.PublicShareMessage{ID: "c"}}}
	selected, err := selectShare(messages, devicewire.ShareSelection{Mode: "from", FromMessageID: "b"})
	if err != nil || len(selected) != 2 {
		t.Fatal("from does not cover complete catalog")
	}
	for _, s := range []devicewire.ShareSelection{{Mode: "all", MessageIDs: []string{"a"}}, {Mode: "individual", MessageIDs: []string{"a", "a"}}, {Mode: "from", FromMessageID: "missing"}} {
		if _, err := selectShare(messages, s); err == nil {
			t.Fatal("invalid union accepted")
		}
	}
	for _, days := range []int{1, 3, 7, 30} {
		if _, err := targetPolicy(sharePolicy{Operation: "create", SnapshotID: "s", SnapshotVersion: "v", Selection: &devicewire.ShareSelection{Mode: "all"}, Days: days}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := targetPolicy(sharePolicy{Operation: "create", SnapshotID: "s", SnapshotVersion: "v", Selection: &devicewire.ShareSelection{Mode: "all"}, Days: 31}, nil); err == nil {
		t.Fatal("creation cap not enforced")
	}
}

func TestShareProjectionContentHashIgnoresOnlyPreviewIDs(t *testing.T) {
	projection := devicewire.ShareProjection{Messages: make([]devicewire.ShareProjectionMessage, 2)}
	before := shareProjectionContentHash(projection)
	assignShareMessageIDs(projection.Messages)
	first, second := projection.Messages[0].Message.ID, projection.Messages[1].Message.ID
	if first == "" || second == "" || first == second {
		t.Fatal("missing or duplicate preview IDs")
	}
	if shareProjectionContentHash(projection) != before || projection.Messages[0].Message.ID != first || projection.Messages[1].Message.ID != second {
		t.Fatal("comparison changed the snapshot or included preview IDs")
	}
	projection.Messages[1].Message.Text = "Changed reply"
	if shareProjectionContentHash(projection) == before {
		t.Fatal("comparison missed changed content")
	}
}

func TestShareInspectPreviewUniqueMessageIDsAndAttribute(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	suffix := rand.Text()
	issuer := "issuer-insp-" + suffix
	machine := "m-insp-" + suffix
	adminSID := "sess-admin-" + suffix
	gen := "gen-insp-" + suffix
	subject := "10000000-0000-4000-8000-000000000401"
	a := devicewire.ShareAuthority{Issuer: issuer, Machine: machine, Generation: gen}
	admin := devicewire.Caller{Kind: "admin", Issuer: issuer, OwnerSubject: subject, CredentialID: "admin-insp-" + suffix, AdmissionID: "adm-insp-" + suffix}

	var mu sync.Mutex
	transcriptData := []byte(`{"type":"user","origin":{"kind":"human"},"uuid":"u1","timestamp":"2026-02-01T00:00:00Z","message":{"role":"user","content":"First question"}}
{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"2026-02-01T00:00:01Z","message":{"role":"assistant","content":"First answer"}}
{"type":"system","subtype":"turn_duration","uuid":"a1-end","parentUuid":"a1","timestamp":"2026-02-01T00:00:02Z"}
{"type":"user","origin":{"kind":"human"},"uuid":"u2","parentUuid":"a1-end","timestamp":"2026-02-01T00:00:03Z","message":{"role":"user","content":"Follow-up question"}}
{"type":"assistant","uuid":"a2","parentUuid":"u2","timestamp":"2026-02-01T00:00:04Z","message":{"role":"assistant","content":"Follow-up answer"}}
{"type":"system","subtype":"turn_duration","uuid":"a2-end","parentUuid":"a2","timestamp":"2026-02-01T00:00:05Z"}
`)
	nodeIncarnation := "inc-insp-" + suffix

	mgrConn, nodeConn := net.Pipe()
	node := rpc.New("node-insp", nodeConn)
	manager := rpc.New("mgr-insp", mgrConn)
	node.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		var req devicewire.ShareProjectionRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		captured := append([]byte(nil), transcriptData...)
		inc := nodeIncarnation
		mu.Unlock()
		return transcript.ProjectShareBytes(ctx, captured, "src-"+req.SessionID, inc, req.Previous)
	}
	go node.Serve(ctx, nodeConn)
	go manager.Serve(ctx, mgrConn)
	t.Cleanup(func() {
		node.Close(nil)
		manager.Close(nil)
		_ = nodeConn.Close()
		_ = mgrConn.Close()
	})

	d := New(Options{Store: store})
	d.cfg = devicewire.Config{ShareAuthorities: map[string]devicewire.ShareAuthority{machine: a}}
	d.byID[machine] = &Machine{
		cfg:  MachineConfig{ID: machine},
		d:    d,
		peer: manager,
		info: proto.NodeInfo{Capabilities: []string{devicewire.ProjectionCapability}},
	}

	mux := d.Handler(http.NotFoundHandler())
	call := func(c devicewire.Caller, method, path string, body any) (int, map[string]any) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		rCtx := devicewire.WithCaller(r.Context(), c)
		rCtx = devicewire.WithShareAuthority(rCtx, a)
		r = r.WithContext(rCtx)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s invalid JSON (%d): %q", method, path, w.Code, w.Body.String())
		}
		return w.Code, out
	}

	assertUniquePreviewIDs := func(label string, preview []any, wantCount int) {
		t.Helper()
		if len(preview) != wantCount {
			t.Fatalf("%s preview len = %d, want %d: %+v", label, len(preview), wantCount, preview)
		}
		seen := make(map[string]int, len(preview))
		for i, item := range preview {
			m := item.(map[string]any)
			mid, _ := m["message_id"].(string)
			if mid == "" {
				t.Fatalf("%s preview[%d] has empty message_id: %+v", label, i, m)
			}
			if prevIdx, dup := seen[mid]; dup {
				t.Fatalf("%s preview[%d] duplicated message_id %q from preview[%d]: %+v", label, i, mid, prevIdx, preview)
			}
			seen[mid] = i
		}
	}

	code, insp := call(admin, http.MethodGet, "/api/v1/admin/sessions/"+machine+"/"+adminSID+"/ownership-inspection", nil)
	if code != http.StatusOK {
		t.Fatalf("admin ownership-inspection = %d %+v", code, insp)
	}
	if int(insp["message_count"].(float64)) != 4 {
		t.Fatalf("admin message_count = %v, want 4", insp["message_count"])
	}
	assertUniquePreviewIDs("admin ownership-inspection", insp["preview"].([]any), 4)

	mu.Lock()
	origData := append([]byte(nil), transcriptData...)
	transcriptData = append(transcriptData, []byte(`{"type":"user","uuid":"u3","parentUuid":"a2-end","timestamp":"2026-02-01T00:00:06Z","message":{"role":"user","content":"Late message"}}
`)...)
	mu.Unlock()
	code, out := call(admin, http.MethodPost, "/api/v1/admin/sessions/"+machine+"/"+adminSID+"/owner", map[string]any{
		"verification_id":         insp["verification_id"],
		"verification_version":    insp["verification_version"],
		"owner_subject":           subject,
		"expected_owner_revision": 0,
		"confirmed":               true,
		"reason":                  "Verify drift rejection",
	})
	if code != http.StatusConflict || out["code"] != "inspection_changed" {
		t.Fatalf("admin attribute after drift = %d %+v, want 409 inspection_changed", code, out)
	}
	mu.Lock()
	transcriptData = origData
	mu.Unlock()

	code, out = call(admin, http.MethodPost, "/api/v1/admin/sessions/"+machine+"/"+adminSID+"/owner", map[string]any{
		"verification_id":         insp["verification_id"],
		"verification_version":    insp["verification_version"],
		"owner_subject":           subject,
		"expected_owner_revision": 0,
		"confirmed":               true,
		"reason":                  "Verify attribution succeeds",
	})
	if code != http.StatusOK || out["owner_subject"] != subject {
		t.Fatalf("admin attribute unchanged = %d %+v, want 200", code, out)
	}
}

// TestPublicShareResultlessToolKeepsPageWhole is the DB-backed end of the
// unfinished-tool fix: a sealed share whose assistant turn carries a tool call
// with no result entry must still serve HTTP 200 with an explicit empty results
// array on that tool. Before the fix the strict public viewer rejected such a
// payload and replaced the whole page with its error state; the current viewer
// tolerates the shape and marks the call unfinished.
func TestPublicShareResultlessToolKeepsPageWhole(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner := db.SessionShareOwnership{Machine: "synthetic-resultless-machine", SessionID: "synthetic-resultless-session", Issuer: "synthetic-resultless-authority", Subject: "50000000-0000-4000-8000-000000000001", Incarnation: "synthetic-resultless-incarnation", Generation: "synthetic-resultless-generation"}
	owner, err = store.AttributeSession(ctx, owner, "synthetic-admin", "Synthetic resultless acceptance", "synthetic-checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	a := devicewire.ShareAuthority{Issuer: owner.Issuer, Machine: owner.Machine, Generation: owner.Generation}
	handle := make([]byte, 16)
	if _, err = rand.Read(handle); err != nil {
		t.Fatal(err)
	}
	d := New(Options{Store: store})
	d.cfg = devicewire.Config{ShareAuthorities: map[string]devicewire.ShareAuthority{owner.Machine: a}, SharePublicOrigin: "http://share.example.test:18661", ShareRoutingHandle: handle}
	raw := append(handle, make([]byte, 32)...)
	if _, err := rand.Read(raw[16:]); err != nil {
		t.Fatal(err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	s := sealedShare{
		Owner:     owner,
		Authority: a,
		Excluded:  map[string]bool{},
		Meta:      shareMetadata{ID: "synthetic-resultless-share", Revision: 1, ContentVersion: 1, Status: "active", Publication: "frozen", Tools: true, Created: time.Now().UTC(), Updated: time.Now().UTC(), Expires: time.Now().Add(time.Hour)},
		Messages: []devicewire.ShareProjectionMessage{{
			Identity: "synthetic-resultless-turn",
			Message: devicewire.PublicShareMessage{
				ID:   "synthetic-resultless-msg",
				Role: devicewire.PublicShareRoleAssistant,
				Text: "Still running.",
				Execution: []devicewire.ShareExecution{{
					Kind:      "tool",
					ToolID:    "synthetic-resultless-tool",
					Name:      "Bash",
					Arguments: `{"command":"npm test"}`,
					Results:   nil,
				}},
			},
		}},
	}
	row := db.ShareRow{ID: s.Meta.ID, Issuer: owner.Issuer, Subject: owner.Subject, Machine: owner.Machine, Session: owner.SessionID, Hash: shareHash([]byte(token))}
	if err = store.ShareTransaction(ctx, func(tx *db.ShareTx) error { return saveSealed(tx, row, s) }); err != nil {
		t.Fatal(err)
	}
	mux := d.Handler(http.NotFoundHandler())
	r := httptest.NewRequest(http.MethodGet, "/api/public/agent-shares/"+token, nil)
	r = r.WithContext(devicewire.WithCaller(r.Context(), devicewire.Caller{Kind: "anonymous"}))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("public read status = %d body=%s", w.Code, w.Body.String())
	}
	var out map[string]any
	if err = json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	msgs, ok := out["messages"].([]any)
	if !ok || len(msgs) != 1 {
		t.Fatalf("messages = %#v", out["messages"])
	}
	exec, ok := msgs[0].(map[string]any)["execution"].([]any)
	if !ok || len(exec) != 1 {
		t.Fatalf("execution = %#v", msgs[0])
	}
	tool := exec[0].(map[string]any)
	if tool["name"] != "Bash" {
		t.Fatalf("pending tool missing from response: %v", tool)
	}
	results, ok := tool["results"].([]any)
	if !ok {
		t.Fatalf("public wire must carry a results array for the pending tool: %s", w.Body.String())
	}
	if len(results) != 0 {
		t.Fatalf("pending results = %v, want an empty array", results)
	}
	t.Log("result-less tool public read serves 200 with an explicit empty results array PASS")
}
func testShareUUID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func TestShareAssistantSessionRefusedAcrossAllRoutes(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	suffix := rand.Text()
	machine := "synthetic-assistant-share-machine-" + suffix
	assistantS := "synthetic-assistant-session-" + suffix
	unboundAs := "synthetic-unbound-assistant-session-" + suffix
	issuer := "synthetic-assistant-authority-" + suffix
	ownerSub := testShareUUID(t)
	otherSub := testShareUUID(t)
	generation := "synthetic-assistant-gen-" + suffix
	snapID := "snap-" + suffix
	prevID := "prev-" + suffix
	inspID := "insp-" + suffix
	shareID := "share-asst-" + suffix

	a := devicewire.ShareAuthority{Issuer: issuer, Machine: machine, Generation: generation}
	owner := db.SessionShareOwnership{
		Machine:     machine,
		SessionID:   assistantS,
		Issuer:      issuer,
		Subject:     ownerSub,
		Incarnation: "synthetic-assistant-inc-" + suffix,
		Generation:  generation,
	}
	owner, err = store.AttributeSession(ctx, owner, "synthetic-admin-"+suffix, "Synthetic pre-existing owner", "synthetic-checkpoint-"+suffix)
	if err != nil {
		t.Fatal(err)
	}
	handle := make([]byte, 16)
	if _, err = rand.Read(handle); err != nil {
		t.Fatal(err)
	}
	d := New(Options{Store: store})
	d.cfg = devicewire.Config{
		ShareAuthorities:   map[string]devicewire.ShareAuthority{machine: a},
		SharePublicOrigin:  "https://share.example.test",
		ShareRoutingHandle: handle,
	}
	d.byID[machine] = &Machine{
		d:      d,
		cfg:    MachineConfig{ID: machine},
		online: true,
		sessions: []proto.Session{
			{MachineID: machine, SessionID: assistantS, Assistant: true},
			{MachineID: machine, SessionID: unboundAs, Assistant: true},
		},
	}

	caller := devicewire.Caller{Kind: "device", Issuer: issuer, OwnerSubject: ownerSub, CredentialID: "dev-owner-" + suffix, BindingRevision: 1, AdmissionID: "adm-owner-" + suffix}
	other := devicewire.Caller{Kind: "device", Issuer: issuer, OwnerSubject: otherSub, CredentialID: "dev-other-" + suffix, BindingRevision: 1, AdmissionID: "adm-other-" + suffix}
	admin := devicewire.Caller{Kind: "admin", Issuer: issuer, OwnerSubject: ownerSub, CredentialID: "admin-" + suffix, AdmissionID: "adm-admin-" + suffix}

	// Seed pre-existing snapshot, preview, inspection, and sealed share (simulating legacy state before assistant refusal).
	snap := shareSnapshot{
		Machine:    machine,
		Session:    assistantS,
		Owner:      owner,
		Authority:  a,
		Version:    "snap-ver-" + suffix,
		Expires:    time.Now().UTC().Add(5 * time.Minute),
		Projection: devicewire.ShareProjection{Complete: true, Messages: []devicewire.ShareProjectionMessage{{Identity: "m1", Message: devicewire.PublicShareMessage{ID: "msg-1", Role: devicewire.PublicShareRoleUser, Text: "Synthetic"}}}},
	}
	policy := sharePolicy{Operation: "create", SnapshotID: snapID, SnapshotVersion: snap.Version, Selection: &devicewire.ShareSelection{Mode: "all"}, Days: 3}
	futureFalse := false
	policy.Future = &futureFalse
	policy.Tools = &futureFalse
	prev := sharePreview{Snapshot: snap, Policy: policy, Messages: snap.Projection.Messages, Version: "prev-ver-" + suffix, Expires: time.Now().UTC().Add(5 * time.Minute)}
	insp := shareInspection{Snapshot: snap, Admin: string(admin.CredentialID), ID: inspID}
	rawTok := make([]byte, 48)
	copy(rawTok, handle)
	_, _ = rand.Read(rawTok[16:])
	pubToken := base64.RawURLEncoding.EncodeToString(rawTok)
	sealed := sealedShare{
		Owner:     owner,
		Authority: a,
		Selection: devicewire.ShareSelection{Mode: "all"},
		Messages:  snap.Projection.Messages,
		Excluded:  map[string]bool{},
		Meta: shareMetadata{
			ID: shareID, Revision: 1, ContentVersion: 1, Status: "active", Publication: "frozen",
			Created: time.Now().UTC(), Updated: time.Now().UTC(), Expires: time.Now().UTC().Add(24 * time.Hour),
		},
	}
	if err := store.ShareTransaction(ctx, func(tx *db.ShareTx) error {
		if err := tx.PutObject(snapID, "snapshot", shareActor(caller), snap.Expires, snap); err != nil {
			return err
		}
		if err := tx.PutObject(prevID, "preview", shareActor(caller), prev.Expires, prev); err != nil {
			return err
		}
		if err := tx.PutObject(inspID, "inspection", admin.Issuer+"/"+string(admin.CredentialID), snap.Expires, insp); err != nil {
			return err
		}
		return saveSealed(tx, db.ShareRow{ID: sealed.Meta.ID, Issuer: owner.Issuer, Subject: owner.Subject, Machine: machine, Session: assistantS, Hash: shareHash([]byte(pubToken))}, sealed)
	}); err != nil {
		t.Fatal(err)
	}

	mux := d.Handler(http.NotFoundHandler())
	call := func(c devicewire.Caller, method, path string, body any) (int, map[string]any) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		ctx := devicewire.WithCaller(r.Context(), c)
		ctx = devicewire.WithShareAuthority(ctx, a)
		r = r.WithContext(ctx)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s invalid JSON (%d): %q", method, path, w.Code, w.Body.String())
		}
		return w.Code, out
	}

	sessionBase := "/api/v1/sessions/" + machine + "/" + assistantS

	// Non-owner must still receive not_owner / 404 without revealing assistant session status.
	code, out := call(other, "GET", sessionBase+"/share-catalog", nil)
	if code != 200 || out["reason"] != "not_owner" {
		t.Fatalf("non-owner catalog = %d %v, want 200 not_owner", code, out)
	}
	code, out = call(other, "POST", sessionBase+"/share-preview", sharePolicy{Operation: "create", SnapshotID: snapID, SnapshotVersion: snap.Version, Selection: &devicewire.ShareSelection{Mode: "all"}, Days: 3})
	if code != 404 || out["code"] != "not_found" {
		t.Fatalf("non-owner preview create = %d %v, want 404 not_found", code, out)
	}
	for _, future := range []bool{false, true} {
		code, out = call(other, "POST", "/api/v1/agent-shares", shareCreateRequest{
			RequestID: testShareUUID(t), Machine: machine, Session: assistantS,
			SnapshotID: snapID, SnapshotVersion: snap.Version,
			Selection: devicewire.ShareSelection{Mode: "all"}, Future: future, Days: 3,
			Ack: shareAck{Sensitive: true, Policy: 1, Preview: prevID},
		})
		if code != 404 || out["code"] != "not_found" {
			t.Fatalf("non-owner create(future=%v) = %d %v, want 404 not_found", future, code, out)
		}
	}
	code, out = call(other, "PATCH", "/api/v1/agent-shares/"+sealed.Meta.ID, sharePatchRequest{Revision: 1})
	if code != 404 || out["code"] != "not_found" {
		t.Fatalf("non-owner patch = %d %v, want 404 not_found", code, out)
	}

	// Owner/unbound catalog -> source_unsupported.
	code, out = call(caller, "GET", sessionBase+"/share-catalog", nil)
	if code != 200 || out["can_share"] != false || out["reason"] != "source_unsupported" {
		t.Fatalf("owner catalog = %d %v, want source_unsupported", code, out)
	}
	code, out = call(caller, "GET", "/api/v1/sessions/"+machine+"/"+unboundAs+"/share-catalog", nil)
	if code != 200 || out["can_share"] != false || out["reason"] != "source_unsupported" {
		t.Fatalf("unbound assistant catalog = %d %v, want source_unsupported", code, out)
	}
	// Catalog continuation -> 409 source_unsupported.
	code, out = call(caller, "GET", sessionBase+"/share-catalog?snapshot_id="+snapID, nil)
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("catalog continuation = %d %v, want 409 source_unsupported", code, out)
	}
	// Preview create + read -> 409 source_unsupported (both with seeded snapshot and with missing snapshot).
	code, out = call(caller, "POST", sessionBase+"/share-preview", sharePolicy{Operation: "create", SnapshotID: snapID, SnapshotVersion: snap.Version, Selection: &devicewire.ShareSelection{Mode: "all"}, Days: 3})
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("preview create = %d %v, want 409 source_unsupported", code, out)
	}
	code, out = call(caller, "POST", sessionBase+"/share-preview", sharePolicy{Operation: "create", SnapshotID: "missing-snap", SnapshotVersion: "missing-ver", Selection: &devicewire.ShareSelection{Mode: "all"}, Days: 3})
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("preview create missing snapshot = %d %v, want 409 source_unsupported", code, out)
	}
	code, out = call(caller, "GET", sessionBase+"/share-preview/"+prevID, nil)
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("preview read = %d %v, want 409 source_unsupported", code, out)
	}
	// Create (both future=false and future=true) -> 409 source_unsupported regardless of preview state
	// (matching preview, mismatched preview, missing preview, empty ack, or unbound assistant session).
	createCases := []struct {
		name    string
		session string
		future  bool
		ack     shareAck
	}{
		{"owned future=false matching preview", assistantS, false, shareAck{Sensitive: true, Policy: 1, Preview: prevID}},
		{"owned future=true mismatched preview", assistantS, true, shareAck{Sensitive: true, Policy: 1, Preview: prevID}},
		{"owned future=false missing preview", assistantS, false, shareAck{Sensitive: true, Policy: 1, Preview: "missing-preview"}},
		{"owned future=true missing preview", assistantS, true, shareAck{Sensitive: true, Policy: 1, Preview: "missing-preview"}},
		{"owned future=false empty ack", assistantS, false, shareAck{}},
		{"owned future=true empty ack", assistantS, true, shareAck{}},
		{"unbound future=false", unboundAs, false, shareAck{}},
		{"unbound future=true", unboundAs, true, shareAck{}},
	}
	for _, tc := range createCases {
		code, out = call(caller, "POST", "/api/v1/agent-shares", shareCreateRequest{
			RequestID: testShareUUID(t), Machine: machine, Session: tc.session,
			SnapshotID: snapID, SnapshotVersion: snap.Version,
			Selection: devicewire.ShareSelection{Mode: "all"}, Future: tc.future, Days: 3,
			Ack: tc.ack,
		})
		if code != 409 || out["code"] != "source_unsupported" {
			t.Fatalf("create(%s) = %d %v, want 409 source_unsupported", tc.name, code, out)
		}
	}
	// Patch (both narrowing and include_future refresh) -> 409 source_unsupported.
	futureTrue := true
	code, out = call(caller, "PATCH", "/api/v1/agent-shares/"+sealed.Meta.ID, sharePatchRequest{Revision: 1, Tools: &futureFalse})
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("patch = %d %v, want 409 source_unsupported", code, out)
	}
	code, out = call(caller, "PATCH", "/api/v1/agent-shares/"+sealed.Meta.ID, sharePatchRequest{Revision: 1, ContentVersion: 1, Future: &futureTrue, Ack: &shareAck{Sensitive: true, Policy: 1, Preview: prevID}})
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("patch include_future = %d %v, want 409 source_unsupported", code, out)
	}
	// Public read of any legacy assistant share -> uniform 404.
	code, _ = call(devicewire.Caller{Kind: "anonymous"}, "GET", "/api/public/agent-shares/"+pubToken, nil)
	if code != 404 {
		t.Fatalf("public read of assistant share = %d, want 404", code)
	}
	// Admin ownership inspection & attribution -> 409 source_unsupported (with valid or missing inspection).
	code, out = call(admin, "GET", "/api/v1/admin/sessions/"+machine+"/"+assistantS+"/ownership-inspection", nil)
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("admin inspect = %d %v, want 409 source_unsupported", code, out)
	}
	code, out = call(admin, "POST", "/api/v1/admin/sessions/"+machine+"/"+assistantS+"/owner", map[string]any{
		"verification_id": inspID, "verification_version": snap.Version,
		"owner_subject": ownerSub, "expected_owner_revision": 0, "confirmed": true, "reason": "Synthetic test",
	})
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("admin attribute = %d %v, want 409 source_unsupported", code, out)
	}
	code, out = call(admin, "POST", "/api/v1/admin/sessions/"+machine+"/"+assistantS+"/owner", map[string]any{
		"verification_id": "missing-insp", "verification_version": "missing-ver",
		"owner_subject": ownerSub, "expected_owner_revision": 0, "confirmed": true, "reason": "Synthetic test",
	})
	if code != 409 || out["code"] != "source_unsupported" {
		t.Fatalf("admin attribute missing inspection = %d %v, want 409 source_unsupported", code, out)
	}
}

func TestShareTitleMetadataAndMetaEndpoint(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	owner := db.SessionShareOwnership{
		Machine: "synthetic-title-machine", SessionID: "synthetic-title-session",
		Issuer: "synthetic-title-authority", Subject: "10000000-0000-4000-8000-000000000099",
		Incarnation: "synthetic-incarnation", Generation: "synthetic-generation",
	}
	owner, err = store.AttributeSession(ctx, owner, "synthetic-admin", "Synthetic title test", "synthetic-checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	a := devicewire.ShareAuthority{Issuer: owner.Issuer, Machine: owner.Machine, Generation: owner.Generation}
	handle := make([]byte, 16)
	if _, err = rand.Read(handle); err != nil {
		t.Fatal(err)
	}
	d := New(Options{Store: store})
	d.cfg = devicewire.Config{
		ShareAuthorities:   map[string]devicewire.ShareAuthority{owner.Machine: a},
		SharePublicOrigin:  "https://share.example.test",
		ShareRoutingHandle: handle,
	}
	d.byID[owner.Machine] = &Machine{
		cfg: MachineConfig{ID: owner.Machine},
		d:   d,
		sessions: []proto.Session{{
			MachineID:  owner.Machine,
			SessionID:  owner.SessionID,
			Title:      "Rate limiter architecture review",
			Agent:      "claude",
			AgentLabel: "Claude Code",
			Model:      "sonnet-4.6",
		}},
	}
	caller := devicewire.Caller{Kind: "device", Issuer: owner.Issuer, OwnerSubject: owner.Subject, CredentialID: "synthetic-dev", BindingRevision: 1, AdmissionID: "synthetic-adm"}
	snap := shareSnapshot{
		Machine: owner.Machine, Session: owner.SessionID, Owner: owner, Authority: a,
		Version: "snap-title-v1", Expires: time.Now().Add(5 * time.Minute),
		Projection: devicewire.ShareProjection{
			Complete: true,
			Messages: []devicewire.ShareProjectionMessage{
				{Identity: "m1", Message: devicewire.PublicShareMessage{ID: "sel-1", Role: "user", Text: "Synthetic secret user prompt"}},
				{Identity: "m2", Message: devicewire.PublicShareMessage{ID: "sel-2", Role: "assistant", Text: "Synthetic secret reply"}},
			},
		},
	}
	if err = store.ShareTransaction(ctx, func(tx *db.ShareTx) error {
		return tx.PutObject("snap-title", "snapshot", shareActor(caller), snap.Expires, snap)
	}); err != nil {
		t.Fatal(err)
	}
	mux := d.Handler(http.NotFoundHandler())
	call := func(c devicewire.Caller, method, path string, body any) (int, map[string]any, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(devicewire.WithCaller(r.Context(), c))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("invalid json %d: %s", w.Code, w.Body.String())
		}
		return w.Code, out, w.Body.String()
	}

	policy := sharePolicy{Operation: "create", SnapshotID: "snap-title", SnapshotVersion: snap.Version, Selection: &devicewire.ShareSelection{Mode: "all"}, Days: 3}
	code, preview, _ := call(caller, "POST", "/api/v1/sessions/"+owner.Machine+"/"+owner.SessionID+"/share-preview", policy)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, preview)
	}
	// Default title comes from the session when req.Title is omitted.
	req := shareCreateRequest{
		RequestID: testShareUUID(t), Machine: owner.Machine, Session: owner.SessionID,
		SnapshotID: "snap-title", SnapshotVersion: snap.Version,
		Selection: devicewire.ShareSelection{Mode: "all"}, Days: 3,
		Ack: shareAck{Sensitive: true, Policy: 1, Preview: preview["preview_id"].(string)},
	}
	code, created, _ := call(caller, "POST", "/api/v1/agent-shares", req)
	if code != 201 {
		t.Fatalf("create default title: %d %v", code, created)
	}
	shareMeta := created["share"].(map[string]any)
	if shareMeta["title"] != "Rate limiter architecture review" {
		t.Fatalf("share metadata title = %v, want session title", shareMeta["title"])
	}
	token := strings.TrimPrefix(created["public_url"].(string), "https://share.example.test/share/")

	anon := devicewire.Caller{Kind: "anonymous"}
	code, pub, _ := call(anon, "GET", "/api/public/agent-shares/"+token, nil)
	if code != 200 || pub["title"] != "Rate limiter architecture review" || pub["agent"] != "claude" || pub["agent_label"] != "Claude Code" || pub["model"] != "sonnet-4.6" || pub["target_kind"] != "agent" || pub["total_messages"] != float64(2) || pub["created_at"] == "" {
		t.Fatalf("unexpected public metadata: %d %v", code, pub)
	}
	// ?meta=1 returns only the title and never any message content.
	code, metaOnly, rawMeta := call(anon, "GET", "/api/public/agent-shares/"+token+"?meta=1", nil)
	if code != 200 || metaOnly["title"] != "Rate limiter architecture review" || strings.Contains(rawMeta, "Synthetic secret") || strings.Contains(rawMeta, "messages") {
		t.Fatalf("unexpected meta=1 response: %d %s", code, rawMeta)
	}

	// Custom title override on create.
	code, preview2, _ := call(caller, "POST", "/api/v1/sessions/"+owner.Machine+"/"+owner.SessionID+"/share-preview", policy)
	if code != 200 {
		t.Fatalf("preview2: %d %v", code, preview2)
	}
	req2 := req
	req2.RequestID = testShareUUID(t)
	req2.Title = "  Custom\nDisplay Title  "
	req2.Ack.Preview = preview2["preview_id"].(string)
	code, created2, _ := call(caller, "POST", "/api/v1/agent-shares", req2)
	if code != 201 {
		t.Fatalf("create custom title: %d %v", code, created2)
	}
	token2 := strings.TrimPrefix(created2["public_url"].(string), "https://share.example.test/share/")
	code, meta2, _ := call(anon, "GET", "/api/public/agent-shares/"+token2+"?meta=1", nil)
	if code != 200 || meta2["title"] != "Custom Display Title" {
		t.Fatalf("custom title meta=1 = %d %v", code, meta2)
	}

	// Revoking hides ?meta=1 behind uniform 404.
	shareID := shareMeta["share_id"].(string)
	code, _, _ = call(caller, "DELETE", "/api/v1/agent-shares/"+shareID, map[string]any{"expected_revision": 1})
	if code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	code, _, rawRevoked := call(anon, "GET", "/api/public/agent-shares/"+token+"?meta=1", nil)
	if code != 404 || strings.Contains(rawRevoked, "Rate limiter") {
		t.Fatalf("revoked meta=1 leaked title: %d %s", code, rawRevoked)
	}
}

// The dialog's "Latest messages" snippet keeps a message's lines, so a table or a list still reads as one there (#27787).
func TestShareRecentSnippetKeepsLines(t *testing.T) {
	table := "Hello, I can help.\r\n\n\n\n| Item | Notes |   \n| --- | --- |\n| Calendar | Meetings\x07 and reminders |\n"
	if got, want := shareRecentSnippet(table, 240), "Hello, I can help.\n\n| Item | Notes |\n| --- | --- |\n| Calendar | Meetings and reminders |"; got != want {
		t.Fatalf("table snippet = %q, want %q", got, want)
	}
	command := "Run:\n1) find ~/project -not -path '*/.*' | sort\n2) du -sh ~/project/*\tdone"
	if got := shareRecentSnippet(command, 240); got != command {
		t.Fatalf("command snippet = %q, want it unchanged", got)
	}
	// Cut at the last line break once that keeps half the limit: no table row is cut through.
	rows := "| A | B |\n| --- | --- |\n| one | two |\n| three | four |"
	if got, want := shareRecentSnippet(rows, 40), "| A | B |\n| --- | --- |\n| one | two |"; got != want {
		t.Fatalf("cut snippet = %q, want %q", got, want)
	}
	// A first line longer than the limit is cut in it, by characters.
	if got := shareRecentSnippet("中文标题很长需要按字符截断\n第二行", 4); got != "中文标题" {
		t.Fatalf("long first line = %q, want %q", got, "中文标题")
	}
	// A short first line under half the limit does not leave the snippet that short.
	if got, want := shareRecentSnippet("Hi\nabcdefghijklmnopqrstuvwxyz", 10), "Hi\nabcdefg"; got != want {
		t.Fatalf("short first line = %q, want %q", got, want)
	}
}

func TestSharePublicMetadataHelpers(t *testing.T) {
	for _, raw := range []string{"open /home/alice/private", "read etc/passwd now", "home∕alice∕.ssh∕id_rsa", "https://example.test/%2Fetc%2Fshadow", "the session ID is 00000000-0000-4000-8000-000000000009"} {
		if got := sanitizeShareText(raw, 200); got == raw || strings.Contains(got, "alice") || strings.Contains(got, "shadow") || strings.Contains(got, "00000000") {
			t.Fatalf("unsafe share metadata %q", got)
		}
	}
	if got := sanitizeShareText("  Line 1\n\tLine 2  ", 200); got != "Line 1 Line 2" {
		t.Fatalf("sanitizeShareText = %q, want %q", got, "Line 1 Line 2")
	}
	if got := sanitizeShareText("中文标题很长需要按字符截断", 4); got != "中文标题" {
		t.Fatalf("sanitizeShareText UTF-8 truncation = %q, want %q", got, "中文标题")
	}
	reqModel := "fallback-model"
	if got := sessionShareModel(proto.Session{Model: "sonnet-4.6", RequestedModel: &reqModel}); got != "sonnet-4.6" {
		t.Fatalf("sessionShareModel(Model) = %q, want sonnet-4.6", got)
	}
	if got := sessionShareModel(proto.Session{RequestedModel: &reqModel}); got != "fallback-model" {
		t.Fatalf("sessionShareModel(RequestedModel) = %q, want fallback-model", got)
	}

	// Meta.Title takes precedence over ConversationTitle; assistant shares default agentLabel to Persona.
	title, agent, label, model := sharePublicMetadata(sealedShare{
		TargetKind:        db.ShareTargetAssistant,
		ConversationTitle: "Older conversation title",
		Model:             "sonnet-4.6",
		Meta:              shareMetadata{Title: "Custom share title"},
	})
	if title != "Custom share title" || agent != "" || label != "Persona" || model != "sonnet-4.6" {
		t.Fatalf("assistant sharePublicMetadata = (%q,%q,%q,%q)", title, agent, label, model)
	}

	// Older sealed shares with only ConversationTitle still expose a display title.
	title, agent, label, model = sharePublicMetadata(sealedShare{
		TargetKind:        db.ShareTargetAgent,
		ConversationTitle: "Legacy agent title",
		Agent:             "claude",
		AgentLabel:        "Claude Code",
	})
	if title != "Legacy agent title" || agent != "claude" || label != "Claude Code" || model != "" {
		t.Fatalf("legacy agent sharePublicMetadata = (%q,%q,%q,%q)", title, agent, label, model)
	}
}

func TestBuildPublicShareResponseTargetKind(t *testing.T) {
	// The authoritative kind lets the viewer label the assistant correctly. Every
	// non-assistant sealed share normalizes to "agent", including Agent shares created
	// before target_kind/metadata existed (empty TargetKind and no agent fields) and
	// Agent shares that captured only a display label without the runtime id.
	cases := []struct {
		name string
		s    sealedShare
		want string
	}{
		{"current assistant", sealedShare{TargetKind: db.ShareTargetAssistant, AgentLabel: "Persona"}, db.ShareTargetAssistant},
		{"current agent", sealedShare{TargetKind: db.ShareTargetAgent, Agent: "claude", AgentLabel: "Claude Code"}, db.ShareTargetAgent},
		{"legacy agent without kind or metadata", sealedShare{}, db.ShareTargetAgent},
		{"legacy agent with label but no id", sealedShare{AgentLabel: "Claude Code"}, db.ShareTargetAgent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildPublicShareResponse(tc.s, publicSharePageResult{}, 0)
			if got["target_kind"] != tc.want {
				t.Fatalf("target_kind = %v, want %q (full: %v)", got["target_kind"], tc.want, got)
			}
		})
	}
}

func TestPublishedAssistantFiltersBeforePagination(t *testing.T) {
	devices := New(Options{})
	read := func(query string) (map[string]any, error) {
		snapshot := sealedShare{
			TargetKind: db.ShareTargetAssistant,
			Meta:       shareMetadata{ID: "sample", Revision: 1, ContentVersion: 1, Tools: true},
			Messages: []devicewire.ShareProjectionMessage{
				{Message: devicewire.PublicShareMessage{ID: "first", Role: "user", Text: "Question"}},
				{Message: devicewire.PublicShareMessage{ID: "private", Role: "assistant", Text: "Read /home/example/private.txt"}},
				{Message: devicewire.PublicShareMessage{ID: "reply", Role: "assistant", Text: "The session ID is 12345678-1234-4234-8234-123456789012", Execution: []devicewire.ShareExecution{{Text: "tool output"}}}},
			},
		}
		body, err := devices.publishedResponse(nil, httptest.NewRequest(http.MethodGet, "/?"+query, nil), "token", snapshot)
		if err != nil {
			return nil, err
		}
		return body.(map[string]any), nil
	}
	latest, err := read("from=latest&limit=1")
	if err != nil || latest["total_messages"] != 2 {
		t.Fatalf("unexpected filtered total: %v %v", latest, err)
	}
	messages := latest["messages"].([]devicewire.PublicShareMessage)
	if len(messages) != 1 || !strings.Contains(messages[0].Text, "session ID") || strings.Contains(messages[0].Text, "12345678") || len(messages[0].Execution) != 0 {
		t.Fatalf("public assistant reply: %+v", messages)
	}
	before := latest["before_cursor"].(*string)
	if before == nil {
		t.Fatal("missing earlier page")
	}
	older, err := read("before=" + *before + "&limit=1")
	if err != nil || older["has_older"] != false || older["total_messages"] != 2 {
		t.Fatalf("unexpected page before reply: %v %v", older, err)
	}
	if rows := older["messages"].([]devicewire.PublicShareMessage); len(rows) != 1 || rows[0].Text != "Question" {
		t.Fatalf("earlier page contained a filtered message: %+v", rows)
	}
	fallback, err := read("around=" + shareHash([]byte("public:sample/private"))[:32] + "&limit=1")
	if err != nil || fallback["has_older"] != false || fallback["total_messages"] != 2 {
		t.Fatalf("filtered anchor did not fall back to the opening page: %v %v", fallback, err)
	}
	if rows := fallback["messages"].([]devicewire.PublicShareMessage); len(rows) != 1 || rows[0].Text != "Question" {
		t.Fatalf("filtered anchor exposed hidden text: %+v", rows)
	}
}

func TestPublishedPageNeverLeavesSelection(t *testing.T) {
	devices := New(Options{})
	var history []devicewire.ShareProjectionMessage
	for index := range 93 {
		name := fmt.Sprintf("line-%d", index)
		history = append(history, devicewire.ShareProjectionMessage{Message: devicewire.PublicShareMessage{ID: devicewire.PublicShareMessageID(name), Text: name}})
	}
	selected := sealedShare{Meta: shareMetadata{ID: "first", Revision: 1, ContentVersion: 2}, Messages: history[89:]}
	read := func(token string, snapshot sealedShare, query string) (publicSharePageResult, error) {
		return devices.publishedPage(nil, httptest.NewRequest(http.MethodGet, "/?"+query, nil), token, snapshot, false)
	}
	page, err := read("original", selected, "from=latest&limit=2")
	if err != nil || page.BeforeCursor == nil || len(page.Messages) != 2 || page.Messages[0].Text != "line-91" {
		t.Fatalf("latest %+v %v", page, err)
	}
	query := "before=" + *page.BeforeCursor
	older, err := read("original", selected, query)
	if err != nil || older.BeforeCursor != nil || len(older.Messages) != 2 || older.Messages[0].Text != "line-89" {
		t.Fatalf("older %+v %v", older, err)
	}
	for _, invalid := range []string{query + "&before=other", query + "&cursor=old", query + "A"} {
		if _, err := read("original", selected, invalid); err == nil {
			t.Fatal("invalid cursor accepted")
		}
	}
	if _, err := read("additional", selected, query); err == nil {
		t.Fatal("another capability reused a cursor")
	}
	box := devices.shareSecretBox()
	root, err := box.Key()
	if err != nil {
		t.Fatal(err)
	}
	link, err := box.Derive("persona share link v1", 32)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range [][]byte{root, link} {
		mac := hmac.New(sha256.New, key)
		fmt.Fprint(mac, "share-page/v1/public:original/first")
		cursor := encodePublicShareCursor(hex.EncodeToString(mac.Sum(nil)), "first", 1, 2, 2)
		if _, err := read("original", selected, "before="+cursor); err == nil {
			t.Fatal("cursor authenticated with a non-cursor key")
		}
	}
	other := selected
	other.Meta.ID = "second"
	if _, err := read("original", other, query); err == nil {
		t.Fatal("another share reused a cursor")
	}
	selected.Meta.Revision++
	if _, err := read("original", selected, query); err != shareFail("share_changed") {
		t.Fatalf("stale cursor %v", err)
	}
}

func TestPublicShareWindowPaginationAndBounds(t *testing.T) {
	if got := normalizeShareOpenAt(""); got != "start" {
		t.Fatalf("normalizeShareOpenAt(\"\") = %q, want start", got)
	}
	if got := normalizeShareOpenAt("latest"); got != "latest" {
		t.Fatalf("normalizeShareOpenAt(latest) = %q, want latest", got)
	}
	if got := normalizeShareOpenAt("unknown"); got != "start" {
		t.Fatalf("normalizeShareOpenAt(unknown) = %q, want start", got)
	}
	if got, err := parseShareOpenAt("", false); err != nil || got != "start" {
		t.Fatalf("parseShareOpenAt(\"\", false) = (%q, %v)", got, err)
	}
	if _, err := parseShareOpenAt("", true); err == nil {
		t.Fatal("parseShareOpenAt(\"\", true) expected error")
	}
	if _, err := parseShareOpenAt("middle", false); err == nil {
		t.Fatal("parseShareOpenAt(middle) expected error")
	}

	const total = 210
	msgs := make([]devicewire.PublicShareMessage, total)
	for i := range msgs {
		role := devicewire.PublicShareRoleUser
		if i%2 == 1 {
			role = devicewire.PublicShareRoleAssistant
		}
		msgs[i] = devicewire.PublicShareMessage{
			ID:   devicewire.PublicShareMessageID(fmt.Sprintf("msg-%03d", i)),
			Role: role,
			Text: fmt.Sprintf("Message #%03d", i),
		}
	}
	const actor = "public:hash-a"
	const resource = "share-id-1"
	const rev, cver int64 = 2, 3

	runQuery := func(rawQuery, openAt string) (publicSharePageResult, error) {
		r := httptest.NewRequest(http.MethodGet, "/api/public/agent-shares/tok?"+rawQuery, nil)
		return publicSharePage(nil, r, actor, resource, rev, cver, openAt, msgs)
	}

	// Default resolves according to openAt.
	resStart, err := runQuery("from=default&limit=25", "start")
	if err != nil || len(resStart.Messages) != 25 || resStart.Messages[0].ID != "msg-000" || resStart.Messages[24].ID != "msg-024" || resStart.HasOlder || !resStart.HasNewer || resStart.BeforeCursor != nil || resStart.AfterCursor == nil {
		t.Fatalf("from=default (start): err=%v len=%d hasOlder=%v hasNewer=%v", err, len(resStart.Messages), resStart.HasOlder, resStart.HasNewer)
	}
	resLatest, err := runQuery("from=default&limit=25", "latest")
	if err != nil || len(resLatest.Messages) != 25 || resLatest.Messages[0].ID != "msg-185" || resLatest.Messages[24].ID != "msg-209" || !resLatest.HasOlder || resLatest.HasNewer || resLatest.BeforeCursor == nil || resLatest.AfterCursor != nil {
		t.Fatalf("from=default (latest): err=%v len=%d first=%v last=%v", err, len(resLatest.Messages), resLatest.Messages[0].ID, resLatest.Messages[len(resLatest.Messages)-1].ID)
	}

	// Walk newest-to-oldest via ?before= and confirm complete disjoint chronological coverage.
	var backward [][]devicewire.PublicShareMessage
	backward = append(backward, resLatest.Messages)
	cursor := resLatest.BeforeCursor
	for cursor != nil {
		page, err := runQuery("before="+url.QueryEscape(*cursor)+"&limit=25", "latest")
		if err != nil {
			t.Fatalf("before walk failed: %v", err)
		}
		if len(page.Messages) == 0 {
			t.Fatal("empty before page")
		}
		// Each page itself stays chronological oldest->newest.
		for i := 1; i < len(page.Messages); i++ {
			if page.Messages[i-1].ID >= page.Messages[i].ID {
				t.Fatalf("non-chronological order in before page: %s >= %s", page.Messages[i-1].ID, page.Messages[i].ID)
			}
		}
		if !page.HasNewer || page.AfterCursor == nil {
			t.Fatalf("before page must expose after_cursor for newer messages")
		}
		backward = append(backward, page.Messages)
		cursor = page.BeforeCursor
	}
	var assembledBack []devicewire.PublicShareMessage
	for i := len(backward) - 1; i >= 0; i-- {
		assembledBack = append(assembledBack, backward[i]...)
	}
	if len(assembledBack) != total || assembledBack[0].ID != "msg-000" || assembledBack[total-1].ID != "msg-209" {
		t.Fatalf("backward walk assembled %d messages, want %d", len(assembledBack), total)
	}
	for i, m := range assembledBack {
		if m.ID != msgs[i].ID {
			t.Fatalf("backward walk mismatch at %d: got %s want %s", i, m.ID, msgs[i].ID)
		}
	}

	// Walk oldest-to-newest via ?after= and confirm complete disjoint chronological coverage.
	var assembledFwd []devicewire.PublicShareMessage
	assembledFwd = append(assembledFwd, resStart.Messages...)
	afterCursor := resStart.AfterCursor
	for afterCursor != nil {
		page, err := runQuery("after="+url.QueryEscape(*afterCursor)+"&limit=25", "start")
		if err != nil {
			t.Fatalf("after walk failed: %v", err)
		}
		if !page.HasOlder || page.BeforeCursor == nil {
			t.Fatal("after page must expose before_cursor for older messages")
		}
		assembledFwd = append(assembledFwd, page.Messages...)
		afterCursor = page.AfterCursor
	}
	if len(assembledFwd) != total {
		t.Fatalf("forward walk assembled %d messages, want %d", len(assembledFwd), total)
	}
	for i, m := range assembledFwd {
		if m.ID != msgs[i].ID {
			t.Fatalf("forward walk mismatch at %d: got %s want %s", i, m.ID, msgs[i].ID)
		}
	}

	// Deep-link lookup (?around=): middle, near start, near end, and missing fallback.
	mid, err := runQuery("around=msg-105&limit=20", "start")
	if err != nil || len(mid.Messages) != 20 || !mid.HasOlder || !mid.HasNewer || mid.BeforeCursor == nil || mid.AfterCursor == nil {
		t.Fatalf("around middle unexpected: err=%v len=%d older=%v newer=%v", err, len(mid.Messages), mid.HasOlder, mid.HasNewer)
	}
	foundMid := false
	for _, m := range mid.Messages {
		if m.ID == "msg-105" {
			foundMid = true
		}
	}
	if !foundMid {
		t.Fatal("around=msg-105 did not include target message")
	}

	nearStart, err := runQuery("around=msg-002&limit=20", "latest")
	if err != nil || len(nearStart.Messages) != 20 || nearStart.Messages[0].ID != "msg-000" || nearStart.HasOlder || !nearStart.HasNewer {
		t.Fatalf("around near start unexpected: err=%v len=%d first=%s", err, len(nearStart.Messages), nearStart.Messages[0].ID)
	}

	nearEnd, err := runQuery("around=msg-208&limit=20", "start")
	if err != nil || len(nearEnd.Messages) != 20 || nearEnd.Messages[19].ID != "msg-209" || !nearEnd.HasOlder || nearEnd.HasNewer {
		t.Fatalf("around near end unexpected: err=%v len=%d last=%s", err, len(nearEnd.Messages), nearEnd.Messages[len(nearEnd.Messages)-1].ID)
	}

	// Unknown around target falls back cleanly to share's open_at page without erroring.
	missingFallback, err := runQuery("around=msg-does-not-exist&limit=15", "latest")
	if err != nil || len(missingFallback.Messages) != 15 || missingFallback.Messages[14].ID != "msg-209" {
		t.Fatalf("around missing fallback unexpected: err=%v len=%d", err, len(missingFallback.Messages))
	}

	// Bounds, mutually exclusive params, forged cursor, and stale version checks.
	assertFault := func(query string, wantStatus int, wantCode string) {
		t.Helper()
		_, err := runQuery(query, "start")
		var f shareFault
		if !errors.As(err, &f) || f.status != wantStatus || f.code != wantCode {
			t.Fatalf("query(%q) err=%v, want %d %s", query, err, wantStatus, wantCode)
		}
	}
	assertFault("from=bogus&limit=10", 400, "invalid_request")
	assertFault("from=&limit=10", 400, "invalid_request")
	assertFault("before=&limit=10", 400, "invalid_request")
	assertFault("after=&limit=10", 400, "invalid_request")
	assertFault("around=&limit=10", 400, "invalid_request")
	assertFault("from=start&limit=0", 400, "invalid_request")
	assertFault("from=start&limit=101", 400, "invalid_request")
	assertFault("before="+url.QueryEscape(*resLatest.BeforeCursor)+"&after="+url.QueryEscape(*resStart.AfterCursor), 400, "invalid_request")
	assertFault("from=start&around=msg-010", 400, "invalid_request")
	assertFault("before=not-valid-base64!!!", 400, "invalid_request")
	assertFault("before="+url.QueryEscape(encodePublicShareCursor("public:other", resource, rev, cver, 10)), 400, "invalid_request")
	assertFault("before="+url.QueryEscape(encodePublicShareCursor(actor, resource, rev, cver, 0)), 400, "invalid_request")
	assertFault("before="+url.QueryEscape(encodePublicShareCursor(actor, resource, rev, cver, total+1)), 400, "invalid_request")
	assertFault("after="+url.QueryEscape(encodePublicShareCursor(actor, resource, rev, cver, total)), 400, "invalid_request")
	assertFault("before="+url.QueryEscape(encodePublicShareCursor(actor, resource, rev-1, cver, 50)), 409, "share_changed")
	assertFault("after="+url.QueryEscape(encodePublicShareCursor(actor, resource, rev, cver-1, 50)), 409, "share_changed")
}

func TestShareOpenAtAndBidirectionalPaginationHTTP(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip("test database is required")
	}
	store, err := db.Open(ctx, dsn, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	owner := db.SessionShareOwnership{
		Machine: "synthetic-page-machine", SessionID: "synthetic-page-session",
		Issuer: "synthetic-page-authority", Subject: "10000000-0000-4000-8000-000000000088",
		Incarnation: "synthetic-incarnation", Generation: "synthetic-generation",
	}
	owner, err = store.AttributeSession(ctx, owner, "synthetic-admin", "Synthetic pagination test", "synthetic-checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	a := devicewire.ShareAuthority{Issuer: owner.Issuer, Machine: owner.Machine, Generation: owner.Generation}
	handle := make([]byte, 16)
	if _, err = rand.Read(handle); err != nil {
		t.Fatal(err)
	}
	d := New(Options{Store: store})
	d.cfg = devicewire.Config{
		ShareAuthorities:   map[string]devicewire.ShareAuthority{owner.Machine: a},
		SharePublicOrigin:  "https://share.example.test",
		ShareRoutingHandle: handle,
	}
	caller := devicewire.Caller{Kind: "device", Issuer: owner.Issuer, OwnerSubject: owner.Subject, CredentialID: "synthetic-dev", BindingRevision: 1, AdmissionID: "synthetic-adm"}

	const total = 45
	projMsgs := make([]devicewire.ShareProjectionMessage, total)
	for i := range projMsgs {
		role := devicewire.PublicShareRoleUser
		if i%2 == 1 {
			role = devicewire.PublicShareRoleAssistant
		}
		projMsgs[i] = devicewire.ShareProjectionMessage{
			Identity: fmt.Sprintf("id-%03d", i),
			Message:  devicewire.PublicShareMessage{ID: devicewire.PublicShareMessageID(fmt.Sprintf("sel-%03d", i)), Role: role, Text: fmt.Sprintf("Turn %03d", i)},
		}
	}
	snap := shareSnapshot{
		Machine: owner.Machine, Session: owner.SessionID, Owner: owner, Authority: a,
		Version: "snap-page-v1", Expires: time.Now().Add(5 * time.Minute),
		Projection: devicewire.ShareProjection{Complete: true, Messages: projMsgs},
	}
	if err = store.ShareTransaction(ctx, func(tx *db.ShareTx) error {
		return tx.PutObject("snap-page", "snapshot", shareActor(caller), snap.Expires, snap)
	}); err != nil {
		t.Fatal(err)
	}

	mux := d.Handler(http.NotFoundHandler())
	call := func(c devicewire.Caller, method, path string, body any) (int, map[string]any, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(devicewire.WithCaller(r.Context(), c))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("invalid json %d: %s", w.Code, w.Body.String())
		}
		return w.Code, out, w.Body.String()
	}

	// Reject invalid open_at on create.
	code, _, _ := call(caller, "POST", "/api/v1/agent-shares", shareCreateRequest{
		RequestID: testShareUUID(t), Machine: owner.Machine, Session: owner.SessionID,
		SnapshotID: "snap-page", SnapshotVersion: snap.Version, OpenAt: "invalid",
		Selection: devicewire.ShareSelection{Mode: "all"}, Days: 3,
	})
	if code != 400 {
		t.Fatalf("invalid open_at create = %d, want 400", code)
	}

	// Create default share (omitted open_at -> "start").
	code, createdDefault, _ := call(caller, "POST", "/api/v1/agent-shares", shareCreateRequest{
		RequestID: testShareUUID(t), Machine: owner.Machine, Session: owner.SessionID,
		SnapshotID: "snap-page", SnapshotVersion: snap.Version,
		Selection: devicewire.ShareSelection{Mode: "all"}, Days: 3,
	})
	if code != 201 {
		t.Fatalf("create default: %d %v", code, createdDefault)
	}
	if createdDefault["share"].(map[string]any)["open_at"] != "start" {
		t.Fatalf("default open_at = %v, want start", createdDefault["share"].(map[string]any)["open_at"])
	}
	defaultToken := strings.TrimPrefix(createdDefault["public_url"].(string), "https://share.example.test/share/")

	// Create share explicitly configured with open_at="latest".
	code, createdLatest, _ := call(caller, "POST", "/api/v1/agent-shares", shareCreateRequest{
		RequestID: testShareUUID(t), Machine: owner.Machine, Session: owner.SessionID,
		SnapshotID: "snap-page", SnapshotVersion: snap.Version, OpenAt: "latest",
		Selection: devicewire.ShareSelection{Mode: "all"}, Days: 3,
	})
	if code != 201 {
		t.Fatalf("create latest: %d %v", code, createdLatest)
	}
	latestMeta := createdLatest["share"].(map[string]any)
	if latestMeta["open_at"] != "latest" {
		t.Fatalf("latest open_at = %v, want latest", latestMeta["open_at"])
	}
	latestID := latestMeta["share_id"].(string)
	latestToken := strings.TrimPrefix(createdLatest["public_url"].(string), "https://share.example.test/share/")

	anon := devicewire.Caller{Kind: "anonymous"}

	// Older client full/forward read without windowed params still works unchanged and includes open_at.
	code, legacyAll, _ := call(anon, "GET", "/api/public/agent-shares/"+latestToken, nil)
	if code != 200 || legacyAll["open_at"] != "latest" || len(legacyAll["messages"].([]any)) != total {
		t.Fatalf("legacy full read: code=%d open_at=%v count=%d", code, legacyAll["open_at"], len(legacyAll["messages"].([]any)))
	}
	allMsgs := legacyAll["messages"].([]any)
	targetMidID := allMsgs[22].(map[string]any)["message_id"].(string)

	// Initial chat-view load (?from=default&limit=15) honors open_at on each share.
	code, defStart, _ := call(anon, "GET", "/api/public/agent-shares/"+defaultToken+"?from=default&limit=15", nil)
	if code != 200 || defStart["open_at"] != "start" || defStart["has_older"] != false || defStart["has_newer"] != true {
		t.Fatalf("default start page: %d %v", code, defStart)
	}
	startMsgs := defStart["messages"].([]any)
	if len(startMsgs) != 15 || startMsgs[0].(map[string]any)["text"] != "Turn 000" || startMsgs[14].(map[string]any)["text"] != "Turn 014" {
		t.Fatalf("unexpected start page slice: len=%d first=%v last=%v", len(startMsgs), startMsgs[0], startMsgs[len(startMsgs)-1])
	}

	code, defLatest, _ := call(anon, "GET", "/api/public/agent-shares/"+latestToken+"?from=default&limit=15", nil)
	if code != 200 || defLatest["open_at"] != "latest" || defLatest["has_older"] != true || defLatest["has_newer"] != false {
		t.Fatalf("default latest page: %d %v", code, defLatest)
	}
	latestMsgs := defLatest["messages"].([]any)
	if len(latestMsgs) != 15 || latestMsgs[0].(map[string]any)["text"] != "Turn 030" || latestMsgs[14].(map[string]any)["text"] != "Turn 044" {
		t.Fatalf("unexpected latest page slice: len=%d first=%v last=%v", len(latestMsgs), latestMsgs[0], latestMsgs[len(latestMsgs)-1])
	}

	// Scroll up with ?before= cursor returns [15..30) in chronological order.
	beforeCur := defLatest["before_cursor"].(string)
	code, olderPage, _ := call(anon, "GET", "/api/public/agent-shares/"+latestToken+"?before="+url.QueryEscape(beforeCur)+"&limit=15", nil)
	if code != 200 || olderPage["has_older"] != true || olderPage["has_newer"] != true {
		t.Fatalf("before page: %d %v", code, olderPage)
	}
	olderMsgs := olderPage["messages"].([]any)
	if len(olderMsgs) != 15 || olderMsgs[0].(map[string]any)["text"] != "Turn 015" || olderMsgs[14].(map[string]any)["text"] != "Turn 029" {
		t.Fatalf("unexpected older page slice: len=%d first=%v last=%v", len(olderMsgs), olderMsgs[0], olderMsgs[len(olderMsgs)-1])
	}

	// Deep link ?around=<id>&limit=11 returns the page containing Turn 022 with both cursors.
	code, aroundPage, _ := call(anon, "GET", "/api/public/agent-shares/"+latestToken+"?around="+url.QueryEscape(targetMidID)+"&limit=11", nil)
	if code != 200 || aroundPage["has_older"] != true || aroundPage["has_newer"] != true {
		t.Fatalf("around page: %d %v", code, aroundPage)
	}
	aroundMsgs := aroundPage["messages"].([]any)
	if len(aroundMsgs) != 11 {
		t.Fatalf("around len = %d, want 11", len(aroundMsgs))
	}
	foundTarget := false
	for _, item := range aroundMsgs {
		if item.(map[string]any)["message_id"] == targetMidID {
			foundTarget = true
		}
	}
	if !foundTarget {
		t.Fatal("around page did not contain target message")
	}

	// Update open_at via PATCH without preview/widening; bumps revision and retires old cursors (409 share_changed).
	startVal := "start"
	code, patched, _ := call(caller, "PATCH", "/api/v1/agent-shares/"+latestID, sharePatchRequest{Revision: 1, OpenAt: &startVal})
	if code != 200 || patched["share"].(map[string]any)["open_at"] != "start" || patched["share"].(map[string]any)["revision"] != float64(2) {
		t.Fatalf("patch open_at: %d %v", code, patched)
	}
	code, staleResp, _ := call(anon, "GET", "/api/public/agent-shares/"+latestToken+"?before="+url.QueryEscape(beforeCur)+"&limit=15", nil)
	if code != 409 || staleResp["code"] != "share_changed" {
		t.Fatalf("stale cursor after open_at patch = %d %v, want 409 share_changed", code, staleResp)
	}
	code, afterPatchDefault, _ := call(anon, "GET", "/api/public/agent-shares/"+latestToken+"?from=default&limit=15", nil)
	if code != 200 || afterPatchDefault["open_at"] != "start" || afterPatchDefault["messages"].([]any)[0].(map[string]any)["text"] != "Turn 000" {
		t.Fatalf("after patch from=default: %d %v", code, afterPatchDefault)
	}

	// Revoking hides paginated and deep-link queries behind uniform 404.
	code, _, _ = call(caller, "DELETE", "/api/v1/agent-shares/"+latestID, map[string]any{"expected_revision": 2})
	if code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	for _, q := range []string{"", "?from=default&limit=15", "?from=latest&limit=15", "?around=" + url.QueryEscape(targetMidID) + "&limit=11", "?meta=1"} {
		code, _, _ = call(anon, "GET", "/api/public/agent-shares/"+latestToken+q, nil)
		if code != 404 {
			t.Fatalf("revoked public read %q = %d, want 404", q, code)
		}
	}

	// Expired share also returns uniform 404 for paginated and deep-link queries.
	defaultID := createdDefault["share"].(map[string]any)["share_id"].(string)
	if err := store.ShareTransaction(ctx, func(tx *db.ShareTx) error {
		row, s, err := loadSealed(tx, defaultID)
		if err != nil {
			return err
		}
		s.Meta.Expires = time.Now().UTC().Add(-time.Minute)
		return saveSealed(tx, row, s)
	}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", "?from=default&limit=15", "?from=start&limit=15", "?around=" + url.QueryEscape(targetMidID) + "&limit=11", "?meta=1"} {
		code, _, _ = call(anon, "GET", "/api/public/agent-shares/"+defaultToken+q, nil)
		if code != 404 {
			t.Fatalf("expired public read %q = %d, want 404", q, code)
		}
	}
}
