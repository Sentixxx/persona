package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAGY503CapacityQueuedStatusProjectionAndReadiness(t *testing.T) {
	const errText = "API error (attempt 1): transport error (Unavailable, HTTP 503): No capacity available for model gemini-4-neon-high"
	row := proto.Session{
		SessionID: "agy-cap-1", Title: "agy-worker", Cwd: "/work/app", Agent: "agy", Launcher: "agy",
		Model: "gemini-4-neon-high", Status: proto.StatusDone, UpdatedAt: time.Now().UTC(), Rev: 1,
		TurnError: errText, TurnErrorKind: proto.TurnErrorTransient, TurnErrorCode: proto.TurnErrorCapacityUnavailable,
	}
	fleet := newUpstreamFleetTest(t)
	fleet.sessions("mac", row)
	listedRow := listed(t, fleet.s, "mac", row.SessionID)
	if listedRow.TurnErrorKind != proto.TurnErrorTransient || listedRow.TurnErrorCode != proto.TurnErrorCapacityUnavailable {
		t.Fatalf("listed capacity row: kind=%q code=%q", listedRow.TurnErrorKind, listedRow.TurnErrorCode)
	}
	if !sessionOutageCaused(listedRow) || !outageCausedText(errText) {
		t.Fatal("capacity shortage lost its upstream outage classification")
	}
	service, hub := workService(t)
	hub.setSessions("box", row)
	before := time.Now()
	triage(t, service, row.SessionID)
	after := time.Now()
	entry := entryOf(t, service, row.SessionID)
	if entry.WakeAt == nil || entry.Work.WakeAt == nil || !entry.Work.WakeAt.Equal(*entry.WakeAt) ||
		entry.Work.On != proto.WaitTransient || entry.Work.Phase != proto.WorkBlocked {
		t.Fatalf("expected a scheduled transient retry, got %+v", entry)
	}
	if entry.WakeAt.Before(before.Add(15*time.Second)) || entry.WakeAt.After(after.Add(30*time.Second)) {
		t.Fatalf("unexpected initial capacity retry time %v", entry.WakeAt)
	}
	ctx := context.Background()
	lang := service.lang(ctx)
	clock := limitClock(*entry.WakeAt, before, service.location(ctx))
	if want := workT(lang, "capacity_queued_until", i18n.Args{"time": clock}); entry.Work.Line != want || strings.Contains(entry.Work.Line, "HTTP 503") {
		t.Fatalf("expected localized retry time %q, got %q", want, entry.Work.Line)
	}
	cfg := service.triageCfg(ctx)
	entry.Retries = transientMaxRetries(cfg)
	stopped, backup := service.stopTransientRetry(ctx, "box", row, &entry, cfg)
	if !stopped || backup || entry.WakeAt != nil || entry.Work.WakeAt != nil || entry.Work.Line != workT(lang, "capacity_queued_switch_launcher") {
		t.Fatalf("retry budget did not stop capacity retries: %+v", entry)
	}
	if readinessBlocks(ReadinessStep{State: StepProblem, Code: proto.TurnErrorCapacityUnavailable}) {
		t.Fatal("temporary capacity shortage blocked the composer")
	}
	titles := map[string]bool{}
	for _, language := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		step := service.readinessStep(language, StepModel, StepProblem, proto.TurnErrorCapacityUnavailable, "mac", "agy", "test_assistant")
		if step.Title == "" || strings.Contains(step.Title, "capacity_unavailable") || step.Detail == "" || step.Action == nil || step.Action.ID != "test_assistant" {
			t.Fatalf("%s readiness step invalid: %+v", language, step)
		}
		titles[step.Title] = true
	}
	if len(titles) != 3 {
		t.Fatalf("expected three localized readiness titles, got %v", titles)
	}
}

func TestAGYCapacityClassificationPrecedence(t *testing.T) {
	for _, test := range []struct {
		text, kind, code string
		want             bool
	}{
		{"503 Service Unavailable", proto.TurnErrorTransient, proto.TurnErrorCapacityUnavailable, true},
		{"No capacity available", "", "", true},
		{"No capacity available", proto.TurnErrorUsageLimit, proto.TurnErrorCapacityUnavailable, false},
		{"No capacity available", proto.TurnErrorUser, "", false},
		{"No capacity available", proto.TurnErrorTransient, proto.TurnErrorRateLimited, false},
		{"No capacity available", proto.TurnErrorTransient, proto.TurnErrorAuthFailed, false},
		{"No capacity available", proto.TurnErrorTransient, proto.TurnErrorRuntimeStepDesync, false},
		{"API Error: 429 no capacity", proto.TurnErrorTransient, proto.TurnErrorCapacityUnavailable, false},
		{"Verification Required: no capacity", proto.TurnErrorTransient, proto.TurnErrorCapacityUnavailable, false},
		{"No eligible upstream account: no capacity", proto.TurnErrorTransient, "", false},
		{"503 Service Unavailable", proto.TurnErrorTransient, "", false},
	} {
		row := proto.Session{TurnError: test.text, TurnErrorKind: test.kind, TurnErrorCode: test.code}
		if got := capacityUnavailableTurn(row); got != test.want {
			t.Errorf("capacityUnavailableTurn(%+v) = %t, want %t", test, got, test.want)
		}
	}
}
