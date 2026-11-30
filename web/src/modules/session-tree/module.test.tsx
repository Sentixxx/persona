// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import {
  columnForState,
  decodeNodeSegment,
  describeWorkLocation,
  effectiveDirectoryContext,
  encodeNodeSegment,
  nodeMachineDirs,
  nodeMachines,
  preflightSpawnGate,
  resolveRoutePath,
  type SessionDirectory,
  type SessionTreeView,
} from "./contracts";
import { sessionTree } from "./module";

const SAMPLE_TREE: SessionTreeView = {
  node: {
    machine_id: "macbook",
    session_id: "root-1",
    root_machine_id: "macbook",
    root_session_id: "root-1",
    depth: 0,
    kind: "project",
    title: "Root Project",
    state: "active",
    workspace: { mode: "shared_ro", path: "/repo", auto_commit: false },
    policy: { max_depth: 3, max_active_children: 2, max_tree_active: 6, allow_write: true, allow_outbound: false },
  },
  rollup: { total: 3, active: 2, in_review: 1 },
  children: [
    {
      node: {
        machine_id: "macbook",
        session_id: "issue-1",
        parent_machine_id: "macbook",
        parent_session_id: "root-1",
        root_machine_id: "macbook",
        root_session_id: "root-1",
        depth: 1,
        kind: "issue",
        title: "Issue 1",
        state: "active",
        workspace: { mode: "isolated_worktree", path: "/wt/issue-1", branch: "feat/issue-1", auto_commit: false },
        policy: { max_depth: 3, max_active_children: 2, max_tree_active: 6, allow_write: true, allow_outbound: false },
      },
      rollup: { total: 2, active: 1, in_review: 1 },
      children: [
        {
          node: {
            machine_id: "macbook",
            session_id: "worker-1",
            parent_machine_id: "macbook",
            parent_session_id: "issue-1",
            root_machine_id: "macbook",
            root_session_id: "root-1",
            depth: 2,
            kind: "session",
            title: "Worker 1",
            state: "in_review",
            workspace: { mode: "isolated_worktree", path: "/wt/worker-1", branch: "worker/1", dirty: true, auto_commit: false },
            policy: { max_depth: 3, max_active_children: 1, max_tree_active: 6, allow_write: true, allow_outbound: false },
          },
          rollup: { total: 1, in_review: 1 },
        },
      ],
    },
  ],
};

describe("session-tree module", () => {
  it("registers as a zero-core-edit Persona module with route, nav item, and chat.bar slot", () => {
    expect(sessionTree.id).toBe("session-tree");
    expect(sessionTree.routes?.[0]?.base).toBe("session-tree");
    expect(sessionTree.navItems?.[0]?.path).toBe("/session-tree");
    expect(sessionTree.chatSlots).toEqual(["chat.bar"]);
  });

  it("resolves multi-level nested routes and canonicalizes ancestor paths", () => {
    const segRoot = encodeNodeSegment(SAMPLE_TREE.node);
    const segIssue = encodeNodeSegment(SAMPLE_TREE.children![0].node);
    const segWorker = encodeNodeSegment(SAMPLE_TREE.children![0].children![0].node);
    expect(segRoot).toBe("macbook~root-1");
    expect(decodeNodeSegment(segWorker)).toBe("macbook/worker-1");

    const nested = resolveRoutePath([SAMPLE_TREE], [segRoot, segIssue, segWorker]);
    expect(nested?.view.node.session_id).toBe("worker-1");
    expect(nested?.ancestors.map((a) => a.session_id)).toEqual(["root-1", "issue-1", "worker-1"]);
    expect(nested?.canonicalPath).toEqual([segRoot, segIssue, segWorker]);

    // Legacy 2-segment [mid, sid] links also canonicalize to the full nested path.
    const legacy = resolveRoutePath([SAMPLE_TREE], ["macbook", "worker-1"]);
    expect(legacy?.canonicalPath).toEqual([segRoot, segIssue, segWorker]);
  });

  it("maps homogeneous session states cleanly onto Multica Kanban columns", () => {
    expect(columnForState("active")).toBe("active");
    expect(columnForState("waiting")).toBe("waiting");
    expect(columnForState("in_review")).toBe("in_review");
    expect(columnForState("needs_you")).toBe("in_review");
    expect(columnForState("completed")).toBe("done");
    expect(columnForState("canceled")).toBe("done");
  });

  it("enforces auto_commit, worktree isolation, and monotonic capability gates on preflight", () => {
    const parent = SAMPLE_TREE.node;
    expect(
      preflightSpawnGate(SAMPLE_TREE, parent, {
        allowWrite: true,
        allowOutbound: false,
        workspaceMode: "isolated_worktree",
        autoCommit: true,
        maxDepth: 3,
        maxActiveChildren: 2,
      }),
    ).toContain("auto_commit is forbidden");

    expect(
      preflightSpawnGate(SAMPLE_TREE, parent, {
        allowWrite: true,
        allowOutbound: false,
        workspaceMode: "shared_ro",
        autoCommit: false,
        maxDepth: 3,
        maxActiveChildren: 2,
      }),
    ).toContain("isolated_worktree");

    expect(
      preflightSpawnGate(SAMPLE_TREE, parent, {
        allowWrite: true,
        allowOutbound: false,
        workspaceMode: "isolated_worktree",
        autoCommit: false,
        maxDepth: 3,
        maxActiveChildren: 2,
      }),
    ).toBeNull();
  });

  it("derives per-machine directories and classifies orthogonal session work locations", () => {
    const dirs: SessionDirectory[] = [
      { machine_id: "macbook", path: "/repo/main", role: "primary", label: "主仓" },
      { machine_id: "macbook", path: "/repo/docs", role: "secondary", label: "文档" },
      { machine_id: "linux-1", path: "/srv/app", role: "primary" },
    ];
    const rootWithDirs = { ...SAMPLE_TREE.node, directories: dirs, default_pool: "coding-pool" };
    expect(nodeMachines(rootWithDirs)).toEqual(["macbook", "linux-1"]);
    expect(nodeMachineDirs(rootWithDirs)).toEqual({
      macbook: "/repo/main",
      "linux-1": "/srv/app",
    });

    const ctx = effectiveDirectoryContext([rootWithDirs, SAMPLE_TREE.children![0].node]);
    expect(ctx.owner?.session_id).toBe("root-1");
    expect(ctx.defaultPool).toBe("coding-pool");
    expect(ctx.directories).toHaveLength(3);

    expect(
      describeWorkLocation({ machine_id: "macbook", workspace: { mode: "shared_ro", path: "" } }, dirs).kind,
    ).toBe("none");
    expect(
      describeWorkLocation(
        { machine_id: "macbook", workspace: { mode: "isolated_worktree", path: "/tmp/wt-1", base_cwd: "/repo/main" } },
        dirs,
      ),
    ).toMatchObject({ kind: "primary", label: "主目录 · 主仓" });
    expect(
      describeWorkLocation(
        { machine_id: "macbook", workspace: { mode: "shared_ro", path: "/repo/docs/guide" } },
        dirs,
      ),
    ).toMatchObject({ kind: "secondary", label: "副目录 · 文档" });
    expect(
      describeWorkLocation(
        { machine_id: "macbook", workspace: { mode: "shared_ro", path: "/other/scratch" } },
        dirs,
      ).kind,
    ).toBe("custom");
  });
});
