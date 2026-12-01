package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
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
