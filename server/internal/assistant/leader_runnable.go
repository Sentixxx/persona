package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ---- a leader conversation runs on something that can host it, and is "running" only while it is there ----
//
// A leader (a project manager, the General Master) is an interactive Assistant conversation. What it runs on comes
// from its own pool, else the main chat's pool, else the main chat's model record (leaderStartParams). Before a start,
// leaderRunnable holds that choice to what can host the conversation on the computer: a launcher the computer does not
// have, one outside its scope, or a Messages API provider whose agent CLI the computer lacks (its node launches it
// through that CLI) would start a process that exits at once, leaving a handle to a conversation that never existed.
// After a start, the conversation must show up on its computer (confirmLeaderStart); a handle whose conversation is
// not there is not running (leaderSessionGone) and the next open starts a new one.

var (
	errLeaderUnavailable = errors.New("no launcher can host the leader conversation on this computer")
	errLeaderStartFailed = errors.New("the leader conversation did not start")
)

// leaderUnavailableErr: nothing the leader may run on can host its conversation on Machine; Launcher is the last one
// tried and Why what is wrong with it.
type leaderUnavailableErr struct{ Machine, Launcher, Why string }

func (e leaderUnavailableErr) Error() string {
	return fmt.Sprintf("leader on %s: %s cannot host the leader conversation there: %s", e.Machine, e.Launcher, e.Why)
}

func (e leaderUnavailableErr) Unwrap() error { return errLeaderUnavailable }

// leaderStartFailedErr: the leader conversation Session was started on Machine and did not show up there.
type leaderStartFailedErr struct{ Machine, Session string }

func (e leaderStartFailedErr) Error() string {
	return fmt.Sprintf("leader conversation %s did not start on %s", e.Session, e.Machine)
}

func (e leaderStartFailedErr) Unwrap() error { return errLeaderStartFailed }

var (
	// leaderStartGrace: how long after its start a leader conversation the computer does not list yet still counts as
	// starting (the node's early-exit window, node assistantEarlyExit).
	leaderStartGrace = 30 * time.Second
	// leaderStartConfirm: how long a start waits for its conversation to show up on its computer (0: not checked).
	leaderStartConfirm = 5 * time.Second
	// leaderClaudeCheckWait bounds the node self-check asked for when Claude Code's presence is not known yet.
	leaderClaudeCheckWait = 3 * time.Second
)

// leaderRunnable holds p, a leader's start on machine, to a launcher that can host the conversation there. own: p
// comes from the leader's own pool or its launcher from before pools, which is refused as it is. The option of the main
// chat's pool the leader inherited gives way to the main chat's model record, with the reason in the log, and the
// conversation is pinned to it (so its messages do not go back to the pool's option); when the record cannot run there
// either, the start is refused (leaderUnavailableErr), never sent.
func (s *Service) leaderRunnable(ctx context.Context, machine string, p StartParams, pin *leaderLaunchPin, own bool) (StartParams, *leaderLaunchPin, error) {
	launcher := p.Launcher
	if launcher == "" {
		launcher = s.leaderPurposeLauncher(ctx, machine)
	}
	why := s.leaderLauncherProblem(ctx, machine, launcher)
	if why == "" {
		return p, pin, nil
	}
	if !own && pin != nil {
		record := s.leaderRecordLauncher(ctx)
		s.logf("leader on %s: %s cannot host the leader conversation there (%s); using the main chat's model configuration (%s)",
			machine, launcher, why, cmp.Or(record, "none"))
		if record != "" && record != launcher {
			next := s.leaderLauncherProblem(ctx, machine, record)
			if next == "" {
				p.Launcher, p.Model, p.Effort, p.ServiceTier, p.RequireLauncher = record, "", "", "", false
				return p, &leaderLaunchPin{Pool: pin.Pool, Machine: machine, Launcher: record}, nil
			}
			launcher, why = record, next
		}
	}
	s.logf("leader on %s: %s cannot host the leader conversation there (%s); not starting it", machine, launcher, why)
	return p, nil, leaderUnavailableErr{Machine: machine, Launcher: launcher, Why: why}
}

// leaderPurposeLauncher is the launcher a leader start with none of its own runs on machine: the main chat's pool's
// option there, else its record, as Start resolves it ("" when it does not name one).
func (s *Service) leaderPurposeLauncher(ctx context.Context, machine string) string {
	params := map[string]any{}
	if err := s.applyModel(withPoolMachine(ctx, machine), leaderPurpose, params); err != nil {
		return ""
	}
	name, _ := params["launcher"].(string)
	return name
}

// leaderRecordLauncher is the launcher the main chat's model record names, without its pool ("" none).
func (s *Service) leaderRecordLauncher(ctx context.Context) string {
	b, err := s.resolveModel(ctx, leaderPurpose)
	if err != nil {
		return ""
	}
	name, _ := strings.CutPrefix(b.Provider, "launcher.")
	if name == b.Provider {
		return ""
	}
	return name
}

// leaderLauncherProblem says why launcher name cannot host an interactive leader conversation on machine, "" when
// nothing known stops it. Only what is known counts: a list that cannot be read, or a node that does not say, is no
// reason (as mainChatFit has it).
func (s *Service) leaderLauncherProblem(ctx context.Context, machine, name string) string {
	if name == "" || machine == "" {
		return ""
	}
	ctx = withUnhidden(withSettingsMemo(ctx), name)
	if proto.IsExternalLauncher(name) {
		if fit, refusal := s.mainChatFit(ctx, machine, name); fit == mainChatRefused && refusal != nil {
			return refusal.Error()
		}
		return ""
	}
	if h, bad := s.launcherUnusable(ctx, machine, name); bad && missingCode(h.Error) != "" {
		return "its last check failed: " + h.Error
	}
	agent := ""
	if m, managed := s.managedNamed(ctx, name); managed {
		if !s.usableOn(ctx, m, machine) {
			return "it is not usable on this computer (its scope or the computer's own service)"
		}
		agent = m.AgentType()
	} else if name == "claude" {
		agent = "claude"
	}
	if agent == "claude" && s.claudeKnownMissing(ctx, machine) {
		return "it runs Claude Code, which this computer does not have"
	}
	switch r := s.mainChatFitState(ctx, machine, name, false); {
	case r.fit == mainChatRefused && r.refusal != nil:
		return r.refusal.Error()
	case r.fit == mainChatRefused:
		return "it cannot run an Assistant conversation"
	case r.fit == mainChatGone && !r.transient:
		return "this computer does not have it"
	}
	return ""
}

// claudeKnownMissing: machine's node said Claude Code is not installed there (its self-check found no claude), not
// merely that it could not tell.
func (s *Service) claudeKnownMissing(ctx context.Context, machine string) bool {
	if d, ok := s.device(ctx, machine); ok && d.ClaudeVersion != "" {
		return false
	}
	seen, done := s.claudeVersion(ctx, machine, leaderClaudeCheckWait, time.Time{})
	return done && seen.known && seen.version == ""
}

func leaderStartKey(machine, sid string) string { return machine + "\x00" + sid }

// leaderReplacementStartID is the start identity of a leader conversation replacing gone, one derived from startID and
// the dead handle: the same on a retry, never the dead conversation's own.
func leaderReplacementStartID(startID, gone string) string {
	return leaderPlacementStartID(startID+"\x00"+gone, "", 0)
}

// noteLeaderStart remembers when leader conversation sid was started on machine (leaderStartGrace).
func (s *Service) noteLeaderStart(machine, sid string) {
	if machine == "" || sid == "" {
		return
	}
	s.directions.leaderStarts.Store(leaderStartKey(s.canonical(machine), sid), time.Now())
}

// leaderSessionListed: machine's node has session sid; known false when that cannot be told (the computer's list was
// never seen, or the node did not answer).
func (s *Service) leaderSessionListed(ctx context.Context, machine, sid string) (listed, known bool) {
	machine = s.canonical(machine)
	if _, ok := s.decoratedSession(machine, sid); ok {
		return true, true
	}
	prev := s.fleetPrevious(machine)
	if _, ok := prev[sid]; ok {
		return true, true
	}
	var res struct {
		OK bool `json:"ok"`
	}
	if err := s.call(ctx, machine, DeviceSessionGet, map[string]any{"session_id": sid}, &res); err != nil {
		return false, false
	}
	if res.OK {
		return true, true
	}
	return false, prev != nil
}

// leaderSessionGone: leader conversation sid is known not to be on machine (it failed to start, or it is gone), past
// its start's grace. A handle that is gone is no running conversation (leaderSessionBacked).
func (s *Service) leaderSessionGone(ctx context.Context, machine, sid string) bool {
	if machine == "" || sid == "" {
		return false
	}
	if at, ok := s.directions.leaderStarts.Load(leaderStartKey(s.canonical(machine), sid)); ok && time.Since(at.(time.Time)) < leaderStartGrace {
		return false
	}
	listed, known := s.leaderSessionListed(ctx, machine, sid)
	return known && !listed
}

// leaderSessionBacked: handle names a leader conversation that may be running on machine; the only way a project
// manager or the General Master is reported running.
func (s *Service) leaderSessionBacked(ctx context.Context, machine, handle string) bool {
	return handle != "" && !s.leaderSessionGone(ctx, machine, handle)
}

// confirmLeaderStart waits up to leaderStartConfirm for the leader conversation sid just started on machine to show up
// there. One the node does not list in that time (its process exited right after it started) failed: its grace is
// dropped, so it is reported not running and the next open starts a new one. A computer whose list cannot be read is
// not judged.
func (s *Service) confirmLeaderStart(ctx context.Context, machine, sid string) error {
	if leaderStartConfirm <= 0 || machine == "" || sid == "" {
		return nil
	}
	deadline := time.Now().Add(leaderStartConfirm)
	for {
		listed, known := s.leaderSessionListed(ctx, machine, sid)
		if listed || !known {
			return nil
		}
		if !time.Now().Before(deadline) {
			s.directions.leaderStarts.Delete(leaderStartKey(s.canonical(machine), sid))
			s.logf("leader conversation %s did not show up on %s after its start; reporting it not running", short(sid), machine)
			return leaderStartFailedErr{Machine: machine, Session: sid}
		}
		t := time.NewTimer(min(200*time.Millisecond, time.Until(deadline)))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}
