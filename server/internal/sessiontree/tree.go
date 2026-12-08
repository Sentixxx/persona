package sessiontree

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultMaxDepth is the default tree depth limit (validates 3-tier Project -> Issue -> Worker
	// workflows out of the box without hardcoding fixed tiers).
	DefaultMaxDepth = 3
	// HardMaxDepth is the absolute ceiling that prevents unbounded recursive scheduling.
	HardMaxDepth = 16
	// DefaultMaxActiveChildren bounds concurrent non-terminal direct children per parent.
	DefaultMaxActiveChildren = 4
	// HardMaxActiveChildren is the absolute ceiling per parent.
	HardMaxActiveChildren = 32
	// DefaultMaxTreeActive bounds concurrent non-terminal nodes across an entire root tree.
	DefaultMaxTreeActive = 12
	// HardMaxTreeActive is the absolute ceiling across a single tree.
	HardMaxTreeActive = 128
)

var (
	ErrInvalidRef             = errors.New("invalid session reference")
	ErrInvalidKind            = errors.New("invalid session tree kind")
	ErrInvalidState           = errors.New("invalid session tree state")
	ErrParentNotFound         = errors.New("parent session not found")
	ErrParentChanged          = errors.New("direct parent changed")
	ErrParentTerminal         = errors.New("cannot spawn child under a terminal session")
	ErrDuplicateNode          = errors.New("session already exists in tree")
	ErrMaxDepthExceeded       = errors.New("max session tree depth exceeded")
	ErrConcurrencyExceeded    = errors.New("session tree concurrency budget exceeded")
	ErrPolicyEscalation       = errors.New("child policy cannot exceed parent capability bounds")
	ErrWorkspaceViolation     = errors.New("workspace mode violates write isolation policy")
	ErrAutoCommitForbidden    = errors.New("auto_commit is forbidden; leave uncommitted changes for review")
	ErrNodeNotFound           = errors.New("session tree node not found")
	ErrInvalidDirectory       = errors.New("invalid session directory group")
	ErrCycleDetected          = errors.New("reparent would create a cycle in the session tree")
	ErrMachineLiveCapExceeded = errors.New("per-machine live child cap exceeded")
)

// NormalizeDirectories validates and normalizes a Session's optional cross-machine directory group.
// Each machine may have at most one primary directory and any number of secondary directories,
// with no duplicate (machine_id, path) entries.
func NormalizeDirectories(dirs []proto.SessionDirectory) ([]proto.SessionDirectory, error) {
	if len(dirs) == 0 {
		return nil, nil
	}
	out := make([]proto.SessionDirectory, 0, len(dirs))
	primaryByMachine := make(map[string]bool)
	seenPath := make(map[string]bool)
	for _, raw := range dirs {
		mid := strings.TrimSpace(raw.MachineID)
		p := strings.TrimSpace(raw.Path)
		if mid == "" || p == "" {
			return nil, fmt.Errorf("%w: each directory requires machine_id and path", ErrInvalidDirectory)
		}
		role := raw.Role
		if role == "" {
			if !primaryByMachine[mid] {
				role = proto.SessionDirPrimary
			} else {
				role = proto.SessionDirSecondary
			}
		}
		if !role.Valid() {
			return nil, fmt.Errorf("%w: invalid directory role %q", ErrInvalidDirectory, role)
		}
		if role == proto.SessionDirPrimary {
			if primaryByMachine[mid] {
				return nil, fmt.Errorf("%w: machine %q may have at most one primary directory", ErrInvalidDirectory, mid)
			}
			primaryByMachine[mid] = true
		}
		dupKey := mid + "\x00" + p
		if seenPath[dupKey] {
			return nil, fmt.Errorf("%w: duplicate directory %q on machine %q", ErrInvalidDirectory, p, mid)
		}
		seenPath[dupKey] = true
		out = append(out, proto.SessionDirectory{
			MachineID: mid,
			Path:      p,
			Role:      role,
			Label:     strings.TrimSpace(raw.Label),
			ReadOnly:  raw.ReadOnly,
		})
	}
	return out, nil
}

// DefaultRootPolicy returns the conservative bootstrap policy for a new root Session.
func DefaultRootPolicy() proto.SessionTreePolicy {
	return proto.SessionTreePolicy{
		MaxDepth:          DefaultMaxDepth,
		MaxActiveChildren: DefaultMaxActiveChildren,
		MaxTreeActive:     DefaultMaxTreeActive,
		AllowWrite:        true,
		AllowOutbound:     false,
	}
}

// NodeKey uniquely addresses a Session node across machines.
type NodeKey struct {
	MachineID string
	SessionID string
}

// KeyOf returns the canonical NodeKey for a SessionTreeNode.
func KeyOf(n proto.SessionTreeNode) NodeKey {
	return NodeKey{MachineID: strings.TrimSpace(n.MachineID), SessionID: strings.TrimSpace(n.SessionID)}
}

// ValidateRoot validates and normalizes a root Session registration request.
func ValidateRoot(req proto.SessionTreeRootRequest, now time.Time) (proto.SessionTreeNode, error) {
	mid := strings.TrimSpace(req.MachineID)
	sid := strings.TrimSpace(req.SessionID)
	if mid == "" || sid == "" || IsProjectSessionID(sid) {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: machine_id and session_id are required", ErrInvalidRef)
	}
	kind := req.Kind
	if kind == "" {
		kind = proto.SessionTreeKindSession
	}
	if !kind.Valid() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %q", ErrInvalidKind, req.Kind)
	}
	policy := DefaultRootPolicy()
	if req.Policy != nil {
		var err error
		policy, err = normalizeRootPolicy(*req.Policy)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
	}
	ws, err := normalizeWorkspace(req.Workspace, policy.AllowWrite, true)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	dirs, err := NormalizeDirectories(req.Directories)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return proto.SessionTreeNode{
		MachineID:       mid,
		SessionID:       sid,
		RootMachineID:   mid,
		RootSessionID:   sid,
		Depth:           0,
		Kind:            kind,
		Title:           strings.TrimSpace(req.Title),
		Description:     strings.TrimSpace(req.Description),
		Repo:            strings.TrimSpace(req.Repo),
		Directories:     dirs,
		DefaultPool:     strings.TrimSpace(req.DefaultPool),
		Zone:            strings.TrimSpace(req.Zone),
		Instructions:    strings.TrimSpace(req.Instructions),
		TodoID:          strings.TrimSpace(req.TodoID),
		State:           proto.SessionTreeStateActive,
		ProfileArtifact: strings.TrimSpace(req.ProfileArtifact),
		Workspace:       ws,
		Policy:          policy,
		CreatedAt:       ts,
		UpdatedAt:       ts,
	}, nil
}

// ValidateSpawn enforces depth, concurrency, monotonic policy attenuation, and workspace isolation
// gates before creating a child Session node under parent within the given root tree nodes.
func ValidateSpawn(treeNodes []proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, now time.Time) (proto.SessionTreeNode, error) {
	return validateSpawn(treeNodes, req, now, false)
}

// PlanDormantProject places a project using the same policy and depth rules as
// spawn. Capacity is reserved when its manager actually starts.
func PlanDormantProject(parent proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, now time.Time) (proto.SessionTreeNode, error) {
	req.Kind = proto.SessionTreeKindProject
	node, err := validateSpawn([]proto.SessionTreeNode{parent}, req, now, true)
	if err == nil {
		node.Hibernated = true
	}
	return node, err
}

func validateSpawn(treeNodes []proto.SessionTreeNode, req proto.SessionTreeSpawnRequest, now time.Time, dormant bool) (proto.SessionTreeNode, error) {

	pm := strings.TrimSpace(req.ParentMachineID)
	ps := strings.TrimSpace(req.ParentSessionID)
	if pm == "" || ps == "" {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: parent_machine_id and parent_session_id are required", ErrInvalidRef)
	}
	cm := strings.TrimSpace(req.MachineID)
	if cm == "" {
		cm = pm
	}
	cs := strings.TrimSpace(req.SessionID)
	if cs == "" || IsProjectSessionID(cs) && !dormant {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: child session_id is required", ErrInvalidRef)
	}
	kind := req.Kind
	if kind == "" {
		kind = proto.SessionTreeKindSession
	}
	if !kind.Valid() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %q", ErrInvalidKind, req.Kind)
	}

	byKey := make(map[NodeKey]proto.SessionTreeNode, len(treeNodes))
	var rootNode *proto.SessionTreeNode
	for i := range treeNodes {
		n := treeNodes[i]
		k := KeyOf(n)
		byKey[k] = n
		if n.Depth == 0 && n.ParentSessionID == "" {
			cp := n
			rootNode = &cp
		}
	}

	parent, ok := byKey[NodeKey{MachineID: pm, SessionID: ps}]
	if !ok {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", ErrParentNotFound, pm, ps)
	}
	if parent.State.Terminal() {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: parent %s/%s is %s", ErrParentTerminal, pm, ps, parent.State)
	}
	childKey := NodeKey{MachineID: cm, SessionID: cs}
	if _, exists := byKey[childKey]; exists {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: %s/%s", ErrDuplicateNode, cm, cs)
	}

	// 1. Policy monotonic attenuation: child capabilities must be <= parent capabilities.
	childPolicy, err := AttenuatePolicy(parent.Policy, req.Policy)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}

	// 2. Depth gate: child depth cannot exceed effective parent max_depth or hard ceiling.
	childDepth := parent.Depth + 1
	maxDepth := parent.Policy.MaxDepth
	if maxDepth <= 0 || maxDepth > HardMaxDepth {
		maxDepth = min(DefaultMaxDepth, HardMaxDepth)
	}
	if childDepth > maxDepth {
		return proto.SessionTreeNode{}, fmt.Errorf("%w: depth %d > max_depth %d", ErrMaxDepthExceeded, childDepth, maxDepth)
	}

	if !dormant {
		if err := checkActiveBudget(treeNodes, parent, rootNode); err != nil {
			return proto.SessionTreeNode{}, err
		}
	}

	// 4. Workspace isolation gate:
	//    - Read-only child: shared_ro only (inherits parent path when omitted).
	//    - Write-enabled child: MUST use isolated_worktree and MUST NOT auto_commit.
	wsReq := req.Workspace
	if wsReq.Path == "" && !childPolicy.AllowWrite {
		wsReq.Path = parent.Workspace.Path
	}
	if wsReq.BaseCWD == "" && childPolicy.AllowWrite {
		wsReq.BaseCWD = cmp.Or(parent.Workspace.BaseCWD, parent.Workspace.Path)
	}
	ws, err := normalizeWorkspace(wsReq, childPolicy.AllowWrite, false)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}
	dirs, err := NormalizeDirectories(req.Directories)
	if err != nil {
		return proto.SessionTreeNode{}, err
	}

	rootMachine := cmp.Or(parent.RootMachineID, parent.MachineID)
	rootSession := cmp.Or(parent.RootSessionID, parent.SessionID)
	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return proto.SessionTreeNode{
		MachineID:       cm,
		SessionID:       cs,
		ParentMachineID: pm,
		ParentSessionID: ps,
		RootMachineID:   rootMachine,
		RootSessionID:   rootSession,
		Depth:           childDepth,
		Kind:            kind,
		Title:           strings.TrimSpace(req.Title),
		Description:     strings.TrimSpace(req.Description),
		Repo:            strings.TrimSpace(req.Repo),
		Directories:     dirs,
		DefaultPool:     cmp.Or(strings.TrimSpace(req.DefaultPool), strings.TrimSpace(req.Pool)),
		Zone:            strings.TrimSpace(req.Zone),
		Instructions:    strings.TrimSpace(req.Instructions),
		TodoID:          strings.TrimSpace(req.TodoID),
		State:           proto.SessionTreeStateActive,
		ProfileArtifact: strings.TrimSpace(req.ProfileArtifact),
		Workspace:       ws,
		Policy:          childPolicy,
		CreatedAt:       ts,
		UpdatedAt:       ts,
	}, nil
}

// AttenuatePolicy computes the effective child policy and enforces monotonic attenuation:
// a child can tighten any limit or drop write/outbound capabilities, but can never widen them.
func AttenuatePolicy(parent proto.SessionTreePolicy, requested *proto.SessionTreePolicy) (proto.SessionTreePolicy, error) {
	if requested == nil {
		// Default child inherits depth/concurrency ceilings and starts read-only unless write is explicitly requested.
		out := parent
		out.AllowWrite = false
		out.AllowOutbound = false
		return out, nil
	}
	out := parent

	if requested.MaxDepth < 0 {
		return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_depth must be >= 0", ErrPolicyEscalation)
	}
	if requested.MaxDepth > 0 {
		if requested.MaxDepth > parent.MaxDepth || requested.MaxDepth > HardMaxDepth {
			return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_depth %d exceeds parent %d",
				ErrPolicyEscalation, requested.MaxDepth, parent.MaxDepth)
		}
		out.MaxDepth = requested.MaxDepth
	}

	if requested.MaxActiveChildren < 0 {
		return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_active_children must be >= 0", ErrPolicyEscalation)
	}
	if requested.MaxActiveChildren > 0 {
		if requested.MaxActiveChildren > parent.MaxActiveChildren || requested.MaxActiveChildren > HardMaxActiveChildren {
			return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_active_children %d exceeds parent %d",
				ErrPolicyEscalation, requested.MaxActiveChildren, parent.MaxActiveChildren)
		}
		out.MaxActiveChildren = requested.MaxActiveChildren
	}

	if requested.MaxTreeActive < 0 {
		return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_tree_active must be >= 0", ErrPolicyEscalation)
	}
	if requested.MaxTreeActive > 0 {
		if requested.MaxTreeActive > parent.MaxTreeActive || requested.MaxTreeActive > HardMaxTreeActive {
			return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_tree_active %d exceeds parent %d",
				ErrPolicyEscalation, requested.MaxTreeActive, parent.MaxTreeActive)
		}
		out.MaxTreeActive = requested.MaxTreeActive
	}

	if requested.AllowWrite && !parent.AllowWrite {
		return proto.SessionTreePolicy{}, fmt.Errorf("%w: read-only parent cannot grant allow_write", ErrPolicyEscalation)
	}
	out.AllowWrite = requested.AllowWrite

	if requested.AllowOutbound && !parent.AllowOutbound {
		return proto.SessionTreePolicy{}, fmt.Errorf("%w: parent without allow_outbound cannot grant it", ErrPolicyEscalation)
	}
	out.AllowOutbound = requested.AllowOutbound

	if art := strings.TrimSpace(requested.PolicyArtifact); art != "" {
		out.PolicyArtifact = art
	}
	return out, nil
}

func normalizeRootPolicy(in proto.SessionTreePolicy) (proto.SessionTreePolicy, error) {
	out := DefaultRootPolicy()
	if in.MaxDepth < 0 || in.MaxDepth > HardMaxDepth {
		return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_depth must be between 0 and %d", ErrPolicyEscalation, HardMaxDepth)
	}
	if in.MaxDepth > 0 {
		out.MaxDepth = in.MaxDepth
	}
	if in.MaxActiveChildren < 0 || in.MaxActiveChildren > HardMaxActiveChildren {
		return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_active_children must be between 0 and %d", ErrPolicyEscalation, HardMaxActiveChildren)
	}
	if in.MaxActiveChildren > 0 {
		out.MaxActiveChildren = in.MaxActiveChildren
	}
	if in.MaxTreeActive < 0 || in.MaxTreeActive > HardMaxTreeActive {
		return proto.SessionTreePolicy{}, fmt.Errorf("%w: max_tree_active must be between 0 and %d", ErrPolicyEscalation, HardMaxTreeActive)
	}
	if in.MaxTreeActive > 0 {
		out.MaxTreeActive = in.MaxTreeActive
	}
	out.AllowWrite = in.AllowWrite
	out.AllowOutbound = in.AllowOutbound
	out.PolicyArtifact = strings.TrimSpace(in.PolicyArtifact)
	return out, nil
}

// ApplyPolicyUpdate updates a managed root's policy and residency independently of its runtime fields.
// A nil policy changes residency alone, including when clearing an obsolete binding.
func ApplyPolicyUpdate(node proto.SessionTreeNode, policy *proto.SessionTreePolicy, resident bool) (proto.SessionTreeNode, error) {
	if policy != nil {
		if node.Depth != 0 || node.Observed || node.Kind != proto.SessionTreeKindSession ||
			node.Workspace.Mode != proto.WorkspaceModeSharedRO || node.HandoverPending || node.SuccessorRef != "" {
			return proto.SessionTreeNode{}, fmt.Errorf("%w: the bound session is not a managed shared read-only root", ErrInvalidState)
		}
		normalized, err := normalizeRootPolicy(*policy)
		if err != nil {
			return proto.SessionTreeNode{}, err
		}
		normalized.PolicyArtifact = node.Policy.PolicyArtifact
		node.Policy = normalized
	}
	node.Resident = resident
	return node, nil
}

func normalizeWorkspace(in proto.SessionWorkspaceBinding, allowWrite bool, isRoot bool) (proto.SessionWorkspaceBinding, error) {
	if in.AutoCommit {
		return proto.SessionWorkspaceBinding{}, ErrAutoCommitForbidden
	}
	ws := proto.SessionWorkspaceBinding{
		Mode:       in.Mode,
		Path:       strings.TrimSpace(in.Path),
		BaseCWD:    strings.TrimSpace(in.BaseCWD),
		Branch:     strings.TrimSpace(in.Branch),
		EngineKind: strings.TrimSpace(in.EngineKind),
		Dirty:      in.Dirty,
		AutoCommit: false,
	}
	if ws.Mode == "" {
		if allowWrite && !isRoot {
			ws.Mode = proto.WorkspaceModeIsolatedWorktree
		} else {
			ws.Mode = proto.WorkspaceModeSharedRO
		}
	}
	if !ws.Mode.Valid() {
		return proto.SessionWorkspaceBinding{}, fmt.Errorf("%w: unsupported workspace mode %q", ErrWorkspaceViolation, ws.Mode)
	}
	if !allowWrite && ws.Mode == proto.WorkspaceModeIsolatedWorktree {
		return SessionTreeWorkspaceError("read-only session must use shared_ro workspace, not isolated_worktree")
	}
	if allowWrite && !isRoot && ws.Mode != proto.WorkspaceModeIsolatedWorktree {
		return SessionTreeWorkspaceError("code-writing child session must use isolated_worktree")
	}
	return ws, nil
}

// SessionTreeWorkspaceError wraps a workspace policy violation.
func SessionTreeWorkspaceError(msg string) (proto.SessionWorkspaceBinding, error) {
	return proto.SessionWorkspaceBinding{}, fmt.Errorf("%w: %s", ErrWorkspaceViolation, msg)
}

// BuildSubtree constructs a recursive arbitrary-depth SessionTreeView rooted at targetKey
// with full bottom-up rollup aggregation across all descendants.
func BuildSubtree(nodes []proto.SessionTreeNode, targetKey NodeKey) (proto.SessionTreeView, error) {
	byKey := make(map[NodeKey]proto.SessionTreeNode, len(nodes))
	childrenByParent := make(map[NodeKey][]NodeKey, len(nodes))
	for i := range nodes {
		n := nodes[i]
		k := KeyOf(n)
		byKey[k] = n
		if n.ParentMachineID != "" && n.ParentSessionID != "" {
			pk := NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}
			childrenByParent[pk] = append(childrenByParent[pk], k)
		}
	}
	if _, ok := byKey[targetKey]; !ok {
		return proto.SessionTreeView{}, fmt.Errorf("%w: %s/%s", ErrNodeNotFound, targetKey.MachineID, targetKey.SessionID)
	}
	for pk := range childrenByParent {
		slices.SortFunc(childrenByParent[pk], func(a, b NodeKey) int {
			na, nb := byKey[a], byKey[b]
			if c := na.CreatedAt.Compare(nb.CreatedAt); c != 0 {
				return c
			}
			if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
				return c
			}
			return cmp.Compare(a.SessionID, b.SessionID)
		})
	}

	visited := make(map[NodeKey]bool, len(nodes))
	var build func(k NodeKey) proto.SessionTreeView
	build = func(k NodeKey) proto.SessionTreeView {
		visited[k] = true
		n := byKey[k]
		rollup := nodeRollup(n)
		kids := childrenByParent[k]
		var views []proto.SessionTreeView
		if len(kids) > 0 {
			views = make([]proto.SessionTreeView, 0, len(kids))
			for _, ck := range kids {
				if visited[ck] {
					continue // cycle defense
				}
				cv := build(ck)
				views = append(views, cv)
				rollup = mergeRollup(rollup, cv.Rollup)
			}
		}
		return proto.SessionTreeView{
			Node:     n,
			Rollup:   rollup,
			Children: views,
		}
	}
	return build(targetKey), nil
}

// CollectSubtreeKeys returns targetKey and all descendant keys in pre-order traversal.
func CollectSubtreeKeys(nodes []proto.SessionTreeNode, targetKey NodeKey) ([]NodeKey, error) {
	view, err := BuildSubtree(nodes, targetKey)
	if err != nil {
		return nil, err
	}
	var out []NodeKey
	var walk func(v proto.SessionTreeView)
	walk = func(v proto.SessionTreeView) {
		out = append(out, KeyOf(v.Node))
		for _, c := range v.Children {
			walk(c)
		}
	}
	walk(view)
	return out, nil
}

func nodeRollup(n proto.SessionTreeNode) proto.SessionTreeRollup {
	r := proto.SessionTreeRollup{
		Total:    1,
		MaxDepth: n.Depth,
	}
	switch n.State {
	case proto.SessionTreeStateActive:
		r.Active = 1
	case proto.SessionTreeStateWaiting:
		r.Waiting = 1
	case proto.SessionTreeStateRetrying:
		r.Retrying = 1
	case proto.SessionTreeStateInReview:
		r.InReview = 1
	case proto.SessionTreeStateNeedsYou:
		r.NeedsYou = 1
	case proto.SessionTreeStateCompleted:
		r.Completed = 1
	case proto.SessionTreeStateFailed, proto.SessionTreeStateError:
		r.Failed = 1
	case proto.SessionTreeStateCanceled:
		r.Canceled = 1
	}
	if n.Hibernated {
		r.Hibernated = 1
	}
	if n.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree {
		r.IsolatedWorktrees = 1
		if n.Workspace.Dirty {
			r.DirtyWorktrees = 1
		}
	}
	switch n.Kind {
	case proto.SessionTreeKindIssue:
		r.Issues = 1
	case proto.SessionTreeKindProject:
		r.Projects = 1
	}
	return r
}

func mergeRollup(a, b proto.SessionTreeRollup) proto.SessionTreeRollup {
	return proto.SessionTreeRollup{
		Total:             a.Total + b.Total,
		Active:            a.Active + b.Active,
		Waiting:           a.Waiting + b.Waiting,
		Retrying:          a.Retrying + b.Retrying,
		Hibernated:        a.Hibernated + b.Hibernated,
		InReview:          a.InReview + b.InReview,
		NeedsYou:          a.NeedsYou + b.NeedsYou,
		Completed:         a.Completed + b.Completed,
		Failed:            a.Failed + b.Failed,
		Canceled:          a.Canceled + b.Canceled,
		IsolatedWorktrees: a.IsolatedWorktrees + b.IsolatedWorktrees,
		DirtyWorktrees:    a.DirtyWorktrees + b.DirtyWorktrees,
		MaxDepth:          max(a.MaxDepth, b.MaxDepth),
		Issues:            a.Issues + b.Issues,
		Projects:          a.Projects + b.Projects,
	}
}

// ResolveEffectivePool returns requestedPool when non-empty, otherwise walks up from parentKey
// toward the root to inherit the nearest non-empty DefaultPool.
func ResolveEffectivePool(treeNodes []proto.SessionTreeNode, parentKey NodeKey, requestedPool string) string {
	if p := strings.TrimSpace(requestedPool); p != "" {
		return p
	}
	byKey := make(map[NodeKey]proto.SessionTreeNode, len(treeNodes))
	for _, n := range treeNodes {
		byKey[KeyOf(n)] = n
	}
	seen := make(map[NodeKey]bool, len(treeNodes))
	cur := parentKey
	for cur.MachineID != "" && cur.SessionID != "" && !seen[cur] {
		seen[cur] = true
		n, ok := byKey[cur]
		if !ok {
			break
		}
		if p := strings.TrimSpace(n.DefaultPool); p != "" {
			return p
		}
		cur = NodeKey{MachineID: strings.TrimSpace(n.ParentMachineID), SessionID: strings.TrimSpace(n.ParentSessionID)}
	}
	return ""
}

// CheckResumeBudget revalidates the launch budget for an existing hibernated child.
func CheckResumeBudget(treeNodes []proto.SessionTreeNode, node proto.SessionTreeNode) error {
	if node.Depth == 0 {
		return nil
	}
	var root *proto.SessionTreeNode
	var parent *proto.SessionTreeNode
	for i := range treeNodes {
		n := &treeNodes[i]
		if n.MachineID == node.RootMachineID && n.SessionID == node.RootSessionID {
			root = n
		}
		if n.MachineID == node.ParentMachineID && n.SessionID == node.ParentSessionID {
			parent = n
		}
	}
	if parent == nil || parent.State.Terminal() {
		return ErrParentTerminal
	}
	return checkActiveBudget(treeNodes, *parent, root)
}

func checkActiveBudget(treeNodes []proto.SessionTreeNode, parent proto.SessionTreeNode, rootNode *proto.SessionTreeNode) error {
	directActive := 0
	treeActive := 0
	for i := range treeNodes {
		n := treeNodes[i]
		if n.Observed || n.State.Terminal() || n.Hibernated && !n.Hibernating {
			continue
		}
		treeActive++
		if n.ParentMachineID == parent.MachineID && n.ParentSessionID == parent.SessionID {
			directActive++
		}
	}
	if parent.Policy.MaxActiveChildren > 0 && directActive >= parent.Policy.MaxActiveChildren {
		return fmt.Errorf("%w: active direct children %d >= limit %d",
			ErrConcurrencyExceeded, directActive, parent.Policy.MaxActiveChildren)
	}
	effectiveTreeLimit := parent.Policy.MaxTreeActive
	if rootNode != nil && rootNode.Policy.MaxTreeActive > 0 && (effectiveTreeLimit <= 0 || rootNode.Policy.MaxTreeActive < effectiveTreeLimit) {
		effectiveTreeLimit = rootNode.Policy.MaxTreeActive
	}
	if effectiveTreeLimit > 0 && treeActive >= effectiveTreeLimit {
		return fmt.Errorf("%w: active tree sessions %d >= limit %d",
			ErrConcurrencyExceeded, treeActive, effectiveTreeLimit)
	}

	return nil
}

// CheckRuntimeVersion rejects a runtime transition computed from an older row.
func CheckRuntimeVersion(node proto.SessionTreeNode, expected time.Time) error {
	if expected.IsZero() || !node.UpdatedAt.Equal(expected) {
		return fmt.Errorf("%w: session tree node changed", ErrInvalidState)
	}
	return nil
}

// CheckResume fences a new process against an unfinished stop or handover.
func CheckResume(node proto.SessionTreeNode, expected time.Time) error {
	if err := CheckRuntimeVersion(node, expected); err != nil {
		return err
	}
	if node.Observed || node.State.Terminal() || !node.Hibernated || node.Hibernating || node.HandoverPending {
		return ErrInvalidState
	}
	return nil
}

// CheckContinuation verifies the predecessor still belongs to the reserved handover.
func CheckContinuation(node proto.SessionTreeNode, expected time.Time) error {
	if err := CheckRuntimeVersion(node, expected); err != nil {
		return err
	}
	if node.State.Terminal() || node.SuccessorRef != "" || !node.Hibernated || !node.HandoverPending || node.Hibernating {
		return fmt.Errorf("%w: predecessor is unavailable for continuation", ErrInvalidState)
	}
	return nil
}

// ApplyRuntimePatch applies validated runtime lifecycle mutations to a persisted tree node.
func ApplyRuntimePatch(n proto.SessionTreeNode, patch proto.SessionTreeRuntimePatch, now time.Time) (proto.SessionTreeNode, error) {
	if patch.ExpectedParent != "" && patch.ExpectedParent != n.ParentEntityRef() {
		return proto.SessionTreeNode{}, ErrParentChanged
	}
	if patch.State != nil {
		if !patch.State.Valid() || n.State.Terminal() && n.State != *patch.State {
			return proto.SessionTreeNode{}, fmt.Errorf("%w: %q", ErrInvalidState, *patch.State)
		}
		n.State = *patch.State
	}
	if patch.Dirty != nil {
		n.Workspace.Dirty = *patch.Dirty
	}
	if patch.ArtifactSummary != nil {
		n.ArtifactSummary = strings.TrimSpace(*patch.ArtifactSummary)
	}
	if patch.Hibernated != nil {
		n.Hibernated = *patch.Hibernated
	}
	if patch.Hibernating != nil {
		n.Hibernating = *patch.Hibernating
	}
	if patch.HibernatedAt != nil {
		n.HibernatedAt = patch.HibernatedAt.UTC()
	}
	if patch.ResumeHandle != nil {
		n.ResumeHandle = strings.TrimSpace(*patch.ResumeHandle)
	}
	if patch.RuntimeMachine != nil {
		n.RuntimeMachine = *patch.RuntimeMachine
	}
	if patch.RetryCount != nil {
		n.RetryCount = max(0, *patch.RetryCount)
	}
	if patch.RetryAfter != nil {
		n.RetryAfter = patch.RetryAfter.UTC()
	}
	if patch.RetryAnchor != nil {
		n.RetryAnchor = strings.TrimSpace(*patch.RetryAnchor)
	}
	if patch.LastError != nil {
		n.LastError = strings.TrimSpace(*patch.LastError)
	}
	if patch.LastErrorKind != nil {
		n.LastErrorKind = strings.TrimSpace(*patch.LastErrorKind)
	}
	if patch.FinalFailureNotified != nil {
		n.FinalFailureNotified = *patch.FinalFailureNotified
	}
	if patch.HandoverArtifact != nil {
		n.HandoverArtifact = strings.TrimSpace(*patch.HandoverArtifact)
	}
	if patch.HandoverPending != nil {
		n.HandoverPending = *patch.HandoverPending
	}
	if patch.HandoverCount != nil {
		n.HandoverCount = max(0, *patch.HandoverCount)
	}
	if patch.PredecessorRef != nil {
		n.PredecessorRef = *patch.PredecessorRef
	}
	if patch.SuccessorRef != nil {
		n.SuccessorRef = *patch.SuccessorRef
	}
	ts := now.UTC()
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	n.UpdatedAt = ts
	return n, nil
}
