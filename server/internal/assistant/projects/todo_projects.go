package projects

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var todoProjectFallbacks atomic.Uint64

// TodoProjectFallbacks counts reads degraded to stored project attachments.
func TodoProjectFallbacks() uint64 { return todoProjectFallbacks.Load() }

// ReadTodoProjects keeps the base to-do read available when optional placement
// cannot be derived. No partial inheritance is returned after a failed read.
func ReadTodoProjects[T any](ctx context.Context, c *Component, todos []T, fields func(T) (string, string, string)) map[string]assistantwire.ProjectID {
	projects, err := TodoProjects(ctx, c, todos, fields)
	if err == nil {
		return projects
	}
	c.projectFallback(err)
	projects = make(map[string]assistantwire.ProjectID, len(todos))
	for _, todo := range todos {
		id, project, direction := fields(todo)
		projects[id] = projection.EffectiveProject(projection.Attachment(project, direction), nil, projection.Projects(nil, nil))
	}
	return projects
}

func (c *Component) projectFallback(err error) {
	todoProjectFallbacks.Add(1)
	c.host.Logf("to-do effective project: using stored attachments: %v", err)
}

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
		c.projectFallback(err)
		if slug, err := legacy(ctx, name); err == nil {
			return slug, nil
		}
		return name, nil
	}
	for _, p := range catalog {
		if string(p.ID) == name || p.MasterDirectionID.String() == name {
			return string(p.ID), nil
		}
	}
	return legacy(ctx, name)
}
