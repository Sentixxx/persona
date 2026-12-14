package node

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Goal parking used to infer waiting from rollout reports and poll the manager every few seconds.
// A failed terminal command was not remembered, so an unchanged active goal was retyped on every
// pass. This file is the event-driven replacement: the manager names the wait generation, and the
// node attempts that transition once. Only a pause this node owns is resumed.

const codexGoalSyncTimeout = 30 * time.Second

type codexGoalSyncState struct {
	mu          sync.Mutex
	attempted   string
	attemptWait bool
	reply       assistantwire.GoalSyncReply
	rpcOwner    *codexRemote
}

type codexGoalSyncBook struct {
	mu       sync.Mutex
	sessions map[string]*codexGoalSyncState
}

func (b *codexGoalSyncBook) get(id string) *codexGoalSyncState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessions == nil {
		b.sessions = map[string]*codexGoalSyncState{}
	}
	s := b.sessions[id]
	if s == nil {
		s = &codexGoalSyncState{}
		b.sessions[id] = s
	}
	return s
}

func (n *Node) codexGoalSync(ctx context.Context, p assistantwire.GoalSyncParams) (assistantwire.GoalSyncReply, error) {
	id := p.SessionID.String()
	if strings.TrimSpace(id) == "" {
		return assistantwire.GoalSyncReply{}, errors.New("session_id is required")
	}
	ctx, cancel := context.WithTimeout(ctx, codexGoalSyncTimeout)
	defer cancel()

	state := n.goalSync.get(id)
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return assistantwire.GoalSyncReply{}, err
	}
	generation := p.Generation
	if state.reply.Action != "" && state.attempted == generation && state.attemptWait == p.Waiting &&
		(!p.Reconcile || state.reply.Action == assistantwire.GoalSyncFailed) {
		return state.reply, nil
	}
	action, err := n.syncCodexGoal(ctx, id, p, state)
	state.attempted, state.attemptWait = generation, p.Waiting
	state.reply = assistantwire.GoalSyncReply{Action: action}
	if err != nil {
		n.logf("session %s: Codex goal sync (%s) failed once for generation %s: %v", id, goalDirection(p.Waiting), generation, err)
		state.reply = assistantwire.GoalSyncReply{Action: assistantwire.GoalSyncFailed, Error: assistantwire.GoalSyncError(err.Error())}
	}
	if action == assistantwire.GoalSyncResumed {
		n.saveCodexGoalPause(id, codexGoalPause{})
		state.rpcOwner = nil
	}
	return state.reply, nil
}

func goalDirection(waiting bool) string {
	if waiting {
		return "pause"
	}
	return "resume"
}

// syncCodexGoal reads the goal before mutating it. It deliberately returns unchanged for a missing
// goal and for every status this guard does not own.
func (n *Node) syncCodexGoal(ctx context.Context, id string, params assistantwire.GoalSyncParams, state *codexGoalSyncState) (string, error) {
	owner, thread, err := n.codexOwnerCtx(ctx, id)
	if err != nil && !errors.Is(err, errCodexNoOwner) {
		return "", err
	}
	saved, _ := n.state.get(id)
	pause := saved.CodexGoalPause
	path := n.codexPath(id)
	owned := false
	if pause != nil && pause.Digest != "" {
		latest, readErr := latestCodexGoalUpdate(path, pause.Offset)
		if readErr != nil {
			return "", readErr
		}
		owned = latest.status == proto.GoalPaused && latest.digest == pause.Digest
		if !owned {
			n.saveCodexGoalPause(id, codexGoalPause{})
		}
	}
	if owner != nil {
		return n.syncCodexGoalRPC(ctx, owner, thread.id, params, state, pause, owned)
	}
	if path == "" || strings.HasSuffix(path, ".zst") {
		return assistantwire.GoalSyncUnchanged, nil
	}
	latest, err := latestCodexGoalUpdate(path, 0)
	if err != nil {
		return "", err
	}
	return n.syncCodexGoalTerminal(ctx, id, path, latest.status, params, owned)
}

type codexGoalGetResponse struct {
	Goal *struct {
		Status    string `json:"status"`
		UpdatedAt int64  `json:"updatedAt"`
	} `json:"goal"`
}

func (n *Node) syncCodexGoalRPC(ctx context.Context, c *codexRemote, thread string, request assistantwire.GoalSyncParams, state *codexGoalSyncState, pause *codexGoalPause, owned bool) (string, error) {
	var got codexGoalGetResponse
	if err := c.wire.call(ctx, "thread/goal/get", map[string]any{"threadId": thread}, &got); err != nil {
		return "", err
	}
	status := ""
	if got.Goal != nil {
		status = normalizeCodexGoalStatus(got.Goal.Status)
	}
	id := request.SessionID.String()
	if pause != nil && pause.RPCUpdated != 0 {
		owned = got.Goal != nil && got.Goal.UpdatedAt == pause.RPCUpdated && status == proto.GoalPaused
		if !owned {
			n.saveCodexGoalPause(id, codexGoalPause{})
		}
	}
	if state.rpcOwner != nil && (state.rpcOwner != c || status != proto.GoalPaused || got.Goal.UpdatedAt != 0) {
		state.rpcOwner = nil
	}
	action, ok := codexGoalDesiredTransition(status, request.Waiting, owned || state.rpcOwner == c)
	if !ok {
		return assistantwire.GoalSyncUnchanged, nil
	}
	params := map[string]any{"threadId": thread, "status": proto.GoalPaused}
	if action == "resume" {
		params["status"] = proto.GoalActive
	}
	// Status-only mutation: objective and budget are absent so Codex preserves them.
	var changed codexGoalGetResponse
	if err := c.wire.call(ctx, "thread/goal/set", params, &changed); err != nil {
		return "", err
	}
	if action == "pause" {
		next := codexGoalPause{Generation: request.Generation, Structured: true}
		if changed.Goal != nil && changed.Goal.Status == proto.GoalPaused && changed.Goal.UpdatedAt != 0 {
			next.RPCUpdated = changed.Goal.UpdatedAt
		} else if latest, err := latestCodexGoalUpdate(n.codexPath(id), 0); err == nil && latest.status == proto.GoalPaused {
			next.Digest = latest.digest
		} else if got.Goal.UpdatedAt == 0 {
			state.rpcOwner = c
		}
		n.saveCodexGoalPause(id, next)
		return assistantwire.GoalSyncPaused, nil
	}
	return assistantwire.GoalSyncResumed, nil
}

func normalizeCodexGoalStatus(status string) string {
	switch status {
	case "usageLimited":
		return proto.GoalUsageLimited
	case "budgetLimited":
		return proto.GoalBudgetLimited
	default:
		return status
	}
}

// codexGoalDesiredTransition is the whole ownership rule. A resume requires pauseOwned; a pause
// never replaces a user's paused goal or a terminal/blocked/limited one.
func codexGoalDesiredTransition(status string, waiting, pauseOwned bool) (action string, ok bool) {
	if waiting {
		if status == proto.GoalActive {
			return "pause", true
		}
		return "", false
	}
	if pauseOwned && status == proto.GoalPaused {
		return "resume", true
	}
	return "", false
}

func (n *Node) syncCodexGoalTerminal(ctx context.Context, id, path, status string, params assistantwire.GoalSyncParams, pauseOwned bool) (string, error) {
	action, ok := codexGoalDesiredTransition(status, params.Waiting, pauseOwned)
	if !ok {
		return assistantwire.GoalSyncUnchanged, nil
	}
	pane := n.paneOf(id)
	if pane == "" {
		return assistantwire.GoalSyncUnchanged, nil
	}
	if v := codexRolloutVersion(path); !versionAtLeast(v, codexGoalPauseMinVersion) {
		return assistantwire.GoalSyncUnchanged, nil
	}
	cmd := "/goal " + action
	want := proto.GoalPaused
	result := assistantwire.GoalSyncPaused
	if action == "resume" {
		want, result = proto.GoalActive, assistantwire.GoalSyncResumed
	}
	update, err := n.typeCodexGoalCommand(ctx, id, pane, path, cmd, want)
	if err != nil {
		return "", err
	}
	if action == "pause" {
		update.Generation, update.Structured = params.Generation, true
		n.saveCodexGoalPause(id, update)
	}
	return result, nil
}

func init() {
	nodeRPC(methodName(assistantwire.NodeGoalSync), (*Node).codexGoalSync)
}
