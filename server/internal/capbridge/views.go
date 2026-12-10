package capbridge

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// A block contains ordered SDUI primitives. The payload of each primitive is keyed by its type.
type blockView struct {
	Key        string      `json:"key"`
	Title      string      `json:"title"`
	Status     string      `json:"status"`
	Primitives []primitive `json:"primitives"`
}

type primitive map[string]any

type actionView struct {
	Type    string        `json:"type"`
	Label   string        `json:"label"`
	Path    string        `json:"path"`
	Payload any           `json:"payload,omitempty"`
	Inputs  []actionInput `json:"inputs,omitempty"`
}

type actionInput struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Type   string `json:"type"`
	Source string `json:"source,omitempty"`
}

type stat struct {
	Label string `json:"label"`
	Value any    `json:"value"`
}

func newBlock(lang i18n.Lang, key, title string) blockView {
	return blockView{Key: key, Title: label(lang, title), Status: "ready", Primitives: []primitive{}}
}

func (v *blockView) add(typ string, props primitive) {
	props["type"] = typ
	v.Primitives = append(v.Primitives, props)
}

func (v *blockView) message(lang i18n.Lang, key string) {
	v.add("row", primitive{"title": label(lang, key)})
}

func (v *blockView) unavailable(lang i18n.Lang, key string) {
	v.Status = "unavailable"
	v.message(lang, key)
}

func post(lang i18n.Lang, key, path string, payload any, inputs ...actionInput) actionView {
	return actionView{Type: "post", Label: label(lang, key), Path: api + "/actions/" + path, Payload: payload, Inputs: inputs}
}

func treeSheet(lang i18n.Lang, n proto.SessionTreeNode) actionView {
	return actionView{Type: "open_sheet", Label: label(lang, "details"), Path: api + "/ui/tree-node/" + url.PathEscape(string(n.EntityRef()))}
}

func (b *bridge) poolsStrip(w http.ResponseWriter, r *http.Request) {
	lang := i18n.From(r.Context())
	view := newBlock(lang, "pools-strip", "pools")
	catalog, err := b.backend.Pools(r.Context())
	if err != nil {
		writeBlockError(w, lang, view, "pools_unavailable", err)
		return
	}
	available, ready, capped, used, capacity, unlimited := 0, 0, 0, 0, 0, 0
	for _, pool := range catalog.Pools {
		if poolHealth(pool) == "ready" {
			ready++
		}
		if pool.AvailableSlots < 0 {
			unlimited++
		} else {
			available += pool.AvailableSlots
			capped++
			used += pool.ActiveTasks
			capacity += pool.MaxConcurrentTasks
		}
	}
	view.add("statGrid", primitive{"stats": []stat{
		{label(lang, "ready_pools"), ready}, {label(lang, "slots_available"), available}, {label(lang, "unlimited_pools"), unlimited},
	}})
	if capped > 0 && capacity > 0 {
		view.add("progress", primitive{"title": label(lang, "capped_usage"), "value": min(used, capacity), "max": capacity})
	}
	if len(catalog.Pools) == 0 {
		view.message(lang, "no_pools")
	}
	view.add("row", primitive{"title": label(lang, "manage_pools"), "action": actionView{
		Type: "open_route", Label: label(lang, "manage_pools"), Path: "/w/exec_pools",
	}})
	apierr.WriteJSON(w, view)
}

func poolHealth(pool proto.ExecutionPoolView) string {
	if pool.Kind != proto.ExecutionPoolAPI && len(pool.ReadyMachines) == 0 {
		return "no_ready_computers"
	}
	if pool.AvailableSlots == 0 && pool.MaxConcurrentTasks > 0 {
		return "at_capacity"
	}
	return "ready"
}

func (b *bridge) poolsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	lang := i18n.From(ctx)
	view := newBlock(lang, "pools-page", "pools")
	var catalog proto.ExecutionPoolCatalogView
	var slots []Slot
	var poolErr, slotErr error
	var reads sync.WaitGroup
	reads.Go(func() { catalog, poolErr = b.backend.Pools(ctx) })
	reads.Go(func() { slots, slotErr = b.backend.Slots(ctx) })
	reads.Wait()
	if poolErr != nil {
		writeBlockError(w, lang, view, "pools_unavailable", poolErr)
		return
	}
	for _, pool := range catalog.Pools {
		health := poolHealth(pool)
		var available any = pool.AvailableSlots
		if pool.AvailableSlots < 0 {
			available = label(lang, "unlimited")
		}
		view.add("card", primitive{
			"id": pool.ID, "title": cmp.Or(pool.Name, string(pool.ID)), "description": pool.Description,
			"status": health, "status_label": label(lang, health),
			"primitives": []primitive{{"type": "statGrid", "stats": []stat{
				{label(lang, "active_tasks"), pool.ActiveTasks}, {label(lang, "slots_available"), available},
				{label(lang, "ready_computers"), len(pool.ReadyMachines)},
			}}},
		})
	}
	// The retry picker uses the same node-pool choices as this page.
	view.add("options", primitive{"key": "node_pools", "options": poolChoices(lang, catalog.Pools, proto.ExecutionPoolNode)})
	switch {
	case slotErr != nil:
		view.Status = "partial"
		view.message(lang, "slots_unavailable")
	case len(slots) == 0:
		view.message(lang, "no_slots")
	default:
		for _, slot := range slots {
			title := cmp.Or(slot.title, slot.id)
			view.add("picker", primitive{
				"key": slot.id, "title": title, "value": slot.pool, "options": poolChoices(lang, catalog.Pools, slot.kind),
				"action":    post(lang, "choose_pool", "pools/slot", map[string]string{"slot_id": slot.id}),
				"value_key": "pool_id",
			})
			view.add("toggle", primitive{
				"key": slot.id, "title": title, "value": slot.enabled, "disabled": slot.pool == "",
				"action":    post(lang, "use_pool", "pools/toggle", map[string]string{"slot_id": slot.id}),
				"value_key": "enabled",
			})
		}
	}
	if len(catalog.Pools) == 0 {
		view.message(lang, "no_pools")
	}
	apierr.WriteJSON(w, view)
}

func poolChoices(lang i18n.Lang, pools []proto.ExecutionPoolView, kind proto.ExecutionPoolKind) []map[string]string {
	choices := []map[string]string{{"value": "", "label": label(lang, "default_pool")}}
	for _, p := range pools {
		if kind == "" || cmp.Or(p.Kind, proto.ExecutionPoolNode) == kind {
			choices = append(choices, map[string]string{"value": string(p.ID), "label": cmp.Or(p.Name, string(p.ID))})
		}
	}
	return choices
}

func writeBlockError(w http.ResponseWriter, lang i18n.Lang, view blockView, key string, err error) {
	if unavailable(err) {
		view.unavailable(lang, key)
		apierr.WriteJSON(w, view)
		return
	}
	apierr.WriteCode(w, http.StatusBadGateway, "workspace_upstream", i18n.Err("cap-workspace."+key))
}

var treeFilters = []string{"all", "working", "in_review", "blocked", "hibernated", "error"}

func hibernated(v proto.SessionTreeView) bool {
	return v.Node.Hibernated || v.Projection != nil && v.Projection.Hibernated
}

func defaultPool(v proto.SessionTreeView) string {
	if p := v.Projection; p != nil && p.EffectiveDefaultPool != "" {
		return p.EffectiveDefaultPool
	}
	return v.Node.DefaultPool
}

func treeStatus(v proto.SessionTreeView) string {
	n, p := v.Node, v.Projection
	switch n.State {
	case proto.SessionTreeStateInReview:
		return "in_review"
	case proto.SessionTreeStateNeedsYou:
		return "needs_you"
	case proto.SessionTreeStateFailed, proto.SessionTreeStateError:
		return "error"
	case proto.SessionTreeStateCompleted, proto.SessionTreeStateCanceled, proto.SessionTreeStateArchived:
		return string(n.State)
	case "blocked":
		return "blocked"
	}
	if p != nil {
		switch p.OwnStatus {
		case proto.SessionStatusNeedsYou:
			return "needs_you"
		case proto.SessionStatusError:
			return "error"
		case proto.SessionStatusWorking:
			return "working"
		}
	}
	if hibernated(v) {
		return "hibernated"
	}
	if p != nil && p.OwnStatus == proto.SessionStatusOffline && n.State == proto.SessionTreeStateActive {
		return "blocked"
	}
	switch n.State {
	case proto.SessionTreeStateActive, proto.SessionTreeStateRetrying:
		return "working"
	case proto.SessionTreeStateWaiting:
		return "waiting"
	}
	return "unknown"
}

func retryableNode(v proto.SessionTreeView) bool {
	status := treeStatus(v)
	return status == "error" || status == "blocked" || status == "hibernated"
}

func treeTitle(lang i18n.Lang, n proto.SessionTreeNode, p *proto.SessionTreeProjection) string {
	if p != nil && p.Title != "" {
		return p.Title
	}
	return cmp.Or(n.Title, label(lang, "untitled_session"))
}

func visitTree(children []proto.SessionTreeView, fn func(proto.SessionTreeView, proto.EntityRef)) {
	var visit func([]proto.SessionTreeView, proto.EntityRef)
	visit = func(nodes []proto.SessionTreeView, parent proto.EntityRef) {
		for _, v := range nodes {
			fn(v, parent)
			visit(v.Children, v.Node.EntityRef())
		}
	}
	visit(children, "")
}

type treeRow struct {
	ID          proto.EntityRef               `json:"id"`
	ParentID    proto.EntityRef               `json:"parent_id"`
	Title       string                        `json:"title"`
	Status      string                        `json:"status"`
	StatusLabel string                        `json:"status_label"`
	Actions     []actionView                  `json:"actions"`
	Diff        *proto.SessionTreeDiffSummary `json:"diff,omitempty"`
}

func (b *bridge) treePage(w http.ResponseWriter, r *http.Request) {
	lang := i18n.From(r.Context())
	view := newBlock(lang, "tree-page", "trees")
	filter := cmp.Or(r.URL.Query().Get("filter"), "all")
	if !slices.Contains(treeFilters, filter) {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_filter", i18n.Err("cap-workspace.invalid_filter"))
		return
	}
	options := make([]map[string]string, 0, len(treeFilters))
	for _, name := range treeFilters {
		options = append(options, map[string]string{"value": name, "label": label(lang, name),
			"source": api + "/ui/tree-page?filter=" + name})
	}
	view.add("filterChips", primitive{"value": filter, "options": options})
	forest, err := b.backend.Tree(r.Context())
	if err != nil {
		writeBlockError(w, lang, view, "tree_unavailable", err)
		return
	}
	rows := make([]treeRow, 0)
	visitTree(forest.Trees, func(v proto.SessionTreeView, parent proto.EntityRef) {
		status := treeStatus(v)
		rows = append(rows, treeRow{ID: v.Node.EntityRef(), ParentID: parent, Title: treeTitle(lang, v.Node, v.Projection),
			Status: status, StatusLabel: label(lang, status), Actions: []actionView{treeSheet(lang, v.Node)}})
	})
	if filter != "all" {
		// Keep the ancestors of matches so a filtered child retains its place in the tree.
		keep := make(map[proto.EntityRef]bool)
		for i := len(rows) - 1; i >= 0; i-- {
			row := rows[i]
			if row.Status == filter || keep[row.ID] {
				keep[row.ID], keep[row.ParentID] = true, true
			}
		}
		rows = slices.DeleteFunc(rows, func(row treeRow) bool { return !keep[row.ID] })
	}
	view.add("disclosureList", primitive{"items": rows})
	if len(rows) == 0 {
		view.message(lang, "no_sessions")
	}
	apierr.WriteJSON(w, view)
}

func (b *bridge) decisions(w http.ResponseWriter, r *http.Request) {
	lang := i18n.From(r.Context())
	view := newBlock(lang, "decisions-queue", "decisions")
	forest, err := b.backend.Tree(r.Context())
	if err != nil {
		writeBlockError(w, lang, view, "tree_unavailable", err)
		return
	}
	rows := make([]treeRow, 0)
	visitTree(forest.Trees, func(v proto.SessionTreeView, _ proto.EntityRef) {
		status := treeStatus(v)
		if status != "in_review" && status != "blocked" && status != "error" && status != "needs_you" {
			return
		}
		n := v.Node
		rows = append(rows, treeRow{ID: n.EntityRef(), Title: treeTitle(lang, n, v.Projection), Status: status,
			StatusLabel: label(lang, status), Diff: artifactDiff(n.ArtifactSummary),
			Actions: append([]actionView{treeSheet(lang, n)}, treeActions(lang, v)...),
		})
	})
	view.add("list", primitive{"items": rows})
	if len(rows) == 0 {
		view.message(lang, "no_decisions")
	}
	apierr.WriteJSON(w, view)
}

func treeActions(lang i18n.Lang, v proto.SessionTreeView) []actionView {
	n := v.Node
	ref := proto.SessionTreeResumeRequest{Machine: n.MachineID, Session: n.SessionID}
	actions := []actionView{}
	if hibernated(v) {
		actions = append(actions, post(lang, "resume", "tree/resume", ref))
	}
	if retryableNode(v) {
		actions = append(actions, post(lang, "retry", "tree/retry", ref,
			actionInput{Key: "pool_id", Label: label(lang, "pools"), Type: "picker", Source: api + "/ui/pools-page#node_pools"},
			actionInput{Key: "prompt", Label: label(lang, "instructions"), Type: "text"}))
	}
	if n.State == proto.SessionTreeStateInReview {
		actions = append(actions, post(lang, "approve", "tree/approve", ref))
	}
	return actions
}

func (b *bridge) treeNode(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	lang := i18n.From(ctx)
	view := newBlock(lang, "tree-node", "session_details")
	id := r.PathValue("id")
	address, sessionID, _ := strings.Cut(strings.TrimPrefix(id, "session:"), "/")
	if !strings.HasPrefix(id, "session:") || !validSlotID(address) || !validID(sessionID) {
		apierr.WriteCode(w, http.StatusBadRequest, "invalid_node", i18n.Err("cap-workspace.invalid_node"))
		return
	}
	node, err := b.backend.Node(ctx, proto.SessionTreeResumeRequest{Machine: address, Session: sessionID})
	if err != nil {
		writeBlockError(w, lang, view, "tree_unavailable", err)
		return
	}
	view.Title = treeTitle(lang, node.Node, node.Projection)
	n := node.Node
	crumbs := make([]map[string]any, 0, len(node.Ancestors)+1)
	for _, a := range node.Ancestors {
		crumbs = append(crumbs, map[string]any{"title": treeTitle(lang, a, nil), "action": treeSheet(lang, a)})
	}
	crumbs = append(crumbs, map[string]any{"title": view.Title})
	view.add("breadcrumb", primitive{"items": crumbs})
	stats := []stat{{label(lang, "status"), label(lang, treeStatus(node))}, {label(lang, "children"), len(node.Children)},
		{label(lang, "retries"), n.RetryCount}}
	if pool := defaultPool(node); pool != "" {
		stats = append(stats, stat{label(lang, "pools"), pool})
	}
	view.add("statGrid", primitive{"stats": stats})

	b.nodeActivity(ctx, &view, n)

	actions := treeActions(lang, node)
	if !n.State.Terminal() {
		actions = append(actions, post(lang, "spawn", "tree/spawn", map[string]string{
			"parent_machine_id": n.MachineID, "parent_session_id": n.SessionID,
		}, actionInput{Key: "title", Label: label(lang, "name"), Type: "text"},
			actionInput{Key: "prompt", Label: label(lang, "instructions"), Type: "text"}))
	}
	actions = append(actions, actionView{Type: "open_route", Label: label(lang, "open_session"),
		Path: "/s/" + url.PathEscape(n.MachineID) + "/" + url.PathEscape(n.SessionID)})
	view.add("actions", primitive{"items": actions})
	apierr.WriteJSON(w, view)
}

func (b *bridge) nodeActivity(ctx context.Context, view *blockView, n proto.SessionTreeNode) {
	lang := i18n.From(ctx)
	var events []proto.SessionTreeEvent
	var files []proto.SessionTreeDiffFile
	var eventsErr, filesErr error
	var reads sync.WaitGroup
	reads.Go(func() { events, eventsErr = b.backend.Events(ctx, n.EntityRef()) })
	reads.Go(func() { files, filesErr = b.backend.Worktree(ctx, n) })
	reads.Wait()

	eventRows := make([]map[string]any, 0, len(events))
	diff := artifactDiff(n.ArtifactSummary)
	for _, event := range slices.Backward(events) {
		title := label(lang, "event_"+string(event.Kind))
		if strings.HasPrefix(title, "cap-workspace.event_") {
			title = label(lang, "event_unknown")
		}
		eventRows = append(eventRows, map[string]any{"id": event.EventKey, "status": event.Kind,
			"title": cmp.Or(event.Text, title), "at": event.CreatedAt})
		if diff == nil && event.Diff != nil {
			diff = event.Diff
		}
	}
	view.add("list", primitive{"key": "events", "title": label(lang, "recent_events"), "items": eventRows})
	if eventsErr != nil {
		view.Status = "partial"
		view.message(lang, "events_unavailable")
	}
	if files != nil {
		summary := sessiontree.SummarizeDiffFiles(files)
		diff = &summary
	}
	if files == nil {
		files = []proto.SessionTreeDiffFile{}
	}
	view.add("fileTree", primitive{"title": label(lang, "changes"), "files": files, "diff": diff})
	if filesErr != nil {
		view.Status = "partial"
		view.message(lang, "changes_unavailable")
	}
}

// Older tree responses place the worktree report's diff counts at the end of the artifact summary.
func artifactDiff(summary string) *proto.SessionTreeDiffSummary {
	parts := strings.Split(summary, " | ")
	text := strings.TrimSpace(parts[len(parts)-1])
	if text == "clean (0 files changed)" {
		return &proto.SessionTreeDiffSummary{}
	}
	var diff proto.SessionTreeDiffSummary
	for _, format := range []string{"%d files changed (+%d/-%d)", "%d file changed (+%d/-%d)"} {
		n, _ := fmt.Sscanf(text, format, &diff.FilesChanged, &diff.Added, &diff.Deleted)
		if n == 3 && diff.FilesChanged >= 0 && diff.Added >= 0 && diff.Deleted >= 0 {
			diff.Dirty = diff.FilesChanged > 0
			return &diff
		}
	}
	return nil
}
