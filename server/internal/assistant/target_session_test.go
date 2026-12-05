package assistant

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
)

func TestResolveTargetSessionForEveryDelivery(t *testing.T) {
	ctx := t.Context()
	f := newFakeHub().withMachine()
	st := &memStore{}
	if err := st.PutSetting(ctx, settingsKey, Settings{Main: "main", MainMachineID: "server", Leaders: []string{"general"}}); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Hub: f, Store: func() Store { return st }})
	var parent, child assistantwire.ProjectRecord
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"work","name":"Work"}`, 201, &parent)
	projectTreeRequest(t, s, http.MethodPost, "/api/v1/projects", `{"id":"stage","name":"Stage","parent_id":"work"}`, 201, &child)
	store := s.projectStore()
	setGeneral := func(id string) {
		t.Helper()
		if err := store.SaveProjectRouting(ctx, projects.TestHookTreeRoutingSettingsKey, id, projects.SessionRoutingConfig{}, false, false,
			func(_ []assistantwire.ProjectRecord, rules assistantwire.ProjectRuleset) ([]assistantwire.ProjectRecord, []assistantwire.ProjectRule, error) {
				return nil, rules.Rules, nil
			}); err != nil {
			t.Fatal(err)
		}
	}
	file := func(kind, id, state string, project assistantwire.ProjectID) {
		t.Helper()
		subject := testProjectSubject(t, kind, id)
		if _, err := store.AssignProject(ctx, subject.Filing(assistantwire.ProjectAssignment{
			ProjectID: project, State: state, Source: "user", UpdatedAt: time.Now(),
		}), "owner", projectadapt.Apply); err != nil {
			t.Fatal(err)
		}
	}
	file("session", runtimeListID("server", "worker"), "assigned", child.ID)
	file("session", runtimeListID("server", "outside"), "held_out", "")
	file("todo", "task", "assigned", child.ID)
	file("inbox_item", "item", "assigned", child.ID)

	for _, tc := range []struct {
		name string
		in   deliverySubject
	}{
		{"inbox message", deliverySubject{Kind: deliveryInbox, InboxID: "item"}},
		{"card", deliverySubject{Kind: deliveryCard, Source: SessionRef{MachineID: "server", SessionID: "worker"}, Review: true}},
		{"report", deliverySubject{Kind: deliveryReport, Source: SessionRef{MachineID: "server", SessionID: "worker"}}},
		{"to-do supervision", superviseDeliverySubject(superviseSignal{Kind: sigReport, Todo: "task"})},
		{"reply reminder", deliverySubject{Kind: deliveryReplyReminder, Source: SessionRef{MachineID: "server", SessionID: "worker"}, Review: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setGeneral("general")
			target, err := s.resolveTargetSession(ctx, tc.in, false)
			if err != nil || target.Direction != child.MasterDirectionID.String() || target.Project.ProjectID != child.ID {
				t.Fatalf("nearest project's leader: %+v, %v", target, err)
			}
			outside := tc.in
			outside.Source = SessionRef{MachineID: "server", SessionID: "outside"}
			outside.InboxID, outside.TodoID = "", ""
			target, err = s.resolveTargetSession(ctx, outside, false)
			if err != nil || target.Direction != "general" || target.SessionID != "general" {
				t.Fatalf("held-out target: %+v, %v", target, err)
			}
			setGeneral("")
			target, err = s.resolveTargetSession(ctx, outside, false)
			if err != nil || target.SessionID != "main" {
				t.Fatalf("main fallback: %+v, %v", target, err)
			}
		})
	}
	if f.sent() != 0 {
		t.Fatalf("preview sent %d device calls", f.sent())
	}
}

// Delivery boundaries select a destination through the shared router. Explicit
// recipients of a replay or an owner-selected handoff already have an address.
func TestDeliveryPathsUseTargetSessionResolver(t *testing.T) {
	boundaries := map[string][]string{
		"inbox_handoff.go":        {"sendHandoff"},
		"ask_route.go":            {"askLadder"},
		"internal_card.go":        {"internalReviewer"},
		"card_nonowner_route.go":  {"nonOwnerCardTarget", "scheduleFailureTarget"},
		"projects_runtime.go":     {"deliverProjectReport"},
		"agent_control.go":        {"reportToSupervisor"},
		"session_tree_runtime.go": {"publishSessionTreeReport"},
		"supervise_digest.go":     {"routeTo"},
		"supervise_leader.go":     {"digestTarget"},
		"supervise_queue.go":      {"recheckDigestTarget"},
		"agents_reply.go":         {"remindReply"},
		"park_closeout.go":        {"automaticParkSummaryTo"},
	}
	for file, names := range boundaries {
		src, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			var found, routed bool
			for _, decl := range src.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Name.Name != name {
					continue
				}
				found = true
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					method, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					switch method.Sel.Name {
					case "resolveTargetSession":
						routed = true
					case "ResolveSessionRoute", "UnsortedProjectManager", "projectReportDestination", "projectManagerHandback",
						"effectiveSupervisor", "cardSupervisor", "digestTo", "digestConversation", "targetConversation",
						"supervisorAboveTask", "ownSupervisor", "startBackground", "wakeUnsortedLeader", "directionSnapshot":
						t.Errorf("%s: %s bypasses resolveTargetSession via %s", file, name, method.Sel.Name)
					}
					return true
				})
			}
			if !found || !routed {
				t.Errorf("%s: %s must call resolveTargetSession", file, name)
			}
		}
	}
}
