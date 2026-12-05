package sessiontreecomp

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const (
	upReportProgress = "progress"
	upReportQuestion = "question"
	upReportBlocked  = "blocked"
	upReportDone     = "done"

	projectSortBatch = 64
)

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newStartSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("assistant: cannot make a start session id: %v", err))
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

func stoppedAgent(c proto.Session) bool {
	if c.SourceKind == "codex_history" {
		return c.Capabilities != nil && !c.Capabilities.Send && c.Capabilities.Read && c.Capabilities.Terminal && !c.IsSubagent
	}
	if c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted {
		return false
	}
	if c.SourceKind == "" {
		return c.Capabilities == nil || !c.Capabilities.Send
	}
	return false
}

// --- FallbackTree adapter over *sessionTreeBook ---

type fallbackTree struct{ b *sessionTreeBook }

func (f fallbackTree) WithLock(fn func(tx FallbackTreeTx) error) error {
	f.b.mu.Lock()
	defer f.b.mu.Unlock()
	return fn(fallbackTreeTx{b: f.b})
}

type fallbackTreeTx struct{ b *sessionTreeBook }

func (x fallbackTreeTx) Nodes() map[sessiontree.NodeKey]proto.SessionTreeNode {
	return x.b.nodes
}

func (x fallbackTreeTx) SetNodes(nodes map[sessiontree.NodeKey]proto.SessionTreeNode) {
	x.b.nodes = nodes
}

func (x fallbackTreeTx) SetProjectRoot(root sessiontree.NodeKey) {
	x.b.projectRoot = root
}

func (x fallbackTreeTx) Ensure() { x.b.ensureLocked() }

func (x fallbackTreeTx) RegisterFilingNode(key sessiontree.NodeKey, dormant bool) proto.SessionTreeNode {
	if n, ok := x.b.nodes[key]; ok {
		return n
	}
	pol := sessiontree.DefaultRootPolicy()
	pol.AllowWrite = false
	node, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: key.MachineID, SessionID: key.SessionID, Policy: &pol,
	}, time.Now())
	node.Hibernated = dormant
	x.b.nodes[key] = node
	return node
}

func (x fallbackTreeTx) Reparent(key, parent sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	return x.b.reparentLocked(key, parent)
}

func (x fallbackTreeTx) NodeByHandle(machine, handle string) *proto.SessionTreeNode {
	return x.b.nodeByHandleLocked(machine, handle)
}

func (x fallbackTreeTx) Below(key, parent sessiontree.NodeKey) bool {
	for key.SessionID != "" {
		n := x.b.nodes[key]
		key = sessiontree.NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}
		if key == parent {
			return true
		}
	}
	return false
}

func (x fallbackTreeTx) AppendEvent(ev proto.SessionTreeEvent) {
	x.b.events = append(x.b.events, ev)
}

func (x fallbackTreeTx) FailPendingLaunches(key sessiontree.NodeKey) {
	for id, op := range x.b.launches {
		if op.MachineID.String() == key.MachineID && op.SessionID.String() == key.SessionID &&
			(op.Phase == assistantwire.SessionTreeLaunchReserved || op.Phase == assistantwire.SessionTreeLaunchDispatched) {
			op.Phase = assistantwire.SessionTreeLaunchFailed
			x.b.launches[id] = op
		}
	}
}

func (x fallbackTreeTx) NewStaged(nodes map[sessiontree.NodeKey]proto.SessionTreeNode) FallbackTree {
	return fallbackTree{b: &sessionTreeBook{nodes: nodes}}
}
