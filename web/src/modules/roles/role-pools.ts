// Which pools the roles name, for Pools Studio's roles panel and its "used by" marks.
import type { PoolSlotReference } from "../../lib/pool-slots";
import type { RoleRecord, RoleSpec } from "./api";

/** Roles that can still start: archived ones never do. */
export const liveRoles = (roles: readonly RoleRecord[]) => roles.filter((r) => r.spec.status !== "archived");

export function rolePoolReferences(roles: readonly RoleRecord[]): PoolSlotReference[] {
  return liveRoles(roles)
    .filter((r) => r.spec.launch_settings?.pool_id)
    .map((r) => ({ poolId: r.spec.launch_settings!.pool_id!, label: r.spec.name || r.spec.slug }));
}

/** The role's spec with its launch pool changed ("" clears it), the rest of its launch settings kept. */
export function withRolePool(spec: RoleSpec, poolId: string): RoleSpec {
  const launch = { ...spec.launch_settings, pool_id: poolId || undefined };
  return { ...spec, launch_settings: Object.values(launch).some(Boolean) ? launch : undefined };
}
