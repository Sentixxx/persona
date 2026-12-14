package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Codex goal parking follows the task's wait state, not the wording of its reports. This book keeps
// the last generation sent to each Agent. It is deliberately in memory: a manager restart does one
// reconciliation for connected machines, and the node's durable pause ownership prevents a resume
// of somebody else's pause.
type goalSyncBook struct {
	mu       sync.Mutex
	dispatch sync.Mutex
	sessions map[SessionRef]goalSyncSent
	armed    bool
}

// syncCodexGoalsSoon coalesces the several task writes of one review/report. It is not a retry
// timer: it only schedules one comparison after a task change.
func (s *Service) syncCodexGoalsSoon(ctx context.Context) {
	if s.devs == nil {
		return
	}
	s.goalSync.mu.Lock()
	if s.goalSync.armed {
		s.goalSync.mu.Unlock()
		return
	}
	s.goalSync.armed = true
	s.goalSync.mu.Unlock()
	runCtx := context.WithoutCancel(ctx)
	time.AfterFunc(todosSettle, func() {
		s.goalSync.dispatch.Lock()
		defer s.goalSync.dispatch.Unlock()
		s.goalSync.mu.Lock()
		s.goalSync.armed = false
		s.goalSync.mu.Unlock()
		s.syncLinkedCodexGoals(runCtx, "")
	})
}

type goalSyncSent struct {
	generation string
	waiting    bool
	failed     bool
}

// taskGoalWait is the single definition used by both the legacy query and the push sync. A supervisor
// park and a structured runtime wait mean the same thing here.
func taskGoalWait(t Todo) (bool, string) {
	if t.DoneAt != nil {
		return false, ""
	}
	if p := t.Supervision.parking(); p != nil {
		return true, "park:" + p.At.UTC().Format(time.RFC3339Nano)
	}
	if t.Phase == assistantwire.TaskPhaseWaiting && t.WaitState != nil {
		at := t.runtimeAt
		if at.IsZero() && t.WaitState.Until.IsZero() {
			at = t.UpdatedAt
		}
		identity := struct {
			On     assistantwire.WaitKind       `json:"on"`
			Target assistantwire.TaskWaitTarget `json:"target"`
			Until  time.Time                    `json:"until"`
		}{t.WaitState.WaitingOn, t.WaitState.Target, t.WaitState.Until}
		raw, _ := json.Marshal(identity)
		digest := sha256.Sum256(raw)
		return true, "wait:" + at.UTC().Format(time.RFC3339Nano) + ":" + hex.EncodeToString(digest[:8])
	}
	return false, ""
}

// syncCodexGoalsForTask is called after task and supervision writes. It sends only changed generations;
// a failed generation is marked and is not retried by subsequent unrelated task updates.
func (s *Service) syncCodexGoalsForTask(ctx context.Context, t Todo, reconnect ...bool) {
	reconcile := len(reconnect) > 0 && reconnect[0]
	if s.devs == nil || t.DoneAt != nil {
		return
	}
	waiting, generation := taskGoalWait(t)
	for _, a := range t.Agents {
		if a.SessionID == "" || a.ReleasedAt != nil || a.DismissedAt != nil {
			continue
		}
		machine := s.canonical(a.MachineID)
		summary, ok := s.devs.Summary(machine)
		if machine == "" || !ok || !summary.GoalSync {
			continue
		}
		row, listed := s.devs.Session(machine, a.SessionID)
		if !listed || row.Agent != "codex" || row.Goal == nil {
			continue
		}
		if generation == "" {
			generation = "clear"
		}
		ref := SessionRef{MachineID: machine, SessionID: a.SessionID}
		if !s.goalSyncShouldSend(ref, waiting, generation, reconcile) {
			continue
		}
		params := assistantwire.GoalSyncParams{SessionID: wireids.SessionID(a.SessionID), Waiting: waiting, Generation: generation, Reconcile: reconcile}
		callCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		var reply assistantwire.GoalSyncReply
		err := s.nodeCall(callCtx, machine, assistantwire.NodeGoalSync, params, &reply)
		cancel()
		if err != nil {
			reply = assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Error: assistantwire.GoalSyncError(err.Error())}
		}
		s.goalSyncResult(ctx, t, ref, params.Generation, waiting, reply, err)
	}
}

func (s *Service) goalSyncShouldSend(ref SessionRef, waiting bool, generation string, reconnect bool) bool {
	s.goalSync.mu.Lock()
	defer s.goalSync.mu.Unlock()
	last, ok := s.goalSync.sessions[ref]
	if last.failed && last.waiting == waiting && last.generation == generation {
		return false // a reconnect is not permission to retry the same unresolved task state
	}
	if ok && !reconnect && last.generation == generation && last.waiting == waiting {
		return false
	}
	if s.goalSync.sessions == nil {
		s.goalSync.sessions = map[SessionRef]goalSyncSent{}
	}
	s.goalSync.sessions[ref] = goalSyncSent{generation: generation, waiting: waiting}
	return true
}

func (s *Service) goalSyncResult(ctx context.Context, t Todo, ref SessionRef, generation string, waiting bool, reply assistantwire.GoalSyncReply, callErr error) {
	failed := callErr != nil || reply.Action == assistantwire.GoalSyncFailed
	s.goalSync.mu.Lock()
	s.goalSync.sessions[ref] = goalSyncSent{generation: generation, waiting: waiting, failed: failed}
	s.goalSync.mu.Unlock()
	if !failed {
		return
	}
	detail := strings.TrimSpace(string(reply.Error))
	if callErr != nil {
		detail = callErr.Error()
	}
	if detail == "" {
		detail = "the node did not apply the goal transition"
	}
	s.logf("task %s: Codex goal sync for %s failed once: %s", t.ID, ref.SessionID, detail)
	if s.goalSyncReportFailure != nil {
		s.goalSyncReportFailure(t, ref, detail)
		return
	}
	// The existing check-error channel reaches the task's supervisor without inventing an Agent
	// report or changing its phase. The key is stable for this wait generation, so it is told once.
	s.signal(superviseSignal{
		Todo: t.ID, Kind: sigCheck, Report: checkErrorReport,
		Key:     "codex_goal_sync:" + generation,
		Machine: ref.MachineID, Session: ref.SessionID,
		Detail: i18n.T(s.lang(ctx), "assistant-tasks.codex_goal_sync_failed", i18n.Args{"reason": clip(detail, 500)}),
	})
}

func (s *Service) reconcileCodexGoalsForMachine(ctx context.Context, machine string) {
	if s.devs == nil || !s.todosLoaded() {
		return
	}
	machine = s.canonical(machine)
	if summary, ok := s.devs.Summary(machine); !ok || !summary.GoalSync || machine == "" {
		return
	}
	s.goalSync.dispatch.Lock()
	defer s.goalSync.dispatch.Unlock()
	s.syncLinkedCodexGoals(ctx, machine)
}

func (s *Service) syncLinkedCodexGoals(ctx context.Context, machine string) {
	s.todos.mu.RLock()
	refs := make([][2]string, 0, len(s.todos.activeBySession))
	for ref := range s.todos.activeBySession {
		refs = append(refs, ref)
	}
	s.todos.mu.RUnlock()
	for _, ref := range refs {
		if machine != "" && s.canonical(ref[0]) != machine {
			continue
		}
		task, ok := s.openTodoOfAgent(ref[0], ref[1])
		if !ok {
			continue
		}
		if agent, active := findActiveLinkedAgent(task, ref[0], ref[1]); active {
			task.Agents = []TodoAgent{agent}
			s.syncCodexGoalsForTask(ctx, task, machine != "")
		}
	}
}
