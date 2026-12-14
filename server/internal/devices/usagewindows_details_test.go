package devices

import (
	"cmp"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNamedUsageDoesNotChangeCapacityOrHeadroomInputs(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	first := proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
		Provider: "claude", Name: "Claude", SampledAt: now,
		Windows: []proto.UsageWindow{uw("5h", 300, 100, reset)},
	}}
	second := first
	second.SampledAt = now.Add(-time.Minute)
	second.Windows = []proto.UsageWindow{uw("5h", 300, 10, reset)}
	snapshot := proto.UsageSnapshot{Enabled: true, Accounts: []proto.UsageNodeAccount{first, second}}
	sources := []usageSource{{id: "machine", online: true, ask: func(context.Context) (proto.UsageSnapshot, error) {
		return snapshot, nil
	}}}
	devices := &Devices{}
	before := devices.usageWin.poll(t.Context(), sources, now)
	if len(before) != 1 {
		t.Fatalf("unexpected initial grouping: %+v", before)
	}
	first.Details = &proto.UsageAccountDetails{Email: "first@example.com"}
	second.Details = &proto.UsageAccountDetails{Email: "second@example.com"}
	extra := second
	extra.Details = &proto.UsageAccountDetails{Email: "third@example.com"}
	extra.DisplayOnly = true
	extra.Windows = []proto.UsageWindow{uw("5h", 300, 5, reset.Add(time.Second))}
	snapshot.Accounts = []proto.UsageNodeAccount{first, second, extra}
	devices.usageWin.invalidate()
	if rows := devices.usageWin.poll(t.Context(), sources, now); len(rows) != 3 {
		t.Fatalf("expected separate named seats: %+v", rows)
	}
	if after := devices.UsageAccounts(t.Context()); !reflect.DeepEqual(before, after) {
		t.Fatalf("named displays changed headroom inputs: before %+v, after %+v", before, after)
	}
	capacity := devices.CapacitySnapshot(t.Context())
	if len(capacity.Providers) != 1 || capacity.Providers[0].Accounts != 1 || capacity.Providers[0].Available != 0 {
		t.Fatalf("named displays changed capacity: %+v", capacity)
	}
}

func usageAccountDetails(accounts []proto.UsageAccount) []proto.UsageAccount {
	out := slices.Clone(accounts)
	for index, account := range out {
		if details := account.Details; details != nil {
			out[index].Name = cmp.Or(details.Email, account.Name)
			if canonicalUsageProvider(account.Provider) == "claude" && len(account.Sources) == 0 {
				out[index].Plan = details.Plan
			} else {
				out[index].Plan = cmp.Or(details.Plan, account.Plan)
			}
		}
	}
	return out
}

// docs/server/usage-windows.md "Account details": one email is one account on every computer, also after its windows
// rolled over; two emails are never one; a collector that could not name its account keeps a row of its own.
func TestMergeUsageAccountsGroupsByCollectorEmail(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	h5, later5 := now.Add(2*time.Hour), now.Add(4*time.Hour)
	seat := func(email, plan string, used float64, resets time.Time, ago time.Duration) proto.UsageAccount {
		a := proto.UsageAccount{Provider: "claude", Name: "Claude", SampledAt: now.Add(-ago), Windows: []proto.UsageWindow{uw("5h", 300, used, resets)}}
		if email != "" || plan != "" {
			a.Details = &proto.UsageAccountDetails{Email: email, Plan: plan}
		}
		return a
	}
	got := mergeUsageAccounts([]proto.UsageAccount{
		seat("Seat@example.com", "max", 10, h5, time.Hour), // read on one computer before the window rolled over
		seat("seat@example.com", "max", 40, later5, time.Minute),
		seat("other@example.com", "pro", 20, later5, time.Minute), // another account, the same reset second
		seat("", "pro", 30, later5, time.Minute),                  // named no account
		seat("", "", 50, later5, 2*time.Minute),                   // an ordinary drop on a second two seats share: neither
	}, now)
	if len(got) != 4 {
		t.Fatalf("want 4 accounts, got %+v", got)
	}
	byUsed := map[float64]proto.UsageAccount{}
	for _, a := range got {
		byUsed[a.Windows[0].UsedPercent] = a
		if named := a.Windows[0].UsedPercent != 50; a.HasAccountDetails != named || (a.Details != nil) != named {
			t.Errorf("details: %+v", a)
		}
	}
	if a, ok := byUsed[40]; !ok || usageDetailsEmail(a) != "seat@example.com" || !a.SampledAt.Equal(now.Add(-time.Minute)) {
		t.Errorf("the named seat is one account with its newest sample: %+v", got)
	}
	if a, ok := byUsed[30]; !ok || a.Details.Email != "" || a.Details.Plan != "pro" {
		t.Errorf("the unnamed collector keeps its own row: %+v", got)
	}
	_, seatMerged := byUsed[40]
	_, otherMerged := byUsed[20]
	if !seatMerged || !otherMerged {
		t.Errorf("two emails stay two accounts: %+v", got)
	}

	public, err := json.Marshal(usageWindowsAnswer(got, nil, now))
	if err != nil || strings.Contains(string(public), "@example.com") || strings.Contains(string(public), "persona_account") {
		t.Fatalf("collector identity in shared usage response: %s (%v)", public, err)
	}
	shown := usageAccountDetails(got)
	for i, a := range shown {
		if a.Details == nil {
			if a.Name != got[i].Name || a.Plan != got[i].Plan {
				t.Errorf("an unnamed account changed in the projection: %+v", a)
			}
			continue
		}
		if a.Details.Email != "" && (a.Name != a.Details.Email || a.Plan != a.Details.Plan) {
			t.Errorf("details projection: %+v", a)
		}
		if got[i].Name == a.Name && a.Details.Email != "" {
			t.Errorf("the projection changed the merged list: %+v", got[i])
		}
	}
}

func namedClaude(email string, used float64, sampled time.Time, windows ...proto.UsageWindow) proto.UsageAccount {
	a := proto.UsageAccount{Provider: "claude", Name: "Claude", SampledAt: sampled, Local: true, Windows: windows}
	if email != "" {
		a.Details = &proto.UsageAccountDetails{Email: email}
	}
	a.Windows[0].UsedPercent = used
	return a
}

// Two named seats whose windows reset in the same second (Claude's resets are on the hour) keep their own rows and IDs
// in any order and however full they are, and an unnamed reading of that second is neither of them: it groups only
// with other unnamed readings.
func TestMergeUsageAccountsLeavesAnAmbiguousUnnamedSampleAlone(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	h5, d7 := now.Add(2*time.Hour), now.Add(3*24*time.Hour)
	a := namedClaude("a@example.com", 10, now.Add(-time.Minute), uw("5h", 300, 0, h5), uw("7d", 10080, 20, d7))
	b := namedClaude("b@example.com", 70, now.Add(-time.Minute), uw("5h", 300, 0, h5), uw("7d", 10080, 30, d7))
	cli := namedClaude("", 40, now, uw("5h", 300, 0, h5))
	cli2 := namedClaude("", 41, now.Add(-30*time.Second), uw("5h", 300, 0, h5))
	ids := map[string]string{}
	for _, in := range [][]proto.UsageAccount{{a, b, cli, cli2}, {cli, b, cli2, a}, {cli2, cli, a, b}} {
		got := mergeUsageAccounts(in, now)
		if len(got) != 3 {
			t.Fatalf("want a, b and one unnamed row, got %+v", got)
		}
		for _, acct := range got {
			email := usageDetailsEmail(acct)
			switch {
			case email == "a@example.com" && acct.Windows[0].UsedPercent != 10, email == "b@example.com" && acct.Windows[0].UsedPercent != 70:
				t.Fatalf("an unnamed reading was taken for %s: %+v", email, acct)
			case email == "" && acct.Windows[0].UsedPercent != 40:
				t.Fatalf("the two unnamed readings are one row, the newer first: %+v", acct)
			}
			if prev, ok := ids[email]; ok && prev != acct.ID {
				t.Fatalf("%q changed its ID with the input order: %s -> %s", email, prev, acct.ID)
			}
			ids[email] = acct.ID
		}
	}
	if ids["a@example.com"] == ids["b@example.com"] {
		t.Fatalf("named IDs: %v", ids)
	}
	// The numbers of a shared ID follow the seats, not how full they are.
	b.Windows[0].UsedPercent = 5
	for _, acct := range mergeUsageAccounts([]proto.UsageAccount{a, b}, now) {
		if acct.ID != ids[usageDetailsEmail(acct)] {
			t.Fatalf("%s moved from %s to %s", usageDetailsEmail(acct), ids[usageDetailsEmail(acct)], acct.ID)
		}
	}
	// With only one named seat on that second, the unnamed reading is that seat.
	if got := mergeUsageAccounts([]proto.UsageAccount{a, cli}, now); len(got) != 1 || got[0].Windows[0].UsedPercent != 40 || usageDetailsEmail(got[0]) != "a@example.com" {
		t.Fatalf("unambiguous: %+v", got)
	}
}

// An unnamed reading that matches seat A on a second of its own but also has a second A and B share does not reach A,
// nor does another unnamed reading through it.
func TestMergeUsageAccountsKeepsAmbiguousReadingsFromNamedSeatsTransitively(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	h5, d7, other7 := now.Add(2*time.Hour), now.Add(3*24*time.Hour), now.Add(5*24*time.Hour)
	a := namedClaude("a@example.com", 10, now.Add(-time.Minute), uw("5h", 300, 0, h5), uw("7d", 10080, 20, d7))
	b := namedClaude("b@example.com", 70, now.Add(-time.Minute), uw("5h", 300, 0, h5), uw("7d", 10080, 30, other7))
	x := namedClaude("", 11, now.Add(-30*time.Second), uw("5h", 300, 0, h5), uw("7d", 10080, 21, d7))
	y := namedClaude("", 90, now, uw("5h", 300, 0, h5))
	for _, in := range [][]proto.UsageAccount{{a, b, x, y}, {y, x, b, a}} {
		got := mergeUsageAccounts(in, now)
		if len(got) != 3 {
			t.Fatalf("want a, b and one unnamed row, got %+v", got)
		}
		for _, acct := range got {
			if email := usageDetailsEmail(acct); email != "" && len(acct.Windows) > 0 && acct.Windows[0].UsedPercent == 90 {
				t.Fatalf("an unnamed reading reached %s: %+v", email, acct)
			}
		}
	}
}

// Two seats a collector named are never folded into one usage extension row, though both match its windows.
func TestMergeUsageAccountsKeepsNamedSeatsOutOfOneExtensionRow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	five, week := now.Add(2*time.Hour), now.Add(3*24*time.Hour)
	ext := proto.UsageAccount{Provider: "claude", Name: "Pool seat", Pass: true, Origin: "ext-src#0", Sources: []string{"Extension"},
		SampledAt: now.Add(-4 * time.Minute), Windows: []proto.UsageWindow{uw("5h", 300, 25, five), uw("7d", 10080, 40, week)}}
	local := func(email, machine string) proto.UsageAccount {
		a := namedClaude(email, 28, now.Add(-time.Minute), uw("5h", 300, 0, five), uw("7d", 10080, 42, week))
		a.Origin, a.Machines = machine+"/0", []string{machine}
		return a
	}
	got := mergeUsageAccounts([]proto.UsageAccount{ext, local("a@example.com", "m1"), local("b@example.com", "m2")}, now)
	if len(got) != 3 {
		t.Fatalf("want the extension row and both seats, got %+v", got)
	}
	// An unnamed reading kept apart from the named seats (a reset second both share) does not reach a seat through the
	// extension row it also matches.
	h5Only := namedClaude("", 95, now, uw("5h", 300, 0, five))
	h5Only.Origin, h5Only.Machines = "m3/0", []string{"m3"}
	other := local("b@example.com", "m2")
	other.Windows[1].ResetsAt = ptrTime(week.Add(48 * time.Hour))
	for _, acct := range mergeUsageAccounts([]proto.UsageAccount{ext, local("a@example.com", "m1"), other, h5Only}, now) {
		if usageDetailsEmail(acct) != "" && acct.Windows[0].UsedPercent == 95 {
			t.Fatalf("an unnamed reading reached %s through the extension row: %+v", usageDetailsEmail(acct), acct)
		}
	}
	// One named seat alone still joins the extension row, as any local sample does.
	if got := mergeUsageAccounts([]proto.UsageAccount{ext, local("a@example.com", "m1")}, now); len(got) != 1 || !got[0].Pass || !got[0].Local ||
		!got[0].HasAccountDetails || usageDetailsEmail(got[0]) != "a@example.com" {
		t.Fatalf("one seat: %+v", got)
	}
}

func TestMergeUsageAccountsDoesNotLeakUnnamedPlanOntoNamedSeat(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	five, week := now.Add(2*time.Hour), now.Add(3*24*time.Hour)

	namedSeat := func(email, plan string, at time.Time, used float64) proto.UsageAccount {
		a := proto.UsageAccount{
			Provider: "claude", Name: "Claude", Local: true, Origin: "m1/0", Machines: []string{"m1"}, SampledAt: at,
			Windows: []proto.UsageWindow{uw("5h", 300, used, five), uw("7d", 10080, used, week)},
			Details: &proto.UsageAccountDetails{Email: email, Plan: plan},
		}
		return a
	}
	unnamedCLI := func(at time.Time, used float64) proto.UsageAccount {
		return proto.UsageAccount{
			Provider: "claude", Name: "Claude Max 20x", Plan: "max 20x", Local: true, Origin: "m2/0", Machines: []string{"m2"}, SampledAt: at,
			Windows: []proto.UsageWindow{uw("5h", 300, used, five), uw("7d", 10080, used, week)},
		}
	}

	// 1. Newer unnamed CLI merged with older named drop (Details.Plan == ""): never leak "max 20x".
	gotNewerCLI := mergeUsageAccounts([]proto.UsageAccount{
		namedSeat("other@example.com", "", now.Add(-10*time.Minute), 12),
		unnamedCLI(now.Add(-time.Minute), 26),
	}, now)
	if len(gotNewerCLI) != 1 || gotNewerCLI[0].Plan != "" || gotNewerCLI[0].Name != "Claude" {
		t.Fatalf("newer unnamed CLI leaked plan onto named seat: %+v", gotNewerCLI)
	}
	if det := usageAccountDetails(gotNewerCLI); det[0].Name != "other@example.com" || det[0].Plan != "" {
		t.Fatalf("details view leaked plan with newer unnamed CLI: %+v", det)
	}

	// 2. Older unnamed CLI merged with newer named drop (Details.Plan == ""): never fill "max 20x".
	gotOlderCLI := mergeUsageAccounts([]proto.UsageAccount{
		namedSeat("other@example.com", "", now.Add(-time.Minute), 12),
		unnamedCLI(now.Add(-10*time.Minute), 26),
	}, now)
	if len(gotOlderCLI) != 1 || gotOlderCLI[0].Plan != "" || gotOlderCLI[0].Name != "Claude" {
		t.Fatalf("older unnamed CLI leaked plan onto named seat: %+v", gotOlderCLI)
	}
	if det := usageAccountDetails(gotOlderCLI); det[0].Name != "other@example.com" || det[0].Plan != "" {
		t.Fatalf("details view leaked plan with older unnamed CLI: %+v", det)
	}

	// 3. Named drop with explicit Details.Plan == "pro" + newer unnamed CLI ("max 20x"): Details.Plan wins in details.
	gotExplicitPlan := mergeUsageAccounts([]proto.UsageAccount{
		namedSeat("other@example.com", "pro", now.Add(-10*time.Minute), 12),
		unnamedCLI(now.Add(-time.Minute), 26),
	}, now)
	if len(gotExplicitPlan) != 1 || gotExplicitPlan[0].Plan != "" || gotExplicitPlan[0].Name != "Claude" {
		t.Fatalf("shared view leaked unnamed plan over named seat: %+v", gotExplicitPlan)
	}
	if det := usageAccountDetails(gotExplicitPlan); det[0].Name != "other@example.com" || det[0].Plan != "pro" {
		t.Fatalf("details view lost explicit Details.Plan: %+v", det)
	}

	// 4. Unnamed status drop + unnamed CLI still adopts "max 20x" normally.
	unnamedDrop := proto.UsageAccount{
		Provider: "claude", Name: "Claude", Local: true, Origin: "m1/0", Machines: []string{"m1"}, SampledAt: now.Add(-time.Minute),
		Windows: []proto.UsageWindow{uw("5h", 300, 12, five), uw("7d", 10080, 12, week)},
	}
	gotUnnamed := mergeUsageAccounts([]proto.UsageAccount{unnamedDrop, unnamedCLI(now.Add(-5*time.Minute), 26)}, now)
	if len(gotUnnamed) != 1 || gotUnnamed[0].Plan != "max 20x" || gotUnnamed[0].Name != "Claude Max 20x" {
		t.Fatalf("unnamed group failed to adopt unnamed CLI plan: %+v", gotUnnamed)
	}

	// 5. Legacy/contaminated named sample (older node or restored windows.json with top-level Plan="max 20x"
	//    and Details.Plan==""): hub must ignore heuristic top-level Plan both standalone and merged, and
	//    usageAccountDetails must never fall back to it.
	contaminated := namedSeat("other@example.com", "", now.Add(-5*time.Minute), 18)
	contaminated.Name, contaminated.Plan = "Claude Max 20x", "max 20x"
	for name, samples := range map[string][]proto.UsageAccount{
		"standalone":     {contaminated},
		"with newer CLI": {contaminated, unnamedCLI(now.Add(-time.Minute), 26)},
		"with older CLI": {contaminated, unnamedCLI(now.Add(-10*time.Minute), 26)},
	} {
		merged := mergeUsageAccounts(samples, now)
		if len(merged) != 1 || merged[0].Plan != "" || merged[0].Name != "Claude" {
			t.Fatalf("%s: contaminated named seat kept heuristic plan: %+v", name, merged)
		}
		if det := usageAccountDetails(merged); det[0].Name != "other@example.com" || det[0].Plan != "" {
			t.Fatalf("%s: details view leaked contaminated plan: %+v", name, det)
		}
	}
	if direct := usageAccountDetails([]proto.UsageAccount{contaminated}); direct[0].Name != "other@example.com" || direct[0].Plan != "" {
		t.Fatalf("direct usageAccountDetails leaked contaminated top-level plan: %+v", direct)
	}

	// 6. Gateway/extension row with a folded named seat keeps the gateway's own Plan when Details.Plan == "".
	gw := proto.UsageAccount{
		Provider: "claude", Name: "Pool seat", Plan: "max", Sources: []string{"Extension"}, Origin: "ext#0",
		SampledAt: now.Add(-2 * time.Minute), Windows: []proto.UsageWindow{uw("5h", 300, 25, five), uw("7d", 10080, 40, week)},
	}
	mergedGW := mergeUsageAccounts([]proto.UsageAccount{gw, namedSeat("a@example.com", "", now.Add(-time.Minute), 28)}, now)
	if len(mergedGW) != 1 || mergedGW[0].Plan != "max" {
		t.Fatalf("gateway row lost its own plan: %+v", mergedGW)
	}
	if det := usageAccountDetails(mergedGW); det[0].Name != "a@example.com" || det[0].Plan != "max" {
		t.Fatalf("gateway details projection lost gateway plan: %+v", det)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
