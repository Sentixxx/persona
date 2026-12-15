//persona:layer testkit
package ledgertest

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const cardDecisionDefaultTTL = 14 * 24 * time.Hour

func DecisionImageFiles(t *testing.T, root, encoded string) (path, bad, outside, escape string, data []byte) {
	t.Helper()
	path = filepath.Join(root, "private.png")
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	bad = filepath.Join(root, "bad.png")
	if err := os.WriteFile(bad, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	escape = filepath.Join(root, "escape.png")
	outside = filepath.Join(t.TempDir(), "outside.png")
	if err := os.WriteFile(outside, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, escape); err != nil {
		t.Fatal(err)
	}
	return
}

func PersistedCard(t *testing.T, todoID string, createdAt time.Time, record func(proto.Interaction, proto.Resolution) error, load func() (proto.AssistantEntriesResult, error)) {
	t.Helper()
	ix := proto.Interaction{
		ID:        "card-main-task",
		MachineID: "box",
		SessionID: "conv_main",
		ToolInput: json.RawMessage(`{"todo_id":"` + todoID + `"}`),
		Kind:      proto.IxQuestion,
		ToolName:  "ask_user",
		CreatedAt: createdAt,
		Questions: []proto.Question{{Question: "Merge PR #99 now?", Options: []proto.QuestionOption{{Label: "Merge"}, {Label: "Hold"}}}},
	}
	answer := proto.Resolution{Answers: map[string]string{"Merge PR #99 now?": "Merge"}}
	// Calling twice confirms deterministic TTL keeps idempotent replay intact.
	for range 2 {
		if err := record(ix, answer); err != nil {
			t.Fatal(err)
		}
	}
	out, err := load()
	if err != nil || len(out.Entries) != 1 {
		t.Fatalf("expected 1 card entry, got %+v %v", out, err)
	}
	got := out.Entries[0]
	if !reflect.DeepEqual(got.Scope.Project, []string{"proj-alpha"}) {
		t.Fatalf("Scope.Project = %v, want [proj-alpha]", got.Scope.Project)
	}
	wantExpires := createdAt.Add(cardDecisionDefaultTTL)
	if got.ExpiresAt == nil || !got.ExpiresAt.Equal(wantExpires) {
		t.Fatalf("ExpiresAt = %v, want %v", got.ExpiresAt, wantExpires)
	}
	if !slices.Contains(got.Tag, "todo:"+todoID) || !slices.Contains(got.Tag, "direction:conv_lead_a") {
		t.Fatalf("tags = %v, want todo:%s and direction:conv_lead_a", got.Tag, todoID)
	}
}

func CardScope(t *testing.T, scope func(proto.Interaction) ([]string, []string, *time.Time)) {
	t.Helper()
	createdAt := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	// 1. Main-chat card bound to a leader's todo inherits that leader's project, todo tag, direction tag, and 14d TTL.
	projects, tags, exp := scope(proto.Interaction{
		ID:        "ix-1",
		MachineID: "server",
		SessionID: "conv1",
		ToolInput: json.RawMessage(`{"todo_id":"todo_weather"}`),
		CreatedAt: createdAt,
	})
	if !reflect.DeepEqual(projects, []string{"天气-app"}) {
		t.Fatalf("projects = %v, want [天气-app]", projects)
	}
	if !slices.Contains(tags, "todo:todo_weather") || !slices.Contains(tags, "direction:conv_lead") {
		t.Fatalf("tags = %v, want todo:todo_weather and direction:conv_lead", tags)
	}
	if exp == nil || !exp.Equal(createdAt.Add(cardDecisionDefaultTTL)) {
		t.Fatalf("expiresAt = %v, want %v", exp, createdAt.Add(cardDecisionDefaultTTL))
	}

	// 2. Main-chat card for a project-less main task still carries todo tag and deterministic TTL so it cannot leak to other directions.
	projects2, tags2, exp2 := scope(proto.Interaction{
		ID:        "ix-2",
		MachineID: "server",
		SessionID: "conv1",
		ToolInput: json.RawMessage(`{"todo_id":"todo_noproj"}`),
		CreatedAt: createdAt,
	})
	if len(projects2) != 0 || !slices.Contains(tags2, "todo:todo_noproj") || exp2 == nil || !exp2.Equal(createdAt.Add(cardDecisionDefaultTTL)) {
		t.Fatalf("project-less task card meta = (%v, %v, %v)", projects2, tags2, exp2)
	}

	// 3. Direction-leader card without todo_id inherits leader direction tag and bound project.
	projects3, tags3, exp3 := scope(proto.Interaction{
		ID:        "ix-3",
		MachineID: "server",
		SessionID: "conv_lead",
		CreatedAt: createdAt,
	})
	if !reflect.DeepEqual(projects3, []string{"天气-app"}) || !slices.Contains(tags3, "direction:conv_lead") || exp3 == nil || !exp3.Equal(createdAt.Add(cardDecisionDefaultTTL)) {
		t.Fatalf("leader card meta = (%v, %v, %v)", projects3, tags3, exp3)
	}
}

func ScopedDecisions(t *testing.T, seed func([]proto.AssistantEntry), leader func() string, read func(bool) []prompts.RecoveryEntry) {
	t.Helper()
	const leaderDecisionsMaxCount = 12
	now := time.Now().UTC()
	staleAt := now.Add(-15 * 24 * time.Hour)
	seed([]proto.AssistantEntry{
		// Old unscoped global decision without standing tag -> must expire (>14d) in both leader and main snapshots.
		{ID: "d-stale-global", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "STALE_UNSCOPED_DECISION", Quote: "STALE_UNSCOPED_DECISION", At: staleAt, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		// Old explicitly marked standing rule -> must persist indefinitely.
		{ID: "d-standing", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "STANDING_GLOBAL_RULE", Quote: "STANDING_GLOBAL_RULE", At: staleAt, Tag: []string{"standing"}, Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		// Old project-scoped decision on conv_lead's project -> must expire (>14d).
		{ID: "d-stale-lead", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "STALE_LEADER_PROJECT_DECISION", Quote: "STALE_LEADER_PROJECT_DECISION", At: staleAt, Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"天气-app"}, Personal: true}},
		// Fresh task-specific card answered in main for a project-less main task -> must NOT leak to conv_lead.
		{ID: "d-main-task-card", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "MAIN_ONE_OFF_TASK_CARD", Quote: "Merge", At: now, Tag: []string{"todo:todo_noproj_other"}, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-main-task"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Personal: true}},
		// Fresh direction-tagged decision for another direction -> must NOT leak to conv_lead.
		{ID: "d-other-dir", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "OTHER_DIRECTION_DECISION", Quote: "Skip", At: now, Tag: []string{"direction:conv_other"}, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-other-dir"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Personal: true}},
		// Fresh decision linked to a completed todo on conv_lead's project -> must be filtered automatically.
		{ID: "d-done-todo", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "COMPLETED_TODO_DECISION", Quote: "Ship it", At: now, Tag: []string{"todo:todo_done"}, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-done"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Project: []string{"天气-app"}, Personal: true}},
		// Fresh decision linked to an open todo on conv_lead's project answered in main -> must appear in conv_lead.
		{ID: "d-open-todo", Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "OPEN_LEAD_TODO_DECISION", Quote: "Hold release", At: now, Tag: []string{"todo:todo_open_lead", "direction:conv_lead"}, Source: proto.AssistantEntrySource{Machine: "server", Session: "conv1", Card: "ix-open"}, Scope: proto.AssistantEntryScope{Executor: "system", Machine: []string{"server"}, Project: []string{"天气-app"}, Personal: true}},
	})

	leadGot := leader()
	for _, want := range []string{"STANDING_GLOBAL_RULE", "OPEN_LEAD_TODO_DECISION"} {
		if !strings.Contains(leadGot, want) {
			t.Errorf("leader decisions missing %q:\n%s", want, leadGot)
		}
	}
	for _, bad := range []string{"STALE_UNSCOPED_DECISION", "STALE_LEADER_PROJECT_DECISION", "MAIN_ONE_OFF_TASK_CARD", "OTHER_DIRECTION_DECISION", "COMPLETED_TODO_DECISION"} {
		if strings.Contains(leadGot, bad) {
			t.Errorf("leader decisions leaked %q:\n%s", bad, leadGot)
		}
	}

	// Main chat snapshot also expires stale unscoped decisions and completed-todo decisions, while keeping standing rules.
	mainEntries := read(true)
	var mainTexts []string
	for _, e := range mainEntries {
		mainTexts = append(mainTexts, e.Text)
	}
	mainJoined := strings.Join(mainTexts, "\n")
	for _, want := range []string{"STANDING_GLOBAL_RULE", "MAIN_ONE_OFF_TASK_CARD", "OPEN_LEAD_TODO_DECISION"} {
		if !strings.Contains(mainJoined, want) {
			t.Errorf("main decisions missing %q:\n%s", want, mainJoined)
		}
	}
	for _, bad := range []string{"STALE_UNSCOPED_DECISION", "STALE_LEADER_PROJECT_DECISION", "COMPLETED_TODO_DECISION"} {
		if strings.Contains(mainJoined, bad) {
			t.Errorf("main decisions leaked %q:\n%s", bad, mainJoined)
		}
	}

	// Count cap keeps at most leaderDecisionsMaxCount newest decisions even when byte budget has room.
	var many []proto.AssistantEntry
	for i := range leaderDecisionsMaxCount + 5 {
		many = append(many, proto.AssistantEntry{
			ID:     "d-cap-" + string(rune('a'+i)),
			Type:   "decision",
			By:     "user",
			Trust:  "user_verbatim",
			Status: "active",
			Text:   "CAP_ITEM_" + string(rune('A'+i)),
			Quote:  "CAP_ITEM_" + string(rune('A'+i)),
			At:     now.Add(time.Duration(i) * time.Second),
			Scope:  proto.AssistantEntryScope{Executor: "assistant", Personal: true},
		})
	}
	seed(many)
	capped := read(false)
	if len(capped) != leaderDecisionsMaxCount {
		t.Fatalf("capped decision count = %d, want %d", len(capped), leaderDecisionsMaxCount)
	}
	if !strings.Contains(capped[0].Text, "CAP_ITEM_Q") {
		t.Fatalf("expected newest entry first, got %q", capped[0].Text)
	}
}
