import { describe, expect, it } from "vitest";
import type { ProjectRecord } from "../../lib/projects";
import { PROJECT_POOLS_PANEL } from "./pool-slots";
import { projectPoolReferences } from "./project-pools";

const project = (id: string, status: string, default_pool?: string) =>
  ({ id, name: id.toUpperCase(), status, signals: {}, revision: 1, ...(default_pool ? { default_pool } : {}) }) as unknown as ProjectRecord;

describe("projects pool slots", () => {
  it("register a work panel owned by the projects module", () => {
    expect(PROJECT_POOLS_PANEL).toMatchObject({ id: "projects.default_pool", ownerModule: "projects", group: "work" });
  });

  it("refer to each live project's default pool only", () => {
    expect(projectPoolReferences([project("a", "active", "p1"), project("b", "active"), project("c", "archived", "p2"), project("d", "merged", "p3"), project("e", "paused", "p4")])).toEqual([
      { poolId: "p1", label: "A" },
      { poolId: "p4", label: "E" },
    ]);
  });
});
