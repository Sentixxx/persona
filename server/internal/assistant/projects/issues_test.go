//go:build !persona_without_projects && !persona_core_only

package projects_test

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/projects"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/db"
	_ "github.com/nwverse/persona/server/internal/modules/all"
	"github.com/nwverse/persona/server/internal/proto"
)

type testIssue struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	ProjectID string `json:"project_id"`
	Status    string `json:"status"`
}

func readIssue(t *testing.T, raw []byte) testIssue {
	t.Helper()
	var res struct {
		Issue testIssue `json:"issue"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if res.Issue.ID == "" {
		t.Fatalf("missing issue in %s", raw)
	}
	return res.Issue
}

func readWorkspaceIssues(t *testing.T, raw []byte) []testIssue {
	t.Helper()
	var ws struct {
		Issues []testIssue `json:"issues"`
	}
	if err := json.Unmarshal(raw, &ws); err != nil {
		t.Fatal(err)
	}
	return ws.Issues
}

func TestProjectIssueWorkspaceLifecycle(t *testing.T) {
	s := assistant.New(assistant.Options{Hub: projectHub{}})
	todoRequest(t, s, "POST", "/api/v1/projects", `{"id":"alpha","name":"Alpha"}`)
	personal := createProjectTodo(t, s, `{"title":"Personal checklist entry","item_type":"personal"}`)
	issue := readIssue(t, todoRequest(t, s, "POST", "/api/v1/projects/alpha/issues", `{"title":"Fix the regression","done_when":["Tests pass"]}`))
	if issue.ProjectID != "alpha" || issue.Status != "backlog" {
		t.Fatalf("Issue = %+v", issue)
	}
	path := "/api/v1/projects/alpha/issues/" + issue.ID
	finished := readIssue(t, todoRequest(t, s, "PATCH", path, `{"done":true}`))
	if finished.Status != "done" {
		t.Fatalf("canonical completion = %+v", finished)
	}
	workspace := readWorkspaceIssues(t, todoRequest(t, s, "GET", "/api/v1/projects/alpha/workspace", ""))
	if len(workspace) != 1 || workspace[0].ID != issue.ID {
		t.Fatalf("workspace issues = %+v", workspace)
	}
	unfiled := readWorkspaceIssues(t, todoRequest(t, s, "GET", "/api/v1/projects/general/workspace", ""))
	if slices.ContainsFunc(unfiled, func(issue testIssue) bool { return issue.ID == personal.ID }) {
		t.Fatalf("personal checklist entry appeared in Unfiled: %+v", unfiled)
	}
}

func TestPersonalTodoFilesIntoProjectInPlace(t *testing.T) {
	s := assistant.New(assistant.Options{Hub: projectHub{}})
	todoRequest(t, s, "POST", "/api/v1/projects", `{"id":"planning","name":"Planning"}`)
	personal := createProjectTodo(t, s, `{"title":"Renew registration","item_type":"personal","due_date":"2099-01-01"}`)
	other := createProjectTodo(t, s, `{"title":"Pick up mail","item_type":"personal"}`)
	get := func() []json.RawMessage {
		return todoReadRows(t, todoRequest(t, s, "GET", "/api/v1/todos?item_type=personal", ""))
	}
	if list := get(); len(list) != 2 || !slices.ContainsFunc(list, func(row json.RawMessage) bool {
		var member struct {
			ID   string
			Type string `json:"item_type"`
			Due  string `json:"due_group"`
		}
		return json.Unmarshal(row, &member) == nil && member.ID == personal.ID && member.Type == "personal" && member.Due == "later"
	}) {
		t.Fatalf("personal list with due group = %s", list)
	}
	body, err := json.Marshal(map[string]string{"todo_id": personal.ID})
	if err != nil {
		t.Fatal(err)
	}
	issue := readIssue(t, todoRequest(t, s, "POST", "/api/v1/projects/planning/issues", string(body)))
	if issue.ID != personal.ID || issue.Title != personal.Title || issue.ProjectID != "planning" {
		t.Fatalf("filed Issue = %+v", issue)
	}
	if list := get(); len(list) != 1 {
		t.Fatalf("filed row still in Personal = %s", list)
	}
	todoRequest(t, s, "PATCH", "/api/v1/todos/"+other.ID, `{"done":true}`)
	if list := get(); len(list) != 1 {
		t.Fatalf("completed personal item disappeared = %s", list)
	}
}

// The lead can run this fixture against Postgres to exercise the attachment,
// the governed writer, and inherited Issue placement through actual API reads.
func TestProjectIssueGovernedMembership(t *testing.T) {
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	d, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.UseTodoState(statestore.Machine{})
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{Hub: projectHub{}, Store: func() assistant.Store { return d }})
	todoRequest(t, s, "POST", "/api/v1/projects", `{"id":"issue-membership","name":"Issue membership"}`)
	project, err := d.Projects().GetProject(ctx, "issue-membership")
	if err != nil {
		t.Fatal(err)
	}
	todo := createProjectTodo(t, s, `{"title":"Inherited work","item_type":"task"}`)
	parent := projects.ProjectNodeKey(project.NodeKey)
	node, err := s.SessionTreeSpawnChild(ctx, proto.SessionTreeSpawnRequest{
		ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID, MachineID: "box", SessionID: "issue-worker",
		Title: "Inherited work", TodoID: todo.ID, Workspace: proto.SessionWorkspaceBinding{Mode: proto.WorkspaceModeSharedRO},
	})
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := d.SessionTreeListByTodo(ctx, todo.ID)
	if err != nil || len(nodes) != 1 || nodes[0].EntityRef() != node.EntityRef() {
		t.Fatalf("governed nodes = %+v, %v", nodes, err)
	}
	workspace := readWorkspaceIssues(t, todoRequest(t, s, "GET", "/api/v1/projects/issue-membership/workspace", ""))
	if !slices.ContainsFunc(workspace, func(issue testIssue) bool { return issue.ID == todo.ID }) {
		t.Fatalf("workspace omits inherited to-do: %+v", workspace)
	}
	filed := readIssue(t, todoRequest(t, s, "POST", "/api/v1/projects/issue-membership/issues", `{"title":"Filed work"}`))
	row, err := d.GetTodo(ctx, filed.ID)
	if err != nil || row.Project != "issue-membership" {
		t.Fatalf("filed to-do = %+v, %v", row, err)
	}
}
