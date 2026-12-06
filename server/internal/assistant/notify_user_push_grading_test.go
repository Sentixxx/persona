package assistant

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// When the hub's ln mode held a notify_user notice for the briefing, the tool answer tells the model it did not reach
// the phone, so the model never believes the user was alerted.
func TestNotifyUserHeldNoticeTellsModelItWentToBriefing(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.notifyResult = NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}
	s := newTestService(t, f)

	out, err := runTool(s, "routine-conv", "notify_user", map[string]any{
		"title": "Scheduled run finished", "body": "The nightly report is ready.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "已转成简报") {
		t.Fatalf("answer = %q, want it to say the notice went to the briefing", out)
	}
	// The tool leaves the level empty for the hub; the hub (in real ln mode) levels a non-main conversation's notice
	// P1 and records the intercept that produced this held answer.
	if len(f.pushes) != 1 || f.pushes[0].Level != "" {
		t.Fatalf("pushed = %+v, want the one notify_user push with its level left empty", f.pushes)
	}
}

// A push that actually went out answers as before, with no briefing wording.
func TestNotifyUserDeliveredAnswersSent(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newTestService(t, f)

	out, err := runTool(s, "main-conv", "notify_user", map[string]any{
		"title": "Done", "body": "PR merged", "push_level": "P0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "Notification sent." {
		t.Fatalf("answer = %q, want the plain sent answer", out)
	}
	if len(f.pushes) != 1 || f.pushes[0].Level != assistantwire.LevelP0 {
		t.Fatalf("pushed = %+v, want the one explicit P0 push", f.pushes)
	}
}

// With no push_level named the tool must pass an empty level, not normalize it to P1: in ln mode the hub then levels
// it by conversation (the main conversation's ordinary notices still interrupt), and with ln mode off the hub derives
// P1 itself. Prefilling P1 here would make the hub's main-conversation rule unreachable (#7732).
func TestNotifyUserKeepsAnEmptyLevelForTheHub(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newTestService(t, f)

	if _, err := runTool(s, "main-conv", "notify_user", map[string]any{
		"title": "Ready", "body": "The report is ready.",
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.pushes) != 1 || f.pushes[0].Level != "" {
		t.Fatalf("pushed = %+v, want one notification whose level is left empty for the hub", f.pushes)
	}
}

// Urgency does not establish a decision class or an owner subscription.
func TestNotifyUserCardClassLedgerAndPushGrading(t *testing.T) {
	for _, level := range []string{"", assistantwire.LevelP0, assistantwire.LevelP1} {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("level=%s/held=%t", level, held), func(t *testing.T) {
				f := newFakeHub().withMachine()
				f.ownModels = true
				f.notifyResult = NotifyResult{OK: true, Held: held}
				if held {
					f.notifyResult.Reason = "ln_p1_held"
				}
				s := newTestService(t, f)
				if _, err := runTool(s, "notice-conv", "notify_user", map[string]any{
					"title": "Report ready", "body": "The scheduled report is ready.", "push_level": level,
				}); err != nil {
					t.Fatal(err)
				}
				if len(f.pushes) != 1 {
					t.Fatalf("pushes = %+v, want one notice", f.pushes)
				}
				n := f.pushes[0]
				if n.Kind != NotifyPush || n.Level != level || !n.Asked || n.SessionID != "notice-conv" || cardPush(n) {
					t.Fatalf("notification = %+v, want ordinary notice preserving its requested level", n)
				}
				row := cardsToday(t, s)[cardNotifyUser]
				want := 1
				if held {
					want = 0
				}
				if row.Category != cardCatNotice || row.N != want || row.Held != 1-want {
					t.Fatalf("ledger row = %+v, want ordinary notice with delivered=%d", row, want)
				}
				tally := todayLedgerTally(t, s)
				if tally.Total != want || tally.ByKind[cardCatNotice] != want || tally.Held != 1-want || len(tally.Bugs) != 0 || tally.ByKind[cardCatSubscribed] != 0 {
					t.Fatalf("tally = %+v, want notice separate from decisions, subscriptions and bugs", tally)
				}
				for class := cardCatDirection; class <= cardCatInPerson; class++ {
					if tally.ByKind[class] != 0 {
						t.Fatalf("notice counted as owner decision class %d", class)
					}
				}
			})
		}
	}
}

// Apply today's classification to historical rows without hiding real decision defects.
func TestCardLedgerNotifyUserHistoricalClassification(t *testing.T) {
	rows := []cardCount{{Source: cardNotifyUser, Category: cardCatNone, N: 1}}
	report := cardLedgerReport("2026-12-05", rows)
	for _, want := range []string{
		"Pushed to the owner's phone: 1.",
		"Ordinary conversation notices (not decisions, not subscriptions): 1 — notify_user×1",
		"None of the six (each one a bug): 0.",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q: %s", want, report)
		}
	}
	rows = append(rows, cardCount{Source: cardUntagged, N: 1}, cardCount{Source: cardAgentPermission, N: 1})
	tally := tallyCards(rows)
	if tally.Total != 3 || tally.ByKind[cardCatNotice] != 1 || tally.ByKind[cardCatNone] != 2 || tally.Bugs[cardUntagged] != 1 || tally.Bugs[cardAgentPermission] != 1 {
		t.Fatalf("ordinary notices masked decision defects: %+v", tally)
	}
}
