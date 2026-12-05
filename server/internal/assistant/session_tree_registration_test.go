package assistant

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sessiontreecomp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

func TestSessionTreeRegistrationUsesRecordedRelationships(t *testing.T) {
	ctx := t.Context()
	s := New(Options{})
	s.todos.todos = map[string]*Todo{
		"review": {Supervision: &Supervision{Supervisor: "lead"}, Agents: []TodoAgent{{MachineID: "box", SessionID: "supervised"}}},
	}
	s.recordSubagentLink("remote", "fleet-link", "box", "lead", proto.SubagentOriginSpawned)
	s.recordSubagentLink("remote", "a2a", "box", "lead", proto.SubagentOriginA2A)
	s.recordSubagentLink("remote", "dispatch", "box", "lead", proto.SubagentOriginDispatch)
	s.recordSubagentLink("remote", "task-spawn", "box", "lead", proto.SubagentOriginSpawned)
	herdr := proto.Session{MachineID: "box", SessionID: "reviewer"}
	herdr.SetParentAgentID("worker")
	herdr.SetFold("lead", "", "", nil)
	native := proto.Session{MachineID: "remote", SessionID: "native", ParentSessionID: "lead"}
	native.SetSubagentProvenance("box", "", proto.SubagentOriginSpawned)
	rows := []proto.Session{
		{MachineID: "box", SessionID: "unknown", ParentSessionID: "missing"},
		{MachineID: "box", SessionID: "standalone", Cwd: "/work"},
		{MachineID: "box", SessionID: "lead", Cwd: "/work"},
		{MachineID: "box", SessionID: "worker", ParentSessionID: "lead"},
		{MachineID: "box", SessionID: "supervised"}, {MachineID: "remote", SessionID: "fleet-link"},
		{MachineID: "remote", SessionID: "a2a"}, {MachineID: "remote", SessionID: "dispatch"},
		{MachineID: "remote", SessionID: "task-spawn"}, native, herdr,
	}
	if err := s.initializeProjectTree(ctx); err != nil {
		t.Fatal(err)
	}
	main, err := s.projectStore().ProjectTreeRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.registerSessionTreeRows(ctx, rows); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]sessiontree.NodeKey{
		"unknown": main, "standalone": main, "lead": main,
		"reviewer": {MachineID: "box", SessionID: "worker"},
	}
	lead := sessiontree.NodeKey{MachineID: "box", SessionID: "lead"}
	for _, row := range rows {
		parent := want[row.SessionID]
		if parent.SessionID == "" {
			parent = lead
		}
		node, err := s.projectSessionNode(ctx, row.MachineID, row.SessionID)
		if err != nil || node == nil || !node.Observed || node.ResumeHandle != "" ||
			node.ParentMachineID != parent.MachineID || node.ParentSessionID != parent.SessionID {
			t.Fatalf("%s: want passive node under %+v, got %+v (%v)", row.SessionID, parent, node, err)
		}
	}
	if node, err := s.projectSessionNode(ctx, "box", "missing"); err != nil || node != nil {
		t.Fatalf("registered an unseen parent: %+v, %v", node, err)
	}
}

func TestSessionTreeRegistrationAndSortAllUseStructuralRoots(t *testing.T) {
	ctx := t.Context()
	s := New(Options{})
	st := s.projectStore()
	if _, err := st.CreateProject(ctx, assistantwire.ProjectRecord{ProjectSpec: assistantwire.ProjectSpec{
		ID: "core", Name: "Core", Status: "active",
	}}); err != nil {
		t.Fatal(err)
	}
	installTestProjectRule(t, s, "core", "session", assistantwire.ProjectRuleConditions{
		Folders: []assistantwire.ProjectFolder{{MachineID: "*", Pattern: "~/persona-core"}},
	})
	rows := []proto.Session{
		{MachineID: "box", SessionID: "project-root", Cwd: "~/persona-core"},
		{MachineID: "box", SessionID: "child", ParentSessionID: "project-root", Cwd: "~/persona-core"},
		{MachineID: "box", SessionID: "held-out", Cwd: "~/persona-core"},
		{MachineID: "box", SessionID: "held-child", ParentSessionID: "held-out", Cwd: "~/persona-core"},
	}
	if err := s.registerSessionTreeRows(ctx, rows); err != nil {
		t.Fatal(err)
	}
	held := testProjectSubject(t, "session", runtimeListID("box", "held-out"))
	locked, err := st.AssignProject(ctx, held.Filing(assistantwire.ProjectAssignment{
		State: "held_out", Source: "user", UpdatedAt: time.Now().UTC(),
	}), "owner", projectadapt.Apply)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := s.projects().TestHookSortAllProjects(ctx, true)
	if err != nil || preview.Moved != 1 || preview.Moves[0].To != "core" ||
		preview.Moves[0].SubjectID != assistantwire.ProjectSubjectID(runtimeListID("box", "project-root")) {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	if got := len(s.projects().TestHookBookEvents()); got != 1 {
		t.Fatalf("dry run wrote %d additional events", got-1)
	}
	applied, err := s.projects().TestHookSortAllProjects(ctx, false)
	if err != nil || !reflect.DeepEqual(applied, preview) {
		t.Fatalf("apply = %+v, %v; preview = %+v", applied, err, preview)
	}
	if again, err := s.projects().TestHookSortAllProjects(ctx, false); err != nil || again.Moved != 0 || len(s.projects().TestHookBookEvents()) != 2 {
		t.Fatalf("retry = %+v, %v; events = %d", again, err, len(s.projects().TestHookBookEvents()))
	}
	if after, err := st.GetProjectAssignment(ctx, held); err != nil || !reflect.DeepEqual(locked.Assignment, after) {
		t.Fatalf("hold-out changed: %+v, %v", after, err)
	}
	for id, path := range map[string]string{"child": "ancestor", "held-child": "held_out"} {
		subject := testProjectSubject(t, "session", runtimeListID("box", id))
		if _, err := st.GetProjectAssignment(ctx, subject); !errors.Is(err, db.ErrProjectNotFound) {
			t.Fatalf("descendant %s was filed directly: %v", id, err)
		}
		if got, err := s.effectiveProject(ctx, st, subject, assistantwire.ProjectAssignment{}); err != nil || got == nil || got.Path != path {
			t.Fatalf("%s effective = %+v, %v", id, got, err)
		}
	}
	unsorted, err := s.projects().TestHookUnsortedProjects(ctx, "session", [2]string{}, 10)
	if err != nil || len(unsorted) != 1 || unsorted[0].State != "held_out" || len(unsorted[0].Children) != 1 ||
		unsorted[0].Children[0].SubjectID != assistantwire.ProjectSubjectID(runtimeListID("box", "held-child")) {
		t.Fatalf("Unsorted = %+v, %v", unsorted, err)
	}
}

func TestSessionTreeRegistrationBackfillIsIdempotent(t *testing.T) {
	ctx := t.Context()
	store := &memStore{}
	s := New(Options{Store: func() Store { return store }})
	if err := store.PutSetting(ctx, agentArchivesKey, map[string]agentArchive{
		runtimeListID("box", "archive"): {Archived: true, Session: proto.Session{MachineID: "box", SessionID: "archive"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.sessionTree().TestHookBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	before, err := s.projectSessionNode(ctx, "box", "archive")
	if err != nil || before == nil || !before.Observed {
		t.Fatalf("archived node = %+v, %v", before, err)
	}
	var done bool
	if _, err := store.Setting(ctx, sessiontreecomp.TestHookBackfillMarker, &done); err != nil || !done {
		t.Fatalf("backfill marker = %t, %v", done, err)
	}
	if err := s.sessionTree().TestHookBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := s.projectSessionNode(ctx, "box", "archive")
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("backfill rewrote node: %+v, %v", after, err)
	}
}

func TestSessionTreeRegistrationHasOneObservationWriter(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
			continue
		}
		set := token.NewFileSet()
		tree, err := parser.ParseFile(set, file.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "RegisterObservedSession" && file.Name() != "session_tree_wire.go" {
				t.Errorf("%s bypasses the session parent resolution", set.Position(sel.Pos()))
			}
			return true
		})
	}
	compFiles, err := os.ReadDir("sessiontreecomp")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range compFiles {
		if !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
			continue
		}
		set := token.NewFileSet()
		tree, err := parser.ParseFile(set, "sessiontreecomp/"+file.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if ok && sel.Sel.Name == "RegisterObservedSession" && file.Name() != "session_tree_registration.go" {
				t.Errorf("%s bypasses the session parent resolution", set.Position(sel.Pos()))
			}
			return true
		})
	}
}

func TestProjectSortAllIsOwnerOnly(t *testing.T) {
	s := New(Options{})
	for _, tc := range []struct {
		role string
		code int
	}{{roleExtension, 403}, {roleFull, 200}} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/projects/sort-all", strings.NewReader(`{"dry_run":true}`))
		r.Header.Set(RoleHeader, tc.role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("role %q, got %d: %s", tc.role, w.Code, w.Body.String())
		}
	}
}
