import { describe, expect, it } from "vitest";
import type { RoleRecord, RoleSpec } from "./api";
import { ROLE_POOLS_PANEL } from "./pool-slots";
import { rolePoolReferences, withRolePool } from "./role-pools";

const spec = (slug: string, status: string, pool_id?: string, extra?: Partial<RoleSpec>) =>
  ({ slug, name: slug, scope_kind: "project", scope_id: "s", residency: "on_demand", status, capabilities: {}, ...(pool_id ? { launch_settings: { pool_id } } : {}), ...extra }) as unknown as RoleSpec;
const role = (s: RoleSpec) => ({ id: s.slug, spec: s, revision: 2 }) as unknown as RoleRecord;

describe("roles pool slots", () => {
  it("register a work panel owned by the roles module", () => {
    expect(ROLE_POOLS_PANEL).toMatchObject({ id: "roles.launch_pool", ownerModule: "roles", group: "work" });
  });

  it("refer to each live standalone role's launch pool and exclude project manager coordinators", () => {
    expect(
      rolePoolReferences([
        role(spec("a", "active", "p1")),
        role(spec("b", "archived", "p2")),
        role(spec("c", "paused")),
        role(spec("manager", "active", "p3", { scope_kind: "project" })),
        role(spec("lead-x", "active", "p4", { locked_root: true })),
      ]),
    ).toEqual([{ poolId: "p1", label: "a" }]);
  });

  it("change only the pool and keep the rest of the launch settings", () => {
    const s = spec("a", "active", "p1", { launch_settings: { pool_id: "p1", cwd: "/work" } });
    expect(withRolePool(s, "p2").launch_settings).toEqual({ pool_id: "p2", cwd: "/work" });
    expect(withRolePool(s, "").launch_settings).toEqual({ pool_id: undefined, cwd: "/work" });
    expect(withRolePool(spec("b", "active", "p1"), "").launch_settings).toBeUndefined();
  });
});
