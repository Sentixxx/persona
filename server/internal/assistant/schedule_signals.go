package assistant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/routinesignal"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func checkRoutineSignals(names []string) error {
	for _, name := range names {
		if _, err := routinesignal.ParseKind(name); err != nil {
			return i18n.Err("assistant-schedule.signal_unknown", i18n.Args{"signal": name})
		}
	}
	return nil
}

func ignoreSignalMarks(raw map[string]json.RawMessage) {
	for key := range raw {
		if strings.EqualFold(key, "signal_marks") {
			delete(raw, key)
		}
	}
}

func (t *Task) setSignals(names []string) {
	if len(names) == 0 {
		names = nil
	}
	t.Signals = names
	t.SignalMarks = t.keepSignalMarks(t.SignalMarks)
}

func (t Task) keepSignalMarks(marks map[string]routinesignal.Observation) map[string]routinesignal.Observation {
	var kept map[string]routinesignal.Observation
	for _, name := range t.Signals {
		if mark, ok := marks[name]; ok {
			if kept == nil {
				kept = make(map[string]routinesignal.Observation)
			}
			kept[name] = mark
		}
	}
	return kept
}

func signalStamp(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

func signalTime(at *time.Time) string {
	if at == nil {
		return ""
	}
	return signalStamp(*at)
}

func (s *Service) todoTransitionSignal(ctx context.Context) ([][]string, error) {
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return nil, err
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	var items [][]string
	for _, t := range s.todos.todos {
		items = append(items, []string{t.ID, signalStamp(t.CreatedAt), signalTime(t.DoneAt),
			signalTime(t.ReopenedAt), signalTime(t.CancelledAt), string(t.Phase), triageReviewState(*t)})
	}
	return items, nil
}

func (s *Service) needsYouSignal(ctx context.Context) ([][]string, error) {
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return nil, err
	}
	var items [][]string
	seen := make(map[string]bool)
	add := func(ix proto.Interaction) {
		if !seen[ix.ID] {
			items = append(items, []string{"card", ix.ID, signalStamp(ix.CreatedAt)})
			seen[ix.ID] = true
		}
	}
	for _, ix := range s.pendingQuestions() {
		add(ix)
	}
	s.fleet.mu.Lock()
	for _, p := range s.fleet.interactions {
		switch p.ix.Kind {
		case proto.IxPermission, proto.IxQuestion, proto.IxPlan, proto.IxElicitation:
			add(p.ix)
		}
	}
	s.fleet.mu.Unlock()
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, t := range s.todos.todos {
		switch review := triageReviewState(*t); review {
		case reviewNeedsUser, reviewUserCheck:
			var at time.Time
			if latest := triageLatestReview(t.Supervision); latest != nil {
				at = latest.At
			}
			items = append(items, []string{"review", t.ID, review, signalStamp(at)})
		}
	}
	return items, nil
}

func (s *Service) failedSignal(ctx context.Context, trees []proto.SessionTreeView) ([][]string, error) {
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return nil, err
	}
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return nil, err
	}
	var items [][]string
	for _, run := range sc.runs {
		if run.Status == runFailed {
			items = append(items, []string{"run", run.ID, signalStamp(run.At)})
		}
	}
	sc.mu.Unlock()
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t.DoneAt != nil && t.StartError != "" {
			items = append(items, []string{"todo", t.ID, signalTime(t.DoneAt)})
		}
	}
	s.todos.mu.RUnlock()
	walkSignalTrees(trees, func(tree proto.SessionTreeView) {
		n := tree.Node
		if n.State == proto.SessionTreeStateFailed || tree.Projection != nil && tree.Projection.HasError {
			items = append(items, []string{"session", n.MachineID, n.SessionID, signalStamp(n.UpdatedAt)})
		}
	})
	return items, nil
}

func dirtyWorktreeSignal(trees []proto.SessionTreeView) [][]string {
	var items [][]string
	walkSignalTrees(trees, func(tree proto.SessionTreeView) {
		n := tree.Node
		if n.Workspace.Dirty {
			items = append(items, []string{n.MachineID, n.SessionID, n.Workspace.Path, n.Workspace.Branch})
		}
	})
	return items
}

func walkSignalTrees(trees []proto.SessionTreeView, visit func(proto.SessionTreeView)) {
	for _, tree := range trees {
		visit(tree)
		walkSignalTrees(tree.Children, visit)
	}
}

// Read each requested signal once per group. A missing observation means its
// source was unreadable, so it cannot be used to suppress a run.
func (s *Service) routineSignalSnapshot(ctx context.Context, tasks []Task) map[routinesignal.Kind]routinesignal.Observation {
	wanted := make(map[routinesignal.Kind]bool)
	for _, t := range tasks {
		for _, name := range t.Signals {
			if kind, err := routinesignal.ParseKind(name); err == nil {
				wanted[kind] = true
			}
		}
	}
	var trees []proto.SessionTreeView
	var treeErr error
	if wanted[routinesignal.Failed] || wanted[routinesignal.DirtyWorktrees] {
		var forest proto.SessionTreeListResponse
		forest, treeErr = s.SessionTreeProject(ctx, proto.SessionTreeQuery{Scope: sessiontree.ScopeAll})
		trees = forest.Trees
	}
	observed := make(map[routinesignal.Kind]routinesignal.Observation)
	for kind := range wanted {
		var items [][]string
		var err error
		switch kind {
		case routinesignal.TodoTransitions:
			items, err = s.todoTransitionSignal(ctx)
		case routinesignal.NeedsYou:
			items, err = s.needsYouSignal(ctx)
		case routinesignal.Failed:
			err = treeErr
			if err == nil {
				items, err = s.failedSignal(ctx, trees)
			}
		case routinesignal.Inbox:
			items, err = s.inboxSignal(ctx)
		case routinesignal.DirtyWorktrees:
			err = treeErr
			if err == nil {
				items = dirtyWorktreeSignal(trees)
			}
		}
		if err == nil {
			observed[kind] = routinesignal.Observe(items)
		} else {
			s.logf("routine signal %s unavailable: %v", kind.String(), err)
		}
	}
	return observed
}

func signalDecision(t Task, snapshot map[routinesignal.Kind]routinesignal.Observation) (bool, map[string]routinesignal.Observation) {
	last := make(map[routinesignal.Kind]routinesignal.Observation)
	marks := make(map[string]routinesignal.Observation)
	var kinds []routinesignal.Kind
	for _, name := range t.Signals {
		kind, err := routinesignal.ParseKind(name)
		if err != nil {
			return true, nil // a stored kind from a newer hub must not suppress a run
		}
		kinds = append(kinds, kind)
		if mark, ok := t.SignalMarks[name]; ok {
			last[kind], marks[name] = mark, mark
		}
		if mark, ok := snapshot[kind]; ok {
			marks[name] = mark
		}
	}
	run, _ := routinesignal.Decide(kinds, last, snapshot)
	return run, marks
}

func (s *Service) checkRoutineSignals(ctx context.Context, primary *Task, members []dueTask) (bool, func()) {
	tasks := []Task{*primary}
	for _, member := range members {
		tasks = append(tasks, member.t)
	}
	snapshot := s.routineSignalSnapshot(ctx, tasks)
	marks := make([]map[string]routinesignal.Observation, len(tasks))
	run := false
	for i, task := range tasks {
		changed, updated := signalDecision(task, snapshot)
		run = run || changed
		marks[i] = updated
	}
	if !run {
		return false, nil
	}
	primary.signalLang = s.lang(ctx)
	for _, member := range members {
		primary.mergedPrompts = append(primary.mergedPrompts, prompts.RoutinePrompt{Title: member.t.label(), Prompt: member.t.Prompt})
	}
	return true, func() { s.saveSignalMarks(context.WithoutCancel(ctx), tasks, marks) }
}

func (s *Service) saveSignalMarks(ctx context.Context, admitted []Task, marks []map[string]routinesignal.Observation) {
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return
	}
	defer sc.mu.Unlock()
	var updated []Task
	for j, t := range admitted {
		i := sc.indexLocked(t.ID)
		if len(marks[j]) == 0 || i < 0 || !sc.tasks[i].LastRun.Equal(t.LastRun) ||
			!slices.Equal(sc.tasks[i].Signals, t.Signals) {
			continue
		}
		if updated == nil {
			updated = slices.Clone(sc.tasks)
		}
		updated[i].SignalMarks = marks[j]
	}
	if updated != nil {
		if err := s.saveLocked(sc, updated); err != nil {
			s.logf("routine signal baseline: %v", err)
		}
	}
}

const routineCoalesceWindow = 5 * time.Minute

// A shared prompt can only carry ordinary instructions with compatible delivery.
// These task settings require a run of their own to apply approvals or side effects.
func (t Task) routineCoalesceTarget() string {
	if len(t.Signals) == 0 || t.Repeat == repeatOnce || t.startsFresh() || t.RunIf != nil ||
		t.PromptSelections || t.StartGrant != nil || t.StateNote != nil || t.PageID != "" || t.TodoID != "" ||
		t.Facts || t.Report || t.Delivery != nil || t.WorkoutID != "" {
		return ""
	}
	machine, session := t.RunMachineID, t.RunSessionID
	if machine == "" || session == "" {
		machine, session = t.MachineID, t.SessionID
	}
	if machine == "" || session == "" {
		return ""
	}
	if t.continuesSource() && (t.MachineID != machine || t.SessionID != session) {
		return ""
	}
	key, _ := json.Marshal([]string{machine, session, t.Space, t.Push, t.Inbox, t.PermissionMode,
		t.ExecutionMachineID, t.Cwd, t.Launcher, t.Model, t.Effort})
	return string(key)
}

func groupDueRoutines(due []dueTask) (map[string][]dueTask, map[string]bool) {
	fires := make([]routinesignal.Fire, 0, len(due))
	byID := make(map[string]dueTask, len(due))
	for _, d := range due {
		if target := d.t.routineCoalesceTarget(); target != "" {
			fires = append(fires, routinesignal.NewFire(d.t.ID, target, d.due))
			byID[d.t.ID] = d
		}
	}
	groups := make(map[string][]dueTask)
	merged := make(map[string]bool)
	for _, group := range routinesignal.Coalesce(fires, routineCoalesceWindow) {
		id := group.Primary().TaskID()
		for _, fire := range group.Members() {
			memberID := fire.TaskID()
			groups[id] = append(groups[id], byID[memberID])
			merged[memberID] = true
		}
	}
	return groups, merged
}

// Recheck members after the primary takes its send slot. Concurrent edits can
// change a destination or add settings that need their own run.
func (s *Service) currentRoutineGroup(ctx context.Context, members []dueTask, target string, now time.Time, model ModelBinding) (group, separate []dueTask) {
	sc, err := s.lockedSchedule(ctx)
	if err != nil {
		return nil, members
	}
	defer sc.mu.Unlock()
	for _, d := range members {
		i := sc.indexLocked(d.t.ID)
		if i < 0 {
			continue
		}
		d.t = sc.tasks[i]
		if !d.t.LastRun.Equal(now) || sc.sending[d.t.ID] {
			continue
		}
		if d.t.routineCoalesceTarget() == target {
			record, err := s.modelRecord(ctx, "task."+d.t.ID)
			if err == nil && record.Binding == model {
				sc.sending[d.t.ID] = true
				group = append(group, d)
				continue
			}
		}
		separate = append(separate, d)
	}
	return group, separate
}

func (s *Service) recordRoutineGroup(members []dueTask, now time.Time, status, message string, unknown bool) {
	for _, member := range members {
		t := member.t
		s.recordRun(ScheduleRun{RefID: t.ID, Kind: t.kind(), Title: t.label(), Due: member.due.UTC(),
			At: time.Now().UTC(), Status: status, Error: message, ConditionSkipped: status == runSkipped, DeliveryUnknown: unknown, of: now.UTC()})
	}
}
