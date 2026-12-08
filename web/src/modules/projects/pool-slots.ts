// The projects module's pool slots (lib/pool-slots.ts): each project's default pool, the pool its Agents and tasks
// run on. Kept in a panel in Pools Studio because there is one reference per project. Imported by the module list;
// the projects client and the panel load only when Studio reads or opens them.
import { registerPoolPanel, type PoolComponentPanel } from "../../lib/pool-slots";

export const PROJECT_POOLS_PANEL: PoolComponentPanel = {
  id: "projects.default_pool",
  ownerModule: "projects",
  group: "work",
  order: 10,
  titleKey: "execution.pool_panel_projects",
  hintKey: "execution.pool_panel_projects_hint",
  references: async () => {
    const { listProjects } = await import("../../lib/projects");
    const { projectPoolReferences } = await import("./project-pools");
    return projectPoolReferences(await listProjects());
  },
  load: () => import("./ProjectPoolsPanel").then((m) => m.ProjectPoolsPanel),
};

registerPoolPanel(PROJECT_POOLS_PANEL);
