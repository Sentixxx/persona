package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// recordBackgroundTasks preserves the difference between an explicit empty
// runtime event and an absent, null or malformed list. Unknown evidence keeps
// existing task descriptions, so it cannot erase visible active work.
func (p *assistantProc) recordBackgroundTasks(raw json.RawMessage) ([]string, error) {
	var event *[]*struct {
		Description string `json:"description"`
	}
	if err := json.Unmarshal(raw, &event); err != nil || event == nil {
		p.invalidateUpdateTasks()
		return nil, errors.New("explicit background task list unavailable")
	}
	tasks := make([]string, 0, len(*event))
	for _, item := range *event {
		if item == nil {
			p.invalidateUpdateTasks()
			return nil, errors.New("background task entry is not an object")
		}
		tasks = append(tasks, item.Description)
	}
	p.mu.Lock()
	p.tasks, p.tasksObserved = tasks, true
	p.tasksRevision++
	p.lastActive = time.Now()
	p.mu.Unlock()
	return tasks, nil
}

func (p *assistantProc) invalidateUpdateTasks() {
	p.mu.Lock()
	p.tasksObserved = false
	p.tasksRevision++
	p.mu.Unlock()
}

func (p *assistantProc) observedUpdateTasks() ([]string, uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.tasksObserved {
		return nil, p.tasksRevision, errors.New("runtime background inventory has not been explicitly observed")
	}
	return slices.Clone(p.tasks), p.tasksRevision, nil
}

// claudeTasksSnapshotWait bounds the wait for the task list that follows a repeated initialize's success.
const claudeTasksSnapshotWait = 2 * time.Second

// syncClaudeTasks asks a running Claude process for its background tasks when it has reported none (#3495). Claude
// Code sends background_tasks_changed only when the set changes, never at start, and answers a repeated initialize
// control request with the current set right behind its success, an empty one included (its schema; 2.1.311). The
// node sends no initialize of its own, so the first one here is not a repeat: it asks twice. A CLI that predates the
// snapshot sends nothing, which leaves the set unknown.
func (p *assistantProc) syncClaudeTasks(ctx context.Context) {
	if p.stdin == nil || !p.alive() {
		return // no process to ask
	}
	for range 2 {
		p.mu.Lock()
		observed, revision := p.tasksObserved, p.tasksRevision
		p.mu.Unlock()
		if observed {
			return
		}
		if err := p.control(ctx, map[string]any{"subtype": "initialize"}); err != nil {
			return
		}
		deadline := time.Now().Add(claudeTasksSnapshotWait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			p.mu.Lock()
			changed := p.tasksRevision != revision
			p.mu.Unlock()
			if changed {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// refreshClaudeTaskInventory forces a fresh background-task inventory from a running Claude process even when an
// earlier (possibly stale) non-empty list was observed. It is the #20009 escape for an idle resident whose task list
// lingers after its tasks finished (the clearing background_tasks_changed event was missed in a long-lived
// conversation): the initialize control makes Claude report the current set, an empty list included. A control
// failure or a CLI that cannot answer leaves the recorded list untouched, so callers conservatively keep protecting
// it. Returns the number of tasks recorded after the refresh.
func (p *assistantProc) refreshClaudeTaskInventory(ctx context.Context) int {
	if p.stdin == nil || !p.alive() {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.tasks)
	}
	for range 2 {
		p.mu.Lock()
		revision := p.tasksRevision
		p.mu.Unlock()
		// The control answer itself is enough for a CLI that pushes the inventory as a system event right after;
		// wait briefly for that event to be read and recorded.
		if err := p.control(ctx, map[string]any{"subtype": "initialize"}); err != nil {
			break
		}
		deadline := time.Now().Add(claudeTasksSnapshotWait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			p.mu.Lock()
			changed := p.tasksRevision != revision
			p.mu.Unlock()
			if changed {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.tasks)
}

// categoriesIdleRecycleAllowed reports whether a categories-stale resident process has no turn/compaction/queued
// input running and its explicitly reported background-task inventory is now empty after a fresh sync, so replacing
// it with a process that carries the new PERSONA_CATEGORIES loses no active work (#20009). It must be called outside
// p.mu (the inventory refresh performs control RPCs and takes p.mu itself). A task list that was never explicitly
// observed (or is empty) is left to the ordinary active decision: the #13246 guard seeds task fields directly in
// tests and must not trigger a probe or recycle.
func (n *Node) categoriesIdleRecycleAllowed(ctx context.Context, p *assistantProc) bool {
	p.mu.Lock()
	idle := !p.busy && !p.compacting && !p.manual && !slices.ContainsFunc(p.written, p.holdsLocked)
	agent := p.agent
	observed := p.tasksObserved
	hasTasks := len(p.tasks) > 0
	p.mu.Unlock()
	if !idle || agent != "claude" || !hasTasks || !observed {
		return false
	}
	return p.refreshClaudeTaskInventory(ctx) == 0
}
