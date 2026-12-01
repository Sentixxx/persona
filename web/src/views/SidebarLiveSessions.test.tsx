// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const { apiMock, eventListeners } = vi.hoisted(() => ({
  apiMock: vi.fn(),
  eventListeners: new Map<string, Set<() => void>>(),
}));

vi.mock("../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/api")>();
  return {
    ...actual,
    api: (...args: unknown[]) => apiMock(...args),
  };
});

vi.mock("../lib/store", () => ({
  useStore: (selector: (s: { machines: Array<{ id: string; name: string }> }) => unknown) =>
    selector({ machines: [{ id: "devbox", name: "devbox" }] }),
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

import type { SessionTreeView } from "../lib/session-tree-wire";
import {
  SidebarLiveSessions,
  sliceVisibleSidebarRoots,
} from "./SidebarLiveSessions";

function makeNode(id: string, depth: number, title = id): SessionTreeView["node"] {
  return {
    machine_id: "devbox",
    session_id: id,
    root_machine_id: "devbox",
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
  bucket: "attention" | "running" | "idle",
  children?: SessionTreeView[],
): SessionTreeView {
  return {
    node: makeNode(id, 0),
    rollup: { total: 1 + (children?.length ?? 0) },
    projection: {
      own_status: bucket === "running" ? "working" : bucket === "attention" ? "needs_you" : "idle",
      status: bucket === "running" ? "working" : bucket === "attention" ? "needs_you" : "idle",
      bucket,
      sort_rank: bucket === "attention" ? 0 : bucket === "running" ? 2 : 4,
      live: true,
      auto_expand: Boolean(children && children.length > 0),
      title: id,
    },
    children,
  };
}

describe("SidebarLiveSessions thin projection renderer", () => {
  let host: HTMLDivElement | null = null;
  let mounted: Root | null = null;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    if (typeof globalThis.ResizeObserver === "undefined") {
      globalThis.ResizeObserver = class {
        observe() {}
        unobserve() {}
        disconnect() {}
      };
    }
    apiMock.mockReset();
    eventListeners.clear();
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

    host = document.createElement("div");
    document.body.appendChild(host);
    mounted = createRoot(host);

    await act(async () => {
      mounted!.render(
        <SidebarLiveSessions
          reg={() => () => {}}
          hover={() => {}}
          activeKey=""
          go={() => () => {}}
          onNewAgent={() => {}}
        />,
      );
      await Promise.resolve();
    });

    expect(host.textContent).toContain("Lead Session");
    expect(host.textContent).toContain("build-gw-config");
    expect(host.textContent).toContain("review-gwconfig");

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
});
