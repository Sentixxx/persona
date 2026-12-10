package projects

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

const recentUnsortedActivity = 7 * 24 * time.Hour

type unsortedProjectEntry struct {
	row        assistantwire.ProjectAssignment
	parent     projectSortKey
	classified bool
	live       bool
}

func (c *Component) projectInventoryNodes(ctx context.Context, store ProjectStore) ([]proto.SessionTreeNode, error) {
	if st, ok := store.(interface {
		ProjectInventoryNodes(context.Context, [2]string, int) ([]proto.SessionTreeNode, error)
	}); ok {
		var nodes []proto.SessionTreeNode
		for after := ([2]string{}); ; {
			page, err := st.ProjectInventoryNodes(ctx, after, projectSortBatch)
			if err != nil {
				return nil, err
			}
			nodes = append(nodes, page...)
			if len(page) < projectSortBatch {
				return nodes, nil
			}
			last := page[len(page)-1]
			after = [2]string{last.MachineID, last.SessionID}
		}
	}
	return listGraphTreeNodes(ctx, c.host.Graph())
}

func (c *Component) unsortedProjects(ctx context.Context, kind string, cursor [2]string, limit int) ([]assistantwire.ProjectAssignment, error) {
	store := c.projectStore()
	main, err := store.ProjectTreeRoot(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := c.projectInventoryNodes(ctx, store)
	if err != nil {
		return nil, err
	}
	keys := make([]sessiontree.NodeKey, 0, len(nodes))
	for _, n := range nodes {
		keys = append(keys, sessiontree.KeyOf(n))
	}
	filings, err := c.sessionProjectFilings(ctx, store, keys, nil)
	if err != nil {
		return nil, err
	}
	canonMachine := func(m string) string {
		m = strings.TrimSpace(m)
		if m == "" {
			return ""
		}
		if resolved, _ := c.host.ResolvePhysicalMachine(m); resolved != "" {
			return resolved
		}
		return m
	}
	mainKey := unsortedSessionKey(canonMachine(main.MachineID), main.SessionID)
	entries := make(map[projectSortKey]*unsortedProjectEntry)
	live := make(map[projectSortKey]proto.Session)
	for _, row := range c.projectLiveSessions(nil, false) {
		live[unsortedSessionKey(canonMachine(row.MachineID), row.SessionID)] = row
	}
	for _, node := range nodes {
		nodeMachine := canonMachine(node.MachineID)
		key := unsortedSessionKey(nodeMachine, node.SessionID)
		parent := unsortedSessionKey(canonMachine(node.ParentMachineID), node.ParentSessionID)
		entry := &unsortedProjectEntry{parent: parent}
		if sessiontree.KeyOf(node) == main || key == mainKey || sessiontree.IsProjectSessionID(node.SessionID) {
			entry.classified = true
			entries[key] = entry
			continue
		}
		if node.ParentSessionID == "" || parent == mainKey || parent == key {
			entry.parent = projectSortKey{}
		}
		row := filings[sessiontree.KeyOf(node)]
		if row.State == "held_out" {
			entry.parent = projectSortKey{}
		}
		if row.State == "assigned" { // a held-out session stays in Unsorted: the user kept it there
			entry.classified = true
		}
		if row.SubjectID == "" {
			row = assistantwire.ProjectAssignment{SubjectKind: key.kind, SubjectID: assistantwire.ProjectSubjectID(key.id), State: "unassigned"}
		}
		activity := cmp.Or(node.ObservedActivityAt, node.CreatedAt)
		visible, found := live[key]
		if !found && node.ResumeHandle != "" {
			visible, found = live[unsortedSessionKey(canonMachine(sessiontree.RuntimeMachine(node)), node.ResumeHandle)]
		}
		if found {
			entry.live = !visible.Archived && !stoppedAgent(visible) && visible.Status != proto.StatusOffline
			if visible.UpdatedAt.After(activity) {
				activity = visible.UpdatedAt
			}
		}
		if node.State == proto.SessionTreeStateArchived && !entry.live {
			entry.classified = true
		}
		row.Title = cmp.Or(visible.Title, node.Title)
		row.NodeKey, row.UpdatedAt = string(node.EntityRef()), activity
		entry.row = row
		if prev := entries[key]; prev != nil {
			entry.classified = entry.classified || prev.classified
			entry.live = entry.live || prev.live
			if entry.parent == (projectSortKey{}) {
				entry.parent = prev.parent
			}
			if prev.row.UpdatedAt.After(entry.row.UpdatedAt) {
				entry.row.UpdatedAt = prev.row.UpdatedAt
			}
			if entry.row.Title == "" {
				entry.row.Title = prev.row.Title
			}
		}
		entries[key] = entry
	}
	// Resolve live runtime parent edges (ParentAgentID / ParentSessionID / ParentThreadID / FoldedUnder)
	// for sessions whose persisted tree node has no explicit parent edge.
	for key, entry := range entries {
		if key.kind != "session" || entry.parent != (projectSortKey{}) || entry.row.State == "held_out" {
			continue
		}
		visible, found := live[key]
		if !found {
			continue
		}
		for _, cand := range sessiontree.LiveParentCandidates(visible) {
			pk := unsortedSessionKey(canonMachine(cand.MachineID), cand.SessionID)
			if pk == key || pk == mainKey {
				continue
			}
			if entries[pk] != nil {
				entry.parent = pk
				break
			}
		}
	}
	if err := c.unsortedProjectItems(ctx, store, entries); err != nil {
		return nil, err
	}
	return unsortedProjectPage(entries, kind, cursor, limit, time.Now()), nil
}

func unsortedSessionKey(machine, session string) projectSortKey {
	return projectSortKey{"session", db.ProjectSessionKey(machine, session)}
}

func (c *Component) unsortedProjectItems(ctx context.Context, store ProjectStore, entries map[projectSortKey]*unsortedProjectEntry) error {
	for _, kind := range []string{"todo", "inbox_item"} {
		ids := c.memoryProjectSubjects(store, kind)
		list := store.ProjectSubjectIDs
		if st, ok := store.(interface {
			ProjectUnsortedSubjectIDs(context.Context, string, string, int) ([]string, error)
		}); ok {
			list = st.ProjectUnsortedSubjectIDs
		}
		for after := ""; ; {
			page, err := list(ctx, kind, after, projectSortBatch)
			if err != nil {
				return err
			}
			ids = append(ids, page...)
			if len(page) < projectSortBatch {
				break
			}
			after = page[len(page)-1]
		}

		for _, id := range ids {
			key := projectSortKey{kind, id}
			if entries[key] != nil || kind == "todo" && isAskTodo(id) {
				continue
			}
			subject, err := c.projectSubject(kind, id)
			if err != nil {
				return err
			}
			row, err := projectAssignmentOrEmpty(ctx, store, subject)
			if err != nil {
				return err
			}
			entry := &unsortedProjectEntry{classified: row.State == "assigned" || row.State == "held_out"}
			if row.SubjectID == "" {
				row = assistantwire.ProjectAssignment{SubjectKind: kind, SubjectID: assistantwire.ProjectSubjectID(id), State: "unassigned"}
			}
			if kind == "todo" {
				if todo, found, _ := c.host.TodoSummary(ctx, id, false); found {
					row.Title = todo.title
					if row.UpdatedAt.IsZero() {
						row.UpdatedAt = todo.updatedAt
					}
				}
			}
			if kind == "inbox_item" && !entry.classified {
				item, err := c.host.ProjectInboxItem(ctx, id)
				if err != nil {
					return err
				}
				if item != nil {
					row.Title = item.title
					if row.UpdatedAt.IsZero() {
						row.UpdatedAt = item.updatedAt
					}
				}
				if item != nil && item.parentKind != "" {
					switch item.parentKind {
					case "inbox":
						entry.parent = projectSortKey{"inbox_item", item.parentID}
					case "todo":
						entry.parent = projectSortKey{"todo", item.parentID}
					case "session":
						if machine, sid, ok := strings.Cut(item.parentID, "/"); ok {
							machine, _ = c.host.ResolvePhysicalMachine(machine)
							entry.parent = unsortedSessionKey(machine, sid)
						}
					}
				}
			}
			entry.row = row
			entries[key] = entry
		}
	}
	return nil
}

func unsortedProjectPage(entries map[projectSortKey]*unsortedProjectEntry, kind string, cursor [2]string, limit int, now time.Time) []assistantwire.ProjectAssignment {
	classifiedMemo := make(map[projectSortKey]bool, len(entries))
	inProgress := make(map[projectSortKey]bool)
	var isClassified func(projectSortKey) bool
	isClassified = func(k projectSortKey) bool {
		if v, ok := classifiedMemo[k]; ok {
			return v
		}
		entry := entries[k]
		if entry == nil {
			return false
		}
		if entry.classified {
			classifiedMemo[k] = true
			return true
		}
		if entry.parent == (projectSortKey{}) || entry.parent == k || inProgress[k] {
			classifiedMemo[k] = false
			return false
		}
		inProgress[k] = true
		res := isClassified(entry.parent)
		delete(inProgress, k)
		classifiedMemo[k] = res
		return res
	}

	children := make(map[projectSortKey][]projectSortKey)
	var roots []projectSortKey
	for key, entry := range entries {
		if isClassified(key) {
			continue
		}
		if entry.parent != (projectSortKey{}) && entry.parent != key && entries[entry.parent] != nil && !isClassified(entry.parent) {
			children[entry.parent] = append(children[entry.parent], key)
		} else if kind == "" || key.kind == kind {
			roots = append(roots, key)
		}
	}
	var tree func(projectSortKey) (assistantwire.ProjectAssignment, bool)
	tree = func(key projectSortKey) (assistantwire.ProjectAssignment, bool) {
		entry := entries[key]
		row, live := entry.row, entry.live
		for _, child := range children[key] {
			part, active := tree(child)
			row.Children = append(row.Children, part)
			live = live || active
			if part.UpdatedAt.After(row.UpdatedAt) {
				row.UpdatedAt = part.UpdatedAt
			}
		}
		slices.SortFunc(row.Children, compareUnsortedProjects)
		return row, live
	}
	rows := make([]assistantwire.ProjectAssignment, 0, len(roots))
	for _, root := range roots {
		row, live := tree(root)
		row.Older = root.kind == "session" && len(row.Children) == 0 && !live && row.UpdatedAt.Before(now.Add(-recentUnsortedActivity))
		rows = append(rows, row)
	}
	slices.SortFunc(rows, compareUnsortedProjects)
	if cursor[0] != "" {
		if i := slices.IndexFunc(rows, func(row assistantwire.ProjectAssignment) bool {
			return row.SubjectKind == cursor[0] && string(row.SubjectID) == cursor[1]
		}); i >= 0 {
			rows = rows[i+1:]
		}
	}
	return rows[:min(len(rows), limit)]
}

func compareUnsortedProjects(a, b assistantwire.ProjectAssignment) int {
	if a.Older != b.Older {
		if a.Older {
			return 1
		}
		return -1
	}
	if a.SubjectKind == "session" && b.SubjectKind == "session" {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
	}
	return cmp.Or(cmp.Compare(a.SubjectKind, b.SubjectKind), cmp.Compare(a.SubjectID, b.SubjectID))
}
