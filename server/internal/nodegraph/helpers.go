package nodegraph

import (
	"context"
	"encoding/json"
	"maps"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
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
		"tree_kind": string(n.Kind),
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
	return out, true
}

// MarshalProjectFilingMeta serializes a ProjectAssignment into ConnBelongsTo.Meta.
func MarshalProjectFilingMeta(a assistantwire.ProjectAssignment) json.RawMessage {
	raw, _ := json.Marshal(a)
	return raw
}

// UnmarshalProjectFilingMeta decodes a ProjectAssignment from ConnBelongsTo.Meta.
func UnmarshalProjectFilingMeta(raw json.RawMessage) (assistantwire.ProjectAssignment, bool) {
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
func MarshalRunsOnMeta(machine, pattern, projectID, directionID string, priority int64) json.RawMessage {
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
func UnmarshalRunsOnMeta(raw json.RawMessage) (machine, pattern, projectID, directionID string, priority int64, ok bool) {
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
func MarshalManagesMeta(projectID, directionID string) json.RawMessage {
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
func UnmarshalManagesMeta(raw json.RawMessage) (projectID, directionID string, ok bool) {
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

// MarshalReportEventPayload encodes a child report event for ReportSubmitted notifications.
func MarshalReportEventPayload(child proto.SessionTreeNode, ev proto.SessionTreeEvent, detail string) json.RawMessage {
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
func UnmarshalReportEventPayload(raw json.RawMessage) (child proto.SessionTreeNode, ev proto.SessionTreeEvent, detail string, ok bool) {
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
func MarshalSessionTreeEventPayload(ev proto.SessionTreeEvent) json.RawMessage {
	raw, _ := json.Marshal(ev)
	return raw
}

// UnmarshalSessionTreeEventPayload decodes a TreeEventRecorded payload.
func UnmarshalSessionTreeEventPayload(raw json.RawMessage) (proto.SessionTreeEvent, bool) {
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
func MarshalSessionMentionsPayload(sub assistantwire.SessionMentionSubmission) json.RawMessage {
	raw, _ := json.Marshal(sub)
	return raw
}

// UnmarshalSessionMentionsPayload decodes a UserMentionsSubmitted payload.
func UnmarshalSessionMentionsPayload(raw json.RawMessage) (assistantwire.SessionMentionSubmission, bool) {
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
func MarshalSessionRowsPayload(rows []proto.Session) json.RawMessage {
	raw, _ := json.Marshal(rows)
	return raw
}

// UnmarshalSessionRowsPayload decodes an ObservedDiscoveryRequested session rows payload.
func UnmarshalSessionRowsPayload(raw json.RawMessage) ([]proto.Session, bool) {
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
		n.Meta = append(json.RawMessage(nil), n.Meta...)
	}
	return n
}

func cloneConn(c nodegraphwire.Connection) nodegraphwire.Connection {
	if c.Perms != nil {
		c.Perms = append([]nodegraphwire.Perm(nil), c.Perms...)
	}
	if c.Meta != nil {
		c.Meta = append(json.RawMessage(nil), c.Meta...)
	}
	return c
}
