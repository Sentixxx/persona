package sessiontree

import (
	"cmp"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ProjectionScope selects which root trees ProjectForest returns.
const (
	ScopeTrees = "trees" // persisted tree roots + live multi-node trees (default, backward compatible)
	ScopeLive  = "live"  // all live (non-history) root trees, for sidebar & mobile live views
	ScopeAll   = "all"   // all persisted and live roots including offline history
	// ScopeDormant lists the roots scope=live leaves out as dormant, most recently active first, for the
	// sidebar's on-demand history section.
	ScopeDormant = "dormant"
)

var (
	reMarkdownLink = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	reMarkdownFmt  = regexp.MustCompile("[`*_~#>]+")
	reWhitespace   = regexp.MustCompile(`\s+`)
	reModelPrefix  = regexp.MustCompile(`(?i)^(group/auto-|auto/|codex/|anthropic/|openai/|google/)`)
	reDateSuffix   = regexp.MustCompile(`-\d{8}$`)
)

// CleanSingleLine strips common Markdown formatting and collapses whitespace into a single readable line.
func CleanSingleLine(raw string, maxRunes int) string {
	if raw == "" {
		return ""
	}
	s := reMarkdownLink.ReplaceAllString(raw, "$1")
	s = reMarkdownFmt.ReplaceAllString(s, "")
	s = reWhitespace.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimRight(string(runes[:maxRunes-1]), " ") + "…"
}

// CompactModelName strips common routing/vendor prefixes and trailing date tags for compact UI display.
func CompactModelName(model string) string {
	s := strings.TrimSpace(model)
	if s == "" {
		return ""
	}
	s = reModelPrefix.ReplaceAllString(s, "")
	s = reDateSuffix.ReplaceAllString(s, "")
	return s
}

// ExtractWorkerName returns a meaningful herdr/subagent worker role name, omitting generic CLI defaults.
func ExtractWorkerName(ls *proto.Session) string {
	if ls == nil {
		return ""
	}
	raw := strings.TrimSpace(ls.AgentName)
	if raw == "" {
		return ""
	}
	switch strings.ToLower(raw) {
	case ".codex", "codex", "codex cli", "claude", "claude code", "agy":
		return ""
	default:
		return raw
	}
}

func derivePlaceLabel(n proto.SessionTreeNode, ls *proto.Session) string {
	if ls != nil {
		if sp := strings.TrimSpace(ls.SpaceName); sp != "" {
			return sp
		}
	}
	if repo := strings.TrimSpace(n.Repo); repo != "" {
		parts := strings.Split(strings.TrimRight(repo, "/"), "/")
		if last := parts[len(parts)-1]; last != "" {
			return last
		}
		return repo
	}
	var p string
	if ls != nil {
		p = cmp.Or(strings.TrimSpace(ls.RepoRoot), strings.TrimSpace(ls.WorkspaceCwd), strings.TrimSpace(ls.Cwd))
	}
	if p == "" {
		p = strings.TrimSpace(n.Workspace.Path)
	}
	if p == "" {
		return ""
	}
	rawSegs := strings.Split(strings.TrimRight(p, "/"), "/")
	segs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if seg != "" {
			segs = append(segs, seg)
		}
	}
	if len(segs) == 0 {
		return ""
	}
	if (len(segs) <= 2 && (segs[0] == "home" || segs[0] == "Users")) ||
		(len(segs) <= 3 && segs[0] == "data00" && segs[1] == "home") {
		return "~"
	}
	return segs[len(segs)-1]
}

// StatusRank maps the closed SessionProjectionStatus enum to its authoritative sort rank (lower sorts first).
func StatusRank(st proto.SessionProjectionStatus) int {
	switch st {
	case proto.SessionStatusNeedsYou:
		return 0
	case proto.SessionStatusError:
		return 1
	case proto.SessionStatusWorking:
		return 2
	case proto.SessionStatusUnread:
		return 3
	case proto.SessionStatusIdle:
		return 4
	default:
		return 5
	}
}

// BucketForStatus maps the closed SessionProjectionStatus enum to its UI section bucket.
func BucketForStatus(st proto.SessionProjectionStatus) proto.SessionViewBucket {
	switch st {
	case proto.SessionStatusNeedsYou, proto.SessionStatusError:
		return proto.SessionBucketAttention
	case proto.SessionStatusWorking:
		return proto.SessionBucketRunning
	case proto.SessionStatusUnread, proto.SessionStatusIdle:
		return proto.SessionBucketIdle
	default:
		return proto.SessionBucketHistory
	}
}

func liveSessionToTreeState(ls proto.Session) proto.SessionTreeState {
	st := strings.ToLower(strings.TrimSpace(cmp.Or(ls.State, ls.Status)))
	if ls.PendingInteractions > 0 || st == "needs_you" || st == "waiting_approval" {
		return proto.SessionTreeStateNeedsYou
	}
	if st == "error" || st == "failed" || strings.TrimSpace(ls.TurnError) != "" {
		return proto.SessionTreeStateFailed
	}
	if st == "working" || st == "active" {
		return proto.SessionTreeStateActive
	}
	if ls.AwaitsReply {
		return proto.SessionTreeStateNeedsYou
	}
	if st == "unread" || st == "idle" || st == "waiting" {
		return proto.SessionTreeStateWaiting
	}
	if st == "done" || st == "completed" || st == "offline" {
		return proto.SessionTreeStateCompleted
	}
	return proto.SessionTreeStateWaiting
}

func liveSessionTitle(ls *proto.Session) string {
	if ls == nil {
		return ""
	}
	if tab := ls.DisplayTabName(false); tab != "" {
		return tab
	}
	title := strings.TrimSpace(ls.Title)
	if proto.IsShellPromptTitle(title) {
		return ""
	}
	return title
}

func projectNodeTitle(n proto.SessionTreeNode, ls *proto.Session) string {
	nodeTitle := strings.TrimSpace(n.Title)
	if n.Kind == proto.SessionTreeKindProject {
		return cmp.Or(nodeTitle, liveSessionTitle(ls))
	}
	liveTitle := liveSessionTitle(ls)
	if n.Observed {
		if liveTitle != "" {
			return liveTitle
		}
		if proto.IsShellPromptTitle(nodeTitle) {
			return ""
		}
		return nodeTitle
	}
	if ls != nil && ls.TitleManual && liveTitle != "" {
		return liveTitle
	}
	if nodeTitle != "" && !proto.IsShellPromptTitle(nodeTitle) {
		return nodeTitle
	}
	return liveTitle
}

func liveSessionToTreeNode(ls proto.Session) proto.SessionTreeNode {
	path := cmp.Or(strings.TrimSpace(ls.WorkspaceCwd), strings.TrimSpace(ls.Cwd))
	wsMode := proto.WorkspaceModeSharedRO
	if ls.Worktree != "" && ls.RepoRoot != "" && ls.Worktree != ls.RepoRoot {
		wsMode = proto.WorkspaceModeIsolatedWorktree
	}
	ts := ls.UpdatedAt
	if ts.IsZero() {
		ts = ls.StateSince
	}
	title := liveSessionTitle(&ls)
	if title == "" {
		title = cmp.Or(strings.TrimSpace(ls.AgentName), path, ls.SessionID)
	}
	return proto.SessionTreeNode{
		MachineID:     ls.MachineID,
		SessionID:     ls.SessionID,
		RootMachineID: ls.MachineID,
		RootSessionID: ls.SessionID,
		Depth:         0,
		Kind:          proto.SessionTreeKindSession,
		Title:         title,
		State:         liveSessionToTreeState(ls),
		Workspace: proto.SessionWorkspaceBinding{
			Mode:   wsMode,
			Path:   path,
			Branch: strings.TrimSpace(ls.Branch),
		},
		Policy:    DefaultRootPolicy(),
		CreatedAt: ts,
		UpdatedAt: ts,
	}
}

func classifyOwnStatus(n proto.SessionTreeNode, ls *proto.Session) (status proto.SessionProjectionStatus, unread, needsYou, hasError bool) {
	raw := ""
	if ls != nil {
		raw = strings.ToLower(strings.TrimSpace(cmp.Or(ls.State, ls.Status)))
	}
	isOffline := false
	if ls != nil {
		isOffline = raw == "offline" || raw == "done" || raw == "completed"
	} else {
		isOffline = n.Observed || n.State == proto.SessionTreeStateCompleted || n.State == proto.SessionTreeStateCanceled || n.State == proto.SessionTreeStateArchived
	}
	unread = ls != nil && !isOffline && raw == "unread"
	hasError = !isOffline && (n.State == proto.SessionTreeStateFailed || n.State == proto.SessionTreeStateError ||
		(ls != nil && (raw == "error" || raw == "failed" || strings.TrimSpace(ls.TurnError) != "")))
	needsYou = n.State == proto.SessionTreeStateInReview ||
		(ls == nil && n.State == proto.SessionTreeStateNeedsYou) ||
		(ls != nil && !isOffline && (ls.PendingInteractions > 0 || raw == "needs_you" || raw == "waiting_approval" || ls.AwaitsReply))

	switch {
	case needsYou:
		return proto.SessionStatusNeedsYou, unread, true, hasError
	case hasError:
		return proto.SessionStatusError, unread, false, true
	case n.Hibernated && ls == nil && !n.State.Terminal():
		return proto.SessionStatusIdle, false, false, false
	case !isOffline && ((ls != nil && (raw == "working" || raw == "active")) || (ls == nil && (n.State == proto.SessionTreeStateActive || n.State == proto.SessionTreeStateRetrying))):
		return proto.SessionStatusWorking, false, false, false
	case unread:
		return proto.SessionStatusUnread, true, false, false
	case !isOffline && ((ls != nil && (raw == "idle" || raw == "waiting")) || (ls == nil && n.State == proto.SessionTreeStateWaiting)):
		return proto.SessionStatusIdle, false, false, false
	default:
		return proto.SessionStatusOffline, false, false, hasError
	}
}

func bestSortTime(n proto.SessionTreeNode, ls *proto.Session) time.Time {
	best := n.UpdatedAt
	if best.IsZero() {
		best = n.CreatedAt
	}
	if ls != nil {
		for _, ts := range []time.Time{ls.UpdatedAt, ls.StateSince} {
			if ts.After(best) {
				best = ts
			}
		}
		if ls.ActivityAt != nil && ls.ActivityAt.After(best) {
			best = *ls.ActivityAt
		}
	}
	return best
}

func directLiveParentKey(ls proto.Session, exists func(NodeKey) bool) (NodeKey, bool) {
	for _, key := range LiveParentCandidates(ls) {
		if exists(key) {
			return key, true
		}
	}
	return NodeKey{}, false
}

// LiveParentCandidates returns the possible immediate parents in projection order.
func LiveParentCandidates(ls proto.Session) []NodeKey {
	self := NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}
	var keys []NodeKey
	add := func(mid, sid string) {
		mid, sid = strings.TrimSpace(mid), strings.TrimSpace(sid)
		k := NodeKey{MachineID: mid, SessionID: sid}
		if mid != "" && sid != "" && k != self {
			keys = append(keys, k)
		}
	}
	// Prefer direct herdr/side parent (ParentAgentID) before root-flattened FoldedUnder so
	// multi-level herdr dispatch trees (Lead -> Worker -> Reviewer) preserve true depth.
	add(ls.MachineID, ls.ParentAgentID())
	add(cmp.Or(ls.ParentMachineID(), ls.MachineID), ls.ParentSessionID)
	add(cmp.Or(ls.ParentMachineID(), ls.MachineID), ls.AskingParentSessionID())
	add(ls.MachineID, ls.ParentThreadID)
	add(cmp.Or(ls.FoldedUnderMachineID(), ls.MachineID), ls.FoldedUnder())
	return keys
}

type mergedForest struct {
	memberships      map[NodeKey]proto.SessionTreeProject
	byKey            map[NodeKey]proto.SessionTreeNode
	liveByKey        map[NodeKey]*proto.Session
	persistedKeys    map[NodeKey]bool
	projectHandles   map[NodeKey]NodeKey
	archivedKeys     map[NodeKey]bool
	parentOf         map[NodeKey]NodeKey
	childrenByParent map[NodeKey][]NodeKey
	rootKeys         []NodeKey
}

func assembleMergedForest(persisted []proto.SessionTreeNode, live []proto.Session) mergedForest {
	byKey := make(map[NodeKey]proto.SessionTreeNode, len(persisted)+len(live))
	persistedKeys := make(map[NodeKey]bool, len(persisted))
	projectHandles := make(map[NodeKey]NodeKey)
	for _, n := range persisted {
		k := KeyOf(n)
		byKey[k] = n
		persistedKeys[k] = true
		if IsProjectSessionID(n.SessionID) && n.ResumeHandle != "" && n.ResumeHandle != n.SessionID {
			projectHandles[NodeKey{MachineID: k.MachineID, SessionID: n.ResumeHandle}] = k
		}
	}
	liveByKey := make(map[NodeKey]*proto.Session, len(live))
	archivedKeys := make(map[NodeKey]bool)
	for i := range live {
		ls := live[i]
		if ls.IsDeleted() || ls.Assistant || strings.TrimSpace(ls.MachineID) == "" || strings.TrimSpace(ls.SessionID) == "" {
			continue
		}
		k := NodeKey{MachineID: strings.TrimSpace(ls.MachineID), SessionID: strings.TrimSpace(ls.SessionID)}
		if project, found := projectHandles[k]; found {
			k = project
		}
		if ls.Archived {
			archivedKeys[k] = true
			continue
		}
		ls.MachineID, ls.SessionID = k.MachineID, k.SessionID
		if prev, ok := liveByKey[k]; !ok || (prev.LastText == "" && ls.LastText != "") || (prev.Model == "" && ls.Model != "") {
			cp := ls
			liveByKey[k] = &cp
		}
		if _, ok := byKey[k]; !ok {
			byKey[k] = liveSessionToTreeNode(ls)
		}
	}

	exists := func(k NodeKey) bool {
		_, ok := byKey[k]
		return ok
	}

	parentOf := make(map[NodeKey]NodeKey, len(byKey))
	for k, n := range byKey {
		if n.ParentMachineID != "" && n.ParentSessionID != "" {
			pk := NodeKey{MachineID: n.ParentMachineID, SessionID: n.ParentSessionID}
			if project, found := projectHandles[pk]; found {
				pk = project
			}
			if exists(pk) && pk != k {
				parentOf[k] = pk
			}
			continue
		}
		if ls, ok := liveByKey[k]; ok {
			if pk, found := directLiveParentKey(*ls, func(parent NodeKey) bool {
				return exists(parent) || projectHandles[parent].SessionID != ""
			}); found {
				if project, found := projectHandles[pk]; found {
					pk = project
				}
				parentOf[k] = pk
			}
		}
	}

	childrenByParent := make(map[NodeKey][]NodeKey)
	validParentOf := make(map[NodeKey]NodeKey, len(parentOf))
	rootKeys := make([]NodeKey, 0)
	for k, n := range byKey {
		seen := map[NodeKey]bool{k: true}
		cur := k
		depth := 0
		validParent := false
		if pk, ok := parentOf[k]; ok {
			step := pk
			cyclic := false
			for {
				if seen[step] {
					cyclic = true
					break
				}
				seen[step] = true
				depth++
				cur = step
				next, hasNext := parentOf[step]
				if !hasNext {
					break
				}
				step = next
			}
			if !cyclic {
				validParent = true
				validParentOf[k] = pk
				n.ParentMachineID = pk.MachineID
				n.ParentSessionID = pk.SessionID
				n.RootMachineID = cur.MachineID
				n.RootSessionID = cur.SessionID
				n.Depth = depth
				childrenByParent[pk] = append(childrenByParent[pk], k)
			}
		}
		if !validParent {
			n.ParentMachineID = ""
			n.ParentSessionID = ""
			n.RootMachineID = k.MachineID
			n.RootSessionID = k.SessionID
			n.Depth = 0
			rootKeys = append(rootKeys, k)
		}
		byKey[k] = n
	}

	return mergedForest{
		byKey:            byKey,
		liveByKey:        liveByKey,
		persistedKeys:    persistedKeys,
		projectHandles:   projectHandles,
		archivedKeys:     archivedKeys,
		parentOf:         validParentOf,
		childrenByParent: childrenByParent,
		rootKeys:         rootKeys,
	}
}

// EffectiveTreeState reconciles a node's persisted SessionTreeState with its live runtime
// session state (and hibernation status) so Kanban columns and badges never stay stuck in "active".
func EffectiveTreeState(n proto.SessionTreeNode, ls *proto.Session) proto.SessionTreeState {
	if n.Kind == proto.SessionTreeKindProject {
		return n.State
	}
	if n.State == proto.SessionTreeStateArchived {
		if ls != nil && liveSessionToTreeState(*ls) == proto.SessionTreeStateActive {
			return proto.SessionTreeStateActive
		}
		return proto.SessionTreeStateArchived
	}
	if n.Observed {
		if ls == nil {
			if n.State.Terminal() {
				return n.State
			}
			return proto.SessionTreeStateCompleted
		}
		liveState := liveSessionToTreeState(*ls)
		if n.State.Terminal() {
			if liveState == proto.SessionTreeStateActive {
				return proto.SessionTreeStateActive
			}
			return n.State
		}
		if n.State == proto.SessionTreeStateInReview && liveState == proto.SessionTreeStateWaiting {
			return proto.SessionTreeStateInReview
		}
		return liveState
	}
	if n.State.Terminal() {
		if ls != nil && liveSessionToTreeState(*ls) == proto.SessionTreeStateActive {
			return proto.SessionTreeStateActive
		}
		return n.State
	}
	if n.State == proto.SessionTreeStateRetrying {
		return proto.SessionTreeStateRetrying
	}
	if ls != nil {
		liveState := liveSessionToTreeState(*ls)
		switch liveState {
		case proto.SessionTreeStateActive:
			return proto.SessionTreeStateActive
		case proto.SessionTreeStateNeedsYou:
			return proto.SessionTreeStateNeedsYou
		case proto.SessionTreeStateFailed:
			return proto.SessionTreeStateFailed
		case proto.SessionTreeStateCompleted:
			if n.State == proto.SessionTreeStateInReview || n.Workspace.Dirty {
				return proto.SessionTreeStateInReview
			}
			return proto.SessionTreeStateCompleted
		case proto.SessionTreeStateWaiting:
			if n.State == proto.SessionTreeStateInReview {
				if n.Workspace.Dirty || n.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree {
					return proto.SessionTreeStateInReview
				}
				return proto.SessionTreeStateWaiting
			}
			if n.State == proto.SessionTreeStateActive || n.State == proto.SessionTreeStateNeedsYou {
				if n.Workspace.Dirty {
					return proto.SessionTreeStateInReview
				}
				return proto.SessionTreeStateWaiting
			}
			return n.State
		}
	}
	if n.Hibernated && n.State == proto.SessionTreeStateActive {
		if n.Workspace.Dirty {
			return proto.SessionTreeStateInReview
		}
		return proto.SessionTreeStateWaiting
	}
	return n.State
}

// KanbanColumnForState maps a SessionTreeState onto its closed Multica-style Kanban board column.
func KanbanColumnForState(st proto.SessionTreeState) proto.SessionKanbanColumn {
	switch st {
	case proto.SessionTreeStateActive, proto.SessionTreeStateRetrying:
		return proto.SessionKanbanActive
	case proto.SessionTreeStateWaiting:
		return proto.SessionKanbanWaiting
	case proto.SessionTreeStateInReview, proto.SessionTreeStateNeedsYou:
		return proto.SessionKanbanInReview
	case proto.SessionTreeStateCompleted, proto.SessionTreeStateFailed, proto.SessionTreeStateError, proto.SessionTreeStateCanceled:
		return proto.SessionKanbanDone
	case proto.SessionTreeStateArchived:
		return proto.SessionKanbanArchived
	default:
		return proto.SessionKanbanActive
	}
}

func normSlashPath(p string) string {
	return strings.TrimRight(strings.TrimSpace(p), "/")
}

func pathMatchesDir(target, dirPath string) bool {
	if target == "" || dirPath == "" {
		return false
	}
	return target == dirPath || strings.HasPrefix(target, dirPath+"/")
}

// ClassifyWorkLocation classifies where a Session runs relative to its inherited directory group.
func ClassifyWorkLocation(n proto.SessionTreeNode, dirs []proto.SessionDirectory) *proto.SessionWorkLocation {
	actual := normSlashPath(n.Workspace.Path)
	base := normSlashPath(n.Workspace.BaseCWD)
	effective := cmp.Or(actual, base)
	if effective == "" {
		return &proto.SessionWorkLocation{Kind: proto.SessionWorkLocationNone}
	}
	for _, d := range dirs {
		if strings.TrimSpace(d.MachineID) != n.MachineID {
			continue
		}
		dp := normSlashPath(d.Path)
		if pathMatchesDir(actual, dp) || pathMatchesDir(base, dp) {
			kind := proto.SessionWorkLocationSecondary
			if d.Role == proto.SessionDirPrimary {
				kind = proto.SessionWorkLocationPrimary
			}
			return &proto.SessionWorkLocation{
				Kind:          kind,
				Label:         strings.TrimSpace(d.Label),
				Path:          effective,
				DirectoryPath: dp,
			}
		}
	}
	return &proto.SessionWorkLocation{
		Kind: proto.SessionWorkLocationCustom,
		Path: effective,
	}
}

func ancestorChain(mf mergedForest, target NodeKey) []proto.SessionTreeNode {
	var rev []proto.SessionTreeNode
	seen := make(map[NodeKey]bool)
	cur := target
	for {
		if seen[cur] {
			break
		}
		seen[cur] = true
		n, ok := mf.byKey[cur]
		if !ok {
			break
		}
		rev = append(rev, n)
		pk, hasParent := mf.parentOf[cur]
		if !hasParent {
			break
		}
		cur = pk
	}
	slices.Reverse(rev)
	return rev
}

type inheritedDirCtx struct {
	dirs  []proto.SessionDirectory
	owner proto.EntityRef
	pool  string
}

func inheritedContextBefore(mf mergedForest, target NodeKey) inheritedDirCtx {
	chain := ancestorChain(mf, target)
	var ctx inheritedDirCtx
	// Walk root -> parent (excluding target itself; build() applies target's own overrides).
	for i := 0; i+1 < len(chain); i++ {
		a := chain[i]
		if p := strings.TrimSpace(a.DefaultPool); p != "" {
			ctx.pool = p
		}
		if len(a.Directories) > 0 {
			ctx.dirs = a.Directories
			ctx.owner = a.EntityRef()
		}
	}
	return ctx
}

func compareProjectedViews(a, b proto.SessionTreeView) int {
	ar, br := 5, 5
	var at, bt time.Time
	var atitle, btitle string
	if a.Projection != nil {
		ar, at, atitle = a.Projection.SortRank, a.Projection.SortAt, a.Projection.Title
	}
	if b.Projection != nil {
		br, bt, btitle = b.Projection.SortRank, b.Projection.SortAt, b.Projection.Title
	}
	if c := cmp.Compare(ar, br); c != 0 {
		return c
	}
	if !at.Equal(bt) {
		if at.After(bt) {
			return -1
		}
		return 1
	}
	if c := cmp.Compare(atitle, btitle); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Node.MachineID, b.Node.MachineID); c != 0 {
		return c
	}
	return cmp.Compare(a.Node.SessionID, b.Node.SessionID)
}

// DormantGrace is how long an ended or hibernated session stays in the default (live) lists after its last
// activity. A session that just finished its turn must not vanish from the sidebar or an issue the moment it
// ends; only once it has been quiet for this long does it fold into the on-demand dormant section.
const DormantGrace = 24 * time.Hour

// projectionNow is the clock the projection uses for the dormant grace window; tests replace it.
var projectionNow = time.Now

// isActiveProjectedStatus reports the own statuses that always keep a node visible: work in progress, a question
// for the user, an unread reply or an error.
func isActiveProjectedStatus(st proto.SessionProjectionStatus) bool {
	switch st {
	case proto.SessionStatusWorking, proto.SessionStatusNeedsYou, proto.SessionStatusError, proto.SessionStatusUnread:
		return true
	}
	return false
}

// IsInactiveNode reports whether a projected session or issue node has ended or is hibernated (offline,
// completed, canceled, archived or hibernated without active live work), however recently. Inactive nodes are
// never counted as active work; whether they are still shown depends on IsDormantNodeAt.
// Project folder nodes are containers and are never inactive.
func IsInactiveNode(n proto.SessionTreeNode, proj *proto.SessionTreeProjection) bool {
	if n.Kind == proto.SessionTreeKindProject || IsProjectSessionID(n.SessionID) {
		return false
	}
	if proj != nil {
		if isActiveProjectedStatus(proj.OwnStatus) {
			return false
		}
		if proj.OwnStatus == proto.SessionStatusOffline || proj.Hibernated {
			return true
		}
	}
	switch n.State {
	case proto.SessionTreeStateCompleted, proto.SessionTreeStateCanceled, proto.SessionTreeStateArchived:
		return true
	}
	return n.Hibernated
}

// LastActivityAt is the most recent activity known for a projected node: the projection's sort time (which
// already folds in live activity and descendants), the node's own update time and its observed activity.
func LastActivityAt(n proto.SessionTreeNode, proj *proto.SessionTreeProjection) time.Time {
	last := n.UpdatedAt
	if n.ObservedActivityAt.After(last) {
		last = n.ObservedActivityAt
	}
	if proj != nil && proj.SortAt.After(last) {
		last = proj.SortAt
	}
	if last.IsZero() {
		last = n.CreatedAt
	}
	return last
}

// IsDormantNodeAt reports whether a projected node is dormant at now: inactive, and either archived explicitly
// or without activity for DormantGrace. A recently ended session is inactive but not dormant, so it stays in
// the default lists (without counting as active) until the grace window passes.
func IsDormantNodeAt(n proto.SessionTreeNode, proj *proto.SessionTreeProjection, now time.Time) bool {
	if !IsInactiveNode(n, proj) {
		return false
	}
	if n.State == proto.SessionTreeStateArchived || (proj != nil && proj.Archived) {
		return true
	}
	last := LastActivityAt(n, proj)
	return last.IsZero() || now.Sub(last) >= DormantGrace
}

// IsDormantNode is IsDormantNodeAt with the current time.
func IsDormantNode(n proto.SessionTreeNode, proj *proto.SessionTreeProjection) bool {
	return IsDormantNodeAt(n, proj, projectionNow())
}

func ownProjectedRollup(n proto.SessionTreeNode, ownStatus proto.SessionProjectionStatus) proto.SessionTreeRollup {
	rollup := nodeRollup(n)
	switch ownStatus {
	case proto.SessionStatusWorking:
		rollup.Working = 1
	case proto.SessionStatusUnread:
		rollup.Unread = 1
	case proto.SessionStatusError:
		rollup.Error = 1
		rollup.Attention = 1
	case proto.SessionStatusNeedsYou:
		rollup.Attention = 1
	case proto.SessionStatusIdle:
		rollup.Idle = 1
	case proto.SessionStatusOffline:
		rollup.Offline = 1
	}
	return rollup
}

func countSubtreeNodes(v proto.SessionTreeView) int {
	total := 1
	for _, ch := range v.Children {
		total += countSubtreeNodes(ch)
	}
	return total
}

// pruneDormantSubtree removes entirely dormant subtrees from v.Children, records the count of
// dormant descendants on v.Projection.DormantChildren, and recomputes v.Rollup from kept nodes only.
// The boolean return reports whether v itself stays visible (self or any descendant is not dormant at now).
func pruneDormantSubtree(v proto.SessionTreeView, now time.Time) (proto.SessionTreeView, bool) {
	kept := make([]proto.SessionTreeView, 0, len(v.Children))
	dormantDescendants := 0
	for _, ch := range v.Children {
		prunedChild, keepChild := pruneDormantSubtree(ch, now)
		if keepChild {
			kept = append(kept, prunedChild)
			if prunedChild.Projection != nil {
				dormantDescendants += prunedChild.Projection.DormantChildren
			}
		} else {
			dormantDescendants += countSubtreeNodes(ch)
		}
	}
	out := v
	if len(kept) > 0 {
		out.Children = kept
	} else {
		out.Children = nil
	}
	if out.Projection != nil {
		projCopy := *out.Projection
		projCopy.DormantChildren = dormantDescendants
		out.Projection = &projCopy
		rollup := ownProjectedRollup(out.Node, projCopy.OwnStatus)
		for _, ch := range kept {
			rollup = mergeProjectedRollup(rollup, ch.Rollup)
		}
		out.Rollup = rollup
	}
	keepSelf := !IsDormantNodeAt(out.Node, out.Projection, now) || len(kept) > 0
	return out, keepSelf
}

// rootHiddenAsDormant reports whether scope=live leaves the root tree v out as dormant at now.
func rootHiddenAsDormant(v proto.SessionTreeView, now time.Time) bool {
	p := v.Projection
	if p == nil {
		return false
	}
	if !p.Live {
		return IsDormantNodeAt(v.Node, p, now)
	}
	_, keep := pruneDormantSubtree(v, now)
	return !keep
}

// compareByLastActivity orders views most recently active first, falling back to the projection order.
func compareByLastActivity(a, b proto.SessionTreeView) int {
	at, bt := LastActivityAt(a.Node, a.Projection), LastActivityAt(b.Node, b.Projection)
	if !at.Equal(bt) {
		if at.After(bt) {
			return -1
		}
		return 1
	}
	return compareProjectedViews(a, b)
}

func buildProjectedSubtree(mf mergedForest, target NodeKey) (proto.SessionTreeView, bool) {
	if _, ok := mf.byKey[target]; !ok {
		return proto.SessionTreeView{}, false
	}
	// Sized on demand: a subtree is usually a few nodes, and presizing to the whole forest per root made every
	// projection O(roots x forest) in allocations.
	visited := make(map[NodeKey]bool)

	var build func(k NodeKey, inh inheritedDirCtx) proto.SessionTreeView
	build = func(k NodeKey, inh inheritedDirCtx) proto.SessionTreeView {
		visited[k] = true
		n := mf.byKey[k]
		ls := mf.liveByKey[k]
		persisted := mf.persistedKeys[k]
		n.State = EffectiveTreeState(n, ls)

		curCtx := inh
		if p := strings.TrimSpace(n.DefaultPool); p != "" {
			curCtx.pool = p
		}
		if len(n.Directories) > 0 {
			curCtx.dirs = n.Directories
			curCtx.owner = n.EntityRef()
		}

		var ownStatus proto.SessionProjectionStatus
		var unread, needsYou, hasError bool
		if mf.archivedKeys[k] {
			ownStatus = proto.SessionStatusOffline
		} else {
			ownStatus, unread, needsYou, hasError = classifyOwnStatus(n, ls)
		}
		sortRank := StatusRank(ownStatus)
		effStatus := ownStatus
		sortAt := bestSortTime(n, ls)

		rollup := ownProjectedRollup(n, ownStatus)

		rawKids := mf.childrenByParent[k]
		var kids []proto.SessionTreeView
		autoExpand := false
		if len(rawKids) > 0 {
			kids = make([]proto.SessionTreeView, 0, len(rawKids))
			for _, ck := range rawKids {
				if visited[ck] {
					continue
				}
				cv := build(ck, curCtx)
				kids = append(kids, cv)
				rollup = mergeProjectedRollup(rollup, cv.Rollup)
				if cv.Projection != nil {
					if cv.Projection.SortRank < sortRank {
						sortRank = cv.Projection.SortRank
						effStatus = cv.Projection.Status
					}
					if cv.Projection.SortAt.After(sortAt) {
						sortAt = cv.Projection.SortAt
					}
					if cv.Projection.Bucket == proto.SessionBucketAttention || cv.Projection.Bucket == proto.SessionBucketRunning {
						autoExpand = true
					}
				}
			}
			slices.SortFunc(kids, compareProjectedViews)
		}

		effBucket := BucketForStatus(effStatus)
		isLive := effBucket != proto.SessionBucketHistory

		rawTitle := projectNodeTitle(n, ls)
		title := CleanSingleLine(cmp.Or(rawTitle, n.SessionID), 110)

		activity := ""
		if ownStatus == proto.SessionStatusWorking && ls != nil {
			activity = CleanSingleLine(ls.Activity, 60)
		}

		previewRaw := ""
		if hasError && ls != nil && strings.TrimSpace(ls.TurnError) != "" {
			previewRaw = ls.TurnError
		} else if ls != nil && strings.TrimSpace(ls.Asks) != "" {
			previewRaw = ls.Asks
		} else if ls != nil && strings.TrimSpace(ls.LastText) != "" {
			previewRaw = ls.LastText
		} else if strings.TrimSpace(n.ArtifactSummary) != "" {
			previewRaw = n.ArtifactSummary
		} else if strings.TrimSpace(n.Description) != "" {
			previewRaw = n.Description
		}
		preview := CleanSingleLine(previewRaw, 150)

		fullPath := strings.TrimSpace(n.Workspace.Path)
		branch := strings.TrimSpace(n.Workspace.Branch)
		agentLabel := ""
		rawModel := ""
		hostName := ""
		var contextPct *int
		if ls != nil {
			if p := cmp.Or(strings.TrimSpace(ls.WorkspaceCwd), strings.TrimSpace(ls.Cwd)); p != "" {
				fullPath = p
			}
			if b := strings.TrimSpace(ls.Branch); b != "" {
				branch = b
			}
			agentLabel = cmp.Or(strings.TrimSpace(ls.AgentLabel), strings.TrimSpace(ls.Agent))
			reqModel := ""
			if ls.RequestedModel != nil {
				reqModel = strings.TrimSpace(*ls.RequestedModel)
			}
			rawModel = cmp.Or(strings.TrimSpace(ls.Model), reqModel)
			hostName = strings.TrimSpace(ls.Host)
			if ls.ContextTokens > 0 && ls.ContextWindow > 0 {
				pct := min(100, int(math.Round(float64(ls.ContextTokens)*100/float64(ls.ContextWindow))))
				contextPct = &pct
			}
		}

		views := make([]string, 0, 4)
		if isLive {
			views = append(views, "active")
		}
		if effBucket == proto.SessionBucketAttention {
			views = append(views, "attention")
		}
		if persisted || len(n.Directories) > 0 || len(kids) > 0 {
			views = append(views, "trees")
		}
		views = append(views, "all")

		var workLoc *proto.SessionWorkLocation
		if len(curCtx.dirs) > 0 {
			workLoc = ClassifyWorkLocation(n, curCtx.dirs)
		}

		proj := &proto.SessionTreeProjection{
			OwnStatus:      ownStatus,
			Status:         effStatus,
			Bucket:         effBucket,
			KanbanColumn:   KanbanColumnForState(n.State),
			SortRank:       sortRank,
			SortAt:         sortAt,
			AutoExpand:     autoExpand,
			Live:           isLive,
			Persisted:      persisted,
			Views:          views,
			Title:          title,
			Preview:        preview,
			Activity:       activity,
			WorkerName:     ExtractWorkerName(ls),
			ProjectID:      mf.memberships[k].ID,
			ProjectName:    mf.memberships[k].Name,
			ProjectPath:    mf.memberships[k].Path,
			ProjectNodeKey: mf.memberships[k].NodeKey,
			PlaceLabel:     derivePlaceLabel(n, ls),
			FullPath:       fullPath,
			Branch:         branch,
			Agent:          agentLabel,
			Model:          CompactModelName(rawModel),
			RawModel:       rawModel,
			ContextPct:     contextPct,
			Host:           hostName,
			Unread:         unread,
			NeedsYou:       needsYou,
			HasError:       hasError,
			Hibernated:     n.Hibernated,
			Retrying:       n.State == proto.SessionTreeStateRetrying,
			// An archived live session was put away explicitly: it is dormant at once, with no grace window.
			Archived:             mf.archivedKeys[k],
			EffectiveDirectories: curCtx.dirs,
			EffectiveDefaultPool: curCtx.pool,
			DirectoryOwner:       curCtx.owner,
			WorkLocation:         workLoc,
		}

		return proto.SessionTreeView{
			Node:       n,
			Rollup:     rollup,
			Projection: proj,
			Children:   kids,
		}
	}

	return build(target, inheritedContextBefore(mf, target)), true
}

func mergeProjectedRollup(a, b proto.SessionTreeRollup) proto.SessionTreeRollup {
	out := mergeRollup(a, b)
	out.Working = a.Working + b.Working
	out.Unread = a.Unread + b.Unread
	out.Error = a.Error + b.Error
	out.Idle = a.Idle + b.Idle
	out.Offline = a.Offline + b.Offline
	out.Attention = a.Attention + b.Attention
	return out
}

func matchesQuery(v proto.SessionTreeView, qLower string) bool {
	if qLower == "" {
		return true
	}
	var fields []string
	fields = append(fields, v.Node.MachineID, v.Node.SessionID, v.Node.Title, v.Node.DefaultPool, v.Node.Repo)
	if p := v.Projection; p != nil {
		fields = append(fields, p.Title, p.WorkerName, p.Preview, p.Activity, p.ProjectName, p.PlaceLabel, p.FullPath, p.Branch, p.Agent, p.Model, p.RawModel)
	}
	for _, f := range fields {
		if f != "" && strings.Contains(strings.ToLower(f), qLower) {
			return true
		}
	}
	for _, ch := range v.Children {
		if matchesQuery(ch, qLower) {
			return true
		}
	}
	return false
}

// ProjectSubtree builds the server-projected SessionTreeView rooted at target from persisted + live sessions,
// including the full root-to-target ancestor breadcrumb chain in view.Ancestors.
func ProjectSubtree(persisted []proto.SessionTreeNode, live []proto.Session, target NodeKey, memberships ...map[NodeKey]proto.SessionTreeProject) (proto.SessionTreeView, error) {
	return ProjectSubtreeWithOptions(persisted, live, target, true, memberships...)
}

// ProjectSubtreeWithOptions builds the server-projected SessionTreeView rooted at target.
// When includeDormant is false, entirely dormant child subtrees are pruned while keeping
// the target root node itself and recording the hidden count in projection.dormant_children.
func ProjectSubtreeWithOptions(persisted []proto.SessionTreeNode, live []proto.Session, target NodeKey, includeDormant bool, memberships ...map[NodeKey]proto.SessionTreeProject) (proto.SessionTreeView, error) {
	mf := assembleMergedForest(persisted, live)
	if key, ok := mf.projectHandles[target]; ok {
		target = key
	}
	if len(memberships) > 0 {
		mf.memberships = memberships[0]
	}
	v, ok := buildProjectedSubtree(mf, target)
	if !ok {
		return proto.SessionTreeView{}, ErrNodeNotFound
	}
	if !includeDormant {
		v, _ = pruneDormantSubtree(v, projectionNow())
	}
	v.Ancestors = ancestorChain(mf, target)
	return v, nil
}

// ProjectTodoMatches returns all SessionTree nodes bound to todoID together with their root,
// ancestor breadcrumb chain, and server-computed projection.
func ProjectTodoMatches(persisted []proto.SessionTreeNode, live []proto.Session, todoID string, memberships ...map[NodeKey]proto.SessionTreeProject) proto.SessionTreeTodoResponse {
	return ProjectTodoMatchesWithOptions(persisted, live, todoID, true, memberships...)
}

// ProjectTodoMatchesWithOptions returns SessionTree nodes bound to todoID.
// ActiveCount and DormantCount always reflect the full set of bound nodes. ActiveCount counts only nodes with
// active work; a recently ended node (inactive, inside DormantGrace) is in neither count but stays in Nodes and
// Matches. When includeDormant is false, dormant nodes are omitted so initial loads stay compact.
func ProjectTodoMatchesWithOptions(persisted []proto.SessionTreeNode, live []proto.Session, todoID string, includeDormant bool, memberships ...map[NodeKey]proto.SessionTreeProject) proto.SessionTreeTodoResponse {
	tid := strings.TrimSpace(todoID)
	mf := assembleMergedForest(persisted, live)
	if len(memberships) > 0 {
		mf.memberships = memberships[0]
	}
	nodes := make([]proto.SessionTreeNode, 0)
	matches := make([]proto.SessionTreeTodoMatch, 0)
	if tid == "" {
		return proto.SessionTreeTodoResponse{Nodes: nodes, Matches: matches}
	}
	var keys []NodeKey
	for k, n := range mf.byKey {
		if strings.TrimSpace(n.TodoID) == tid {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b NodeKey) int {
		na, nb := mf.byKey[a], mf.byKey[b]
		if c := cmp.Compare(na.Depth, nb.Depth); c != 0 {
			return c
		}
		if c := cmp.Compare(na.MachineID, nb.MachineID); c != 0 {
			return c
		}
		return cmp.Compare(na.SessionID, nb.SessionID)
	})
	activeCount := 0
	dormantCount := 0
	now := projectionNow()
	for _, k := range keys {
		v, ok := buildProjectedSubtree(mf, k)
		if !ok {
			continue
		}
		switch {
		case IsDormantNodeAt(v.Node, v.Projection, now):
			dormantCount++
			if !includeDormant {
				continue
			}
		case !IsInactiveNode(v.Node, v.Projection):
			activeCount++
		}
		anc := ancestorChain(mf, k)
		root := v.Node
		if len(anc) > 0 {
			root = anc[0]
		}
		nodes = append(nodes, v.Node)
		matches = append(matches, proto.SessionTreeTodoMatch{
			Node:       v.Node,
			Root:       root,
			Ancestors:  anc,
			Projection: v.Projection,
		})
	}
	return proto.SessionTreeTodoResponse{
		Nodes:        nodes,
		Matches:      matches,
		ActiveCount:  activeCount,
		DormantCount: dormantCount,
	}
}

// ProjectForest merges persisted trees and live sessions, computes authoritative classification,
// sorting, multi-level depth, rollups, auto-expand hints, and forest-wide counts.
func ProjectForest(persisted []proto.SessionTreeNode, live []proto.Session, opts proto.SessionTreeQuery, memberships ...map[NodeKey]proto.SessionTreeProject) proto.SessionTreeListResponse {
	return ProjectForestWithHiddenRoot(persisted, live, opts, NodeKey{}, memberships...)
}

// ProjectForestWithHiddenRoot lists the hidden root's children alongside the
// other roots while preserving the parent edges and depth of its subtree.
func ProjectForestWithHiddenRoot(persisted []proto.SessionTreeNode, live []proto.Session, opts proto.SessionTreeQuery, hiddenRoot NodeKey, memberships ...map[NodeKey]proto.SessionTreeProject) proto.SessionTreeListResponse {
	mf := assembleMergedForest(persisted, live)
	if len(memberships) > 0 {
		mf.memberships = memberships[0]
	}
	rootKeys := mf.rootKeys
	if hiddenRoot.SessionID != "" {
		rootKeys = slices.DeleteFunc(rootKeys, func(key NodeKey) bool { return key == hiddenRoot })
		rootKeys = append(rootKeys, mf.childrenByParent[hiddenRoot]...)
	}

	scope := strings.ToLower(strings.TrimSpace(opts.Scope))
	if scope == "" {
		scope = ScopeTrees
	}
	viewFilter := strings.ToLower(strings.TrimSpace(opts.View))
	machineFilter := strings.TrimSpace(opts.Machine)
	qLower := strings.ToLower(strings.TrimSpace(opts.Query))

	allRoots := make([]proto.SessionTreeView, 0, len(rootKeys))
	for _, rk := range rootKeys {
		v, ok := buildProjectedSubtree(mf, rk)
		if !ok {
			continue
		}
		if machineFilter != "" && machineFilter != "all" && v.Node.MachineID != machineFilter {
			continue
		}
		allRoots = append(allRoots, v)
	}
	slices.SortFunc(allRoots, compareProjectedViews)

	// Compute forest-wide counts in machine scope before applying scope/view/query/limit.
	var counts proto.SessionTreeListCounts
	for _, v := range allRoots {
		counts.Total++
		p := v.Projection
		if p == nil {
			continue
		}
		if p.Live {
			counts.Active++
		} else {
			counts.History++
		}
		if p.Bucket == proto.SessionBucketRunning {
			counts.Running++
		}
		if p.Bucket == proto.SessionBucketAttention {
			counts.Attention++
		}
		if p.Status == proto.SessionStatusNeedsYou {
			counts.NeedsYou++
		}
		if p.Status == proto.SessionStatusUnread {
			counts.Unread++
		}
		if slices.Contains(p.Views, "trees") {
			counts.Trees++
		}
	}

	includeDormant := scope != ScopeLive
	if opts.IncludeDormant != nil {
		includeDormant = *opts.IncludeDormant
	}
	now := projectionNow()

	filtered := make([]proto.SessionTreeView, 0, len(allRoots))
	dormantRoots := 0
	for _, v := range allRoots {
		p := v.Projection
		if opts.HasDirectories && len(v.Node.Directories) == 0 {
			continue
		}
		if viewFilter != "" && viewFilter != "all" {
			if p == nil || !slices.Contains(p.Views, viewFilter) {
				continue
			}
		}
		if qLower != "" && !matchesQuery(v, qLower) {
			continue
		}
		switch scope {
		case ScopeTrees:
			if p == nil || !slices.Contains(p.Views, "trees") {
				continue
			}
		case ScopeLive:
			if p == nil {
				continue
			}
			// A history root stays in the live list while it ended recently, so a session that just finished
			// does not vanish; once it is dormant it moves to scope=dormant and is only counted here.
			if !p.Live && IsDormantNodeAt(v.Node, p, now) {
				dormantRoots++
				continue
			}
			if !includeDormant {
				pruned, keep := pruneDormantSubtree(v, now)
				if !keep {
					dormantRoots++
					continue
				}
				v = pruned
			}
			filtered = append(filtered, v)
			continue
		case ScopeDormant:
			if !rootHiddenAsDormant(v, now) {
				continue
			}
		case ScopeAll:
			// keep all roots
		}
		if !includeDormant {
			pruned, keep := pruneDormantSubtree(v, now)
			if !keep {
				continue
			}
			v = pruned
		}
		filtered = append(filtered, v)
	}
	if scope == ScopeDormant {
		slices.SortStableFunc(filtered, compareByLastActivity)
	}

	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
	}

	return proto.SessionTreeListResponse{
		Trees:        filtered,
		Counts:       counts,
		DormantRoots: dormantRoots,
	}
}

// ProjectParentKeys uses the same immediate parent edges as the session tree projection.
func ProjectParentKeys(persisted []proto.SessionTreeNode, live []proto.Session) map[NodeKey]NodeKey {
	return assembleMergedForest(persisted, live).parentOf
}
