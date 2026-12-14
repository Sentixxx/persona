package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// selfCheckTestStore implements confirmationStore, northStarStore, modelUsageStore, and selfCheckSentAsUserArchiveStore
// in memory for deterministic self-check unit tests without requiring Postgres.
type selfCheckTestStore struct {
	*memStore
	confirmCounts  []db.ConfirmationCount
	confirmErr     error
	nsCards        []db.NorthStarCard
	nsErr          error
	modelUsage     map[string]db.ModelUsage
	sentAsUser     []db.SentAsUser
	cardSettingErr error
}

func (s *selfCheckTestStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	if s.cardSettingErr != nil && (key == cardLedgerKey || key == cardLedgerToldKey) {
		return false, s.cardSettingErr
	}
	return s.memStore.Setting(ctx, key, dst)
}

func (s *selfCheckTestStore) MarkConfirmationNotified(context.Context, string, time.Time, time.Time, string) error {
	return nil
}

func (s *selfCheckTestStore) MarkConfirmationAutoAuthorized(context.Context, string, time.Time, time.Time, string, string) error {
	return nil
}

func (s *selfCheckTestStore) ConfirmationCounts(context.Context, time.Time, time.Time) ([]db.ConfirmationCount, error) {
	if s.confirmErr != nil {
		return nil, s.confirmErr
	}
	return s.confirmCounts, nil
}

func (s *selfCheckTestStore) NorthStarCards(_ context.Context, since, until time.Time) ([]db.NorthStarCard, error) {
	if s.nsErr != nil {
		return nil, s.nsErr
	}
	// Mimic Postgres inclusive <= $2 filter on user_notified_at / auto_authorized_at so half-open tests verify the -1µs clamp.
	var out []db.NorthStarCard
	in := func(t *time.Time) bool { return t != nil && !t.Before(since) && !t.After(until) }
	for _, c := range s.nsCards {
		if in(c.UserNotifiedAt) || in(c.AutoAuthorizedAt) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *selfCheckTestStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return nil, nil
}

func (s *selfCheckTestStore) AddModelCall(context.Context, time.Time, db.ModelCall) error { return nil }

func (s *selfCheckTestStore) ModelUsageByPurpose(context.Context, time.Time, int) (map[string]db.ModelUsage, error) {
	return s.modelUsage, nil
}

func (s *selfCheckTestStore) SentAsUsersForArchive(_ context.Context, connector string, since, until time.Time) ([]db.SentAsUser, error) {
	var out []db.SentAsUser
	for _, row := range s.sentAsUser {
		if (connector == "" || row.Connector == connector) && !row.At.Before(since) && row.At.Before(until) {
			out = append(out, row)
		}
	}
	return out, nil
}

// selfCheckConfirmOnlyStore implements confirmationStore only (no northStarStore) to test the fallback path.
type selfCheckConfirmOnlyStore struct {
	*memStore
	confirmCounts []db.ConfirmationCount
}

func (s *selfCheckConfirmOnlyStore) MarkConfirmationNotified(context.Context, string, time.Time, time.Time, string) error {
	return nil
}

func (s *selfCheckConfirmOnlyStore) MarkConfirmationAutoAuthorized(context.Context, string, time.Time, time.Time, string, string) error {
	return nil
}

func (s *selfCheckConfirmOnlyStore) ConfirmationCounts(context.Context, time.Time, time.Time) ([]db.ConfirmationCount, error) {
	return s.confirmCounts, nil
}

// selfCheckTodoReloadStore exercises ensureTodosLoaded(ctx) from a durable store on fresh startup.
type selfCheckTodoReloadStore struct {
	*selfCheckTestStore
	todoStore
	supervisionStore
	todoRows []db.TodoRow
	supRows  []db.TodoSupervisionRow
	listErr  error
}

func (s *selfCheckTodoReloadStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.todoRows, nil
}

func (s *selfCheckTodoReloadStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}

func (s *selfCheckTodoReloadStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return nil, nil
}

func (s *selfCheckTodoReloadStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return s.supRows, nil
}

func (s *selfCheckTodoReloadStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}

func (s *selfCheckTodoReloadStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}

func makeSentRow(at time.Time, connector, action, chat, identity, throughKind, scenario, outcome string) db.SentAsUser {
	target, _ := json.Marshal(map[string]string{"chat": chat, "identity": identity})
	through, _ := json.Marshal(map[string]string{"kind": throughKind, "scenario": scenario, "outcome": outcome})
	return db.SentAsUser{
		At:         at,
		Connector:  connector,
		Action:     action,
		Target:     target,
		LetThrough: through,
	}
}

func answerOutboundPrepare(f *fakeHub, scopes map[string]assistantwire.InboxOutboundOption, errTargets map[string]error) {
	f.answerApp(AppInbox, assistantwire.InboxOutboundPrepare, func(raw json.RawMessage) (any, error) {
		var p assistantwire.InboxOutboundPrepareParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err, hasErr := errTargets[p.Target]; hasErr {
			return nil, err
		}
		opt, ok := scopes[p.Target]
		if !ok {
			return assistantwire.InboxOutboundPrepareResult{}, nil
		}
		return assistantwire.InboxOutboundPrepareResult{
			Options: []assistantwire.InboxOutboundOption{opt},
		}, nil
	})
}

func TestSelfCheckSummaryAnswersAllThreeQuestionsAndLocales(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	notifiedAt := now.Add(-2 * time.Hour)
	autoAt := now.Add(-3 * time.Hour)

	st := &selfCheckTestStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxQuestion, SessionTitle: "Worker A", UserNotified: 4},
			{MachineID: "box-1", SessionID: "s-2", Kind: proto.IxPermission, SessionTitle: "Persona", UserNotified: 3, AutoAuthorized: 2},
			{MachineID: "box-1", SessionID: "s-3", Kind: proto.IxPlan, SessionTitle: "Worker B", UserNotified: 1},
		},
		nsCards: []db.NorthStarCard{
			{ID: "c1", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "c2", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "c3", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "c4", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "c5", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "c6", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "c7", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "c8", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
			{ID: "c9", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
			{ID: "c10", Kind: proto.IxPlan, UserNotifiedAt: &notifiedAt},
			// Local probe in /tmp must be excluded from both counts and categories.
			{ID: "c-probe", Kind: proto.IxPermission, ToolName: "Bash", Cwd: "/tmp/probe-dir", UserNotifiedAt: &notifiedAt},
		},
		modelUsage: map[string]db.ModelUsage{
			"agent.title": {Calls: 15, Failures: 4}, // 26.7%
		},
		sentAsUser: []db.SentAsUser{
			// 3 manual bot-channel group approvals on oc_synthetic_bot_group without an existing rule -> MUST recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_synthetic_bot_group", "bot", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_synthetic_bot_group", "bot", "card", "assistant_message", "already_delivered"),
			makeSentRow(now.Add(-3*time.Hour), "larkcli", "message_send", "oc_synthetic_bot_group", "bot", "card", "assistant_message", "sent"),
			// 2 manual bot-channel approvals on oc_already_granted WITH existing standing rule -> MUST NOT recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_already_granted", "bot", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_already_granted", "bot", "card", "assistant_message", "sent"),
			// 4 manual send-as-user approvals -> MUST NEVER recommend auto-approval!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_synthetic_owner_chat", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_synthetic_owner_chat", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-3*time.Hour), "larkcli", "message_send", "oc_synthetic_owner_chat", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-4*time.Hour), "larkcli", "message_send", "oc_synthetic_owner_chat", "user", "card", "assistant_message", "sent"),
		},
	}

	// Pre-populate standing authorization for oc_already_granted.
	if err := st.PutSetting(ctx, standingAuthorizationsKey, StandingAuthorizations{
		Revision: 1,
		Authorizations: []StandingAuthorization{{
			ID:         "sa_existing_1",
			Actions:    []string{"send"},
			Reversible: true,
			Quote:      "Allow bot alerts to synthetic test group",
			Source:     "test-fixture",
			GrantedAt:  now.Add(-24 * time.Hour),
			Messages: &MessageAuthorization{
				Channel:  "larkcli",
				Target:   "oc_already_granted",
				Scenario: "assistant_message",
				Identity: "bot",
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	f := newFakeHub().withMachine()
	answerOutboundPrepare(f, map[string]assistantwire.InboxOutboundOption{
		"oc_synthetic_bot_group": {
			Connector: "larkcli",
			Identity:  connectorwire.OutboundIdentityBot,
			ChatScope: connectorwire.OutboundChatScopeGroup,
		},
		"oc_already_granted": {
			Connector: "larkcli",
			Identity:  connectorwire.OutboundIdentityBot,
			ChatScope: connectorwire.OutboundChatScopeGroup,
		},
	}, nil)
	s := newServiceOn(t, f, st)
	s.purposeHealth.now = func() time.Time { return now }

	// Trip kb.project circuit breaker (5/20 = 25%) with active fallback.
	kbKey := purposeHealthKey{Purpose: "kb.project", Provider: "launcher.flaky", Model: "weak-model"}
	for range 15 {
		s.purposeHealth.record(kbKey, nil, false, 0, false, nil)
	}
	for range 5 {
		s.purposeHealth.record(kbKey, context.DeadlineExceeded, false, 0, false, nil)
	}
	s.purposeHealth.noteFallbackRouted(kbKey, "launcher.stable/good-model", nil)

	// Record card ledger entries for today.
	s.countCard(ctx, now, cardCount{Source: cardAgentPermission, Category: cardCatNone, Owner: "lead-1", N: 3})
	s.countCard(ctx, now, cardCount{Source: cardDecisionDirection, Category: cardCatDirection, Owner: "lead-1", N: 2})
	s.countCard(ctx, now, cardCount{Source: cardAgentDone, Category: cardCatSubscribed, Owner: "lead-1", Held: 5})

	// Populate open supervised todos: 2 parked, 2 needs_user, 1 pending_review, 1 closed (excluded), 1 someday (excluded).
	doneAt := now.Add(-time.Hour)
	someday := now.Add(48 * time.Hour)
	s.todos.mu.Lock()
	s.todos.todos = map[string]*Todo{
		"t-park-1": {ID: "t-park-1", Title: "Waiting on CI mirror", UpdatedAt: now.Add(-6 * time.Hour),
			Supervision: &Supervision{State: reviewParked, UpdatedAt: now.Add(-6 * time.Hour)}},
		"t-park-2": {ID: "t-park-2", Title: "Waiting on vendor reply", UpdatedAt: now.Add(-2 * time.Hour),
			Supervision: &Supervision{State: reviewParked, UpdatedAt: now.Add(-2 * time.Hour)}},
		"t-need-1": {ID: "t-need-1", Title: "Choose release window", UpdatedAt: now.Add(-10 * time.Hour),
			Supervision: &Supervision{State: reviewNeedsUser, UpdatedAt: now.Add(-10 * time.Hour)}},
		"t-need-2": {ID: "t-need-2", Title: "Approve budget cap", UpdatedAt: now.Add(-4 * time.Hour),
			Supervision: &Supervision{State: reviewNeedsUser, UpdatedAt: now.Add(-4 * time.Hour)}},
		"t-pend-1": {ID: "t-pend-1", Title: "Under review", UpdatedAt: now.Add(-1 * time.Hour),
			Supervision: &Supervision{State: reviewPending, UpdatedAt: now.Add(-1 * time.Hour)}},
		"t-closed": {ID: "t-closed", Title: "Already done", DoneAt: &doneAt,
			Supervision: &Supervision{State: reviewParked}},
		"t-later": {ID: "t-later", Title: "Deferred", SomedayUntil: &someday,
			Supervision: &Supervision{State: reviewParked}},
	}
	s.todos.mu.Unlock()

	// Verify Q1, Q2, Q3 numbers and rendering across all 3 locales.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		rep := s.selfCheckAt(ctx, now, time.UTC, lang, 24)
		if !rep.Actionable() {
			t.Fatalf("[%s] expected report actionable", lang)
		}
		// Q1 assertions
		if rep.Interventions.Unknown || rep.Interventions.Manual != 8 || rep.Interventions.AutoAuthorized != 2 {
			t.Fatalf("[%s] Q1 interventions = %+v, want manual=8 auto=2", lang, rep.Interventions)
		}
		if rep.Interventions.CardsPushed != 5 || rep.Interventions.CardsHeld != 5 || rep.Interventions.CardBugs != 3 || rep.Interventions.TopCardBug != cardAgentPermission {
			t.Fatalf("[%s] Q1 card ledger = %+v", lang, rep.Interventions)
		}
		// Q2 assertions
		if len(rep.Hotspots.TopManualApprovals) == 0 || rep.Hotspots.TopManualApprovals[0].Category != "ask_user" || rep.Hotspots.TopManualApprovals[0].Manual != 4 {
			t.Fatalf("[%s] Q2 top manual approvals = %+v", lang, rep.Hotspots.TopManualApprovals)
		}
		if len(rep.Hotspots.FailingPurposes) < 2 || rep.Hotspots.FailingPurposes[0].Purpose != "kb.project" || rep.Hotspots.FailingPurposes[0].CircuitState != assistantwire.PurposeCircuitOpen {
			t.Fatalf("[%s] Q2 failing purposes = %+v", lang, rep.Hotspots.FailingPurposes)
		}
		if rep.Hotspots.StalledTasks.Total != 4 || rep.Hotspots.StalledTasks.Parked != 2 || rep.Hotspots.StalledTasks.NeedsUser != 2 || rep.Hotspots.StalledTasks.PendingReview != 1 {
			t.Fatalf("[%s] Q2 stalled = %+v", lang, rep.Hotspots.StalledTasks)
		}
		if rep.Hotspots.StalledTasks.Samples[0].TodoID != wireids.TodoID("t-need-1") {
			t.Fatalf("[%s] oldest stalled sample = %+v, want t-need-1", lang, rep.Hotspots.StalledTasks.Samples[0])
		}
		// Q3 assertions: bot group recommended, owner send-as-user NEVER recommended, existing rule NOT duplicated.
		var foundBot, foundModel, foundBugs, foundStalled bool
		for _, rec := range rep.Recommendations {
			if strings.Contains(rec.Target, "oc_synthetic_owner_chat") || strings.Contains(rec.Message, "oc_synthetic_owner_chat") {
				t.Fatalf("[%s] MUST NEVER recommend auto-rule for send-as-user target: %+v", lang, rec)
			}
			if strings.Contains(rec.Target, "oc_already_granted") || strings.Contains(rec.Message, "oc_already_granted") {
				t.Fatalf("[%s] duplicated already-granted standing authorization: %+v", lang, rec)
			}
			switch rec.Code {
			case assistantwire.SelfCheckRecStandingAuthBot:
				if rec.Target == "oc_synthetic_bot_group" && rec.Scenario == "assistant_message" && rec.Count == 3 {
					foundBot = true
				}
			case assistantwire.SelfCheckRecModelFallback:
				if rec.Target == "kb.project" {
					foundModel = true
				}
			case assistantwire.SelfCheckRecCardLedgerBugs:
				foundBugs = true
			case assistantwire.SelfCheckRecStalledBacklog:
				foundStalled = true
			}
		}
		if !foundBot || !foundModel || !foundBugs || !foundStalled {
			t.Fatalf("[%s] missing recommendations: bot=%v model=%v bugs=%v stalled=%v (all=%+v)",
				lang, foundBot, foundModel, foundBugs, foundStalled, rep.Recommendations)
		}
		// Verify zero untranslated keys or unexpanded placeholders.
		joined := strings.Join(rep.Lines, "\n")
		if strings.Contains(joined, "assistant-self_check.") || strings.Contains(joined, "assistant-outbound.") ||
			strings.Contains(joined, "{") || strings.Contains(joined, "}") {
			t.Fatalf("[%s] untranslated key or unexpanded placeholder in lines:\n%s", lang, joined)
		}
	}
}

func TestSelfCheckBotCandidateFailClosedChecksAndScenarioDifferentiation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	recalledAt := now.Add(-30 * time.Minute)

	recalled1 := makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_recalled_group", "bot", "card", "assistant_message", "sent")
	recalled1.RecalledAt = &recalledAt
	recalled2 := makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_recalled_group", "bot", "card", "assistant_message", "sent")
	recalled2.RecalledAt = &recalledAt

	st := &selfCheckTestStore{
		memStore: &memStore{},
		sentAsUser: []db.SentAsUser{
			// 1:1 bot_dm -> MUST NOT recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_bot_dm_chat", "bot", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_bot_dm_chat", "bot", "card", "assistant_message", "sent"),
			// 1:1 owner_dm -> MUST NOT recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_owner_dm_chat", "bot", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_owner_dm_chat", "bot", "card", "assistant_message", "sent"),
			// Visibility-excluded / disabled group -> MUST NOT recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_disabled_group", "bot", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_disabled_group", "bot", "card", "assistant_message", "sent"),
			// AppInbox prepare error -> fail-closed, MUST NOT recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_prepare_err_group", "bot", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_prepare_err_group", "bot", "card", "assistant_message", "sent"),
			// Unknown / unconfigured chat -> fail-closed, MUST NOT recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_unknown_group", "bot", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_unknown_group", "bot", "card", "assistant_message", "sent"),
			// Failed / pending sends -> MUST NOT recommend!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_failed_group", "bot", "card", "assistant_message", "failed_or_unknown"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_failed_group", "bot", "card", "assistant_message", "pending"),
			// Recalled messages -> MUST NOT recommend!
			recalled1,
			recalled2,
			// Valid verified group with BOTH assistant_message and inbox_reply -> MUST emit 2 DISTINCT recommendations!
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_dual_group", "bot", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_dual_group", "bot", "card", "assistant_message", "already_delivered"),
			makeSentRow(now.Add(-3*time.Hour), "larkcli", "message_send", "oc_dual_group", "bot", "card", "inbox_reply", "sent"),
			makeSentRow(now.Add(-4*time.Hour), "larkcli", "message_send", "oc_dual_group", "bot", "card", "inbox_reply", "sent"),
		},
	}

	f := newFakeHub().withMachine()
	answerOutboundPrepare(f, map[string]assistantwire.InboxOutboundOption{
		"oc_bot_dm_chat": {
			Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeBotDM,
		},
		"oc_owner_dm_chat": {
			Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeOwnerDM,
		},
		"oc_disabled_group": {
			Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup, Disabled: true,
		},
		"oc_failed_group": {
			Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
		},
		"oc_recalled_group": {
			Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
		},
		"oc_dual_group": {
			Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
		},
	}, map[string]error{
		"oc_prepare_err_group": errors.New("inbox unavailable"),
	})
	s := newServiceOn(t, f, st)

	rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	var botRecs []assistantwire.SelfCheckRecommendation
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecStandingAuthBot {
			botRecs = append(botRecs, rec)
		}
	}
	if len(botRecs) != 2 {
		t.Fatalf("expected exactly 2 verified bot group recommendations (both scenarios on oc_dual_group), got %+v", botRecs)
	}
	if botRecs[0].Target != "oc_dual_group" || botRecs[1].Target != "oc_dual_group" {
		t.Fatalf("unexpected non-group or unsafe target recommended: %+v", botRecs)
	}
	if botRecs[0].Scenario == botRecs[1].Scenario || botRecs[0].Message == botRecs[1].Message {
		t.Fatalf("dual-scenario recommendations were not differentiated: %+v", botRecs)
	}
}

func TestSelfCheckLoadsTodosFromStoreAndMarksUnknownOnError(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	// Subtest A: fresh service with s.todos.loaded == false loads parked/needs_user todos from store.
	reloadSt := &selfCheckTodoReloadStore{
		selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
		todoRows: []db.TodoRow{
			{ID: "t-db-park", Title: "Persisted parked task", CreatedAt: now.Add(-5 * time.Hour), UpdatedAt: now.Add(-5 * time.Hour)},
			{ID: "t-db-need", Title: "Persisted decision task", CreatedAt: now.Add(-8 * time.Hour), UpdatedAt: now.Add(-8 * time.Hour)},
		},
		supRows: []db.TodoSupervisionRow{
			{TodoID: "t-db-park", State: reviewParked},
			{TodoID: "t-db-need", State: reviewNeedsUser},
		},
	}
	s := newServiceOn(t, newFakeHub().withMachine(), reloadSt)
	if s.todos.loaded {
		t.Fatal("precondition: expected s.todos.loaded == false on fresh service")
	}
	rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	if rep.Hotspots.StalledTasks.Unknown || rep.Hotspots.StalledTasks.Total != 2 ||
		rep.Hotspots.StalledTasks.Parked != 1 || rep.Hotspots.StalledTasks.NeedsUser != 1 {
		t.Fatalf("expected 2 stalled todos loaded from store, got %+v", rep.Hotspots.StalledTasks)
	}

	// Subtest B: todo store error marks StalledTasks.Unknown == true and suppresses false healthy_day.
	errSt := &selfCheckTodoReloadStore{
		selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
		listErr:            errors.New("db connection refused"),
	}
	sErr := newServiceOn(t, newFakeHub().withMachine(), errSt)
	repErr := sErr.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	if !repErr.Hotspots.StalledTasks.Unknown {
		t.Fatalf("expected StalledTasks.Unknown on load error, got %+v", repErr.Hotspots.StalledTasks)
	}
	if repErr.Throughput == nil || repErr.Throughput.Efficiency == nil || !repErr.Throughput.Efficiency.Unknown {
		t.Fatal("unavailable task records must leave efficiency unknown")
	}
	for _, rec := range repErr.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecHealthyDay {
			t.Fatalf("must not claim healthy day when todo inventory is unknown: %+v", repErr.Recommendations)
		}
	}
	if !strings.Contains(strings.Join(repErr.Lines, "\n"), "todo inventory could not be loaded") {
		t.Fatalf("expected unknown stalled-tasks line, got:\n%s", strings.Join(repErr.Lines, "\n"))
	}
}

func TestSelfCheckHalfOpenWindowOver200ArchiveRowsAndProbeDirConsistency(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	atSince := since
	atUntil := now
	atMid := now.Add(-2 * time.Hour)

	// Build 250 archive rows (> 200 SentAsUserMost cap): 245 noise rows + 3 valid bot group rows at the tail + 2 at exact until (must be excluded!).
	sentRows := make([]db.SentAsUser, 0, 250)
	for i := range 245 {
		sentRows = append(sentRows, makeSentRow(since.Add(time.Duration(i)*time.Minute), "larkcli", "message_send",
			fmt.Sprintf("oc_single_%d", i), "bot", "card", "assistant_message", "sent"))
	}
	// Valid target beyond index 200: 1 at exact since (included), 1 mid-window (included), 1 at exact until (excluded -> count must be 2, not 3!).
	sentRows = append(sentRows,
		makeSentRow(atSince, "larkcli", "message_send", "oc_tail_group", "bot", "card", "assistant_message", "sent"),
		makeSentRow(atMid, "larkcli", "message_send", "oc_tail_group", "bot", "card", "assistant_message", "sent"),
		makeSentRow(atUntil, "larkcli", "message_send", "oc_tail_group", "bot", "card", "assistant_message", "sent"),
	)

	st := &selfCheckTestStore{
		memStore: &memStore{},
		nsCards: []db.NorthStarCard{
			// All manual cards are inside /tmp probeDir -> MUST yield Manual == 0 (never leaking probeDir count)!
			{ID: "p1", Kind: proto.IxPermission, ToolName: "Bash", Cwd: "/tmp/probe-1", UserNotifiedAt: &atMid},
			{ID: "p2", Kind: proto.IxPermission, ToolName: "Bash", Cwd: "/tmp/probe-2", UserNotifiedAt: &atMid},
			// 1 real auto-authorized card at exact since (INCLUDED) and 1 real manual card at exact until (EXCLUDED)!
			{ID: "real-auto", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &atSince},
			{ID: "at-until-excluded", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &atUntil},
		},
		sentAsUser: sentRows,
	}
	f := newFakeHub().withMachine()
	answerOutboundPrepare(f, map[string]assistantwire.InboxOutboundOption{
		"oc_tail_group": {
			Connector: "larkcli", Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
		},
	}, nil)
	s := newServiceOn(t, f, st)

	rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	if rep.Interventions.Manual != 0 || rep.Interventions.AutoAuthorized != 1 {
		t.Fatalf("probeDir & [since, until) boundary mismatch: got %+v, want manual=0 auto=1", rep.Interventions)
	}
	joined := strings.Join(rep.Lines, "\n")
	if strings.Contains(joined, "()") || strings.Contains(joined, "（）") {
		t.Fatalf("rendered empty parentheses in self-check output:\n%s", joined)
	}
	foundTail := false
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecStandingAuthBot && rec.Target == "oc_tail_group" {
			if rec.Count != 2 {
				t.Fatalf("oc_tail_group count = %d, want 2 (row at exact until must be excluded)", rec.Count)
			}
			foundTail = true
		}
	}
	if !foundTail {
		t.Fatalf("failed to find oc_tail_group past 200 rows: %+v", rep.Recommendations)
	}

	// Verify renderSelfCheckLines omits "()" even if Manual > 0 with empty ByCategory (plain fallback wording).
	plainRep := assistantwire.SelfCheckReport{
		WindowHours:   24,
		Interventions: assistantwire.SelfCheckInterventions{Manual: 3, AutoAuthorized: 1},
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		lines := renderSelfCheckLines(lang, plainRep)
		text := strings.Join(lines, "\n")
		if strings.Contains(text, "()") || strings.Contains(text, "（）") {
			t.Fatalf("[%s] empty parens rendered when ByCategory empty:\n%s", lang, text)
		}
	}
}

func TestSelfCheckPurposeAttributionAndCardLedgerReadError(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	st := &selfCheckTestStore{
		memStore:       &memStore{},
		cardSettingErr: errors.New("settings read failed"),
		modelUsage: map[string]db.ModelUsage{
			"kb.project":  {Calls: 20, Failures: 6}, // old pre-switch DB failures -> suppressed by healthy live window!
			"agent.title": {Calls: 20, Failures: 5}, // live closed has 1/3 -> adopts DB totals WITHOUT blaming new provider!
		},
	}
	s := newServiceOn(t, newFakeHub().withMachine(), st)
	s.purposeHealth.now = func() time.Time { return now }

	// kb.project switched to healthy new provider and completed 10/10 successes.
	kbNew := purposeHealthKey{Purpose: "kb.project", Provider: "launcher.new-good", Model: "m-good"}
	for range 10 {
		s.purposeHealth.record(kbNew, nil, false, 0, false, nil)
	}
	// agent.title has a small closed window (1/3) on launcher.new-title while DB has larger historical totals.
	titleNew := purposeHealthKey{Purpose: "agent.title", Provider: "launcher.new-title", Model: "m-title"}
	s.purposeHealth.record(titleNew, nil, false, 0, false, nil)
	s.purposeHealth.record(titleNew, nil, false, 0, false, nil)
	s.purposeHealth.record(titleNew, errors.New("transient"), false, 0, false, nil)

	rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	if !rep.Interventions.CardsUnknown {
		t.Fatalf("expected CardsUnknown == true on card ledger store error: %+v", rep.Interventions)
	}
	if !strings.Contains(strings.Join(rep.Lines, "\n"), "Card ledger: could not be read") {
		t.Fatalf("missing unknown card ledger line:\n%s", strings.Join(rep.Lines, "\n"))
	}
	for _, fp := range rep.Hotspots.FailingPurposes {
		if fp.Purpose == "kb.project" {
			t.Fatalf("healthy switched kb.project was polluted by stale pre-switch DB failures: %+v", fp)
		}
		if fp.Purpose == "agent.title" && (fp.Provider != "" || fp.Model != "") {
			t.Fatalf("cross-provider DB totals misattributed to new provider/model: %+v", fp)
		}
	}
}

func TestSelfCheckNeverRecommendsSendAsUserAutoRule(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	notifiedAt := now.Add(-1 * time.Hour)

	st := &selfCheckTestStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxPermission, SessionTitle: "Persona", UserNotified: 5},
		},
		nsCards: []db.NorthStarCard{
			{ID: "u1", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "u2", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "u3", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "u4", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
			{ID: "u5", Kind: proto.IxPermission, ToolName: "message_send", UserNotifiedAt: &notifiedAt},
		},
		sentAsUser: []db.SentAsUser{
			makeSentRow(now.Add(-1*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-2*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-3*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-4*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
			makeSentRow(now.Add(-5*time.Hour), "larkcli", "message_send", "oc_owner_only", "user", "card", "assistant_message", "sent"),
		},
	}
	s := newServiceOn(t, newFakeHub().withMachine(), st)

	rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	if rep.Interventions.Manual != 5 {
		t.Fatalf("manual = %d, want 5", rep.Interventions.Manual)
	}
	if len(rep.Recommendations) != 1 || rep.Recommendations[0].Code != assistantwire.SelfCheckRecKeepManualBoundary {
		t.Fatalf("recommendations = %+v, want single keep_manual_boundary", rep.Recommendations)
	}
}

func TestSelfCheckHealthyZeroInterventionDay(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	autoAt := now.Add(-2 * time.Hour)

	st := &selfCheckTestStore{
		memStore: &memStore{},
		nsCards: []db.NorthStarCard{
			{ID: "a1", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
			{ID: "a2", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
			{ID: "a3", Kind: proto.IxPermission, ToolName: "message_send", AutoAuthorizedAt: &autoAt},
		},
	}
	s := newServiceOn(t, newFakeHub().withMachine(), st)

	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		rep := s.selfCheckAt(ctx, now, time.UTC, lang, 24)
		if rep.Actionable() {
			t.Fatalf("[%s] healthy zero-intervention day should not be actionable", lang)
		}
		if rep.Interventions.Manual != 0 || rep.Interventions.AutoAuthorized != 3 {
			t.Fatalf("[%s] interventions = %+v", lang, rep.Interventions)
		}
		if len(rep.Recommendations) != 1 || rep.Recommendations[0].Code != assistantwire.SelfCheckRecHealthyDay {
			t.Fatalf("[%s] recommendations = %+v, want healthy_day", lang, rep.Recommendations)
		}
	}
}

func selfCheckMetricsHub() *fakeHub {
	hub := newFakeHub().withMachine()
	hub.ownModels = true
	return hub
}

func TestSelfCheckHTTPEfficiencyAndInstructionBloatIntegration(t *testing.T) {
	now := time.Now().UTC()
	done := now.Add(-time.Hour)
	notes := strings.Repeat("private-note-marker\n", 1400)
	hub := selfCheckMetricsHub()
	hub.settings = &Settings{Notes: &notes}
	store := &selfCheckThroughputTestStore{
		selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
		usageRows:          []throughputUsageSample{{At: done, Machine: "server", Agent: "claude", Input: 3500, Requests: 10}},
	}
	service := newServiceOn(t, hub, store)
	service.todos.mu.Lock()
	service.todos.loaded = true
	service.todos.todos = map[string]*Todo{
		"done":      {ID: "done", DoneAt: &done, PRURL: "https://github.com/org/app/pull/42"},
		"cancelled": {ID: "cancelled", DoneAt: &done, DoneBy: db.DoneByCancelled},
		"failed":    {ID: "failed", DoneAt: &done, StartError: "failed"},
	}
	service.todos.mu.Unlock()
	rec := request(service, http.MethodGet, "/api/v1/assistant/self-check", "")
	var report assistantwire.SelfCheckReport
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &report) != nil || report.Throughput == nil {
		t.Fatalf("missing self-check report, HTTP %d", rec.Code)
	}
	eff := report.Throughput.Efficiency
	if eff == nil || !eff.AutoReviewUnknown || eff.TodosCompleted24h != 1 || eff.PRDeliverables7d != 1 || eff.TokensPerCompletedTodo7d != 3500 {
		t.Fatalf("unexpected efficiency %+v", eff)
	}
	if report.Actionable() || report.InstructionBloat == nil || report.InstructionBloat.CriticalCount != 1 ||
		len(report.Recommendations) != 2 || report.Recommendations[0].Code != assistantwire.SelfCheckRecHealthyDay ||
		report.Recommendations[1].Code != assistantwire.SelfCheckRecInstructionBloat {
		t.Fatalf("observations changed self-check decisions: %+v", report.Recommendations)
	}
	if strings.Contains(rec.Body.String(), "private-note-marker") || strings.Contains(rec.Body.String(), "github.com") {
		t.Fatal("self-check exposed notes or delivery URLs")
	}
	service.todos.mu.Lock()
	service.todos.todos["done"].Supervision = &Supervision{AutoReview: &AutoReview{State: autoClean, StartedAt: done}}
	service.todos.mu.Unlock()
	eff = collectSelfCheckEfficiency(context.Background(), service, now.Add(-7*24*time.Hour), now.Add(-24*time.Hour), now, 3500, false)
	if eff.AutoReviewUnknown || eff.AutoReviewClean7d != 1 || eff.AutoReviewCleanRate7d != 1 {
		t.Fatalf("independent review not counted: %+v", eff)
	}
}

func TestSelfCheckProjectInstructionsRequireReachableExactFolder(t *testing.T) {
	ctx := context.Background()
	service := newTestService(t, selfCheckMetricsHub())
	devs := newFleetDevs()
	service.devs = devs
	_, err := service.projectStore().CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "work", Status: "active", Signals: assistantwire.ProjectSignals{Folders: []assistantwire.ProjectFolder{
			{MachineID: "workstation", Pattern: "/repo"},
			{MachineID: "workstation", Pattern: "/wild/*"},
			{MachineID: "workstation", Pattern: "/repo/../other"},
			{MachineID: "offline", Pattern: "/repo"},
			{Pattern: "/unknown"},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	report := collectSelfCheckInstructionBloat(ctx, service)
	if report == nil || report.RepoFilesChecked != 0 || report.RepoFilesSkipped != 2 {
		t.Fatalf("no device roster: %+v", report)
	}
	devs.add("offline", "Offline").away = true
	node := devs.add("workstation", "Workstation")
	node.call = func(method string, params json.RawMessage) (any, error) {
		if method != selfCheckMethodFsStat || !strings.Contains(string(params), `"/repo/AGENTS.md"`) ||
			!strings.Contains(string(params), `"/repo/CLAUDE.md"`) {
			t.Fatalf("unexpected instruction probe %s %s", method, params)
		}
		return map[string]any{"stats": []map[string]any{
			{"path": "/repo/AGENTS.md", "kind": "file", "size": 8 << 20},
			{"path": "/repo/CLAUDE.md", "kind": "missing"},
		}}, nil
	}
	report = collectSelfCheckInstructionBloat(ctx, service)
	if report == nil || report.RepoFilesChecked != 1 || report.RepoFilesSkipped != 1 || report.CriticalCount != 1 {
		t.Fatalf("expected only a size check for the large instruction file: %+v", report)
	}
}

func TestSelfCheckUnknownStoreHonestyAndConfirmOnlyFallback(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	s := newServiceOn(t, newFakeHub().withMachine(), &memStore{})

	rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	if !rep.Interventions.Unknown {
		t.Fatalf("expected unknown confirmation state on store without confirmationStore: %+v", rep.Interventions)
	}
	for _, rec := range rep.Recommendations {
		if rec.Code == assistantwire.SelfCheckRecHealthyDay {
			t.Fatalf("must not claim healthy day when confirmation counts are unknown: %+v", rep.Recommendations)
		}
	}

	// Confirm-only store (no northStarStore) falls back cleanly to ConfirmationCounts.
	sConf := newServiceOn(t, newFakeHub().withMachine(), &selfCheckConfirmOnlyStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxQuestion, UserNotified: 2, AutoAuthorized: 1},
		},
	})
	repConf := sConf.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
	if repConf.Interventions.Unknown || repConf.Interventions.Manual != 2 || repConf.Interventions.AutoAuthorized != 1 {
		t.Fatalf("confirm-only fallback = %+v, want manual=2 auto=1", repConf.Interventions)
	}
}

func TestSelfCheckHTTPRouteBriefingAndCardLedgerIntegration(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	notifiedAt := now.Add(-1 * time.Hour)
	st := &selfCheckTestStore{
		memStore: &memStore{},
		confirmCounts: []db.ConfirmationCount{
			{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxQuestion, UserNotified: 2},
		},
		nsCards: []db.NorthStarCard{
			{ID: "h1", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
			{ID: "h2", Kind: proto.IxQuestion, ToolName: "ask_user", UserNotifiedAt: &notifiedAt},
		},
	}
	s, f := newQuietServiceOn(t, st)

	// Add 1 stalled parked todo and 1 tripped background purpose.
	s.todos.mu.Lock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos["t-stalled"] = &Todo{
		ID: "t-stalled", Title: "Blocked migration", UpdatedAt: now.Add(-3 * time.Hour),
		Supervision: &Supervision{State: reviewParked, UpdatedAt: now.Add(-3 * time.Hour)},
	}
	s.todos.mu.Unlock()
	kbKey := purposeHealthKey{Purpose: "kb.project", Provider: "launcher.p1", Model: "m1"}
	for range 7 {
		s.purposeHealth.record(kbKey, nil, false, 0, false, nil)
	}
	for range 3 {
		s.purposeHealth.record(kbKey, context.DeadlineExceeded, false, 0, false, nil)
	}

	// 1. HTTP route: full role gets 200 JSON in requested locale; invalid hours gets 400; guest gets 403.
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check?hours=24&lang=zh-Hans", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET self-check = %d: %s", w.Code, w.Body.String())
	}
	var got assistantwire.SelfCheckReport
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode self-check: %v", err)
	}
	if got.Language != string(i18n.ZhHans) || got.Interventions.Manual != 2 || got.Hotspots.StalledTasks.Parked != 1 || len(got.Hotspots.FailingPurposes) != 1 {
		t.Fatalf("unexpected HTTP report: %+v", got)
	}

	wBad := httptest.NewRecorder()
	s.ServeHTTP(wBad, httptest.NewRequest("GET", "/api/v1/assistant/self-check?hours=999", nil))
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid hours = %d, want 400", wBad.Code)
	}

	rGuest := httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil)
	rGuest.Header.Set(RoleHeader, "guest")
	wGuest := httptest.NewRecorder()
	s.ServeHTTP(wGuest, rGuest)
	if wGuest.Code != http.StatusForbidden {
		t.Fatalf("guest GET self-check = %d, want 403", wGuest.Code)
	}

	// 2. Daily briefing port includes concise self-check highlights for tripped model & stalled tasks.
	conf := (briefTaskPort{s: s}).Confirmations(ctx, now, time.UTC, string(i18n.En))
	joinedConf := strings.Join(conf.Lines, "\n")
	if !strings.Contains(joinedConf, "kb.project") || !strings.Contains(joinedConf, "Stalled tasks: 1") {
		t.Fatalf("briefing confirmation lines missing self-check highlights:\n%s", joinedConf)
	}

	// 3. reportCardLedger delivers the self-check quietly to the main conversation without pushing to the phone.
	pushesBefore := len(f.pushed())
	loc := s.location(ctx)
	today := now.In(loc)
	s.reportCardLedger(ctx, time.Date(today.Year(), today.Month(), today.Day(), 23, 30, 0, 0, loc))
	kept := laterFor(s, "conv1")
	if len(kept) != 1 || !kept[0].Internal {
		t.Fatalf("expected 1 internal quiet relay in main conversation, got %+v", kept)
	}
	if !strings.Contains(kept[0].Text, "kb.project") {
		t.Fatalf("reportCardLedger omitted self-check summary:\n%s", kept[0].Text)
	}
	if len(f.pushed()) != pushesBefore {
		t.Fatal("reportCardLedger with self-check pushed to phone")
	}
}

type throughputUsageSample struct {
	At         time.Time
	Machine    string
	Agent      string
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
	Requests   int
}

// selfCheckThroughputTestStore simulates Postgres UsageSpans (width_bucket semantics),
// WorkEventsBetween, NorthStarCards, and ConfirmationCounts in memory while counting query calls.
type selfCheckThroughputTestStore struct {
	*selfCheckTestStore
	usageRows       []throughputUsageSample
	usageMachineErr error
	usageAgentErr   error
	workEvents      []db.WorkEvent
	workEventsErr   error

	usageCalls      atomic.Int32
	workEventCalls  atomic.Int32
	northStarCalls  atomic.Int32
	lastUsageBounds []time.Time
}

func (s *selfCheckThroughputTestStore) NorthStarCards(ctx context.Context, since, until time.Time) ([]db.NorthStarCard, error) {
	s.northStarCalls.Add(1)
	return s.selfCheckTestStore.NorthStarCards(ctx, since, until)
}

func (s *selfCheckThroughputTestStore) UsageSpans(_ context.Context, bounds []time.Time, by db.UsageBy) ([]db.UsageSpan, error) {
	s.usageCalls.Add(1)
	if by == db.UsageByMachine {
		s.lastUsageBounds = slices.Clone(bounds)
	}
	if by == db.UsageByMachine && s.usageMachineErr != nil {
		return nil, s.usageMachineErr
	}
	if by == db.UsageByAgent && s.usageAgentErr != nil {
		return nil, s.usageAgentErr
	}
	if len(bounds) < 2 {
		return nil, nil
	}
	type key struct {
		span    int
		machine string
		agent   string
	}
	agg := map[key]*db.UsageSpan{}
	start, end := bounds[0], bounds[len(bounds)-1]
	for _, r := range s.usageRows {
		if r.At.Before(start) || !r.At.Before(end) {
			continue
		}
		// Match Postgres width_bucket(ts, bounds) - 1 over strictly increasing bounds.
		idx := sort.Search(len(bounds), func(i int) bool { return bounds[i].After(r.At) }) - 1
		if idx < 0 || idx >= len(bounds)-1 {
			continue
		}
		k := key{span: idx}
		switch by {
		case db.UsageByMachine:
			k.machine = r.Machine
		case db.UsageByAgent:
			k.agent = r.Agent
		}
		sp := agg[k]
		if sp == nil {
			sp = &db.UsageSpan{Span: idx, Machine: k.machine, Agent: k.agent}
			agg[k] = sp
		}
		sp.Input += r.Input
		sp.CacheWrite += r.CacheWrite
		sp.CacheRead += r.CacheRead
		sp.Output += r.Output
		sp.Requests += r.Requests
	}
	out := make([]db.UsageSpan, 0, len(agg))
	for _, sp := range agg {
		out = append(out, *sp)
	}
	slices.SortFunc(out, func(a, b db.UsageSpan) int {
		return cmp.Or(cmp.Compare(a.Span, b.Span), cmp.Compare(a.Machine, b.Machine), cmp.Compare(a.Agent, b.Agent))
	})
	return out, nil
}

func (s *selfCheckThroughputTestStore) WorkEventsBetween(_ context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error) {
	s.workEventCalls.Add(1)
	if s.workEventsErr != nil {
		return nil, s.workEventsErr
	}
	out := []db.WorkEvent{}
	for _, e := range s.workEvents {
		if e.At.Before(since) || e.At.After(until) {
			continue
		}
		if len(kinds) > 0 && !slices.Contains(kinds, e.Kind) {
			continue
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b db.WorkEvent) int { return a.At.Compare(b.At) })
	return out, nil
}

type selfCheckThroughputDevices struct {
	*fakeDevices
	machines []devices.Summary
	sessions map[string][]proto.Session
	shown    map[string]devices.Shown
}

func (d *selfCheckThroughputDevices) List() []devices.Summary {
	return d.machines
}

func (d *selfCheckThroughputDevices) Summary(id string) (devices.Summary, bool) {
	for _, m := range d.machines {
		if m.ID == id {
			return m, true
		}
	}
	return devices.Summary{}, false
}

func (d *selfCheckThroughputDevices) Shown(id string) (devices.Shown, bool) {
	if sh, ok := d.shown[id]; ok {
		return sh, true
	}
	if _, ok := d.Summary(id); ok {
		return devices.Shown{Listed: true}, true
	}
	return devices.Shown{}, false
}

func (d *selfCheckThroughputDevices) Sessions(id string) ([]proto.Session, bool) {
	list, ok := d.sessions[id]
	if !ok {
		return nil, false
	}
	return slices.Clone(list), true
}

func (d *selfCheckThroughputDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.sessions[id]
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}

type selfCheckHiddenDirs struct {
	rules map[string][]proto.HiddenAgentDir
	homes map[string]string
}

func (h *selfCheckHiddenDirs) HiddenAgentDirs(_ context.Context, id string) ([]proto.HiddenAgentDir, string, error) {
	return h.rules[id], h.homes[id], nil
}

func (h *selfCheckHiddenDirs) EditHiddenAgentDirs(_ context.Context, id string, edit func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error) {
	next, err := edit(h.rules[id])
	if err != nil {
		return nil, err
	}
	if h.rules == nil {
		h.rules = map[string][]proto.HiddenAgentDir{}
	}
	h.rules[id] = next
	return next, nil
}

func approxEqual(a, b, eps float64) bool {
	return math.Abs(a-b) <= eps
}

func TestSelfCheckThroughputTokenAggregationSortingAndTopLimit(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC)

	var rows []throughputUsageSample
	var wantTotal24h, wantTotal7d int64
	var wantTurns24h, wantTurns7d int64

	// 20 machines (> Top 16 cap), with deliberate tie on 7d tokens between node-02 and node-03
	// broken by 24h tokens desc, and tie on both 7d & 24h between node-04 and node-05 broken by ID asc.
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("node-%02d", i)
		tok7dOnly := int64((21 - i) * 1000)
		tok24h := int64((21 - i) * 100)
		switch i {
		case 2:
			tok7dOnly, tok24h = 15000, 4000 // 7d=19000, 24h=4000
		case 3:
			tok7dOnly, tok24h = 16000, 3000 // 7d=19000, 24h=3000 (loses to node-02 on 24h)
		case 4:
			tok7dOnly, tok24h = 15000, 2000 // 7d=17000, 24h=2000 (beats node-05 by ID asc)
		case 5:
			tok7dOnly, tok24h = 15000, 2000 // 7d=17000, 24h=2000
		}
		agent := fmt.Sprintf("engine-%02d", i)
		switch i {
		case 1:
			agent = "Claude" // case-normalized to "claude"
		case 20:
			agent = "  " // blank normalized to "unknown"
		}
		// Inside [until-7d, until-24h)
		rows = append(rows, throughputUsageSample{
			At: now.Add(-48 * time.Hour), Machine: id, Agent: agent,
			Input: tok7dOnly / 2, Output: tok7dOnly - tok7dOnly/2, Requests: 10,
		})
		// Inside [until-24h, until)
		rows = append(rows, throughputUsageSample{
			At: now.Add(-2 * time.Hour), Machine: id, Agent: agent,
			CacheRead: tok24h, Requests: 5,
		})
		wantTotal7d += tok7dOnly + tok24h
		wantTotal24h += tok24h
		wantTurns7d += 15
		wantTurns24h += 5
	}
	// Rows strictly outside [until-7d, until) MUST be excluded.
	rows = append(rows,
		throughputUsageSample{At: now.Add(-7*24*time.Hour - time.Minute), Machine: "node-old", Agent: "claude", Input: 999999, Requests: 99},
		throughputUsageSample{At: now, Machine: "node-exact-until", Agent: "claude", Input: 888888, Requests: 88},
	)

	st := &selfCheckThroughputTestStore{
		selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
		usageRows:          rows,
	}
	devs := &selfCheckThroughputDevices{
		fakeDevices: &fakeDevices{},
		machines: []devices.Summary{
			{ID: "node-01", Name: "Primary Box", Online: true, Reachable: true},
			{ID: "node-02", Name: "Runner Alpha", Online: true, Reachable: true},
		},
	}
	f := selfCheckMetricsHub()
	s := newServiceOnOpts(t, f, st, Options{Devices: devs})

	// Run multiple times to confirm zero map-iteration nondeterminism.
	var firstBytes []byte
	for iter := range 5 {
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatalf("iter %d: expected non-nil Throughput", iter)
		}
		if tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("iter %d: expected all sub-sources known, got %+v", iter, tp)
		}
		if tp.TotalTokens24h != wantTotal24h || tp.TotalTokens7d != wantTotal7d {
			t.Fatalf("iter %d: tokens 24h=%d (want %d) 7d=%d (want %d)", iter, tp.TotalTokens24h, wantTotal24h, tp.TotalTokens7d, wantTotal7d)
		}
		if tp.AvgDailyTokens7d != wantTotal7d/7 {
			t.Fatalf("iter %d: avg_daily_tokens_7d=%d, want %d", iter, tp.AvgDailyTokens7d, wantTotal7d/7)
		}
		if tp.TotalTurns24h != wantTurns24h || tp.TotalTurns7d != wantTurns7d {
			t.Fatalf("iter %d: turns 24h=%d (want %d) 7d=%d (want %d)", iter, tp.TotalTurns24h, wantTurns24h, tp.TotalTurns7d, wantTurns7d)
		}
		if len(tp.ByMachine) != selfCheckThroughputTopLimit {
			t.Fatalf("iter %d: len(by_machine)=%d, want cap %d", iter, len(tp.ByMachine), selfCheckThroughputTopLimit)
		}
		if len(tp.ByEngine) != selfCheckThroughputTopLimit {
			t.Fatalf("iter %d: len(by_engine)=%d, want cap %d", iter, len(tp.ByEngine), selfCheckThroughputTopLimit)
		}
		if tp.ByMachine[0].MachineID != wireids.MachineID("node-01") || tp.ByMachine[0].MachineName != "Primary Box" {
			t.Fatalf("iter %d: by_machine[0]=%+v, want node-01 / Primary Box", iter, tp.ByMachine[0])
		}
		if tp.ByMachine[1].MachineID != wireids.MachineID("node-02") || tp.ByMachine[2].MachineID != wireids.MachineID("node-03") {
			t.Fatalf("iter %d: 24h tie-break failed: [1]=%+v [2]=%+v", iter, tp.ByMachine[1], tp.ByMachine[2])
		}
		if tp.ByMachine[3].MachineID != wireids.MachineID("node-04") || tp.ByMachine[4].MachineID != wireids.MachineID("node-05") {
			t.Fatalf("iter %d: name tie-break failed: [3]=%+v [4]=%+v", iter, tp.ByMachine[3], tp.ByMachine[4])
		}
		if tp.ByEngine[0].Engine != "claude" {
			t.Fatalf("iter %d: normalized engine[0]=%q, want claude", iter, tp.ByEngine[0].Engine)
		}
		// Verify zero-intervention healthy day stays non-actionable even with heavy throughput!
		if rep.Actionable() {
			t.Fatalf("iter %d: observational throughput MUST NOT make healthy report actionable", iter)
		}
		raw, err := json.Marshal(tp)
		if err != nil {
			t.Fatalf("iter %d: marshal throughput: %v", iter, err)
		}
		if iter == 0 {
			firstBytes = raw
		} else if string(raw) != string(firstBytes) {
			t.Fatalf("iter %d: nondeterministic throughput JSON:\nfirst=%s\ncurr =%s", iter, firstBytes, raw)
		}
	}
}

func TestSelfCheckThroughputDayNightBoundariesAcrossTimezones(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name string
		tz   string
	}{
		{name: "Asia/Shanghai (UTC+8)", tz: "Asia/Shanghai"},
		{name: "America/Los_Angeles (UTC-8)", tz: "America/Los_Angeles"},
		{name: "Asia/Kolkata (UTC+5:30)", tz: "Asia/Kolkata"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.tz)
			if err != nil {
				t.Fatalf("load tz %s: %v", tc.tz, err)
			}
			// Anchor at 2026-12-02 12:37:19 local (non-whole-hour boundary to exercise partial-hour spans).
			now := time.Date(2026, 12, 2, 12, 37, 19, 0, loc)

			// 4 exact boundary samples inside the trailing 24h window:
			//   - 2026-12-01 22:59 local -> DAY
			//   - 2026-12-01 23:00 local -> NIGHT
			//   - 2026-12-02 08:59 local -> NIGHT
			//   - 2026-12-02 09:00 local -> DAY
			// Plus 2 samples in [until-7d, until-24h) to verify 7d vs 24h separation:
			//   - 2026-11-28 15:00 local -> DAY (7d only)
			//   - 2026-11-28 03:00 local -> NIGHT (7d only)
			rows := []throughputUsageSample{
				{At: time.Date(2026, 12, 1, 22, 59, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 100, Requests: 1},
				{At: time.Date(2026, 12, 1, 23, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 200, Requests: 2},
				{At: time.Date(2026, 12, 2, 8, 59, 0, 0, loc), Machine: "m1", Agent: "codex", Input: 400, Requests: 4},
				{At: time.Date(2026, 12, 2, 9, 0, 0, 0, loc), Machine: "m1", Agent: "codex", Input: 300, Requests: 3},
				// 7d-only
				{At: time.Date(2026, 11, 28, 15, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
				{At: time.Date(2026, 11, 28, 3, 0, 0, 0, loc), Machine: "m1", Agent: "claude", Input: 1500, Requests: 15},
			}

			st := &selfCheckThroughputTestStore{
				selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
				usageRows:          rows,
			}
			s := newServiceOn(t, selfCheckMetricsHub(), st)
			rep := s.selfCheckAt(ctx, now, loc, i18n.En, 24)
			tp := rep.Throughput
			if tp == nil {
				t.Fatal("expected non-nil Throughput")
			}
			if tp.Timezone != loc.String() {
				t.Fatalf("timezone = %q, want %q", tp.Timezone, loc.String())
			}
			// 24h: day_tokens = 100+300 = 400, night_tokens = 200+400 = 600 -> night ratio = 0.6
			//      day_turns  = 1+3 = 4,       night_turns  = 2+4 = 6       -> night ratio = 0.6
			if tp.DayNight24h.DayTokens != 400 || tp.DayNight24h.NightTokens != 600 ||
				tp.DayNight24h.DayTurns != 4 || tp.DayNight24h.NightTurns != 6 {
				t.Fatalf("day_night_24h = %+v, want day=400/4 night=600/6", tp.DayNight24h)
			}
			if !approxEqual(tp.DayNight24h.NightTokenRatio, 0.6, 1e-9) || !approxEqual(tp.DayNight24h.NightTurnRatio, 0.6, 1e-9) {
				t.Fatalf("day_night_24h ratios = %+v, want 0.6/0.6", tp.DayNight24h)
			}
			// 7d: day_tokens = 400+500 = 900, night_tokens = 600+1500 = 2100 -> night ratio = 0.7
			//     day_turns  = 4+5 = 9,       night_turns  = 6+15 = 21       -> night ratio = 0.7
			if tp.DayNight7d.DayTokens != 900 || tp.DayNight7d.NightTokens != 2100 ||
				tp.DayNight7d.DayTurns != 9 || tp.DayNight7d.NightTurns != 21 {
				t.Fatalf("day_night_7d = %+v, want day=900/9 night=2100/21", tp.DayNight7d)
			}
			if !approxEqual(tp.DayNight7d.NightTokenRatio, 0.7, 1e-9) || !approxEqual(tp.DayNight7d.NightTurnRatio, 0.7, 1e-9) {
				t.Fatalf("day_night_7d ratios = %+v, want 0.7/0.7", tp.DayNight7d)
			}
		})
	}

	// Verify buildThroughputUsageBounds stays strictly increasing at Postgres timestamptz microsecond
	// precision across DST transitions and sub-microsecond non-zero nanoseconds near whole hours.
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	for _, until := range []time.Time{
		time.Date(2026, 3, 10, 14, 25, 0, 0, la).UTC(),        // spans spring-forward (2026-03-08)
		time.Date(2026, 11, 3, 14, 25, 0, 0, la).UTC(),        // spans fall-back (2026-11-01)
		time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC),         // exact whole hour
		time.Date(2026, 12, 2, 14, 0, 0, 500, time.UTC),       // 500ns past whole hour (must not duplicate on PG µs truncation)
		time.Date(2026, 12, 2, 14, 0, 0, 123456789, time.UTC), // arbitrary nanoseconds
	} {
		wantUntil := until.UTC().Truncate(time.Microsecond)
		win7d := until.Add(-7 * 24 * time.Hour)
		win24h := until.Add(-24 * time.Hour)
		bounds := buildThroughputUsageBoundsForWindow(win7d, win24h, until, la, selfCheckDefaultQuietWindow)
		if len(bounds) < 2 || !bounds[0].Equal(win7d.UTC().Truncate(time.Microsecond)) || !bounds[len(bounds)-1].Equal(wantUntil) {
			t.Fatalf("invalid bounds endpoints for until=%s: len=%d", until, len(bounds))
		}
		want24h := win24h.UTC().Truncate(time.Microsecond)
		found24h := false
		for i := range bounds {
			if bounds[i].Equal(want24h) {
				found24h = true
			}
			if bounds[i].Nanosecond()%1000 != 0 {
				t.Fatalf("bound[%d]=%s has sub-microsecond precision", i, bounds[i])
			}
			if i > 0 && bounds[i].Sub(bounds[i-1]) < time.Microsecond {
				t.Fatalf("bounds not microsecond-distinct at %d: %s vs %s", i, bounds[i-1], bounds[i])
			}
		}
		if !found24h {
			t.Fatalf("bounds missing win24hStart=%s", want24h)
		}
	}

	// End-to-end check with 500ns past whole hour verifies UsageSpans receives microsecond-unique bounds.
	t.Run("sub-microsecond until normalizes cleanly end-to-end", func(t *testing.T) {
		nowNano := time.Date(2026, 12, 2, 14, 0, 0, 500, time.UTC)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows: []throughputUsageSample{
				{At: time.Date(2026, 12, 2, 13, 30, 0, 0, time.UTC), Machine: "m1", Agent: "claude", Input: 500, Requests: 5},
			},
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		rep := s.selfCheckAt(ctx, nowNano, time.UTC, i18n.En, 24)
		if rep.Throughput == nil || rep.Throughput.TotalTokens24h != 500 {
			t.Fatalf("unexpected throughput on sub-microsecond until: %+v", rep.Throughput)
		}
		for i := 1; i < len(st.lastUsageBounds); i++ {
			if st.lastUsageBounds[i].Sub(st.lastUsageBounds[i-1]) < time.Microsecond {
				t.Fatalf("duplicate or sub-µs bound at %d: %s vs %s", i, st.lastUsageBounds[i-1], st.lastUsageBounds[i])
			}
		}
	})
}

func TestSelfCheckThroughputSweepLinePeakConcurrency(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC)
	win24h := now.Add(-24 * time.Hour)

	// Subtest 1: Pure sweep-line edge cases (back-to-back timestamps, overlaps, clipping).
	t.Run("sweep-line exact timestamp ordering and clipping", func(t *testing.T) {
		t0 := now.Add(-4 * time.Hour)
		t1 := now.Add(-3 * time.Hour)
		t2 := now.Add(-2 * time.Hour)
		// Back-to-back touching intervals [t0, t1) and [t1, t2) MUST yield peak 1 (never 2!).
		touching := []workerInterval{{start: t0, end: t1}, {start: t1, end: t2}}
		if got := peakConcurrentIntervals(touching, win24h, now); got != 1 {
			t.Fatalf("touching intervals peak = %d, want 1", got)
		}
		// Overlapping intervals + cross-window start clipped to win24h:
		//   w1: [win24h - 30m, win24h + 20m) -> clipped [win24h, win24h + 20m)
		//   w2: [win24h + 5m,  win24h + 25m)
		//   w3: [win24h + 10m, win24h + 15m)
		//   w4: [win24h - 2h,  win24h)       -> ends right at win24h, strictly excluded!
		ivs := []workerInterval{
			{start: win24h.Add(-30 * time.Minute), end: win24h.Add(20 * time.Minute)},
			{start: win24h.Add(5 * time.Minute), end: win24h.Add(25 * time.Minute)},
			{start: win24h.Add(10 * time.Minute), end: win24h.Add(15 * time.Minute)},
			{start: win24h.Add(-2 * time.Hour), end: win24h},
		}
		if got := peakConcurrentIntervals(ivs, win24h, now); got != 3 {
			t.Fatalf("clipped overlapping peak = %d, want 3", got)
		}
	})

	// Subtest 2: P1-3 regression — 5-day-old orphan starts followed by late triaged/withdrawn/liveWorkers
	// MUST be capped at selfCheckWorkerOpenCap and NEVER fabricate multi-day overlaps into the 24h peak!
	t.Run("multi-day orphan starts capped on triaged withdrawn and liveWorkers", func(t *testing.T) {
		fiveDaysAgo := now.Add(-5 * 24 * time.Hour)
		events := []db.WorkEvent{
			// Orphan A: resumed 5d ago, closed by late triaged 1h ago -> capped to [5d ago, 5d ago + 2h]!
			{At: fiveDaysAgo, MachineID: "m1", SessionID: "orphan-triaged", Kind: "resumed"},
			{At: now.Add(-1 * time.Hour), MachineID: "m1", SessionID: "orphan-triaged", Kind: "triaged"},
			// Orphan B: resumed 5d ago, closed by late withdrawn(gone) 1h ago -> capped to [5d ago, 5d ago + 2h]!
			{At: fiveDaysAgo.Add(4 * time.Hour), MachineID: "m1", SessionID: "orphan-withdrawn", Kind: "resumed"},
			{At: now.Add(-1 * time.Hour), MachineID: "m1", SessionID: "orphan-withdrawn", Kind: "withdrawn", Detail: map[string]any{"by": "gone"}},
			// Orphan C: resumed 5d ago, unclosed, AND session happens to be live working right now ->
			// old start capped to [5d ago + 8h, 5d ago + 10h], MUST NOT stretch across 5 days to overlap 12h-ago worker!
			{At: fiveDaysAgo.Add(8 * time.Hour), MachineID: "m1", SessionID: "orphan-live-again", Kind: "resumed"},
			// Single real 24h worker running 12h ago (no overlap with anything else) -> 24h peak MUST be 1, NOT 4!
			{At: now.Add(-12 * time.Hour), MachineID: "m2", SessionID: "real-24h", Kind: "resumed"},
			{At: now.Add(-11*time.Hour - 30*time.Minute), MachineID: "m2", SessionID: "real-24h", Kind: "triaged"},
		}
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			workEvents:         events,
		}
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines:    []devices.Summary{{ID: "m1", Name: "Box 1", Online: true, Reachable: true}},
			sessions: map[string][]proto.Session{
				"m1": {{SessionID: "orphan-live-again", Status: proto.StatusWorking, Cwd: "/work/repo"}},
			},
		}
		s := newServiceOnOpts(t, selfCheckMetricsHub(), st, Options{Devices: devs})
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.CurrentActiveWorkers != 1 {
			t.Fatalf("current_active_workers = %d, want 1", tp.CurrentActiveWorkers)
		}
		if tp.PeakConcurrentWorkers24h != 1 {
			t.Fatalf("orphan multi-day intervals leaked into 24h peak: got %d, want 1", tp.PeakConcurrentWorkers24h)
		}
		if tp.PeakConcurrentWorkers7d != 1 {
			t.Fatalf("non-overlapping capped 7d intervals inflated 7d peak: got %d, want 1", tp.PeakConcurrentWorkers7d)
		}
	})

	// Subtest 3: End-to-end session_work_events + P1-2 decorated listedSessions filtering
	// (HiddenByDirectory, StateNeedsYou pending card, background_supervisor, assistant, offline & unlisted machines).
	t.Run("work events + samples + decorated reachable live workers", func(t *testing.T) {
		events := []db.WorkEvent{
			// 3 days ago: 4 overlapping workers in 7d window -> 7d peak = 4!
			{At: now.Add(-72 * time.Hour), MachineID: "m1", SessionID: "w7-1", Kind: "resumed"},
			{At: now.Add(-72*time.Hour + 5*time.Minute), MachineID: "m1", SessionID: "w7-2", Kind: "continued"},
			{At: now.Add(-72*time.Hour + 10*time.Minute), MachineID: "m2", SessionID: "w7-3", Kind: "woke"},
			{At: now.Add(-72*time.Hour + 12*time.Minute), MachineID: "m2", SessionID: "w7-4", Kind: "limit_continued"},
			{At: now.Add(-72*time.Hour + 20*time.Minute), MachineID: "m1", SessionID: "w7-1", Kind: "triaged"},
			{At: now.Add(-72*time.Hour + 25*time.Minute), MachineID: "m1", SessionID: "w7-2", Kind: "failed"},
			{At: now.Add(-72*time.Hour + 30*time.Minute), MachineID: "m2", SessionID: "w7-3", Kind: "withdrawn", Detail: map[string]any{"by": "gone"}},
			{At: now.Add(-72*time.Hour + 35*time.Minute), MachineID: "m2", SessionID: "w7-4", Kind: "triaged"},
			// Cross-24h boundary worker: starts 30m before win24h, ends 15m after win24h -> active at win24h..win24h+15m!
			{At: win24h.Add(-30 * time.Minute), MachineID: "m1", SessionID: "cross-1", Kind: "resumed"},
			// Duplicate start (woke + resumed 2s apart) for same session MUST NOT double-count itself!
			{At: win24h.Add(5 * time.Minute), MachineID: "m1", SessionID: "cross-2", Kind: "woke"},
			{At: win24h.Add(5*time.Minute + 2*time.Second), MachineID: "m1", SessionID: "cross-2", Kind: "resumed"},
			{At: win24h.Add(15 * time.Minute), MachineID: "m1", SessionID: "cross-1", Kind: "triaged"},
			{At: win24h.Add(20 * time.Minute), MachineID: "m1", SessionID: "cross-2", Kind: "triaged"},
			// Recent unclosed active session (20m ago) -> extends to now!
			{At: now.Add(-20 * time.Minute), MachineID: "m2", SessionID: "recent-open", Kind: "resumed"},
			// 5-minute periodic sample in 24h showing 3 working sessions -> raises 24h peak to 3!
			{At: now.Add(-6 * time.Hour), Kind: "sample", Detail: map[string]any{proto.StateWorking: float64(3), proto.StateUnread: float64(5)}},
		}

		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			workEvents:         events,
		}
		// Configure bg-sup-1 as background supervisor on m1 so decorateInventory marks it Assistant=true.
		if err := st.PutSetting(ctx, settingsKey, Settings{
			MachineID:                     "m1",
			BackgroundSupervisor:          "bg-sup-1",
			BackgroundSupervisorMachineID: "m1",
		}); err != nil {
			t.Fatal(err)
		}
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines: []devices.Summary{
				{ID: "m1", Name: "Box 1", Home: "/home/dev", Online: true, Reachable: true},
				{ID: "m2", Name: "Box 2", Home: "/home/dev", Online: true, Reachable: true},
				{ID: "m-offline", Name: "Offline Box", Home: "/home/dev", Online: false, Reachable: false},
				{ID: "m-unlisted", Name: "Unlisted Box", Home: "/home/dev", Online: true, Reachable: true},
			},
			shown: map[string]devices.Shown{
				"m1":         {Listed: true},
				"m2":         {Listed: true},
				"m-offline":  {Listed: true},
				"m-unlisted": {Listed: false},
			},
			sessions: map[string][]proto.Session{
				"m1": {
					// Real active worker -> COUNTED!
					{SessionID: "worker-active-1", Status: proto.StatusWorking, Cwd: "/work/app"},
					// Working status BUT has a pending approval card in s.fleet.interactions -> decorated StateNeedsYou, EXCLUDED!
					{SessionID: "worker-stuck-card", Status: proto.StatusWorking, Cwd: "/work/app"},
					// Inside hidden directory rule -> HiddenByDirectory() == true after listedSessions, EXCLUDED!
					{SessionID: "worker-hidden-dir", Status: proto.StatusWorking, Cwd: "/work/hidden-proj"},
					// Background supervisor -> decorated Assistant == true via backgroundMatcher, EXCLUDED!
					{SessionID: "bg-sup-1", Status: proto.StatusWorking, Cwd: "/work/other"},
					// Main assistant in assistant directory -> decorated Assistant == true, EXCLUDED!
					{SessionID: "main-chat", Status: proto.StatusWorking, Cwd: "/home/dev/.persona/assistant"},
					// Offline session -> EXCLUDED!
					{SessionID: "offline-1", Status: proto.StatusOffline, Cwd: "/work/app"},
				},
				"m2": {
					// Real active worker on second reachable machine -> COUNTED!
					{SessionID: "worker-active-2", Status: proto.StatusWorking, Cwd: "/work/service"},
				},
				"m-offline": {
					// Unreachable machine stale working session -> EXCLUDED!
					{SessionID: "stale-offline-worker", Status: proto.StatusWorking, Cwd: "/work/app"},
				},
				"m-unlisted": {
					// Reachable machine whose sessions are not listed yet -> EXCLUDED!
					{SessionID: "unlisted-worker", Status: proto.StatusWorking, Cwd: "/work/app"},
				},
			},
		}
		hidden := &selfCheckHiddenDirs{
			rules: map[string][]proto.HiddenAgentDir{
				"m1": {{Pattern: "/work/hidden-proj", Enabled: true, Action: proto.AgentDirHide}},
			},
			homes: map[string]string{"m1": "/home/dev"},
		}
		s := newServiceOnOpts(t, selfCheckMetricsHub(), st, Options{Devices: devs, AgentDirs: hidden})
		// Inject a live pending interaction for worker-stuck-card so decorateInventory transitions it to StateNeedsYou.
		s.fleet.mu.Lock()
		if s.fleet.interactions == nil {
			s.fleet.interactions = map[string]*pending{}
		}
		s.fleet.interactions["ix-stuck-1"] = &pending{
			ix: proto.Interaction{ID: "ix-stuck-1", MachineID: "m1", SessionID: "worker-stuck-card", Kind: proto.IxPermission},
		}
		s.fleet.mu.Unlock()

		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.WorkersUnknown {
			t.Fatalf("expected WorkersUnknown == false, got %+v", tp)
		}
		if tp.CurrentActiveWorkers != 2 {
			t.Fatalf("current_active_workers = %d, want 2 (only worker-active-1 + worker-active-2)", tp.CurrentActiveWorkers)
		}
		if tp.PeakConcurrentWorkers24h != 3 {
			t.Fatalf("peak_concurrent_workers_24h = %d, want 3", tp.PeakConcurrentWorkers24h)
		}
		if tp.PeakConcurrentWorkers7d != 4 {
			t.Fatalf("peak_concurrent_workers_7d = %d, want 4", tp.PeakConcurrentWorkers7d)
		}
	})
}

func TestSelfCheckThroughputInterventionsPer1kTurnsAndZeroDivisionSafety(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	in24h := now.Add(-2 * time.Hour)
	in7dOnly := now.Add(-72 * time.Hour)
	old8d := now.Add(-8 * 24 * time.Hour)
	atUntil := now

	t.Run("normal 24h and 7d intervention rates", func(t *testing.T) {
		cards := []db.NorthStarCard{
			// 5 manual interventions in 24h
			{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
			{ID: "m2", Kind: proto.IxPermission, UserNotifiedAt: &in24h},
			{ID: "m3", Kind: proto.IxPermission, UserNotifiedAt: &in24h},
			{ID: "m4", Kind: proto.IxPlan, UserNotifiedAt: &in24h},
			{ID: "m5", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
			// Auto-authorized & /tmp probe & exact-until & 8d-old MUST NOT count!
			{ID: "auto-1", Kind: proto.IxPermission, AutoAuthorizedAt: &in24h},
			{ID: "probe-1", Kind: proto.IxPermission, Cwd: "/tmp/test-probe", UserNotifiedAt: &in24h},
			{ID: "until-1", Kind: proto.IxQuestion, UserNotifiedAt: &atUntil},
			{ID: "old-1", Kind: proto.IxQuestion, UserNotifiedAt: &old8d},
		}
		// 16 additional manual interventions in [until-7d, until-24h) -> total 7d = 21
		for i := range 16 {
			cards = append(cards, db.NorthStarCard{
				ID: fmt.Sprintf("w7-%d", i), Kind: proto.IxPermission, UserNotifiedAt: &in7dOnly,
			})
		}

		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}, nsCards: cards},
			usageRows: []throughputUsageSample{
				{At: in24h, Machine: "box-1", Agent: "claude", Input: 10000, Requests: 2500},
				{At: in7dOnly, Machine: "box-1", Agent: "claude", Input: 30000, Requests: 7500},
			},
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.HumanInterventions24h != 5 || tp.HumanInterventions7d != 21 {
			t.Fatalf("interventions 24h=%d 7d=%d, want 5 and 21", tp.HumanInterventions24h, tp.HumanInterventions7d)
		}
		if tp.TotalTurns24h != 2500 || tp.TotalTurns7d != 10000 {
			t.Fatalf("turns 24h=%d 7d=%d, want 2500 and 10000", tp.TotalTurns24h, tp.TotalTurns7d)
		}
		// 5 / 2500 * 1000 = 2.0 ; 21 / 10000 * 1000 = 2.1
		if !approxEqual(tp.InterventionsPer1kTurns24h, 2.0, 1e-9) {
			t.Fatalf("interventions_per_1k_turns_24h = %v, want 2.0", tp.InterventionsPer1kTurns24h)
		}
		if !approxEqual(tp.InterventionsPer1kTurns7d, 2.1, 1e-9) {
			t.Fatalf("interventions_per_1k_turns_7d = %v, want 2.1", tp.InterventionsPer1kTurns7d)
		}
		if _, err := json.Marshal(rep); err != nil {
			t.Fatalf("json.Marshal(rep): %v", err)
		}
	})

	t.Run("hours=168 reuses prefetched 7d NorthStarCards without duplicate DB query", func(t *testing.T) {
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
					{ID: "m2", Kind: proto.IxPermission, UserNotifiedAt: &in7dOnly},
				},
			},
			usageRows: []throughputUsageSample{
				{At: in24h, Machine: "box-1", Agent: "claude", Input: 1000, Requests: 1000},
				{At: in7dOnly, Machine: "box-1", Agent: "claude", Input: 1000, Requests: 1000},
			},
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 168)
		if got := st.northStarCalls.Load(); got != 1 {
			t.Fatalf("NorthStarCards calls for hours=168 = %d, want 1 (reused)", got)
		}
		if rep.Throughput == nil || rep.Throughput.HumanInterventions24h != 1 || rep.Throughput.HumanInterventions7d != 2 {
			t.Fatalf("unexpected reused 7d throughput counts: %+v", rep.Throughput)
		}
	})

	t.Run("zero turns returns finite 0 and marshals cleanly", func(t *testing.T) {
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{ID: "m1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h},
				},
			},
			// Zero usage rows -> total_turns == 0, total_tokens == 0!
			usageRows: nil,
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput")
		}
		if tp.InterventionsPer1kTurns24h != 0 || tp.InterventionsPer1kTurns7d != 0 ||
			tp.DayNight24h.NightTurnRatio != 0 || tp.DayNight24h.NightTokenRatio != 0 ||
			tp.DayNight7d.NightTurnRatio != 0 || tp.DayNight7d.NightTokenRatio != 0 {
			t.Fatalf("expected all zero-denominator ratios/rates == 0, got %+v", tp)
		}
		raw, err := json.Marshal(rep)
		if err != nil {
			t.Fatalf("json.Marshal failed on zero-turn report: %v", err)
		}
		if strings.Contains(string(raw), "NaN") || strings.Contains(string(raw), "Inf") {
			t.Fatalf("non-finite JSON output: %s", raw)
		}
	})

	t.Run("confirmationStore fallback when northStarStore absent", func(t *testing.T) {
		s := newServiceOn(t, selfCheckMetricsHub(), &selfCheckConfirmOnlyStore{
			memStore: &memStore{},
			confirmCounts: []db.ConfirmationCount{
				{MachineID: "box-1", SessionID: "s-1", Kind: proto.IxPermission, UserNotified: 3},
			},
		})
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		if rep.Throughput == nil || rep.Throughput.InterventionsUnknown ||
			rep.Throughput.HumanInterventions24h != 3 || rep.Throughput.HumanInterventions7d != 3 ||
			!rep.Throughput.UsageUnknown || !rep.Throughput.WorkersUnknown {
			t.Fatalf("unexpected confirm-only throughput: %+v", rep.Throughput)
		}
	})
}

func TestSelfCheckThroughputFailOpenPrivacyAndHTTP200(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	t.Run("nil store and bare memStore return 200 with Throughput nil", func(t *testing.T) {
		for name, st := range map[string]Store{"nil": nil, "memStore": &memStore{}} {
			t.Run(name, func(t *testing.T) {
				s := newServiceOn(t, selfCheckMetricsHub(), st)
				w := httptest.NewRecorder()
				s.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
				}
				var got assistantwire.SelfCheckReport
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode: %v", err)
				}
				if got.Throughput != nil {
					t.Fatalf("expected nil Throughput when no sources available, got %+v", got.Throughput)
				}
			})
		}
	})

	// P1-1 regression: even with production non-nil Devices configured, total DB failure MUST fail-open
	// to Throughput == nil, and work-events-only DB failure MUST set WorkersUnknown == true (never masked by live Devices).
	t.Run("production non-nil Devices does not mask work-events or total DB failures", func(t *testing.T) {
		devs := &selfCheckThroughputDevices{
			fakeDevices: &fakeDevices{},
			machines:    []devices.Summary{{ID: "m1", Name: "Box 1", Online: true, Reachable: true}},
			sessions: map[string][]proto.Session{
				"m1": {{SessionID: "live-1", Status: proto.StatusWorking, Cwd: "/work/app"}},
			},
		}

		// Case A: All DB sub-sources fail while Devices is non-nil -> HTTP 200 with Throughput == nil.
		stAllErr := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore:   &memStore{},
				nsErr:      errors.New("cards query timeout"),
				confirmErr: errors.New("confirm query timeout"),
			},
			usageMachineErr: errors.New("usage query timeout"),
			usageAgentErr:   errors.New("agent usage timeout"),
			workEventsErr:   errors.New("work events timeout"),
		}
		sAllErr := newServiceOnOpts(t, selfCheckMetricsHub(), stAllErr, Options{Devices: devs})
		w := httptest.NewRecorder()
		sAllErr.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/assistant/self-check", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
		}
		var got assistantwire.SelfCheckReport
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.Throughput != nil {
			t.Fatalf("expected nil Throughput on total DB failure with non-nil Devices, got %+v", got.Throughput)
		}

		// Case B: Only WorkEventsBetween fails while Devices is non-nil -> WorkersUnknown MUST be true and peaks 0!
		in24h := now.Add(-1 * time.Hour)
		stWorkErr := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows:          []throughputUsageSample{{At: in24h, Machine: "m1", Agent: "claude", Input: 500, Requests: 5}},
			workEventsErr:      errors.New("session_work_events timeout"),
		}
		sWorkErr := newServiceOnOpts(t, selfCheckMetricsHub(), stWorkErr, Options{Devices: devs})
		rep := sWorkErr.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil {
			t.Fatal("expected non-nil Throughput when usage & interventions succeeded")
		}
		if !tp.WorkersUnknown {
			t.Fatalf("WorkersUnknown must be true when WorkEventsBetween fails even with non-nil Devices: %+v", tp)
		}
		if tp.CurrentActiveWorkers != 1 || tp.PeakConcurrentWorkers24h != 0 || tp.PeakConcurrentWorkers7d != 0 {
			t.Fatalf("expected live=1 and unknown historical peaks=0/0, got %+v", tp)
		}
	})

	// P2-2 regression: UsageByAgent failure MUST mark UsageUnknown == true while retaining machine totals.
	t.Run("partial UsageByAgent error sets UsageUnknown true while preserving machine totals", func(t *testing.T) {
		in24h := now.Add(-1 * time.Hour)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h}},
			},
			usageRows:     []throughputUsageSample{{At: in24h, Machine: "m1", Agent: "claude", Input: 1000, Requests: 1000}},
			usageAgentErr: errors.New("agent span query failed"),
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil || !tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("expected UsageUnknown=true on UsageByAgent error, got %+v", tp)
		}
		if tp.TotalTokens24h != 1000 || len(tp.ByMachine) != 1 || len(tp.ByEngine) != 0 || !approxEqual(tp.InterventionsPer1kTurns24h, 1.0, 1e-9) {
			t.Fatalf("unexpected partial UsageByAgent fallback: %+v", tp)
		}
	})

	t.Run("partial usage error keeps worker and intervention metrics", func(t *testing.T) {
		in24h := now.Add(-1 * time.Hour)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &in24h}},
			},
			usageMachineErr: errors.New("usage table busy"),
			workEvents: []db.WorkEvent{
				{At: in24h, Kind: "sample", Detail: map[string]any{proto.StateWorking: 2}},
			},
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		tp := rep.Throughput
		if tp == nil || !tp.UsageUnknown || tp.WorkersUnknown || tp.InterventionsUnknown {
			t.Fatalf("unexpected partial fail-open state: %+v", tp)
		}
		if tp.PeakConcurrentWorkers24h != 2 || tp.HumanInterventions24h != 1 || tp.InterventionsPer1kTurns24h != 0 {
			t.Fatalf("partial metrics mismatch: %+v", tp)
		}
	})

	t.Run("cancelled context fails open immediately", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{memStore: &memStore{}},
			usageRows:          []throughputUsageSample{{At: now.Add(-time.Hour), Machine: "m1", Agent: "claude", Input: 100, Requests: 1}},
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		if tp := s.collectSelfCheckThroughput(cctx, now, time.UTC, nil, false); tp != nil {
			t.Fatalf("expected nil Throughput on canceled ctx, got %+v", tp)
		}
	})

	// P2-1 regression: quiet daily digest and briefing lines skip 7d throughput DB queries completely.
	t.Run("selfCheckReportText and selfCheckBriefLines skip throughput queries", func(t *testing.T) {
		recent := now.Add(-30 * time.Minute)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards:  []db.NorthStarCard{{ID: "c1", Kind: proto.IxQuestion, UserNotifiedAt: &recent}},
			},
			usageRows: []throughputUsageSample{{At: recent, Machine: "box-1", Agent: "claude", Input: 5000, Requests: 50}},
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		_ = s.selfCheckReportText(ctx, now)
		_ = s.selfCheckBriefLines(ctx, i18n.En, now, time.UTC)
		if got := st.usageCalls.Load(); got != 0 {
			t.Fatalf("quiet digest/briefing ran %d UsageSpans queries, want 0", got)
		}
		if got := st.workEventCalls.Load(); got != 0 {
			t.Fatalf("quiet digest/briefing ran %d WorkEventsBetween queries, want 0", got)
		}
	})

	t.Run("privacy and zero pollution of Actionable and quiet digest", func(t *testing.T) {
		recent := now.Add(-30 * time.Minute)
		st := &selfCheckThroughputTestStore{
			selfCheckTestStore: &selfCheckTestStore{
				memStore: &memStore{},
				nsCards: []db.NorthStarCard{
					{
						ID:               "a1",
						Kind:             proto.IxPermission,
						ToolName:         "message_send",
						Cwd:              "/Users/private/secret-health-repo",
						SessionTitle:     "Confidential Medical Lab Results",
						AutoAuthorizedAt: &recent,
					},
				},
			},
			usageRows: []throughputUsageSample{
				{At: recent, Machine: "box-1", Agent: "claude", Input: 5000000, Output: 1000000, Requests: 500},
			},
			workEvents: []db.WorkEvent{
				{At: recent, Kind: "sample", Detail: map[string]any{proto.StateWorking: 6}},
			},
		}
		s := newServiceOn(t, selfCheckMetricsHub(), st)
		rep := s.selfCheckAt(ctx, now, time.UTC, i18n.En, 24)
		if rep.Actionable() {
			t.Fatalf("healthy day with high throughput must NOT be actionable: recs=%+v", rep.Recommendations)
		}
		if text := s.selfCheckReportText(ctx, now); text != "" {
			t.Fatalf("quiet daily digest must stay empty on healthy day, got:\n%s", text)
		}
		raw, err := json.Marshal(rep.Throughput)
		if err != nil {
			t.Fatalf("marshal throughput: %v", err)
		}
		sraw := string(raw)
		for _, forbidden := range []string{"secret-health-repo", "Confidential Medical", "Lab Results", "/Users/"} {
			if strings.Contains(sraw, forbidden) {
				t.Fatalf("throughput payload leaked private string %q: %s", forbidden, sraw)
			}
		}
	})
}
