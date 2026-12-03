package assistant

import (
	"cmp"
	"context"
	"maps"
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

func (s *Service) projectInventoryNodes(ctx context.Context, store projectStore) ([]proto.SessionTreeNode, error) {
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
	if tree, ok := s.sessionTreeStore().(*sessionTreeBook); ok {
		tree.mu.Lock()
		defer tree.mu.Unlock()
		return slices.Collect(maps.Values(tree.nodes)), nil
	}
	return s.sessionTreeStore().SessionTreeListAll(ctx, 2000)
}

func (s *Service) unsortedProjects(ctx context.Context, kind string, cursor [2]string, limit int) ([]assistantwire.ProjectAssignment, error) {
	store := s.projectStore()
	main, err := store.ProjectTreeRoot(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := s.projectInventoryNodes(ctx, store)
	if err != nil {
		return nil, err
	}
	keys := make([]sessiontree.NodeKey, 0, len(nodes))
	for _, n := range nodes {
		keys = append(keys, sessiontree.KeyOf(n))
	}
	filings, err := s.sessionProjectFilings(ctx, store, keys)
	if err != nil {
		return nil, err
	}
	entries := make(map[projectSortKey]*unsortedProjectEntry)
	live := make(map[projectSortKey]proto.Session)
	for _, row := range s.projectLiveSessions(nil, false) {
		machine, _ := s.resolvePhysicalMachine(row.MachineID)
		live[unsortedSessionKey(machine, row.SessionID)] = row
	}
	for _, node := range nodes {
		key := unsortedSessionKey(node.MachineID, node.SessionID)
		parent := unsortedSessionKey(node.ParentMachineID, node.ParentSessionID)
		entry := &unsortedProjectEntry{parent: parent}
		if sessiontree.KeyOf(node) == main || sessiontree.IsProjectSessionID(node.SessionID) {
			entry.classified = true
			entries[key] = entry
			continue
		}
		if node.ParentSessionID == "" || parent == unsortedSessionKey(main.MachineID, main.SessionID) {
			entry.parent = projectSortKey{}
		}
		row := filings[sessiontree.KeyOf(node)]
		if row.State == "held_out" {
			entry.parent = projectSortKey{}
		}
		if row.SubjectID == "" {
			row = assistantwire.ProjectAssignment{SubjectKind: key.kind, SubjectID: assistantwire.ProjectSubjectID(key.id), State: "unassigned"}
		}
		activity := cmp.Or(node.ObservedActivityAt, node.CreatedAt)
		visible, found := live[key]
		if !found && node.ResumeHandle != "" {
			visible, found = live[unsortedSessionKey(sessiontree.RuntimeMachine(node), node.ResumeHandle)]
		}
		if found {
			entry.live = !visible.Archived && !stoppedAgent(visible) && visible.Status != proto.StatusOffline
			if visible.UpdatedAt.After(activity) {
				activity = visible.UpdatedAt
			}
		}
		row.Title = cmp.Or(visible.Title, node.Title)
		row.NodeKey, row.UpdatedAt = string(node.EntityRef()), activity
		entry.row = row
		entries[key] = entry
	}
	if err := s.unsortedProjectItems(ctx, store, entries); err != nil {
		return nil, err
	}
	return unsortedProjectPage(entries, kind, cursor, limit, time.Now()), nil
}

func unsortedSessionKey(machine, session string) projectSortKey {
	return projectSortKey{"session", db.ProjectSessionKey(machine, session)}
}

func (s *Service) unsortedProjectItems(ctx context.Context, store projectStore, entries map[projectSortKey]*unsortedProjectEntry) error {
	for _, kind := range []string{"todo", "inbox_item"} {
		ids := s.memoryProjectSubjects(store, kind)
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
			subject, err := s.projectSubject(kind, id)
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
				if todo, found := s.todoNow(id); found {
					row.Title = todo.Title
					if row.UpdatedAt.IsZero() {
						row.UpdatedAt = todo.UpdatedAt
					}
				}
			}
			if kind == "inbox_item" && !entry.classified {
				item, err := s.projectInboxItem(ctx, id)
				if err != nil {
					return err
				}
				if item != nil {
					row.Title = item.Title
					if row.UpdatedAt.IsZero() {
						row.UpdatedAt = item.UpdatedAt
					}
				}
				if item != nil && item.Parent != nil {
					switch item.Parent.Kind {
					case ParentInbox:
						entry.parent = projectSortKey{"inbox_item", item.Parent.ID}
					case ParentTodo:
						entry.parent = projectSortKey{"todo", item.Parent.ID}
					case ParentSession:
						if machine, sid, ok := strings.Cut(item.Parent.ID, "/"); ok {
							machine, _ = s.resolvePhysicalMachine(machine)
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
	children := make(map[projectSortKey][]projectSortKey)
	var roots []projectSortKey
	for key, entry := range entries {
		if entry.classified {
			continue
		}
		if entries[entry.parent] != nil {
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
