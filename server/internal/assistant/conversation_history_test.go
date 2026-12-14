package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type historyPageStore struct {
	conversationHistoryStore
	rows []conversationlog.Item
}

func (store historyPageStore) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]conversationlog.Item, error) {
	return store.rows, nil
}

func TestHistoryPagePartialTracksCoverage(t *testing.T) {
	end := 2
	for _, payload := range []struct {
		name       string
		text       string
		incomplete bool
		fullSize   int
	}{
		{name: "complete", text: "tool output"},
		{name: "truncated", text: "bounded preview", incomplete: true, fullSize: 100000},
		{name: "external output", text: "The tool's output was truncated. You can find the full output at /tmp/steps/1/output.txt", incomplete: true},
	} {
		for _, coverage := range []struct {
			name    string
			from    int
			tail    *int
			partial bool
		}{
			{name: "complete coverage", tail: &end},
			{name: "missing coverage", from: 1, tail: &end, partial: true},
			{name: "unknown tail", partial: true},
		} {
			t.Run(payload.name+"/"+coverage.name, func(t *testing.T) {
				var span conversationlog.Range
				span.From, span.Through = coverage.from, end
				history := &db.ConversationHistory{MachineID: "m1", SessionID: "s1", History: "h1", TailSeq: coverage.tail,
					Coverage: []conversationlog.Range{span}}
				row, err := conversationlog.Bound(proto.Item{ID: "tool-1", Seq: end, Kind: proto.KindToolResult, Text: payload.text, FullSize: payload.fullSize})
				if err != nil {
					t.Fatal(err)
				}
				store := historyPageStore{rows: []conversationlog.Item{row}}
				raw, ok := new(Service).historyPage(t.Context(), store, history, historyParams{LazyImages: true}, true, true)
				var page historyPage
				if !ok || json.Unmarshal(raw, &page) != nil || page.Partial != coverage.partial || page.Fallback || len(page.Items) != 1 {
					t.Fatalf("page partial should reflect coverage only: %s", raw)
				}
				item := page.Items[0]
				if payload.incomplete {
					if item.Stored == nil || item.Stored.Complete || item.Stored.SourceBytes != row.SourceBytes ||
						item.Stored.MachineID != "m1" || item.Stored.SessionID != "s1" || item.Stored.History != "h1" || item.Stored.ItemID != "tool-1" || item.FullSize < len(payload.text) {
						t.Fatalf("missing per-item truncation metadata: %+v", item)
					}
				} else if item.Stored != nil {
					t.Fatalf("complete item has a stored reference: %+v", item)
				}
			})
		}
	}
}

// historyRuntime is a fake normalized runtime. No CLI or model process is started.
type historyRuntime struct {
	mu      sync.Mutex
	items   []proto.Item
	history string
	offline bool
	reads   int
	after   []int
	// sdkEnd answers a cursor past the end as the runtime SDK's page() does: from_seq is the cursor, to_seq the end.
	sdkEnd bool
}

func (rt *historyRuntime) page(_ string, raw json.RawMessage) (any, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.reads++
	if rt.offline {
		return nil, errors.New("fake runtime is offline")
	}
	var p historyParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Strict {
		return map[string]any{"items": rt.items, "strict_read": true}, nil
	}
	from, end := 0, 0
	if p.After != nil {
		from = *p.After
		rt.after = append(rt.after, from)
	}
	for _, it := range rt.items {
		end = max(end, it.Seq)
	}
	if !rt.sdkEnd {
		end = max(end, from)
	}
	items := []proto.Item{}
	for _, it := range rt.items {
		if it.Seq <= from || (p.Before != nil && *p.Before > 0 && it.Seq >= *p.Before) {
			continue
		}
		items = append(items, it)
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 500
	}
	if p.Turns > 0 {
		limit = p.Turns * 2
	}
	more, hasMore := false, false
	if len(items) > limit {
		if p.After != nil {
			items = items[:limit]
			end = items[len(items)-1].Seq
			more = true
		} else {
			items = items[len(items)-limit:]
			from = items[0].Seq - 1
			hasMore = true
		}
	}
	if p.Before != nil && *p.Before > 0 {
		end = *p.Before - 1
	}
	return map[string]any{"items": items, "history": rt.history, "from_seq": from, "to_seq": end,
		"has_more": hasMore, "more_after": more}, nil
}

func historyFixture(t *testing.T, logs ...func(string, ...any)) (*Service, *fakeHub, *db.DB, *historyRuntime) {
	t.Helper()
	logf := testLogf(t)
	if len(logs) > 0 {
		logf = logs[0]
	}
	return historyFixtureWithHub(t, logf, nil)
}

func historyFixtureWithHub(t *testing.T, logf func(string, ...any), wrapHub func(Hub) Hub) (*Service, *fakeHub, *db.DB, *historyRuntime) {
	t.Helper()
	database := todoTestDB(t)
	f := newFakeHub().withMachine()
	var hub Hub = f
	if wrapHub != nil {
		hub = wrapHub(f)
	}
	s := withSettings(t, f, New(Options{Hub: hub, Store: func() Store { return database }, Logf: logf}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat"; cfg.Leaders = []string{"lead-chat"} })
	f.mu.Lock()
	for _, id := range []string{"main-chat", "lead-chat", "side-chat", "coding-agent"} {
		f.known[id] = true
	}
	f.mu.Unlock()
	f.setSessions("server",
		proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100},
		proto.Session{SessionID: "lead-chat", Assistant: true, Rev: 100},
		proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: 100},
		proto.Session{SessionID: "coding-agent", PaneID: "pane-1", Rev: 100})
	rt := &historyRuntime{history: "h1", items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question one"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer one"},
		{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "same words"},
		{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "answer two"},
		{ID: "u3", Seq: 5, Role: "user", Kind: proto.KindText, Text: "same words"},
		{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "answer three"},
	}}
	f.answerNode(DeviceSessionItems, rt.page)
	f.answerNode("session.item", func(_ string, raw json.RawMessage) (any, error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if rt.offline {
			return nil, errors.New("fake runtime is offline")
		}
		var p historyParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		for _, it := range rt.items {
			if it.ID == p.ItemID {
				it.FullSize = 0
				return it, nil
			}
		}
		return nil, errors.New("fake source item not found")
	})
	f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if rt.offline {
			return nil, errors.New("fake runtime is offline")
		}
		return map[string]any{"summary": "source engine compaction"}, nil
	})
	return s, f, database, rt
}

func readHistory(t *testing.T, s *Service, sid string, params map[string]any) historyPage {
	t.Helper()
	params["session_id"] = sid
	var page historyPage
	if err := s.call(t.Context(), "server", DeviceSessionItems, params, &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func TestDurableHistoryDefaultOnAssistantScopeAndOfflineRestart(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	if s.historyDB(t.Context()) == nil {
		t.Fatal("missing setting must enable database-first history")
	}
	s.historySweep(t.Context(), database) // no UI watch or subscription
	stats, err := database.ConversationHistoryStats(t.Context())
	if err != nil || stats.Conversations != 3 || stats.Items != 18 {
		t.Fatalf("assistant scope %+v %v", stats, err)
	}
	if h, err := database.ConversationHistory(t.Context(), "server", "coding-agent"); err != nil || h != nil {
		t.Fatalf("coding Agent enrolled: %+v %v", h, err)
	}
	rt.mu.Lock()
	rt.offline = true
	reads := rt.reads
	rt.mu.Unlock()
	for _, sid := range []string{"main-chat", "lead-chat", "side-chat"} {
		p := readHistory(t, s, sid, map[string]any{"turns": 2, "lazy_images": true})
		if len(p.Items) != 4 || p.Items[0].ID != "u2" || p.Items[2].ID != "u3" {
			t.Fatalf("recent rounds/dedup: %+v", p)
		}
		var h mainHandoff
		if err := s.call(t.Context(), "server", DeviceAssistantHandoff, map[string]any{"session_id": sid}, &h); err != nil || h.Summary != "source engine compaction" || len(h.Recent) != 6 {
			t.Fatalf("offline handoff %+v %v", h, err)
		}
	}
	rt.mu.Lock()
	after := rt.reads
	rt.mu.Unlock()
	if after != reads {
		t.Fatalf("covered history queried offline runtime: %d -> %d", reads, after)
	}
	restarted := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return database }, Logf: testLogf(t)}))
	p := readHistory(t, restarted, "main-chat", map[string]any{"limit": 100, "lazy_images": true})
	if len(p.Items) != 6 || p.HasMore == nil || *p.HasMore || p.Partial {
		t.Fatalf("restart history %+v", p)
	}
}

func TestInlineViewSourceReadBypassesDurableHistory(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	ctx := t.Context()
	const sid = "side-chat"
	if err := s.historySync(ctx, database, "server", proto.Session{SessionID: sid, Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	// Native export can replace a provisional item ID without changing the session revision.
	rt.mu.Lock()
	rt.items[len(rt.items)-1].ID = "exported#0"
	rt.mu.Unlock()
	params := map[string]any{"session_id": sid, "turns": 1, "lazy_images": true}
	for _, tt := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{name: "normal read", ctx: ctx, want: "a3"},
		{name: "inline view source read", ctx: context.WithValue(ctx, inlineViewSourceKey{}, true), want: "exported#0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var page historyPage
			if err := s.call(tt.ctx, "server", DeviceSessionItems, params, &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != 2 || page.Items[1].ID != tt.want {
				t.Fatalf("read returned %+v, want last item %q", page.Items, tt.want)
			}
		})
	}
}

func TestDurableHistoryIncrementalGenerationAndRollback(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	c := proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.items = append(rt.items, proto.Item{ID: "a4", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "new words"})
	rt.mu.Unlock()
	c.Rev = 200
	f.setSessions("server", c)
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	cursor := append([]int(nil), rt.after...)
	rt.mu.Unlock()
	if fmt.Sprint(cursor) != "[0 6 6]" {
		t.Fatalf("not incremental: %v", cursor)
	}
	if p := readHistory(t, s, "main-chat", map[string]any{"after_seq": 6, "lazy_images": true}); len(p.Items) != 1 || p.Items[0].ID != "a4" {
		t.Fatalf("catch-up %+v", p)
	}
	if r := request(s, "PUT", "/api/v1/assistant/history", `{"enabled":false}`); r.Code != 200 {
		t.Fatalf("rollback %d %s", r.Code, r.Body.String())
	}
	if s.historyDB(t.Context()) != nil {
		t.Fatal("rollback did not disable reads/sync")
	}
	rt.mu.Lock()
	rt.history = "h2"
	rt.items = []proto.Item{{ID: "replacement", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "rewound"}}
	rt.mu.Unlock()
	if p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true}); len(p.Items) != 1 || p.Items[0].ID != "replacement" {
		t.Fatalf("rollback runtime path %+v", p)
	}
	if r := request(s, "PUT", "/api/v1/assistant/history", `{"enabled":true}`); r.Code != 200 {
		t.Fatal(r.Code)
	}
	c.Rev = 50
	f.setSessions("server", c)
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h.History != "h2" {
		t.Fatalf("re-enable generation %+v %v", h, err)
	}
	rt.mu.Lock()
	rt.offline = true
	rt.mu.Unlock()
	if p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true}); len(p.Items) != 1 || p.Items[0].ID != "replacement" {
		t.Fatalf("stale generation mixed %+v", p)
	}
}

func TestDurableHistoryLegacyTailCoverageAndIncompleteReferences(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.items[5].Text = strings.Repeat("x", 100000)
	rt.items[5].FullSize = 100000
	rt.mu.Unlock()
	p := readHistory(t, s, "side-chat", map[string]any{"turns": 1, "lazy_images": true})
	if len(p.Items) != 2 {
		t.Fatalf("legacy source %+v", p)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "side-chat")
	if err != nil || h == nil || conversationlog.Covers(h.Coverage, 0, 6) {
		t.Fatalf("partial tail misrepresented %+v %v", h, err)
	}
	rt.mu.Lock()
	rt.offline = true
	rt.mu.Unlock()
	p = readHistory(t, s, "side-chat", map[string]any{"turns": 1, "lazy_images": true})
	if !p.Partial || p.HasMore == nil || !*p.HasMore || len(p.Items) != 2 || p.Items[1].Stored == nil || p.Items[1].Stored.Complete {
		t.Fatalf("missing incomplete/coverage metadata %+v", p)
	}
	for _, method := range []string{"session.item", DeviceSessionItems} {
		params := map[string]any{"session_id": "side-chat", "item_id": "a3", "strict_read": true}
		if err := s.call(t.Context(), "server", method, params, &map[string]any{}); err == nil {
			t.Fatalf("strict source read %s fabricated complete content", method)
		}
	}
	if err := s.call(t.Context(), "server", DeviceSessionItems, map[string]any{"session_id": "side-chat", "before_seq": 5, "lazy_images": true}, &historyPage{}); err == nil {
		t.Fatal("uncovered older page must not claim empty complete history")
	}
}

type failedHistoryStore struct{ *db.DB }

func (failedHistoryStore) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return nil, errors.New("fake database failure")
}

func TestDurableHistoryDatabaseFailureFallsBackToRuntime(t *testing.T) {
	_, f, database, rt := historyFixture(t)
	st := failedHistoryStore{database}
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true})
	if len(p.Items) != 6 {
		t.Fatalf("runtime fallback %+v", p)
	}
	rt.mu.Lock()
	reads := rt.reads
	rt.mu.Unlock()
	if reads == 0 {
		t.Fatal("database failure did not use runtime")
	}
}

func TestDurableHistoryHubNodeCallReadsDatabase(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	if err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.offline = true
	rt.mu.Unlock()
	b := NewBusHub(BusOptions{Hub: "http://127.0.0.1:1", Token: "test-only", Devices: &fakeDevices{}})
	b.helloOnce.Do(func() { close(b.helloed) })
	b.svc = s
	p, _ := json.Marshal(devicewire.NodeCall{MachineID: "server", Method: DeviceSessionItems, Params: json.RawMessage(`{"session_id":"main-chat","lazy_images":true}`)})
	out, err := b.request(t.Context(), devicewire.MethodCall, p)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var page historyPage
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 6 {
		t.Fatalf("hub relay did not use durable history: %s %v", raw, err)
	}
}

type gatedHistoryStore struct {
	*db.DB
	entered, release chan struct{}
}

func (st gatedHistoryStore) ConversationItems(ctx context.Context, machine, sid, history string, after, through, limit int, newest bool) ([]conversationlog.Item, error) {
	rows, err := st.DB.ConversationItems(ctx, machine, sid, history, after, through, limit, newest)
	close(st.entered)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-st.release:
	}
	return rows, err
}

func TestDurableHistoryDeletionDuringCachedReadDropsContent(t *testing.T) {
	s, f, database, _ := historyFixture(t)
	if err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "side-chat", Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	st := gatedHistoryStore{database, make(chan struct{}), make(chan struct{})}
	reader := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	type result struct {
		raw json.RawMessage
		err error
	}
	done := make(chan result, 1)
	go func() {
		raw, _, err := reader.historyCall(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"side-chat","lazy_images":true}`))
		done <- result{raw, err}
	}()
	select {
	case <-st.entered:
	case early := <-done:
		t.Fatalf("read ended before gate: %v", early.err)
	case <-time.After(5 * time.Second):
		t.Fatal("cached read did not reach gate")
	}
	if err := database.PutConversationDeletion(t.Context(), "server", "side-chat", json.RawMessage(`{"session_id":"side-chat"}`)); err != nil {
		t.Fatal(err)
	}
	close(st.release)
	got := <-done
	if got.err == nil || len(got.raw) != 0 {
		t.Fatalf("deleted content escaped cached read: %s %v", got.raw, got.err)
	}
}

func TestDurableHistoryUsesNormalizedContractAcrossEngines(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	for _, engine := range []string{"claude", "codex", "pi", "omp", "dsh", "agy", "cursor", "traex", "opencode", "grok"} {
		c := proto.Session{SessionID: "engine-" + engine, Agent: engine, Assistant: true, Rev: 100}
		if err := s.historySync(t.Context(), database, "server", c); err != nil {
			t.Fatalf("%s: %v", engine, err)
		}
		h, err := database.ConversationHistory(t.Context(), "server", c.SessionID)
		if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 6 {
			t.Fatalf("%s normalized coverage %+v %v", engine, h, err)
		}
	}
	rt.mu.Lock()
	reads := rt.reads
	rt.mu.Unlock()
	if reads != 20 {
		t.Fatalf("fake runtime page reads %d, want ingestion plus summary-generation verification per engine", reads)
	}
}

func TestDurableHistorySameRevisionRewriteAndLateNotification(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	c := proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.history = "h2"
	rt.items = []proto.Item{{ID: "replaced", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "rewritten"}}
	rt.mu.Unlock()
	f.setSessions("server", c)
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"main-chat","history":"h2","items":[]}`))
	if p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true}); len(p.Items) != 1 || p.Items[0].ID != "replaced" {
		t.Fatalf("same-revision stale cache %+v", p)
	}
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"main-chat","history":"h1","items":[{"id":"old-event","seq":8}]}`))
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h.History != "h2" {
		t.Fatalf("late notification resurrected old generation %+v %v", h, err)
	}
	rows, err := database.ConversationItems(t.Context(), "server", "main-chat", "h2", 0, 100, 100, false)
	if err != nil || len(rows) != 1 || rows[0].Item.ID != "replaced" {
		t.Fatalf("late event was stored %+v %v", rows, err)
	}
}

// A source answers a cursor past its end (one from an earlier numbering of it) with that end, as the runtime SDK
// does. The durable history keeps the source's end: stored at the reader's cursor, the tail claimed lines the
// source never had.
func TestDurableHistoryKeepsTheSourceEndForACursorPastIt(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.sdkEnd = true
	rt.mu.Unlock()
	if p := readHistory(t, s, "main-chat", map[string]any{"after_seq": 0, "lazy_images": true}); len(p.Items) != 6 {
		t.Fatalf("first read %+v", p)
	}
	if p := readHistory(t, s, "main-chat", map[string]any{"after_seq": 9, "lazy_images": true}); len(p.Items) != 0 || intValue(p.ToSeq) != 6 {
		t.Fatalf("read past the end %+v", p)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h == nil || h.TailSeq == nil || *h.TailSeq != 6 || fmt.Sprint(h.Coverage) != "[{0 6}]" {
		t.Fatalf("stored end %+v %v", h, err)
	}
}

func TestDurableHistoryDoesNotHydrateFromAnotherGeneration(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.items[5].Text = "preview"
	rt.items[5].FullSize = 100
	rt.mu.Unlock()
	f.answerNode("session.item", func(_ string, _ json.RawMessage) (any, error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		rt.history = "h2"
		rt.items = []proto.Item{{ID: "replacement", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "current generation"}}
		return proto.Item{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "wrong generation hydration"}, nil
	})
	c := proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}
	if err := s.historySync(t.Context(), database, "server", c); !errors.Is(err, db.ErrConversationHistoryChanged) {
		t.Fatalf("mixed-generation hydration accepted: %v", err)
	}
	if h, err := database.ConversationHistory(t.Context(), "server", c.SessionID); err != nil || h != nil {
		t.Fatalf("invalid hydrated page was committed %+v %v", h, err)
	}
	if err := s.historySync(t.Context(), database, "server", c); err != nil {
		t.Fatal(err)
	}
	rows, err := database.ConversationItems(t.Context(), "server", c.SessionID, "h2", 0, 100, 100, false)
	if err != nil || len(rows) != 1 || rows[0].Item.ID != "replacement" {
		t.Fatalf("retry mixed source generations %+v %v", rows, err)
	}
}

func TestDurableHistoryBacksOffUnsupportedSourcesUntilNewActivity(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.history = ""
	rt.mu.Unlock()
	s.historySweep(t.Context(), database)
	rt.mu.Lock()
	first := rt.reads
	rt.mu.Unlock()
	s.historySweep(t.Context(), database)
	rt.mu.Lock()
	second := rt.reads
	rt.history = "h1"
	rt.mu.Unlock()
	if first != 3 || second != first {
		t.Fatalf("legacy source polled repeatedly: %d -> %d", first, second)
	}
	s.NodeEvent("server", "sessions.revs", json.RawMessage(`{"revs":{"main-chat":100}}`))
	s.historySweep(t.Context(), database)
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h == nil || h.History != "h1" {
		t.Fatalf("new activity did not release source backoff %+v %v", h, err)
	}
}

type contendedLogicalHistoryStore struct {
	*logicalHistoryMemStore
	revisionErr  error
	observations int
}

func (st *contendedLogicalHistoryStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	st.observations++
	return st.revisionErr
}

func TestDurableHistoryObservationLockContentionDoesNotBackOff(t *testing.T) {
	active := placeholderSegment("main-segment", 0, "server", "main-chat", "", "active")
	active.SourceHistory = "h1"
	st := &contendedLogicalHistoryStore{
		logicalHistoryMemStore: newLogicalHistoryMemStore(db.LogicalConversation{
			MachineID: "server", SessionID: "main-chat", Epoch: 1, History: "h1",
			Segments: []conversationlog.Segment{active},
		}),
		revisionErr: db.ErrConversationSwitchBusy,
	}
	logs := 0
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: func(format string, _ ...any) {
		if format == "assistant: synchronize durable conversation: %v" {
			logs++
		}
	}}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat" })
	f.known["main-chat"] = true
	rt := &historyRuntime{history: "h1", items: []proto.Item{{ID: "a1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "answer"}}}
	f.answerNode(DeviceSessionItems, rt.page)
	f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"summary": "summary"}, nil
	})
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s.history.mu.Lock()
	s.history.now = func() time.Time { return now }
	s.history.mu.Unlock()

	s.historySweep(t.Context(), st)
	if st.observations != 1 {
		t.Fatalf("fixture did not reach revision observation: %d calls", st.observations)
	}
	if logs != 0 {
		t.Fatalf("transient observation lock contention logged %d synchronization errors", logs)
	}
	key := searchKey{"server", "main-chat"}
	s.history.mu.Lock()
	_, backedOff := s.history.retry[key]
	s.history.mu.Unlock()
	if backedOff {
		t.Fatal("transient observation lock contention installed a retry backoff")
	}

	// Once contention clears, the ordinary next sweep retries the observation.
	st.revisionErr = nil
	s.historySweep(t.Context(), st)
	if st.observations != 2 {
		t.Fatalf("contention suppressed the next normal observation: %d calls", st.observations)
	}
}

func TestDurableHistoryMissingGenerationKeepsLegacyRuntimeFallback(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.history = ""
	rt.mu.Unlock()
	if page := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true}); len(page.Items) != 6 {
		t.Fatalf("legacy runtime fallback %+v", page)
	}
	if h, err := database.ConversationHistory(t.Context(), "server", "main-chat"); err != nil || h != nil {
		t.Fatalf("invented coverage without source identity %+v %v", h, err)
	}
}

func TestDurableHistorySummaryReadCannotCrossARewrite(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		rt.history = "h2"
		rt.items = []proto.Item{{ID: "replacement", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "new generation"}}
		return map[string]any{"summary": "summary after the rewrite"}, nil
	})
	err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	if !errors.Is(err, db.ErrConversationHistoryChanged) {
		t.Fatalf("cross-generation summary accepted: %v", err)
	}
	h, err := database.ConversationHistory(t.Context(), "server", "main-chat")
	if err != nil || h == nil || h.History != "h1" || h.SummaryKnown || h.Summary != "" {
		t.Fatalf("summary leaked across generation %+v %v", h, err)
	}
}

func TestDurableHistoryKeepsLatestNarrationAndUnfoldedCatchup(t *testing.T) {
	s, _, _, rt := historyFixture(t)
	rt.mu.Lock()
	rt.items = []proto.Item{
		{ID: "question", Seq: 1, Role: "user", Kind: proto.KindText, Text: "check progress"},
		{ID: "thinking", Seq: 2, Role: "assistant", Kind: proto.KindThinking, Text: "checking"},
		{ID: "tool", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call-1", ToolName: "Read"},
		{ID: "result", Seq: 4, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call-1", Text: "result"},
		{ID: "narration", Seq: 5, Role: "assistant", Kind: proto.KindText, Narration: true, Text: "current progress"},
	}
	rt.mu.Unlock()
	for range 2 {
		p := readHistory(t, s, "side-chat", map[string]any{"fold_work": true, "lazy_images": true})
		if len(p.Items) < 2 || p.Items[len(p.Items)-1].ID != "narration" {
			t.Fatalf("latest commentary disappeared %+v", p.Items)
		}
	}
	p := readHistory(t, s, "side-chat", map[string]any{"after_seq": 0, "fold_work": true, "lazy_images": true})
	if len(p.Items) != 5 || p.HasMore != nil {
		t.Fatalf("catch-up folded or made an older-page claim %+v", p)
	}
}

func TestDurableHistoryPagingRetainsSourceLimits(t *testing.T) {
	s, _, database, rt := historyFixture(t)
	rt.mu.Lock()
	rt.items = nil
	for seq := 1; seq <= 200; seq++ {
		role := "assistant"
		if seq%2 == 1 {
			role = "user"
		}
		rt.items = append(rt.items, proto.Item{ID: fmt.Sprintf("i%d", seq), Seq: seq, Role: role, Kind: proto.KindText, Text: "words"})
	}
	rt.mu.Unlock()
	if err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	p := readHistory(t, s, "main-chat", map[string]any{"lazy_images": true})
	if len(p.Items) != 80 || p.Items[0].Seq != 121 || p.HasMore == nil || !*p.HasMore {
		t.Fatalf("default latest-page contract %+v", p)
	}
	p = readHistory(t, s, "main-chat", map[string]any{"turns": 50, "lazy_images": true})
	if len(p.Items) != 20 || p.Items[0].Seq != 181 {
		t.Fatalf("turn cap changed %+v", p)
	}
	p = readHistory(t, s, "main-chat", map[string]any{"after_seq": 0, "lazy_images": true})
	if len(p.Items) != 200 || p.MoreAfter || p.HasMore != nil {
		t.Fatalf("catch-up cursor contract %+v", p)
	}
}

func TestDurableHistoryPartialTailFillsLargerOnlineWindow(t *testing.T) {
	for _, params := range []map[string]any{
		{"turns": 3, "lazy_images": true},
		{"limit": 80, "lazy_images": true},
	} {
		t.Run(fmt.Sprint(params), func(t *testing.T) {
			s, _, _, rt := historyFixture(t)
			if p := readHistory(t, s, "side-chat", map[string]any{"turns": 1, "lazy_images": true}); len(p.Items) != 2 {
				t.Fatalf("seed tail %+v", p)
			}
			rt.mu.Lock()
			before := rt.reads
			rt.mu.Unlock()
			p := readHistory(t, s, "side-chat", params)
			rt.mu.Lock()
			after := rt.reads
			rt.mu.Unlock()
			if len(p.Items) != 6 || p.Items[0].ID != "u1" || after <= before {
				t.Fatalf("partial cache hid available source: %+v, reads %d -> %d", p, before, after)
			}
		})
	}
}

func TestDurableHistoryPartialHandoffPrefersSourceAndMarksOfflineFallback(t *testing.T) {
	s, _, _, rt := historyFixture(t)
	readHistory(t, s, "side-chat", map[string]any{"turns": 1, "lazy_images": true})
	var handoff mainHandoff
	params := map[string]any{"session_id": "side-chat"}
	if err := s.call(t.Context(), "server", DeviceAssistantHandoff, params, &handoff); err != nil || handoff.Summary != "source engine compaction" {
		t.Fatalf("partial cache hid source handoff: %+v %v", handoff, err)
	}
	rt.mu.Lock()
	rt.offline = true
	rt.mu.Unlock()
	handoff = mainHandoff{}
	if err := s.call(t.Context(), "server", DeviceAssistantHandoff, params, &handoff); err != nil || !handoff.Partial || len(handoff.Recent) != 2 {
		t.Fatalf("partial offline handoff misrepresented: %+v %v", handoff, err)
	}
}

type memHistoryStore struct {
	*fleetMem
	mu      sync.Mutex
	history map[searchKey]*db.ConversationHistory
	items   map[searchKey]map[string]conversationlog.Item
}

func newMemHistoryStore() *memHistoryStore {
	return &memHistoryStore{
		fleetMem: newFleetMem(),
		history:  map[searchKey]*db.ConversationHistory{},
		items:    map[searchKey]map[string]conversationlog.Item{},
	}
}

func (m *memHistoryStore) ConversationHistory(_ context.Context, machine, sid string) (*db.ConversationHistory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.history[searchKey{machine, sid}]
	if h == nil {
		return nil, nil
	}
	cp := *h
	cp.Coverage = append([]conversationlog.Range(nil), h.Coverage...)
	if h.TailSeq != nil {
		v := *h.TailSeq
		cp.TailSeq = &v
	}
	return &cp, nil
}

func (m *memHistoryStore) PutConversationPage(_ context.Context, p db.ConversationPage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{p.MachineID, p.SessionID}
	h := m.history[k]
	if h == nil || h.History != p.History {
		if h != nil && p.ExpectedHistory != "" && p.ExpectedHistory != h.History {
			return db.ErrConversationHistoryChanged
		}
		h = &db.ConversationHistory{MachineID: p.MachineID, SessionID: p.SessionID, History: p.History}
		m.history[k] = h
		m.items[k] = map[string]conversationlog.Item{}
	}
	h.Revision = p.Revision
	h.Coverage = conversationlog.MergeRanges(h.Coverage, conversationlog.Range{From: p.FromSeq, Through: p.ThroughSeq})
	if p.Tail {
		v := p.ThroughSeq
		h.TailSeq = &v
	}
	for _, it := range p.Items {
		row, err := conversationlog.Bound(it)
		if err != nil {
			return err
		}
		m.items[k][it.ID] = row
	}
	return nil
}

func (m *memHistoryStore) ConversationItems(_ context.Context, machine, sid, history string, from, through, limit int, newest bool) ([]conversationlog.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{machine, sid}
	h := m.history[k]
	if h == nil || h.History != history {
		return nil, nil
	}
	out := make([]conversationlog.Item, 0, len(m.items[k]))
	for _, row := range m.items[k] {
		if row.Item.Seq > from && row.Item.Seq <= through {
			out = append(out, row)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Item.Seq < out[j].Item.Seq })
	if limit > 0 && len(out) > limit {
		if newest {
			out = out[len(out)-limit:]
		} else {
			out = out[:limit]
		}
	}
	return out, nil
}

func (m *memHistoryStore) ConversationItem(_ context.Context, machine, sid, history, itemID string) (*conversationlog.Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{machine, sid}
	h := m.history[k]
	if h == nil || h.History != history {
		return nil, nil
	}
	row, ok := m.items[k][itemID]
	if !ok {
		return nil, nil
	}
	return &row, nil
}

func (m *memHistoryStore) PutConversationSummary(_ context.Context, machine, sid, history string, revision int64, summary string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.history[searchKey{machine, sid}]
	if h == nil || h.History != history {
		return db.ErrConversationHistoryChanged
	}
	h.Revision = revision
	h.Summary = summary
	h.SummaryKnown = true
	return nil
}

func (m *memHistoryStore) ConversationHistoryStats(_ context.Context) (db.ConversationHistoryStats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var stats db.ConversationHistoryStats
	stats.Conversations = int64(len(m.history))
	for _, rows := range m.items {
		stats.Items += int64(len(rows))
	}
	return stats, nil
}

func TestConversationHistoryOfflineIdleProbeBackoff(t *testing.T) {
	st := newMemHistoryStore()
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat"; cfg.Leaders = []string{"lead-chat"} })
	for _, id := range []string{"main-chat", "lead-chat", "side-chat"} {
		f.known[id] = true
	}
	rt := &historyRuntime{history: "h1", items: []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question one"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "answer one"},
		{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "question two"},
		{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "answer two"},
		{ID: "u3", Seq: 5, Role: "user", Kind: proto.KindText, Text: "question three"},
		{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "answer three"},
	}}
	f.answerNode(DeviceSessionItems, rt.page)
	f.answerNode(DeviceAssistantHandoff, func(_ string, _ json.RawMessage) (any, error) {
		return map[string]any{"summary": "compacted summary"}, nil
	})

	now := time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)
	s.history.mu.Lock()
	s.history.now = func() time.Time { return now }
	s.history.mu.Unlock()

	offlineSess := proto.Session{SessionID: "side-chat", Assistant: true, Status: proto.StatusOffline, Rev: 100}
	activeSess := proto.Session{SessionID: "main-chat", Assistant: true, Status: proto.StatusIdle, Rev: 100}
	partialSess := proto.Session{SessionID: "lead-chat", Assistant: true, Status: proto.StatusOffline, Rev: 100}
	f.setSessions("server", offlineSess, activeSess)

	reads := func() int {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return rt.reads
	}

	// Initial sweep covers both conversations and records their first probe time.
	s.historySweep(t.Context(), st)
	afterInitial := reads()
	if afterInitial == 0 {
		t.Fatal("initial sweep did not probe sessions")
	}

	// Between 30s and 10m: fully covered idle offline conversation skips redundant forced probe,
	// while an active conversation still re-probes at 30s.
	now = now.Add(45 * time.Second)
	beforeOffline := reads()
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got != beforeOffline {
		t.Fatalf("idle covered offline session re-probed after 45s: reads %d -> %d", beforeOffline, got)
	}
	if err := s.historySync(t.Context(), st, "server", activeSess); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got <= beforeOffline {
		t.Fatalf("active session did not re-probe after 45s: reads %d -> %d", beforeOffline, got)
	}

	// Just under 10m: still skips forced probe for idle covered offline session.
	now = now.Add(9*time.Minute + 14*time.Second) // 9m59s since initial probe
	beforeNearLimit := reads()
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got != beforeNearLimit {
		t.Fatalf("idle covered offline session re-probed before 10m: reads %d -> %d", beforeNearLimit, got)
	}

	// Once 10m elapses, the periodic verification probe runs again.
	now = now.Add(2 * time.Second) // 10m01s since initial probe
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	afterPeriodic := reads()
	if afterPeriodic <= beforeNearLimit {
		t.Fatalf("idle covered offline session did not re-probe after 10m: reads %d -> %d", beforeNearLimit, afterPeriodic)
	}

	// Within the next 10m window, a revision change still syncs immediately.
	now = now.Add(2 * time.Minute)
	rt.mu.Lock()
	rt.items = append(rt.items, proto.Item{ID: "a4", Seq: 7, Role: "assistant", Kind: proto.KindText, Text: "appended"})
	rt.mu.Unlock()
	offlineSess.Rev = 101
	f.setSessions("server", offlineSess, activeSess)
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	afterRevBump := reads()
	if afterRevBump <= afterPeriodic {
		t.Fatalf("offline session revision change did not sync immediately: reads %d -> %d", afterPeriodic, afterRevBump)
	}
	h, err := st.ConversationHistory(t.Context(), "server", offlineSess.SessionID)
	if err != nil || h == nil || h.Revision != 101 || h.TailSeq == nil || *h.TailSeq != 7 {
		t.Fatalf("revision change not persisted: %+v %v", h, err)
	}

	// Within the 10m window, an explicit session signal still triggers immediate sync.
	now = now.Add(time.Minute)
	s.NodeEvent("server", "session.items", json.RawMessage(`{"session_id":"side-chat","history":"h1","items":[]}`))
	if err := s.historySync(t.Context(), st, "server", offlineSess); err != nil {
		t.Fatal(err)
	}
	afterSignal := reads()
	if afterSignal <= afterRevBump {
		t.Fatalf("explicit signal did not sync offline session immediately: reads %d -> %d", afterRevBump, afterSignal)
	}

	// An offline session whose durable coverage is still partial must sync immediately
	// even if probed recently.
	f.setSessions("server", offlineSess, activeSess, partialSess)
	readHistory(t, s, partialSess.SessionID, map[string]any{"turns": 1, "lazy_images": true})
	partialBefore, err := st.ConversationHistory(t.Context(), "server", partialSess.SessionID)
	if err != nil || partialBefore == nil || partialBefore.TailSeq == nil || conversationlog.Covers(partialBefore.Coverage, 0, *partialBefore.TailSeq) {
		t.Fatalf("expected partial coverage seed, got %+v %v", partialBefore, err)
	}
	s.history.mu.Lock()
	if s.history.probed == nil {
		s.history.probed = map[searchKey]time.Time{}
	}
	s.history.probed[searchKey{"server", partialSess.SessionID}] = now.Add(-2 * time.Minute)
	s.history.mu.Unlock()
	beforePartial := reads()
	if err := s.historySync(t.Context(), st, "server", partialSess); err != nil {
		t.Fatal(err)
	}
	if got := reads(); got <= beforePartial {
		t.Fatalf("uncovered offline session did not sync immediately: reads %d -> %d", beforePartial, got)
	}
	partialAfter, err := st.ConversationHistory(t.Context(), "server", partialSess.SessionID)
	if err != nil || partialAfter == nil || partialAfter.TailSeq == nil || !conversationlog.Covers(partialAfter.Coverage, 0, *partialAfter.TailSeq) {
		t.Fatalf("uncovered offline session was not fully backfilled: %+v %v", partialAfter, err)
	}
}

type deadlineCheckingHub struct {
	Hub
	delayMethod string
	delay       time.Duration
}

func (h *deadlineCheckingHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Method == h.delayMethod && h.delay > 0 {
		select {
		case <-time.After(h.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return h.Hub.DeviceCall(ctx, p)
}

type deadlineHistoryStore struct {
	mu    sync.Mutex
	pages []db.ConversationPage
}

func (m *deadlineHistoryStore) ConversationHistory(ctx context.Context, _, _ string) (*db.ConversationHistory, error) {
	return nil, ctx.Err()
}

func (m *deadlineHistoryStore) PutConversationPage(ctx context.Context, page db.ConversationPage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pages = append(m.pages, page)
	return nil
}

func (m *deadlineHistoryStore) ConversationItems(ctx context.Context, _, _, _ string, _, _, _ int, _ bool) ([]conversationlog.Item, error) {
	return nil, ctx.Err()
}

func (m *deadlineHistoryStore) ConversationItem(ctx context.Context, _, _, _, _ string) (*conversationlog.Item, error) {
	return nil, ctx.Err()
}

func (m *deadlineHistoryStore) PutConversationSummary(ctx context.Context, _, _, _ string, _ int64, _ string) error {
	return ctx.Err()
}

func (m *deadlineHistoryStore) ConversationHistoryStats(ctx context.Context) (db.ConversationHistoryStats, error) {
	return db.ConversationHistoryStats{}, ctx.Err()
}

func TestHistoryRememberPersistsWhenCallerContextNearlyExpired(t *testing.T) {
	var logs []string
	var logMu sync.Mutex
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	s := New(Options{
		Hub: &deadlineCheckingHub{Hub: f, delayMethod: "session.item", delay: 40 * time.Millisecond},
		Logf: func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	})
	st := &deadlineHistoryStore{}

	fullText := strings.Repeat("recovered-full-item-", 20)
	var itemCalls int
	var verifyCalls int
	var callMu sync.Mutex

	f.answerNode("session.item", func(_ string, _ json.RawMessage) (any, error) {
		callMu.Lock()
		itemCalls++
		callMu.Unlock()
		return proto.Item{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: fullText}, nil
	})
	f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
		callMu.Lock()
		verifyCalls++
		callMu.Unlock()
		return map[string]any{"items": []proto.Item{}, "history": "h1", "from_seq": 1, "to_seq": 1}, nil
	})

	fromSeq, toSeq := 0, 1
	page := historyPage{
		Items: []proto.Item{
			{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "truncated", FullSize: len(fullText)},
		},
		History: "h1",
		FromSeq: &fromSeq,
		ToSeq:   &toSeq,
	}

	// Simulate an HTTP request context with only 10ms left after a slow session.items call.
	callerCtx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	if err := s.historyRemember(callerCtx, st, "server", "main-chat", nil, historyParams{SessionID: "main-chat"}, page, 7); err != nil {
		t.Fatalf("historyRemember failed under short caller deadline: %v", err)
	}
	if !errors.Is(callerCtx.Err(), context.DeadlineExceeded) {
		t.Fatalf("expected caller context to have expired during the 40ms upgrade, got %v", callerCtx.Err())
	}

	callMu.Lock()
	gotItemCalls, gotVerifyCalls := itemCalls, verifyCalls
	callMu.Unlock()
	if gotItemCalls != 1 || gotVerifyCalls != 1 {
		t.Fatalf("expected 1 session.item upgrade and 1 history verification, got item=%d verify=%d", gotItemCalls, gotVerifyCalls)
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.pages) != 1 || len(st.pages[0].Items) != 1 {
		t.Fatalf("expected 1 persisted page with 1 item, got %+v", st.pages)
	}
	if got := st.pages[0].Items[0]; got.ID != "i1" || got.Text != fullText {
		t.Fatalf("expected upgraded full item to be persisted, got %+v", got)
	}
	logMu.Lock()
	defer logMu.Unlock()
	for _, line := range logs {
		if strings.Contains(line, "persist history page") {
			t.Fatalf("unexpected persist error log: %s", line)
		}
	}
}

func TestHistoryRememberHonorsServiceShutdown(t *testing.T) {
	f := newFakeHub().withMachine()
	s := New(Options{Hub: f, Logf: testLogf(t)})
	st := &deadlineHistoryStore{}

	runCtx, cancelRun := context.WithCancel(t.Context())
	cancelRun()
	s.running.Store(&runCtx)

	fromSeq, toSeq := 0, 1
	page := historyPage{
		Items:   []proto.Item{{ID: "i1", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "ok"}},
		History: "h1",
		FromSeq: &fromSeq,
		ToSeq:   &toSeq,
	}
	err := s.historyRemember(t.Context(), st, "server", "main-chat", nil, historyParams{SessionID: "main-chat"}, page, 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled when service runCtx is canceled, got %v", err)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.pages) != 0 {
		t.Fatalf("expected no page persisted after service shutdown, got %d", len(st.pages))
	}
}

func TestHistoryPageOmitsFromSeqOnNewestAndBeforePages(t *testing.T) {
	st := newMemHistoryStore()
	f := newFakeHub().withMachine()
	s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
	setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat" })
	f.known["main-chat"] = true
	f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
	f.answerNode(DeviceSessionItems, func(_ string, raw json.RawMessage) (any, error) {
		return nil, fmt.Errorf("unexpected live fallback read: %s", raw)
	})

	err := st.PutConversationPage(t.Context(), db.ConversationPage{
		MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 100,
		FromSeq: 0, ThroughSeq: 6, Tail: true,
		Items: []proto.Item{
			{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "q1"},
			{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "a1"},
			{ID: "u2", Seq: 3, Role: "user", Kind: proto.KindText, Text: "q2"},
			{ID: "a2", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "a2"},
			{ID: "u3", Seq: 5, Role: "user", Kind: proto.KindText, Text: "q3"},
			{ID: "a3", Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "a3"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	newest := readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true})
	if newest.FromSeq != nil {
		t.Fatalf("newest page must omit from_seq, got %d", *newest.FromSeq)
	}
	if newest.ToSeq == nil || *newest.ToSeq != 6 || newest.HasMore == nil || !*newest.HasMore || len(newest.Items) != 4 {
		t.Fatalf("unexpected newest page: %+v", newest)
	}

	older := readHistory(t, s, "main-chat", map[string]any{"before_seq": 3, "limit": 80, "lazy_images": true})
	if older.FromSeq != nil {
		t.Fatalf("before_seq page must omit from_seq, got %d", *older.FromSeq)
	}
	if older.ToSeq == nil || *older.ToSeq != 2 || older.HasMore == nil || *older.HasMore || len(older.Items) != 2 {
		t.Fatalf("unexpected older page: %+v", older)
	}

	catchUp := readHistory(t, s, "main-chat", map[string]any{"after_seq": 2, "lazy_images": true})
	if catchUp.FromSeq == nil || *catchUp.FromSeq != 2 || catchUp.ToSeq == nil || *catchUp.ToSeq != 6 || catchUp.HasMore != nil || len(catchUp.Items) != 4 {
		t.Fatalf("unexpected after_seq page: %+v", catchUp)
	}

	foldRange := readHistory(t, s, "main-chat", map[string]any{"from_seq": 2, "through_seq": 4, "lazy_images": true})
	if foldRange.FromSeq == nil || *foldRange.FromSeq != 1 || foldRange.ToSeq == nil || *foldRange.ToSeq != 4 || foldRange.HasMore != nil {
		t.Fatalf("unexpected through_seq page: %+v", foldRange)
	}
}

func TestDurableHistoryOnlineSourceFailureRejectsStaleOrDirtyFallback(t *testing.T) {
	seedStore := func(t *testing.T, st *memHistoryStore, fromSeq, throughSeq int, revision int64, history string) {
		t.Helper()
		items := make([]proto.Item, 0, throughSeq-fromSeq)
		for seq := fromSeq + 1; seq <= throughSeq; seq++ {
			role := "assistant"
			if seq%2 == 1 {
				role = "user"
			}
			items = append(items, proto.Item{ID: fmt.Sprintf("%s-%d", history, seq), Seq: seq, Role: role, Kind: proto.KindText, Text: fmt.Sprintf("msg %d", seq)})
		}
		if err := st.PutConversationPage(t.Context(), db.ConversationPage{
			MachineID: "server", SessionID: "main-chat", History: history, Revision: revision,
			FromSeq: fromSeq, ThroughSeq: throughSeq, Tail: true, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
	}

	setup := func(t *testing.T) (*Service, *fakeHub, *memHistoryStore) {
		t.Helper()
		st := newMemHistoryStore()
		f := newFakeHub().withMachine()
		s := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: testLogf(t)}))
		setSettings(t, s, func(cfg *Settings) { cfg.Main = "main-chat" })
		f.mu.Lock()
		f.known["main-chat"] = true
		f.mu.Unlock()
		return s, f, st
	}

	t.Run("online node timeout with stale revision returns RPC error and wakes sync", func(t *testing.T) {
		s, f, st := setup(t)
		seedStore(t, st, 0, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 250})
		rpcErr := errors.New("node rpc timed out")
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, rpcErr
		})

		raw, handled, err := s.historyCall(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"main-chat","turns":2,"lazy_images":true}`))
		if !handled || err == nil || len(raw) != 0 {
			t.Fatalf("expected RPC error instead of stale Postgres fallback: raw=%s handled=%v err=%v", raw, handled, err)
		}
		s.history.mu.Lock()
		wake := s.history.wake
		s.history.mu.Unlock()
		if wake == nil || len(wake) == 0 {
			t.Fatal("expected stale fallback refusal to wake background history sync")
		}
	})

	t.Run("online node timeout with dirty history returns RPC error", func(t *testing.T) {
		s, f, st := setup(t)
		seedStore(t, st, 0, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
		s.historySignal("server", "session.items", json.RawMessage(`{"session_id":"main-chat"}`))
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("node rpc timed out")
		})

		raw, handled, err := s.historyCall(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"main-chat","turns":2,"lazy_images":true}`))
		if !handled || err == nil || len(raw) != 0 {
			t.Fatalf("expected RPC error instead of dirty Postgres fallback: raw=%s handled=%v err=%v", raw, handled, err)
		}
	})

	t.Run("fresh durable page with a clipped item has complete coverage", func(t *testing.T) {
		s, f, st := setup(t)
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			t.Error("fresh durable page should not need a source read")
			return nil, errors.New("unexpected source read")
		})
		if err := st.PutConversationPage(t.Context(), db.ConversationPage{
			MachineID: "server", SessionID: "main-chat", History: "h1", Revision: 100,
			FromSeq: 0, ThroughSeq: 2, Tail: true,
			Items: []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "question"},
				{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "clipped answer", FullSize: 100000},
			},
		}); err != nil {
			t.Fatal(err)
		}

		p := readHistory(t, s, "main-chat", map[string]any{"turns": 1, "lazy_images": true})
		if p.Partial || p.Fallback || len(p.Items) != 2 || p.Items[1].Stored == nil || p.Items[1].Stored.Complete || p.Items[1].FullSize != 100000 {
			t.Fatalf("expected complete coverage with an incomplete item: %+v", p)
		}
	})

	t.Run("online node timeout with fresh partial tail still degrades to partial durable page", func(t *testing.T) {
		s, f, st := setup(t)
		// Seed only partial tail coverage (seq 3..4, missing 0..2) at the exact live revision.
		seedStore(t, st, 2, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100})
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("runtime unavailable")
		})

		p := readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true})
		if !p.Partial || !p.Fallback || len(p.Items) != 2 || p.History != "h1" {
			t.Fatalf("fresh partial durable fallback failed: %+v", p)
		}
	})

	t.Run("offline machine still serves durable partial page even when revision lags or dirty", func(t *testing.T) {
		s, f, st := setup(t)
		seedStore(t, st, 0, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 250})
		s.historySignal("server", "session.items", json.RawMessage(`{"session_id":"main-chat"}`))
		f.mu.Lock()
		if f.down == nil {
			f.down = map[string]bool{}
		}
		f.down["server"] = true
		f.mu.Unlock()
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("machine offline")
		})

		p := readHistory(t, s, "main-chat", map[string]any{"turns": 2, "lazy_images": true})
		if !p.Partial || !p.Fallback || len(p.Items) != 4 || p.History != "h1" {
			t.Fatalf("offline durable fallback failed: %+v", p)
		}
	})

	t.Run("concurrent historyCall and historySignal are race-free", func(t *testing.T) {
		s, f, st := setup(t)
		seedStore(t, st, 0, 4, 100, "h1")
		f.setSessions("server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 250})
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			return nil, errors.New("node rpc timed out")
		})

		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 4 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				for range 8 {
					s.historySignal("server", "session.items", json.RawMessage(`{"session_id":"main-chat"}`))
				}
			}()
			go func() {
				defer wg.Done()
				<-start
				for range 8 {
					raw, handled, err := s.historyCall(t.Context(), "server", DeviceSessionItems, json.RawMessage(`{"session_id":"main-chat","turns":2,"lazy_images":true}`))
					if !handled || err == nil || len(raw) != 0 {
						t.Errorf("concurrent stale fallback escaped: raw=%s handled=%v err=%v", raw, handled, err)
					}
				}
			}()
		}
		close(start)
		wg.Wait()
	})
}

// stalledItemsStore is a database whose item reads never finish on their own, as a query with a bad plan behaves:
// it answers only when its context ends, as Postgres cancels the statement then.
type stalledItemsStore struct {
	*db.DB
	mu      sync.Mutex
	stalled int
}

func (st *stalledItemsStore) ConversationItems(ctx context.Context, _, _, _ string, _, _, _ int, _ bool) ([]conversationlog.Item, error) {
	st.mu.Lock()
	st.stalled++
	st.mu.Unlock()
	<-ctx.Done()
	return nil, ctx.Err()
}

// A slow durable read must not spend the reader's whole deadline: it gives up at its own bound and the source
// answers with the time left. A logical conversation's /items used to wait out the hub's 29.5 s in a stalled
// conversation_items query and then reach the node with nothing left (result=deadline took=0s sent=false).
func TestDurableHistorySlowDatabaseReadFallsBackToSourceInTime(t *testing.T) {
	s, f, database, rt := historyFixture(t)
	if err := s.historySync(t.Context(), database, "server", proto.Session{SessionID: "main-chat", Assistant: true, Rev: 100}); err != nil {
		t.Fatal(err)
	}
	st := &stalledItemsStore{DB: database}
	var logged []string
	var logMu sync.Mutex
	reader := withSettings(t, f, New(Options{Hub: f, Store: func() Store { return st }, Logf: func(format string, args ...any) {
		logMu.Lock()
		logged = append(logged, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}}))
	reader.history.mu.Lock()
	reader.history.durableRead = 20 * time.Millisecond
	reader.history.mu.Unlock()
	for _, read := range []struct {
		name   string
		params string
		check  func(json.RawMessage) error
	}{
		{"page", `{"session_id":"main-chat","lazy_images":true}`, func(raw json.RawMessage) error {
			var page historyPage
			if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) != 6 {
				return fmt.Errorf("source page %s: %v", raw, err)
			}
			return nil
		}},
		// The fake runtime answers any read with its page: what counts is that the source answered in time.
		{"user inputs", `{"session_id":"main-chat","user_inputs":true}`, func(raw json.RawMessage) error {
			if len(raw) == 0 || string(raw) == "null" {
				return errors.New("no answer from the source")
			}
			return nil
		}},
	} {
		rt.mu.Lock()
		before := rt.reads
		rt.mu.Unlock()
		// The reader's own deadline stands in for the hub's: the durable bound is far inside it.
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		var raw json.RawMessage
		err := reader.call(ctx, "server", DeviceSessionItems, json.RawMessage(read.params), &raw)
		ctxErr := ctx.Err()
		cancel()
		if err != nil || ctxErr != nil {
			t.Fatalf("%s: a stalled database read spent the reader's deadline: %v (reader %v)", read.name, err, ctxErr)
		}
		if err := read.check(raw); err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		rt.mu.Lock()
		after := rt.reads
		rt.mu.Unlock()
		if after == before {
			t.Fatalf("%s: answered without reading the source", read.name)
		}
	}
	st.mu.Lock()
	stalled := st.stalled
	st.mu.Unlock()
	if stalled < 2 {
		t.Fatalf("the durable path was not tried: %d stalled reads", stalled)
	}
	logMu.Lock()
	defer logMu.Unlock()
	if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "took over its bound") }) {
		t.Fatalf("a slow durable read left no line in the log: %q", logged)
	}
}

func TestAgyLazyImageHistoryPageServesFromPostgresWithoutLazyImages(t *testing.T) {
	const (
		agyCLI     = "agy-11111111-2222-4333-8444-555555555555"
		agyDesktop = "desktop-agy-11111111-2222-4333-8444-555555555555"
		claudeSID  = "22222222-3333-4444-8555-666666666666"
		agyTrunc   = "agy-33333333-4444-4555-8666-777777777777"
		agyTool    = "agy-44444444-5555-4666-8777-888888888888"
	)

	var mu sync.Mutex
	nodeCalls := map[string]int{}
	store := newMemHistoryStore()
	hub := newFakeHub().withMachine()
	service := withSettings(t, hub, New(Options{Hub: hub, Store: func() Store { return store }, Logf: testLogf(t)}))
	answer := func(method string, raw json.RawMessage) (json.RawMessage, error) {
		var p struct {
			SessionID string `json:"session_id"`
			ItemID    string `json:"item_id"`
		}
		_ = json.Unmarshal(raw, &p)
		mu.Lock()
		nodeCalls[method+":"+p.SessionID]++
		mu.Unlock()
		switch method {
		case DeviceSessionItems:
			return json.Marshal(map[string]any{
				"items": []proto.Item{
					{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hydrated"},
					{ID: "img2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: "aHlkcmF0ZWQ="}},
				},
				"has_more": false,
				"history":  "h1",
				"to_seq":   2,
			})
		case "session.image":
			return json.Marshal(proto.Image{Mime: "image/png", Data: "bGl2ZS1ieXRlcw=="})
		case "session.item":
			return json.Marshal(proto.Item{ID: p.ItemID, Seq: 2, Role: "user", Kind: proto.KindToolResult, Text: "full-tool-output"})
		default:
			return nil, fmt.Errorf("unexpected method %s", method)
		}
	}
	for _, method := range []string{DeviceSessionItems, "session.image", "session.item"} {
		hub.answerNode(method, func(_ string, raw json.RawMessage) (any, error) {
			return answer(method, raw)
		})
	}
	callNode := func(method string, params map[string]any, out any) {
		t.Helper()
		if err := service.call(t.Context(), "server", method, params, out); err != nil {
			t.Fatal(err)
		}
	}
	sessions := []proto.Session{
		{SessionID: agyCLI, Cwd: "/work", Assistant: true, Rev: 10},
		{SessionID: agyDesktop, Cwd: "/work", Assistant: true, Rev: 10},
		{SessionID: claudeSID, Cwd: "/work", Assistant: true, Rev: 10},
		{SessionID: agyTrunc, Cwd: "/work", Assistant: true, Rev: 10},
		{SessionID: agyTool, Cwd: "/work", Assistant: true, Rev: 10},
	}
	for _, row := range sessions {
		hub.known[row.SessionID] = true
	}
	hub.setSessions("server", sessions...)

	seedLazy := func(sid string, items []proto.Item) {
		t.Helper()
		if err := store.PutConversationPage(t.Context(), db.ConversationPage{
			MachineID: "server", SessionID: sid, History: "h1", Revision: 10,
			FromSeq: 0, ThroughSeq: len(items), Tail: true, Items: items,
		}); err != nil {
			t.Fatal(err)
		}
	}

	lazyItems := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "look at this"},
		{ID: "img2", Seq: 2, Role: "user", Kind: proto.KindImage, Image: &proto.Image{Mime: "image/png", Data: "", Lazy: true}},
		{ID: "a3", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "looks good"},
	}
	seedLazy(agyCLI, lazyItems)
	seedLazy(agyDesktop, lazyItems)
	seedLazy(claudeSID, lazyItems)
	// Antigravity image row that is ALSO incomplete for a non-lazy-image reason (FullSize > 0).
	seedLazy(agyTrunc, []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "look"},
		{ID: "img2", Seq: 2, Role: "user", Kind: proto.KindImage, FullSize: 9000, Image: &proto.Image{Mime: "image/png", Data: "", Lazy: true}},
	})
	// Antigravity non-image incomplete tool_result row: session.item must still bypass Postgres.
	seedLazy(agyTool, []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "run"},
		{ID: "tr2", Seq: 2, Role: "user", Kind: proto.KindToolResult, Text: "truncated", FullSize: 90000},
	})

	callCount := func(method, sid string) int {
		mu.Lock()
		defer mu.Unlock()
		return nodeCalls[method+":"+sid]
	}

	// 1. CLI and Desktop Antigravity sessions with lazy images hit Postgres directly even when lazy_images=false.
	for _, sid := range []string{agyCLI, agyDesktop} {
		var page struct {
			Items   []proto.Item `json:"items"`
			History string       `json:"history"`
		}
		callNode(DeviceSessionItems, map[string]any{"session_id": sid, "turns": 15}, &page)
		if got := callCount(DeviceSessionItems, sid); got != 0 {
			t.Fatalf("%s bypassed Postgres %d time(s) for lazy image with lazy_images=false, want 0", sid, got)
		}
		if len(page.Items) != 3 || page.Items[1].Image == nil || !page.Items[1].Image.Lazy || page.Items[1].Image.Data != "" {
			t.Fatalf("%s unexpected durable page: %+v", sid, page.Items)
		}
	}

	// 2. session.image for a lazy Antigravity image still bypasses Postgres to fetch live bytes.
	var img proto.Image
	callNode("session.image", map[string]any{"session_id": agyCLI, "item_id": "img2"}, &img)
	if got := callCount("session.image", agyCLI); got != 1 || img.Data != "bGl2ZS1ieXRlcw==" {
		t.Fatalf("session.image calls=%d img=%+v", got, img)
	}

	// 3. Non-Antigravity (Claude) incomplete lazy image with lazy_images=false STILL bypasses Postgres to hydrate bytes.
	var claudePage struct {
		Items []proto.Item `json:"items"`
	}
	callNode(DeviceSessionItems, map[string]any{"session_id": claudeSID, "turns": 15}, &claudePage)
	if got := callCount(DeviceSessionItems, claudeSID); got != 1 {
		t.Fatalf("claude session nodeCalls=%d, want 1 (must bypass Postgres to hydrate image)", got)
	}
	if len(claudePage.Items) != 2 || claudePage.Items[1].Image == nil || claudePage.Items[1].Image.Data != "aHlkcmF0ZWQ=" {
		t.Fatalf("claude hydrated page = %+v", claudePage.Items)
	}

	// 4. Antigravity image row incomplete for a non-lazy reason (FullSize > 0) STILL bypasses Postgres.
	var truncPage struct {
		Items []proto.Item `json:"items"`
	}
	callNode(DeviceSessionItems, map[string]any{"session_id": agyTrunc, "turns": 15}, &truncPage)
	if got := callCount(DeviceSessionItems, agyTrunc); got != 1 {
		t.Fatalf("agy truncated image row nodeCalls=%d, want 1", got)
	}

	// 5. Antigravity non-image incomplete row STILL bypasses Postgres on session.item hydration.
	var fullItem proto.Item
	callNode("session.item", map[string]any{"session_id": agyTool, "item_id": "tr2"}, &fullItem)
	if got := callCount("session.item", agyTool); got != 1 || fullItem.Text != "full-tool-output" {
		t.Fatalf("agy incomplete non-image item calls=%d item=%+v", got, fullItem)
	}
}
