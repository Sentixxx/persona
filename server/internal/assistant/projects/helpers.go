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
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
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

type ownerFilingCtxKey struct{}

func withOwnerFiling(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerFilingCtxKey{}, true)
}

func isOwnerFiling(ctx context.Context) bool {
	return ctx != nil && ctx.Value(ownerFilingCtxKey{}) != nil
}

func (c *Component) broadcastTreeChanged(ctx context.Context) {
	c.host.Graph().Emit(ctx, nodegraphwire.Event{Kind: nodegraphwire.TreeChanged})
}

func (c *Component) sessionTreeDevice(ctx context.Context, machine string) (assistantwire.Device, bool) {
	if !c.host.HasHub() {
		return assistantwire.Device{}, false
	}
	return c.host.Device(ctx, machine)
}

func (c *Component) sessionTreeLiveSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if sess, ok := c.host.DecoratedSession(machine, sid); ok {
		return sess, true
	}
	if c.host.HasHub() {
		if sess, ok := c.host.Session(ctx, machine, sid); ok {
			return sess, true
		}
	}
	for _, item := range c.host.FleetShownSessions()[machine] {
		if item.SessionID == sid {
			return item, true
		}
	}
	return proto.Session{}, false
}

func listGraphTreeNodes(ctx context.Context, g nodegraph.Reader) ([]proto.SessionTreeNode, error) {
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]proto.SessionTreeNode, 0, len(gnodes))
	for _, gn := range gnodes {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn); ok {
			out = append(out, n)
		}
	}
	return out, nil
}

// graphTreeListing is one listing of the graph's tree nodes. When the graph guarantees the listing is complete
// (CompleteNodeListing), the nodes are also indexed by graph node ID: what GetNode would return for each session node
// ID at the time of the listing, so a display read (nodegraph.DisplayRead) answers exact lookups from it instead of
// one GetNode (two queries) per key.
type graphTreeListing struct {
	nodes []proto.SessionTreeNode
	byID  map[sessiontree.NodeKey]proto.SessionTreeNode // nil: not a complete listing; exact lookups use GetNode
}

func listGraphTreeListing(ctx context.Context, g nodegraph.Reader, index bool) (graphTreeListing, error) {
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return graphTreeListing{}, err
	}
	return graphTreeListingOf(g, gnodes, index), nil
}

// graphTreeListingOf decodes a complete ListNodes answer of g.
func graphTreeListingOf(g nodegraph.Reader, gnodes []nodegraphwire.Node, index bool) graphTreeListing {
	out := graphTreeListing{nodes: make([]proto.SessionTreeNode, 0, len(gnodes))}
	if complete, ok := g.(interface{ CompleteNodeListing() bool }); index && ok && complete.CompleteNodeListing() {
		out.byID = make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(gnodes))
	}
	for _, gn := range gnodes {
		n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn)
		if !ok {
			continue
		}
		out.nodes = append(out.nodes, n)
		if out.byID != nil && gn.ID.Kind == nodegraphwire.KindSession {
			out.byID[sessiontree.NodeKey{MachineID: string(gn.ID.Scope), SessionID: string(gn.ID.Entity)}] = n
		}
	}
	return out
}

func graphTreeNodesMap(ctx context.Context, g nodegraph.Reader) (map[sessiontree.NodeKey]proto.SessionTreeNode, error) {
	list, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return nil, err
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(list))
	for _, n := range list {
		out[sessiontree.KeyOf(n)] = n
	}
	return out, nil
}

func getGraphTreeNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, error) {
	gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(machine, session))
	if err != nil || gn == nil {
		return nil, err
	}
	n, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !ok {
		return nil, nil
	}
	return &n, nil
}

func getGraphTreeNodeByHandle(ctx context.Context, g nodegraph.Reader, machine, handle string) (*proto.SessionTreeNode, error) {
	if handle == "" {
		return nil, nil
	}
	nodes, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return nil, err
	}
	var latest *proto.SessionTreeNode
	for _, n := range nodes {
		if (machine == "" || n.MachineID == machine || sessiontree.RuntimeMachine(n) == machine) && n.ResumeHandle == handle &&
			preferGraphHandleMatch(&n, latest) {
			cp := n
			latest = &cp
		}
	}
	return latest, nil
}

func preferGraphHandleMatch(candidate, latest *proto.SessionTreeNode) bool {
	return latest == nil || candidate.UpdatedAt.After(latest.UpdatedAt) ||
		candidate.UpdatedAt.Equal(latest.UpdatedAt) && candidate.SessionID < latest.SessionID
}

func getGraphProjectRoot(ctx context.Context, g nodegraph.Reader) (sessiontree.NodeKey, error) {
	roots, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{Labels: map[string]string{"role": "project_root"}})
	if err != nil {
		return sessiontree.NodeKey{}, err
	}
	for _, r := range roots {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(r); ok {
			return sessiontree.KeyOf(n), nil
		}
	}
	return sessiontree.NodeKey{}, nil
}

func registerGraphFilingNode(ctx context.Context, g nodegraph.Port, key sessiontree.NodeKey, dormant, isRoot bool) (proto.SessionTreeNode, error) {
	if existing, err := getGraphTreeNode(ctx, g, key.MachineID, key.SessionID); err != nil {
		return proto.SessionTreeNode{}, err
	} else if existing != nil {
		if isRoot {
			if existing.State.Terminal() {
				existing.State = proto.SessionTreeStateActive
			}
			saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(*existing, true))
			if err != nil {
				return proto.SessionTreeNode{}, err
			}
			if decoded, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
				return decoded, nil
			}
		}
		return *existing, nil
	}
	pol := sessiontree.DefaultRootPolicy()
	pol.AllowWrite = false
	node, _ := sessiontree.ValidateRoot(proto.SessionTreeRootRequest{
		MachineID: key.MachineID, SessionID: key.SessionID, Policy: &pol,
	}, time.Now())
	if !isRoot {
		node.Observed = true
		if dormant {
			node.State = proto.SessionTreeStateArchived
		}
	}
	node.Hibernated = dormant
	saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, isRoot))
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if decoded, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
		return decoded, nil
	}
	return node, nil
}

func reparentGraphSubtree(ctx context.Context, g nodegraph.Port, key, parentKey, rootKey sessiontree.NodeKey, source nodegraphwire.EdgeSource) (proto.SessionTreeNode, error) {
	nodes, err := graphTreeNodesMap(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	cur, ok := nodes[key]
	if !ok {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	var parent *proto.SessionTreeNode
	if parentKey.SessionID != "" {
		p, ok := nodes[parentKey]
		if !ok {
			return proto.SessionTreeNode{}, sessiontree.ErrParentNotFound
		}
		parent = &p
	}
	if cur.ParentMachineID == parentKey.MachineID && cur.ParentSessionID == parentKey.SessionID {
		return cur, nil
	}
	var byRoot []proto.SessionTreeNode
	for _, n := range nodes {
		if n.RootMachineID == cur.RootMachineID && n.RootSessionID == cur.RootSessionID {
			byRoot = append(byRoot, n)
		}
	}
	updated, err := sessiontree.ReparentSubtree(byRoot, key, parent, time.Now())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if parentKey.SessionID != "" {
		if _, err := g.PutConnection(nodegraph.WithAttenuatedReparent(ctx), nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(key.MachineID, key.SessionID),
			Dst:    nodegraphwire.SessionNodeID(parentKey.MachineID, parentKey.SessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: source,
		}); err != nil {
			return proto.SessionTreeNode{}, err
		}
	} else {
		srcID := nodegraphwire.SessionNodeID(key.MachineID, key.SessionID)
		if err := g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnParent}); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	var moved proto.SessionTreeNode
	for _, n := range updated {
		nk := sessiontree.KeyOf(n)
		if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, nk == rootKey)); err != nil {
			return proto.SessionTreeNode{}, err
		}
		if nk == key {
			moved = n
		}
	}
	return moved, nil
}

func claimGraphResume(ctx context.Context, g nodegraph.Port, node proto.SessionTreeNode, maxPerMachine int) (proto.SessionTreeNode, error) {
	nodes, err := listGraphTreeNodes(ctx, g)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	var cur *proto.SessionTreeNode
	for i := range nodes {
		if nodes[i].MachineID == node.MachineID && nodes[i].SessionID == node.SessionID {
			cur = &nodes[i]
			break
		}
	}
	if cur == nil {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	if err := sessiontree.CheckResume(*cur, node.UpdatedAt); err != nil {
		return proto.SessionTreeNode{}, err
	}
	if err := sessiontree.CheckResumeBudget(nodes, *cur); err != nil {
		return proto.SessionTreeNode{}, err
	}
	runtimeMachine := sessiontree.RuntimeMachine(node)
	liveOnMachine := 0
	for _, n := range nodes {
		if n.Depth > 0 && !n.Observed && !n.State.Terminal() && (!n.Hibernated || n.Hibernating) && sessiontree.RuntimeMachine(n) == runtimeMachine {
			liveOnMachine++
		}
	}
	if err := sessiontree.CheckMachineLiveCap(runtimeMachine, liveOnMachine, proto.SessionTreeRuntimeConfig{MaxLiveChildrenPerMachine: maxPerMachine}); err != nil {
		return proto.SessionTreeNode{}, err
	}
	no, yes := false, true
	updated, err := sessiontree.ApplyRuntimePatch(*cur, proto.SessionTreeRuntimePatch{
		Machine: cur.MachineID, Session: cur.SessionID, Hibernated: &no, Hibernating: &yes, RuntimeMachine: &node.RuntimeMachine,
	}, time.Now())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	rootKey, _ := getGraphProjectRoot(ctx, g)
	isRoot := sessiontree.KeyOf(updated) == rootKey
	saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(updated, isRoot))
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if decoded, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
		return decoded, nil
	}
	if !saved.UpdatedAt.IsZero() {
		updated.UpdatedAt = saved.UpdatedAt
	}
	return updated, nil
}

func patchGraphRuntime(ctx context.Context, g nodegraph.Port, patch proto.SessionTreeRuntimePatch, expected time.Time, events ...proto.SessionTreeEvent) (proto.SessionTreeNode, error) {
	cur, err := getGraphTreeNode(ctx, g, patch.Machine, patch.Session)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if cur == nil {
		return proto.SessionTreeNode{}, sessiontree.ErrNodeNotFound
	}
	if !expected.IsZero() {
		if err := sessiontree.CheckRuntimeVersion(*cur, expected); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	updated, err := sessiontree.ApplyRuntimePatch(*cur, patch, time.Now())
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	rootKey, _ := getGraphProjectRoot(ctx, g)
	isRoot := sessiontree.KeyOf(updated) == rootKey
	saved, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(updated, isRoot))
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	if decoded, ok := nodegraph.SessionTreeNodeFromGraphNode(saved); ok {
		updated = decoded
	} else if !saved.UpdatedAt.IsZero() {
		updated.UpdatedAt = saved.UpdatedAt
	}
	for _, ev := range events {
		g.Emit(ctx, nodegraphwire.Event{
			Kind:    nodegraphwire.TreeEventRecorded,
			NodeID:  nodegraphwire.SessionNodeID(updated.MachineID, updated.SessionID),
			Payload: nodegraph.MarshalSessionTreeEventPayload(ev),
		})
	}
	return updated, nil
}
