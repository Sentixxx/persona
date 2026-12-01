package orcart

import (
	"context"
	"errors"
	"fmt"
)

// A terminal at a phone's size (#19324): terminal.resizeForClient's "mobile-fit" gives a terminal a client's columns
// and rows, the way Orca's own phone app fits one, and its "restore" gives the terminal back the size it had before.
// Orca keeps one fit per terminal, owned by the client id that made it: only that id restores it, and someone at the
// computer can take it back at any time (terminal.restoreFit, the restore in Orca's window), after which a restore
// answers no_active_override. All plain requests on the local socket, checked on isolated Orca 1.4.277 and 1.4.284
// runtimes; an older Orca answers method_not_found.

// Fitted is terminal.resizeForClient's answer: the size the terminal has now and, for a fit, the size before it.
type Fitted struct {
	cols, rows int
	// before is the size Orca says the terminal had before this call: the computer's for a first fit, the last fit's
	// for a fit over a fit (Orca 1.4.284). 0 when it does not say (a restore).
	beforeCols, beforeRows int
}

// Size is the terminal's columns and rows now (Orca keeps a fit within 20–1024 columns and 8–500 rows).
func (f Fitted) Size() (cols, rows int) { return f.cols, f.rows }

// Before is the size Orca says the terminal had before the call, 0 × 0 when it does not say.
func (f Fitted) Before() (cols, rows int) { return f.beforeCols, f.beforeRows }

// FitMethod is the call behind fits; an Orca without it answers method_not_found.
const FitMethod = "terminal.resizeForClient"

// Fit is terminal.resizeForClient "mobile-fit": the terminal takes cols × rows for client. It takes no
// expectedIncarnationId (Orca's schema has none and drops it), so the caller looks the terminal up afresh first.
func (c *Client) Fit(ctx context.Context, t Target, client string, cols, rows int) (*Fitted, error) {
	return c.resizeForClient(ctx, map[string]any{"terminal": t.Handle, "mode": "mobile-fit", "cols": cols, "rows": rows,
		"clientId": client})
}

// Unfit is terminal.resizeForClient "restore": the terminal gets back the size it had before client's fit. Orca
// refuses it with FitGone (errors) when no fit is on the terminal any more (taken back, never made, the terminal
// gone) and with FitNotOwned when another client's is.
func (c *Client) Unfit(ctx context.Context, t Target, client string) (*Fitted, error) {
	return c.resizeForClient(ctx, map[string]any{"terminal": t.Handle, "mode": "restore", "clientId": client})
}

func (c *Client) resizeForClient(ctx context.Context, params map[string]any) (*Fitted, error) {
	var res struct {
		Terminal *struct {
			Cols         int  `json:"cols"`
			Rows         int  `json:"rows"`
			PreviousCols *int `json:"previousCols"`
			PreviousRows *int `json:"previousRows"`
		} `json:"terminal"`
	}
	if err := c.Call(ctx, CallTimeout, FitMethod, params, &res); err != nil {
		return nil, err
	}
	if res.Terminal == nil || res.Terminal.Cols <= 0 || res.Terminal.Rows <= 0 {
		return nil, fmt.Errorf("orca %s: no size in the answer", FitMethod)
	}
	f := &Fitted{cols: res.Terminal.Cols, rows: res.Terminal.Rows}
	if p, q := res.Terminal.PreviousCols, res.Terminal.PreviousRows; p != nil && q != nil && *p > 0 && *q > 0 {
		f.beforeCols, f.beforeRows = *p, *q
	}
	return f, nil
}

// fitRefusal is the reason in a refused resizeForClient: Orca answers runtime_error with the reason as its message.
func fitRefusal(err error, reasons ...string) bool {
	var e *Error
	if !errors.As(err, &e) || e.Method != FitMethod {
		return false
	}
	for _, r := range reasons {
		if e.Code == r || e.Message == r {
			return true
		}
	}
	return false
}

// FitGone: Orca refused a restore because there is nothing to give back: no fit is on the terminal (someone took it
// back, or it was restored already) or the terminal has no process any more.
func FitGone(err error) bool { return fitRefusal(err, "no_active_override", "no_connected_pty") }

// FitNotOwned: Orca refused a restore because another client's fit is on the terminal now (its own phone app's).
func FitNotOwned(err error) bool { return fitRefusal(err, "not_override_owner") }

// DisplayMode is terminal.getDisplayMode: the terminal's display mode ("auto", "desktop", "phone"; a desktop Orca
// starts at "auto" and its restore sets "desktop", a headless one is "desktop" throughout) and whether Orca's own phone
// app has it fitted now (its streaming phone viewers; a fit made over this socket does not count).
func (c *Client) DisplayMode(ctx context.Context, t Target) (mode string, phoneFitted bool, err error) {
	var res struct {
		Mode          string `json:"mode"`
		IsPhoneFitted bool   `json:"isPhoneFitted"`
	}
	if err := c.Call(ctx, CallTimeout, "terminal.getDisplayMode", map[string]any{"terminal": t.Handle}, &res); err != nil {
		return "", false, err
	}
	return res.Mode, res.IsPhoneFitted, nil
}

// AutoRestoreFit is terminal.getAutoRestoreFit: Orca's own setting for giving a phone fit back after its phone app
// leaves (ms, on false when it is off). Only ever read: it is the owner's setting in Orca, and it applies to Orca's
// phone app and paired devices only, never to a fit made over this socket (checked on 1.4.284: a socket fit stays
// with the setting at 5 s).
func (c *Client) AutoRestoreFit(ctx context.Context) (ms int, on bool, err error) {
	var res struct {
		MS *int `json:"ms"`
	}
	if err := c.Call(ctx, CallTimeout, "terminal.getAutoRestoreFit", map[string]any{}, &res); err != nil {
		return 0, false, err
	}
	if res.MS == nil {
		return 0, false, nil
	}
	return *res.MS, true, nil
}
