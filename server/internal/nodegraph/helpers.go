package nodegraph

import (
	"cmp"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/wireids"
	"maps"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

type hideProjectsKey struct{}
type reportRouteCheckKey struct{}

// WithHideProjects marks ctx so project decorators and tree views hide project identities and badges.
func WithHideProjects(ctx context.Context) context.Context {
	return context.WithValue(ctx, hideProjectsKey{}, true)
}

// ProjectsHidden reports whether ctx hides project identities and badges.
func ProjectsHidden(ctx context.Context) bool {
	return ctx != nil && ctx.Value(hideProjectsKey{}) != nil
}

type displayReadKey struct{}

// WithDisplayRead marks a read whose decorations are only shown (the session tree an app lists), never acted on: a
// decorator may answer it from one consistent listing taken at the start of the call instead of point reads.
func WithDisplayRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, displayReadKey{}, true)
}

// DisplayRead reports whether ctx was marked by WithDisplayRead.
func DisplayRead(ctx context.Context) bool {
	return ctx != nil && ctx.Value(displayReadKey{}) != nil
}

// WithReportRouteCheck asks project decorators to also report whether a node has a routed report target.
func WithReportRouteCheck(ctx context.Context) context.Context {
	return context.WithValue(ctx, reportRouteCheckKey{}, true)
}

// ReportRouteChecked reports whether ctx requested routed report target metadata.
func ReportRouteChecked(ctx context.Context) bool {
	return ctx != nil && ctx.Value(reportRouteCheckKey{}) != nil
}

// GraphNodeStateFromTree maps a proto.SessionTreeNode to its L0 NodeState.
func GraphNodeStateFromTree(n proto.SessionTreeNode) nodegraphwire.NodeState {
	switch {
	case n.State.Terminal():
		return nodegraphwire.StateTerminal
	case n.Hibernated:
		return nodegraphwire.StateHibernated
	case n.Hibernating:
		return nodegraphwire.StateStarting
	case n.ResumeHandle != "":
		return nodegraphwire.StateLive
	default:
		return nodegraphwire.StateActive
	}
}

// GraphNodeFromSessionTreeNode encodes a proto.SessionTreeNode into a canonical graph Node.
func GraphNodeFromSessionTreeNode(n proto.SessionTreeNode, isProjectRoot bool) nodegraphwire.Node {
	kind := nodegraphwire.KindSession
	if n.Kind == proto.SessionTreeKindProject {
		kind = nodegraphwire.KindProject
	}
	labels := map[string]string{
		"tree_kind":      string(n.Kind),
		"allow_write":    strconv.FormatBool(n.Policy.AllowWrite),
		"allow_outbound": strconv.FormatBool(n.Policy.AllowOutbound),
		"auto_commit":    strconv.FormatBool(n.Workspace.AutoCommit),
	}
	if n.Workspace.Mode != "" {
		labels["workspace_mode"] = string(n.Workspace.Mode)
	}
	if n.RootSessionID != "" {
		labels["root"] = nodegraphwire.SessionNodeID(n.RootMachineID, n.RootSessionID).String()
	}
	if n.ParentSessionID != "" {
		labels["parent"] = nodegraphwire.SessionNodeID(n.ParentMachineID, n.ParentSessionID).String()
	}
	if n.TodoID != "" {
		labels["todo_id"] = n.TodoID
	}
	if n.Observed {
		labels["observed"] = "true"
	}
	if n.Resident {
		labels["resident"] = "true"
	}
	if n.RuntimeMachine != "" {
		// The node's JSON leaves RuntimeMachine out (it has a column of its own); the label keeps it through the graph.
		labels["runtime_machine"] = n.RuntimeMachine.String()
	}
	if isProjectRoot {
		labels["role"] = "project_root"
		labels["hidden_in_tree"] = "true"
	}
	raw, _ := json.Marshal(n)
	return nodegraphwire.Node{
		ID:        nodegraphwire.SessionNodeID(n.MachineID, n.SessionID),
		Kind:      kind,
		State:     GraphNodeStateFromTree(n),
		Labels:    labels,
		Meta:      raw,
		CreatedAt: n.CreatedAt,
		UpdatedAt: n.UpdatedAt,
	}
}

// SessionTreeNodeFromGraphNode decodes a proto.SessionTreeNode stored in a graph Node's Meta.
func SessionTreeNodeFromGraphNode(n nodegraphwire.Node) (proto.SessionTreeNode, bool) {
	if len(n.Meta) == 0 {
		return proto.SessionTreeNode{}, false
	}
	var out proto.SessionTreeNode
	if err := json.Unmarshal(n.Meta, &out); err != nil || out.SessionID == "" {
		return proto.SessionTreeNode{}, false
	}
	if n.Labels["resident"] == "true" {
		out.Resident = true
	}
	if n.Labels["observed"] == "true" {
		out.Observed = true
	}
	if rm := n.Labels["runtime_machine"]; rm != "" && out.RuntimeMachine == "" {
		out.RuntimeMachine = wireids.MachineID(rm)
	}
	return out, true
}

// MarshalProjectFilingMeta serializes a ProjectAssignment into ConnBelongsTo.Meta.
func MarshalProjectFilingMeta(a assistantwire.ProjectAssignment) nodegraphwire.OpaqueJSON {
	raw, _ := json.Marshal(a)
	return raw
}

// UnmarshalProjectFilingMeta decodes a ProjectAssignment from ConnBelongsTo.Meta.
func UnmarshalProjectFilingMeta(raw nodegraphwire.OpaqueJSON) (assistantwire.ProjectAssignment, bool) {
	if len(raw) == 0 {
		return assistantwire.ProjectAssignment{}, false
	}
	var out assistantwire.ProjectAssignment
	if err := json.Unmarshal(raw, &out); err != nil {
		return assistantwire.ProjectAssignment{}, false
	}
	return out, true
}

// MarshalRunsOnMeta serializes routing rule metadata onto a ConnRunsOn edge.
func MarshalRunsOnMeta(machine, pattern, projectID, directionID string, priority int64) nodegraphwire.OpaqueJSON {
	raw, _ := json.Marshal(struct {
		MachineID   string `json:"machine_id,omitempty"`
		Pattern     string `json:"pattern,omitempty"`
		ProjectID   string `json:"project_id,omitempty"`
		DirectionID string `json:"direction_id,omitempty"`
		Priority    int64  `json:"priority,omitempty"`
	}{
		MachineID:   machine,
		Pattern:     pattern,
		ProjectID:   projectID,
		DirectionID: directionID,
		Priority:    priority,
	})
	return raw
}

// UnmarshalRunsOnMeta decodes routing metadata from ConnRunsOn.Meta.
func UnmarshalRunsOnMeta(raw nodegraphwire.OpaqueJSON) (machine, pattern, projectID, directionID string, priority int64, ok bool) {
	if len(raw) == 0 {
		return "", "", "", "", 0, false
	}
	var v struct {
		MachineID   string `json:"machine_id"`
		Pattern     string `json:"pattern"`
		ProjectID   string `json:"project_id"`
		DirectionID string `json:"direction_id"`
		Priority    int64  `json:"priority"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", "", "", "", 0, false
	}
	return v.MachineID, v.Pattern, v.ProjectID, v.DirectionID, v.Priority, true
}

// MarshalManagesMeta encodes project/direction identifiers onto ConnManages.Meta.
func MarshalManagesMeta(projectID, directionID string) nodegraphwire.OpaqueJSON {
	raw, _ := json.Marshal(struct {
		ProjectID   string `json:"project_id,omitempty"`
		DirectionID string `json:"direction_id,omitempty"`
	}{
		ProjectID:   projectID,
		DirectionID: directionID,
	})
	return raw
}

// UnmarshalManagesMeta decodes project/direction identifiers from ConnManages.Meta.
func UnmarshalManagesMeta(raw nodegraphwire.OpaqueJSON) (projectID, directionID string, ok bool) {
	if len(raw) == 0 {
		return "", "", false
	}
	var v struct {
		ProjectID   string `json:"project_id"`
		DirectionID string `json:"direction_id"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", "", false
	}
	return v.ProjectID, v.DirectionID, true
}

// MarshalWorkspaceMeta encodes workspace binding metadata onto ConnWorkspace.Meta.
func MarshalWorkspaceMeta(ws proto.SessionWorkspaceBinding) nodegraphwire.OpaqueJSON {
	raw, _ := json.Marshal(ws)
	return raw
}

// UnmarshalWorkspaceMeta decodes a SessionWorkspaceBinding from ConnWorkspace.Meta.
func UnmarshalWorkspaceMeta(raw nodegraphwire.OpaqueJSON) (proto.SessionWorkspaceBinding, bool) {
	if len(raw) == 0 {
		return proto.SessionWorkspaceBinding{}, false
	}
	var out proto.SessionWorkspaceBinding
	if err := json.Unmarshal(raw, &out); err != nil {
		return proto.SessionWorkspaceBinding{}, false
	}
	return out, true
}

// WorktreeNodeFromSession builds the KindWorktree node and ConnWorkspace edge for a SessionTreeNode when it has a workspace path or base CWD.
func WorktreeNodeFromSession(n proto.SessionTreeNode) (nodegraphwire.Node, nodegraphwire.Connection, bool) {
	path := cmp.Or(strings.TrimSpace(n.Workspace.Path), strings.TrimSpace(n.Workspace.BaseCWD))
	if path == "" {
		return nodegraphwire.Node{}, nodegraphwire.Connection{}, false
	}
	machine := cmp.Or(sessiontree.RuntimeMachine(n), strings.TrimSpace(n.MachineID))
	wtID := nodegraphwire.WorktreeNodeID(machine, path)
	labels := map[string]string{
		"mode":        string(n.Workspace.Mode),
		"auto_commit": strconv.FormatBool(n.Workspace.AutoCommit),
	}
	if base := strings.TrimSpace(n.Workspace.BaseCWD); base != "" {
		labels["base_cwd"] = base
	}
	if branch := strings.TrimSpace(n.Workspace.Branch); branch != "" {
		labels["branch"] = branch
	}
	wtNode := nodegraphwire.Node{
		ID:        wtID,
		Kind:      nodegraphwire.KindWorktree,
		State:     nodegraphwire.StateActive,
		Labels:    labels,
		CreatedAt: n.CreatedAt,
		UpdatedAt: n.UpdatedAt,
	}
	perms := []nodegraphwire.Perm{nodegraphwire.PermRead}
	if n.Policy.AllowWrite && !n.Workspace.AutoCommit && (n.Depth == 0 || n.Workspace.Mode == proto.WorkspaceModeIsolatedWorktree) {
		perms = []nodegraphwire.Perm{nodegraphwire.PermRead, nodegraphwire.PermWrite}
	}
	conn := nodegraphwire.Connection{
		Src:       nodegraphwire.SessionNodeID(n.MachineID, n.SessionID),
		Dst:       wtID,
		Kind:      nodegraphwire.ConnWorkspace,
		Perms:     perms,
		Source:    nodegraphwire.SourceRuntime,
		Meta:      MarshalWorkspaceMeta(n.Workspace),
		Revision:  1,
		CreatedAt: n.CreatedAt,
		UpdatedAt: n.UpdatedAt,
	}
	return wtNode, conn, true
}

// MarshalReportEventPayload encodes a child report event for ReportSubmitted notifications.
func MarshalReportEventPayload(child proto.SessionTreeNode, ev proto.SessionTreeEvent, detail string) nodegraphwire.OpaqueJSON {
	raw, _ := json.Marshal(struct {
		Child  proto.SessionTreeNode  `json:"child"`
		Event  proto.SessionTreeEvent `json:"event"`
		Detail string                 `json:"detail"`
	}{
		Child:  child,
		Event:  ev,
		Detail: detail,
	})
	return raw
}

// UnmarshalReportEventPayload decodes a ReportSubmitted event payload.
func UnmarshalReportEventPayload(raw nodegraphwire.OpaqueJSON) (child proto.SessionTreeNode, ev proto.SessionTreeEvent, detail string, ok bool) {
	if len(raw) == 0 {
		return proto.SessionTreeNode{}, proto.SessionTreeEvent{}, "", false
	}
	var v struct {
		Child  proto.SessionTreeNode  `json:"child"`
		Event  proto.SessionTreeEvent `json:"event"`
		Detail string                 `json:"detail"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return proto.SessionTreeNode{}, proto.SessionTreeEvent{}, "", false
	}
	return v.Child, v.Event, v.Detail, true
}

// MarshalSessionTreeEventPayload encodes a proto.SessionTreeEvent for TreeEventRecorded notifications.
func MarshalSessionTreeEventPayload(ev proto.SessionTreeEvent) nodegraphwire.OpaqueJSON {
	raw, _ := json.Marshal(ev)
	return raw
}

// UnmarshalSessionTreeEventPayload decodes a TreeEventRecorded payload.
func UnmarshalSessionTreeEventPayload(raw nodegraphwire.OpaqueJSON) (proto.SessionTreeEvent, bool) {
	if len(raw) == 0 {
		return proto.SessionTreeEvent{}, false
	}
	var ev proto.SessionTreeEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return proto.SessionTreeEvent{}, false
	}
	return ev, true
}

// MarshalSessionMentionsPayload encodes a SessionMentionSubmission for UserMentionsSubmitted notifications.
func MarshalSessionMentionsPayload(sub assistantwire.SessionMentionSubmission) nodegraphwire.OpaqueJSON {
	raw, _ := json.Marshal(sub)
	return raw
}

// UnmarshalSessionMentionsPayload decodes a UserMentionsSubmitted payload.
func UnmarshalSessionMentionsPayload(raw nodegraphwire.OpaqueJSON) (assistantwire.SessionMentionSubmission, bool) {
	if len(raw) == 0 {
		return assistantwire.SessionMentionSubmission{}, false
	}
	var sub assistantwire.SessionMentionSubmission
	if err := json.Unmarshal(raw, &sub); err != nil {
		return assistantwire.SessionMentionSubmission{}, false
	}
	return sub, true
}

// MarshalSessionRowsPayload encodes session discovery rows for ObservedDiscoveryRequested notifications.
func MarshalSessionRowsPayload(rows []proto.Session) nodegraphwire.OpaqueJSON {
	raw, _ := json.Marshal(rows)
	return raw
}

// UnmarshalSessionRowsPayload decodes an ObservedDiscoveryRequested session rows payload.
func UnmarshalSessionRowsPayload(raw nodegraphwire.OpaqueJSON) ([]proto.Session, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var rows []proto.Session
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, false
	}
	return rows, true
}

func cloneNode(n nodegraphwire.Node) nodegraphwire.Node {
	n.Labels = maps.Clone(n.Labels)
	if n.Meta != nil {
		n.Meta = append(nodegraphwire.OpaqueJSON(nil), n.Meta...)
	}
	return n
}

func cloneConn(c nodegraphwire.Connection) nodegraphwire.Connection {
	if c.Perms != nil {
		c.Perms = append([]nodegraphwire.Perm(nil), c.Perms...)
	}
	if c.Meta != nil {
		c.Meta = append(nodegraphwire.OpaqueJSON(nil), c.Meta...)
	}
	return c
}
