package node

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// creationResult covers synchronous terminal, async registration, launcher
// runtimes and engine runtimes. Resume never establishes new ownership.
func (n *Node) creationResult(s *proto.Session, err error, resume, creation, incarnation string, spaces ...*taskSpace) (any, error) {
	return n.creationResultWithTodo(s, err, resume, creation, incarnation, "", spaces...)
}

// creationResultWithTodo persists an opaque sharing creation receipt and/or an
// assistant to-do correlation ID in one atomic state update. Resume never
// establishes new ownership or to-do correlation.
func (n *Node) creationResultWithTodo(s *proto.Session, err error, resume, creation, incarnation, todoCreationID string, spaces ...*taskSpace) (any, error) {
	if err == nil && s != nil && !s.Starting && s.PaneID != "" && !s.Assistant {
		n.recordRunning(s.SessionID)
	}
	out := map[string]any{"session": s}
	if len(spaces) > 0 {
		withTaskSpaceReply(out, spaces[0])
	}
	result, id := "start_failed", ""
	if s != nil {
		id = s.SessionID
	}
	wantReceipt := creation != "" && incarnation != ""
	wantTodo := todoCreationID != ""
	if err != nil || s == nil || resume != "" || (!wantReceipt && !wantTodo) {
		if err == nil && s != nil {
			result = "identity_missing"
			switch {
			case resume != "":
				result = "resume_skipped"
			case creation == "" && incarnation == "":
				result = "receipt_not_requested"
			}
		}
		devicewire.ShareCreationLog(n.logf, id, "node_receipt", result)
		return out, err
	}
	state, ok := n.state.get(s.SessionID)
	if wantReceipt && ok && state.CreationID != "" && (state.CreationID != creation || state.Incarnation != incarnation) {
		devicewire.ShareCreationLog(n.logf, id, "node_receipt", "identity_conflict")
		return out, err
	}
	if !ok {
		state = sessionState{Launcher: s.Launcher, Cwd: s.Cwd, StartedAt: time.Now().UTC()}
	}
	if wantReceipt {
		if state.CreationID == "" && strings.HasPrefix(s.SessionID, agyAgent+"-") && s.PaneID != "" {
			state.CreationConversation = n.agyShareSource(s.SessionID)
		}
		state.CreationID, state.Incarnation = creation, incarnation
	}
	if wantTodo && state.TodoCreationID == "" {
		state.TodoCreationID = todoCreationID
	}
	persistAvailable := n.state.put(s.SessionID, state)
	s.SetCreationID(cmp.Or(state.TodoCreationID, legacyTodoCreationID(state.CreationID)))
	if !wantReceipt {
		result = "identity_missing"
		if creation == "" && incarnation == "" {
			result = "receipt_not_requested"
		}
		devicewire.ShareCreationLog(n.logf, id, "node_receipt", result)
		return out, nil
	}
	result = "state_updated"
	if !persistAvailable {
		result = "persist_unavailable"
	}
	devicewire.ShareCreationLog(n.logf, id, "node_receipt", result)
	out["creation_id"], out["incarnation"] = creation, incarnation
	return out, nil
}

func (n *Node) isAssistantShareSession(sessionID, runtimeTranscript, path string) bool {
	if n.isAssistantSession(sessionID) || n.ownedAssistantSource(sessionID) {
		return true
	}
	if runtimeTranscript != "" && (n.isAssistantSession(runtimeTranscript) || n.ownedAssistantSource(runtimeTranscript)) {
		return true
	}
	if s, _, ok := n.runtimes.rowOf(sessionID); ok && (s.Assistant || identity.IsAssistantDir(s.Cwd)) {
		return true
	}
	return path != "" && compat.IsAssistantTranscript(path)
}

func (n *Node) bindAgyCreation(id, pane, creation, incarnation, conversation string) {
	if creation == "" || incarnation == "" || conversation == "" || pane == "" {
		return
	}
	n.state.update(id, func(row *sessionState) bool {
		if row.CreationID != creation || row.Incarnation != incarnation || row.CreationConversation != "" ||
			(row.Pane != "" && row.Pane != pane) {
			return false
		}
		row.CreationConversation = conversation
		return true
	})
}

func (n *Node) agyShareSource(sessionID string) string {
	if n.sessionScope != nil {
		return ""
	}
	if conversation, ok := agyConversationID(sessionID); ok {
		row, runtime, listed := n.runtimes.rowOf(sessionID)
		if !listed || runtime.id() != agyRuntimeID || runtime.isDaemon() || !runtime.listedSessions() ||
			!n.sessionSourceVisible(&row, n.lazyOwnPersona()) || n.listBlocked(sessionID, row.Cwd) ||
			n.agyHasRawPaneAttribution(conversation) {
			return ""
		}
		return conversation
	}
	if agent, ok := n.agent(sessionID); ok && agent.Agent == agyAgent && agent.PaneID != "" && sessionID == otherSession(agent) {
		conversation := n.agyConversation(sessionID, agent.PaneID)
		n.mu.Lock()
		raw := n.rawAgyConversationLocked(sessionID, agent.PaneID)
		n.mu.Unlock()
		if conversation == raw {
			return conversation
		}
	}
	return ""
}

func (n *Node) shareProjection(ctx context.Context, params json.RawMessage) (devicewire.ShareProjection, error) {
	var p devicewire.ShareProjectionRequest
	if err := json.Unmarshal(params, &p); err != nil {
		return devicewire.ShareProjection{}, err
	}
	if n.state == nil {
		return devicewire.ShareProjection{Reason: "source_changed", Messages: []devicewire.ShareProjectionMessage{}}, nil
	}
	if p.ClaimCreationID.Valid() {
		state, ok := n.state.get(p.SessionID)
		if !ok || p.Inspect || state.CreationID != string(p.ClaimCreationID) || state.Incarnation != p.Incarnation || p.Incarnation == "" {
			return devicewire.ShareProjection{Reason: "source_changed", Messages: []devicewire.ShareProjectionMessage{}}, nil
		}
	}
	projection, err := n.captureShareProjection(ctx, p)
	if err == nil && projection.Complete && p.ClaimCreationID.Valid() {
		state, ok := n.state.get(p.SessionID)
		projection.ReceiptVerified = ok && state.CreationID == string(p.ClaimCreationID) && state.Incarnation == p.Incarnation
		if !projection.ReceiptVerified {
			return devicewire.ShareProjection{Reason: "source_changed", Messages: []devicewire.ShareProjectionMessage{}}, nil
		}
	}
	return projection, err
}

func (n *Node) captureShareProjection(ctx context.Context, p devicewire.ShareProjectionRequest) (devicewire.ShareProjection, error) {
	deny := func(reason string) (devicewire.ShareProjection, error) {
		return devicewire.ShareProjection{Reason: reason, Messages: []devicewire.ShareProjectionMessage{}}, nil
	}
	sessionID := string(p.SessionID)
	runtimeTranscript := n.runtimes.transcriptOf(sessionID)
	if n.isAssistantShareSession(sessionID, runtimeTranscript, "") {
		return deny("source_unsupported")
	}
	_, codex := n.codexSource(sessionID)
	agy := strings.HasPrefix(sessionID, agyAgent+"-")
	if p.Incarnation == "" || (!validID(sessionID) && !codex && runtimeTranscript == "" && !agy) || (agy && n.sessionScope != nil) {
		return deny("source_unsupported")
	}
	if !agy && p.AgyConversation != "" {
		return deny("source_changed")
	}
	_, companion := agyConversationID(sessionID)
	state, ok := n.state.get(p.SessionID)
	if companion && (!ok || state.Incarnation == "") {
		return deny("source_changed")
	}
	if ok && state.Incarnation != "" {
		if p.Inspect {
			p.Incarnation = state.Incarnation
		} else if state.Incarnation != p.Incarnation {
			return deny("source_changed")
		}
	}
	if agy {
		agyConv := n.agyShareSource(sessionID)
		if p.AgyConversation != "" && p.AgyConversation != agyConv {
			return deny("source_changed")
		}
		if agyConv == "" {
			if companion {
				return deny("source_unsupported")
			}
			return deny("source_incomplete")
		}
		if !companion {
			current, _ := n.state.get(sessionID)
			if current.CreationID != state.CreationID || current.Incarnation != state.Incarnation ||
				(current.CreationID != "" && current.CreationConversation != agyConv) {
				return deny("source_changed")
			}
		}
		if !companion && p.AgyConversation == "" && !p.Inspect && !p.BindPane && !p.ClaimCreationID.Valid() {
			return deny("source_changed")
		}
		agyDir := n.agyRootFor(agyConv)
		if agyDir == "" {
			return deny("source_incomplete")
		}
		brain, err := agyBrain(agyDir, agyConv)
		if err != nil {
			return deny("source_incomplete")
		}
		defer brain.Close()
		fullPath := filepath.Join(agyDir, "brain", agyConv, filepath.FromSlash(agyFullTranscriptPath))
		if n.isAssistantShareSession(sessionID, runtimeTranscript, fullPath) {
			return deny("source_unsupported")
		}
		projection, err := transcript.CaptureAgyShareProjectionInRoot(ctx, brain, agyFullTranscriptPath, fullPath, p.Incarnation, p.Previous)
		if err != nil || !projection.Complete {
			return projection, err
		}
		current, present := n.state.get(sessionID)
		if n.agyShareSource(sessionID) != agyConv || current.Incarnation != state.Incarnation || (companion && !present) ||
			n.isAssistantShareSession(sessionID, n.runtimes.transcriptOf(sessionID), fullPath) {
			return deny("source_changed")
		}
		projection.AgyConversation = agyConv
		return projection, nil
	}
	// Runtime-native Claude transcripts use the same complete schema-backed
	// source. Runtime Item streams alone have no complete checkpoint contract.
	path := n.transcriptPath(p.SessionID)
	if path == "" {
		return deny("source_incomplete")
	}
	if n.isAssistantShareSession(sessionID, runtimeTranscript, path) {
		return deny("source_unsupported")
	}
	return transcript.CaptureShareProjection(ctx, path, p.Incarnation, p.Previous)
}
