package orcart_test

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// A fit and its restore as Orca 1.4.284 answers them (checked live): the size before a first fit, a fit over a fit,
// a restore by another client refused, the computer taking the fit back, and a restore with nothing to give back.
func TestFitAndUnfit(t *testing.T) {
	f := orcarttest.New(t)
	f.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "w", "/w", "main", "shell", ""))
	c := client(f, &logs{})
	ctx := context.Background()
	tg := orcart.Target{Handle: "term_1", Incarnation: "inc-term_1"}

	fit, err := c.Fit(ctx, tg, orcart.ClientID, 60, 20)
	if err != nil {
		t.Fatal(err)
	}
	if cols, rows := fit.Size(); cols != 60 || rows != 20 {
		t.Fatalf("fitted %dx%d", cols, rows)
	}
	if cols, rows := fit.Before(); cols != 120 || rows != 40 {
		t.Fatalf("before %dx%d", cols, rows)
	}
	small, err := c.Fit(ctx, tg, orcart.ClientID, 5, 2) // Orca keeps a fit within 20 × 8 and up
	if err != nil {
		t.Fatal(err)
	}
	if cols, rows := small.Size(); cols != 20 || rows != 8 {
		t.Fatalf("fitted %dx%d", cols, rows)
	}
	if _, err := c.Unfit(ctx, tg, "someone-else"); !orcart.FitNotOwned(err) || orcart.FitGone(err) {
		t.Fatalf("another client's restore = %v", err)
	}
	back, err := c.Unfit(ctx, tg, orcart.ClientID)
	if err != nil {
		t.Fatal(err)
	}
	if cols, rows := back.Size(); cols != 120 || rows != 40 {
		t.Fatalf("given back %dx%d", cols, rows)
	}
	if _, err := c.Unfit(ctx, tg, orcart.ClientID); !orcart.FitGone(err) {
		t.Fatalf("a second restore = %v", err)
	}
	if _, err := c.Fit(ctx, tg, orcart.ClientID, 60, 20); err != nil {
		t.Fatal(err)
	}
	f.Reclaim("term_1")
	if _, err := c.Unfit(ctx, tg, orcart.ClientID); !orcart.FitGone(err) {
		t.Fatalf("a restore after the computer took it back = %v", err)
	}
	if mode, phone, err := c.DisplayMode(ctx, tg); err != nil || mode != "desktop" || phone {
		t.Fatalf("display mode %q phone %v: %v", mode, phone, err)
	}
	if _, err := c.Unfit(ctx, orcart.Target{Handle: "term_gone"}, orcart.ClientID); !orcart.FitGone(err) {
		t.Fatalf("a restore of a terminal Orca has no process for = %v", err)
	}
	// The fit takes no incarnation fence: Orca's schema has none, and none is sent.
	for _, p := range f.Params(orcart.FitMethod) {
		if _, ok := p["expectedIncarnationId"]; ok {
			t.Fatalf("sent %v", p)
		}
	}
	if inv := f.Invalid(); len(inv) != 0 {
		t.Fatalf("requests Orca's schema refuses: %v", inv)
	}
}

// Orca's own auto-restore setting is read, never set; off by default.
func TestAutoRestoreFitIsRead(t *testing.T) {
	f := orcarttest.New(t)
	c := client(f, &logs{})
	if ms, on, err := c.AutoRestoreFit(context.Background()); err != nil || on || ms != 0 {
		t.Fatalf("auto-restore %d %v: %v", ms, on, err)
	}
	f.SetAutoRestoreFit(5000)
	if ms, on, err := c.AutoRestoreFit(context.Background()); err != nil || !on || ms != 5000 {
		t.Fatalf("auto-restore %d %v: %v", ms, on, err)
	}
	if n := f.Count("terminal.setAutoRestoreFit"); n != 0 {
		t.Fatalf("set Orca's setting %d times", n)
	}
}

// An Orca without the call answers method_not_found, which is neither gone nor another's.
func TestFitOnAnOlderOrca(t *testing.T) {
	f := orcarttest.New(t)
	f.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "w", "/w", "main", "shell", ""))
	f.Lack(orcart.FitMethod)
	c := client(f, &logs{})
	_, err := c.Fit(context.Background(), orcart.Target{Handle: "term_1"}, orcart.ClientID, 60, 20)
	if !orcart.IsCode(err, "method_not_found") || orcart.FitGone(err) || orcart.FitNotOwned(err) {
		t.Fatalf("fit = %v", err)
	}
}
