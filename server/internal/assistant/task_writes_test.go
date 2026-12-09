package assistant

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksstore/linkstest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func decodeTaskReply[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	return linkstest.Decode[T](t, w)
}

func TestCoreTaskWritesShareTheTodoLedger(t *testing.T) {
	e, st := topologyPostgres(t)
	linkstest.CoreTaskLedger(t, e.do, func() { enableCoreTaskReads(t, e.s) }, st)
}

func TestMalformedAgentMetadataStopsAutomaticWakes(t *testing.T) {
	for _, mode := range linkstest.MalformedWakeCases() {
		t.Run(mode, func(t *testing.T) {
			d := todoTestDB(t)
			entry, why := linkstest.PrepareMalformedWake(t, d, mode, turnEnd)
			e := newTodoEnv(t, repositorystore.New(d))
			e.s.work.switches = &TriageSwitches{Enabled: true, AutoContinue: true, Wake: true, Decide: true}
			e.f.setSessions("server", apiErrorTurn("active", "API Error: 529 overloaded"), stopped("z-tied", "Ready"))
			if _, err := e.s.loadTodoInventory(t.Context()); err != nil || !e.s.loadWork(t.Context()) {
				t.Fatalf("startup: %v", err)
			}
			if err := (treeHost{Service: e.s}).WithTodoMemberships(t.Context(), func() error {
				return linksstore.RefreshMemberships(t.Context(), treeHost{Service: e.s}, e.s.taskLinkStore, linkstest.AgentReadTask)
			}); err != nil {
				t.Fatal(err)
			}
			if _, got := e.s.workGuard(e.s.newWorkView(t.Context()), entry, false); got != why {
				t.Fatalf("guard = %q, want %q", got, why)
			}
			e.s.workWake(t.Context(), e.s.newWorkView(t.Context()), [2]string{"server", "active"}, time.Now())
			want := 0
			if mode == "open" {
				want = 1
			}
			if got := e.f.sentToAgents(); len(got) != want {
				t.Fatalf("restored wake sent %v, want %d", got, want)
			}
			if mode == "quarantined" {
				if _, err := e.s.sendTaskInput(t.Context(), todoNow(e.s, linkstest.AgentReadTask), "Continue", true, nil, false, nil); !errors.Is(err, db.ErrTodoAgentIdentityQuarantined) || len(e.f.sentToAgents()) != 0 {
					t.Fatalf("quarantined task sent to a healthy peer: %v", err)
				}
			}
		})
	}
}

func TestCoreTaskWriteRoutesRequireTheKernel(t *testing.T) {
	e := newTodoEnv(t, nil)
	linkstest.WriteRoutesRequireKernel(t, e.do)
}

func TestCoreTaskCompletionUsesTheActiveWorkConfirmation(t *testing.T) {
	st := repositorystore.New(todoTestDB(t))
	e := newRouteEnv(t, st, false)
	enableCoreTaskReads(t, e.s)
	agent := e.agents[0]
	agent.Loop = closeTestLoop(t, time.Now(), "cron")
	e.d.setSessions("mac", []proto.Session{agent})
	todo := todoNow(e.s, e.todo.ID)
	confirmActiveTaskClose(t, e.s, todo, http.MethodPatch, "/api/v1/todos/"+todo.ID, `{"done":true}`, agent.Title, false)
	w := confirmActiveTaskClose(t, e.s, todo, http.MethodPatch, "/api/v1/tasks/"+todo.ID, `{"done":true}`, agent.Title, true)
	reply := decodeTaskReply[assistantwire.TaskWriteReply](t, w).Task
	row, err := st.GetTodo(t.Context(), todo.ID)
	if err != nil || row.DoneAt == nil || reply.DoneAt.IsZero() || !row.DoneAt.Equal(reply.DoneAt.Truncate(time.Microsecond)) {
		t.Fatalf("completion was not committed after confirmation: %+v, %+v (%v)", reply, row, err)
	}
}

func TestCoreTaskWritesRespectExtensionVisibility(t *testing.T) {
	e, _ := topologyPostgres(t)
	enableCoreTaskReads(t, e.s)
	setSettings(t, e.s, func(v *Settings) { v.Main = "conv1" })
	e.sessions("server", scopeListed()[:2]...)
	hidden, err := e.s.createTaskTodo(t.Context(), "Private task", "", "h0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	visible, err := e.s.createTaskTodo(t.Context(), "Visible task", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	linkstest.ExtensionWriteVisibility(t, hidden.ID, visible.ID, func(method, path, body string) *httptest.ResponseRecorder {
		return e.doAs(roleExtension, method, path, body)
	})
}

func TestCoreTaskDecisionsAndExternalRunsShareLegacyState(t *testing.T) {
	e, _ := topologyPostgres(t)
	enableCoreTaskReads(t, e.s)
	td := e.create("Publish package")
	old, core := "/api/v1/todos/"+td.ID, "/api/v1/tasks/"+td.ID
	type decisionReply struct {
		Decision db.TodoDecisionRow `json:"decision"`
		Inserted bool               `json:"inserted"`
	}
	first := decodeTaskReply[decisionReply](t, e.must(http.MethodPost, old+"/decisions", `{"question":"Destination","choice":"Staging"}`))
	next := decodeTaskReply[decisionReply](t, e.must(http.MethodPost, core+"/decisions", `{"question":"Destination","choice":"Release"}`))
	if !first.Inserted || !next.Inserted || first.Decision.ID == next.Decision.ID {
		t.Fatalf("missing decision write receipts: %+v, %+v", first, next)
	}
	e.must(http.MethodPatch, core+"/decisions/"+next.Decision.ID, fmt.Sprintf(`{"supersedes_id":%q}`, first.Decision.ID))
	legacyDecisions := e.must(http.MethodGet, old+"/decisions", "")
	coreDecisions := e.must(http.MethodGet, core+"/decisions", "")
	if coreDecisions.Body.String() != legacyDecisions.Body.String() ||
		!strings.Contains(coreDecisions.Body.String(), next.Decision.ID) || strings.Contains(coreDecisions.Body.String(), `"choice":"Staging"`) {
		t.Fatalf("decision reports disagree: %s vs %s", coreDecisions.Body, legacyDecisions.Body)
	}
	const running = `{"source":"runner","run_id":"build-1","status":"running","updated_at":"2026-11-26T10:01:00Z"}`
	const waiting = `{"source":"runner","run_id":"build-1","status":"waiting","updated_at":"2026-11-26T10:02:00Z"}`
	created := decodeTaskReply[assistantwire.TaskExternalRunReply](t, e.must(http.MethodPut, core+"/external-run", running))
	e.must(http.MethodPut, old+"/external-run", waiting)
	replayed := decodeTaskReply[assistantwire.TaskExternalRunReply](t, e.must(http.MethodPut, core+"/external-run", waiting))
	if !created.Changed || replayed.Changed || replayed.Task.ExternalRun == nil ||
		replayed.Task.ExternalRun.Status != assistantwire.TaskExternalRunStatusWaiting {
		t.Fatalf("external run receipts: %+v, %+v", created, replayed)
	}
	if w := e.do(http.MethodPut, core+"/external-run", running); w.Code != http.StatusConflict {
		t.Fatalf("stale external status was taken: %d %s", w.Code, w.Body)
	}
	removed := decodeTaskReply[assistantwire.TaskExternalRunReply](t, e.must(http.MethodDelete, core+"/external-run", ""))
	legacy := decodeTaskReply[todoWriteResponse](t, e.must(http.MethodGet, old, ""))
	if !removed.Changed || removed.Task.ExternalRun != nil || legacy.Todo == nil || legacy.Todo.ExternalRun != nil {
		t.Fatalf("external run survived removal: %+v, %+v", removed, legacy.Todo)
	}
}

func TestCoreTaskGateCommandsUsePersistedBlockers(t *testing.T) {
	e, st := topologyPostgres(t)
	enableCoreTaskReads(t, e.s)
	setBlockersTodosV2Flag(t, e.s, false, true)
	upstream, downstream := e.create("Prepare package"), e.create("Publish package")
	path := "/api/v1/tasks/" + downstream.ID + "/gates"
	manual := decodeTaskReply[assistantwire.TaskGateReply](t, e.must(http.MethodPost, path, `{"kind":"manual_wait","target":"approval"}`)).Gate
	dependency := decodeTaskReply[assistantwire.TaskGateReply](t, e.must(http.MethodPost, path,
		fmt.Sprintf(`{"kind":"todo_done","target":%q}`, upstream.ID))).Gate
	if manual.ID == "" || dependency.ID == "" || dependency.EdgeEpoch == 0 {
		t.Fatalf("gates were not bound: %+v, %+v", manual, dependency)
	}
	if w := e.do(http.MethodPost, path+"/"+string(dependency.ID)+"/satisfy", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("manual satisfaction bypassed a prerequisite: %d %s", w.Code, w.Body)
	}
	e.must(http.MethodPost, path+"/"+string(manual.ID)+"/satisfy", "")
	e.must(http.MethodDelete, "/api/v1/todos/"+upstream.ID, "")
	ready, err := e.s.taskTodoReadiness(t.Context(), downstream, PlanTask{TodoID: downstream.ID})
	if err != nil || ready.ready() {
		t.Fatalf("deleted prerequisite released the Task: %+v (%v)", ready, err)
	}
	gates := decodeTaskReply[assistantwire.TaskGatesReply](t, e.must(http.MethodGet, path, "")).Gates
	got := make(map[assistantwire.TodoBlockerID]assistantwire.TaskGateRecord)
	for _, gate := range gates {
		got[gate.ID] = gate
	}
	if got[manual.ID].State != assistantwire.TaskGateSatisfied || got[manual.ID].ResolvedAt.IsZero() ||
		got[dependency.ID].State != assistantwire.TaskGateActive {
		t.Fatalf("unexpected stored gate states: %+v", gates)
	}
	e.must(http.MethodDelete, path+"/"+string(dependency.ID), "")
	rows, err := st.ListTodoBlockersByTodo(t.Context(), downstream.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("persisted gate rows: %+v (%v)", rows, err)
	}
	ready, err = e.s.taskTodoReadiness(t.Context(), downstream, PlanTask{TodoID: downstream.ID})
	if err != nil || !ready.ready() {
		t.Fatalf("explicit gate removal did not release the Task: %+v (%v)", ready, err)
	}
	setBlockersTodosV2Flag(t, e.s, true, false)
	legacyPath := "/api/v1/todos/" + downstream.ID + "/blockers"
	legacy := decodeTaskReply[addTodoBlockerResponse](t, e.must(http.MethodPost, legacyPath, `{"kind":"manual_wait","target_ref":"review"}`))
	e.must(http.MethodPost, path+"/"+string(legacy.Blocker.ID)+"/satisfy", "")
	gates = decodeTaskReply[assistantwire.TaskGatesReply](t, e.must(http.MethodGet, path, "")).Gates
	for _, gate := range gates {
		if gate.ID == legacy.Blocker.ID && gate.State == assistantwire.TaskGateSatisfied {
			return
		}
	}
	t.Fatalf("Core command did not satisfy the legacy gate: %+v", gates)
}

func TestCoreTaskLinkCommandsKeepReferencesOutOfAcceptance(t *testing.T) {
	e, st := topologyPostgres(t)
	enableCoreTaskReads(t, e.s)
	td, other := e.create("Publish draft"), e.create("Other task")
	linkstest.ReferenceCommands(t, e.do, st.TaskLinks(), td.ID, other.ID, func() error {
		prs, issues, _, _, err := e.s.todoLinkedDeliveryRefs(t.Context(), td.ID, "")
		if err != nil || len(prs) != 0 || len(issues) != 0 {
			return fmt.Errorf("delivery references: %v %v (%v)", prs, issues, err)
		}
		return nil
	})
}

func TestCoreTaskLinkDeletionStopsCachedTaskCardRouting(t *testing.T) {
	database := todoTestDB(t)
	e := newRouteEnv(t, repositorystore.New(database), false)
	enableCoreTaskReads(t, e.s)
	cleared := func() bool {
		e.s.todos.mu.RLock()
		defer e.s.todos.mu.RUnlock()
		return linkstest.NoActiveAgents(t, e.s.todos.todos[e.todo.ID].Agents, e.s.todos.activeBySession, e.todo.ID)
	}
	linkstest.CachedDeliveryDeletion(t, e.s, database.TaskLinks(), e.todo.ID, cleared, func() error {
		_, err := e.s.routeToTaskAs(t.Context(), e.todo.Origin, e.todo.ID, "Please continue", "", "", nil)
		return err
	}, func() int {
		e.f.mu.Lock()
		defer e.f.mu.Unlock()
		return len(e.f.agentSent)
	})
}

func TestNodeAliasBindingsReconcileRouting(t *testing.T) {
	database := todoTestDB(t)
	linkstest.PrepareNodeAliasBindings(t, database)
	linkstest.PrepareAgentReads(t, database)
	e := newTodoEnv(t, repositorystore.New(database))
	e.f.setSessions("server", linkstest.NodeAliasSession())
	e.f.mu.Lock()
	e.f.known["h"] = true
	e.f.mu.Unlock()
	indexed := func(mid, sid string) string {
		e.s.todos.mu.RLock()
		defer e.s.todos.mu.RUnlock()
		return e.s.todos.activeBySession[[2]string{mid, sid}]
	}
	linkstest.AgentReadContract(t, database, e.do, e.tool, (treeHost{Service: e.s}).ApplyTodoMemberships, indexed, func() any { return []any{e.s.todoReport(t.Context()), e.s.snapshotTasks(t.Context(), "")} })
	linkstest.NodeAliasBindings(t, database, e.s, func() { enableCoreTaskReads(t, e.s) }, indexed, func(id string) error {
		_, err := e.s.sendTaskInput(t.Context(), todoNow(e.s, id), "Please continue", false, nil, false, nil)
		return err
	}, func() int {
		e.f.mu.Lock()
		defer e.f.mu.Unlock()
		return len(e.f.agentSent)
	})
}
