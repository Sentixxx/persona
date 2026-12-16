// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionTreeView } from "../../../lib/session-tree-wire";
import type { Todo } from "../../../lib/todos";

const apiMock = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: (path: string, init?: unknown) => apiMock(path, init),
}));

const { resolveRootOption, resolveNodeDisplayTitle, TodoSessionIssueSection } = await import(
  "./TodoSessionIssueSection"
);

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeView(overrides: Partial<SessionTreeView["node"]>, projection?: SessionTreeView["projection"]): SessionTreeView {
  return {
    node: {
      machine_id: "local",
      session_id: "019f5fa1-41e5-7111-862b-9f11de672fb3",
      root_machine_id: "local",
      root_session_id: "019f5fa1-41e5-7111-862b-9f11de672fb3",
      depth: 0,
      kind: "session",
      state: "active",
      workspace: { mode: "shared_ro" },
      policy: { max_depth: 3, max_active_children: 4, max_tree_active: 8, allow_write: false },
      ...overrides,
    },
    rollup: { total: 1 },
    projection,
  };
}

describe("TodoSessionIssueSection session labels", () => {
  it("uses projection title and place metadata instead of bare UUIDs", () => {
    const tv = makeView(
      {
        machine_id: "dev-1",
        session_id: "019f5fa1-41e5-7111-862b-9f11de672fb3",
        title: "",
      },
      {
        own_status: "idle",
        status: "idle",
        bucket: "idle",
        sort_rank: 3,
        title: "Fix sidebar scrolling",
        full_path: "/home/dev/persona-core",
      },
    );

    const resolved = resolveRootOption(tv, {
      machines: [{ id: "dev-1", name: "Local Box", online: true } as never],
    });
    expect(resolved.hasReadableTitle).toBe(true);
    expect(resolved.optionLabel).toBe("Fix sidebar scrolling · persona-core · Local Box");
  });

  it("falls back to workspace folder + short id when projection title is a bare UUID", () => {
    const tv = makeView(
      {
        machine_id: "local",
        session_id: "019f64cb-cbb1-78b3-92f9-cd639243a8f8",
        title: "",
        workspace: { mode: "shared_ro", path: "/home/dev/wksp" },
      },
      {
        own_status: "offline",
        status: "offline",
        bucket: "history",
        sort_rank: 4,
        title: "019f64cb-cbb1-78b3-92f9-cd639243a8f8",
      },
    );

    const resolved = resolveRootOption(tv);
    expect(resolved.optionLabel).toBe("wksp (019f64cb) · local");
    expect(resolved.optionLabel).not.toContain("019f64cb-cbb1-78b3-92f9-cd639243a8f8");
  });

  it("prefers live store session title for bound nodes", () => {
    const title = resolveNodeDisplayTitle(
      {
        machine_id: "local",
        session_id: "019f6ae6-3678-7e62-a577-592048ace0af",
        title: "",
        workspace: { mode: "shared_ro" },
      },
      {
        sessions: {
          local: [{ machine_id: "local", session_id: "019f6ae6-3678-7e62-a577-592048ace0af", title: "Live Session Title" } as never],
        },
      },
    );
    expect(title).toBe("Live Session Title");
  });
});

describe("TodoSessionIssueSection picker rendering", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 4; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(() => {
    apiMock.mockReset();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
  });

  it("renders readable labels and orders projects and readable recent roots first", async () => {
    apiMock
      .mockResolvedValueOnce({ matches: [] })
      .mockResolvedValueOnce({
        trees: [
          makeView(
            {
              session_id: "019f5fa1-41e5-7111-862b-9f11de672fb3",
              updated_at: "2026-12-01T10:00:00Z",
            },
            {
              own_status: "offline",
              status: "offline",
              bucket: "history",
              sort_rank: 4,
              title: "019f5fa1-41e5-7111-862b-9f11de672fb3",
            },
          ),
          makeView(
            {
              session_id: "019f64cb-cbb1-78b3-92f9-cd639243a8f8",
              kind: "project",
              directories: [{ machine_id: "local", path: "/repo/persona", role: "primary" }],
              updated_at: "2026-12-05T10:00:00Z",
            },
            {
              own_status: "idle",
              status: "idle",
              bucket: "idle",
              sort_rank: 3,
              title: "Persona Core",
            },
          ),
          makeView(
            {
              session_id: "019f6ae6-3678-7e62-a577-592048ace0af",
              updated_at: "2026-12-10T10:00:00Z",
            },
            {
              own_status: "working",
              status: "working",
              bucket: "running",
              sort_rank: 1,
              sort_at: "2026-12-10T10:00:00Z",
              title: "Fix todo handover dialog",
              full_path: "/repo/persona",
            },
          ),
        ],
      });

    const todo: Todo = {
      id: "td-1",
      title: "Fix todo session selector",
      created_at: "2026-12-10T00:00:00Z",
      updated_at: "2026-12-10T00:00:00Z",
    } as Todo;

    await act(async () => {
      root.render(<TodoSessionIssueSection todo={todo} open={true} />);
    });
    await flush();

    const trigger = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes("挂载到项目会话"));
    expect(trigger).toBeTruthy();

    await act(async () => {
      trigger!.click();
    });
    await flush();

    const options = Array.from(host.querySelectorAll("select option")).map((o) => o.textContent);
    expect(options).toEqual([
      "[项目] Persona Core · local [1 目录]",
      "Fix todo handover dialog · persona · local",
      "未命名会话 (019f5fa1) · local",
    ]);
  });

  it("loads only active linked sessions by default, keeps active-only count, and lazy-loads dormant sessions on expand", async () => {
    const activeNode = makeView(
      { session_id: "issue-active", state: "active", title: "Active issue session" },
      { own_status: "working", status: "working", bucket: "running", sort_rank: 2, title: "Active issue session" },
    );
    const dormantNode = makeView(
      { session_id: "issue-done", state: "completed", title: "Finished issue session" },
      { own_status: "offline", status: "offline", bucket: "history", sort_rank: 5, title: "Finished issue session" },
    );

    apiMock.mockImplementation((path: string) => {
      if (path === "/sessions/tree?todo_id=td-lazy&include_dormant=0") {
        return Promise.resolve({
          matches: [{ node: activeNode.node, root: activeNode.node, projection: activeNode.projection }],
          active_count: 1,
          dormant_count: 1,
        });
      }
      if (path === "/sessions/tree?todo_id=td-lazy&include_dormant=1") {
        return Promise.resolve({
          matches: [
            { node: activeNode.node, root: activeNode.node, projection: activeNode.projection },
            { node: dormantNode.node, root: dormantNode.node, projection: dormantNode.projection },
          ],
          active_count: 1,
          dormant_count: 1,
        });
      }
      return Promise.resolve({ matches: [] });
    });

    const todo: Todo = {
      id: "td-lazy",
      title: "Lazy dormant test",
      created_at: "2026-12-10T00:00:00Z",
      updated_at: "2026-12-10T00:00:00Z",
    } as Todo;

    await act(async () => {
      root.render(<TodoSessionIssueSection todo={todo} open={true} />);
    });
    await flush();

    // Initial load requests include_dormant=0 and renders only active session with active-only count (1).
    expect(apiMock.mock.calls.map((c) => c[0])).toContain("/sessions/tree?todo_id=td-lazy&include_dormant=0");
    expect(host.textContent).toContain("(1)");
    expect(host.textContent).toContain("Active issue session");
    expect(host.textContent).not.toContain("Finished issue session");

    // Clicking the dormant toggle lazy-loads include_dormant=1 and reveals the dormant session.
    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="todo-dormant-sessions-toggle"]');
    expect(toggle).not.toBeNull();
    await act(async () => {
      toggle!.click();
    });
    await flush();

    expect(apiMock.mock.calls.map((c) => c[0])).toContain("/sessions/tree?todo_id=td-lazy&include_dormant=1");
    expect(host.querySelector('[data-testid="todo-dormant-sessions-list"]')?.textContent).toContain("Finished issue session");
  });

  it("keeps a just-finished linked session listed but out of the active count", async () => {
    const activeNode = makeView(
      { session_id: "issue-active", state: "active", title: "Active issue session" },
      { own_status: "working", status: "working", bucket: "running", sort_rank: 2, title: "Active issue session" },
    );
    const justDone = makeView(
      { session_id: "issue-just-done", state: "completed", title: "Just finished session" },
      {
        own_status: "offline",
        status: "offline",
        bucket: "history",
        sort_rank: 5,
        title: "Just finished session",
        sort_at: new Date(Date.now() - 15 * 60 * 1000).toISOString(),
      },
    );
    apiMock.mockImplementation((path: string) => {
      if (path === "/sessions/tree?todo_id=td-recent&include_dormant=0") {
        return Promise.resolve({
          matches: [
            { node: activeNode.node, root: activeNode.node, projection: activeNode.projection },
            { node: justDone.node, root: justDone.node, projection: justDone.projection },
          ],
          active_count: 1,
          dormant_count: 0,
        });
      }
      return Promise.resolve({ matches: [] });
    });
    const todo: Todo = {
      id: "td-recent",
      title: "Recently finished test",
      created_at: "2026-12-10T00:00:00Z",
      updated_at: "2026-12-10T00:00:00Z",
    } as Todo;

    await act(async () => {
      root.render(<TodoSessionIssueSection todo={todo} open={true} />);
    });
    await flush();

    expect(host.textContent).toContain("Just finished session");
    expect(host.textContent).toContain("Active issue session");
    expect(host.textContent).toContain("(1)");
    expect(host.textContent).not.toContain("(2)");
    expect(host.querySelector('[data-testid="todo-dormant-sessions-toggle"]')).toBeNull();
  });
});
