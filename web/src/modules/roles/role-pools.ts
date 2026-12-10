// Which pools the roles name, for Pools Studio's roles panel and its "used by" marks.
import type { PoolSlotReference } from "../../lib/pool-slots";
import type { RoleRecord, RoleSpec } from "./api";

/** Project manager coordinator roles are owned by the Leaders panel and excluded here to prevent overlap. */
export const isProjectManagerRole = (r: RoleRecord): boolean =>
  Boolean(r.spec.locked_root || (r.spec.scope_kind === "project" && r.spec.slug === "manager"));

/** Roles that can still start as standalone roles (excludes archived roles and project manager coordinators). */
export const liveRoles = (roles: readonly RoleRecord[]) =>
  roles.filter((r) => r.spec.status !== "archived" && !isProjectManagerRole(r));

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
