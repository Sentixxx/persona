package platformtest

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/nodegraph"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessiontree"
)

// SeamPorts is an in-memory seam host adapter for component registration and HTTP route tests.
type SeamPorts struct {
	Mux    *http.ServeMux
	Routes map[string]bool
	FullOK bool
}

// NewSeamPorts constructs a SeamPorts with an initialized ServeMux and route map.
func NewSeamPorts(full bool) *SeamPorts {
	return &SeamPorts{
		Mux:    http.NewServeMux(),
		Routes: map[string]bool{},
		FullOK: full,
	}
}

func (p *SeamPorts) Install(r seam.Route) { r.Accept(p) }
func (p *SeamPorts) VisitRoute(pattern string, fn http.HandlerFunc) {
	p.Routes[pattern] = true
	p.Mux.HandleFunc(pattern, fn)
}
func (p *SeamPorts) Full(*http.Request) bool                 { return p.FullOK }
func (p *SeamPorts) Write(w http.ResponseWriter, _, _ error) { w.WriteHeader(http.StatusBadRequest) }
func (p *SeamPorts) Report(*http.Request, defect.Defect)     {}

// PutTreeNode upserts a SessionTreeNode and its ConnParent edge into g for component tests.
func PutTreeNode(ctx context.Context, g nodegraph.Writer, node proto.SessionTreeNode, isProjectRoot bool) error {
	if _, err := g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(node, isProjectRoot)); err != nil {
		return err
	}
	if node.ParentSessionID != "" {
		_, err := g.PutConnection(ctx, nodegraphwire.Connection{
			Src:    nodegraphwire.SessionNodeID(node.MachineID, node.SessionID),
			Dst:    nodegraphwire.SessionNodeID(node.ParentMachineID, node.ParentSessionID),
			Kind:   nodegraphwire.ConnParent,
			Source: nodegraphwire.SourceRuntime,
		})
		return err
	}
	return nil
}

// ListTreeNodes reads all SessionTreeNodes stored in g.
func ListTreeNodes(ctx context.Context, g nodegraph.Reader) ([]proto.SessionTreeNode, error) {
	gnodes, err := g.ListNodes(ctx, nodegraphwire.NodeFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]proto.SessionTreeNode, 0, len(gnodes))
	for _, gn := range gnodes {
		if n, ok := nodegraph.SessionTreeNodeFromGraphNode(gn); ok {
			out = append(out, n)
		}
	}
	return out, nil
}

// GetTreeNode fetches one SessionTreeNode from g by (machine, session).
func GetTreeNode(ctx context.Context, g nodegraph.Reader, machine, session string) (*proto.SessionTreeNode, error) {
	gn, err := g.GetNode(ctx, nodegraphwire.SessionNodeID(machine, session))
	if err != nil || gn == nil {
		return nil, err
	}
	n, ok := nodegraph.SessionTreeNodeFromGraphNode(*gn)
	if !ok {
		return nil, nil
	}
	return &n, nil
}

// UpdateTreeNode mutates a SessionTreeNode in g via fn and persists it back.
func UpdateTreeNode(ctx context.Context, g nodegraph.Port, key sessiontree.NodeKey, isProjectRoot bool, fn func(*proto.SessionTreeNode)) error {
	cur, err := GetTreeNode(ctx, g, key.MachineID, key.SessionID)
	if err != nil {
		return err
	}
	var n proto.SessionTreeNode
	if cur != nil {
		n = *cur
	} else {
		n = proto.SessionTreeNode{MachineID: key.MachineID, SessionID: key.SessionID}
	}
	fn(&n)
	_, err = g.UpsertNode(ctx, nodegraph.GraphNodeFromSessionTreeNode(n, isProjectRoot))
	return err
}
