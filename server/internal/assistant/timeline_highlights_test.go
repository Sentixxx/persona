package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTimelineHighlightsSettingsLifecycle(t *testing.T) {
	s, f, _ := briefService(t, "Track timeline highlights")

	put := func(manager, role, body string, status int) string {
		t.Helper()
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", manager, role, body)
		if w.Code != status {
			t.Fatalf("PUT %s (manager=%q role=%q): got %d, want %d: %s", body, manager, role, w.Code, status, w.Body.String())
		}
		return w.Body.String()
	}

	// Default is false.
	w, state := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || state.TimelineHighlights {
		t.Fatalf("GET default: code=%d timeline_highlights=%t", w.Code, state.TimelineHighlights)
	}

	// Cross-manager and read-only role are rejected with 403; missing manager target returns 400.
	put("another", "full", `{"timeline_highlights":true}`, http.StatusForbidden)
	put("", "full", `{"timeline_highlights":true}`, http.StatusBadRequest)
	put(s.managerIdentity(), "read", `{"timeline_highlights":true}`, http.StatusForbidden)

	// Enable with matching optimistic lock.
	f.events = nil
	put(s.managerIdentity(), "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`, http.StatusOK)
	w, state = permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || !state.TimelineHighlights {
		t.Fatalf("GET after enable: code=%d timeline_highlights=%t", w.Code, state.TimelineHighlights)
	}
	if !slices.Contains(f.events, string(assistantwire.SettingsChangedEventType)) {
		t.Fatalf("expected %s broadcast on timeline_highlights toggle, got %+v", assistantwire.SettingsChangedEventType, f.events)
	}

	// Stale expected_timeline_highlights returns 409 configuration_conflict without changing state.
	conflictBody := put(s.managerIdentity(), "full", `{"timeline_highlights":false,"expected_timeline_highlights":false}`, http.StatusConflict)
	var errResp struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(conflictBody), &errResp); err != nil || errResp.Code != "configuration_conflict" {
		t.Fatalf("unexpected conflict response: %s", conflictBody)
	}

	// Lossless rollback to false with matching optimistic lock.
	put(s.managerIdentity(), "full", `{"timeline_highlights":false,"expected_timeline_highlights":true}`, http.StatusOK)
	w, state = permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", s.managerIdentity(), "full", "")
	if w.Code != http.StatusOK || state.TimelineHighlights {
		t.Fatalf("GET after rollback: code=%d timeline_highlights=%t", w.Code, state.TimelineHighlights)
	}
}

func TestTimelineHighlightsPersistsForSelectedManager(t *testing.T) {
	st := &memStore{}
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, st)
	s.id = "example-manager"

	w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", s.id, "full", `{"timeline_highlights":true,"expected_timeline_highlights":false}`)
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}

	reloaded := newServiceOn(t, f, st)
	reloaded.id = s.id
	w, view := permissionSettingsRequest(t, reloaded, "GET", "/api/v1/assistant", s.id, "full", "")
	if w.Code != http.StatusOK || view.Manager != s.id || !view.TimelineHighlights {
		t.Fatalf("lost manager preference on reload: code=%d manager=%q timeline_highlights=%t", w.Code, view.Manager, view.TimelineHighlights)
	}
}

type highlightRichStore struct {
	*memHistoryStore
	interactions []db.InteractionRecord
	feed         []db.FeedRow
	plans        []db.TaskPlanRow
}

func (m *highlightRichStore) Interactions(_ context.Context, machine, session string, _ int) ([]db.InteractionRecord, error) {
	var out []db.InteractionRecord
	for _, r := range m.interactions {
		if r.Interaction.MachineID == machine && r.Interaction.SessionID == session {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *highlightRichStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	var out []db.FeedRow
	for _, r := range m.feed {
		if r.Conversation == conversation {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *highlightRichStore) TaskPlans(_ context.Context, conversation string) ([]db.TaskPlanRow, error) {
	var out []db.TaskPlanRow
	for _, p := range m.plans {
		if p.Conversation == conversation {
			out = append(out, p)
		}
	}
	return out, nil
}

func TestTimelineHighlightsBusOverlayDurableAndOldNodeCompat(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)

	rich := &highlightRichStore{memHistoryStore: newMemHistoryStore()}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	s := newServiceOn(t, f, rich)

	// Populate durable conversation items across 4 turns:
	// Turn 1 (t0): ordinary user question whose ASSISTANT reply a1#0 is starred.
	// Turn 2 (t0+10m): user question with a resolved historical interaction and a feed report.
	// Turn 3 (t0+20m): user question with a remembered (Always-allow) interaction (must NOT mark decision)
	//                  and a withdrawn interaction (must NOT mark decision), plus an open TaskPlan (must mark needs_you).
	// Turn 4 (t0+30m): visible supervision round with active pending ask_user card (tool_use_id=call_sup_live).
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "Summarize Q4 metrics"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Revenue grew 22%.", SourceFingerprint: "0123456789abcdef0123456789abcdef"},
		{ID: "u2#0", Seq: 3, TS: t0.Add(10 * time.Minute), Role: "user", Kind: proto.KindText, Text: "Prepare release notes"},
		{ID: "a2#0", Seq: 4, TS: t0.Add(11 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Release notes drafted."},
		{ID: "u3#0", Seq: 5, TS: t0.Add(20 * time.Minute), Role: "user", Kind: proto.KindText, Text: "Plan migration"},
		{ID: "line4#0", Seq: 6, TS: t0.Add(21 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Migration plan ready.", SourceFingerprint: "deadbeefdeadbeefdeadbeefdeadbeef"},
		{ID: "sup#0", Seq: 7, TS: t0.Add(30 * time.Minute), Role: "user", Kind: proto.KindText, Source: &proto.MessageSource{Kind: proto.SourceSupervision, Title: "Deploy check"}, Text: "Verify deploy"},
		{ID: "t_sup#0", Seq: 8, TS: t0.Add(31 * time.Minute), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_sup_live", ToolName: "mcp__persona__ask_user"},
	}
	if err := rich.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 8, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}

	// Starred assistant reply a1#0 on turn 1.
	if err := rich.PutSetting(ctx, saved.StarredKey, map[string]any{
		"revision": 1,
		"stars": []saved.Star{
			{
				ID: "sm1",
				StarInput: saved.StarInput{
					StarSource: saved.StarSource{Machine: "server", Session: "main-chat", Item: "a1#0", Conversation: "assistant"},
					Role:       "assistant",
					Text:       "Revenue grew 22%.",
				},
			},
			// Positional ID without fingerprint or with mismatched fingerprint must be skipped.
			{
				ID: "sm_bad",
				StarInput: saved.StarInput{
					StarSource: saved.StarSource{Machine: "server", Session: "main-chat", Item: "line4#0", Conversation: "assistant"},
					Role:       "assistant",
					Text:       "Stale positional",
				},
			},
			{
				ID: "sm_mismatch",
				StarInput: saved.StarInput{
					StarSource: saved.StarSource{Machine: "server", Session: "main-chat", Item: "line4#0", Conversation: "assistant", SourceFingerprint: "00000000000000000000000000000000"},
					Role:       "assistant",
					Text:       "Mismatched positional",
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Historical interactions: resolved on turn 2; remembered + withdrawn on turn 3.
	rich.interactions = []db.InteractionRecord{
		{
			Interaction: proto.Interaction{ID: "ix_hist_ok", MachineID: "server", SessionID: "main-chat", Kind: proto.IxQuestion, CreatedAt: t0.Add(10*time.Minute + 30*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Answers: map[string]string{"Confirm": "Yes"}},
		},
		{
			Interaction: proto.Interaction{ID: "ix_hist_remembered", MachineID: "server", SessionID: "main-chat", Kind: proto.IxPermission, CreatedAt: t0.Add(20*time.Minute + 15*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Remembered: true},
		},
		{
			Interaction: proto.Interaction{ID: "ix_hist_withdrawn", MachineID: "server", SessionID: "main-chat", Kind: proto.IxQuestion, CreatedAt: t0.Add(20*time.Minute + 30*time.Second)},
			Status:      "resolved",
			Resolution:  &proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn},
		},
	}

	// Assistant feed report on turn 2.
	rich.feed = []db.FeedRow{
		{ID: "fd1", Conversation: "main-chat", At: t0.Add(11*time.Minute + 10*time.Second), Kind: "report"},
	}

	// Open TaskPlan on turn 3.
	rich.plans = []db.TaskPlanRow{
		{ID: "plan1", Conversation: "main-chat", State: "open", CreatedAt: t0.Add(20*time.Minute + 45*time.Second)},
	}

	// Live pending interaction on turn 4 (supervision ask_user) + a folded child card that must be ignored!
	s.fleet.mu.Lock()
	if s.fleet.interactions == nil {
		s.fleet.interactions = map[string]*pending{}
	}
	s.fleet.interactions["ix_live_sup"] = &pending{ix: proto.Interaction{
		ID: "ix_live_sup", MachineID: "server", SessionID: "main-chat", Kind: proto.IxQuestion,
		ToolName: "ask_user", ToolUseID: "call_sup_live", CreatedAt: t0.Add(31 * time.Minute),
	}}
	s.fleet.interactions["ix_folded_child"] = &pending{ix: proto.Interaction{
		ID: "ix_folded_child", MachineID: "server", SessionID: "child-sub", Kind: proto.IxPermission,
		FoldedUnder: "main-chat", CreatedAt: t0.Add(time.Minute),
	}}
	s.fleet.mu.Unlock()

	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s

	// A. Request WITHOUT highlights=true: plain index, no marks, no non-user supervision turn.
	plainReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"main-chat","user_inputs":true,"meta_only":true}`),
	})
	plainOut, err := b.request(ctx, devicewire.MethodReadCall, plainReq)
	if err != nil {
		t.Fatalf("plain bus request failed: %v", err)
	}
	var plainIdx proto.UserInputIndex
	plainRaw, _ := json.Marshal(plainOut)
	if err := json.Unmarshal(plainRaw, &plainIdx); err != nil {
		t.Fatal(err)
	}
	wantPlain := []proto.UserInputPosition{{ID: "u1#0", Seq: 1}, {ID: "u2#0", Seq: 3}, {ID: "u3#0", Seq: 5}}
	if plainIdx.Total != 3 || !slices.EqualFunc(plainIdx.Inputs, wantPlain, proto.UserInputPosition.Equal) {
		t.Fatalf("plain index mismatch: got %+v, want %+v", plainIdx.Inputs, wantPlain)
	}

	// B. Request WITH highlights=true: durable DB + full manager overlay.
	hiReq, _ := json.Marshal(devicewire.NodeCall{
		MachineID: "server", Method: DeviceSessionItems,
		Params: json.RawMessage(`{"session_id":"main-chat","user_inputs":true,"meta_only":true,"highlights":true}`),
	})
	hiOut, err := b.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("highlights bus request failed: %v", err)
	}
	var hiIdx proto.UserInputIndex
	hiRaw, _ := json.Marshal(hiOut)
	if err := json.Unmarshal(hiRaw, &hiIdx); err != nil {
		t.Fatal(err)
	}
	wantHi := []proto.UserInputPosition{
		{ID: "u1#0", Seq: 1, Marks: []string{proto.MarkStarred}},
		{ID: "u2#0", Seq: 3, Marks: []string{proto.MarkDecision, proto.MarkDelivered}},
		{ID: "u3#0", Seq: 5, Marks: []string{proto.MarkNeedsYou}},
		{ID: "sup#0", Seq: 7, Marks: []string{proto.MarkNeedsYou}, Origin: proto.OriginSupervision},
	}
	if hiIdx.Total != 4 || !slices.EqualFunc(hiIdx.Inputs, wantHi, proto.UserInputPosition.Equal) {
		gotJSON, _ := json.Marshal(hiIdx.Inputs)
		wantJSON, _ := json.Marshal(wantHi)
		t.Fatalf("highlights index mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}

	// C. Older-node compatibility: bypass DB (stale revision) and simulate an older node that ignores highlights
	// and returns bare {id, seq}. Manager overlay still attaches starred, needs_you, decision, and delivered!
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 101})
	oldNodeSeenParams := map[string]any{}
	oldNodeDevs := &timelineOldNodeDevices{
		reply: proto.UserInputIndex{
			History: "h1",
			Total:   3,
			Inputs:  []proto.UserInputPosition{{ID: "u1#0", Seq: 1}, {ID: "u2#0", Seq: 3}, {ID: "u3#0", Seq: 5}},
		},
		onCall: func(raw json.RawMessage) {
			_ = json.Unmarshal(raw, &oldNodeSeenParams)
		},
	}
	bOld := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: oldNodeDevs})
	bOld.helloOnce.Do(func() { close(bOld.helloed) })
	bOld.svc = s

	// Add a pending_review todo on turn 2 too!
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos["todo_pr"] = &Todo{
		ID: "todo_pr", Title: "Review patch", Origin: "main-chat",
		Supervision: &Supervision{State: reviewPending, UpdatedAt: t0.Add(11 * time.Minute)},
	}
	s.todos.mu.Unlock()

	oldOut, err := bOld.request(ctx, devicewire.MethodReadCall, hiReq)
	if err != nil {
		t.Fatalf("old-node highlights bus request failed: %v", err)
	}
	if oldNodeSeenParams["highlights"] != true {
		t.Fatalf("expected highlights=true forwarded to node, got %+v", oldNodeSeenParams)
	}
	var oldIdx proto.UserInputIndex
	oldRaw, _ := json.Marshal(oldOut)
	if err := json.Unmarshal(oldRaw, &oldIdx); err != nil {
		t.Fatal(err)
	}
	wantOld := []proto.UserInputPosition{
		{ID: "u1#0", Seq: 1, Marks: []string{proto.MarkStarred}},
		{ID: "u2#0", Seq: 3, Marks: []string{proto.MarkNeedsYou, proto.MarkDecision, proto.MarkDelivered}},
		{ID: "u3#0", Seq: 5, Marks: []string{proto.MarkNeedsYou}},
	}
	if !reflect.DeepEqual(oldIdx.Inputs, wantOld) {
		gotJSON, _ := json.Marshal(oldIdx.Inputs)
		wantJSON, _ := json.Marshal(wantOld)
		t.Fatalf("old-node overlaid index mismatch:\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}
}

type timelineOldNodeDevices struct {
	fakeDevices
	reply  proto.UserInputIndex
	onCall func(json.RawMessage)
}

func (d *timelineOldNodeDevices) Request(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
	if method == devicewire.MethodCall || method == devicewire.MethodReadCall {
		var p devicewire.NodeCall
		_ = json.Unmarshal(params, &p)
		if d.onCall != nil {
			d.onCall(p.Params)
		}
		raw, err := json.Marshal(d.reply)
		return json.RawMessage(raw), true, err
	}
	return nil, false, nil
}
