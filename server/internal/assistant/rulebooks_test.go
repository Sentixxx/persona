package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func exampleRulebook() assistantwire.RulebookConfig {
	return assistantwire.RulebookConfig{Slug: "example-book", Title: "Example rules", Groups: []string{"style", "safety"},
		HeaderNotice: "Read-only view.", Writers: assistantwire.RulebookWriters{Roles: []string{"main", "leader:example-project"}, AppUI: true}}
}

func exampleRule(id, group, key string, priority int, text string) proto.AssistantEntry {
	return proto.AssistantEntry{ID: id, Type: "rule", Text: text, Status: "active",
		Rule: &proto.AssistantEntryRule{Rulebook: "example-book", Key: key, Group: group, Priority: priority}}
}

func TestRenderRulebookIsDeterministic(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	past, soon, later := now.Add(-time.Hour), now.Add(48*time.Hour), now.Add(30*24*time.Hour)
	compact := exampleRule("e-compact", "style", "a.compact", 5, "A long form of the rule.")
	compact.Rule.CompactText = "Short form."
	expired := exampleRule("e-expired", "style", "a.expired", 99, "An expired rule.")
	expired.ExpiresAt = &past
	expiring := exampleRule("e-expiring", "safety", "b.expiring", 1, "Expires soon.")
	expiring.ExpiresAt = &soon
	review := exampleRule("e-review", "safety", "b.review", 1, "Review this.")
	review.Rule.ReviewBy = "2026-11-30"
	review.ExpiresAt = &later
	wrong := exampleRule("e-wrong", "style", "a.wrong", 1, "Marked wrong.")
	wrong.Status = "wrong"
	wrong.Rule.SupersedeNote = "Not what the owner said."
	foreign := exampleRule("e-foreign", "style", "a.foreign", 50, "Another rulebook.")
	foreign.Rule.Rulebook = "other-book"
	entries := []proto.AssistantEntry{
		review, exampleRule("e-ungrouped", "", "z.none", 0, "No group."),
		exampleRule("e-low", "style", "a.low", 1, "Low priority."),
		exampleRule("e-high", "style", "a.high", 9, "High priority."),
		exampleRule("e-tie-b", "style", "a.tie", 3, "Tie, second id."),
		exampleRule("e-tie-a", "style", "a.tie", 3, "Tie, first id."),
		compact, expired, expiring, wrong, foreign,
		exampleRule("e-extra", "extra", "c.extra", 0, "A group the rulebook does not list."),
	}
	r := RenderRulebook(exampleRulebook(), entries, now)
	want := "# Example rules\n\nRead-only view.\n\n## style\n\n- High priority.\n- Short form.\n- Tie, first id.\n- Tie, second id.\n- Low priority.\n" +
		"\n## safety\n\n- Expires soon.\n- Review this.\n\n## extra\n\n- A group the rulebook does not list.\n\n## Other\n\n- No group.\n"
	if r.ActiveMarkdown != want {
		t.Fatalf("active markdown:\n%s\nwant:\n%s", r.ActiveMarkdown, want)
	}
	if r.ActiveCount != 9 || r.ActiveBytes != len(want) || r.ActiveLines != strings.Count(want, "\n") || len(r.ActiveSHA256) != 64 {
		t.Fatalf("counts: %+v", r)
	}
	if !slices.Equal(r.ExpiringSoon, []string{"e-expiring"}) || !slices.Equal(r.ReviewDue, []string{"e-review"}) {
		t.Fatalf("expiring %v, review %v", r.ExpiringSoon, r.ReviewDue)
	}
	if !strings.Contains(r.HistoryMarkdown, "- [expired] An expired rule. (key a.expired)") ||
		!strings.Contains(r.HistoryMarkdown, "- [wrong] Marked wrong. (key a.wrong): Not what the owner said.") ||
		strings.Contains(r.HistoryMarkdown+r.ActiveMarkdown, "Another rulebook") {
		t.Fatalf("history:\n%s", r.HistoryMarkdown)
	}
	slices.Reverse(entries)
	if again := RenderRulebook(exampleRulebook(), entries, now); again.ActiveSHA256 != r.ActiveSHA256 || again.HistoryMarkdown != r.HistoryMarkdown {
		t.Fatal("rendering depends on the input order")
	}
	empty := RenderRulebook(exampleRulebook(), nil, now)
	if empty.ActiveCount != 0 || empty.HistoryMarkdown != "" || empty.ExpiringSoon == nil || empty.ReviewDue == nil {
		t.Fatalf("empty: %+v", empty)
	}
}

func TestCleanRulebooks(t *testing.T) {
	out, err := cleanRulebooks([]assistantwire.RulebookConfig{{Slug: " example-book "}})
	if err != nil || out[0].Slug != "example-book" || out[0].Title != "example-book" {
		t.Fatalf("defaults: %+v %v", out, err)
	}
	for name, c := range map[string]assistantwire.RulebookConfig{
		"path slug":        {Slug: "../rules", Title: "x"},
		"upper slug":       {Slug: "Rules", Title: "x"},
		"path target":      {Slug: "ok", Title: "x", Materialize: assistantwire.RulebookMaterialize{Enabled: true, TargetSlug: "dir/file.md"}},
		"path machine":     {Slug: "ok", Title: "x", Materialize: assistantwire.RulebookMaterialize{MachineID: "a/b"}},
		"unknown role":     {Slug: "ok", Title: "x", Writers: assistantwire.RulebookWriters{Roles: []string{"anyone"}}},
		"empty leader":     {Slug: "ok", Title: "x", Audience: assistantwire.RulebookAudience{Roles: []string{"leader:"}}},
		"duplicate grp":    {Slug: "ok", Title: "x", Groups: []string{"a", "a"}},
		"negative limit":   {Slug: "ok", Title: "x", MaxLines: -1},
		"any not personal": {Slug: "ok", Title: "x", Scope: assistantwire.RulebookScope{Executor: "any"}},
	} {
		if _, err := cleanRulebooks([]assistantwire.RulebookConfig{c}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := cleanRulebooks([]assistantwire.RulebookConfig{{Slug: "a", Title: "x"}, {Slug: "a", Title: "y"}}); err == nil {
		t.Error("a slug listed twice was accepted")
	}
	b, _ := json.Marshal(exampleRulebook())
	for _, field := range []string{`"slug"`, `"title"`, `"groups"`, `"scope"`, `"audience"`, `"writers"`, `"header_notice"`, `"materialize"`} {
		if !strings.Contains(string(b), field) {
			t.Errorf("RulebookConfig JSON lacks %s: %s", field, b)
		}
	}
}

func TestRulebookScope(t *testing.T) {
	cfg := assistantwire.RulebookConfig{Scope: assistantwire.RulebookScope{Project: []string{"example-project"}, Personal: true}}
	got := rulebookScope(cfg, proto.AssistantEntryScope{})
	if got.Executor != "assistant" || !slices.Equal(got.Project, []string{"example-project"}) || !got.Personal {
		t.Fatalf("scope: %+v", got)
	}
	if rulebookRecordID("write", "ext-a", "key-1") != rulebookRecordID("write", "ext-a", "key-1") ||
		rulebookRecordID("write", "ext-a", "key-1") == rulebookRecordID("write", "ext-b", "key-1") ||
		rulebookRecordID("write", "ext-a", "") == rulebookRecordID("write", "ext-a", "") {
		t.Fatal("record ids: an idempotency key must be stable per extension, and a missing one random")
	}
}

// rulebookCall is an extension's managed call as the extension manager relays it.
func rulebookCall(t *testing.T, s *Service, ctx context.Context, method string, params any, out any) error {
	t.Helper()
	raw, _ := json.Marshal(params)
	res, ok, err := s.rulebooksRequest(ctx, method, raw)
	if !ok {
		t.Fatalf("%s not answered", method)
	}
	if err != nil {
		return err
	}
	b, err := rpc.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return json.Unmarshal(b, out)
}

func TestRulebookWriteWithdrawAndRead(t *testing.T) {
	database := todoTestDB(t)
	e := newTodoEnv(t, database)
	ctx := context.Background()
	e.f.setSessions("box", proto.Session{SessionID: "main-example", Assistant: true}, proto.Session{SessionID: "side-example", Assistant: true})
	if _, err := e.s.updateSettings(ctx, func(v *Settings) error {
		v.Main = "main-example"
		v.Rulebooks = []assistantwire.RulebookConfig{exampleRulebook()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := &entriesHub{fakeHub: e.f}
	e.s.hub = h
	agent := assistantwire.WithEntriesWriter(ctx, "example-extension", false)
	owner := assistantwire.WithEntriesWriter(ctx, "example-extension", true)
	rule := func(key, text string) proto.AssistantEntry {
		// The extension claims the owner's trust; the hub decides it.
		return proto.AssistantEntry{Type: "rule", Text: text, By: "user", Trust: "user_verbatim",
			Rule: &proto.AssistantEntryRule{Rulebook: "example-book", Key: key, Group: "style"}}
	}

	var list assistantwire.RulebooksListResult
	if err := rulebookCall(t, e.s, ctx, assistantwire.MethodAssistantRulebooksList, map[string]any{}, &list); err != nil || len(list.Rulebooks) != 1 || list.Rulebooks[0].Slug != "example-book" {
		t.Fatalf("list: %+v %v", list, err)
	}

	// E8: only rules of a rulebook the owner set up.
	var w assistantwire.EntriesWriteResult
	fact := rule("fact.key", "A fact.")
	fact.Type = "fact"
	for name, entry := range map[string]proto.AssistantEntry{"fact": fact, "unknown rulebook": func() proto.AssistantEntry {
		r := rule("x.key", "x")
		r.Rule.Rulebook = "not-set-up"
		return r
	}()} {
		if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: entry, CallerSession: "box/main-example"}, &w); rpcCode(err) != "permission_denied" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// No writer role and no owner token: refused. No extension at all: refused.
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be brief."), CallerSession: "side-example"}, &w); rpcCode(err) != "permission_denied" {
		t.Fatalf("side chat: %v", err)
	}
	if err := rulebookCall(t, e.s, ctx, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be brief."), CallerSession: "main-example"}, &w); rpcCode(err) != "permission_denied" {
		t.Fatalf("no extension: %v", err)
	}

	// The main conversation's write is the extension's, never the owner's.
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be brief."), CallerSession: "box/main-example", IdempotencyKey: "k1"}, &w); err != nil {
		t.Fatal(err)
	}
	if w.Entry.By != "enkeep" || w.Entry.Trust != "agent" || string(w.ID) != w.Entry.ID || w.HeadID != w.ID || !slices.Contains(w.Entry.Tag, "rulebook:example-book") {
		t.Fatalf("agent write: %+v", w)
	}
	first := w
	var dup assistantwire.EntriesWriteResult
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be brief."), CallerSession: "main-example", IdempotencyKey: "k1"}, &dup); err != nil || !dup.Deduplicated || dup.ID != first.ID {
		t.Fatalf("idempotent replay: %+v %v", dup, err)
	}
	// A second active entry for the key: conflict naming it.
	err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.tone", "Be very brief."), CallerSession: "main-example"}, &w)
	var re *rpc.Error
	var conflict assistantwire.EntriesConflict
	if !errors.As(err, &re) || re.Code != "conflict" || json.Unmarshal(re.Data, &conflict) != nil || conflict.ExistingID != first.ID || conflict.CurrentHeadID != first.ID {
		t.Fatalf("key conflict: %v", err)
	}

	// The owner's write on the app screen supersedes it and is the owner's own.
	next := rule("reply.tone", "Be brief and kind.")
	next.Supersedes = string(first.ID)
	if err := rulebookCall(t, e.s, owner, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: next, ExpectedHeadID: first.ID}, &w); err != nil {
		t.Fatal(err)
	}
	if w.Entry.By != "user" || w.Entry.Trust != "user_verbatim" || w.Entry.Source.UI != "example-extension" || w.Entry.Quote != "Be brief and kind." {
		t.Fatalf("owner write: %+v", w.Entry)
	}
	head := w.ID
	// A writer that read the old head gets the new one.
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.length", "x"), CallerSession: "main-example", ExpectedHeadID: first.ID}, &w); rpcCode(err) != "conflict" {
		t.Fatalf("stale head: %v", err)
	}

	// Withdraw: only a managed rule, with its writer; the event names the rulebook.
	var wd assistantwire.EntriesWithdrawResult
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWithdraw, assistantwire.EntriesWithdrawParams{ID: head, Status: "superseded", Reason: "No longer needed.", CallerSession: "main-example", ExpectedHeadID: head}, &wd); err != nil {
		t.Fatal(err)
	}
	if wd.Entry.Supersedes != string(head) || wd.Entry.Status != "superseded" || wd.Entry.Rule.SupersedeNote != "No longer needed." || wd.Entry.By != "enkeep" {
		t.Fatalf("withdraw: %+v", wd.Entry)
	}
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWithdraw, assistantwire.EntriesWithdrawParams{ID: head, Status: "wrong", Reason: "again", CallerSession: "main-example"}, &wd); rpcCode(err) != "conflict" {
		t.Fatalf("withdrawing twice: %v", err)
	}
	other := proto.AssistantEntry{ID: "entry-plain-rule", Type: "rule", Text: "An unmanaged rule.", Scope: proto.AssistantEntryScope{Executor: "system"}, By: "agent", Trust: "agent", Status: "active"}
	if _, err := database.AppendAssistantEntry(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWithdraw, assistantwire.EntriesWithdrawParams{ID: assistantwire.LedgerEntryID(other.ID), Status: "wrong", Reason: "x", CallerSession: "main-example"}, &wd); rpcCode(err) != "permission_denied" {
		t.Fatalf("unmanaged rule withdrawn: %v", err)
	}
	var statuses []string
	for _, ev := range h.events {
		if ev.Rulebook != "example-book" {
			t.Fatalf("event without its rulebook: %+v", ev)
		}
		statuses = append(statuses, ev.Status)
	}
	if !slices.Equal(statuses, []string{"active", "active", "superseded"}) {
		t.Fatalf("events: %v", statuses)
	}

	// rulebook_read: the main conversation reads the active rules and, on request, the history.
	if err := rulebookCall(t, e.s, agent, assistantwire.MethodAssistantEntriesWrite, assistantwire.EntriesWriteParams{Entry: rule("reply.length", "Keep replies short."), CallerSession: "main-example"}, &w); err != nil {
		t.Fatal(err)
	}
	read := func(args string) string {
		t.Helper()
		out, err := e.s.toolRulebookRead(ctx, "box", "main-example", json.RawMessage(args), time.Now())
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		return out
	}
	if out := read(`{}`); !strings.Contains(out, "- Keep replies short.") || strings.Contains(out, "Be brief") {
		t.Fatalf("markdown:\n%s", out)
	}
	if out := read(`{"rulebook":"example-book","include_history":true}`); !strings.Contains(out, "[superseded] Be brief and kind.") {
		t.Fatalf("history:\n%s", out)
	}
	var asEntries struct {
		Entries []proto.AssistantEntry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(read(`{"format":"entries","query":"SHORT"}`)), &asEntries); err != nil || len(asEntries.Entries) != 1 || asEntries.Entries[0].ID != string(w.ID) {
		t.Fatalf("entries: %+v %v", asEntries, err)
	}
	if out := read(`{"entry_id":"` + string(w.ID) + `"}`); !strings.Contains(out, `"key":"reply.length"`) {
		t.Fatalf("entry: %s", out)
	}
	if _, err := e.s.toolRulebookRead(ctx, "box", "main-example", json.RawMessage(`{"entry_id":"entry-plain-rule"}`), time.Now()); err == nil {
		t.Fatal("rulebook_read returned an unmanaged entry")
	}
	if _, err := e.s.toolRulebookRead(ctx, "box", "main-example", json.RawMessage(`{"rulebook":"not-set-up"}`), time.Now()); err == nil {
		t.Fatal("an unknown rulebook was read")
	}
}
