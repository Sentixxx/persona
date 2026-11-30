// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { createDemoAssistantBridge, findNodeInTrees, preflightSpawnGate } from "./contracts";
import { sessionTree } from "./module";

describe("session-tree feature module", () => {
  it("declares pure plugin slots without requiring Core modifications", () => {
    expect(sessionTree.id).toBe("session-tree");
    expect(sessionTree.routes?.[0]?.base).toBe("session-tree");
    expect(sessionTree.navItems?.[0]?.key).toBe("session-tree");
    expect(sessionTree.chatSlots).toEqual(["chat.bar"]);
  });

  it("enforces monotonic capability gates and worktree isolation in the demo Assistant bridge", async () => {
    const bridge = createDemoAssistantBridge();
    const trees = await bridge.listTrees();
    expect(trees.length).toBe(1);
    const rootTree = trees[0]!;
    expect(rootTree.rollup.total).toBe(5);
    expect(rootTree.rollup.in_review).toBe(1);

    const reviewer = findNodeInTrees(trees, "devbox/reviewer-gates")!.view.node;
    expect(
      preflightSpawnGate(rootTree, reviewer, {
        allowWrite: true,
        allowOutbound: false,
        workspaceMode: "isolated_worktree",
        autoCommit: false,
        maxDepth: 3,
        maxActiveChildren: 1,
      }),
    ).toMatch(/read-only parent session cannot grant allow_write/i);

    const issue = findNodeInTrees(trees, "devbox/issue-session-tree")!.view.node;
    expect(
      preflightSpawnGate(rootTree, issue, {
        allowWrite: true,
        allowOutbound: false,
        workspaceMode: "isolated_worktree",
        autoCommit: true,
        maxDepth: 3,
        maxActiveChildren: 1,
      }),
    ).toMatch(/auto_commit is forbidden/i);

    const spawned = await bridge.spawnChild({
      parent_machine_id: issue.machine_id,
      parent_session_id: issue.session_id,
      title: "Worker · Extra Test",
      workspace: { mode: "isolated_worktree", branch: "worker/extra-test", auto_commit: false },
      policy: { allow_write: true },
    });
    expect(spawned.depth).toBe(2);
    expect(spawned.workspace.mode).toBe("isolated_worktree");
    expect(spawned.workspace.auto_commit).toBe(false);

    const reply = await bridge.sendAssistantMessage(issue, "implement a worker for tests");
    expect(reply.role).toBe("assistant");
    expect(reply.suggestedAction?.kind).toBe("spawn_worker");
  });
});
