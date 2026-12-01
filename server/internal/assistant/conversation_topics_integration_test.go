package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type conversationTopicIntegrationModel struct {
	mu      sync.Mutex
	results []conversationTopicModelResult
	calls   int
}

func (m *conversationTopicIntegrationModel) JSONMax(_ context.Context, _, _ string, _ int, out any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls >= len(m.results) {
		m.results = append(m.results, conversationTopicModelResult{})
	}
	result := m.results[m.calls]
	m.calls++
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (m *conversationTopicIntegrationModel) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

type conversationTopicReadFailureStore struct{ *db.DB }

func (s *conversationTopicReadFailureStore) AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, errors.New("synthetic conversation topic read failure")
}

func conversationTopicIntegrationFixture(t *testing.T) (*Service, *fakeHub, *db.DB, *historyRuntime, *conversationTopicIntegrationModel) {
	t.Helper()
	s, f, d, runtime := historyFixture(t)
	if err := d.AdoptConversation(t.Context(), "server", "side-chat", "one", "claude", "h1"); err != nil {
		t.Fatal(err)
	}
	if err := d.NoteConversationSpaces(t.Context(), []db.ConversationSpace{{MachineID: "server", SessionID: "side-chat", Space: ""}}); err != nil {
		t.Fatal(err)
	}
	model := &conversationTopicIntegrationModel{}
	s.conversationTopicJSON = model
	runtime.items = []proto.Item{{ID: "item-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Choose the release date"}}
	return s, f, d, runtime, model
}

func conversationTopicHTTP(t *testing.T, s *Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func conversationTopicReadHTTP(t *testing.T, s *Service) assistantwire.ConversationTopicsRead {
	t.Helper()
	w := conversationTopicHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/side-chat/topics", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET topics: %d %s", w.Code, w.Body)
	}
	var read assistantwire.ConversationTopicsRead
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	return read
}

func TestConversationTopicsRealPostgresManagerEndToEnd(t *testing.T) {
	s, f, d, runtime, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	model.results = []conversationTopicModelResult{
		{Goal: "Plan the release", Topics: []conversationTopicModelTopic{{ID: "topic-a", Title: "Choose the release date", Status: "needs_action", SourceItemID: "item-1"}}},
		{Goal: "Plan the release", Topics: []conversationTopicModelTopic{{ID: "topic-b", Title: "Confirm the release owner", Status: "needs_action", SourceItemID: "item-2"}}},
		{Goal: "Late replacement", Topics: []conversationTopicModelTopic{{Title: "Late model wording", Status: "needs_action", SourceItemID: "item-1"}}},
		{Goal: "Late replacement", Topics: []conversationTopicModelTopic{{Title: "Resurrected", Status: "needs_action", SourceItemID: "item-1"}}},
		{Goal: "Plan the release", Topics: []conversationTopicModelTopic{{ID: "topic-c", Title: "Ask the release conversation", Status: "handed_off", TargetConversationID: "target-chat", SourceItemID: "call-1"}}},
	}
	resolved, err := s.resolveConversationTopics(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	organize := func() {
		t.Helper()
		latest, err := s.resolveConversationTopics(ctx, "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(ctx, latest); err != nil {
			t.Fatal(err)
		}
	}
	revision := int64(100)
	appendHistory := func(item proto.Item) {
		revision++
		runtime.mu.Lock()
		runtime.items = append(runtime.items, item)
		runtime.mu.Unlock()
		// A new source revision makes the durable page cache ask the runtime for the appended item.
		f.setSessions("server", proto.Session{SessionID: "side-chat", Assistant: true, Archived: true, Rev: revision})
	}
	organize()
	read := conversationTopicReadHTTP(t, s)
	if read.Capability != assistantwire.ConversationTopicsAvailable || read.Board == nil || read.Board.Version != 1 || read.Board.Freshness != "fresh" ||
		read.Board.Counts.NeedsAction != 1 || len(read.Board.Topics) != 1 || read.Board.Topics[0].SourceState != "available" || read.Board.Topics[0].SourcePath == "" {
		t.Fatalf("first organization read = %+v", read)
	}
	organize() // an unchanged fresh board is idempotent: no model call, version bump or notification
	if read = conversationTopicReadHTTP(t, s); read.Board.Version != 1 || model.Calls() != 1 {
		t.Fatalf("unchanged refresh changed the board: %+v, calls=%d", read.Board, model.Calls())
	}

	appendHistory(proto.Item{ID: "item-2", Seq: 2, TS: time.Now().UTC(), Role: "assistant", Kind: proto.KindText, Text: "We still need a release owner"})
	organize()
	if read = conversationTopicReadHTTP(t, s); read.Board.Version != 2 || len(read.Board.Topics) != 2 || read.Board.Topics[0].Status != "needs_action" {
		raw, _ := json.Marshal(read.Board)
		runtime.mu.Lock()
		reads, after := runtime.reads, append([]int(nil), runtime.after...)
		runtime.mu.Unlock()
		t.Fatalf("incremental organization: version=%d topics=%d calls=%d reads=%d after=%v board=%s", read.Board.Version, len(read.Board.Topics), model.Calls(), reads, after, raw)
	}

	appendHistory(proto.Item{ID: "item-3", Seq: 3, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "The owner corrected the decision"})
	w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/topic-a",
		`{"expected_version":2,"status":"resolved","title":"Owner wording","resolution":"The owner decided not to proceed."}`)
	if w.Code != http.StatusOK {
		t.Fatalf("owner correction: %d %s", w.Code, w.Body)
	}
	organize()
	snapshot, err := d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snapshot.Board.Version != 4 {
		t.Fatalf("late correction snapshot = %+v, %v", snapshot, err)
	}
	if snapshot.Topics[0].Title != "Owner wording" || snapshot.Topics[0].Status != "resolved" || !snapshot.Topics[0].UserOverride {
		t.Fatalf("late model write replaced the owner correction: %+v", snapshot.Topics[0])
	}

	appendHistory(proto.Item{ID: "item-4", Seq: 4, TS: time.Now().UTC(), Role: "assistant", Kind: proto.KindText, Text: "The deleted topic must stay deleted"})
	w = conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/topic-a", `{"expected_version":4,"deleted":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("owner deletion: %d %s", w.Code, w.Body)
	}
	organize()
	snapshot, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snapshot.Topics[0].DeletedAt == nil || snapshot.Topics[0].Title != "Owner wording" {
		t.Fatalf("late model write revived the tombstone: %+v, %v", snapshot, err)
	}

	appendHistory(proto.Item{ID: "call-1", Seq: 5, TS: time.Now().UTC(), Role: "assistant", Kind: proto.KindToolUse,
		ToolName: "mcp__persona__conversation_send", ToolInput: json.RawMessage(`{"id":"target-chat","text":"Please own the release","wake":false}`)})
	organize()
	snapshot, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil {
		t.Fatal(err)
	}
	var queued db.AssistantConversationTopicRow
	for _, row := range snapshot.Topics {
		if row.ID == "topic-c" {
			queued = row
		}
	}
	if queued.Status != "needs_action" {
		t.Fatalf("wake:false handoff became %q", queued.Status)
	}
	before := snapshot.Board.Version
	s.conversationTopicsItems("server", json.RawMessage(`{"session_id":"side-chat"}`))
	snapshot, err = d.AssistantConversationTopics(ctx, resolved.key)
	if err != nil || snapshot.Board.Freshness != "stale" || snapshot.Board.Version != before+1 {
		t.Fatalf("raw new-message invalidation = %+v, %v", snapshot, err)
	}
	if model.Calls() != 5 {
		t.Fatalf("model calls = %d, want one for each of the five organization passes", model.Calls())
	}
}

func TestConversationTopicsUserHandoffRequiresVerifiedEvidence(t *testing.T) {
	s, _, _, _, model := conversationTopicIntegrationFixture(t)
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items",
		`{"expected_version":0,"title":"Unverified handoff","status":"handed_off","target_conversation_id":"target-chat"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "conversation_topics_unverified_handoff") {
		t.Fatalf("unverified user handoff = %d %s", w.Code, w.Body)
	}
	if read := conversationTopicReadHTTP(t, s); read.Board.Version != 0 || len(read.Board.Topics) != 0 || model.Calls() != 0 {
		t.Fatalf("refused handoff wrote state or called the model: %+v calls=%d", read.Board, model.Calls())
	}
}

func TestConversationTopicsMainConversationUsesBoundMachine(t *testing.T) {
	s, f, d, _, model := conversationTopicIntegrationFixture(t)
	ctx := t.Context()
	if err := d.AdoptConversation(ctx, "other", "remote-main", "remote-segment", "claude", "remote-history"); err != nil {
		t.Fatal(err)
	}
	if err := d.NoteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "other", SessionID: "remote-main", Space: ""}}); err != nil {
		t.Fatal(err)
	}
	f.setSessions("other", proto.Session{SessionID: "remote-main", MachineID: "other", Assistant: true, Archived: true, Rev: 100})
	setSettings(t, s, func(cfg *Settings) { cfg.MachineID, cfg.Main, cfg.MainMachineID = "server", "remote-main", "other" })
	resolved, err := s.conversationTopicsFromRequest(ctx, "remote-main")
	if err != nil || resolved.key.MachineID != "other" {
		t.Fatalf("main conversation resolved to %+v, %v", resolved.key, err)
	}
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/remote-main/topics/items",
		`{"expected_version":0,"title":"Owner-added topic","status":"needs_action"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("main conversation add: %d %s", w.Code, w.Body)
	}
	var read assistantwire.ConversationTopicsRead
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil || read.Board == nil || len(read.Board.Topics) != 1 || !read.Board.Persistent {
		t.Fatalf("main conversation add projection: %+v %v", read, err)
	}
	id := read.Board.Topics[0].ID
	w = conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/remote-main/topics/items/"+string(id),
		`{"expected_version":1,"title":"Updated on the bound machine"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("main conversation patch: %d %s", w.Code, w.Body)
	}
	w = conversationTopicHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/remote-main/topics", "")
	read = assistantwire.ConversationTopicsRead{}
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil || w.Code != http.StatusOK || read.Board == nil || !read.Board.Persistent || model.Calls() != 0 {
		t.Fatalf("main conversation read: %d %+v %v calls=%d", w.Code, read, err, model.Calls())
	}
}

func TestConversationTopicsUserTitleIsNormalizedBeforePersistence(t *testing.T) {
	s, _, _, _, _ := conversationTopicIntegrationFixture(t)
	title := strings.Repeat("界", 160)
	body, err := json.Marshal(assistantwire.ConversationTopicAddInput{Title: " \n" + title + "\t ", Status: assistantwire.ConversationTopicNeedsAction})
	if err != nil {
		t.Fatal(err)
	}
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items", string(body))
	if w.Code != http.StatusOK {
		t.Fatalf("normalized title add: %d %s", w.Code, w.Body)
	}
	read := conversationTopicReadHTTP(t, s)
	if len(read.Board.Topics) != 1 || read.Board.Topics[0].Title != title {
		t.Fatalf("stored title was not normalized: %+v", read.Board.Topics)
	}
}

func TestConversationTopicsPatchReadFailureIsUnavailable(t *testing.T) {
	s, _, d, _, _ := conversationTopicIntegrationFixture(t)
	s.setStore(func() Store { return &conversationTopicReadFailureStore{DB: d} })
	w := conversationTopicHTTP(t, s, http.MethodPatch, "/api/v1/assistant/conversations/side-chat/topics/items/topic-a",
		`{"expected_version":1,"title":"Must not be written"}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "conversation_topics_unavailable") {
		t.Fatalf("storage read failure = %d %s", w.Code, w.Body)
	}
}

func TestConversationTopicsPersistentIncludesMainAndLeaders(t *testing.T) {
	s, _, _, _, _ := conversationTopicIntegrationFixture(t)
	setSettings(t, s, func(cfg *Settings) { cfg.Main, cfg.Leaders = "main-chat", nil })
	if read := conversationTopicReadHTTP(t, s); read.Board.Persistent {
		t.Fatal("an ordinary side conversation was marked persistent")
	}
	setSettings(t, s, func(cfg *Settings) { cfg.Leaders = []string{"side-chat"} })
	if read := conversationTopicReadHTTP(t, s); !read.Board.Persistent {
		t.Fatal("a leader conversation was not marked persistent")
	}
	setSettings(t, s, func(cfg *Settings) { cfg.Main, cfg.Leaders = "side-chat", nil })
	if read := conversationTopicReadHTTP(t, s); !read.Board.Persistent {
		t.Fatal("the main conversation was not marked persistent")
	}
}

func TestConversationTopicsManualAddAndRefresh(t *testing.T) {
	s, _, d, _, model := conversationTopicIntegrationFixture(t)
	w := conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/items",
		`{"expected_version":0,"title":"Owner-added topic","status":"needs_action"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("manual add: %d %s", w.Code, w.Body)
	}
	read := conversationTopicReadHTTP(t, s)
	if read.Board.Version != 1 || read.Board.Freshness != "stale" || len(read.Board.Topics) != 1 || !read.Board.Topics[0].UserOverride || model.Calls() != 0 {
		t.Fatalf("manual add called the model or did not commit: %+v, calls=%d", read.Board, model.Calls())
	}
	w = conversationTopicHTTP(t, s, http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/refresh", "")
	if w.Code != http.StatusAccepted {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
	resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, 10*time.Second, "asynchronous topic refresh", func() bool {
		snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
		return err == nil && snapshot != nil && snapshot.Board.Version == 2 && snapshot.Board.Freshness == "fresh" && model.Calls() == 1
	})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side-chat/topics/refresh", nil)
	r.Header.Set(RoleHeader, roleScoped)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("read-only refresh = %d, want 403", w.Code)
	}
}

func TestConversationTopicsUnavailableReadHasNoBoard(t *testing.T) {
	s := newStorelessService(t, newFakeHub().withMachine())
	w := conversationTopicHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/side-chat/topics", "")
	if w.Code != http.StatusOK {
		t.Fatalf("unavailable GET: %d %s", w.Code, w.Body)
	}
	var read assistantwire.ConversationTopicsRead
	if err := json.Unmarshal(w.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	if read.Capability != assistantwire.ConversationTopicsUnavailable || read.Board != nil {
		t.Fatalf("unavailable read fabricated a board: %+v", read)
	}
}

func TestConversationTopicsQuietFirstTurnsCreateNoBoard(t *testing.T) {
	t.Run("greeting judged empty", func(t *testing.T) {
		s, _, d, _, model := conversationTopicIntegrationFixture(t)
		resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
			t.Fatal(err)
		}
		snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
		if err != nil || snapshot != nil || model.Calls() != 1 {
			t.Fatalf("empty greeting created a board: %+v, calls=%d, err=%v", snapshot, model.Calls(), err)
		}
	})
	t.Run("silent supervision skips the model", func(t *testing.T) {
		s, _, d, runtime, model := conversationTopicIntegrationFixture(t)
		runtime.items = []proto.Item{
			{ID: "input", Seq: 1, Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText("Check the work", &proto.MessageSource{Kind: proto.SourceSupervision})},
			{ID: "finish", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp__persona__supervision_finish"},
			{ID: "receipt", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent","summary":"Handled."}`},
			{ID: "close", Seq: 4, Kind: "turn_duration", TS: time.Now().UTC()},
		}
		resolved, err := s.resolveConversationTopics(t.Context(), "server", "side-chat")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.organizeConversationTopics(t.Context(), resolved); err != nil {
			t.Fatal(err)
		}
		snapshot, err := d.AssistantConversationTopics(t.Context(), resolved.key)
		if err != nil || snapshot != nil || model.Calls() != 0 {
			t.Fatalf("silent supervision created noise: %+v, calls=%d, err=%v", snapshot, model.Calls(), err)
		}
	})
}
