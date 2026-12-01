package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A terminal no host streams (Orca's), fitted to the phone that drives it (#19324): the driver hears fitted, every other
// app reads the screen, and the relay's release paths give the node's fit back as they give herdr's control back.

// fitWord reads a message as "state WxH", "state: error", "plain" or "terminal: error"; "" for any other.
func fitWord(b []byte) string {
	var m struct {
		Type        string `json:"type"`
		State       string `json:"state"`
		Cols        int    `json:"cols"`
		Rows        int    `json:"rows"`
		Error       string `json:"error"`
		Unsupported bool   `json:"unsupported"`
	}
	_ = json.Unmarshal(b, &m)
	switch {
	case m.Type == "terminal_control" && m.Cols > 0:
		return fmt.Sprintf("%s %dx%d", m.State, m.Cols, m.Rows)
	case m.Type == "terminal_control":
		return m.State + ": " + m.Error
	case m.Type == "terminal" && m.Unsupported:
		return "plain"
	case m.Type == "terminal":
		return "terminal: " + m.Error
	}
	return ""
}

// enClient is an app that reads the hub's words in English.
func enClient() *client { return &client{out: make(chan []byte, 64), acceptLang: "en"} }

// awaitMessages waits up to 3 s for want, then until the client has been quiet for 30 ms, so that nothing more came.
func awaitMessages(t *testing.T, c *client, want ...string) {
	t.Helper()
	var got []string
	deadline := time.After(3 * time.Second)
	quiet := false
	for !quiet {
		wait := deadline
		if len(got) >= len(want) {
			wait = time.After(30 * time.Millisecond)
		}
		select {
		case b := <-c.out:
			if m := fitWord(b); m != "" {
				got = append(got, m)
			}
		case <-wait:
			quiet = true
		}
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("messages %q, want %q", got, want)
	}
}

// The phone that can drive a fitted terminal gets it fitted to its grid, an app that only watches reads the screen,
// the keepalive renews the fit, and the driver leaving gives it back: to a plain watch while another app remains, by
// unwatch once the last one leaves.
func TestTerminalFitDrivesAndGivesBack(t *testing.T) {
	tn := newTermNode(t)
	tn.fits = true
	h, ctx := tn.hub, context.Background()
	phone := enClient()
	web := enClient()
	h.terminalSubscribeFit(ctx, phone, "m1", "s1", "", 0, &termCtl{44, 30}, false, true)
	awaitMessages(t, phone, "fitted 44x30")
	h.terminalSubscribe(ctx, web, "m1", "s1", "", 0, nil, false)
	awaitMessages(t, web, "plain")
	h.terminalInput(phone, "m1", "s1", "", &termCtl{44, 18}, 0, nil) // the keyboard came up: the node keeps its one fit
	h.terminalSubscribeFit(ctx, phone, "m1", "s1", "", 0, &termCtl{44, 18}, false, true)
	awaitMessages(t, phone, "fitted 44x30") // continuing: still the size it was fitted to, no new fit
	if got := tn.await(t, 2); got[0] != "fit 44x30 takeover=false" || !strings.HasPrefix(got[1], "terminal.resize") {
		t.Fatalf("node got %q", got)
	}
	h.terms.mu.Lock()
	r := h.terms.relays[[2]string{"m1", "s1"}]
	kept := r.controller == phone && r.synced != nil && r.fitted
	h.terms.mu.Unlock()
	if !kept {
		t.Fatal("the fitted relay is not kept as driven (no keepalive would renew it)")
	}
	h.terminalUnsubscribe(phone, "m1", "s1") // the web still reads it: back to a plain watch, which gives the fit back
	if got := tn.await(t, 3); got[2] != "plain" {
		t.Fatalf("after the driver left: %q", got)
	}
	awaitMessages(t, web, "plain")
}

// The last app leaving a fitted terminal unwatches it.
func TestTerminalFitLastLeavesUnwatches(t *testing.T) {
	tn := newTermNode(t)
	tn.fits = true
	h, ctx := tn.hub, context.Background()
	phone := enClient()
	h.terminalSubscribeFit(ctx, phone, "m1", "s1", "", 0, &termCtl{44, 30}, false, true)
	awaitMessages(t, phone, "fitted 44x30")
	h.terminalDrop(phone) // its connection went
	if got := tn.await(t, 2); got[1] != "terminal.unwatch" {
		t.Fatalf("after the phone went: %q", got)
	}
}

// An app that does not say it can drive a fitted terminal is not fitted: the node is not asked to fit.
func TestTerminalFitOnlyForAnAppThatSaysSo(t *testing.T) {
	tn := newTermNode(t)
	tn.fits = true
	h, ctx := tn.hub, context.Background()
	old := enClient()
	h.terminalSubscribe(ctx, old, "m1", "s1", "", 0, &termCtl{44, 30}, false)
	if got := tn.await(t, 1); got[0] != "plain" {
		t.Fatalf("node got %q", got)
	}
}

// Someone at the computer takes the fitted terminal back: the driver hears so in its words, and the terminal is not
// fitted again on its own; the relay goes back to a plain watch.
func TestTerminalFitTakenBackAtTheComputer(t *testing.T) {
	tn := newTermNode(t)
	tn.fits = true
	h, ctx := tn.hub, context.Background()
	phone := enClient()
	h.terminalSubscribeFit(ctx, phone, "m1", "s1", "", 0, &termCtl{44, 30}, false, true)
	awaitMessages(t, phone, "fitted 44x30")
	h.terminalControlEndedBy("m1", "s1", "taken_over", true, true)
	awaitMessages(t, phone, "taken: Someone at the computer took this terminal back",
		"plain")
	if got := tn.await(t, 2); got[1] != "plain" {
		t.Fatalf("node got %q", got)
	}
}

// Another device taking a fitted terminal over is a drive of its own: the node fits it to that device, and the first
// hears it was taken.
func TestTerminalFitNewestDeviceDrives(t *testing.T) {
	tn := newTermNode(t)
	tn.fits = true
	h, ctx := tn.hub, context.Background()
	a := enClient()
	b := enClient()
	h.terminalSubscribeFit(ctx, a, "m1", "s1", "", 0, &termCtl{44, 30}, false, true)
	awaitMessages(t, a, "fitted 44x30")
	h.terminalSubscribeFit(ctx, b, "m1", "s1", "", 0, &termCtl{50, 25}, false, true)
	awaitMessages(t, b, "fitted 50x25")
	awaitMessages(t, a, "taken: Another device took over this terminal", "plain")
	if got := tn.await(t, 2); got[1] != "fit 50x25 takeover=false" {
		t.Fatalf("node got %q", got)
	}
}

// An app that can only drive a stream (the web's panel) asks to drive a terminal fitted to a phone: it reads the screen,
// and the phone keeps the terminal at its size.
func TestTerminalFitKeptFromAnAppThatCannotDriveIt(t *testing.T) {
	tn := newTermNode(t)
	tn.fits = true
	h, ctx := tn.hub, context.Background()
	phone, web := enClient(), enClient()
	h.terminalSubscribeFit(ctx, phone, "m1", "s1", "", 0, &termCtl{44, 30}, false, true)
	awaitMessages(t, phone, "fitted 44x30")
	h.terminalSubscribe(ctx, web, "m1", "s1", "", 0, &termCtl{120, 40}, false)
	awaitMessages(t, web, "plain")
	awaitMessages(t, phone)
	if got := tn.await(t, 1); len(got) != 1 {
		t.Fatalf("node got %q, want the one fit", got)
	}
	h.terminalInput(web, "m1", "s1", "x", nil, 0, nil) // it does not drive it
	if got := tn.await(t, 1); len(got) != 1 {
		t.Fatalf("node got %q", got)
	}
}

// Orca's own phone app has the terminal: busy, and the app's takeover fits it.
func TestTerminalFitAsksBeforeTakingOver(t *testing.T) {
	tn := newTermNode(t)
	tn.fits, tn.busy = true, true
	h, ctx := tn.hub, context.Background()
	phone := enClient()
	h.terminalSubscribeFit(ctx, phone, "m1", "s1", "", 0, &termCtl{44, 30}, false, true)
	awaitMessages(t, phone, "busy: Another program on the computer is using this terminal",
		"plain")
	h.terminalSubscribeFit(ctx, phone, "m1", "s1", "", 0, &termCtl{44, 30}, true, true)
	awaitMessages(t, phone, "fitted 44x30")
}
