package assistant

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func paceAt(now time.Time, label string, minutes int, elapsed time.Duration, used float64, model string) proto.UsageWindow {
	reset := now.Add(time.Duration(minutes)*time.Minute - elapsed)
	return proto.UsageWindow{Label: label, WindowMinutes: minutes, UsedPercent: used, ResetsAt: &reset, Model: model}
}

func TestHeadroomPace(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	short := func(elapsed time.Duration, used float64) proto.UsageWindow {
		return paceAt(now, "5h", 300, elapsed, used, "")
	}
	long := func(elapsed time.Duration, used float64) proto.UsageWindow {
		return paceAt(now, "7d", 10080, elapsed, used, "")
	}
	group := func(elapsed time.Duration, used float64) proto.UsageWindow {
		return paceAt(now, "5h", 300, elapsed, used, "Alpha and Beta models")
	}
	acct := func(id string, ws ...proto.UsageWindow) proto.UsageAccount {
		return proto.UsageAccount{ID: id, Provider: "claude", Windows: ws, SampledAt: now}
	}
	past := now.Add(-time.Minute)
	overStart := now.Add(-time.Hour) // the 5 h window below started an hour ago
	share := 30.0 / 85
	overRecovers := overStart.Add(time.Duration(share * float64(5*time.Hour)))
	cases := []struct {
		name      string
		accounts  []proto.UsageAccount
		provider  string
		model     string
		known     bool
		stale     bool
		h         float64
		recovers  *time.Time
		nAccounts int
	}{
		{name: "one hour into 5h: the elapsed share less the reserve", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 0))},
			provider: "claude", known: true, h: 0.17, nAccounts: 1},
		{name: "start share before it is reached", accounts: []proto.UsageAccount{acct("a", short(30*time.Minute, 10))},
			provider: "claude", known: true, h: 0.07, nAccounts: 1},
		{name: "weekly window past its start share", accounts: []proto.UsageAccount{acct("a", long(36*time.Hour, 5))},
			provider: "claude", known: true, h: (1.5/7*90 - 5) / 100, nAccounts: 1},
		{name: "weekly start share right after a reset", accounts: []proto.UsageAccount{acct("a", long(time.Hour, 0))},
			provider: "claude", known: true, h: 0.9 / 7, nAccounts: 1},
		{name: "an account is its tightest window", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 0), long(36*time.Hour, 5))},
			provider: "claude", known: true, h: (1.5/7*90 - 5) / 100, nAccounts: 1},
		{name: "over pace: no headroom, recovers when elapsed catches up", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 30))},
			provider: "claude", known: true, h: 0, recovers: &overRecovers, nAccounts: 1},
		{name: "over pace past the window's end recovers at the reset", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 90))},
			provider: "claude", known: true, h: 0, recovers: func() *time.Time { r := now.Add(4 * time.Hour); return &r }(), nAccounts: 1},
		{name: "accounts sum, one over pace adds nothing", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 30)), acct("b", short(time.Hour, 0))},
			provider: "claude", known: true, h: 0.17, nAccounts: 2},
		{name: "an account seen twice counts once", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 0)), acct("a", short(time.Hour, 0))},
			provider: "claude", known: true, h: 0.17, nAccounts: 1},
		{name: "stale is unknown, never full", accounts: []proto.UsageAccount{func() proto.UsageAccount { a := acct("a", short(time.Hour, 0)); a.Stale = true; return a }()},
			provider: "claude", stale: true},
		{name: "past stale_at is stale", accounts: []proto.UsageAccount{func() proto.UsageAccount { a := acct("a", short(time.Hour, 0)); a.StaleAt = &past; return a }()},
			provider: "claude", stale: true},
		{name: "a stale account next to a fresh one is left out", accounts: []proto.UsageAccount{func() proto.UsageAccount { a := acct("a", short(time.Hour, 0)); a.Stale = true; return a }(), acct("b", short(time.Hour, 7))},
			provider: "claude", known: true, h: 0.10, nAccounts: 1},
		{name: "no reading for the provider is unknown", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 0))}, provider: "codex"},
		{name: "unknown provider is unknown", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 0))}, provider: ""},
		{name: "a window without a reset time is unknown", accounts: []proto.UsageAccount{acct("a", proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 1})}, provider: "claude"},
		{name: "a balance-only account is unknown", accounts: []proto.UsageAccount{{ID: "a", Provider: "claude", Balance: &proto.UsageBalance{Amount: "1.00", Currency: "USD"}}}, provider: "claude"},
		{name: "a per-model window applies to its group", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 0), group(time.Hour, 10))},
			provider: "claude", model: "alpha-large-2", known: true, h: 0.07, nAccounts: 1},
		{name: "a per-model window of another group does not", accounts: []proto.UsageAccount{acct("a", short(time.Hour, 0), group(time.Hour, 10))},
			provider: "claude", model: "gamma-1", known: true, h: 0.17, nAccounts: 1},
		{name: "only per-model windows and no model is unknown", accounts: []proto.UsageAccount{acct("a", group(time.Hour, 0))}, provider: "claude"},
		{name: "agy reads the antigravity accounts", accounts: []proto.UsageAccount{{ID: "g", Provider: "antigravity", Windows: []proto.UsageWindow{short(time.Hour, 0)}}},
			provider: "agy", known: true, h: 0.17, nAccounts: 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := headroomOf(c.accounts, c.provider, c.model, now)
			if got.Known != c.known || got.Stale != c.stale || got.Accounts != c.nAccounts {
				t.Fatalf("known/stale/accounts = %v/%v/%d, want %v/%v/%d (%+v)", got.Known, got.Stale, got.Accounts, c.known, c.stale, c.nAccounts, got)
			}
			if math.Abs(got.H-c.h) > 1e-9 || math.Abs(got.Percent-c.h*100) > 1e-7 {
				t.Fatalf("H = %v (%v%%), want %v", got.H, got.Percent, c.h)
			}
			switch {
			case c.recovers == nil && got.RecoversAt != nil:
				t.Fatalf("recovers at %v, want none", got.RecoversAt)
			case c.recovers != nil && (got.RecoversAt == nil || got.RecoversAt.Sub(*c.recovers).Abs() > time.Second):
				t.Fatalf("recovers at %v, want %v", got.RecoversAt, c.recovers)
			}
		})
	}
}

func TestUsageWindowMinutes(t *testing.T) {
	for _, c := range []struct {
		w    proto.UsageWindow
		want int
	}{
		{proto.UsageWindow{Label: "5h"}, 300},
		{proto.UsageWindow{Label: "7d", WindowMinutes: 1}, 10080},
		{proto.UsageWindow{Label: "45m"}, 45},
		{proto.UsageWindow{Label: "weekly", WindowMinutes: 10080}, 10080},
		{proto.UsageWindow{}, 0},
	} {
		if got := usageWindowMinutes(c.w); got != c.want {
			t.Errorf("%+v: %d, want %d", c.w, got, c.want)
		}
	}
	if paceFor(300) != paceShort || paceFor(10080) != paceLong || paceFor(60) != paceShort {
		t.Fatal("pace parameters by window length")
	}
}

func TestUsageAccountsComeFromTheDevices(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	devs := &fleetDevs{accounts: []proto.UsageAccount{{ID: "a", Provider: "codex", Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")}}}}
	s := withKnowledge(&Service{devs: devs})
	got := headroomOf(s.usageAccounts(context.Background()), "codex", "", now)
	if !got.Known || math.Abs(got.H-0.17) > 1e-9 {
		t.Fatalf("headroom from the devices = %+v", got)
	}
	if (withKnowledge(&Service{})).usageAccounts(context.Background()) != nil {
		t.Fatal("no fleet is no accounts")
	}
}

func TestCandidateHeadroomLocalSubscriptionScopedPerMachine(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	setupTwoMachines := func(t *testing.T) (*Service, *fleetDevs) {
		t.Helper()
		f := newFakeHub()
		// Distinct canonical IDs with intentionally identical display names to verify ID-based scoping.
		f.devices = []Device{
			{ID: "machine-a", Name: "Workstation", Home: "/home/me", Online: true, Reachable: true},
			{ID: "machine-b", Name: "Workstation", Home: "/home/me", Online: true, Reachable: true},
		}
		d := newFleetDevs()
		d.add("machine-a", "Workstation")
		d.add("machine-b", "Workstation")
		st := &memStore{}
		s := New(Options{Hub: f, Store: func() Store { return st }, Logf: t.Logf, Devices: d})
		putRcLaunchers(t, s, map[string][]proto.Launcher{
			"machine-a": {{Name: "agy", Source: "agy", Agent: "agy"}, {Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}},
			"machine-b": {{Name: "agy", Source: "agy", Agent: "agy"}, {Name: "claude", Agent: "claude"}, {Name: "codex", Agent: "codex"}},
		})
		return s, d
	}

	t.Run("distinct local accounts yield per-machine headroom with higher-headroom machine winning", func(t *testing.T) {
		s, d := setupTwoMachines(t)
		ctx := context.Background()
		// Machine A: 86% used (14% left -> over pace, H=0; ordered reserve 85-86 < 0 -> H=0).
		// Machine B: 4% used (96% left -> pace elapsed 3h/5h * 85 - 4 = 47pp; ordered 85-4 = 81pp).
		d.accounts = []proto.UsageAccount{
			{
				ID: "agy-a", Provider: "antigravity", Local: true, Origin: "machine-a/0",
				Machines: []string{"Workstation"}, MachineIDs: []wireids.MachineID{"machine-a"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, 3*time.Hour, 86, "Gemini models")},
			},
			{
				ID: "agy-b", Provider: "antigravity", Local: true, Origin: "machine-b/0",
				Machines: []string{"Workstation"}, MachineIDs: []wireids.MachineID{"machine-b"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, 3*time.Hour, 4, "Gemini models")},
			},
		}

		hA := s.candidateHeadroomAtFor(ctx, d.accounts, "machine-a", "agy", "gemini", now, candidatePolicyPace)
		hB := s.candidateHeadroomAtFor(ctx, d.accounts, "machine-b", "agy", "gemini", now, candidatePolicyPace)
		if !hA.Known || hA.Accounts != 1 || hA.H != 0 || hA.RecoversAt == nil {
			t.Fatalf("machine-a pace headroom = %+v, want known 1 exhausted account", hA)
		}
		if !hB.Known || hB.Accounts != 1 || math.Abs(hB.H-0.47) > 1e-9 {
			t.Fatalf("machine-b pace headroom = %+v, want known 1 account H=0.47", hB)
		}
		if hB.H <= hA.H {
			t.Fatalf("expected machine-b headroom (%v) > machine-a headroom (%v)", hB.H, hA.H)
		}

		// Under ordered policy as well, machine B has strictly more headroom than machine A.
		oA := s.candidateHeadroomAtFor(ctx, d.accounts, "machine-a", "agy", "gemini", now, candidatePolicyOrdered)
		oB := s.candidateHeadroomAtFor(ctx, d.accounts, "machine-b", "agy", "gemini", now, candidatePolicyOrdered)
		if !oA.Known || oA.H != 0 || !oB.Known || math.Abs(oB.H-0.81) > 1e-9 {
			t.Fatalf("ordered headroom A=%+v B=%+v, want A=0 B=0.81", oA, oB)
		}
	})

	t.Run("shared local account folded across two machines gives identical headroom on both", func(t *testing.T) {
		s, d := setupTwoMachines(t)
		ctx := context.Background()
		// Origin only retains machine-a/0 after mergeUsageAccounts; MachineIDs retains both.
		shared := proto.UsageAccount{
			ID: "codex-shared", Provider: "codex", Local: true, Origin: "machine-a/0",
			Machines: []string{"Workstation"}, MachineIDs: []wireids.MachineID{"machine-a", "machine-b"}, SampledAt: now,
			Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 5, "")},
		}
		// Pass-through extension row merged with a shared local Claude account also retains both MachineIDs.
		sharedPass := proto.UsageAccount{
			ID: "claude-shared-pass", Provider: "claude", Local: true, Pass: true, Origin: "ext#0",
			Sources: []string{"Extension"}, Machines: []string{"Workstation"},
			MachineIDs: []wireids.MachineID{"machine-a", "machine-b"}, SampledAt: now,
			Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 7, "")},
		}
		d.accounts = []proto.UsageAccount{shared, sharedPass}

		codexA := s.candidateHeadroomAt(ctx, d.accounts, "machine-a", "codex", "gpt-5", now)
		codexB := s.candidateHeadroomAt(ctx, d.accounts, "machine-b", "codex", "gpt-5", now)
		if !codexA.Known || !codexB.Known || codexA.Accounts != 1 || codexB.Accounts != 1 || math.Abs(codexA.H-0.12) > 1e-9 || codexA.H != codexB.H {
			t.Fatalf("shared codex headroom A=%+v B=%+v, want both known H=0.12", codexA, codexB)
		}

		claudeA := s.candidateHeadroomAt(ctx, d.accounts, "machine-a", "claude", "claude-opus-5-5", now)
		claudeB := s.candidateHeadroomAt(ctx, d.accounts, "machine-b", "claude", "claude-opus-5-5", now)
		if !claudeA.Known || !claudeB.Known || claudeA.Accounts != 1 || claudeB.Accounts != 1 || math.Abs(claudeA.H-0.10) > 1e-9 || claudeA.H != claudeB.H {
			t.Fatalf("shared pass-through claude headroom A=%+v B=%+v, want both known H=0.10", claudeA, claudeB)
		}
	})

	t.Run("stale or missing local sample never borrows another machine, gateway, or provider-wide capacity", func(t *testing.T) {
		s, d := setupTwoMachines(t)
		ctx := context.Background()
		past := now.Add(-time.Minute)

		// Machine A has only a stale antigravity sample; machine B has a fresh one; provider capacity is populated.
		d.accounts = []proto.UsageAccount{
			{
				ID: "agy-a-stale", Provider: "antigravity", Local: true, Origin: "machine-a/0",
				Machines: []string{"Workstation"}, MachineIDs: []wireids.MachineID{"machine-a"},
				SampledAt: now.Add(-2 * time.Hour), StaleAt: &past,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "Gemini models")},
			},
			{
				ID: "agy-b-fresh", Provider: "antigravity", Local: true, Origin: "machine-b/0",
				Machines: []string{"Workstation"}, MachineIDs: []wireids.MachineID{"machine-b"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 2, "Gemini models")},
			},
			// Machine B has a fresh local claude sample and a gateway also reports claude; machine A has none.
			{
				ID: "claude-b-fresh", Provider: "claude", Local: true, Origin: "machine-b/0",
				Machines: []string{"Workstation"}, MachineIDs: []wireids.MachineID{"machine-b"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 2, "")},
			},
			{
				ID: "claude-gw", Provider: "claude", Ref: "pool-a:acct-1", Origin: "pool-a:acct-1",
				Sources: []string{"Pool A"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")},
			},
		}
		d.capacity = proto.CapacitySnapshot{
			CheckedAt: now,
			Providers: []proto.ProviderCapacity{
				{Provider: "antigravity", Accounts: 2, Available: 1},
				{Provider: "claude", Accounts: 2, Available: 2},
			},
		}

		staleA := s.candidateHeadroomAt(ctx, d.accounts, "machine-a", "agy", "gemini", now)
		if staleA.Known || !staleA.Stale {
			t.Fatalf("machine-a stale agy headroom = %+v, want known=false stale=true", staleA)
		}
		freshB := s.candidateHeadroomAt(ctx, d.accounts, "machine-b", "agy", "gemini", now)
		if !freshB.Known || freshB.Accounts != 1 || math.Abs(freshB.H-0.15) > 1e-9 {
			t.Fatalf("machine-b fresh agy headroom = %+v, want known H=0.15", freshB)
		}

		// Machine A has no local claude sample: must stay unknown, never borrowing machine B, Pool A, or CapacitySnapshot.
		missingA := s.candidateHeadroomAt(ctx, d.accounts, "machine-a", "claude", "claude-opus-5-5", now)
		if missingA.Known || missingA.Stale {
			t.Fatalf("machine-a missing claude headroom = %+v, want unknown (known=false stale=false)", missingA)
		}
		freshClaudeB := s.candidateHeadroomAt(ctx, d.accounts, "machine-b", "claude", "claude-opus-5-5", now)
		if !freshClaudeB.Known || freshClaudeB.Accounts != 1 || math.Abs(freshClaudeB.H-0.15) > 1e-9 {
			t.Fatalf("machine-b fresh claude headroom = %+v, want known H=0.15", freshClaudeB)
		}
	})

	t.Run("gateway pool path stays shared across machines and ignores machine-local accounts", func(t *testing.T) {
		s, d := setupTwoMachines(t)
		ctx := context.Background()
		withLauncherGroups(s, LauncherGroup{
			Name: "gw", Launchers: []string{"gw-claude"}, Cap: 2,
			QuotaPool: &GatewayQuotaPool{Source: "pool-a", Provider: "claude"},
		})
		d.accounts = []proto.UsageAccount{
			{
				ID: "claude-a-local", Provider: "claude", Local: true, Origin: "machine-a/0",
				Machines: []string{"Workstation"}, MachineIDs: []wireids.MachineID{"machine-a"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 95, "")},
			},
			{
				ID: "claude-b-local", Provider: "claude", Local: true, Origin: "machine-b/0",
				Machines: []string{"Workstation"}, MachineIDs: []wireids.MachineID{"machine-b"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 0, "")},
			},
			{
				ID: "pool-a-1", Provider: "claude", Ref: "pool-a:acct-1", Origin: "pool-a:acct-1",
				Sources: []string{"Pool A"}, SampledAt: now,
				Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 7, "")},
			},
		}

		gwA := s.candidateHeadroomAt(ctx, d.accounts, "machine-a", "gw-claude", "claude-opus-5-5", now)
		gwB := s.candidateHeadroomAt(ctx, d.accounts, "machine-b", "gw-claude", "claude-opus-5-5", now)
		if !gwA.Known || !gwB.Known || gwA.Accounts != 1 || gwB.Accounts != 1 || math.Abs(gwA.H-0.10) > 1e-9 || gwA.H != gwB.H {
			t.Fatalf("gateway pool headroom A=%+v B=%+v, want both known pool-a H=0.10", gwA, gwB)
		}
	})
}

func TestQuotaWarningLeavesDispatchWindowsUnchanged(t *testing.T) {
	now := time.Now()
	reset := now.Add(time.Hour)
	accounts := []proto.UsageAccount{{Provider: "agy", Windows: []proto.UsageWindow{
		{Label: "5h", Model: "Third-party", UsedPercent: 100, ResetsAt: &reset},
	}}}
	before := headroomOf(accounts, "agy", "claude-opus", now)
	observed := headroomOf(models.QuotaWarningAccounts(accounts), "agy", "claude-opus", now)
	if !observed.Known || observed.H != 0 || !observed.limit.ok || observed.limit.used != 100 {
		t.Fatalf("missing planning observation: %+v", observed)
	}
	if after := headroomOf(accounts, "agy", "claude-opus", now); after != before || accounts[0].Windows[0].Model != "Third-party" {
		t.Fatalf("planning changed dispatch inputs: %+v, %+v", before, after)
	}
}

// quotaWarningJSON is the warning as the tools show it, without recovers_at (checked on its own where it matters).
func quotaWarningJSON(t *testing.T, policy string, h candidateHeadroom, now time.Time) string {
	t.Helper()
	w, ok := models.BuildProfileQuotaWarning("launcher", "model", policy == candidatePolicyOrdered, h, now)
	if !ok {
		return ""
	}
	w.RecoversAt = ""
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestBuildProfileQuotaWarningFromWindows(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { t := now.Add(d); return &t }
	account := func(id string, windows ...proto.UsageWindow) proto.UsageAccount {
		return proto.UsageAccount{ID: id, Provider: "claude", Windows: windows}
	}
	const prefix = `{"launcher":"launcher","model":"model","percent":0,`
	for _, tc := range []struct {
		name     string
		policy   string
		accounts []proto.UsageAccount
		want     string
	}{{
		// A week one day in, a quarter used: ahead of pace, so no dispatch headroom, with three quarters still left.
		// The 5 h window still has headroom, so the 7 d window is the tightest.
		name:   "ahead of pace with quota left",
		policy: candidatePolicyPace,
		accounts: []proto.UsageAccount{account("a",
			proto.UsageWindow{Label: "5h", UsedPercent: 10, ResetsAt: at(4 * time.Hour)},
			proto.UsageWindow{Label: "7d", UsedPercent: 25, ResetsAt: at(6 * 24 * time.Hour)})},
		want: prefix + `"basis":"pace_headroom","used_percent":25,"remaining_percent":75,"pace_deficit_pp":12.1}`,
	}, {
		name:     "exhausted",
		policy:   candidatePolicyPace,
		accounts: []proto.UsageAccount{account("a", proto.UsageWindow{Label: "5h", UsedPercent: 100, ResetsAt: at(2 * time.Hour)})},
		want:     prefix + `"basis":"pace_headroom","used_percent":100,"remaining_percent":0,"pace_deficit_pp":49}`,
	}, {
		name:     "ordered policy at its reserve",
		policy:   candidatePolicyOrdered,
		accounts: []proto.UsageAccount{account("a", proto.UsageWindow{Label: "7d", UsedPercent: 95, ResetsAt: at(48 * time.Hour)})},
		want:     prefix + `"basis":"reserve_headroom","used_percent":95,"remaining_percent":5}`,
	}, {
		// The same reset: the account least past its reserve line.
		name:   "ordered tie takes the smallest deficit",
		policy: candidatePolicyOrdered,
		accounts: []proto.UsageAccount{
			account("a", proto.UsageWindow{Label: "7d", UsedPercent: 95, ResetsAt: at(48 * time.Hour)}),
			account("b", proto.UsageWindow{Label: "7d", UsedPercent: 92, ResetsAt: at(48 * time.Hour)}),
		},
		want: prefix + `"basis":"reserve_headroom","used_percent":92,"remaining_percent":8}`,
	}, {
		name:   "healthy",
		policy: candidatePolicyPace,
		accounts: []proto.UsageAccount{
			account("a", proto.UsageWindow{Label: "5h", UsedPercent: 5, ResetsAt: at(4 * time.Hour)}),
		},
	}, {
		name:     "unknown",
		policy:   candidatePolicyPace,
		accounts: []proto.UsageAccount{account("a", proto.UsageWindow{Label: "5h", UsedPercent: 100})},
	}, {
		name:   "stale",
		policy: candidatePolicyPace,
		accounts: []proto.UsageAccount{{ID: "a", Provider: "claude", Stale: true,
			Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 100, ResetsAt: at(time.Hour)}}}},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			h := headroomOfFor(tc.accounts, "claude", "", now, tc.policy)
			if got := quotaWarningJSON(t, tc.policy, h, now); got != tc.want {
				t.Errorf("warning:\ngot  %s\nwant %s", got, tc.want)
			}
		})
	}
}

func TestBuildProfileQuotaWarningTakesTheAccountThatRecoversFirst(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	reset := now.Add(4 * time.Hour)
	// Both are past an hour's pace share (17 points): 80 used recovers at 4.7 h of 5, 50 used at 2.9 h.
	h := headroomOfFor([]proto.UsageAccount{
		{ID: "late", Provider: "claude", Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 80, ResetsAt: &reset}}},
		{ID: "early", Provider: "claude", Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 50, ResetsAt: &reset}}},
	}, "claude", "", now, candidatePolicyPace)
	w, ok := models.BuildProfileQuotaWarning("launcher", "", false, h, now)
	if !ok || h.RecoversAt == nil {
		t.Fatalf("no warning: %+v", h)
	}
	window := 5 * time.Hour
	recovers := reset.Add(-window).Add(time.Duration(50.0 / 85 * float64(window)))
	if d := h.RecoversAt.Sub(recovers); d < -time.Second || d > time.Second || w.RecoversAt != h.RecoversAt.Format(time.RFC3339Nano) {
		t.Errorf("recovers_at = %s (headroom %s), want about %s", w.RecoversAt, h.RecoversAt, recovers)
	}
	if w.UsedPercent == nil || *w.UsedPercent != 50 || *w.RemainingPercent != 50 || *w.PaceDeficitPP != 33 {
		t.Errorf("observed the wrong account: %+v", w)
	}
}

func TestBuildProfileQuotaWarningFallbacksInventNoUse(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	recovers := now.Add(time.Hour)
	const want = `{"launcher":"launcher","model":"model","percent":0,"basis":"capacity"}`
	for name, h := range map[string]candidateHeadroom{
		"capacity": capacityHeadroom(proto.CapacitySnapshot{Providers: []proto.ProviderCapacity{
			{Provider: "claude", Accounts: 2, EarliestRecovery: &recovers},
		}}, "claude"),
		"inventory": inventoryHeadroom(proto.GatewayAccounts{Accounts: []proto.GatewayAccount{
			{Source: "pool-a", Provider: "claude", Status: "cooldown", CooldownUntil: &recovers},
		}}, GatewayQuotaPool{Source: "pool-a", Provider: "claude"}, "", now),
	} {
		for _, policy := range []string{candidatePolicyPace, candidatePolicyOrdered} {
			if got := quotaWarningJSON(t, policy, h, now); got != want {
				t.Errorf("%s %s:\ngot  %s\nwant %s", name, policy, got, want)
			}
		}
		if w, _ := models.BuildProfileQuotaWarning("launcher", "model", false, h, now); w.RecoversAt != recovers.Format(time.RFC3339Nano) {
			t.Errorf("%s recovers_at = %q", name, w.RecoversAt)
		}
	}
}

// The candidates route serializes candidateHeadroom: the observed window stays out of its JSON.
func TestCandidateHeadroomJSONKeepsItsShape(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	h := headroomOfFor([]proto.UsageAccount{
		{ID: "a", Provider: "claude", Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 100, ResetsAt: &reset}}},
	}, "claude", "", now, candidatePolicyPace)
	if !h.limit.ok {
		t.Fatalf("no observed window: %+v", h)
	}
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"known":true,"h":0,"percent":0,"stale":false,"accounts":1,"recovers_at":"` + reset.Format(time.RFC3339Nano) + `"}`
	if string(raw) != want || strings.Contains(string(raw), "used") {
		t.Errorf("headroom JSON:\ngot  %s\nwant %s", raw, want)
	}
}
