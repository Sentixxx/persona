// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { SessionTreeWorkspace } from "./SessionTreeWorkspace";

const { apiMock } = vi.hoisted(() => ({ apiMock: vi.fn() }));
vi.mock("../../lib/api", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/api")>(),
  api: (...args: unknown[]) => apiMock(...args),
}));

import {
  columnForState,
  createHubSessionTreeAdapter,
  decodeNodeSegment,
  encodeNodeSegment,
  formatWorkLocationLabel,
  kanbanColumnOf,
  isTerminalState,
  nodeMachineDirs,
  nodeMachines,
  preflightSpawnGate,
  resolveRoutePath,
  sessionTreeSpawnIntent,
  loadSessionTreeSpawn,
  saveSessionTreeSpawn,
  sessionTreeRuntimeID,
  type AssistantSessionAdapter,
  type SessionTreeSpawnRequest,
  type SessionDirectory,
  type SessionTreeView,
} from "./contracts";
import { sessionTree } from "./module";
import {
  collectPersistedKeys,
  countsFromProjectedTrees,
  filterProjectedTrees,
  groupProjectedTrees,
  projectionOf,
} from "./session-list-helpers";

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
  it("offers only explicit reopen to Waiting for terminal board cards", async () => {
    const tree: SessionTreeView = {
      ...SAMPLE_TREE,
      children: (["completed", "failed", "error", "canceled"] as const).map((state) => ({
        node: { ...SAMPLE_TREE.children![0].node, session_id: state, title: state, state, updated_at: "2026-12-04T07:00:00Z" },
        rollup: { total: 1 },
        projection: { own_status: "offline", status: "offline", bucket: "history", kanban_column: "done", sort_rank: 0 },
      })),
    };
    const updateState = vi.fn().mockResolvedValue(tree.children![0].node);
    const adapter: AssistantSessionAdapter = {
      ...createHubSessionTreeAdapter(),
      listProjectedTrees: async () => ({ trees: [tree] }),
      listPools: async () => [],
      updateState,
    };
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => { root.render(<SessionTreeWorkspace path={[encodeNodeSegment(tree.node)]} onToggleSidebar={() => {}} adapter={adapter} />); });
      const reopenButtons = [...host.querySelectorAll("button")].filter((button) => button.textContent === "重新打开");
      expect(reopenButtons).toHaveLength(4);
      await act(async () => { reopenButtons[0].click(); });
      expect(updateState).toHaveBeenCalledWith(expect.objectContaining({
        session_id: "completed", state: "waiting", reopen: true, expected_updated_at: "2026-12-04T07:00:00Z",
      }));
    } finally {
      await act(async () => root.unmount());
      host.remove();
    }
  });

  it("keeps every terminal state in Done and sends explicit versioned reopen", async () => {
    for (const state of ["completed", "failed", "error", "canceled"] as const) {
      expect(isTerminalState(state)).toBe(true);
      expect(columnForState(state)).toBe("done");
    }
    apiMock.mockReset();
    apiMock.mockResolvedValueOnce({ node: { ...SAMPLE_TREE.node, state: "waiting" } });
    const request = {
      machine_id: "machine", session_id: "worker", state: "waiting" as const,
      reopen: true, expected_updated_at: "2026-12-04T07:00:00Z",
    };
    await createHubSessionTreeAdapter().updateState(request);
    expect(apiMock).toHaveBeenCalledWith("/sessions/tree/state", { method: "POST", json: request });
  });

  it("registers as a zero-core-edit Persona module with route and chat.bar slot, outside primary sidebar nav", () => {
    expect(sessionTree.id).toBe("session-tree");
    expect(sessionTree.routes?.[0]?.base).toBe("session-tree");
    expect(sessionTree.navItems ?? []).toEqual([]);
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

  it("derives per-machine directories and formats server-projected work locations and Kanban columns", () => {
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

    expect(formatWorkLocationLabel({ kind: "none" })).toBe("无目录对话");
    expect(formatWorkLocationLabel({ kind: "primary", label: "主仓", path: "/tmp/wt-1" })).toBe("主目录 · 主仓");
    expect(formatWorkLocationLabel({ kind: "secondary", label: "文档", path: "/repo/docs/guide" })).toBe("副目录 · 文档");
    expect(formatWorkLocationLabel({ kind: "custom", path: "/other/scratch" })).toBe("自定义目录");

    const projectedView: SessionTreeView = {
      ...SAMPLE_TREE,
      projection: {
        own_status: "needs_you",
        status: "needs_you",
        bucket: "attention",
        kanban_column: "in_review",
        sort_rank: 0,
      },
    };
    expect(kanbanColumnOf(projectedView)).toBe("in_review");
  });

  it("reuses the same spawn request identity after a lost response", async () => {
    apiMock.mockReset();
    apiMock.mockRejectedValueOnce(new Error("Response lost")).mockResolvedValueOnce({ node: SAMPLE_TREE.node });
    const adapter = createHubSessionTreeAdapter();
    const form: SessionTreeSpawnRequest = {
      parent_machine_id: "machine",
      parent_session_id: "parent",
      title: "Inspect",
      workspace: { mode: "shared_ro" },
    };
    const first = sessionTreeSpawnIntent(undefined, form);
    await expect(adapter.spawnChild(first)).rejects.toThrow("Response lost");
    saveSessionTreeSpawn(SAMPLE_TREE.node, first);
    const retry = sessionTreeSpawnIntent(loadSessionTreeSpawn(SAMPLE_TREE.node), { ...form });
    saveSessionTreeSpawn(SAMPLE_TREE.node);
    await adapter.spawnChild(retry);
    expect(retry.idempotency_key).toBeTruthy();
    expect(retry).not.toHaveProperty("session_id");
    expect(apiMock.mock.calls[0]?.[1].json).toEqual(apiMock.mock.calls[1]?.[1].json);
    expect(sessionTreeSpawnIntent(retry, { ...form, title: "Review" }).idempotency_key).not.toBe(first.idempotency_key);
    expect(sessionTreeSpawnIntent(undefined, form).idempotency_key).not.toBe(first.idempotency_key);
  });

  it("sends canonical default_pool on spawnChild and targeted query params on getTree", async () => {
    apiMock.mockReset();
    apiMock.mockResolvedValueOnce({ node: SAMPLE_TREE.node });
    apiMock.mockResolvedValueOnce(SAMPLE_TREE);

    const adapter = createHubSessionTreeAdapter();
    await adapter.spawnChild({
      parent_machine_id: "macbook",
      parent_session_id: "root-1",
      title: "Worker",
      default_pool: "gpu-pool",
      workspace: { mode: "shared_ro", auto_commit: false },
    });
    expect(apiMock).toHaveBeenNthCalledWith(
      1,
      "/sessions/tree/spawn",
      expect.objectContaining({
        method: "POST",
        json: expect.objectContaining({
          parent_machine_id: "macbook",
          parent_session_id: "root-1",
          default_pool: "gpu-pool",
        }),
      }),
    );

    await adapter.getTree("macbook", "worker-1");
    expect(apiMock).toHaveBeenNthCalledWith(2, "/sessions/tree?machine_id=macbook&session_id=worker-1");
  });

  it("renders server-projected trees thinly without local classification, sorting, or tree rebuilding", () => {
    const projected: SessionTreeView[] = [
      {
        node: {
          machine_id: "local",
          session_id: "unread-1",
          root_machine_id: "local",
          root_session_id: "unread-1",
          depth: 0,
          kind: "session",
          title: "Needs review reply",
          state: "active",
          workspace: { mode: "shared_ro", path: "/repo/wksp", auto_commit: false },
          policy: { max_depth: 0, max_active_children: 0, max_tree_active: 0, allow_write: true, allow_outbound: false },
        },
        rollup: { total: 1, unread: 1, attention: 1 },
        projection: {
          own_status: "unread",
          status: "unread",
          bucket: "attention",
          sort_rank: 3,
          sort_at: "2026-12-01T07:20:00Z",
          live: true,
          views: ["active", "attention", "all"],
          title: "Needs review reply",
          preview: "Done: ready for your confirmation",
          project_id: "workspace",
          project_name: "wksp",
          agent: "agy",
          model: "gemini-4-neon-high",
          unread: true,
        },
      },
      {
        node: {
          machine_id: "devbox",
          session_id: "parent-idle",
          root_machine_id: "devbox",
          root_session_id: "parent-idle",
          depth: 0,
          kind: "session",
          title: "Parent Lead Session",
          state: "active",
          workspace: { mode: "shared_ro", path: "/repo/aiden-kit", branch: "main", auto_commit: false },
          policy: { max_depth: 0, max_active_children: 0, max_tree_active: 0, allow_write: true, allow_outbound: false },
        },
        rollup: { total: 3, working: 1, idle: 2, max_depth: 2 },
        projection: {
          own_status: "idle",
          status: "working",
          bucket: "running",
          sort_rank: 2,
          sort_at: "2026-12-01T07:30:00Z",
          auto_expand: true,
          live: true,
          persisted: true,
          views: ["active", "trees", "all"],
          title: "Parent Lead Session",
          project_id: "aiden-kit",
          project_name: "aiden-kit",
          branch: "main",
          agent: "claude",
          model: "claude-opus-5-5",
          context_pct: 80,
        },
        children: [
          {
            node: {
              machine_id: "devbox",
              session_id: "child-working",
              parent_machine_id: "devbox",
              parent_session_id: "parent-idle",
              root_machine_id: "devbox",
              root_session_id: "parent-idle",
              depth: 1,
              kind: "session",
              title: "Worker side session",
              state: "active",
              workspace: { mode: "shared_ro", path: "/repo/aiden-kit", auto_commit: false },
              policy: { max_depth: 0, max_active_children: 0, max_tree_active: 0, allow_write: true, allow_outbound: false },
            },
            rollup: { total: 2, working: 1, idle: 1, max_depth: 2 },
            projection: {
              own_status: "working",
              status: "working",
              bucket: "running",
              sort_rank: 2,
              sort_at: "2026-12-01T07:30:00Z",
              live: true,
              views: ["active", "trees", "all"],
              title: "Worker side session",
              worker_name: "build-gw-config",
              activity: "Searching files",
              project_id: "aiden-kit",
              project_name: "aiden-kit",
              agent: "claude",
              host: "herdr-core",
            },
            children: [
              {
                node: {
                  machine_id: "devbox",
                  session_id: "grandchild-review",
                  parent_machine_id: "devbox",
                  parent_session_id: "child-working",
                  root_machine_id: "devbox",
                  root_session_id: "parent-idle",
                  depth: 2,
                  kind: "session",
                  title: "Review gateway config",
                  state: "active",
                  workspace: { mode: "shared_ro", path: "/repo/aiden-kit", auto_commit: false },
                  policy: { max_depth: 0, max_active_children: 0, max_tree_active: 0, allow_write: true, allow_outbound: false },
                },
                rollup: { total: 1, idle: 1, max_depth: 2 },
                projection: {
                  own_status: "idle",
                  status: "idle",
                  bucket: "idle",
                  sort_rank: 4,
                  sort_at: "2026-12-01T07:25:00Z",
                  live: true,
                  views: ["active", "all"],
                  title: "Review gateway config",
                  worker_name: "review-gwconfig",
                  project_id: "aiden-kit",
                  project_name: "aiden-kit",
                  agent: "codex",
                  host: "herdr-core",
                },
              },
            ],
          },
        ],
      },
      {
        node: {
          machine_id: "devbox",
          session_id: "old-offline",
          root_machine_id: "devbox",
          root_session_id: "old-offline",
          depth: 0,
          kind: "session",
          title: "Old offline codex log",
          state: "completed",
          workspace: { mode: "shared_ro", path: "/repo/old", auto_commit: false },
          policy: { max_depth: 0, max_active_children: 0, max_tree_active: 0, allow_write: true, allow_outbound: false },
        },
        rollup: { total: 1, offline: 1 },
        projection: {
          own_status: "offline",
          status: "offline",
          bucket: "history",
          sort_rank: 5,
          sort_at: "2026-11-28T10:00:00Z",
          live: false,
          views: ["all"],
          title: "Old offline codex log",
          preview: "Finished old investigation",
          place_label: "old",
          agent: "codex",
          model: "gpt-6.2-astra",
        },
      },
    ];

    // True 3-level server-projected SessionTreeView is navigable via resolveRoutePath (Kanban + breadcrumbs).
    const navGrandchild = resolveRoutePath(projected, ["devbox", "grandchild-review"]);
    expect(navGrandchild?.ancestors.map((a) => a.session_id)).toEqual([
      "parent-idle",
      "child-working",
      "grandchild-review",
    ]);
    expect(navGrandchild?.view.node.depth).toBe(2);
    expect(projectionOf(projected[1]).auto_expand).toBe(true);
    expect(collectPersistedKeys(projected)).toEqual(new Set(["devbox/parent-idle"]));

    expect(countsFromProjectedTrees(projected, "all")).toEqual({
      total: 3,
      active: 2,
      running: 1,
      attention: 1,
      needs_you: 0,
      unread: 1,
      trees: 1,
      history: 1,
    });

    const statusSections = groupProjectedTrees(projected, "status", "active", false, (id) => id);
    expect(statusSections.map((s) => s.id)).toEqual(["status:attention", "status:running", "status:history"]);
    expect(statusSections[2].defaultCollapsed).toBe(true);

    const searchFiltered = filterProjectedTrees(projected, { view: "active", machine: "all", query: "review-gwconfig" });
    expect(searchFiltered.map((r) => r.node.session_id)).toEqual(["parent-idle"]);

    const projectSections = groupProjectedTrees(projected, "project", "active", false, (id) => id);
    expect(projectSections.map((s) => s.label)).toEqual(["wksp", "aiden-kit", "历史与离线"]);
  });

  it("uses the runtime handle for chat and sends", async () => {
    apiMock.mockReset().mockResolvedValueOnce({});
    const node = { ...SAMPLE_TREE.node, resume_handle: "codex-thread" };
    expect(sessionTreeRuntimeID(node)).toBe("codex-thread");
    await createHubSessionTreeAdapter().sendPrompt(node, "Continue");
    expect(apiMock).toHaveBeenCalledWith(
      `/sessions/${encodeURIComponent(node.machine_id)}/codex-thread/send`,
      { method: "POST", json: { text: "Continue" } },
    );
  });

});
