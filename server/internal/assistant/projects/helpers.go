package projects

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	askTodoPrefix     = "todo_ask_"
	directionNameMost = 40
	settingsKey       = "assistant.settings"
	directionsKey     = "assistant.directions"
)

var pickEfforts = append([]string{"auto", "none", "minimal", "ultra"}, proto.EffortLevels...)

// JSONModel is a minimal model client interface for stateless JSON classification (*ai.Client satisfies it).
type JSONModel interface {
	JSON(ctx context.Context, system, user string, out any) error
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

func decodeOptionalBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing JSON input")
	}
	return nil
}

func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

func clipRunesTo(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func clipMiddleRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= 2*n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "\n…\n" + string(r[len(r)-n:])
}

func turnReplyText(text string, clipped bool) string {
	if !strings.Contains(text, "### Persona ") {
		return strings.TrimSpace(text)
	}
	if clipped {
		if _, ok := textfmt.FinalWorkReport(text); ok {
			return text + "\n…"
		}
	}
	return text
}

func answerLanguage(locale string) string {
	l := i18n.Lang(locale)
	if !i18n.Valid(l) || l == i18n.ZhHans {
		return ""
	}
	return l.Name()
}

func checkModelID(model string) error {
	if model != "" && !proto.ValidModelID(model) {
		return i18n.Err("assistant-models.err_model_invalid", i18n.Args{"model": strconv.Quote(textfmt.Clip(model, 80))})
	}
	return nil
}

func isAskTodo(id string) bool { return strings.HasPrefix(id, askTodoPrefix) }

func runtimeListIDSafe(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return false
		}
	}
	return true
}

func runtimeListID(machine, session string) string {
	if runtimeListIDSafe(machine) && runtimeListIDSafe(session) {
		return `["` + machine + `","` + session + `"]`
	}
	return db.ProjectSessionKey(machine, session)
}

func spaceOf(c proto.Session) string {
	if c.Space != "" {
		return c.Space
	}
	return identity.SpaceOf(c.Cwd)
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

func readyRegisteredSession(s proto.Session) bool {
	return s.SessionID != "" && !s.Assistant && !s.IsDeleted() && !s.Archived &&
		s.Status != proto.StatusOffline && !stoppedAgent(s) && !sessiontree.IsProjectSessionID(s.SessionID)
}

func makeSessionTreeEvent(ev proto.SessionTreeEvent) proto.SessionTreeEvent {
	if ev.EventKey == "" {
		ev.EventKey = "ste_" + randomHex(16)
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	return ev
}

func leaderPlacementStartID(id, machine string, revision int64) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d", id, machine, revision))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func leaderReplacementStartID(startID, gone string) string {
	return leaderPlacementStartID(startID+"\x00"+gone, "", 0)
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

// memoryFallbackTree is a self-contained FallbackTree used only when ProjectBook is
// exercised standalone without a host-supplied session tree fallback.
type memoryFallbackTree struct {
	mu          sync.Mutex
	nodes       map[sessiontree.NodeKey]proto.SessionTreeNode
	projectRoot sessiontree.NodeKey
	events      []proto.SessionTreeEvent
}

func newMemoryFallbackTree(nodes map[sessiontree.NodeKey]proto.SessionTreeNode) *memoryFallbackTree {
	return &memoryFallbackTree{nodes: nodes}
}

func (t *memoryFallbackTree) WithLock(fn func(tx FallbackTreeTx) error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return fn(memoryFallbackTreeTx{t: t})
}

type memoryFallbackTreeTx struct{ t *memoryFallbackTree }

func (x memoryFallbackTreeTx) Nodes() map[sessiontree.NodeKey]proto.SessionTreeNode {
	return x.t.nodes
}

func (x memoryFallbackTreeTx) SetNodes(nodes map[sessiontree.NodeKey]proto.SessionTreeNode) {
	x.t.nodes = nodes
}

func (x memoryFallbackTreeTx) SetProjectRoot(root sessiontree.NodeKey) {
	x.t.projectRoot = root
}

func (x memoryFallbackTreeTx) Ensure() {
	if x.t.nodes == nil {
		x.t.nodes = make(map[sessiontree.NodeKey]proto.SessionTreeNode)
	}
}

func (x memoryFallbackTreeTx) RegisterFilingNode(key sessiontree.NodeKey, dormant bool) proto.SessionTreeNode {
	if n, ok := x.t.nodes[key]; ok {
		return n
	}
	pol := sessiontree.DefaultRootPolicy()
	pol.AllowWrite = false
	node, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: key.MachineID, SessionID: key.SessionID, Policy: &pol,
	}, time.Now())
	node.Hibernated = dormant
	x.t.nodes[key] = node
	return node
}

func (x memoryFallbackTreeTx) Reparent(key, parentKey sessiontree.NodeKey) (proto.SessionTreeNode, error) {
	cur, ok := x.t.nodes[key]
	if !ok {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	var parent *proto.SessionTreeNode
	if parentKey.SessionID != "" {
		p, ok := x.t.nodes[parentKey]
		if !ok {
			return proto.SessionTreeNode{}, sessiontree.ErrParentNotFound
		}
		parent = &p
	}
	if cur.ParentMachineID == parentKey.MachineID && cur.ParentSessionID == parentKey.SessionID {
		return cur, nil
	}
	var byRoot []proto.SessionTreeNode
	for _, n := range x.t.nodes {
		if n.RootMachineID == cur.RootMachineID && n.RootSessionID == cur.RootSessionID {
			byRoot = append(byRoot, n)
		}
	}
	updated, err := sessiontree.ReparentSubtree(byRoot, key, parent, time.Now())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	for _, n := range updated {
		x.t.nodes[sessiontree.KeyOf(n)] = n
	}
	return x.t.nodes[key], nil
}

func (x memoryFallbackTreeTx) NodeByHandle(machine, handle string) *proto.SessionTreeNode {
	for _, n := range x.t.nodes {
		if n.ResumeHandle == handle && (machine == "" || sessiontree.RuntimeMachine(n) == machine || n.MachineID == machine) {
			cp := n
			return &cp
		}
	}
	return nil
}

func (x memoryFallbackTreeTx) Below(key, parent sessiontree.NodeKey) bool {
	for key.SessionID != "" {
		n := x.t.nodes[key]
		key = sessiontree.NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}
		if key == parent {
			return true
		}
	}
	return false
}

func (x memoryFallbackTreeTx) AppendEvent(ev proto.SessionTreeEvent) {
	x.t.events = append(x.t.events, ev)
}

func (x memoryFallbackTreeTx) FailPendingLaunches(sessiontree.NodeKey) {}

func (x memoryFallbackTreeTx) NewStaged(nodes map[sessiontree.NodeKey]proto.SessionTreeNode) FallbackTree {
	return newMemoryFallbackTree(nodes)
}
