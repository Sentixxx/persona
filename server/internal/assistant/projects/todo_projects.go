package projects

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TodoProjects reads each task's governed bindings and one shared topology/catalog.
// The callback adapts existing read rows without coupling the component to Service.
func TodoProjects[T any](ctx context.Context, c *Component, todos []T, fields func(T) (string, string, string)) (map[string]assistantwire.ProjectID, error) {
	if len(todos) == 0 {
		return map[string]assistantwire.ProjectID{}, nil
	}
	catalog, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := listGraphTreeNodes(ctx, c.host.Graph())
	if err != nil {
		return nil, err
	}
	tree := projection.Projects(nodes, catalog)
	byTodo := map[string][]proto.SessionTreeNode{}
	for _, n := range nodes {
		if n.TodoID != "" {
			byTodo[n.TodoID] = append(byTodo[n.TodoID], n)
		}
	}
	st, persistent := c.host.Store().(interface {
		SessionTreeListByTodo(context.Context, string) ([]proto.SessionTreeNode, error)
	})
	out := make(map[string]assistantwire.ProjectID, len(todos))
	for _, todo := range todos {
		id, project, direction := fields(todo)
		bound := byTodo[id]
		if persistent {
			bound, err = st.SessionTreeListByTodo(ctx, id)
			if err != nil {
				return nil, err
			}
		}
		out[id] = projection.EffectiveProject(projection.Attachment(project, direction), bound, tree)
	}
	return out, nil
}

// TodoProjectFilter accepts catalog IDs/directions and keeps legacy KB aliases.
func (c *Component) TodoProjectFilter(ctx context.Context, name string, effective map[string]assistantwire.ProjectID, legacy func(context.Context, string) (string, error)) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	for _, id := range effective {
		if string(id) == name {
			return name, nil
		}
	}
	catalog, err := c.projectStore().ListProjects(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range catalog {
		if string(p.ID) == name || p.MasterDirectionID.String() == name {
			return string(p.ID), nil
		}
	}
	return legacy(ctx, name)
}
