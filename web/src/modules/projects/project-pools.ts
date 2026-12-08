// Which pools the projects name, for Pools Studio's projects panel and its "used by" marks.
import type { PoolSlotReference } from "../../lib/pool-slots";
import type { ProjectRecord } from "../../lib/projects";

/** Projects still in use: archived and merged ones start nothing. */
export const liveProjects = (projects: readonly ProjectRecord[]) =>
  projects.filter((p) => p.status !== "archived" && p.status !== "merged");

/** Each live project's default pool. */
export function projectPoolReferences(projects: readonly ProjectRecord[]): PoolSlotReference[] {
  return liveProjects(projects)
    .filter((p) => p.default_pool)
    .map((p) => ({ poolId: p.default_pool!, label: p.name || p.id }));
}
