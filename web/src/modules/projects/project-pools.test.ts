import { describe, expect, it } from "vitest";
import type { ProjectRecord } from "../../lib/projects";
import { PROJECT_LEADERS_POOL_PANEL, PROJECT_POOLS_PANEL } from "./pool-slots";
import { projectLeaderPoolReferences, projectPoolReferences } from "./project-pools";

const project = (id: string, status: string, default_pool?: string, leaderPool?: string) =>
  ({
    id,
    name: id.toUpperCase(),
    status,
    signals: {},
    revision: 1,
    ...(default_pool ? { default_pool } : {}),
    ...(leaderPool ? { manager_settings: { pool_id: leaderPool } } : {}),
  }) as unknown as ProjectRecord;

describe("projects pool slots", () => {
  it("register work panels owned by the projects module", () => {
    expect(PROJECT_POOLS_PANEL).toMatchObject({ id: "projects.default_pool", ownerModule: "projects", group: "work" });
    expect(PROJECT_LEADERS_POOL_PANEL).toMatchObject({ id: "projects.leaders", ownerModule: "projects", group: "work" });
  });

  it("refer to each live project's default pool only", () => {
    expect(projectPoolReferences([project("a", "active", "p1"), project("b", "active"), project("c", "archived", "p2"), project("d", "merged", "p3"), project("e", "paused", "p4")])).toEqual([
      { poolId: "p1", label: "A" },
      { poolId: "p4", label: "E" },
    ]);
  });

  it("refer to General Master and live project managers' own pools", () => {
    expect(
      projectLeaderPoolReferences(
        [project("a", "active", "p1", "lead-a"), project("b", "archived", "p2", "lead-b"), project("c", "active", "p3")],
        { manager_settings: { pool_id: "lead-general" } },
        "General Master",
      ),
    ).toEqual([
      { poolId: "lead-general", label: "General Master" },
      { poolId: "lead-a", label: "A" },
    ]);
  });
});
