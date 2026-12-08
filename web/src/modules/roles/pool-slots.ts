// The roles module's pool slots (lib/pool-slots.ts): each role's launch pool, where its sessions start. Kept in a
// panel in Pools Studio because there is one reference per role. Imported by the module list; the roles client and
// the panel load only when Studio reads or opens them.
import { registerPoolPanel, type PoolComponentPanel } from "../../lib/pool-slots";

export const ROLE_POOLS_PANEL: PoolComponentPanel = {
  id: "roles.launch_pool",
  ownerModule: "roles",
  group: "work",
  order: 20,
  titleKey: "execution.pool_panel_roles",
  hintKey: "execution.pool_panel_roles_hint",
  references: async () => {
    const { listRoles } = await import("./api");
    const { rolePoolReferences } = await import("./role-pools");
    return rolePoolReferences(await listRoles());
  },
  load: () => import("./RolePoolsPanel").then((m) => m.RolePoolsPanel),
};

registerPoolPanel(ROLE_POOLS_PANEL);
