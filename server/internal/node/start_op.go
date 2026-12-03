package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() { nodeRPC(proto.MethodStartStatus, (*Node).startStatus) }

// startOpKeep is how long completed op_ids stay cached in memory (matching the 24h held-start expiry); persisted
// sessionState.StartOpID via state.put/state.load backs reconciliation across restarts as well.
const startOpKeep = 24 * time.Hour

type startOpEntry struct {
	done      chan struct{}
	sessionID string
	session   *proto.Session
	startedAt time.Time
	refused   error
}

type startOpLog struct {
	mu      sync.Mutex
	entries map[string]*startOpEntry
	now     func() time.Time // tests
}

func (l *startOpLog) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

func (l *startOpLog) pruneLocked(now time.Time) {
	for id, e := range l.entries {
		select {
		case <-e.done:
			if !e.startedAt.IsZero() && now.Sub(e.startedAt) > startOpKeep {
				delete(l.entries, id)
			}
		default:
		}
	}
}

func (n *Node) startOperations(opID string) *startOpLog {
	if strings.HasPrefix(opID, "tree-") {
		return &n.switches().treeStarts
	}
	return &n.startOps
}

// beginStartOp guards a new-Agent start carrying opID against duplicates on this node (#10674). If a session for opID
// already exists (in memory or loaded from state.load), existing is returned and no new start should run. If another
// call for the same opID is currently running, this waits for it to finish and re-checks. Otherwise finish must be
// called with the started session (or nil if the start failed, which releases opID for retry).
func (n *Node) beginStartOp(ctx context.Context, opID string, tree, resume bool) (existing *proto.Session, finish func(*proto.Session, error), err error) {
	if err := n.state.loaded(ctx); err != nil {
		return nil, nil, err
	}
	ops := n.startOperations(opID)
	for {
		ops.mu.Lock()
		now := ops.clock()
		ops.pruneLocked(now)
		if e := ops.entries[opID]; e != nil {
			select {
			case <-e.done:
				if e.refused != nil {
					ops.mu.Unlock()
					return nil, nil, e.refused
				}
				if e.sessionID != "" {
					var s proto.Session
					if e.session != nil {
						s = *e.session
					} else {
						s = proto.Session{SessionID: e.sessionID, Status: proto.StatusIdle}
					}
					ops.mu.Unlock()
					return &s, nil, nil
				}
			default:
				wait := e.done
				ops.mu.Unlock()
				select {
				case <-wait:
					continue
				case <-ctx.Done():
					return nil, nil, ctx.Err()
				}
			}
		}
		if sid, st, ok := n.state.byStartOp(opID); ok {
			s := n.reconciledSession(sid, st)
			if ops.entries == nil {
				ops.entries = map[string]*startOpEntry{}
			}
			done := make(chan struct{})
			close(done)
			cp := s
			ops.entries[opID] = &startOpEntry{done: done, sessionID: sid, session: &cp, startedAt: now}
			ops.mu.Unlock()
			return &s, nil, nil
		}
		if ops.entries == nil {
			ops.entries = map[string]*startOpEntry{}
		}
		entry := &startOpEntry{done: make(chan struct{})}
		ops.entries[opID] = entry
		ops.mu.Unlock()
		return nil, func(sess *proto.Session, startErr error) {
			if sess != nil && sess.SessionID != "" {
				n.recordStartOpState(sess, opID, tree && resume)
				cp := *sess
				ops.mu.Lock()
				entry.sessionID = sess.SessionID
				entry.session = &cp
				entry.startedAt = ops.clock()
				close(entry.done)
				ops.mu.Unlock()
				return
			}
			ops.mu.Lock()
			if tree && treeStartDefinitelyRefused(startErr) {
				entry.refused = startErr
				entry.startedAt = ops.clock()
			} else if ops.entries[opID] == entry {
				delete(ops.entries, opID)
			}
			close(entry.done)
			ops.mu.Unlock()
		}, nil
	}
}

func (n *Node) reconciledSession(sid string, st sessionState) proto.Session {
	if rec := n.starts.get(sid); rec != nil && rec.session.SessionID != "" {
		return rec.session
	}
	return proto.Session{
		SessionID: sid,
		Launcher:  st.Launcher,
		Cwd:       st.Cwd,
		Status:    proto.StatusIdle,
	}
}

// recordStartOpState persists opID on the started session's state record so start.status still finds it after a node
// restart (#10674).
func (n *Node) recordStartOpState(s *proto.Session, opID string, replace bool) {
	if n.state == nil || s == nil || s.SessionID == "" || opID == "" {
		return
	}
	updated := n.state.update(s.SessionID, func(v *sessionState) bool {
		if v.StartOpID == opID {
			return false
		}
		if v.StartOpID == "" || replace {
			v.StartOpID = opID
			return true
		}
		return false
	})
	if !updated {
		n.state.put(s.SessionID, sessionState{
			Launcher:  s.Launcher,
			Cwd:       s.Cwd,
			StartedAt: n.startOperations(opID).clock().UTC(),
			StartOpID: opID,
		})
	}
}

type treeStartOperationKey struct{}

func treeStartOperation(ctx context.Context) string {
	opID, _ := ctx.Value(treeStartOperationKey{}).(string)
	return opID
}

func treeStartDefinitelyRefused(err error) bool {
	var ref *rpc.Error
	return errors.As(err, &ref) && ref.Code != "" && deliveredOf(ref) == deliveredNone
}

// startStatus answers proto.MethodStartStatus ("start.status"): whether a new-Agent start carrying op_id already
// started, is currently in flight, or is unknown on this node.
func (n *Node) startStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		proto.StartStatusParams
		TreeTarget string `json:"tree_target"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpc.Error{Code: "invalid_params", Message: "start.status: " + err.Error()}
		}
	}
	opID := strings.TrimSpace(p.OpID.String())
	if opID == "" {
		return nil, &rpc.Error{Code: "invalid_params", Message: "start.status: op_id is required"}
	}
	if err := n.state.loaded(ctx); err != nil {
		return nil, err
	}
	ops := n.startOperations(opID)
	ops.mu.Lock()
	ops.pruneLocked(ops.clock())
	if e := ops.entries[opID]; e != nil {
		select {
		case <-e.done:
			if e.refused != nil {
				ops.mu.Unlock()
				return proto.StartStatus{State: assistantwire.SessionTreeStartRefused}, nil
			}
			if e.sessionID != "" {
				sid := e.sessionID
				ops.mu.Unlock()
				return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sid)}, nil
			}
		default:
			ops.mu.Unlock()
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
	}
	ops.mu.Unlock()
	if sid, _, ok := n.state.byStartOp(opID); ok {
		return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sid)}, nil
	}
	if p.TreeTarget != "" && strings.HasPrefix(opID, "tree-") {
		if n.stateReady != nil {
			select {
			case <-n.stateReady:
			default:
				return proto.StartStatus{State: proto.StartStatusUnknown}, nil
			}
		}
		id := n.treeSessionID(p.TreeTarget)
		known, live, err := n.treeProcessState(ctx, id)
		if err != nil {
			return nil, err
		}
		switch {
		case known && live:
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(id)}, nil
		case known && !live:
			return proto.StartStatus{State: assistantwire.SessionTreeStartAbsent}, nil
		}
	}
	return proto.StartStatus{State: proto.StartStatusUnknown}, nil
}
