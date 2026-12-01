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
import {
  cleanSingleLine,
  compactModelName,
  filterEnrichedSessions,
  groupEnrichedSessions,
  mergeAndEnrichRootSessions,
} from "./session-list-helpers";
import type { Session } from "../../lib/types";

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

  it("enriches live sessions, folds side children, sorts by urgency and groups cleanly", () => {
    expect(cleanSingleLine("**Hello** [world](https://example.com) `code`")).toBe("Hello world code");
    expect(compactModelName("group/auto-claude-opus-5-5")).toBe("claude-opus-5-5");
    expect(compactModelName("codex/gpt-6.2-astra")).toBe("gpt-6.2-astra");

    const live: Session[] = [
      {
        machine_id: "devbox",
        session_id: "old-offline",
        title: "Old offline codex log",
        cwd: "/data00/home/dev/repo-old",
        status: "offline",
        state: "offline",
        agent: "codex",
        model: "codex/gpt-6.2-astra",
        updated_at: "2026-11-28T10:00:00Z",
        last_text: "Finished old investigation",
      },
      {
        machine_id: "devbox",
        session_id: "parent-idle",
        title: "Parent Lead Session",
        cwd: "/data00/home/dev/aiden-kit",
        space_name: "aiden-kit",
        branch: "main",
        status: "idle",
        state: "idle",
        agent: "claude",
        model: "group/auto-claude-opus-5-5",
        context_tokens: 160000,
        context_window: 200000,
        updated_at: "2026-12-01T06:00:00Z",
      },
      {
        machine_id: "devbox",
        session_id: "child-working",
        title: "Worker side session",
        agent_name: "build-gw-config",
        host: "herdr-core",
        cwd: "/data00/home/dev/aiden-kit",
        space_name: "aiden-kit",
        status: "working",
        state: "working",
        activity: "Searching files",
        agent: "claude",
        parent_agent_id: "parent-idle",
        folded_under: "parent-idle",
        updated_at: "2026-12-01T07:30:00Z",
      },
      {
        machine_id: "devbox",
        session_id: "grandchild-review",
        title: "Review gateway config",
        agent_name: "review-gwconfig",
        host: "herdr-core",
        cwd: "/data00/home/dev/aiden-kit",
        space_name: "aiden-kit",
        status: "idle",
        state: "idle",
        agent: "codex",
        // Mirrors live herdr-core: parent_agent_id is direct L1 worker, while folded_under is flattened to L0 root.
        parent_agent_id: "child-working",
        folded_under: "parent-idle",
        updated_at: "2026-12-01T07:25:00Z",
      },
      {
        machine_id: "local",
        session_id: "unread-1",
        title: "Needs review reply",
        cwd: "/data00/home/dev/wksp",
        space_name: "wksp",
        status: "unread",
        state: "unread",
        agent: "agy",
        model: "gemini-4-neon-high",
        updated_at: "2026-12-01T07:20:00Z",
        last_text: "**Done**: ready for your confirmation",
      },
    ];

    const { roots, allMergedTrees } = mergeAndEnrichRootSessions([], live);
    // child-working & grandchild-review nested under parent-idle => 3 root rows total
    expect(roots.map((r) => r.tree.node.session_id)).toEqual(["parent-idle", "unread-1", "old-offline"]);
    const parent = roots[0];
    expect(parent.children).toHaveLength(1);
    expect(parent.children[0].tree.node.session_id).toBe("child-working");
    expect(parent.children[0].workerName).toBe("build-gw-config");
    expect(parent.children[0].children).toHaveLength(1);
    expect(parent.children[0].children[0].tree.node.session_id).toBe("grandchild-review");
    expect(parent.children[0].children[0].workerName).toBe("review-gwconfig");
    expect(parent.descendantCount).toBe(2);
    expect(parent.bucket).toBe("running"); // bubbled up from active herdr worker
    expect(parent.contextPct).toBe(80);
    expect(parent.shortModel).toBe("claude-opus-5-5");

    // True 3-level SessionTreeView is navigable via resolveRoutePath (Kanban + breadcrumbs!)
    const navGrandchild = resolveRoutePath(allMergedTrees, ["devbox", "grandchild-review"]);
    expect(navGrandchild?.ancestors.map((a) => a.session_id)).toEqual([
      "parent-idle",
      "child-working",
      "grandchild-review",
    ]);
    expect(navGrandchild?.view.node.depth).toBe(2);

    const unread = roots[1];
    expect(unread.bucket).toBe("attention");
    expect(unread.unread).toBe(true);
    expect(unread.preview).toBe("Done: ready for your confirmation");

    const statusSections = groupEnrichedSessions(roots, "status", "active", false, (id) => id);
    expect(statusSections.map((s) => s.id)).toEqual(["status:attention", "status:running", "status:history"]);
    expect(statusSections[2].defaultCollapsed).toBe(true);

    const searchFiltered = filterEnrichedSessions(roots, { view: "active", machine: "all", query: "review-gwconfig" });
    expect(searchFiltered.map((r) => r.tree.node.session_id)).toEqual(["parent-idle"]);

    const projectSections = groupEnrichedSessions(roots, "project", "active", false, (id) => id);
    expect(projectSections.map((s) => s.label)).toEqual(["aiden-kit", "wksp", "历史与离线"]);
  });
});
