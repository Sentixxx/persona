package projects

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/roleswire"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type issueAssignment struct {
	Kind        string `json:"assignee_kind"`
	PoolID      string `json:"pool_id,omitempty"`
	RoleID      string `json:"role_id,omitempty"`
	MachineID   string `json:"machine_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	Instruction string `json:"instruction,omitempty"`
	Retry       bool   `json:"retry,omitempty"`
}

type issueDelivery struct {
	Request   issueAssignment                `json:"request"`
	Operation string                         `json:"operation"`
	Target    issueRun                       `json:"target"`
	Spawn     *proto.SessionTreeSpawnRequest `json:"spawn,omitempty"`
	Brief     string                         `json:"brief"`
}

func (a issueAssignment) valid() bool {
	switch a.Kind {
	case "", noAssignee, master, pool:
		return true
	case role:
		return a.RoleID != ""
	case agent:
		return a.MachineID != "" && a.SessionID != ""
	default:
		return false
	}
}

func (c *Component) issueDispatch(ctx context.Context, folder projectFolder, t IssueTodo, rec projectIssueRecord, records map[string]projectIssueRecord, req issueAssignment) (string, error) {
	if req.Retry {
		if rec.Delivery == nil {
			return "", errIssueConflict
		}
		req = rec.Delivery.Request
	}
	if !req.valid() {
		return "", errIssueInput
	}
	req.Kind = cmp.Or(req.Kind, noAssignee)
	if req.Kind == noAssignee {
		if rec.Delivery != nil && rec.DispatchedAt == nil {
			return "", errIssueConflict
		}
		for _, run := range t.runs {
			if run.Active {
				return "", errIssueConflict
			}
		}
		rec.AssigneeKind, rec.AssigneeMasterID, rec.AssigneeRoleID, rec.AssigneePoolID = noAssignee, "", "", ""
		rec.Delivery, rec.DispatchedAt = nil, nil
		records[t.id] = rec
		return "unassigned", c.saveIssueRecords(ctx, records)
	}
	if issueState(t) == done || !folder.Enabled {
		return "", errIssueConflict
	}
	if old := rec.Delivery; old != nil {
		if old.Request != req {
			return "", errIssueConflict
		}
		if rec.DispatchedAt != nil {
			return "dispatched", nil
		}
	} else {
		delivery, err := c.prepareIssueDelivery(ctx, folder, t, rec, req)
		if err != nil {
			return "", err
		}
		rec.Delivery = &delivery
		records[t.id] = rec
		if err := c.saveIssueRecords(ctx, records); err != nil {
			return "", err
		}
	}

	delivery := rec.Delivery
	if delivery.Spawn != nil {
		// The tree writer reserves the launch and binds TodoID in the same transaction.
		if _, err := c.host.SessionTreeSpawnChild(ctx, *delivery.Spawn); err != nil {
			return "", err
		}
	} else {
		if err := c.bindIssueTarget(ctx, t, delivery.Target); err != nil {
			return "", err
		}
		if err := c.host.SendAgentEventText(ctx, delivery.Target.MachineID, delivery.Target.SessionID, delivery.Operation, delivery.Brief); err != nil {
			return "", err
		}
	}

	now := time.Now().UTC()
	rec.DispatchedAt, rec.UpdatedAt = &now, now
	rec.AssigneeKind, rec.AssigneeRoleID = req.Kind, req.RoleID
	if req.Kind == master {
		rec.AssigneeMasterID = delivery.Target.SessionID
	}
	if delivery.Spawn != nil {
		rec.AssigneePoolID = delivery.Spawn.DefaultPool
	}
	records[t.id] = rec
	if err := c.saveIssueRecords(ctx, records); err != nil {
		return "", err
	}
	return "dispatched", nil
}

func (c *Component) bindIssueTarget(ctx context.Context, t IssueTodo, target issueRun) error {
	for _, run := range t.runs {
		if run.Active && c.host.Canonical(run.MachineID) == c.host.Canonical(target.MachineID) && run.SessionID == target.SessionID {
			return nil
		}
	}
	// An ongoing delivery on this session already belongs to another to-do.
	key := [2]string{c.host.Canonical(target.MachineID), target.SessionID}
	memberships, err := c.host.ProjectSessionTodos(ctx, map[[2]string][]string{key: {target.MachineID}})
	if err != nil {
		return err
	}
	if current := memberships[sessiontree.NodeKey{MachineID: key[0], SessionID: key[1]}]; current != "" && current != t.id {
		return errIssueConflict
	}
	return c.host.BindIssueTodo(ctx, t.id, db.TodoAgentRow{
		MachineID: target.MachineID, SessionID: target.SessionID, Title: target.Title, Cwd: target.Cwd, Agent: target.Agent,
	})
}

func (c *Component) prepareIssueDelivery(ctx context.Context, folder projectFolder, t IssueTodo, rec projectIssueRecord, req issueAssignment) (issueDelivery, error) {
	op := "project-issue:" + t.id + ":" + randomHex(8)
	brief := prompts.RenderProjectIssue(prompts.ProjectIssue{
		Language: string(c.host.Lang(ctx)), ID: t.id, Project: folder.Name, Title: t.title, Notes: t.notes,
		Criteria: cmpDoneWhen(rec.DoneWhen, t.doneWhen), Instruction: strings.TrimSpace(req.Instruction), Master: req.Kind == master,
	})
	out := issueDelivery{Request: req, Operation: op, Brief: brief}
	switch req.Kind {
	case master:
		if folder.IsGeneral {
			cfg := c.host.Settings(ctx)
			general, _, err := c.host.UnsortedLeader(ctx)
			if err != nil {
				return out, err
			}
			out.Target = issueRun{MachineID: cfg.mainRouteMachine, SessionID: cfg.main}
			if general != nil && general.SessionID != "" {
				out.Target = issueRun{MachineID: general.MachineID.String(), SessionID: general.SessionID.String()}
			}
		} else {
			p, err := c.projectStore().GetProject(ctx, assistantwire.ProjectID(folder.ID))
			if err != nil {
				return out, err
			}
			n, err := c.activateProject(ctx, p)
			if err != nil {
				return out, err
			}
			out.Target = issueRun{MachineID: sessiontree.RuntimeMachine(n), SessionID: n.ResumeHandle, Title: n.Title}
		}
	case pool:
		poolID := cmp.Or(strings.TrimSpace(req.PoolID), folder.DefaultPoolID)
		machine := folder.MachineID
		if machine == sessionRouteMachineAll {
			machine = ""
		}
		if poolID != "" {
			config, ok := c.host.LookupEffectivePool(ctx, poolID)
			if !ok || config.Kind != proto.ExecutionPoolNode {
				return out, errIssueTarget
			}
		}
		parent := projectNodeKey(folder.NodeKey)
		if folder.IsGeneral {
			var err error
			parent, err = c.projectStore().ProjectTreeRoot(ctx)
			if err != nil {
				return out, err
			}
			machine = cmp.Or(machine, c.host.Settings(ctx).machineID)
		}
		cwd := ""
		for _, f := range folder.Folders {
			if f != "" && !strings.ContainsAny(f, "*?[") {
				cwd = f
				break
			}
		}
		out.Spawn = &proto.SessionTreeSpawnRequest{
			IdempotencyKey: op, ParentMachineID: parent.MachineID, ParentSessionID: parent.SessionID,
			MachineID: machine, Title: t.title, TodoID: t.id, DefaultPool: poolID, Prompt: brief,
			Workspace: proto.SessionWorkspaceBinding{BaseCWD: cwd}, LaunchRequired: true,
		}
		return out, nil
	case role:
		client := c.host.Roles()
		opener, ok := client.(roleswire.ScopeOpener)
		if !ok || folder.IsGeneral {
			return out, errIssueTarget
		}
		roles, err := client.ListRolesByScope(ctx, projectRoleScope, roleswire.ScopeID(folder.ID))
		if err != nil {
			return out, err
		}
		for _, candidate := range roles {
			if string(candidate.ID) != req.RoleID || !assignableIssueRole(candidate) {
				continue
			}
			active, err := opener.OpenRole(ctx, candidate.ID)
			if err != nil {
				return out, err
			}
			out.Target = issueRun{MachineID: string(active.BoundMachineID), SessionID: string(active.BoundSessionID), Title: active.Spec.Name}
			break
		}
	case agent:
		for _, row := range c.routedSessions(ctx, c.issueRoutingSnapshot(ctx)) {
			if (row.ProjectID == folder.ID || folder.IsGeneral && row.ProjectID == "") &&
				row.MachineID == c.host.Canonical(req.MachineID) && row.SessionID == req.SessionID {
				out.Target = issueRunFromSession(row)
				break
			}
		}
	}
	if out.Target.MachineID == "" || out.Target.SessionID == "" {
		return out, errIssueTarget
	}
	if d, ok := c.host.Device(ctx, out.Target.MachineID); !ok || !d.Reachable {
		return out, errIssueTarget
	}
	// Use the same user-message protection as the Project and Roles messaging routes.
	out.Brief = prompts.ProtectUserMessage(brief)
	return out, nil
}

func cmpDoneWhen(overlay, canonical []string) []string {
	if overlay != nil {
		return overlay
	}
	return canonical
}

func assignableIssueRole(r roleswire.RoleRecord) bool {
	return r.Spec.Status == roleswire.RoleStatusActive && !r.Spec.LockedRoot && roleswire.ValidateRoleWorkspace(r.Spec) == nil
}

func issueRunFromSession(row routedSessionRow) issueRun {
	return issueRun{MachineID: row.MachineID, SessionID: row.SessionID, Title: row.Title, Cwd: row.Cwd}
}

func (c *Component) issueCommentTarget(t IssueTodo, rec projectIssueRecord) (issueRun, bool) {
	if rec.Delivery != nil && rec.Delivery.Spawn == nil && rec.DispatchedAt != nil {
		return rec.Delivery.Target, true
	}
	for i := len(t.runs) - 1; i >= 0; i-- {
		if t.runs[i].Active {
			return t.runs[i], true
		}
	}
	return issueRun{}, false
}

func (c *Component) sendIssueComment(ctx context.Context, t IssueTodo, rec projectIssueRecord, comment issueComment) string {
	target, ok := c.issueCommentTarget(t, rec)
	if !ok {
		return "recorded"
	}
	err := c.host.SendAgentEventText(ctx, target.MachineID, target.SessionID, comment.ID, prompts.ProtectUserMessage(comment.Body))
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			c.host.Logf("project issue %s: comment delivery: %v", t.id, err)
		}
		return "recorded"
	}
	return "sent"
}
