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

func deriveProjectLabel(n proto.SessionTreeNode, ls *proto.Session) string {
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
	case proto.SessionStatusNeedsYou, proto.SessionStatusError, proto.SessionStatusUnread:
		return proto.SessionBucketAttention
	case proto.SessionStatusWorking:
		return proto.SessionBucketRunning
	case proto.SessionStatusIdle:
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
	if st == "unread" || ls.AwaitsReply {
		return proto.SessionTreeStateNeedsYou
	}
	if st == "idle" || st == "waiting" {
		return proto.SessionTreeStateWaiting
	}
	if st == "done" || st == "completed" || st == "offline" {
		return proto.SessionTreeStateCompleted
	}
	return proto.SessionTreeStateWaiting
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
	title := strings.TrimSpace(ls.Title)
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
		isOffline = n.State == proto.SessionTreeStateCompleted || n.State == proto.SessionTreeStateCanceled
	}
	unread = ls != nil && !isOffline && raw == "unread"
	hasError = !isOffline && (n.State == proto.SessionTreeStateFailed ||
		(ls != nil && (raw == "error" || raw == "failed" || strings.TrimSpace(ls.TurnError) != "")))
	needsYou = n.State == proto.SessionTreeStateInReview ||
		(ls == nil && n.State == proto.SessionTreeStateNeedsYou) ||
		(ls != nil && !isOffline && (ls.PendingInteractions > 0 || raw == "needs_you" || raw == "waiting_approval" || ls.AwaitsReply))

	switch {
	case needsYou:
		return proto.SessionStatusNeedsYou, unread, true, hasError
	case hasError:
		return proto.SessionStatusError, unread, false, true
	case !isOffline && ((ls != nil && (raw == "working" || raw == "active")) || (ls == nil && n.State == proto.SessionTreeStateActive)):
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
	self := NodeKey{MachineID: ls.MachineID, SessionID: ls.SessionID}
	try := func(mid, sid string) (NodeKey, bool) {
		mid, sid = strings.TrimSpace(mid), strings.TrimSpace(sid)
		if mid == "" || sid == "" {
			return NodeKey{}, false
		}
		k := NodeKey{MachineID: mid, SessionID: sid}
		if k == self || !exists(k) {
			return NodeKey{}, false
		}
		return k, true
	}
	// Prefer direct herdr/side parent (ParentAgentID) before root-flattened FoldedUnder so
	// multi-level herdr dispatch trees (Lead -> Worker -> Reviewer) preserve true depth.
	if k, ok := try(ls.MachineID, ls.ParentAgentID()); ok {
		return k, true
	}
	if k, ok := try(cmp.Or(ls.ParentMachineID(), ls.MachineID), ls.ParentSessionID); ok {
		return k, true
	}
	if k, ok := try(ls.MachineID, ls.ParentThreadID); ok {
		return k, true
	}
	if k, ok := try(cmp.Or(ls.FoldedUnderMachineID(), ls.MachineID), ls.FoldedUnder()); ok {
		return k, true
	}
	return NodeKey{}, false
}

type mergedForest struct {
	byKey            map[NodeKey]proto.SessionTreeNode
	liveByKey        map[NodeKey]*proto.Session
	persistedKeys    map[NodeKey]bool
	childrenByParent map[NodeKey][]NodeKey
	rootKeys         []NodeKey
}

func assembleMergedForest(persisted []proto.SessionTreeNode, live []proto.Session) mergedForest {
	byKey := make(map[NodeKey]proto.SessionTreeNode, len(persisted)+len(live))
	persistedKeys := make(map[NodeKey]bool, len(persisted))
	for _, n := range persisted {
		k := KeyOf(n)
		byKey[k] = n
		persistedKeys[k] = true
	}
	liveByKey := make(map[NodeKey]*proto.Session, len(live))
	for i := range live {
		ls := live[i]
		if ls.IsDeleted() || ls.Assistant || strings.TrimSpace(ls.MachineID) == "" || strings.TrimSpace(ls.SessionID) == "" {
			continue
		}
		k := NodeKey{MachineID: strings.TrimSpace(ls.MachineID), SessionID: strings.TrimSpace(ls.SessionID)}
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
			if exists(pk) && pk != k {
				parentOf[k] = pk
			}
			continue
		}
		if ls, ok := liveByKey[k]; ok {
			if pk, found := directLiveParentKey(*ls, exists); found {
				parentOf[k] = pk
			}
		}
	}

	childrenByParent := make(map[NodeKey][]NodeKey)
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
		childrenByParent: childrenByParent,
		rootKeys:         rootKeys,
	}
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

func buildProjectedSubtree(mf mergedForest, target NodeKey) (proto.SessionTreeView, bool) {
	if _, ok := mf.byKey[target]; !ok {
		return proto.SessionTreeView{}, false
	}
	visited := make(map[NodeKey]bool, len(mf.byKey))

	var build func(k NodeKey) proto.SessionTreeView
	build = func(k NodeKey) proto.SessionTreeView {
		visited[k] = true
		n := mf.byKey[k]
		ls := mf.liveByKey[k]
		persisted := mf.persistedKeys[k]

		ownStatus, unread, needsYou, hasError := classifyOwnStatus(n, ls)
		sortRank := StatusRank(ownStatus)
		effStatus := ownStatus
		sortAt := bestSortTime(n, ls)

		rollup := nodeRollup(n)
		switch ownStatus {
		case proto.SessionStatusWorking:
			rollup.Working = 1
		case proto.SessionStatusUnread:
			rollup.Unread = 1
			rollup.Attention = 1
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

		rawKids := mf.childrenByParent[k]
		var kids []proto.SessionTreeView
		autoExpand := false
		if len(rawKids) > 0 {
			kids = make([]proto.SessionTreeView, 0, len(rawKids))
			for _, ck := range rawKids {
				if visited[ck] {
					continue
				}
				cv := build(ck)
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

		rawTitle := strings.TrimSpace(n.Title)
		if rawTitle == "" && ls != nil {
			rawTitle = strings.TrimSpace(ls.Title)
		}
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

		proj := &proto.SessionTreeProjection{
			OwnStatus:    ownStatus,
			Status:       effStatus,
			Bucket:       effBucket,
			SortRank:     sortRank,
			SortAt:       sortAt,
			AutoExpand:   autoExpand,
			Live:         isLive,
			Persisted:    persisted,
			Views:        views,
			Title:        title,
			Preview:      preview,
			Activity:     activity,
			WorkerName:   ExtractWorkerName(ls),
			ProjectLabel: deriveProjectLabel(n, ls),
			FullPath:     fullPath,
			Branch:       branch,
			Agent:        agentLabel,
			Model:        CompactModelName(rawModel),
			RawModel:     rawModel,
			ContextPct:   contextPct,
			Host:         hostName,
			Unread:       unread,
			NeedsYou:     needsYou,
			HasError:     hasError,
		}

		return proto.SessionTreeView{
			Node:       n,
			Rollup:     rollup,
			Projection: proj,
			Children:   kids,
		}
	}

	return build(target), true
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
		fields = append(fields, p.Title, p.WorkerName, p.Preview, p.Activity, p.ProjectLabel, p.FullPath, p.Branch, p.Agent, p.Model, p.RawModel)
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

// ProjectSubtree builds the server-projected SessionTreeView rooted at target from persisted + live sessions.
func ProjectSubtree(persisted []proto.SessionTreeNode, live []proto.Session, target NodeKey) (proto.SessionTreeView, error) {
	mf := assembleMergedForest(persisted, live)
	v, ok := buildProjectedSubtree(mf, target)
	if !ok {
		return proto.SessionTreeView{}, ErrNodeNotFound
	}
	return v, nil
}

// ProjectForest merges persisted trees and live sessions, computes authoritative classification,
// sorting, multi-level depth, rollups, auto-expand hints, and forest-wide counts.
func ProjectForest(persisted []proto.SessionTreeNode, live []proto.Session, opts proto.SessionTreeQuery) proto.SessionTreeListResponse {
	mf := assembleMergedForest(persisted, live)

	scope := strings.ToLower(strings.TrimSpace(opts.Scope))
	if scope == "" {
		scope = ScopeTrees
	}
	viewFilter := strings.ToLower(strings.TrimSpace(opts.View))
	machineFilter := strings.TrimSpace(opts.Machine)
	qLower := strings.ToLower(strings.TrimSpace(opts.Query))

	allRoots := make([]proto.SessionTreeView, 0, len(mf.rootKeys))
	for _, rk := range mf.rootKeys {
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

	filtered := make([]proto.SessionTreeView, 0, len(allRoots))
	for _, v := range allRoots {
		p := v.Projection
		if opts.HasDirectories && len(v.Node.Directories) == 0 {
			continue
		}
		switch scope {
		case ScopeTrees:
			if p == nil || !slices.Contains(p.Views, "trees") {
				continue
			}
		case ScopeLive:
			if p == nil || !p.Live {
				continue
			}
		case ScopeAll:
			// keep all roots
		}
		if viewFilter != "" && viewFilter != "all" {
			if p == nil || !slices.Contains(p.Views, viewFilter) {
				continue
			}
		}
		if qLower != "" && !matchesQuery(v, qLower) {
			continue
		}
		filtered = append(filtered, v)
	}

	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
	}

	return proto.SessionTreeListResponse{
		Trees:  filtered,
		Counts: counts,
	}
}
