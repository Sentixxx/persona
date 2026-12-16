// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const { apiMock, navigateMock, eventListeners, mockStoreState } = vi.hoisted(() => ({
  apiMock: vi.fn(),
  navigateMock: vi.fn(),
  eventListeners: new Map<string, Set<() => void>>(),
  mockStoreState: {
    machines: [{ id: "devbox", name: "devbox", online: true }],
    launches: {},
    sessions: {},
    sessionSummaries: [],
    features: [] as string[],
    pins: { sessions: [] as string[], spaces: [] as string[] },
    mutes: { sessions: [] as string[], spaces: [] as string[] },
  },
}));

vi.mock("../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/api")>();
  return {
    ...actual,
    api: (...args: unknown[]) => apiMock(...args),
  };
});

vi.mock("../lib/router", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/router")>();
  return {
    ...actual,
    navigate: (...args: unknown[]) => navigateMock(...args),
  };
});

vi.mock("../lib/store", () => ({
  useStore: (selector: (s: typeof mockStoreState) => unknown) => selector(mockStoreState),
  getState: () => mockStoreState,
  rememberSessionRow: vi.fn(),
  onHubEvent: (type: string, cb: () => void) => {
    let set = eventListeners.get(type);
    if (!set) {
      set = new Set();
      eventListeners.set(type, set);
    }
    set.add(cb);
    return () => {
      set?.delete(cb);
    };
  },
}));

import { resetProjectList } from "../lib/project-managers";
import type { SessionProjectionStatus, SessionTreeView, SessionViewBucket } from "../lib/session-tree-wire";
import {
  SidebarLiveSessions,
  sliceVisibleSidebarRoots,
  summarizeDescendants,
} from "./SidebarLiveSessions";

function makeNode(id: string, depth: number, title = id, machineId = "devbox"): SessionTreeView["node"] {
  return {
    machine_id: machineId,
    session_id: id,
    root_machine_id: machineId,
    root_session_id: "lead-1",
    depth,
    kind: "session",
    title,
    state: "active",
    workspace: { mode: "shared_ro" },
    policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true },
  };
}

function makeProjectedRoot(
  id: string,
  bucket: Exclude<SessionViewBucket, "history">,
  children?: SessionTreeView[],
  opts?: {
    machineId?: string;
    project?: string;
    projectId?: string;
    place?: string;
    status?: SessionProjectionStatus;
    ownStatus?: SessionProjectionStatus;
    autoExpand?: boolean;
    title?: string;
    activity?: string;
    preview?: string;
    workerName?: string;
    agent?: string;
  },
): SessionTreeView {
  const status: SessionProjectionStatus =
    opts?.status ?? (bucket === "running" ? "working" : bucket === "attention" ? "needs_you" : "idle");
  const ownStatus: SessionProjectionStatus = opts?.ownStatus ?? status;
  return {
    node: makeNode(id, 0, opts?.title ?? id, opts?.machineId ?? "devbox"),
    rollup: { total: 1 + (children?.length ?? 0) },
    projection: {
      own_status: ownStatus,
      status,
      bucket,
      sort_rank: bucket === "attention" ? 0 : bucket === "running" ? 2 : 4,
      live: true,
      auto_expand: opts?.autoExpand ?? Boolean(children && children.length > 0),
      title: opts?.title ?? id,
      project_id: opts?.projectId ?? opts?.project,
      project_name: opts?.project,
      place_label: opts?.place,
      activity: opts?.activity,
      preview: opts?.preview,
      worker_name: opts?.workerName,
      agent: opts?.agent,
      views: children?.length ? ["active", "trees", "all"] : ["active", "all"],
    },
    children,
  };
}

describe("SidebarLiveSessions thin projection renderer", () => {
  let host: HTMLDivElement | null = null;
  let mounted: Root | null = null;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    localStorage.clear();
    if (typeof globalThis.ResizeObserver === "undefined") {
      globalThis.ResizeObserver = class {
        observe() {}
        unobserve() {}
        disconnect() {}
      };
    }
    apiMock.mockReset();
    navigateMock.mockReset();
    eventListeners.clear();
    resetProjectList();
    mockStoreState.machines = [{ id: "devbox", name: "devbox", online: true }];
    mockStoreState.launches = {};
    mockStoreState.features = [];
    mockStoreState.pins = { sessions: [], spaces: [] };
    mockStoreState.mutes = { sessions: [], spaces: [] };
  });

  afterEach(() => {
    if (mounted) {
      act(() => mounted?.unmount());
      mounted = null;
    }
    host?.remove();
    host = null;
    vi.useRealTimers();
  });

  async function renderSidebar(activeKey = "") {
    if (!host) {
      host = document.createElement("div");
      host.setAttribute("data-sidebar-root", "");
      document.body.appendChild(host);
      mounted = createRoot(host);
    }
    await act(async () => {
      mounted!.render(
        <SidebarLiveSessions
          reg={() => () => {}}
          hover={() => {}}
          activeKey={activeKey}
          go={() => () => {}}
          onNewAgent={() => {}}
        />,
      );
      await Promise.resolve();
      await Promise.resolve();
    });
  }

  it("preserves server order, caps overflow idle rows, and retains active nested sessions", () => {
    const nestedChild = makeProjectedRoot("worker-deep", "idle");
    const trees: SessionTreeView[] = [
      makeProjectedRoot("needs-1", "attention"),
      makeProjectedRoot("run-1", "running"),
      makeProjectedRoot("idle-1", "idle"),
      makeProjectedRoot("idle-2", "idle"),
      makeProjectedRoot("idle-3", "idle", [nestedChild]),
    ];

    const capped = sliceVisibleSidebarRoots(trees, {
      attentionOnly: false,
      showAllIdle: false,
      activeKey: "s:devbox/worker-deep",
      idleCap: 1,
    });
    // Keeps attention + running + first idle + idle-3 (because its nested child is active).
    expect(capped.visibleRoots.map((t) => t.node.session_id)).toEqual([
      "needs-1",
      "run-1",
      "idle-1",
      "idle-3",
    ]);
    expect(capped.hiddenIdleCount).toBe(1);

    const attention = sliceVisibleSidebarRoots(trees, {
      attentionOnly: true,
      showAllIdle: false,
      activeKey: "",
      idleCap: 1,
    });
    expect(attention.visibleRoots.map((t) => t.node.session_id)).toEqual(["needs-1"]);
  });

  it("summarizes descendant own statuses accurately across nested levels", () => {
    const grandChild: SessionTreeView = {
      node: makeNode("gc-1", 2, "Grandchild"),
      rollup: { total: 1 },
      projection: { own_status: "error", status: "error", bucket: "attention", sort_rank: 1, live: true },
    };
    const child1: SessionTreeView = {
      node: makeNode("c-1", 1, "Child 1"),
      rollup: { total: 2 },
      projection: { own_status: "working", status: "error", bucket: "attention", sort_rank: 1, live: true },
      children: [grandChild],
    };
    const child2: SessionTreeView = {
      node: makeNode("c-2", 1, "Child 2"),
      rollup: { total: 1 },
      projection: { own_status: "needs_you", status: "needs_you", bucket: "attention", sort_rank: 0, live: true },
    };
    const root = makeProjectedRoot("root-1", "attention", [child1, child2], { ownStatus: "idle" });

    expect(summarizeDescendants(root)).toEqual({
      total: 3,
      needs_you: 1,
      error: 1,
      working: 1,
      unread: 0,
    });
  });

  it("fetches /sessions/tree?scope=live&limit=200 without double /api/v1 prefix and refreshes on session_tree events", async () => {
    vi.useFakeTimers();
    const grandchild: SessionTreeView = {
      node: makeNode("review-1", 2, "Review config"),
      rollup: { total: 1 },
      projection: {
        own_status: "working",
        status: "working",
        bucket: "running",
        sort_rank: 2,
        live: true,
        title: "Review config",
        worker_name: "review-gwconfig",
      },
    };
    const child: SessionTreeView = {
      node: makeNode("worker-1", 1, "Build config"),
      rollup: { total: 2, working: 2 },
      projection: {
        own_status: "working",
        status: "working",
        bucket: "running",
        sort_rank: 2,
        live: true,
        auto_expand: true,
        title: "Build config",
        worker_name: "build-gw-config",
      },
      children: [grandchild],
    };
    const root: SessionTreeView = {
      node: makeNode("lead-1", 0, "Lead Session"),
      rollup: { total: 3, working: 2, idle: 1 },
      projection: {
        own_status: "idle",
        status: "working",
        bucket: "running",
        sort_rank: 2,
        live: true,
        auto_expand: true,
        title: "Lead Session",
      },
      children: [child],
    };

    apiMock.mockResolvedValue({
      trees: [root],
      counts: { total: 1, active: 1, running: 1, attention: 0, needs_you: 0, unread: 0, trees: 1, history: 0 },
    });

    await renderSidebar();

    expect(host!.textContent).toContain("Lead Session");
    expect(host!.textContent).toContain("build-gw-config");
    expect(host!.textContent).toContain("review-gwconfig");

    // Regression guard: api() already prepends /api/v1, so callers must pass "/sessions/tree?...", never "/api/v1/...".
    expect(apiMock).toHaveBeenCalledTimes(1);
    const requestedPath = String(apiMock.mock.calls[0]?.[0] ?? "");
    expect(requestedPath).toBe("/sessions/tree?scope=live&limit=200");
    expect(requestedPath.startsWith("/api/v1")).toBe(false);

    // Server change event ("session_tree") triggers a debounced refresh.
    expect(eventListeners.has("session_tree")).toBe(true);
    await act(async () => {
      for (const cb of eventListeners.get("session_tree") ?? []) cb();
      vi.advanceTimersByTime(400);
      await Promise.resolve();
    });
    expect(apiMock).toHaveBeenCalledTimes(2);
  });

  it("folds/expands via single inline child pill without a duplicate chip, persists fold state, and auto-reveals active child via holds", async () => {
    const child: SessionTreeView = {
      node: makeNode("worker-1", 1, "Worker task"),
      rollup: { total: 1 },
      projection: {
        own_status: "working",
        status: "working",
        bucket: "running",
        sort_rank: 2,
        live: true,
        title: "Worker task",
        worker_name: "worker-a",
      },
    };
    const root = makeProjectedRoot("lead-1", "running", [child], {
      ownStatus: "idle",
      status: "working",
      autoExpand: true,
      title: "Lead Session",
    });

    apiMock.mockResolvedValue({
      trees: [root],
      counts: { total: 1, active: 1, running: 1, attention: 0, needs_you: 0, unread: 0, trees: 1, history: 0 },
    });

    await renderSidebar("");

    // Starts expanded (auto_expand=true): single inline toggle on the parent row.
    const toggle = () => host!.querySelector<HTMLButtonElement>('[data-live-tree-node="devbox/lead-1"] button[data-live-tree-toggle]')!;
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    const childrenBox = () => host!.querySelector<HTMLElement>('[data-live-tree-children="devbox/lead-1"]')!;
    expect(childrenBox().hasAttribute("inert")).toBe(false);

    // Clicking the inline toggle collapses the subtree and displays the folded child status mark inside the same pill.
    await act(async () => {
      toggle().click();
      await Promise.resolve();
    });
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    expect(childrenBox().hasAttribute("inert")).toBe(true);
    expect(localStorage.getItem("fold:live-tree:devbox/lead-1")).toBe("1");
    expect(toggle().querySelector('[data-state="working"]')).toBeTruthy();
    expect(toggle().textContent).toContain("1");

    // Navigating to a descendant auto-reveals the manually folded parent (`holds`), and marks the child aria-current="page".
    await renderSidebar("s:devbox/worker-1");
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
    expect(childrenBox().hasAttribute("inert")).toBe(false);
    const activeLink = host!.querySelector<HTMLAnchorElement>('[data-live-tree-node="devbox/worker-1"] a[aria-current="page"]');
    expect(activeLink).toBeTruthy();

    // Collapsing again hides children; clicking the toggle re-expands them.
    await act(async () => {
      toggle().click();
      await Promise.resolve();
    });
    expect(toggle().getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      toggle().click();
      await Promise.resolve();
    });
    expect(toggle().getAttribute("aria-expanded")).toBe("true");
  });

  it("supports grouping (status / project / machine), quick filter chips, fold-all, board jump, and error retry", async () => {
    mockStoreState.machines = [
      { id: "devbox", name: "Devbox", online: true },
      { id: "mac", name: "MacBook", online: true },
    ];
    const child = makeProjectedRoot("child-1", "running", undefined, { title: "Subtask", ownStatus: "working" });
    const t1 = makeProjectedRoot("att-1", "attention", undefined, {
      machineId: "devbox",
      project: "persona",
      status: "needs_you",
      title: "Approval needed",
      preview: "Approve deploy?",
    });
    const t2 = makeProjectedRoot("run-1", "running", [child], {
      machineId: "mac",
      project: "remi",
      status: "working",
      title: "Build pipeline",
      activity: "Running tests",
    });

    apiMock.mockRejectedValueOnce(new Error("hub timeout")).mockResolvedValue({
      trees: [t1, t2],
      counts: { total: 2, active: 2, running: 1, attention: 1, needs_you: 1, unread: 0, trees: 1, history: 0 },
    });

    await renderSidebar();

    // First failed request renders ListError with Retry button rather than silently claiming no sessions.
    const retryBtn = [...host!.querySelectorAll("button")].find((b) => b.textContent?.includes("Retry") || b.textContent?.includes("重试"));
    expect(retryBtn).toBeTruthy();

    await act(async () => {
      retryBtn!.click();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(host!.textContent).toContain("Approval needed");
    expect(host!.textContent).toContain("Build pipeline");

    // Quick filter to Trees shows only the tree root and hides the standalone attention root.
    const filterGroup = host!.querySelector('[role="radiogroup"][aria-label*="filter"], [role="radiogroup"][aria-label*="筛选"]')!;
    const treesChip = [...filterGroup.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) =>
      (b.textContent ?? "").match(/Trees|会话树/),
    )!;
    await act(async () => {
      treesChip.click();
      await Promise.resolve();
    });
    expect(host!.textContent).toContain("Build pipeline");
    expect(host!.textContent).not.toContain("Approval needed");

    // Reset filter to All.
    const allChip = filterGroup.querySelectorAll<HTMLButtonElement>('[role="radio"]')[0]!;
    await act(async () => {
      allChip.click();
      await Promise.resolve();
    });
    expect(host!.textContent).toContain("Approval needed");

    // Switch grouping to Project and verify both project headings appear.
    const groupingGroup = host!.querySelectorAll('[role="radiogroup"]')[0]!;
    const projectBtn = groupingGroup.querySelectorAll<HTMLButtonElement>('[role="radio"]')[1]!;
    await act(async () => {
      projectBtn.click();
      await Promise.resolve();
    });
    expect(host!.textContent).toContain("persona");
    expect(host!.textContent).toContain("remi");

    // Fold-all button collapses all groups & trees, then expands them again.
    const foldAll = () => host!.querySelector<HTMLButtonElement>('[data-testid="live-sessions-fold-all"]')!;
    expect(foldAll()).toBeTruthy();
    await act(async () => {
      foldAll().click();
      await Promise.resolve();
    });
    expect(foldAll().getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      foldAll().click();
      await Promise.resolve();
    });
    expect(foldAll().getAttribute("aria-expanded")).toBe("true");

    // Row menu button is present without shifting or overlapping the child toggle.
    const rowMenuBtn = host!.querySelector<HTMLButtonElement>('[data-live-tree-node="mac/run-1"] button[data-live-row-menu]');
    expect(rowMenuBtn).toBeTruthy();
  });

  it("groups by project ID and keeps unassigned places in Unsorted", async () => {
    apiMock.mockResolvedValue({
      trees: [
        makeProjectedRoot("run-1", "running", undefined, { title: "First", project: "Release", projectId: "north", place: "worktree-a" }),
        makeProjectedRoot("run-2", "running", undefined, { title: "Second", project: "Release", projectId: "south", place: "worktree-a" }),
        makeProjectedRoot("run-3", "running", undefined, { title: "Third", project: "Release", projectId: "north", place: "worktree-b" }),
        makeProjectedRoot("run-4", "running", undefined, { title: "Fourth", place: "worktree-a" }),
      ],
    });
    await renderSidebar();
    const grouping = host!.querySelectorAll('[role="radiogroup"]')[0]!;
    const project = grouping.querySelectorAll<HTMLButtonElement>('[role="radio"]')[1]!;
    await act(async () => project.click());
    const headings = [...host!.querySelectorAll("[data-sidebar-group-heading]")].map((el) => el.textContent ?? "");
    expect(headings.filter((label) => label.includes("Release"))).toHaveLength(2);
    expect(headings.filter((label) => /Unsorted|未归类|未分類/.test(label))).toHaveLength(1);
    expect(headings.some((label) => label.includes("worktree"))).toBe(false);
    expect(host!.querySelector('[data-live-tree-node="devbox/run-4"]')?.textContent).toContain("worktree-a");
  });

  it("makes a project's own node its folder heading: the manager is not repeated as a row and its name opens it", async () => {
    const child = makeProjectedRoot("child-1", "running", undefined, { title: "Child work", project: "persona-core", projectId: "persona-core" });
    const manager = makeProjectedRoot("pn_core", "idle", [child], { title: "persona-core", project: "persona-core", projectId: "persona-core", status: "working", ownStatus: "needs_you" });
    manager.node.kind = "project";
    manager.projection!.hibernated = true;
    const filed = makeProjectedRoot("run-9", "idle", undefined, { title: "Filed elsewhere", project: "persona-core", projectId: "persona-core" });
    const idle = makeProjectedRoot("pn_idle", "idle", undefined, { title: "quiet", project: "quiet", projectId: "quiet" });
    idle.node.kind = "project";
    const projects = [
      { id: "persona-core", name: "persona-core", status: "active", master_direction_id: "c-core", manager: { direction_id: "c-core", machine_id: "devbox", session_id: "c-core", state: "hibernated" } },
      { id: "quiet", name: "quiet", status: "active", master_direction_id: "c-quiet", manager: { direction_id: "c-quiet", state: "not_started" } },
    ];
    apiMock.mockImplementation((path: string, opts?: { method?: string }) => {
      if (path.startsWith("/sessions/tree")) return Promise.resolve({ trees: [manager, filed, idle] });
      if (path === "/projects") return Promise.resolve({ projects });
      if (path === "/projects/quiet/manager/open" && opts?.method === "POST") {
        return Promise.resolve({ direction_id: "c-quiet", machine_id: "devbox", session_id: "c-quiet", state: "running" });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    });
    localStorage.setItem("persona.liveSidebarGrouping", "project");
    await renderSidebar("j:c-core");
    await act(async () => { for (let i = 0; i < 10; i++) await Promise.resolve(); });

    const folder = host!.querySelector<HTMLElement>('[data-project-folder="persona-core"]')!;
    expect(folder).toBeTruthy();
    // the heading carries the manager's own state, and its open conversation marks it current
    expect(folder.dataset.managerState).toBe("needs_you");
    expect(folder.querySelector("[data-project-folder-hint]")?.textContent).toMatch(/Hibernated|已休眠|休止中/);
    expect(folder.querySelector("[data-project-folder-open]")?.getAttribute("aria-current")).toBe("page");
    // the manager is the heading, never a row; its children and the project's other sessions are the rows, and the
    // count says exactly those
    expect(host!.querySelector('[data-live-tree-node="devbox/pn_core"]')).toBeNull();
    const group = folder.closest("[data-sidebar-group]")!;
    const rows = [...group.querySelectorAll<HTMLElement>("[data-live-tree-node]")].map((el) => el.dataset.liveTreeNode);
    expect(rows).toEqual(["devbox/child-1", "devbox/run-9"]);
    expect(folder.textContent).toContain("2");

    // the chevron folds the folder without opening anything
    const toggle = folder.querySelector<HTMLButtonElement>("[data-project-folder-toggle]")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    await act(async () => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(navigateMock).not.toHaveBeenCalled();

    // the name opens the started manager on the Persona page
    await act(async () => folder.querySelector<HTMLButtonElement>("[data-project-folder-open]")!.click());
    await act(async () => { for (let i = 0; i < 10; i++) await Promise.resolve(); });
    expect(navigateMock).toHaveBeenLastCalledWith(expect.objectContaining({ name: "persona", sid: "c-core" }));
    expect(apiMock.mock.calls.some(([path]) => String(path).endsWith("/manager/open"))).toBe(false);

    // a manager that has not started is opened through the hub first, then shown
    const quiet = host!.querySelector<HTMLElement>('[data-project-folder="quiet"]')!;
    await act(async () => quiet.querySelector<HTMLButtonElement>("[data-project-folder-open]")!.click());
    await act(async () => { for (let i = 0; i < 10; i++) await Promise.resolve(); });
    expect(apiMock).toHaveBeenCalledWith("/projects/quiet/manager/open", expect.objectContaining({ method: "POST" }));
    expect(navigateMock).toHaveBeenLastCalledWith(expect.objectContaining({ name: "persona", sid: "c-quiet" }));
    expect(host!.querySelector('[data-live-tree-node="devbox/pn_idle"]')).toBeNull();
  });

  it("lists only work sessions: a project node and a leader's conversation are no rows, their live children are, and every count follows", async () => {
    const kidA = makeProjectedRoot("kid-a", "running", undefined, { title: "Kid A", project: "persona-core", projectId: "persona-core", status: "working" });
    kidA.projection!.sort_at = "2026-12-04T10:00:00Z";
    const grandchild = makeProjectedRoot("grand-1", "running", undefined, { title: "Grandchild" });
    const kidB = makeProjectedRoot("kid-b", "attention", [grandchild], { title: "Kid B", project: "persona-core", projectId: "persona-core", status: "needs_you" });
    const gone = makeProjectedRoot("kid-old", "idle", undefined, { title: "Finished long ago", project: "persona-core", projectId: "persona-core" });
    gone.projection!.live = false;
    gone.projection!.bucket = "history" as never;
    // the project node is its manager: working itself, and rolled up from its children
    const manager = makeProjectedRoot("pn_core", "running", [kidA, kidB, gone], { title: "persona-core", project: "persona-core", projectId: "persona-core", status: "working", ownStatus: "working" });
    manager.node.kind = "project";
    // a leader that spawned an Agent is a tree root too: its conversation belongs under Persona chats
    const leaderKid = makeProjectedRoot("leader-kid", "running", undefined, { title: "Leader's agent", status: "working" });
    const leader = makeProjectedRoot("lead-1", "running", [leaderKid], { title: "Unsorted leader", status: "working" });
    const resumed = makeProjectedRoot("node-1", "running", undefined, { title: "Continued", status: "working" });
    resumed.projection!.sort_at = "2026-12-04T09:00:00Z";
    resumed.node.resume_handle = "conv-2";
    (mockStoreState as Record<string, unknown>).assistant = { machine_id: "devbox", main: "main", leaders: ["lead-1"], conversations: [] };
    apiMock.mockImplementation((path: string) => {
      if (path.startsWith("/sessions/tree")) {
        return Promise.resolve({
          trees: [manager, leader, resumed],
          // the hub's forest-wide counts include the assistant's own conversations
          counts: { total: 3, active: 3, running: 3, attention: 0, needs_you: 0, unread: 0, trees: 2, history: 0 },
        });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    });
    localStorage.setItem("persona.liveSidebarGrouping", "status");
    try {
      await renderSidebar();
      await act(async () => { for (let i = 0; i < 10; i++) await Promise.resolve(); });

      const rootRows = () => [...host!.querySelectorAll<HTMLElement>("[data-live-tree-node]")]
        .filter((el) => !el.parentElement?.closest("[data-live-tree-node]"))
        .map((el) => el.dataset.liveTreeNode);
      expect(host!.querySelector('[data-live-tree-node="devbox/pn_core"]')).toBeNull();
      expect(host!.querySelector('[data-live-tree-node="devbox/lead-1"]')).toBeNull();
      expect(host!.querySelector('[data-live-tree-node="devbox/kid-old"]')).toBeNull();
      // the lifted children are top-level rows in their own buckets, in the hub's order, each with its own subtree
      expect(rootRows()).toEqual(["devbox/kid-b", "devbox/kid-a", "devbox/node-1", "devbox/leader-kid"]);
      expect(host!.querySelector('[data-live-tree-node="devbox/kid-b"] [data-live-tree-node="devbox/grand-1"]')).not.toBeNull();
      // a resumed node opens its own conversation
      expect(host!.querySelector<HTMLAnchorElement>('[data-live-tree-node="devbox/node-1"] a')!.getAttribute("href")).toContain("conv-2");

      // counts are of the rows shown: running 3 (kid-a, node-1, leader-kid), not the project node or the leader
      const chips = [...host!.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] [role="radio"]')].map((b) => b.getAttribute("aria-label") ?? b.textContent);
      expect(chips.find((l) => /Working|运行中/.test(l ?? ""))).toMatch(/ 3$/);
      expect(chips.find((l) => /Trees|会话树/.test(l ?? ""))).toMatch(/ 1$/);
      const runningGroup = [...host!.querySelectorAll<HTMLElement>("[data-sidebar-group]")].filter((g) => !g.querySelector("[data-sidebar-group]")).find((g) => /运行中|Running/.test(g.querySelector("[data-sidebar-group-heading]")?.textContent ?? ""))!;
      expect(runningGroup.querySelector("[data-sidebar-group-heading]")?.textContent).toContain("3");
      expect(runningGroup.querySelectorAll("[data-live-tree-node]").length).toBe(3);

      // By machine lists the same rows
      const grouping = host!.querySelectorAll('[role="radiogroup"]')[0]!;
      await act(async () => grouping.querySelectorAll<HTMLButtonElement>('[role="radio"]')[2]!.click());
      expect(rootRows()).toEqual(["devbox/kid-b", "devbox/kid-a", "devbox/node-1", "devbox/leader-kid"]);
    } finally {
      delete (mockStoreState as Record<string, unknown>).assistant;
    }
  });

  it("renders a Pinned section in pin order without duplicating rows and offers Archived agents in the header list menu", async () => {
    mockStoreState.features = ["agent_session_archives"];
    mockStoreState.pins = { sessions: ["devbox/run-2", "devbox/run-1"], spaces: [] };

    const t1 = makeProjectedRoot("run-1", "running", undefined, { title: "First pinned second" });
    const t2 = makeProjectedRoot("run-2", "idle", undefined, { title: "Newest pinned first" });
    const t3 = makeProjectedRoot("run-3", "running", undefined, { title: "Regular running" });

    apiMock.mockResolvedValue({
      trees: [t1, t3, t2],
      counts: { total: 3, active: 3, running: 2, attention: 0, needs_you: 0, unread: 0, trees: 0, history: 0 },
    });

    await renderSidebar();

    // Pinned section appears first in pins.sessions order, and pinned nodes do not duplicate below.
    const pinnedBox = host!.querySelector<HTMLElement>("[data-live-pinned-section]");
    expect(pinnedBox).toBeTruthy();
    const pinnedNodes = [...pinnedBox!.querySelectorAll<HTMLElement>("[data-live-tree-node]")].map((el) =>
      el.getAttribute("data-live-tree-node"),
    );
    expect(pinnedNodes).toEqual(["devbox/run-2", "devbox/run-1"]);
    expect(host!.querySelectorAll('[data-live-tree-node="devbox/run-1"]')).toHaveLength(1);
    expect(host!.querySelectorAll('[data-live-tree-node="devbox/run-2"]')).toHaveLength(1);
    expect(host!.querySelectorAll('[data-live-tree-node="devbox/run-3"]')).toHaveLength(1);

    // Header list menu opens and navigates to Archived agents.
    const listMenuBtn = host!.querySelector<HTMLButtonElement>('[data-testid="live-sessions-list-menu"]')!;
    expect(listMenuBtn).toBeTruthy();
    await act(async () => {
      listMenuBtn.click();
      await Promise.resolve();
    });
    const archivedItem = [...document.body.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) =>
      (el.textContent ?? "").match(/Archived|已归档/),
    );
    expect(archivedItem).toBeTruthy();
    await act(async () => {
      archivedItem!.click();
      await Promise.resolve();
    });
    expect(navigateMock).toHaveBeenCalledWith({ name: "agent-archives" });
  });

  it("counts only active descendants and lazy-loads dormant children and dormant roots on click", async () => {
    const activeChild = makeProjectedRoot("child-active", "running", undefined, { title: "Active worker", status: "working", ownStatus: "working" });
    const dormantChild = makeProjectedRoot("child-done", "idle", undefined, { title: "Completed worker", status: "offline", ownStatus: "offline" });
    dormantChild.node.state = "completed";
    dormantChild.projection!.live = false;
    dormantChild.projection!.bucket = "history" as never;

    const lead = makeProjectedRoot("lead-1", "running", [activeChild], { title: "Lead session", status: "working", ownStatus: "working", autoExpand: true });
    lead.projection!.dormant_children = 1;

    const dormantRoot = makeProjectedRoot("old-root", "idle", undefined, { title: "Old dormant root", status: "offline", ownStatus: "offline" });
    dormantRoot.node.state = "completed";
    dormantRoot.projection!.live = false;
    dormantRoot.projection!.bucket = "history" as never;
    dormantRoot.projection!.sort_at = "2026-11-01T08:00:00Z";
    const newerDormantRoot = makeProjectedRoot("newer-root", "idle", undefined, { title: "Newer dormant root", status: "offline", ownStatus: "offline" });
    newerDormantRoot.node.state = "completed";
    newerDormantRoot.projection!.live = false;
    newerDormantRoot.projection!.bucket = "history" as never;
    newerDormantRoot.projection!.sort_at = "2026-11-20T08:00:00Z";

    apiMock.mockImplementation((path: string) => {
      if (path === "/sessions/tree?scope=live&limit=200") {
        return Promise.resolve({
          trees: [lead],
          counts: { total: 3, active: 1, running: 1, attention: 0, needs_you: 0, unread: 0, trees: 1, history: 2 },
          dormant_roots: 2,
        });
      }
      if (path === "/sessions/tree?machine_id=devbox&session_id=lead-1&include_dormant=1") {
        return Promise.resolve({
          ...lead,
          children: [activeChild, dormantChild],
        });
      }
      if (path === "/sessions/tree?scope=dormant&include_dormant=1&limit=200") {
        return Promise.resolve({
          trees: [dormantRoot, newerDormantRoot],
          counts: { total: 3, active: 1, running: 1, attention: 0, needs_you: 0, unread: 0, trees: 1, history: 2 },
        });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    });

    await renderSidebar();
    await act(async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); });

    // Active child count pill shows 1 (excludes dormant child), and dormant child is not rendered yet.
    const leadToggle = host!.querySelector<HTMLButtonElement>('[data-live-tree-node="devbox/lead-1"] button[data-live-tree-toggle]');
    expect(leadToggle?.textContent?.trim()).toBe("1");
    expect(host!.textContent).not.toContain("Completed worker");
    expect(host!.textContent).not.toContain("Old dormant root");

    // Click node-level dormant toggle -> lazy-loads dormant child.
    const nodeDormantBtn = host!.querySelector<HTMLButtonElement>('[data-live-tree-dormant-toggle="devbox/lead-1"]');
    expect(nodeDormantBtn).not.toBeNull();
    await act(async () => nodeDormantBtn!.click());
    await act(async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); });
    expect(apiMock).toHaveBeenCalledWith("/sessions/tree?machine_id=devbox&session_id=lead-1&include_dormant=1");
    expect(host!.querySelector('[data-live-tree-dormant-list="devbox/lead-1"]')?.textContent).toContain("Completed worker");

    // Root-level history section shows the hub's dormant_roots count and loads nothing until clicked.
    const rootDormantBtn = host!.querySelector<HTMLButtonElement>('[data-testid="sidebar-dormant-roots-toggle"]');
    expect(rootDormantBtn).not.toBeNull();
    expect(rootDormantBtn!.textContent).toContain("2");
    expect(apiMock).not.toHaveBeenCalledWith("/sessions/tree?scope=dormant&include_dormant=1&limit=200");
    await act(async () => rootDormantBtn!.click());
    await act(async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); });
    expect(apiMock).toHaveBeenCalledWith("/sessions/tree?scope=dormant&include_dormant=1&limit=200");
    const list = host!.querySelector('[data-testid="sidebar-dormant-roots-list"]');
    expect(list?.textContent).toContain("Old dormant root");
    // Most recent activity first.
    const order = [...list!.querySelectorAll("[data-live-tree-node]")].map((el) => el.getAttribute("data-live-tree-node"));
    expect(order.slice(0, 2)).toEqual(["devbox/newer-root", "devbox/old-root"]);
    // Collapsing hides the list without another request.
    await act(async () => rootDormantBtn!.click());
    expect(host!.querySelector('[data-testid="sidebar-dormant-roots-list"]')).toBeNull();
  });

  it("keeps a just-ended session visible and dimmed, and hides the history section when nothing is dormant", async () => {
    const justEnded = makeProjectedRoot("just-ended", "idle", undefined, { title: "Just finished", status: "offline", ownStatus: "offline" });
    justEnded.node.state = "completed";
    justEnded.projection!.live = false;
    justEnded.projection!.bucket = "history" as never;
    justEnded.projection!.sort_at = new Date(Date.now() - 10 * 60 * 1000).toISOString();
    const recentChild = makeProjectedRoot("child-just-done", "idle", undefined, { title: "Child just done", status: "offline", ownStatus: "offline" });
    recentChild.node.state = "completed";
    recentChild.projection!.live = false;
    recentChild.projection!.sort_at = new Date(Date.now() - 5 * 60 * 1000).toISOString();
    // An idle lead keeps the idle section (where recently ended roots are listed) unfolded by default.
    const lead = makeProjectedRoot("lead-1", "idle", [recentChild], { title: "Lead session", status: "idle", ownStatus: "idle", autoExpand: true });

    apiMock.mockImplementation((path: string) => {
      if (path === "/sessions/tree?scope=live&limit=200") {
        return Promise.resolve({
          trees: [lead, justEnded],
          counts: { total: 2, active: 1, running: 0, attention: 0, needs_you: 0, unread: 0, trees: 1, history: 1 },
        });
      }
      return Promise.reject(new Error(`unexpected ${path}`));
    });

    await renderSidebar();
    await act(async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); });

    const ended = host!.querySelector('[data-live-tree-node="devbox/just-ended"]');
    expect(ended).not.toBeNull();
    expect(ended!.getAttribute("data-live-tree-ended")).toBe("true");
    // A recently ended child stays under its lead instead of folding into the dormant toggle.
    expect(host!.querySelector('[data-live-tree-node="devbox/child-just-done"]')).not.toBeNull();
    expect(host!.querySelector('[data-live-tree-dormant-toggle="devbox/lead-1"]')).toBeNull();
    expect(host!.querySelector('[data-live-tree-node="devbox/lead-1"]')!.getAttribute("data-live-tree-ended")).toBeNull();
    // No dormant roots: no history section.
    expect(host!.querySelector('[data-testid="sidebar-dormant-roots-toggle"]')).toBeNull();
  });
});
