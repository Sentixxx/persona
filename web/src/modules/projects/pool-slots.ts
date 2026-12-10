// The projects module's pool slots (lib/pool-slots.ts): each project's default pool (Agents and tasks) and each
// leader's own pool (General Master and project managers). Kept in panels in Pools Studio because there is one
// reference per project/leader. Imported by the module list; the projects client and panels load only when Studio
// reads or opens them.
import { t } from "../../i18n";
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

export const PROJECT_LEADERS_POOL_PANEL: PoolComponentPanel = {
  id: "projects.leaders",
  ownerModule: "projects",
  group: "work",
  order: 15,
  titleKey: "execution.pool_panel_leaders",
  hintKey: "execution.pool_panel_leaders_hint",
  references: async () => {
    const { listProjects, listUnsortedAssignments } = await import("../../lib/projects");
    const { projectLeaderPoolReferences } = await import("./project-pools");
    const [projects, unsorted] = await Promise.all([
      listProjects(),
      listUnsortedAssignments({ limit: 1 }).catch(() => null),
    ]);
    return projectLeaderPoolReferences(projects, unsorted, t("execution.pool_panel_general_master"));
  },
  load: () => import("./ProjectLeadersPoolsPanel").then((m) => m.ProjectLeadersPoolsPanel),
};

registerPoolPanel(PROJECT_POOLS_PANEL);
registerPoolPanel(PROJECT_LEADERS_POOL_PANEL);
