// Which pools the projects name, for Pools Studio's projects and leaders panels and their "used by" marks.
import type { PoolSlotReference } from "../../lib/pool-slots";
import type { ProjectRecord, UnsortedLeader } from "../../lib/projects";

/** Projects still in use: archived and merged ones start nothing. */
export const liveProjects = (projects: readonly ProjectRecord[]) =>
  projects.filter((p) => p.status !== "archived" && p.status !== "merged");

/** Each live project's default pool. */
export function projectPoolReferences(projects: readonly ProjectRecord[]): PoolSlotReference[] {
  return liveProjects(projects)
    .filter((p) => p.default_pool)
    .map((p) => ({ poolId: p.default_pool!, label: p.name || p.id }));
}

/** Each leader's own pool: the General Master (unsorted leader) plus every live project's manager. */
export function projectLeaderPoolReferences(
  projects: readonly ProjectRecord[],
  unsorted: UnsortedLeader | null | undefined,
  generalMasterLabel: string,
): PoolSlotReference[] {
  const out: PoolSlotReference[] = [];
  const generalPool = unsorted?.manager_settings?.pool_id;
  if (generalPool) {
    out.push({ poolId: generalPool, label: generalMasterLabel });
  }
  for (const p of liveProjects(projects)) {
    const poolId = p.manager_settings?.pool_id;
    if (poolId) {
      out.push({ poolId, label: p.name || p.id });
    }
  }
  return out;
}
