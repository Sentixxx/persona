import { describe, expect, it } from "vitest";
import {
  describeSessionWorkLocation,
  projectMachineDirs,
  projectMachines,
  type CoreProject,
} from "../../lib/core-projects";
import { projectsModule } from "./module";

describe("projects module", () => {
  it("registers /projects route and sidebar entry", () => {
    expect(projectsModule.id).toBe("projects");
    expect(projectsModule.routes?.map((r) => r.base)).toEqual(["projects"]);
    expect(projectsModule.navItems?.map((n) => n.path)).toEqual(["/projects"]);
  });

  it("extracts per-machine primary dirs and classifies orthogonal session work locations", () => {
    const project: CoreProject = {
      id: "persona-core",
      name: "Persona Core",
      revision: 1,
      directories: [
        { machine_id: "local", path: "/src/persona-core", role: "primary", label: "主仓" },
        { machine_id: "local", path: "/src/docs", role: "secondary", label: "文档", read_only: true },
        { machine_id: "devbox", path: "/home/dev/persona", role: "primary" },
      ],
    };

    expect(projectMachineDirs(project)).toEqual({
      local: "/src/persona-core",
      devbox: "/home/dev/persona",
    });
    expect(projectMachines(project)).toEqual(["local", "devbox"]);

    // 1. Project-bound session with no directory (pure planning/discussion)
    expect(describeSessionWorkLocation({ machine_id: "local", workspace: {} }, project).kind).toBe("none");

    // 2. Project-bound session in isolated worktree derived from primary dir
    const primaryWorktree = describeSessionWorkLocation(
      { machine_id: "local", workspace: { path: "/tmp/wt/worker-1", base_cwd: "/src/persona-core" } },
      project,
    );
    expect(primaryWorktree.kind).toBe("primary");
    expect(primaryWorktree.label).toContain("主目录");

    // 3. Project-bound session in secondary dir
    const secondary = describeSessionWorkLocation(
      { machine_id: "local", workspace: { path: "/src/docs/adr" } },
      project,
    );
    expect(secondary.kind).toBe("secondary");
    expect(secondary.label).toContain("文档");

    // 4. Project-bound session in a completely unrelated external/scratch directory
    const custom = describeSessionWorkLocation(
      { machine_id: "local", workspace: { path: "/tmp/scratch-debug" } },
      project,
    );
    expect(custom.kind).toBe("custom");
  });
});
