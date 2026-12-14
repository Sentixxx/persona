package assistant

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// dispatchOverlap keeps the full tool guidance while allowing a task card or HTTP start response to name the
// existing task in plain language.
type dispatchOverlap struct {
	error
	todoID    string
	todoTitle string
}

func (e dispatchOverlap) Unwrap() error { return e.error }

// checkDispatchReuse requires a choice for an exact match or a high-confidence overlap before dispatch.
func (s *Service) checkDispatchReuse(ctx context.Context, self string, task PlanTask, request *BriefRequest) error {
	return s.checkDispatchReuseAt(ctx, self, task, request, false)
}

func (s *Service) checkDispatchReuseForStart(ctx context.Context, self string, task PlanTask, request *BriefRequest) error {
	return s.checkDispatchReuseAt(ctx, self, task, request, true)
}

func (s *Service) checkDispatchReuseAt(ctx context.Context, self string, task PlanTask, request *BriefRequest, starting bool) error {
	if task.ReuseTodo != "" || strings.TrimSpace(task.Continues) != "" || self == "" {
		return nil
	}
	if request == nil && task.InboxItem == "" && task.Title == "" && task.Goal == "" && task.Prompt == "" {
		return nil
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return fmt.Errorf("cannot check the existing task: %w; nothing was dispatched", err)
	}

	var tokens []string
	if request != nil {
		tokens = strings.FieldsFunc(request.Text, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		})
	}
	s.todos.mu.RLock()
	var eligible []Todo
	for _, todo := range s.todos.todos {
		if todo.Origin == self || todo.Supervision != nil && s.sameSupervisor(todo.Supervision.Supervisor, self) {
			eligible = append(eligible, copyTodoLocked(todo))
		}
	}
	s.todos.mu.RUnlock()

	// Declaring a conflict, or repeating the exact title of current work, is
	// deterministic evidence. Neither needs a model to rediscover the overlap.
	remaining := eligible[:0]
	for _, todo := range eligible {
		declared := false
		for _, d := range task.DistinctFrom {
			if strings.TrimSpace(d.TodoID) == todo.ID {
				declared = true
				break
			}
		}
		sameTitle := strings.TrimSpace(task.Title) != "" && strings.EqualFold(strings.TrimSpace(task.Title), strings.TrimSpace(todo.Title)) &&
			!todo.Cancelled() && (todo.DoneAt == nil || time.Since(*todo.DoneAt) <= dispatchRecentClose) && s.reusableDispatchAgent(ctx, todo)
		if !declared && !sameTitle {
			remaining = append(remaining, todo)
			continue
		}
		if err := s.checkMatchedDispatchReuse(ctx, task, todo, false, starting); err != nil {
			return err
		}
	}
	// An accepted separation clears only that task, never other request, Inbox
	// or semantic matches. Exclude it so it cannot mask another candidate.
	eligible = remaining

	var exact, bound []Todo
	for _, todo := range eligible {
		explicit := false
		for _, token := range tokens {
			if token == todo.ID {
				explicit = true
				break
			}
			for _, agent := range todo.Agents {
				if agent.DismissedAt == nil && agent.SessionID != "" &&
					(token == agent.SessionID || sessionIDPrefix(token, agent.SessionID)) {
					explicit = true
					break
				}
			}
		}
		if explicit {
			exact = append(exact, todo)
		}
		if todo.DoneAt != nil {
			continue
		}
		sameRequest := false
		if request != nil && request.MessageID != "" && request.Conversation != "" {
			if brief, ok := s.briefOfTodo(todo.ID); ok && brief.Request != nil {
				sameRequest = brief.Request.Conversation == request.Conversation && brief.Request.MessageID == request.MessageID
			}
		}
		if sameRequest || task.InboxItem != "" && todo.InboxItem == task.InboxItem {
			bound = append(bound, todo)
		}
	}
	if len(exact) == 0 {
		exact = bound
	}
	var todo Todo
	similar := false
	if len(exact) == 1 {
		todo = exact[0]
	} else {
		// Several IDs can be mentioned for context. Still check whether the proposed work overlaps a task.
		var found bool
		todo, found = s.similarDispatch(ctx, task, request, eligible)
		if !found {
			return nil
		}
		similar = true
	}
	return s.checkMatchedDispatchReuse(ctx, task, todo, similar, starting)
}

func (s *Service) checkMatchedDispatchReuse(ctx context.Context, task PlanTask, todo Todo, similar, starting bool) error {
	if starting && !task.Readonly {
		s.reports.mu.Lock()
		loaded := s.loadStagesLocked(ctx)
		readonly := s.reports.stages[todo.ID].Readonly
		s.reports.mu.Unlock()
		if !loaded {
			return fmt.Errorf("cannot verify the scope of existing to-do %s, nothing was dispatched", todo.ID)
		}
		if readonly {
			return dispatchOverlap{error: i18n.Err("assistant-tasks.readonly_overlap", i18n.Args{"todo": todo.ID}),
				todoID: todo.ID, todoTitle: todo.Title}
		}
	}
	for _, reason := range task.DistinctFrom {
		if strings.TrimSpace(reason.TodoID) == todo.ID && strings.TrimSpace(reason.Reason) != "" {
			if !s.reusableDispatchAgent(ctx, todo) || s.dispatchSeparation(ctx, task, todo, reason.Reason) {
				return nil
			}
			break
		}
	}
	target := "its Agent"
	var active []TodoAgent
	for _, agent := range todo.Agents {
		if agent.DismissedAt == nil && agent.SessionID != "" && (agent.active() || todo.DoneAt != nil && time.Since(*todo.DoneAt) <= dispatchRecentClose) {
			active = append(active, agent)
		}
	}
	if len(active) == 1 {
		target = fmt.Sprintf("machine=%s session_id=%s", active[0].MachineID, active[0].SessionID)
	}
	match := "matches this request"
	if similar {
		match = "has high overlap with this dispatch"
	}
	return dispatchOverlap{
		error: fmt.Errorf("existing to-do %s (%q) %s. Use agent_send to %s if available, "+
			"use task_plan with continues and continues_why to replace it on the original to-do, "+
			"or give distinct_from with this todo_id and a concrete reason why the original Agent should not do this work "+
			"(different functional scope or independent validation). Already deployed, awaiting user_check, or new requirements alone do not separate work. "+
			"For follow-up requirements use task_scope with the full expanded done_when, then agent_send "+
			"(resume=true and resume_why if stopped) to the original session. Nothing was dispatched", todo.ID, todo.Title, match, target),
		todoID:    todo.ID,
		todoTitle: todo.Title,
	}
}

// An available original conversation requires a concrete reason for separation.
// A full context that the runtime can compact remains reusable.
func (s *Service) reusableDispatchAgent(ctx context.Context, t Todo) bool {
	for _, a := range t.Agents {
		if a.DismissedAt != nil || a.SessionID == "" || !a.active() && (t.DoneAt == nil || time.Since(*t.DoneAt) > dispatchRecentClose) {
			continue
		}
		m, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err != nil || !m.Reachable || c.Archived || c.IsDeleted() || contextFull(c) && !compactable(c) {
			continue
		}
		if c.Capabilities != nil && !c.Capabilities.StopCause.SupervisorMayResume() {
			continue
		}
		if (c.Status == proto.StatusIdle || c.Status == proto.StatusDone) && c.State != proto.StateWorking && c.State != proto.StateNeedsYou || stoppedAgent(c) && c.Capabilities != nil {
			return true
		}
	}
	return false
}

// Validate the explanation semantically; uncertainty keeps the original Agent.
func (s *Service) dispatchSeparation(ctx context.Context, task PlanTask, todo Todo, reason string) bool {
	judgeCtx, cancel := context.WithTimeout(ctx, dispatchSimilarityTimeout)
	defer cancel()
	raw, _ := json.Marshal(map[string]string{"existing": todo.Title, "proposed": task.Title + "\n" + task.Goal + "\n" + stripContext(task.Prompt), "reason": reason})
	var result struct {
		Separate bool   `json:"separate"`
		Evidence string `json:"evidence"`
	}
	if err := s.purposeModelFor("inbox.judge", "dispatch_reuse").JSON(judgeCtx, prompts.RenderDispatchSeparation(), string(raw), &result); err != nil {
		return false
	}
	quote := strings.TrimSpace(result.Evidence)
	return result.Separate && len([]rune(quote)) >= 4 && strings.Contains(reason, quote)
}

func sessionIDPrefix(token, session string) bool {
	if len(token) != 8 || !strings.HasPrefix(session, token) {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}
