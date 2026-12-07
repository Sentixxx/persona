package roles

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

func roleForSession(ctx context.Context, g GraphReader, session nodegraphwire.NodeID) (*nodegraphwire.Node, roleMetadata, error) {
	links, err := g.ListConnections(ctx, nodegraphwire.ConnFilter{Dst: &session, Kind: roleswire.ConnRoleBindsSession})
	if err != nil {
		return nil, roleMetadata{}, err
	}
	slices.SortFunc(links, func(a, b nodegraphwire.Connection) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(b.ID, a.ID))
	})
	for _, link := range links {
		if link.Src.Kind != roleswire.NodeKindRole {
			continue
		}
		node, err := g.GetNode(ctx, link.Src)
		if err != nil {
			return nil, roleMetadata{}, err
		}
		if node == nil || roleStatus(*node) == roleswire.RoleStatusArchived {
			continue
		}
		bindings, err := linksFrom(ctx, g, node.ID, roleswire.ConnRoleBindsSession)
		if err != nil {
			return nil, roleMetadata{}, err
		}
		if newestLink(bindings) == session {
			meta, err := decodeRole(*node)
			return node, meta, err
		}
	}
	return nil, roleMetadata{}, nil
}

// ContextSection supplies the bound role's charter, reporting neighborhood, and rulebooks.
func (s *Service) ContextSection(ctx context.Context, machineID, sessionID string) (string, bool) {
	session := nodegraphwire.SessionNodeID(machineID, sessionID)
	if session.Scope == "" || session.Entity == "" {
		return "", false
	}
	g := s.host.Graph()
	role, meta, err := roleForSession(ctx, g, session)
	if err != nil || role == nil {
		return "", false
	}
	driver, err := topologyDriver(meta.Topology)
	if err != nil {
		return "", false
	}
	block := roleswire.RoleContextBlock{
		RoleID: roleswire.RoleID(role.ID.String()), Slug: meta.Slug, Name: meta.Name, Charter: meta.Charter,
		Residency: meta.Residency, Topology: driver.Kind(), RulebookSlugs: meta.RulebookSlugs,
	}
	if err := driver.RenderNeighborhood(ctx, g, role.ID, &block); err != nil {
		return "", false
	}
	body, err := json.Marshal(block)
	if err != nil {
		return "", false
	}
	var project string
	if meta.ScopeKind == roleswire.ScopeKindProject {
		project = string(meta.ScopeID)
	}
	section := "<role-context>\n" + string(body) + "\n"
	books, err := s.host.RulebooksForRole(ctx, []string{meta.Slug}, project)
	if err == nil && strings.TrimSpace(books) != "" {
		section += strings.TrimSpace(books) + "\n"
	}
	return section + "</role-context>", true
}
