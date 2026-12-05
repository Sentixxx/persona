package sessiontreecomp

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (b *sessionTreeBook) SessionTreeReferenceRules(_ context.Context, caller sessiontree.NodeKey, aliases ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !slices.Contains(aliases, caller.MachineID) {
		aliases = append(slices.Clone(aliases), caller.MachineID)
	}
	key := sessiontree.NodeKey{SessionID: caller.SessionID}
	var node proto.SessionTreeNode
	for _, machine := range aliases {
		key.MachineID = machine
		if exact, ok := b.nodes[key]; ok {
			if node.SessionID != "" {
				return nil, nil, nil, sessiontree.ErrInvalidRef
			}
			node = exact
		}
	}
	if node.SessionID == "" {
		for _, n := range b.nodes {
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
	grantMachines := append(slices.Clone(aliases), node.MachineID, sessiontree.RuntimeMachine(node))
	slices.Sort(grantMachines)
	grantMachines = slices.Compact(grantMachines)
	var grants []sessiontree.NodeKey
	grantSessions := []string{node.SessionID, caller.SessionID, node.ResumeHandle}
	slices.Sort(grantSessions)
	for _, grantSession := range slices.Compact(grantSessions) {
		if grantSession == "" {
			continue
		}
		for _, machine := range grantMachines {
			if machine == "" {
				continue
			}
			grants = append(grants, b.userReferences[sessiontree.NodeKey{MachineID: machine, SessionID: grantSession}]...)
		}
	}
	return b.listByRootLocked(node.RootMachineID, node.RootSessionID), slices.Clone(b.referenceAllowlist[key]), grants, nil
}

func (b *sessionTreeBook) clearReparentedReferencesLocked(key sessiontree.NodeKey, node proto.SessionTreeNode) {
	delete(b.referenceAllowlist, key)
	for sibling, targets := range b.referenceAllowlist {
		row := b.nodes[sibling]
		if row.ParentMachineID == node.ParentMachineID && row.ParentSessionID == node.ParentSessionID {
			b.referenceAllowlist[sibling] = slices.DeleteFunc(targets, func(target sessiontree.NodeKey) bool { return target == key })
		}
	}
}

func (b *sessionTreeBook) SessionTreeSetReferenceAllowlist(_ context.Context, actor, child sessiontree.NodeKey, targets []sessiontree.NodeKey) (sessiontree.ReferenceDecision, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	node := b.nodes[child]
	tree := sessiontree.NewReferenceTree(b.listByRootLocked(node.RootMachineID, node.RootSessionID))
	decision := sessiontree.ValidateReferenceAllowlist(tree, actor, child, targets)
	if decision == sessiontree.ReferenceAllowed {
		if b.referenceAllowlist == nil {
			b.referenceAllowlist = make(map[sessiontree.NodeKey][]sessiontree.NodeKey)
		}
		b.referenceAllowlist[child] = slices.Clone(targets)
	}
	return decision, nil
}

func (b *sessionTreeBook) SessionTreeRecordUserReferences(_ context.Context, to sessiontree.NodeKey, _ string, targets []sessiontree.NodeKey) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.userReferences == nil {
		b.userReferences = make(map[sessiontree.NodeKey][]sessiontree.NodeKey)
	}
	for _, target := range targets {
		if !slices.Contains(b.userReferences[to], target) {
			b.userReferences[to] = append(b.userReferences[to], target)
		}
	}
	return nil
}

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

const codeSessionReferenceDenied = "session_reference_denied"

// ReferenceDenial is a localized refusal returned when a session reference violates tree governance.
type ReferenceDenial struct{ message string }

// NewReferenceDenial constructs a ReferenceDenial carrying message.
func NewReferenceDenial(message string) ReferenceDenial {
	return ReferenceDenial{message: message}
}

func (e ReferenceDenial) Error() string { return e.message }

func (c *Component) referenceKey(machine, session string) sessiontree.NodeKey {
	return sessiontree.NodeKey{MachineID: c.host.ReferenceMachine(machine), SessionID: strings.TrimSpace(session)}
}

func (c *Component) sessionReferenceRules(ctx context.Context, machine, session string) (ReferenceRules, error) {
	from := c.referenceKey(machine, session)
	if from.MachineID == "" || from.SessionID == "" {
		return ReferenceRules{}, nil
	}
	original := from
	store, aliases := c.sessionTreeStore(), c.host.PhysicalAliases(from.MachineID)
	nodes, allowlist, grants, err := store.SessionTreeReferenceRules(ctx, from, aliases...)
	if err == nil && len(nodes) == 0 {
		if row, ok := c.host.NodeSession(from.MachineID, from.SessionID); ok {
			// Runtime aliases are attested by the node's session snapshot.
			for _, alias := range row.Aliases() {
				candidate := c.referenceKey(from.MachineID, alias)
				nodes, allowlist, grants, err = store.SessionTreeReferenceRules(ctx, candidate, aliases...)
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
	// Observed nodes record topology only (session_tree_registration.go). The
	// folder reference guardrails apply to sessions the tree governs, so an
	// observed caller keeps the behavior of a session outside the tree.
	// A project manager is an Assistant conversation that the project node only
	// addresses: it acts with the Assistant's reach, like Main, not as a session
	// the tree governs.
	for _, node := range nodes {
		if node.Observed && sessiontree.KeyOf(node) == from || c.leadsProjectNode(ctx, original, node) {
			return ReferenceRules{original: original, from: original}, nil
		}
	}
	for _, refs := range [][]sessiontree.NodeKey{allowlist, grants} {
		for i, ref := range refs {
			refs[i] = c.referenceKey(ref.MachineID, ref.SessionID)
		}
	}
	tree := sessiontree.NewReferenceTree(nodes)
	isMainRoot := false
	if len(nodes) != 0 {
		if root, err := c.host.ProjectTreeRoot(ctx); err == nil && root.SessionID != "" {
			root = c.referenceKey(root.MachineID, root.SessionID)
			if seen[root] {
				tree = tree.WithMainRoot(root)
				isMainRoot = tree.Canonical(from) == root
			}
		}
	}
	return ReferenceRules{tree, from, original, allowlist, grants, len(nodes) != 0, isMainRoot}, nil
}

func (c *Component) referenceError(ctx context.Context, decision sessiontree.ReferenceDecision) error {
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

func (c *Component) checkSessionReference(ctx context.Context, fromMachine, fromSession, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	rules, err := c.sessionReferenceRules(ctx, fromMachine, fromSession)
	if err != nil {
		return err
	}
	return c.referenceError(ctx, rules.Check(c.referenceKey(toMachine, toSession), action))
}

func (c *Component) checkToolSessionReference(ctx context.Context, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	machine, conversation := c.host.ToolCaller(ctx)
	return c.checkSessionReference(ctx, machine, conversation, toMachine, toSession, action)
}

func (c *Component) checkTreeReportParent(ctx context.Context, from, to sessiontree.NodeKey) error {
	rules, err := c.sessionReferenceRules(ctx, from.MachineID, from.SessionID)
	if err != nil {
		return err
	}
	if !rules.InTree() {
		return c.referenceError(ctx, sessiontree.ReferenceReportParent)
	}
	return c.referenceError(ctx, rules.Check(to, sessiontree.ReferenceReport))
}

func (c *Component) recordUserSessionMentions(ctx context.Context, p assistantwire.SessionMentionSubmission) error {
	to := c.referenceKey(p.MachineID, p.SessionID)
	if to.MachineID == "" || to.SessionID == "" || p.MessageID.String() == "" {
		return sessiontree.ErrInvalidRef
	}
	var targets []sessiontree.NodeKey
	for _, mention := range prompts.SessionMentions(p.Text) {
		machine := c.host.Canonical(mention.MachineID)
		outMachine, outSession := c.host.ResolveA2ARef(ctx, machine, mention.SessionID)
		targets = append(targets, c.referenceKey(outMachine, outSession))
	}
	if len(targets) == 0 {
		return nil
	}
	return c.sessionTreeStore().SessionTreeRecordUserReferences(ctx, to, p.MessageID.String(), targets)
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
	child := c.referenceKey(req.MachineID, req.SessionID)
	if child.MachineID == "" || child.SessionID == "" || req.Siblings == nil {
		return c.referenceError(ctx, sessiontree.ReferenceAllowlistSibling)
	}
	keys := make([]sessiontree.NodeKey, 2, 2+len(req.Siblings))
	keys[0], keys[1] = actor, child
	for _, ref := range req.Siblings {
		keys = append(keys, c.referenceKey(ref.MachineID, ref.SessionID))
	}
	for i, key := range keys {
		if key.MachineID == "" || key.SessionID == "" {
			continue
		}
		node, err := c.host.ProjectSessionNode(ctx, key.MachineID, key.SessionID)
		if err != nil {
			return err
		}
		if node != nil {
			keys[i] = sessiontree.KeyOf(*node)
		}
	}
	decision, err := c.sessionTreeStore().SessionTreeSetReferenceAllowlist(ctx, keys[0], keys[1], keys[2:])
	if err != nil {
		return err
	}
	if decision == sessiontree.ReferenceAllowed {
		c.host.RecheckRoutedQuestions(ctx, time.Now())
	}
	return c.referenceError(ctx, decision)
}

func (c *Component) registerSessionReferenceRoutes(k seam.Kernel) {
	k.Route(seam.NewRoute("PUT /api/v1/sessions/tree/references", func(w http.ResponseWriter, r *http.Request) {
		if !k.Full(r) {
			apierr.Write(w, http.StatusForbidden, c.referenceError(r.Context(), sessiontree.ReferenceAllowlistParent))
			return
		}
		var req referenceAllowlistRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if err := c.setReferenceAllowlist(r.Context(), sessiontree.NodeKey{}, req); err != nil {
			apierr.Write(w, http.StatusForbidden, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

func (c *Component) toolTreeAllowSiblings(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	actor := c.referenceKey(machine, session)
	if actor.MachineID == "" || actor.SessionID == "" {
		return "", c.referenceError(ctx, sessiontree.ReferenceAllowlistParent)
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

func (c *Component) toolSessionReferenceRules(ctx context.Context) (ReferenceRules, error) {
	machine, conversation := c.host.ToolCaller(ctx)
	return c.sessionReferenceRules(ctx, machine, conversation)
}

// leadsProjectNode: conversation caller is the live Assistant conversation of project node, its manager.
func (c *Component) leadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	if node.Kind != proto.SessionTreeKindProject || node.ResumeHandle == "" || node.ResumeHandle != caller.SessionID {
		return false
	}
	if caller.MachineID != c.host.ReferenceMachine(node.MachineID) && caller.MachineID != c.host.ReferenceMachine(sessiontree.RuntimeMachine(node)) {
		return false
	}
	return c.host.IsLeader(ctx, caller.SessionID)
}

func (c *Component) requireUngovernedSession(ctx context.Context, machine, session string, decision sessiontree.ReferenceDecision) error {
	rules, err := c.sessionReferenceRules(ctx, machine, session)
	if err != nil {
		return err
	}
	if rules.inTree && !rules.isMainRoot {
		return c.referenceError(ctx, decision)
	}
	return nil
}
