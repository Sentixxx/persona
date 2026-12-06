package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/references"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func pipelineRecordLeader(t *testing.T, s *Service, ctx context.Context, id string, row proto.Session, pin *leaderLaunchPin) error {
	t.Helper()
	s.directions.mu.Lock()
	if !s.directionsLocked(ctx) {
		s.directions.mu.Unlock()
		t.Fatal("directions unavailable")
	}
	if s.directions.m[id] == nil {
		s.directions.m[id] = &direction{MachineID: "server"}
	}
	s.directions.mu.Unlock()
	return s.recordLeaderSession(ctx, id, row, pin)
}

func TestLeaderAssistantCrossMachineConversations(t *testing.T) {
	s, f := newQuietService(t)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"project-direction"} })
	if err := pipelineRecordLeader(t, s, ctx, "project-direction", proto.Session{MachineID: "box", SessionID: "native-leader"}, nil); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.known["native-leader"] = true
	f.mu.Unlock()
	// A node's row cannot redirect delivery by claiming another machine.
	f.setSessions("box", proto.Session{MachineID: "server", SessionID: "native-leader", Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "box", SessionID: "private-space", Assistant: true, Space: "private"})
	for _, tc := range []struct{ fromMachine, from, toMachine, to string }{
		{"server", "conv1", "box", "native-leader"},
		{"box", "native-leader", "server", "conv1"},
	} {
		t.Run(tc.from, func(t *testing.T) {
			caller := withToolCaller(ctx, tc.fromMachine, tc.from)
			if space, ok := s.selfSpace(caller, tc.from); !ok || space != "" {
				t.Fatalf("selfSpace = %q, %v", space, ok)
			}
			list, err := s.toolConversationsList(caller, tc.from, nil)
			if err != nil || !strings.Contains(list, tc.to) || strings.Contains(list, "private-space") {
				t.Fatalf("list = %s, %v", list, err)
			}
			for _, id := range []string{tc.to, tc.toMachine + "/" + tc.to} {
				c, err := s.ownSpaceConversation(caller, tc.from, id)
				if err != nil || c.MachineID != tc.toMachine || c.SessionID != tc.to {
					t.Fatalf("target %s = %+v, %v", id, c, err)
				}
			}
			raw, _ := json.Marshal(map[string]any{"id": tc.to, "text": "Status update", "wake": false})
			if _, err := s.toolConversationSend(caller, tc.from, raw); err != nil {
				t.Fatal(err)
			}
			s.relays.mu.Lock()
			queued := append([]relayMsg(nil), s.relays.st.Later[tc.to]...)
			s.relays.mu.Unlock()
			if len(queued) != 1 || queued[0].FromMachine != tc.fromMachine {
				t.Fatalf("queued = %+v", queued)
			}
			raw, _ = json.Marshal(map[string]any{"id": tc.to, "text": "Wake with the status update"})
			if _, err := s.toolConversationSend(caller, tc.from, raw); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			delivered := false
			for _, call := range f.calls {
				if call.Device != tc.toMachine || call.Method != DeviceAssistantSend {
					continue
				}
				var params struct {
					Session string `json:"session_id"`
				}
				if json.Unmarshal(call.Params, &params) == nil && params.Session == tc.to {
					delivered = true
				}
			}
			f.mu.Unlock()
			if !delivered {
				t.Fatalf("no send reached %s/%s", tc.toMachine, tc.to)
			}
		})
	}
	if c, err := s.ownSpaceConversation(ctx, "conv1", "project-direction"); err != nil || c.SessionID != "native-leader" {
		t.Fatalf("stable target = %+v, %v", c, err)
	}
	if space, ok := s.selfSpace(ctx, "project-direction"); !ok || space != "" {
		t.Fatalf("stable leader space = %q, %v", space, ok)
	}
	// The node's attested caller directory must also work before its session is listed.
	caller := withNodeCallerCwd(withToolCaller(ctx, "box", "new-caller"), "box", "new-caller", "/tmp/project")
	if _, ok := s.selfSpace(caller, "new-caller"); !ok {
		t.Fatal("cross-machine launch-directory evidence was ignored")
	}
}

func TestLeaderAssistantIdentityReviewRoutingHold(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"stable-leader"} })
	if err := pipelineRecordLeader(t, s, ctx, "stable-leader", proto.Session{MachineID: "box", SessionID: "native-leader"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"stable-leader", "native-leader"}, {"native-leader", "stable-leader"}} {
		todo := Todo{ID: "task", Origin: "conv1", Supervision: &Supervision{Supervisor: pair[0], SupervisorSource: "explicit"}}
		if got := s.effectiveSupervisor(ctx, s.settings(ctx), todo); got != "stable-leader" {
			t.Fatalf("effective supervisor = %s for %v", got, pair)
		}
		if !s.canReviewLedger(ctx, pair[1], todo, todo.Supervision) {
			t.Fatalf("review denied for %v", pair)
		}
		if err := othersTask(proto.Session{}, s.supervisorTask(todo), s.supervisorID(pair[1])); err != nil {
			t.Fatalf("task-control ownership denied for %v: %v", pair, err)
		}
		if !s.startRemedyAllowed(ctx, pair[1], todo) {
			t.Fatalf("start remedy denied for %v", pair)
		}
		if s.canReviewLedger(ctx, "unrelated", todo, todo.Supervision) {
			t.Fatal("unrelated reviewer admitted")
		}

		now := time.Now()
		p := &pending{ix: proto.Interaction{SessionID: "worker", ExpiresAt: now.Add(time.Hour)}, route: &askRoute{todo: "task", ladder: []string{pair[0]}, held: now}}
		msg := relayMsg{CardRouted: true, At: now}
		if !s.pendingCardWakeAt(msg, p, pair[1], now) || s.pendingCardWakeAt(msg, p, "unrelated", now) {
			t.Fatalf("card wake identity check failed for %v", pair)
		}
		s.fleet.mu.Lock()
		s.ixMapLocked()["card"] = p
		s.fleet.mu.Unlock()
		if id, ok := s.routedTo("card", pair[1], false); !ok || id != "task" {
			t.Fatalf("route denied for %v", pair)
		}
		if _, ok := s.routedTo("card", "unrelated", false); ok {
			t.Fatal("unrelated route admitted")
		}
	}
	if got := s.supervisionHoldKey(ctx, "native-leader"); got != "stable-leader" {
		t.Fatalf("hold key = %s", got)
	}
}

func TestLeaderAssistantIdentityProgress(t *testing.T) {
	e := directionEnv(t, &memStore{})
	e.leaders("stable-leader")
	e.syncLeaders()
	if err := pipelineRecordLeader(t, e.s, t.Context(), "stable-leader", proto.Session{MachineID: "box", SessionID: "native-leader"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.toolLeaderProgress(t.Context(), "native-leader", json.RawMessage(`{"reached":"Regression verified"}`)); err != nil {
		t.Fatal(err)
	}
	d, ok, _ := e.s.directionSnapshot(t.Context(), "stable-leader")
	if !ok || d.Progress == nil || d.Progress.Reached != "Regression verified" {
		t.Fatalf("stable progress = %+v", d)
	}
	e.s.directions.mu.Lock()
	_, duplicate := e.s.directions.m["native-leader"]
	e.s.directions.mu.Unlock()
	if duplicate {
		t.Fatal("progress created a second direction")
	}
}

func TestLeaderAssistantIdentityAskEscalation(t *testing.T) {
	for _, standalone := range []bool{false, true} {
		t.Run(fmt.Sprint(standalone), func(t *testing.T) {
			s, _ := newQuietService(t)
			ctx := t.Context()
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"stable-leader"} })
			if err := pipelineRecordLeader(t, s, ctx, "stable-leader", proto.Session{MachineID: "box", SessionID: "native-leader"}, nil); err != nil {
				t.Fatal(err)
			}
			todoID := "task"
			if standalone {
				todoID = ""
			} else {
				seedReferenceTestTodos(s, Todo{ID: todoID, Origin: "conv1", Supervision: &Supervision{Supervisor: "stable-leader", SupervisorSource: "explicit"}})
			}
			ix := proto.Interaction{ID: "card", Kind: proto.IxPermission, MachineID: "box", SessionID: "worker", ExpiresAt: time.Now().Add(time.Hour)}
			s.fleet.mu.Lock()
			s.ixMapLocked()[ix.ID] = &pending{ix: ix, route: &askRoute{todo: todoID, machine: "box", ladder: []string{"stable-leader"}}}
			s.fleet.mu.Unlock()
			args := map[string]string{"todo_id": todoID, "interaction_id": ix.ID, "reason": "Owner decision required", "recommend": "Review the request", "why_owner": whyAcceptance}
			if standalone {
				delete(args, "todo_id")
			} else {
				delete(args, "interaction_id")
			}
			raw, _ := json.Marshal(args)
			if _, err := s.toolAskEscalate(ctx, "unrelated", raw); err == nil {
				t.Fatal("unrelated escalation admitted")
			}
			if _, err := s.toolAskEscalate(ctx, "native-leader", raw); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLeaderAssistantRungAccessUsesRecipientMachine(t *testing.T) {
	s, f := newQuietService(t)
	ctx := t.Context()
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "rung", Assistant: true})
	referenceTestRoot(t, s, "server", "root")
	referenceTestChild(t, s, "server", "root", "box", "rung")
	referenceTestChild(t, s, "server", "root", "server", "sibling")
	referenceTestChild(t, s, "box", "rung", "server", "child")
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"stable-rung"} })
	if err := pipelineRecordLeader(t, s, ctx, "stable-rung", proto.Session{MachineID: "box", SessionID: "rung"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{proto.IxPermission, proto.IxPlan, proto.IxQuestion} {
		for _, source := range []string{"sibling", "child"} {
			ix := proto.Interaction{Kind: kind, MachineID: "server", SessionID: source}
			got := s.questionRungAccess(ctx, ix, "server", []string{"stable-rung", "box/rung"})
			want := source == "child"
			if len(got) != 2 || got[0] != want || got[1] != want {
				t.Fatalf("%s from %s: %v, want %v", kind, source, got, want)
			}
		}
	}
}

func TestLeaderAssistantEscalateToMainLogsDenial(t *testing.T) {
	var logs []string
	s := New(Options{Hub: newFakeHub(), Logf: func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) }})
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.Main = "main"; v.MachineID = "server" })
	referenceTestRoot(t, s, "server", "root")
	referenceTestChild(t, s, "server", "root", "server", "sender")
	referenceTestChild(t, s, "server", "root", "server", "main")
	s.escalateToMain(withToolCaller(ctx, "server", "sender"), Todo{ID: "task"}, 3, "Owner input", "Review")
	if len(logs) == 0 || !strings.Contains(strings.Join(logs, "\n"), "escalateToMain: task task round 3") {
		t.Fatalf("missing denial log: %v", logs)
	}
}

type pipelineFailReferences struct {
	memStore
	references.Store
}

func (*pipelineFailReferences) SessionTreeReferenceRules(context.Context, sessiontree.NodeKey, ...string) ([]proto.SessionTreeNode, []sessiontree.NodeKey, []sessiontree.NodeKey, error) {
	return nil, nil, nil, errors.New("reference store unavailable")
}

func TestLeaderAssistantEscalateToMainLogsStoreError(t *testing.T) {
	var logs []string
	st := &pipelineFailReferences{}
	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }, Logf: func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) }})
	setSettings(t, s, func(v *Settings) { v.Main = "main"; v.MachineID = "server" })
	s.escalateToMain(withToolCaller(t.Context(), "box", "sender"), Todo{ID: "task"}, 2, "Owner input", "Review")
	if got := strings.Join(logs, "\n"); !strings.Contains(got, "escalateToMain: task task round 2") || !strings.Contains(got, "reference store unavailable") {
		t.Fatalf("missing store-error log: %s", got)
	}
}

func TestLeaderAssistantCrossMachineOwnedFollowUp(t *testing.T) {
	s, f := newQuietService(t)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"stable-leader"} })
	if err := pipelineRecordLeader(t, s, ctx, "stable-leader", proto.Session{MachineID: "box", SessionID: "native-leader"}, nil); err != nil {
		t.Fatal(err)
	}
	worker := proto.Session{MachineID: "box", SessionID: "worker", Status: proto.StatusWorking}
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "native-leader", Assistant: true}, worker)
	seedReferenceTestTodos(s, Todo{ID: "task", Origin: "conv1", Supervision: &Supervision{Supervisor: "stable-leader", SupervisorSource: "explicit"}, Agents: []TodoAgent{{MachineID: "box", SessionID: "worker"}}})
	if !s.ownedAgentFollowUp(ctx, "box", "native-leader", Device{ID: "box"}, worker) {
		t.Fatal("remote leader could not follow up its assigned worker")
	}
	if s.ownedAgentFollowUp(ctx, "server", "native-leader", Device{ID: "box"}, worker) {
		t.Fatal("a different caller machine was accepted for the leader")
	}
}

func TestLeaderAssistantAssignmentsUseStableDirection(t *testing.T) {
	s, f := newQuietService(t)
	ctx := t.Context()
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"stable-leader"} })
	if err := pipelineRecordLeader(t, s, ctx, "stable-leader", proto.Session{MachineID: "box", SessionID: "native-leader"}, nil); err != nil {
		t.Fatal(err)
	}
	f.setSessions("box", proto.Session{MachineID: "box", SessionID: "native-leader", Assistant: true, Agent: "claude"})
	if got, err := s.planTaskSupervisor(ctx, "native-leader", PlanTask{Supervisor: "native-leader"}); err != nil || got != "stable-leader" {
		t.Fatalf("planned supervisor = %s, %v", got, err)
	}
	seedReferenceTestTodos(s, Todo{ID: "task", Origin: "conv1"})
	if err := s.superviseTodo(ctx, "task", "native-leader", []string{"Verify delivery"}, 10, "explicit"); err != nil {
		t.Fatal(err)
	}
	if got := todoNow(s, "task"); got.Supervision == nil || got.Supervision.Supervisor != "stable-leader" {
		t.Fatalf("stored supervision = %+v", got.Supervision)
	}
	s.supervise.routingMu.Lock()
	moved, blocked, err := s.transferTaskLocked(ctx, todoNow(s, "task"), "native-leader", "native-leader")
	s.supervise.routingMu.Unlock()
	if err != nil || blocked != "" || moved.Supervision == nil || moved.Supervision.Supervisor != "stable-leader" {
		t.Fatalf("native transfer: blocked=%q err=%v supervision=%+v", blocked, err, moved.Supervision)
	}
	s.directions.mu.Lock()
	s.directions.m["stable-leader"].Outside = &directionOutside{MachineID: "box", SessionID: "external-reporter"}
	s.directions.mu.Unlock()
	if err := s.validateSupervisorLead(ctx, "native-leader"); err == nil {
		t.Fatal("a native alias bypassed the reporting-only supervisor restriction")
	}
}

func TestLeaderAssistantStandaloneMultiTierEscalation(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := t.Context()
	// Configure an explicit project escalation target from lead1 -> conv1 (main).
	setSettings(t, e.s, func(v *Settings) {
		v.Main = "conv1"
		v.Leaders = []string{"lead1"}
	})
	if err := e.s.store().PutSetting(ctx, "assistant.session_routing", projects.SessionRoutingConfig{
		MasterEscalations: map[string][]string{"lead1": {"conv1"}},
	}); err != nil {
		t.Fatal(err)
	}
	e.s.invalidateSessionRouting()

	ix := proto.Interaction{
		ID:        "work_tier_standalone",
		MachineID: "mac",
		SessionID: "worker-1",
		Kind:      proto.IxQuestion,
		Questions: []proto.Question{{
			Question: "Push local core branch to origin/core?",
			Options:  []proto.QuestionOption{{Label: "Push now"}, {Label: "Hold"}},
		}},
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(time.Hour),
	}
	e.f.withQueue(ix)
	now := time.Now()
	e.s.fleet.mu.Lock()
	e.s.ixMapLocked()[ix.ID] = &pending{
		ix: ix,
		route: &askRoute{
			machine:         "server",
			ladder:          []string{"lead1"},
			routedAt:        now,
			since:           now,
			held:            now,
			standaloneUntil: ix.ExpiresAt,
		},
	}
	e.s.fleet.mu.Unlock()

	// L1 leader escalates: must be intercepted and routed to L0 main (conv1), NOT pushed to owner yet.
	res, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{
		"interaction_id": ix.ID,
		"reason":         "Need main review before pushing core",
		"recommend":      "Push now",
		"why_owner":      "priority",
	})
	if err != nil {
		t.Fatalf("L1 standalone escalate failed: %v", err)
	}
	if !strings.Contains(res, "conv1") {
		t.Fatalf("L1 escalate response should name next tier conv1, got: %s", res)
	}
	if got := e.pushesOf(ix.ID); got != 0 {
		t.Fatalf("L1 standalone escalate pushed directly to owner (%d times), want 0", got)
	}
	e.s.fleet.mu.Lock()
	p := e.s.fleet.interactions[ix.ID]
	if p == nil || p.told || p.handedToOwner || p.route == nil || p.route.at() != "conv1" {
		e.s.fleet.mu.Unlock()
		t.Fatalf("card route after L1 escalate = %+v", p)
	}
	e.s.fleet.mu.Unlock()

	msg := e.noticeWith("conv1", ix.ID)
	for _, want := range []string{"Need main review before pushing core", "Push now", "lead1"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("main assistant escalation notice missing %q:\n%s", want, msg)
		}
	}
	if evs := workEventsOf(e.s, "ask_escalated_tier"); len(evs) != 1 {
		t.Fatalf("ask_escalated_tier events = %d, want 1", len(evs))
	}

	// L0 main escalates: top tier hands off to owner and sends push.
	res2, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{
		"interaction_id": ix.ID,
		"reason":         "Confirmed owner priority decision required",
		"recommend":      "Push now",
		"why_owner":      "priority",
	})
	if err != nil {
		t.Fatalf("L0 main standalone escalate failed: %v", err)
	}
	if !strings.Contains(res2, "The user is asked now") {
		t.Fatalf("L0 escalate response = %q", res2)
	}
	waitFor(t, "owner push after main escalate", func() bool { return e.pushesOf(ix.ID) == 1 })
}

func TestLeaderAssistantTodoExplicitEscalationTargetsIntercept(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ctx := t.Context()
	if err := e.s.store().PutSetting(ctx, "assistant.session_routing", projects.SessionRoutingConfig{
		MasterEscalations: map[string][]string{"lead1": {"conv1"}},
	}); err != nil {
		t.Fatal(err)
	}
	e.s.invalidateSessionRouting()

	ix := askPermission("ix_todo_tier", "worker-1")
	e.raise(ix)
	_ = e.noticeWith("lead1", "interaction_id=ix_todo_tier")

	res, err := runJSON(t, e.s, "lead1", "ask_escalate", map[string]any{
		"todo_id":   e.todo.ID,
		"reason":    "Need chief-of-staff review first",
		"recommend": "Allow",
	})
	if err != nil {
		t.Fatalf("L1 todo escalate failed: %v", err)
	}
	if !strings.Contains(res, "conv1") {
		t.Fatalf("L1 todo escalate response should name conv1, got: %s", res)
	}
	if got := e.pushesOf(ix.ID); got != 0 {
		t.Fatalf("L1 todo escalate with explicit escalation_targets pushed directly to owner (%d times)", got)
	}
	e.s.fleet.mu.Lock()
	p := e.s.fleet.interactions[ix.ID]
	if p == nil || p.told || p.route == nil || p.route.at() != "conv1" {
		e.s.fleet.mu.Unlock()
		t.Fatalf("todo card route after L1 escalate = %+v", p)
	}
	e.s.fleet.mu.Unlock()

	_ = e.noticeWith("conv1", "interaction_id=ix_todo_tier")
	if _, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{
		"todo_id":   e.todo.ID,
		"reason":    "Escalating to owner",
		"recommend": "Allow",
	}); err != nil {
		t.Fatalf("L0 main todo escalate failed: %v", err)
	}
	waitFor(t, "owner push after main todo escalate", func() bool { return e.pushesOf(ix.ID) == 1 })
}
