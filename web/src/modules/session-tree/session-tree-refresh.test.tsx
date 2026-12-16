// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type {
  AssistantSessionAdapter,
  ExecutionPoolSummary,
  SessionTreeListResponse,
  SessionTreeView,
} from "./contracts";
import { SessionTreeRefresher, type SessionTreeRefreshSink } from "./session-tree-refresh";
import { SessionTreeWorkspace } from "./SessionTreeWorkspace";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve(value: T): void;
  reject(err: unknown): void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const flush = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

function view(sessionId: string, title: string, children: SessionTreeView[] = []): SessionTreeView {
  return {
    node: {
      machine_id: "macbook",
      session_id: sessionId,
      root_machine_id: "macbook",
      root_session_id: "lead",
      depth: sessionId === "lead" ? 0 : 1,
      kind: "session",
      title,
      state: "active",
      workspace: { mode: "shared_ro", path: "/repo", auto_commit: false },
      policy: { max_depth: 3, max_active_children: 2, max_tree_active: 6, allow_write: true, allow_outbound: false },
    },
    rollup: { total: 1 + children.length, active: 1 + children.length },
    projection: { own_status: "working", status: "working", bucket: "running", sort_rank: 0, persisted: true },
    children,
  };
}

function fakeAdapter(overrides: Partial<AssistantSessionAdapter>): AssistantSessionAdapter {
  const fail = () => Promise.reject(new Error("not used in this test"));
  return {
    id: "fake",
    label: "Fake",
    listTrees: vi.fn(() => Promise.resolve([])),
    listProjectedTrees: vi.fn(() => Promise.resolve({ trees: [] } as SessionTreeListResponse)),
    getTree: vi.fn(fail),
    listPools: vi.fn(() => Promise.resolve([] as ExecutionPoolSummary[])),
    registerRoot: vi.fn(fail),
    spawnChild: vi.fn(fail),
    updateState: vi.fn(fail),
    updateConfig: vi.fn(fail),
    reparent: vi.fn(fail),
    cancelSubtree: vi.fn(fail),
    sendPrompt: vi.fn(() => Promise.resolve()),
    ...overrides,
  };
}

function recordingSink() {
  const direct: (SessionTreeView | null)[] = [];
  const forests: SessionTreeView[][] = [];
  const pools: ExecutionPoolSummary[][] = [];
  const loading: boolean[] = [];
  const errors: (string | null)[] = [];
  const sink: SessionTreeRefreshSink = {
    applyForest: (trees) => forests.push(trees),
    applyDirect: (v) => direct.push(v),
    applyPools: (p) => pools.push(p),
    setLoading: (v) => loading.push(v),
    setError: (e) => errors.push(e),
  };
  return { sink, direct, forests, pools, loading, errors };
}

const POOL: ExecutionPoolSummary = { id: "pool-1", alias: "pool", launcher: "claude" } as ExecutionPoolSummary;

describe("SessionTreeRefresher (embedded board)", () => {
  it("never lists the whole forest and finishes loading as soon as getTree returns, even with slow pools", async () => {
    const pools = deferred<ExecutionPoolSummary[]>();
    const adapter = fakeAdapter({
      getTree: vi.fn(() => Promise.resolve(view("lead", "Lead"))),
      listPools: vi.fn(() => pools.promise),
    });
    const rec = recordingSink();
    const refresher = new SessionTreeRefresher(adapter, { mid: "macbook", sid: "lead" }, rec.sink);

    await refresher.refresh(false);

    expect(adapter.listProjectedTrees).not.toHaveBeenCalled();
    expect(adapter.listTrees).not.toHaveBeenCalled();
    expect(rec.direct.map((v) => v?.node.session_id)).toEqual(["lead"]);
    expect(rec.loading).toEqual([true, false]);
    expect(rec.pools).toEqual([]);

    pools.resolve([POOL]);
    await flush();
    expect(rec.pools).toEqual([[POOL]]);
  });

  it("degrades quietly when pools fail", async () => {
    const adapter = fakeAdapter({
      getTree: vi.fn(() => Promise.resolve(view("lead", "Lead"))),
      listPools: vi.fn(() => Promise.reject(new Error("pools down"))),
    });
    const rec = recordingSink();
    await new SessionTreeRefresher(adapter, { mid: "macbook", sid: "lead" }, rec.sink).refresh(false);
    await flush();
    expect(rec.errors.filter(Boolean)).toEqual([]);
    expect(rec.direct).toHaveLength(1);
  });

  it("keeps the last good subtree when a background refresh fails", async () => {
    const getTree = vi
      .fn<AssistantSessionAdapter["getTree"]>()
      .mockResolvedValueOnce(view("lead", "Lead"))
      .mockRejectedValueOnce(new Error("timeout"));
    const rec = recordingSink();
    const refresher = new SessionTreeRefresher(fakeAdapter({ getTree }), { mid: "macbook", sid: "lead" }, rec.sink);

    await refresher.refresh(false);
    await refresher.refresh(true);

    expect(getTree).toHaveBeenCalledTimes(2);
    expect(rec.direct.map((v) => v?.node.session_id)).toEqual(["lead"]);
    expect(rec.errors.filter(Boolean)).toEqual([]);
  });

  it("reports an error only when the first load has nothing to show", async () => {
    const rec = recordingSink();
    const adapter = fakeAdapter({ getTree: vi.fn(() => Promise.reject(new Error("hub unreachable"))) });
    await new SessionTreeRefresher(adapter, { mid: "macbook", sid: "lead" }, rec.sink).refresh(false);
    expect(rec.direct).toEqual([]);
    expect(rec.errors.at(-1)).toBe("hub unreachable");
    expect(rec.loading).toEqual([true, false]);
  });

  it("drops a stale response that arrives after a newer one", async () => {
    const first = deferred<SessionTreeView>();
    const second = deferred<SessionTreeView>();
    const getTree = vi
      .fn<AssistantSessionAdapter["getTree"]>()
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);
    const rec = recordingSink();
    const refresher = new SessionTreeRefresher(fakeAdapter({ getTree }), { mid: "macbook", sid: "lead" }, rec.sink);

    const a = refresher.refresh(false);
    const b = refresher.refresh(false);
    second.resolve(view("lead", "Newer"));
    await b;
    first.resolve(view("lead", "Older"));
    await a;

    expect(rec.direct.map((v) => v?.node.title)).toEqual(["Newer"]);
    expect(rec.loading).toEqual([true, true, false]);
  });

  it("coalesces background refreshes while one is in flight", async () => {
    const first = deferred<SessionTreeView>();
    const getTree = vi
      .fn<AssistantSessionAdapter["getTree"]>()
      .mockReturnValueOnce(first.promise)
      .mockResolvedValue(view("lead", "Follow-up"));
    const rec = recordingSink();
    const refresher = new SessionTreeRefresher(fakeAdapter({ getTree }), { mid: "macbook", sid: "lead" }, rec.sink);

    const runs = [refresher.refresh(true), refresher.refresh(true), refresher.refresh(true), refresher.refresh(true)];
    expect(getTree).toHaveBeenCalledTimes(1);
    first.resolve(view("lead", "First"));
    await Promise.all(runs);

    expect(getTree).toHaveBeenCalledTimes(2);
    expect(rec.direct.map((v) => v?.node.title)).toEqual(["First", "Follow-up"]);
  });

  it("ignores responses after dispose", async () => {
    const pending = deferred<SessionTreeView>();
    const rec = recordingSink();
    const refresher = new SessionTreeRefresher(
      fakeAdapter({ getTree: vi.fn(() => pending.promise) }),
      { mid: "macbook", sid: "lead" },
      rec.sink,
    );
    const run = refresher.refresh(false);
    refresher.dispose();
    pending.resolve(view("lead", "Late"));
    await run;
    expect(rec.direct).toEqual([]);
  });

  it("loads the forest in the background only after the board asks for it", async () => {
    const forest = deferred<SessionTreeListResponse>();
    const adapter = fakeAdapter({
      getTree: vi.fn(() => Promise.resolve(view("lead", "Lead"))),
      listProjectedTrees: vi.fn(() => forest.promise),
    });
    const rec = recordingSink();
    const refresher = new SessionTreeRefresher(adapter, { mid: "macbook", sid: "lead" }, rec.sink);

    await refresher.refresh(false);
    expect(adapter.listProjectedTrees).not.toHaveBeenCalled();

    await refresher.wantForest();
    expect(adapter.listProjectedTrees).toHaveBeenCalledTimes(1);
    expect(rec.direct).toHaveLength(2);
    expect(rec.forests).toEqual([]);

    forest.resolve({ trees: [view("lead", "Lead")] });
    await flush();
    expect(rec.forests).toHaveLength(1);
  });
});

describe("SessionTreeRefresher (standalone workspace)", () => {
  it("still waits for the forest and reports a failed first load", async () => {
    const adapter = fakeAdapter({
      listProjectedTrees: vi.fn(() => Promise.reject(new Error("forest failed"))),
    });
    const rec = recordingSink();
    const result = await new SessionTreeRefresher(adapter, undefined, rec.sink).refresh(false);
    expect(result).toBeNull();
    expect(adapter.getTree).not.toHaveBeenCalled();
    expect(rec.errors.at(-1)).toBe("forest failed");
  });

  it("returns the fresh forest to callers", async () => {
    const trees = [view("lead", "Lead")];
    const adapter = fakeAdapter({ listProjectedTrees: vi.fn(() => Promise.resolve({ trees })) });
    const rec = recordingSink();
    expect(await new SessionTreeRefresher(adapter, undefined, rec.sink).refresh(false)).toBe(trees);
    expect(rec.forests).toEqual([trees]);
  });
});

describe("SessionTreeWorkspace embedded board", () => {
  let container: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  });

  afterEach(() => {
    act(() => root.unmount());
    container.remove();
  });

  it("renders the board from getTree alone while the forest and pools would hang", async () => {
    const never = new Promise<never>(() => {});
    const adapter = fakeAdapter({
      getTree: vi.fn(() => Promise.resolve(view("lead", "Lead Session", [view("worker-1", "Worker One")]))),
      listProjectedTrees: vi.fn(() => never),
      listPools: vi.fn(() => never),
    });

    await act(async () => {
      root.render(
        <SessionTreeWorkspace
          path={[]}
          adapter={adapter}
          embeddedSession={{ mid: "macbook", sid: "lead", onOpenChat: () => {} }}
        />,
      );
    });
    await act(async () => {
      await flush();
    });

    expect(adapter.listProjectedTrees).not.toHaveBeenCalled();
    expect(container.textContent).not.toContain("Loading sessions");
    expect(container.textContent).not.toContain("Session node not found");
    expect(container.textContent).toContain("Worker One");
  });
});
