package projects

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodegraphwire"
	"github.com/nwverse/persona/server/internal/roleswire"
)

const (
	projectRoleScope       = roleswire.ScopeKindProject
	projectManagerRoleSlug = "project-manager"
)

// syncProjectRoles reconciles the optional Roles projection after the project is saved or opened.
// A graph error leaves the project operation successful and can be retried by the next sync.
func (c *Component) syncProjectRoles(ctx context.Context, p assistantwire.ProjectRecord) {
	roles := c.host.Roles()
	if roles == nil || (p.Status != "active" && !retiredProject(p)) {
		return
	}

	// Serialize projection writes and read the committed record under the lock. An open or
	// update that raced with an archive must not recreate the archived project's root role.
	c.rolesSync.Lock()
	defer c.rolesSync.Unlock()
	current, err := c.projectStore().GetProject(ctx, p.ID)
	if err != nil {
		c.host.Logf("project %s: read project for role sync: %v", p.ID, err)
		return
	}
	switch {
	case retiredProject(current):
		if err := roles.RetireScopeRoles(ctx, projectRoleScope, roleswire.ScopeID(current.ID)); err != nil {
			c.host.Logf("project %s: retire scope roles: %v", current.ID, err)
		}
	case current.Status == "active":
		c.ensureProjectRootRole(ctx, roles, current)
	}
}

func (c *Component) ensureProjectRootRole(ctx context.Context, roles roleswire.ScopeClient, p assistantwire.ProjectRecord) {
	scopeID := roleswire.ScopeID(p.ID)
	// Projects store a session entity reference. Roles resolves the anchor by its graph node ID.
	var anchor string
	if p.NodeKey != "" {
		key := projectNodeKey(p.NodeKey)
		anchor = nodegraphwire.SessionNodeID(key.MachineID, key.SessionID).String()
	}
	if err := roles.EnsureOrgSpace(ctx, roleswire.OrgSpaceSpec{
		ScopeKind:         projectRoleScope,
		ScopeID:           scopeID,
		Name:              p.Name,
		Topology:          roleswire.TopologyHierarchy,
		CoordinatorRoleID: roleswire.RoleID(roleswire.RoleNodeID(string(p.ID), projectManagerRoleSlug).String()),
		ExternalScopeRef:  anchor,
	}); err != nil {
		c.host.Logf("project %s: ensure organization space: %v", p.ID, err)
		return
	}
	if err := roles.EnsureRootRole(ctx, roleswire.RoleSpec{
		ScopeKind:      projectRoleScope,
		ScopeID:        scopeID,
		Slug:           projectManagerRoleSlug,
		Name:           p.Name + " Manager",
		Archetype:      "manager",
		Residency:      roleswire.RoleResidencyResident,
		Status:         roleswire.RoleStatusActive,
		LaunchSettings: p.ManagerSettings,
		LockedRoot:     true,
		SpaceID:        roleswire.SpaceID(roleswire.OrgSpaceNodeID(projectRoleScope, string(p.ID)).String()),
		Capabilities:   roleswire.RoleCapabilities{CanSpawn: true, CanDelegate: true, AllowWrite: true, AllowOutbound: true},
	}); err != nil {
		c.host.Logf("project %s: ensure root role: %v", p.ID, err)
	}
}
