package references

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CodeSessionReferenceDenied is the wire error code returned when a session reference violates tree visibility rules.
const CodeSessionReferenceDenied = "session_reference_denied"

// ReferenceRules is the resolved session-tree reference view for one calling session.
type ReferenceRules struct {
	tree              sessiontree.ReferenceTree
	from, original    sessiontree.NodeKey
	allowlist, grants []sessiontree.NodeKey
	inTree            bool
	isMainRoot        bool
}

// InTree reports whether the caller belongs to a governed session tree.
func (rules ReferenceRules) InTree() bool { return rules.inTree }

// IsMainRoot reports whether the caller is the hidden Main root of the project tree.
func (rules ReferenceRules) IsMainRoot() bool { return rules.isMainRoot }

// Original is the caller's original normalized session key before alias resolution.
func (rules ReferenceRules) Original() sessiontree.NodeKey { return rules.original }

// Check evaluates whether the caller may perform action on to.
func (rules ReferenceRules) Check(to sessiontree.NodeKey, action sessiontree.ReferenceAction) sessiontree.ReferenceDecision {
	if to == rules.original {
		to = rules.from
	}
	return sessiontree.CanReference(rules.tree, rules.from, to, action, rules.allowlist, rules.grants)
}

// Visible reports whether to is visible to the caller without one-off user mention grants.
func (rules ReferenceRules) Visible(to sessiontree.NodeKey) bool {
	rules.grants = nil
	return rules.Check(to, sessiontree.ReferenceRead) == sessiontree.ReferenceAllowed
}

// ReferenceDenial is a localized refusal returned when a session reference violates tree governance.
type ReferenceDenial struct{ message string }

// NewReferenceDenial constructs a ReferenceDenial carrying message.
func NewReferenceDenial(message string) ReferenceDenial {
	return ReferenceDenial{message: message}
}

func (e ReferenceDenial) Error() string { return e.message }

// ReferenceKey canonicalizes (machine, session) into a sessiontree.NodeKey.
func (c *Component) ReferenceKey(machine, session string) sessiontree.NodeKey {
	return sessiontree.NodeKey{MachineID: c.host.ReferenceMachine(machine), SessionID: strings.TrimSpace(session)}
}

// ReferenceRules resolves the session reference governance rules for (machine, session).
func (c *Component) ReferenceRules(ctx context.Context, machine, session string) (ReferenceRules, error) {
	from := c.ReferenceKey(machine, session)
	if from.MachineID == "" || from.SessionID == "" {
		return ReferenceRules{}, nil
	}
	original := from
	aliases := c.host.PhysicalAliases(from.MachineID)
	nodes, allowlist, grants, err := c.readReferenceRules(ctx, from, aliases...)
	if err == nil && len(nodes) == 0 {
		if row, ok := c.host.NodeSession(from.MachineID, from.SessionID); ok {
			// Runtime aliases are attested by the node's session snapshot.
			for _, alias := range row.Aliases() {
				candidate := c.ReferenceKey(from.MachineID, alias)
				nodes, allowlist, grants, err = c.readReferenceRules(ctx, candidate, aliases...)
				if err != nil || len(nodes) != 0 {
					from = candidate
					break
				}
			}
		}
	}
	if err != nil {
		return ReferenceRules{}, err
	}
	seen := make(map[sessiontree.NodeKey]bool, len(nodes))
	for i := range nodes {
		node := &nodes[i]
		node.MachineID = c.host.ReferenceMachine(node.MachineID)
		node.ParentMachineID = c.host.ReferenceMachine(node.ParentMachineID)
		node.RootMachineID = c.host.ReferenceMachine(node.RootMachineID)
		if node.RuntimeMachine != "" {
			node.RuntimeMachine = wireids.MachineID(c.host.ReferenceMachine(node.RuntimeMachine.String()))
		}
		key := sessiontree.KeyOf(*node)
		if seen[key] {
			return ReferenceRules{}, sessiontree.ErrInvalidRef
		}
		seen[key] = true
	}
	// Observed nodes record topology only; folder reference guardrails apply to sessions the tree governs. A session
	// filed under a project is governed: its project manager reaches it, and its siblings stay hidden from it.
	// A project manager is an Assistant conversation that acts with the Assistant's reach.
	if len(nodes) != 0 && c.host.IsProjectLeader(ctx, original.MachineID, original.SessionID) {
		return ReferenceRules{original: original, from: original}, nil
	}
	for _, node := range nodes {
		if node.Observed && sessiontree.KeyOf(node) == from && !sessiontree.IsProjectSessionID(node.ParentSessionID) && !c.heldOutOfProjects(ctx, node) || c.leadsProjectNode(ctx, original, node) {
			return ReferenceRules{original: original, from: original}, nil
		}
	}
	for _, refs := range [][]sessiontree.NodeKey{allowlist, grants} {
		for i, ref := range refs {
			refs[i] = c.ReferenceKey(ref.MachineID, ref.SessionID)
		}
	}
	tree := sessiontree.NewReferenceTree(nodes)
	isMainRoot := false
	if len(nodes) != 0 {
		if root, err := c.graphProjectRoot(ctx); err == nil && root.SessionID != "" {
			root = c.ReferenceKey(root.MachineID, root.SessionID)
			if seen[root] {
				tree = tree.WithMainRoot(root)
				isMainRoot = tree.Canonical(from) == root
			}
		}
	}
	return ReferenceRules{tree, from, original, allowlist, grants, len(nodes) != 0, isMainRoot}, nil
}

// ToolReferenceRules resolves the session reference governance rules for the MCP tool caller in ctx.
func (c *Component) ToolReferenceRules(ctx context.Context) (ReferenceRules, error) {
	machine, conversation := c.host.ToolCaller(ctx)
	return c.ReferenceRules(ctx, machine, conversation)
}

// ReferenceError formats a ReferenceDecision refusal as a localized ReferenceDenial (or nil when allowed).
func (c *Component) ReferenceError(ctx context.Context, decision sessiontree.ReferenceDecision) error {
	var key string
	switch decision {
	case sessiontree.ReferenceAllowed:
		return nil
	case sessiontree.ReferenceAncestor:
		key = "ancestor"
	case sessiontree.ReferenceReportParent:
		key = "report_parent"
	case sessiontree.ReferenceSpawnDescendant:
		key = "spawn_descendant"
	case sessiontree.ReferenceReadOnly:
		key = "read_only"
	case sessiontree.ReferenceAllowlistParent:
		key = "allowlist_parent"
	case sessiontree.ReferenceAllowlistSibling:
		key = "allowlist_sibling"
	default:
		key = "hidden"
	}
	return ReferenceDenial{message: i18n.T(i18n.Lang(c.host.ToolLanguage(ctx)).Or(i18n.Default), "assistant-session_references."+key)}
}

// CheckReference checks whether (fromMachine, fromSession) may perform action on (toMachine, toSession)
// by routing authorization through nodegraph.Can.
func (c *Component) CheckReference(ctx context.Context, fromMachine, fromSession, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	from := c.ReferenceKey(fromMachine, fromSession)
	to := c.ReferenceKey(toMachine, toSession)
	var graphAction nodegraphwire.Action
	switch action {
	case sessiontree.ReferenceRead:
		graphAction = nodegraphwire.ActionRead
	case sessiontree.ReferenceMessage:
		graphAction = nodegraphwire.ActionMessage
	case sessiontree.ReferenceSpawn:
		graphAction = nodegraphwire.ActionSpawn
	case sessiontree.ReferenceReport:
		graphAction = nodegraphwire.ActionReport
	default:
		return c.evaluateReference(ctx, fromMachine, fromSession, toMachine, toSession, action)
	}
	dec, err := c.nodeGraph().Can(ctx,
		nodegraphwire.SessionNodeID(from.MachineID, from.SessionID),
		nodegraphwire.SessionNodeID(to.MachineID, to.SessionID),
		graphAction,
	)
	if err != nil {
		return err
	}
	if !dec.Allowed {
		return ReferenceDenial{message: cmp.Or(dec.Reason, c.ReferenceError(ctx, sessiontree.ReferenceHidden).Error())}
	}
	return nil
}

func (c *Component) evaluateReference(ctx context.Context, fromMachine, fromSession, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	rules, err := c.ReferenceRules(ctx, fromMachine, fromSession)
	if err != nil {
		return err
	}
	return c.ReferenceError(ctx, rules.Check(c.ReferenceKey(toMachine, toSession), action))
}

// CheckToolReference checks whether the MCP tool caller in ctx may perform action on (toMachine, toSession).
func (c *Component) CheckToolReference(ctx context.Context, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	machine, conversation := c.host.ToolCaller(ctx)
	return c.CheckReference(ctx, machine, conversation, toMachine, toSession, action)
}

// CheckTreeReportParent checks whether from may report to to as its tree parent via nodegraph.Can(ActionReport).
func (c *Component) CheckTreeReportParent(ctx context.Context, from, to sessiontree.NodeKey) error {
	fromKey := c.ReferenceKey(from.MachineID, from.SessionID)
	toKey := c.ReferenceKey(to.MachineID, to.SessionID)
	dec, err := c.nodeGraph().Can(ctx,
		nodegraphwire.SessionNodeID(fromKey.MachineID, fromKey.SessionID),
		nodegraphwire.SessionNodeID(toKey.MachineID, toKey.SessionID),
		nodegraphwire.ActionReport,
	)
	if err != nil {
		return err
	}
	if !dec.Allowed {
		return ReferenceDenial{message: cmp.Or(dec.Reason, c.ReferenceError(ctx, sessiontree.ReferenceReportParent).Error())}
	}
	return nil
}

func (c *Component) evaluateReportParent(ctx context.Context, from, to sessiontree.NodeKey) error {
	rules, err := c.ReferenceRules(ctx, from.MachineID, from.SessionID)
	if err != nil {
		return err
	}
	if !rules.InTree() {
		return c.ReferenceError(ctx, sessiontree.ReferenceReportParent)
	}
	return c.ReferenceError(ctx, rules.Check(to, sessiontree.ReferenceReport))
}

// RequireUngoverned denies a session that is governed by a session tree (unless it is the Main root).
func (c *Component) RequireUngoverned(ctx context.Context, machine, session string, decision sessiontree.ReferenceDecision) error {
	rules, err := c.ReferenceRules(ctx, machine, session)
	if err != nil {
		return err
	}
	if rules.inTree && !rules.isMainRoot {
		return c.ReferenceError(ctx, decision)
	}
	return nil
}

// RecordUserMentions records user-authored @session mentions as session tree reference grants.
func (c *Component) RecordUserMentions(ctx context.Context, p assistantwire.SessionMentionSubmission) error {
	to := c.ReferenceKey(p.MachineID, p.SessionID)
	if to.MachineID == "" || to.SessionID == "" || p.MessageID.String() == "" {
		return sessiontree.ErrInvalidRef
	}
	var targets []sessiontree.NodeKey
	for _, mention := range prompts.SessionMentions(p.Text) {
		machine := c.host.Canonical(mention.MachineID)
		outMachine, outSession := c.host.ResolveA2ARef(ctx, machine, mention.SessionID)
		targets = append(targets, c.ReferenceKey(outMachine, outSession))
	}
	if len(targets) == 0 {
		return nil
	}
	return c.recordUserReferences(ctx, to, p.MessageID.String(), targets)
}

type referenceAllowlistRequest struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Siblings  []struct {
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
	} `json:"siblings"`
}

func (c *Component) setReferenceAllowlist(ctx context.Context, actor sessiontree.NodeKey, req referenceAllowlistRequest) error {
	child := c.ReferenceKey(req.MachineID, req.SessionID)
	if child.MachineID == "" || child.SessionID == "" || req.Siblings == nil {
		return c.ReferenceError(ctx, sessiontree.ReferenceAllowlistSibling)
	}
	keys := make([]sessiontree.NodeKey, 2, 2+len(req.Siblings))
	keys[0], keys[1] = actor, child
	for _, ref := range req.Siblings {
		keys = append(keys, c.ReferenceKey(ref.MachineID, ref.SessionID))
	}
	var nodes map[sessiontree.NodeKey]proto.SessionTreeNode
	for i, key := range keys {
		if key.MachineID == "" || key.SessionID == "" {
			continue
		}
		if nodes == nil {
			var err error
			nodes, err = c.graphTreeNodesMap(ctx)
			if err != nil {
				return err
			}
		}
		node, err := c.graphSessionNode(ctx, nodes, key.MachineID, key.SessionID)
		if err != nil {
			return err
		}
		if node != nil {
			keys[i] = sessiontree.KeyOf(*node)
		}
	}
	decision, err := c.saveReferenceAllowlist(ctx, keys[0], keys[1], keys[2:])
	if err != nil {
		return err
	}
	if decision == sessiontree.ReferenceAllowed {
		c.host.RecheckRoutedQuestions(ctx, time.Now())
	}
	return c.ReferenceError(ctx, decision)
}

func (c *Component) registerRoutes(k seam.Kernel) {
	k.Route(seam.NewRoute("PUT /api/v1/sessions/tree/references", func(w http.ResponseWriter, r *http.Request) {
		if !k.Full(r) {
			apierr.Write(w, http.StatusForbidden, c.ReferenceError(r.Context(), sessiontree.ReferenceAllowlistParent))
			return
		}
		var req referenceAllowlistRequest
		var tooLarge *http.MaxBytesError
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			if errors.As(err, &tooLarge) {
				apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, fmt.Errorf("request body is larger than %d bytes", tooLarge.Limit))
				return
			}
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := c.setReferenceAllowlist(r.Context(), sessiontree.NodeKey{}, req); err != nil {
			apierr.Write(w, http.StatusForbidden, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

func (c *Component) seamToolTreeAllowSiblings(ctx context.Context, args json.RawMessage) (string, error) {
	if !c.host.IsAgentToolSurface(ctx) {
		return "", errors.New("unknown tool tree_allow_siblings")
	}
	machine, session := c.host.ToolCaller(ctx)
	actor := c.ReferenceKey(machine, session)
	if actor.MachineID == "" || actor.SessionID == "" {
		return "", c.ReferenceError(ctx, sessiontree.ReferenceAllowlistParent)
	}
	var req referenceAllowlistRequest
	if err := json.Unmarshal(args, &req); err != nil {
		return "", err
	}
	req.MachineID = cmp.Or(req.MachineID, actor.MachineID)
	if err := c.setReferenceAllowlist(ctx, actor, req); err != nil {
		return "", err
	}
	return `{"updated":true}`, nil
}

// --- Store / MemGraph persistence & graph hooks ---

func (c *Component) readReferenceRules(ctx context.Context, caller sessiontree.NodeKey, aliases ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error) {
	if st := c.refStore(); st != nil {
		return st.SessionTreeReferenceRules(ctx, caller, aliases...)
	}
	allNodes, err := c.graphTreeNodesMap(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	if !slices.Contains(aliases, caller.MachineID) {
		aliases = append(slices.Clone(aliases), caller.MachineID)
	}
	key := sessiontree.NodeKey{SessionID: caller.SessionID}
	var node proto.SessionTreeNode
	for _, machine := range aliases {
		key.MachineID = machine
		if exact, ok := allNodes[key]; ok {
			if node.SessionID != "" {
				return nil, nil, nil, sessiontree.ErrInvalidRef
			}
			node = exact
		}
	}
	if node.SessionID == "" {
		for _, n := range allNodes {
			if n.ResumeHandle == caller.SessionID &&
				(slices.Contains(aliases, n.MachineID) || slices.Contains(aliases, sessiontree.RuntimeMachine(n))) &&
				(node.SessionID == "" || n.SuccessorRef == "" && node.SuccessorRef != "" || n.SuccessorRef == node.SuccessorRef && n.UpdatedAt.After(node.UpdatedAt)) {
				node = n
			}
		}
	}
	if node.SessionID == "" {
		return nil, nil, nil, nil
	}
	key = sessiontree.KeyOf(node)
	g := c.nodeGraph()
	srcID := nodegraphwire.SessionNodeID(key.MachineID, key.SessionID)
	shareConns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnSiblingShare})
	if err != nil {
		return nil, nil, nil, err
	}
	allowlist := make([]sessiontree.NodeKey, 0, len(shareConns))
	for _, conn := range shareConns {
		if conn.Dst.Kind == nodegraphwire.KindSession {
			k := sessiontree.NodeKey{MachineID: string(conn.Dst.Scope), SessionID: string(conn.Dst.Entity)}
			if !slices.Contains(allowlist, k) {
				allowlist = append(allowlist, k)
			}
		}
	}
	grantConns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnQuoteGrant})
	if err != nil {
		return nil, nil, nil, err
	}
	grantMachines := append(slices.Clone(aliases), node.MachineID, sessiontree.RuntimeMachine(node))
	slices.Sort(grantMachines)
	grantMachines = slices.Compact(grantMachines)
	grantSessions := []string{node.SessionID, caller.SessionID, node.ResumeHandle}
	slices.Sort(grantSessions)
	grantSessions = slices.Compact(grantSessions)
	var grants []sessiontree.NodeKey
	for _, conn := range grantConns {
		if conn.Src.Kind != nodegraphwire.KindSession || conn.Dst.Kind != nodegraphwire.KindSession {
			continue
		}
		if slices.Contains(grantMachines, string(conn.Src.Scope)) && slices.Contains(grantSessions, string(conn.Src.Entity)) {
			k := sessiontree.NodeKey{MachineID: string(conn.Dst.Scope), SessionID: string(conn.Dst.Entity)}
			if !slices.Contains(grants, k) {
				grants = append(grants, k)
			}
		}
	}
	return sessiontree.FilterNodesByRoot(slices.Collect(maps.Values(allNodes)), node.RootMachineID, node.RootSessionID), allowlist, grants, nil
}

func (c *Component) saveReferenceAllowlist(ctx context.Context, actor, child sessiontree.NodeKey, targets []sessiontree.NodeKey) (sessiontree.ReferenceDecision, error) {
	if st := c.refStore(); st != nil {
		return st.SessionTreeSetReferenceAllowlist(ctx, actor, child, targets)
	}
	allNodes, err := c.graphTreeNodesMap(ctx)
	if err != nil {
		return sessiontree.ReferenceAllowed, err
	}
	node := allNodes[child]
	tree := sessiontree.NewReferenceTree(sessiontree.FilterNodesByRoot(slices.Collect(maps.Values(allNodes)), node.RootMachineID, node.RootSessionID))
	decision := sessiontree.ValidateReferenceAllowlist(tree, actor, child, targets)
	if decision != sessiontree.ReferenceAllowed {
		return decision, nil
	}
	g := c.nodeGraph()
	srcID := nodegraphwire.SessionNodeID(child.MachineID, child.SessionID)
	if err := g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnSiblingShare}); err != nil {
		return sessiontree.ReferenceAllowed, err
	}
	for _, target := range targets {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    srcID,
			Dst:    nodegraphwire.SessionNodeID(target.MachineID, target.SessionID),
			Kind:   nodegraphwire.ConnSiblingShare,
			Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
			Source: nodegraphwire.SourceExplicitBinding,
		}); err != nil {
			return sessiontree.ReferenceAllowed, err
		}
	}
	return decision, nil
}

func (c *Component) recordUserReferences(ctx context.Context, to sessiontree.NodeKey, msgID string, targets []sessiontree.NodeKey) error {
	if st := c.refStore(); st != nil {
		return st.SessionTreeRecordUserReferences(ctx, to, msgID, targets)
	}
	g := c.nodeGraph()
	srcID := nodegraphwire.SessionNodeID(to.MachineID, to.SessionID)
	for _, target := range targets {
		if _, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    srcID,
			Dst:    nodegraphwire.SessionNodeID(target.MachineID, target.SessionID),
			Kind:   nodegraphwire.ConnQuoteGrant,
			Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
			Source: nodegraphwire.SourceUser,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (c *Component) clearReparentedReferences(ctx context.Context, key sessiontree.NodeKey, _ sessiontree.NodeKey) {
	g := c.nodeGraph()
	srcID := nodegraphwire.SessionNodeID(key.MachineID, key.SessionID)
	_ = g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Src: &srcID, Kind: nodegraphwire.ConnSiblingShare})
	_ = g.RemoveConnections(ctx, nodegraphwire.ConnFilter{Dst: &srcID, Kind: nodegraphwire.ConnSiblingShare})
}

func (c *Component) migrateHandoverReferences(ctx context.Context, oldID, newID nodegraphwire.NodeID) {
	if oldID.Kind != nodegraphwire.KindSession || newID.Kind != nodegraphwire.KindSession {
		return
	}
	mid := string(oldID.Scope)
	oldSID := string(oldID.Entity)
	oldKey := sessiontree.NodeKey{MachineID: mid, SessionID: oldSID}
	allNodes, _ := c.graphTreeNodesMap(ctx)
	cur := allNodes[oldKey]
	g := c.nodeGraph()

	if conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Src: &oldID, Kind: nodegraphwire.ConnSiblingShare}); err == nil {
		for _, conn := range conns {
			_, _ = g.PutConnection(ctx, nodegraphwire.Connection{
				Src:    newID,
				Dst:    conn.Dst,
				Kind:   nodegraphwire.ConnSiblingShare,
				Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
				Source: nodegraphwire.SourceExplicitBinding,
			})
		}
	}
	if cur.ParentSessionID != "" {
		if conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Dst: &oldID, Kind: nodegraphwire.ConnSiblingShare}); err == nil {
			for _, conn := range conns {
				if conn.Src.Kind != nodegraphwire.KindSession {
					continue
				}
				row := allNodes[sessiontree.NodeKey{MachineID: string(conn.Src.Scope), SessionID: string(conn.Src.Entity)}]
				if row.ParentMachineID == cur.ParentMachineID && row.ParentSessionID == cur.ParentSessionID {
					_, _ = g.PutConnection(ctx, nodegraphwire.Connection{
						Src:    conn.Src,
						Dst:    newID,
						Kind:   nodegraphwire.ConnSiblingShare,
						Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
						Source: nodegraphwire.SourceExplicitBinding,
					})
				}
			}
		}
	}
	machines := append([]string{mid, sessiontree.RuntimeMachine(cur)}, c.host.PhysicalAliases(mid)...)
	slices.Sort(machines)
	machines = slices.DeleteFunc(slices.Compact(machines), func(m string) bool { return m == "" })
	sessions := []string{oldSID, cur.ResumeHandle}
	slices.Sort(sessions)
	sessions = slices.DeleteFunc(slices.Compact(sessions), func(sid string) bool { return sid == "" })
	if conns, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Kind: nodegraphwire.ConnQuoteGrant}); err == nil {
		for _, conn := range conns {
			if conn.Src.Kind != nodegraphwire.KindSession || conn.Dst.Kind != nodegraphwire.KindSession {
				continue
			}
			if slices.Contains(machines, string(conn.Src.Scope)) && slices.Contains(sessions, string(conn.Src.Entity)) {
				_, _ = g.PutConnection(ctx, nodegraphwire.Connection{
					Src:    newID,
					Dst:    conn.Dst,
					Kind:   nodegraphwire.ConnQuoteGrant,
					Perms:  []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermMessage},
					Source: nodegraphwire.SourceUser,
				})
			}
		}
	}
}

func (c *Component) graphTreeNodesMap(ctx context.Context) (map[sessiontree.NodeKey]proto.SessionTreeNode, error) {
	gnodes, err := c.nodeGraph().ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	out := make(map[sessiontree.NodeKey]proto.SessionTreeNode, len(gnodes))
	for _, gn := range gnodes {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn); ok {
			out[sessiontree.KeyOf(n)] = n
		}
	}
	return out, nil
}

func (c *Component) graphProjectRoot(ctx context.Context) (sessiontree.NodeKey, error) {
	roots, err := c.nodeGraph().ListNodes(ctx, nodegraphwire.NodeFilter{Labels: map[string]string{"role": "project_root"}})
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

func (c *Component) graphSessionNode(ctx context.Context, allNodes map[sessiontree.NodeKey]proto.SessionTreeNode, machine, session string) (*proto.SessionTreeNode, error) {
	canon, aliases := c.host.ResolvePhysicalMachine(strings.TrimSpace(machine))
	machines := append([]string{canon}, aliases...)
	keys := make([]sessiontree.NodeKey, 0, len(machines))
	for _, m := range machines {
		keys = append(keys, sessiontree.NodeKey{MachineID: strings.TrimSpace(m), SessionID: strings.TrimSpace(session)})
	}
	n, err := sessiontree.ResolveNode(keys, func(key sessiontree.NodeKey, byHandle bool) (*proto.SessionTreeNode, error) {
		if !byHandle {
			if row, ok := allNodes[key]; ok {
				cp := row
				return &cp, nil
			}
			return nil, nil
		}
		var latest *proto.SessionTreeNode
		for _, row := range allNodes {
			if (key.MachineID == "" || row.MachineID == key.MachineID || sessiontree.RuntimeMachine(row) == key.MachineID) && row.ResumeHandle == key.SessionID &&
				(latest == nil || row.UpdatedAt.After(latest.UpdatedAt) || row.UpdatedAt.Equal(latest.UpdatedAt) && row.SessionID < latest.SessionID) {
				cp := row
				latest = &cp
			}
		}
		return latest, nil
	})
	if err != nil || n != nil {
		return n, err
	}
	trimmed := strings.TrimSpace(session)
	for _, m := range machines {
		m = strings.TrimSpace(m)
		if live, ok := c.host.NodeSession(m, trimmed); ok && live.SessionID == trimmed {
			for _, alias := range live.Aliases() {
				for _, row := range allNodes {
					if (m == "" || row.MachineID == m || sessiontree.RuntimeMachine(row) == m) && row.ResumeHandle == alias {
						cp := row
						return &cp, nil
					}
				}
			}
		}
	}
	return nil, nil
}

// heldOutOfProjects reports whether the user kept node in Unsorted: such a session stays governed, so it loses
// the project manager's reach it had while filed.
func (c *Component) heldOutOfProjects(ctx context.Context, node proto.SessionTreeNode) bool {
	src := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	conns, err := c.nodeGraph().ListConnections(ctx, nodegraphwire.ConnFilter{Src: &src, Kind: nodegraphwire.ConnBelongsTo})
	if err != nil {
		return false
	}
	for _, conn := range conns {
		if a, ok := nodegraph.UnmarshalProjectFilingMeta(conn.Meta); ok && a.State == "held_out" {
			return true
		}
	}
	return false
}

func (c *Component) leadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	if node.Kind != proto.SessionTreeKindProject {
		return false
	}
	dst := nodegraphwire.SessionNodeID(node.MachineID, node.SessionID)
	conns, err := c.nodeGraph().ListConnections(ctx, nodegraphwire.ConnFilter{Dst: &dst, Kind: nodegraphwire.ConnManages})
	if err != nil {
		return false
	}
	for _, conn := range conns {
		if conn.Src.Kind == nodegraphwire.KindSession && string(conn.Src.Entity) == caller.SessionID && caller.SessionID != node.SessionID {
			if caller.MachineID == c.host.ReferenceMachine(node.MachineID) ||
				caller.MachineID == c.host.ReferenceMachine(sessiontree.RuntimeMachine(node)) ||
				string(conn.Src.Scope) == "" || string(conn.Src.Scope) == "assistant" ||
				caller.MachineID == c.host.ReferenceMachine(string(conn.Src.Scope)) {
				return true
			}
		}
		if _, dirID, ok := nodegraph.UnmarshalManagesMeta(conn.Meta); ok && dirID != "" && dirID != node.SessionID && dirID == caller.SessionID {
			return true
		}
	}
	return false
}

type referencesGraphSubscriber struct {
	comp *Component
}

func (referencesGraphSubscriber) Name() string { return "references" }

func (s referencesGraphSubscriber) OnGraphEvent(ctx context.Context, ev nodegraphwire.Event) {
	switch ev.Kind {
	case nodegraphwire.UserMentionsSubmitted:
		if sub, ok := nodegraph.UnmarshalSessionMentionsPayload(ev.Payload); ok {
			_ = s.comp.RecordUserMentions(ctx, sub)
		}
	case nodegraphwire.ConnectionPut:
		if ev.Conn != nil && ev.Conn.Kind == nodegraphwire.ConnParent && ev.Conn.Source == nodegraphwire.SourceUser && ev.Conn.Src.Kind == nodegraphwire.KindSession {
			s.comp.clearReparentedReferences(ctx, sessiontree.NodeKey{MachineID: string(ev.Conn.Src.Scope), SessionID: string(ev.Conn.Src.Entity)}, sessiontree.NodeKey{})
		}
	case nodegraphwire.ConnectionRemoved:
		if ev.Conn != nil && ev.Conn.Kind == nodegraphwire.ConnParent && ev.Conn.Source == nodegraphwire.SourceUser && ev.Conn.Src.Kind == nodegraphwire.KindSession {
			s.comp.clearReparentedReferences(ctx,
				sessiontree.NodeKey{MachineID: string(ev.Conn.Src.Scope), SessionID: string(ev.Conn.Src.Entity)},
				sessiontree.NodeKey{MachineID: string(ev.Conn.Dst.Scope), SessionID: string(ev.Conn.Dst.Entity)},
			)
		}
	case nodegraphwire.HandoverCompleted:
		if ev.Conn != nil {
			s.comp.migrateHandoverReferences(ctx, ev.Conn.Src, ev.Conn.Dst)
		}
	}
}

type referencesPolicyHook struct {
	comp *Component
}

func (referencesPolicyHook) Name() string { return "references" }

func (referencesPolicyHook) Actions() []nodegraphwire.Action {
	return []nodegraphwire.Action{
		nodegraphwire.ActionReport,
		nodegraphwire.ActionRead,
		nodegraphwire.ActionMessage,
		nodegraphwire.ActionSpawn,
	}
}

func (h referencesPolicyHook) Evaluate(ctx context.Context, _ nodegraph.Reader, src, dst nodegraphwire.NodeID, action nodegraphwire.Action) (nodegraphwire.Decision, bool, error) {
	if src.Kind != nodegraphwire.KindSession || dst.Kind != nodegraphwire.KindSession {
		return nodegraphwire.Decision{Allowed: true}, false, nil
	}
	from := h.comp.ReferenceKey(string(src.Scope), string(src.Entity))
	to := h.comp.ReferenceKey(string(dst.Scope), string(dst.Entity))
	if action == nodegraphwire.ActionReport {
		if err := h.comp.evaluateReportParent(ctx, from, to); err != nil {
			var denial ReferenceDenial
			if errors.As(err, &denial) {
				return nodegraphwire.Decision{
					Allowed: false,
					Reason:  err.Error(),
					Code:    CodeSessionReferenceDenied,
				}, true, nil
			}
			return nodegraphwire.Decision{}, true, err
		}
		return nodegraphwire.Decision{Allowed: true}, true, nil
	}
	rules, err := h.comp.ReferenceRules(ctx, from.MachineID, from.SessionID)
	if err != nil {
		return nodegraphwire.Decision{}, true, err
	}
	if !rules.InTree() {
		if action == nodegraphwire.ActionSpawn && from != to {
			return nodegraphwire.Decision{
				Allowed: false,
				Reason:  h.comp.ReferenceError(ctx, sessiontree.ReferenceSpawnDescendant).Error(),
				Code:    CodeSessionReferenceDenied,
			}, true, nil
		}
		return nodegraphwire.Decision{Allowed: true}, false, nil
	}
	var refAction sessiontree.ReferenceAction
	switch action {
	case nodegraphwire.ActionRead:
		refAction = sessiontree.ReferenceRead
	case nodegraphwire.ActionMessage:
		refAction = sessiontree.ReferenceMessage
	case nodegraphwire.ActionSpawn:
		refAction = sessiontree.ReferenceSpawn
	default:
		return nodegraphwire.Decision{Allowed: true}, false, nil
	}
	if err := h.comp.ReferenceError(ctx, rules.Check(to, refAction)); err != nil {
		return nodegraphwire.Decision{
			Allowed: false,
			Reason:  err.Error(),
			Code:    CodeSessionReferenceDenied,
		}, true, nil
	}
	return nodegraphwire.Decision{Allowed: true}, true, nil
}
