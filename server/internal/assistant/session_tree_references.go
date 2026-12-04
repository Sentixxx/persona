package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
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

type sessionReferenceRules struct {
	tree              sessiontree.ReferenceTree
	from, original    sessiontree.NodeKey
	allowlist, grants []sessiontree.NodeKey
	inTree            bool
	isMainRoot        bool
}

const codeSessionReferenceDenied = "session_reference_denied"

type sessionReferenceDenial struct{ message string }

func (e sessionReferenceDenial) Error() string { return e.message }

func (s *Service) referenceMachine(machine string) string {
	machine = strings.TrimSpace(machine)
	if d := s.physicalDevices(); d != nil && machine != "" {
		return d.Canonical(machine)
	}
	return machine
}

func (s *Service) referenceKey(machine, session string) sessiontree.NodeKey {
	return sessiontree.NodeKey{MachineID: s.referenceMachine(machine), SessionID: strings.TrimSpace(session)}
}

func (s *Service) sessionReferenceRules(ctx context.Context, machine, session string) (sessionReferenceRules, error) {
	from := s.referenceKey(machine, session)
	if from.MachineID == "" || from.SessionID == "" {
		return sessionReferenceRules{}, nil
	}
	original := from
	store, aliases := s.sessionTreeStore(), s.physicalAliases(from.MachineID)
	nodes, allowlist, grants, err := store.SessionTreeReferenceRules(ctx, from, aliases...)
	if err == nil && len(nodes) == 0 {
		if row, ok := s.nodeSession(from.MachineID, from.SessionID); ok {
			// Runtime aliases are attested by the node's session snapshot.
			for _, alias := range row.Aliases() {
				candidate := s.referenceKey(from.MachineID, alias)
				nodes, allowlist, grants, err = store.SessionTreeReferenceRules(ctx, candidate, aliases...)
				if err != nil || len(nodes) != 0 {
					from = candidate
					break
				}
			}
		}
	}
	if err != nil {
		return sessionReferenceRules{}, err
	}
	seen := make(map[sessiontree.NodeKey]bool, len(nodes))
	for i := range nodes {
		node := &nodes[i]
		node.MachineID = s.referenceMachine(node.MachineID)
		node.ParentMachineID = s.referenceMachine(node.ParentMachineID)
		node.RootMachineID = s.referenceMachine(node.RootMachineID)
		if node.RuntimeMachine != "" {
			node.RuntimeMachine = wireids.MachineID(s.referenceMachine(node.RuntimeMachine.String()))
		}
		key := sessiontree.KeyOf(*node)
		if seen[key] {
			return sessionReferenceRules{}, sessiontree.ErrInvalidRef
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
		if node.Observed && sessiontree.KeyOf(node) == from || s.leadsProjectNode(ctx, original, node) {
			return sessionReferenceRules{original: original, from: original}, nil
		}
	}
	for _, refs := range [][]sessiontree.NodeKey{allowlist, grants} {
		for i, ref := range refs {
			refs[i] = s.referenceKey(ref.MachineID, ref.SessionID)
		}
	}
	tree := sessiontree.NewReferenceTree(nodes)
	isMainRoot := false
	if len(nodes) != 0 {
		if root, err := s.projectStore().ProjectTreeRoot(ctx); err == nil && root.SessionID != "" {
			root = s.referenceKey(root.MachineID, root.SessionID)
			if seen[root] {
				tree = tree.WithMainRoot(root)
				isMainRoot = tree.Canonical(from) == root
			}
		}
	}
	return sessionReferenceRules{tree, from, original, allowlist, grants, len(nodes) != 0, isMainRoot}, nil
}

func (rules sessionReferenceRules) check(to sessiontree.NodeKey, action sessiontree.ReferenceAction) sessiontree.ReferenceDecision {
	if to == rules.original {
		to = rules.from
	}
	return sessiontree.CanReference(rules.tree, rules.from, to, action, rules.allowlist, rules.grants)
}

func (rules sessionReferenceRules) visible(to sessiontree.NodeKey) bool {
	rules.grants = nil
	return rules.check(to, sessiontree.ReferenceRead) == sessiontree.ReferenceAllowed
}

func (s *Service) referenceError(ctx context.Context, decision sessiontree.ReferenceDecision) error {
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
	return sessionReferenceDenial{message: i18n.T(i18n.Lang(s.toolLanguage(ctx)).Or(i18n.Default), "assistant-session_references."+key)}
}

func (s *Service) checkSessionReference(ctx context.Context, fromMachine, fromSession, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	rules, err := s.sessionReferenceRules(ctx, fromMachine, fromSession)
	if err != nil {
		return err
	}
	return s.referenceError(ctx, rules.check(s.referenceKey(toMachine, toSession), action))
}

func (s *Service) checkToolSessionReference(ctx context.Context, toMachine, toSession string, action sessiontree.ReferenceAction) error {
	caller, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	return s.checkSessionReference(ctx, caller.machine, caller.conversation, toMachine, toSession, action)
}

func (s *Service) recordUserSessionMentions(ctx context.Context, p assistantwire.SessionMentionSubmission) error {
	to := s.referenceKey(p.MachineID, p.SessionID)
	if to.MachineID == "" || to.SessionID == "" || p.MessageID.String() == "" {
		return sessiontree.ErrInvalidRef
	}
	var targets []sessiontree.NodeKey
	for _, mention := range prompts.SessionMentions(p.Text) {
		machine := s.canonical(mention.MachineID)
		ref := s.a2aResolve(ctx, assistantwire.A2AConfig{}, a2aRef{machine, mention.SessionID})
		targets = append(targets, s.referenceKey(ref.Machine, ref.Session))
	}
	if len(targets) == 0 {
		return nil
	}
	return s.sessionTreeStore().SessionTreeRecordUserReferences(ctx, to, p.MessageID.String(), targets)
}

type referenceAllowlistRequest struct {
	MachineID string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Siblings  []struct {
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
	} `json:"siblings"`
}

func (s *Service) setReferenceAllowlist(ctx context.Context, actor sessiontree.NodeKey, req referenceAllowlistRequest) error {
	child := s.referenceKey(req.MachineID, req.SessionID)
	if child.MachineID == "" || child.SessionID == "" || req.Siblings == nil {
		return s.referenceError(ctx, sessiontree.ReferenceAllowlistSibling)
	}
	keys := make([]sessiontree.NodeKey, 2, 2+len(req.Siblings))
	keys[0], keys[1] = actor, child
	for _, ref := range req.Siblings {
		keys = append(keys, s.referenceKey(ref.MachineID, ref.SessionID))
	}
	for i, key := range keys {
		if key.MachineID == "" || key.SessionID == "" {
			continue
		}
		node, err := s.projectSessionNode(ctx, key.MachineID, key.SessionID)
		if err != nil {
			return err
		}
		if node != nil {
			keys[i] = sessiontree.KeyOf(*node)
		}
	}
	decision, err := s.sessionTreeStore().SessionTreeSetReferenceAllowlist(ctx, keys[0], keys[1], keys[2:])
	if err != nil {
		return err
	}
	if decision == sessiontree.ReferenceAllowed {
		s.recheckRoutedQuestions(ctx, time.Now())
	}
	return s.referenceError(ctx, decision)
}

func (s *Service) sessionReferenceRoutes() {
	s.handle("PUT /api/v1/sessions/tree/references", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, s.referenceError(r.Context(), sessiontree.ReferenceAllowlistParent))
			return
		}
		var req referenceAllowlistRequest
		if err := decodeBody(w, r, &req, 1<<16); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if err := s.setReferenceAllowlist(r.Context(), sessiontree.NodeKey{}, req); err != nil {
			apierr.Write(w, http.StatusForbidden, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *Service) toolTreeAllowSiblings(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	actor := s.referenceKey(machine, session)
	if actor.MachineID == "" || actor.SessionID == "" {
		return "", s.referenceError(ctx, sessiontree.ReferenceAllowlistParent)
	}
	var req referenceAllowlistRequest
	if err := json.Unmarshal(args, &req); err != nil {
		return "", err
	}
	req.MachineID = cmp.Or(req.MachineID, actor.MachineID)
	if err := s.setReferenceAllowlist(ctx, actor, req); err != nil {
		return "", err
	}
	return `{"updated":true}`, nil
}

func (s *Service) toolSessionReferenceRules(ctx context.Context) (sessionReferenceRules, error) {
	caller, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	return s.sessionReferenceRules(ctx, caller.machine, caller.conversation)
}

// leadsProjectNode: conversation caller is the live Assistant conversation of project node, its manager.
func (s *Service) leadsProjectNode(ctx context.Context, caller sessiontree.NodeKey, node proto.SessionTreeNode) bool {
	if node.Kind != proto.SessionTreeKindProject || node.ResumeHandle == "" || node.ResumeHandle != caller.SessionID {
		return false
	}
	if caller.MachineID != s.referenceMachine(node.MachineID) && caller.MachineID != s.referenceMachine(sessiontree.RuntimeMachine(node)) {
		return false
	}
	return s.isLeader(ctx, caller.SessionID)
}

func (s *Service) requireUngovernedSession(ctx context.Context, machine, session string, decision sessiontree.ReferenceDecision) error {
	rules, err := s.sessionReferenceRules(ctx, machine, session)
	if err != nil {
		return err
	}
	if rules.inTree && !rules.isMainRoot {
		return s.referenceError(ctx, decision)
	}
	return nil
}

func (s *Service) checkConversationRelayReference(ctx context.Context, machine, to string, message relayMsg) error {
	if message.Tool != "conversation_send" {
		return nil
	}
	fromMachine := message.FromMachine
	if fromMachine == "" {
		fromMachine = s.settings(ctx).MachineID
	}
	return s.checkSessionReference(ctx, fromMachine, message.From, machine, to, sessiontree.ReferenceMessage)
}

func (s *Service) userQuotedSession(ctx context.Context, cfg assistantwire.A2AConfig, machine, session string, rejectAssistant bool) (proto.Session, error) {
	if err := s.conversationAvailable(ctx, machine, session); err != nil {
		return proto.Session{}, err
	}
	_, guest, err := s.guestOf(ctx, machine, session)
	if err != nil || guest || !s.a2aMachineAllowed(ctx, cfg, machine) {
		return proto.Session{}, s.referenceError(ctx, sessiontree.ReferenceHidden)
	}
	row, found := s.session(ctx, machine, session)
	if !found {
		// History can still serve the transcript after the runtime row has gone away.
		row = proto.Session{MachineID: machine, SessionID: session}
	}
	if rejectAssistant && row.Assistant {
		return proto.Session{}, errA2AReadAssistant
	}
	return row, nil
}
