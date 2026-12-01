package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SetUpdater is used by the resident's Node factory, never by a stdio node.
func (n *Node) SetUpdater(updater *nodeupdate.Manager) { n.updater = updater }

func (n *Node) handleUpdate(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == nodeproto.MethodUpdateTriggerBundle {
		return n.handleTriggerBundleUpdate(ctx, params)
	}
	if ok, reason := n.updater.Capability(); !ok {
		return nil, fmt.Errorf("node update unavailable: %s", reason)
	}
	switch method {
	case "node.update.begin":
		var p proto.NodeUpdateBeginParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return n.updater.Begin(p)
	case "node.update.chunk":
		// Bound the base64 payload before decoding an untrusted allocation.
		if len(params) > 2*nodeupdate.MaxChunk+1024 {
			return nil, fmt.Errorf("node chunk exceeds limit")
		}
		var p proto.NodeUpdateChunkParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return n.updater.Chunk(p)
	case "node.update.commit":
		var p proto.NodeUpdateCommitParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.HandoffGraceSeconds != nil && (*p.HandoffGraceSeconds < 0 || *p.HandoffGraceSeconds > proto.MaxNodeUpdateHandoffGraceSeconds) {
			return nil, fmt.Errorf("handoff_grace_seconds must be between 0 and %d", proto.MaxNodeUpdateHandoffGraceSeconds)
		}
		busy := func() error {
			if updateWouldCut(AssistantsBlockRestart(), n.sessionList(ctx, true), n.starts.listed(nil)) {
				return &rpc.Error{Code: proto.CodeNodeUpdateBusy, Message: nodeUpdateBusyMessage}
			}
			return nil
		}
		hot := n.announcesHotUpdate()
		if hot {
			// node_hot_update_v1: starting work and admitted RPCs get a bounded wait, then the commit refuses as busy
			// before anything is switched (docs/operations/node-update.md "Capability-gated Runner handover").
			if err := n.awaitHotCommit(ctx, busy); err != nil {
				return nil, err
			}
		}
		result, err := n.updater.Commit(ctx, p.ID, busy)
		if err == nil && hot {
			if err := recordHotCommit(n.dir, p.ID, n.updater.PendingTarget(p.ID), n.Version); err != nil {
				n.logf("node update: runner inventory for %s: %v", p.ID, err)
			}
		}
		if err == nil && p.HandoffGraceSeconds != nil {
			n.reload.SetGrace(time.Duration(*p.HandoffGraceSeconds) * time.Second)
		}
		return result, err
	case "node.update.abort":
		var p proto.NodeUpdateAbortParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, n.updater.Abort(p.ID)
	case "node.update.confirm":
		var p proto.NodeUpdateConfirmParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		// A hot update is confirmed only once every runner it counted is accounted for (runner_handover.go).
		if err := runnerHandoverConfirmable(p.Version); err != nil {
			return nil, err
		}
		if err := n.updater.Confirm(p.Version); err != nil {
			return nil, err
		}
		runnerHandoverConfirmed(p.Version)
		return map[string]bool{"ok": true}, nil
	default:
		return nil, fmt.Errorf("unknown node update method %q", method)
	}
}

// updateWouldCut: the restart after a commit would interrupt work (nodeproto.NodeUpdateIdle). It execs in place once
// ResidentReload.Prepare has stopped the idle headless conversations, so only a busy one (assistantsBusy) or a launch
// still starting counts. Terminal Agents, their background tasks and subagents are other processes and go on.
func updateWouldCut(assistantsBusy bool, sessions []proto.Session, starting ...[]proto.Session) bool {
	if assistantsBusy || slices.ContainsFunc(sessions, func(s proto.Session) bool { return s.Starting }) {
		return true
	}
	// A host-visible agent is filtered out of startLog.listed's rows, but its start is still active until readiness
	// and the first prompt finish. Check those records separately so an update cannot cut that launch off (#7362).
	for _, list := range starting {
		if slices.ContainsFunc(list, func(s proto.Session) bool { return s.Starting }) {
			return true
		}
	}
	return false
}

// updateResponseWritten is the node connection's rpc.Peer.LineWritten when it can update itself: told of each line once
// all of it is written, it observes the accepted commit's answer reaching the transport, rather than guessing a delay or
// restarting from inside a request handler.
func updateResponseWritten(responseWritten func(string)) func([]byte) {
	return func(b []byte) {
		if !bytes.Contains(b, []byte(`"accepted":true`)) {
			return
		}
		var response struct {
			ID     string                       `json:"id"`
			Result proto.NodeUpdateCommitResult `json:"result"`
			Error  json.RawMessage              `json:"error"`
		}
		if json.Unmarshal(b, &response) == nil && response.ID != "" && len(response.Error) == 0 && response.Result.Accepted {
			responseWritten(response.Result.ID)
		}
	}
}

// nodeUpdateBusyMessage is node.update.commit's refusal while an update would cut work; the hub matches its code.
const nodeUpdateBusyMessage = "node_update_busy: Agent 仍在工作或等待操作，请稍后重试"

// Bounds of a hot update's commit (node_hot_update_v1): launches still starting get hotCommitStarting to finish and
// other admitted RPCs hotCommitRPCs to drain; past either the commit refuses with node_update_busy and nothing is
// switched. Variables so tests shorten them.
var (
	hotCommitStarting = 30 * time.Second
	hotCommitRPCs     = 10 * time.Second
)

// awaitHotCommit waits, within those bounds, until busy says nothing would be cut and no RPC but the commit itself
// is admitted.
func (n *Node) awaitHotCommit(ctx context.Context, busy func() error) error {
	wait := func(within time.Duration, ready func() error) error {
		deadline := time.Now().Add(within)
		for {
			err := ready()
			if err == nil || !time.Now().Before(deadline) {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if err := wait(hotCommitStarting, busy); err != nil {
		return err
	}
	return wait(hotCommitRPCs, func() error {
		if n.reload.admitted() > 1 { // the commit itself is one
			return &rpc.Error{Code: proto.CodeNodeUpdateBusy, Message: nodeUpdateBusyMessage}
		}
		return nil
	})
}
