package projects

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

type issueDispatchHost struct {
	*memProjectHost
	binds int
	sends []string
	fail  error
}

func (h *issueDispatchHost) BindIssueTodo(_ context.Context, id string, target db.TodoAgentRow) error {
	h.binds++
	h.activeBySess[[2]string{target.MachineID, target.SessionID}] = id
	return nil
}

func (h *issueDispatchHost) SendAgentEventText(_ context.Context, machine, session, operation, _ string) error {
	if h.activeBySess[[2]string{machine, session}] == "" {
		return errors.New("assignment message reached an unbound session")
	}
	h.sends = append(h.sends, machine+"/"+session+":"+operation)
	return h.fail
}

func TestIssueDeliveryRetryKeepsOriginalTargetAndOperation(t *testing.T) {
	ctx := t.Context()
	host := &issueDispatchHost{memProjectHost: newMemProjectHost(t), fail: errors.New("missing send receipt")}
	original := New(host)
	todo := IssueTodo{id: "todo_1"}
	folder := projectFolder{routedProjectView: routedProjectView{RoutingProject: RoutingProject{ID: "alpha", Enabled: true}}}
	rec := projectIssueRecord{TodoID: todo.id, ProjectID: folder.ID, Delivery: &issueDelivery{
		Request: issueAssignment{Kind: master}, Operation: "issue-first",
		Target: issueRun{MachineID: "box", SessionID: "first-master"}, Brief: "Review the proposal",
	}}
	rows := map[string]projectIssueRecord{todo.id: rec}
	if err := original.saveIssueRecords(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := original.issueDispatch(ctx, folder, todo, rec, rows, issueAssignment{Retry: true}); !errors.Is(err, host.fail) {
		t.Fatalf("first dispatch error = %v", err)
	}
	restarted := New(host)
	rows, err := restarted.readIssueRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec = rows[todo.id]
	if _, err := restarted.issueDispatch(ctx, folder, todo, rec, rows, issueAssignment{Kind: pool}); !errors.Is(err, errIssueConflict) {
		t.Fatalf("competing destination error = %v", err)
	}
	host.fail = nil
	todo.runs = []issueRun{{MachineID: "box", SessionID: "first-master", Active: true}}
	if _, err := restarted.issueDispatch(ctx, folder, todo, rec, rows, issueAssignment{Retry: true}); err != nil {
		t.Fatal(err)
	}
	rec = rows[todo.id]
	if rec.DispatchedAt == nil || rec.AssigneeMasterID != "first-master" || host.binds != 1 ||
		len(host.sends) != 2 || host.sends[0] != "box/first-master:issue-first" || host.sends[1] != host.sends[0] {
		t.Fatalf("receipt = %+v, binds = %d, sends = %v", rec, host.binds, host.sends)
	}
	if _, err := restarted.issueDispatch(ctx, folder, todo, rec, rows, issueAssignment{Retry: true}); err != nil || len(host.sends) != 2 {
		t.Fatalf("delivered operation was sent again: %v, %v", err, host.sends)
	}
}
