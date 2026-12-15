package assistant

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type openTaskPlanStore interface {
	OpenTaskPlans(context.Context) ([]db.TaskPlanRow, error)
}

func (s *Service) automaticReleasePlans(ctx context.Context, conversation string) ([]*TaskPlan, error) {
	store, ok := s.store().(interface {
		TaskPlansForAutomaticRelease(context.Context, string) ([]db.TaskPlanRow, error)
	})
	if !ok {
		return s.conversationPlans(ctx, conversation)
	}
	rows, err := store.TaskPlansForAutomaticRelease(ctx, conversation)
	if err != nil {
		return nil, err
	}
	plans := make([]*TaskPlan, 0, len(rows))
	for _, row := range rows {
		plans = append(plans, planFromRow(row))
	}
	return plans, nil
}

// openTaskPlans uses only this manager's store; managers have independent databases.
func (s *Service) openTaskPlans(ctx context.Context) ([]*TaskPlan, error) {
	if st := s.store(); st != nil {
		reader, ok := st.(openTaskPlanStore)
		if !ok {
			return nil, errors.New("pending plans: store does not support open-plan reads")
		}
		rows, err := reader.OpenTaskPlans(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]*TaskPlan, 0, len(rows))
		for _, row := range rows {
			out = append(out, planFromRow(row))
		}
		return out, nil
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	var out []*TaskPlan
	for _, p := range s.tasks.plans {
		if p.State != planOpen {
			continue
		}
		cp := *p
		cp.Tasks = append([]PlanTask(nil), p.Tasks...)
		out = append(out, &cp)
	}
	return out, nil
}

// Main's Needs you has every open plan but Health's: Health keeps its own decisions (what they say stays in the health
// space); a domain space's plan waits on the owner like any other conversation's and is decided from Main too.
func (s *Service) mainPendingPlans(ctx context.Context) ([]*TaskPlan, error) {
	plans, err := s.openTaskPlans(ctx)
	if err != nil {
		return nil, err
	}
	return s.filterMainPendingPlans(ctx, plans)
}

func (s *Service) feedMainPendingPlans(ctx context.Context, tail bool, ids []string) ([]*TaskPlan, error) {
	if !tail {
		return s.mainPendingPlans(ctx)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.store().TaskPlansByID(ctx, ids)
	if err != nil {
		return nil, err
	}
	plans := make([]*TaskPlan, 0, len(rows))
	for _, row := range rows {
		if row.State == planOpen {
			plans = append(plans, planFromRow(row))
		}
	}
	return s.filterMainPendingPlans(ctx, plans)
}

func (s *Service) filterMainPendingPlans(ctx context.Context, plans []*TaskPlan) ([]*TaskPlan, error) {
	ids := make([]string, 0, len(plans))
	for _, p := range plans {
		ids = append(ids, p.Conversation)
	}
	spaces := s.conversationSpaces(ctx, ids)
	archived, ready := s.archivedSet()
	if !ready {
		return nil, errors.New("pending plans: archive state unavailable")
	}
	out := make([]*TaskPlan, 0, len(plans))
	for _, p := range plans {
		if space := spaces[p.Conversation]; space.known && space.space == SpaceHealth {
			continue
		}
		if _, hidden := archived[p.Conversation]; hidden {
			continue
		}
		if err := s.conversationIDAvailable(ctx, p.Conversation); err != nil {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *Service) planWithSpace(ctx context.Context, p *TaskPlan) *TaskPlan {
	if p == nil {
		return nil
	}
	cp := *p
	copied := false
	if p.State == planOpen && planOwnerStep(p.Tasks) == ownerStepIrreversible {
		cp.Tasks = slices.Clone(p.Tasks)
		copied = true
		cp.Suggestion = nil
		for index := range cp.Tasks {
			task := &cp.Tasks[index]
			task.Schedule, task.ScheduleTitle, task.ScheduleBasis = "", "", ""
		}
	}
	s.todos.mu.RLock()
	for i, task := range cp.Tasks {
		if task.TodoID == "" || task.Error == "" && task.ErrorCode == "" && task.WorkspaceError == nil && task.Start == nil {
			continue
		}
		todo := s.todos.todos[task.TodoID]
		if todo == nil || todo.DoneAt == nil || todo.failedStart() {
			continue
		}
		task.Error, task.ErrorCode, task.ErrorArgs = "", "", nil
		task.WorkspaceError, task.RetryWith, task.Start = nil, nil, nil
		if !copied {
			cp.Tasks = slices.Clone(p.Tasks)
			copied = true
		}
		cp.Tasks[i] = task
	}
	s.todos.mu.RUnlock()
	if space, known := s.conversationSpace(ctx, p.Conversation); known {
		cp.Space = space
	}
	cp.Start = s.planStartPresentation(ctx, &cp)
	return &cp
}

// planStartPresentation keeps Start These Directly tied to a rule Start can actually remember. The start authorization
// itself stays in taskPlanFrom/startPlan: this read-time projection only explains their outcome to the clients.
func (s *Service) planStartPresentation(ctx context.Context, p *TaskPlan) *assistantwire.PlanStartView {
	if p == nil || p.State != planOpen {
		return nil
	}
	orchestrates := s.isLeader(ctx, p.Conversation) || (s.isMain(ctx, p.Conversation) && !s.mainPlansWait)
	tasks := make([]cardpolicy.PlanStartTask, len(p.Tasks))
	for index, task := range p.Tasks {
		tasks[index] = cardpolicy.PlanStartTask{
			Readonly: task.Readonly, Sensitive: len(task.MemoryTopic) != 0, ConfirmOutbound: task.ConfirmOutbound,
			OwnerStep: task.OwnerStep != "", RequestGate: task.RequestGate != "", Continuation: task.continuationNeedsOwner(orchestrates),
		}
	}
	start := cardpolicy.PlanStartView(tasks, s.trackPolicy(ctx, p.Space).ConfirmOutbound)
	if start != nil && len(start.Remember) != 0 {
		covered := s.trustCover(ctx)
		start.Remember = slices.DeleteFunc(start.Remember, func(index int) bool { return trustedTask(covered, p.Tasks[index]) })
	}
	return start
}
