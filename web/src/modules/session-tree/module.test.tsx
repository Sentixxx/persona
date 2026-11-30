// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { preflightSpawnGate, type SessionTreeView } from "./contracts";
import { sessionTree } from "./module";

const sampleTree: SessionTreeView = {
  node: {
    machine_id: "macbook",
    session_id: "proj-1",
    root_machine_id: "macbook",
    root_session_id: "proj-1",
    depth: 0,
    kind: "project",
    title: "Persona Core Bootstrap",
    state: "active",
    workspace: { mode: "shared_ro", path: "/workspace/persona-core", auto_commit: false },
    policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true, allow_outbound: false },
  },
  rollup: { total: 2, active: 2, max_depth: 1 },
  children: [
    {
      node: {
        machine_id: "macbook",
        session_id: "reviewer-1",
        parent_machine_id: "macbook",
        parent_session_id: "proj-1",
        root_machine_id: "macbook",
        root_session_id: "proj-1",
        depth: 1,
        kind: "session",
        title: "Read-only Reviewer",
        state: "active",
        workspace: { mode: "shared_ro", path: "/workspace/persona-core", auto_commit: false },
        policy: { max_depth: 3, max_active_children: 2, max_tree_active: 12, allow_write: false, allow_outbound: false },
      },
      rollup: { total: 1, active: 1, max_depth: 1 },
    },
  ],
};

describe("session-tree feature module", () => {
  it("declares pure plugin slots on Persona Core without editing Core files", () => {
    expect(sessionTree.id).toBe("session-tree");
    expect(sessionTree.routes?.[0]?.base).toBe("session-tree");
    expect(sessionTree.navItems?.[0]?.key).toBe("session-tree");
    expect(sessionTree.chatSlots).toEqual(["chat.bar"]);
  });

  it("enforces monotonic attenuation, worktree isolation, and auto_commit prohibition", () => {
    const root = sampleTree.node;
    const reviewer = sampleTree.children![0]!.node;

    expect(
      preflightSpawnGate(sampleTree, reviewer, {
        allowWrite: true,
        allowOutbound: false,
        workspaceMode: "isolated_worktree",
        autoCommit: false,
        maxDepth: 3,
        maxActiveChildren: 1,
      }),
    ).toMatch(/read-only parent session cannot grant allow_write/i);

    expect(
      preflightSpawnGate(sampleTree, root, {
        allowWrite: true,
        allowOutbound: false,
        workspaceMode: "isolated_worktree",
        autoCommit: true,
        maxDepth: 3,
        maxActiveChildren: 1,
      }),
    ).toMatch(/auto_commit is forbidden/i);

    expect(
      preflightSpawnGate(sampleTree, root, {
        allowWrite: true,
        allowOutbound: false,
        workspaceMode: "isolated_worktree",
        autoCommit: false,
        maxDepth: 3,
        maxActiveChildren: 2,
      }),
    ).toBeNull();
  });
});
