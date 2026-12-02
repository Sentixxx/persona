package agentevent

import "time"

// Probe is what the screen fingerprint says about a session that looks stalled: one of ProbeUnknown, ProbeMoved,
// ProbeStill.
type Probe struct{ name string }

var (
	ProbeUnknown = Probe{"unknown"} // not consulted: a structured signal exists, or there is no usable pair of samples
	ProbeMoved   = Probe{"moved"}   // the normalised screen changed: delay the stall by one check
	ProbeStill   = Probe{"still"}   // the normalised screen is the same: the stall stands
)

func (p Probe) String() string { return p.name }

// ScreenProbe reads two screen fingerprints of one session, previous and current (ScreenHash). It is consulted only
// when no structured signal (transcript movement, a plan step, a report, background progress) exists: structured
// says one does, and the probe is then ProbeUnknown. The probe never closes or stops anything on its own; it only
// delays (ProbeMoved) or confirms (ProbeStill) a stall the structured clock found.
func ScreenProbe(structured bool, prev, cur string) Probe {
	switch {
	case structured, prev == "", cur == "":
		return ProbeUnknown
	case prev != cur:
		return ProbeMoved
	}
	return ProbeStill
}

// Action is what the escalation of a stalled lead asks for: one of ActNone, ActNudge, ActNotify.
type Action struct{ name string }

var (
	ActNone   = Action{"none"}
	ActNudge  = Action{"nudge"}  // one message into the lead's session through the ordinary send path
	ActNotify = Action{"notify"} // tell the owner the lead is stuck
)

func (a Action) String() string { return a.name }

// QuietReset is how long a lead must go without a stall for its escalation to start over even with no structured
// progress (a lead that went on to wait for its workers, or finished its turn).
const QuietReset = time.Hour

// Escalation is the stall escalation of one lead (parent) session: the first stall nudges the lead once; a stall at
// least grace after the nudge, with no structured progress in between, tells the owner once. Only structured progress
// (a plan step, a report with evidence, background work moving) or QuietReset without a stall starts it over: a lead
// that only answers the nudge and stalls again is the second consecutive stall, not a first one. The zero value is a
// lead that has not stalled. It is a value: Step returns the next state.
type Escalation struct {
	stage  int // 0 none, 1 nudged, 2 owner told
	nudged time.Time
	last   time.Time // the last check that found the lead stalled
}

// Stage says how far the escalation went: 0 none, 1 nudged, 2 owner told.
func (e Escalation) Stage() int { return e.stage }

// Nudged is when the lead was nudged (zero before): the caller asks its progress book whether the lead progressed
// since.
func (e Escalation) Nudged() time.Time { return e.nudged }

// Step advances the escalation for one check at now. stalled says the lead is stalled at this check, progressed that
// it made structured progress since the nudge. grace is how long the lead has to act on a nudge before the owner is
// told.
func (e Escalation) Step(stalled, progressed bool, now time.Time, grace time.Duration) (Escalation, Action) {
	if progressed || e.stage > 0 && !e.last.IsZero() && now.Sub(e.last) >= QuietReset {
		e = Escalation{}
	}
	if !stalled {
		return e, ActNone
	}
	e.last = now
	switch e.stage {
	case 0:
		e.stage, e.nudged = 1, now
		return e, ActNudge
	case 1:
		if now.Sub(e.nudged) < grace {
			return e, ActNone
		}
		e.stage = 2
		return e, ActNotify
	}
	return e, ActNone
}
