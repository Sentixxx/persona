import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { layoutWireBody, mergeManifests, normalizeManifest, safeSource, saveLayout, setWorkspacePrefixes, workspacePrefixesFromComponents } from "../src/api";
import { currentNav } from "../src/router";
import { normalizeBlockView } from "../src/sdui/normalize";
import { BlockRenderer, type Ctx } from "../src/sdui/Renderer";
import type { Item } from "../src/types";

const A = "/api/v1/cap-workspace";
const ctx: Ctx = { onAction: () => undefined, state: {}, setState: () => undefined };
const html = (v: ReturnType<typeof normalizeBlockView>) => renderToStaticMarkup(createElement(BlockRenderer, { view: v, ctx }));
const items = (v: ReturnType<typeof normalizeBlockView>): Item[] => v.sections.flatMap((s) => s.items);

// Shapes below mirror server/internal/capbridge/views.go.
const poolsStrip = {
  key: "pools-strip", title: "Pools", status: "ready",
  primitives: [
    { type: "statGrid", stats: [{ label: "Ready", value: 2 }, { label: "Slots", value: 5 }, { label: "Unlimited", value: 0 }] },
    { type: "progress", title: "Capped usage", value: 3, max: 8 },
    { type: "row", title: "Manage pools", action: { type: "open_route", label: "Manage pools", path: "/w/exec_pools" } },
  ],
};
const poolsPage = {
  key: "pools-page", title: "Pools", status: "ready",
  primitives: [
    { type: "card", id: "p1", title: "Laptop", description: "Local pool", status: "ready", status_label: "Ready",
      primitives: [{ type: "statGrid", stats: [{ label: "Active", value: 1 }] }] },
    { type: "options", key: "node_pools", options: [{ value: "", label: "Default" }, { value: "p1", label: "Laptop" }] },
    { type: "picker", key: "slot-a", title: "Planner", value: "p1", value_key: "pool_id", options: [{ value: "", label: "Default" }, { value: "p1", label: "Laptop" }],
      action: { type: "post", label: "Choose", path: `${A}/actions/pools/slot`, payload: { slot_id: "slot-a" } } },
    { type: "toggle", key: "slot-a", title: "Planner", value: true, value_key: "enabled", disabled: false,
      action: { type: "post", label: "Use", path: `${A}/actions/pools/toggle`, payload: { slot_id: "slot-a" } } },
  ],
};
const treePage = {
  key: "tree-page", title: "Trees", status: "ready",
  primitives: [
    { type: "filterChips", value: "all", options: [{ value: "all", label: "All", source: `${A}/ui/tree-page?filter=all` }, { value: "error", label: "Error", source: `${A}/ui/tree-page?filter=error` }] },
    { type: "disclosureList", items: [
      { id: "session:m1/root", parent_id: "", title: "Root", status: "working", status_label: "Working", actions: [{ type: "open_sheet", label: "Details", path: `${A}/ui/tree-node/session:m1%2Froot` }] },
      { id: "session:m1/kid", parent_id: "session:m1/root", title: "Kid", status: "error", status_label: "Error", actions: [{ type: "open_sheet", label: "Details", path: `${A}/ui/tree-node/session:m1%2Fkid` }] },
    ] },
  ],
};
const treeNode = {
  key: "tree-node", title: "Kid", status: "ready",
  primitives: [
    { type: "breadcrumb", items: [{ title: "Root", action: { type: "open_sheet", label: "Details", path: `${A}/ui/tree-node/session:m1%2Froot` } }, { title: "Kid" }] },
    { type: "list", key: "events", title: "Recent events", items: [{ id: "e1", status: "report", title: "Done", at: "2026-01-01T00:00:00Z" }] },
    { type: "fileTree", title: "Changes", files: [{ path: "a.go", worktree: "M", added: 3, deleted: 1 }], diff: { files_changed: 1, added: 3, deleted: 1, dirty: true, summary: "1 file changed (+3/-1)" } },
    { type: "actions", items: [
      { type: "post", label: "Retry", path: `${A}/actions/tree/retry`, payload: { machine_id: "m1", session_id: "kid" },
        inputs: [{ key: "pool_id", label: "Pools", type: "picker", source: `${A}/ui/pools-page#node_pools` }, { key: "prompt", label: "Instructions", type: "text" }] },
      { type: "open_route", label: "Open session", path: "/s/m1/kid" },
    ] },
  ],
};

describe("capbridge block normalization", () => {
  it("renders statGrid, progress and row from flat primitives", () => {
    const v = normalizeBlockView(poolsStrip);
    expect(items(v).map((i) => i.type)).toEqual(["statGrid", "progress", "row"]);
    const out = html(v);
    expect(out).toContain("Ready"); expect(out).toContain("Capped usage"); expect(out).toContain("Manage pools");
    expect(items(v)[2]).toMatchObject({ action: { kind: "open_route", route: "/w/exec_pools" } });
  });
  it("maps card, picker and toggle with their post actions and unique keys", () => {
    const v = normalizeBlockView(poolsPage);
    expect(v.options?.node_pools?.map((o) => o.value)).toEqual(["", "p1"]);
    const [card, picker, toggle] = items(v);
    expect(card.type).toBe("sheet");
    expect(picker).toMatchObject({ type: "picker", key: "slot-a:pool_id", value_key: "pool_id", action: { kind: "http", method: "POST", url: `${A}/actions/pools/slot`, body: { slot_id: "slot-a" } } });
    expect(toggle).toMatchObject({ type: "toggle", key: "slot-a:enabled", value: true, value_key: "enabled" });
    const out = html(v);
    expect(out).toContain("Laptop"); expect(out).toContain("Local pool"); expect(out).toContain("Planner");
  });
  it("maps filterChips sources and disclosureList parents/actions", () => {
    const v = normalizeBlockView(treePage);
    const [chips, list] = items(v);
    expect(chips).toMatchObject({ type: "filterChips", options: [{ value: "all", source: `${A}/ui/tree-page?filter=all` }, { value: "error" }] });
    expect(list.type === "disclosureList" && list.nodes[1]).toMatchObject({ key: "session:m1/kid", parent_id: "session:m1/root", action: { kind: "open_sheet", source: `${A}/ui/tree-node/session:m1%2Fkid` } });
    expect(html(v)).toContain("Root");
  });
  it("maps breadcrumb, events, fileTree and action buttons incl. inputs", () => {
    const v = normalizeBlockView(treeNode);
    const types = items(v).map((i) => i.type);
    expect(types).toEqual(["breadcrumb", "row", "fileTree", "row", "button", "button"]);
    const retry = items(v).find((i) => i.type === "button" && i.label === "Retry");
    expect(retry).toMatchObject({ action: { kind: "http", url: `${A}/actions/tree/retry`, inputs: [{ key: "pool_id", type: "picker", source: `${A}/ui/pools-page#node_pools` }, { key: "prompt", type: "text" }] } });
    expect(items(v).find((i) => i.type === "button" && i.label === "Open session")).toMatchObject({ action: { kind: "open_web", url: "/s/m1/kid?shell=builtin" } });
    const out = html(v);
    expect(out).toContain("a.go"); expect(out).toContain("Retry"); expect(out).toContain("1 file changed");
  });
  it("still passes the sectioned shape through", () => {
    const sectioned = { version: 1, title: "T", sections: [{ key: "s", items: [{ type: "markdown", text: "hi" }] }] };
    expect(normalizeBlockView(sectioned)).toBe(sectioned);
  });
  it("ignores unknown primitives and malformed input", () => {
    expect(items(normalizeBlockView({ title: "x", primitives: [{ type: "mystery" }, 5] }))).toEqual([]);
    expect(normalizeBlockView(null).sections).toEqual([]);
  });
});

describe("manifest default_tab and revision", () => {
  const wire = { version: 1, revision: 4, default_tab: "home", tabs: [{ key: "home", title: "Home", path: "/w/home", enabled: true }, { key: "pools", title: "Pools", path: "/w/exec_pools", enabled: true }], routes: { home: [], exec_pools: [] } };
  it("preserves them", () => {
    const m = normalizeManifest(wire)!;
    expect(m).toMatchObject({ revision: 4, default_tab: "home" });
    expect(m.tabs[1].route).toBe("exec_pools");
  });
  it("PUT body carries the revision, never disables the default tab, and drops unknown route/block IDs", () => {
    const m = normalizeManifest(wire)!;
    const body = layoutWireBody(m, { tabs: { home: false, pools: false, preview_only: true }, blocks: { preview_route: [{ id: "b1", enabled: true }] } });
    expect(body.revision).toBe(4);
    expect(body.routes).toEqual({});
    expect(body.tabs).toEqual([{ key: "home", enabled: true, order: 10 }, { key: "pools", enabled: false, order: 20 }]);
  });
});

describe("saveLayout against the Hub", () => {
  const store = new Map<string, string>();
  const stub = (status: number, json: unknown = {}) => {
    vi.stubGlobal("localStorage", { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => store.set(k, v), removeItem: (k: string) => store.delete(k) });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(json), { status })));
  };
  afterEach(() => { vi.unstubAllGlobals(); store.clear(); });
  const wire = { version: 1, revision: 4, default_tab: "home", tabs: [{ key: "home", title: "Home", path: "/w/home", enabled: true }], routes: { home: [] } };
  const layout = { tabs: {}, blocks: {} };

  it("reconciles to the canonical manifest on 200 and drops the local override", async () => {
    stub(200, { ...wire, revision: 5 }); store.set("persona.workspace.layout", "{}");
    const r = await saveLayout(normalizeManifest(wire)!, layout, false);
    expect(r).toMatchObject({ ok: true, manifest: { revision: 5 } });
    expect(store.has("persona.workspace.layout")).toBe(false);
  });
  it.each([[400, "invalid"], [409, "conflict"], [500, "offline"]])("does not persist on %i", async (status, reason) => {
    stub(status);
    const r = await saveLayout(normalizeManifest(wire)!, layout, false);
    expect(r).toEqual({ ok: false, reason });
    expect(store.has("persona.workspace.layout")).toBe(false);
  });
});

describe("direct /w/ links", () => {
  it("uses the pathname first, then lets hash changes win", () => {
    expect(currentNav({ pathname: "/w/pools", hash: "" })).toEqual({ route: "pools" });
    expect(currentNav({ pathname: "/w/tree/node-1", hash: "" })).toEqual({ route: "tree", param: "node-1" });
    expect(currentNav({ pathname: "/w/pools", hash: "#/w/home" })).toEqual({ route: "home" });
    expect(currentNav({ pathname: "/", hash: "" })).toEqual({ route: "home" });
  });
});

describe("multi-component workspace discovery", () => {
  afterEach(() => setWorkspacePrefixes(["cap-workspace"]));

  it("extracts workspace_sdui_v1 prefixes with cap-workspace first and ignores non-sdui or invalid prefixes", () => {
    const prefixes = workspacePrefixesFromComponents({
      components: [
        { id: "gpu", prefixes: ["gpu-pool", "../evil"], capabilities: ["workspace_sdui_v1"] },
        { id: "other", prefixes: ["metrics"], capabilities: ["prometheus"] },
        { id: "cap", prefixes: ["cap-workspace"], capabilities: ["workspace_sdui_v1", "session_tree"] },
      ],
    });
    expect(prefixes).toEqual(["cap-workspace", "gpu-pool"]);
  });

  it("allows safeSource only under discovered workspace_sdui_v1 prefixes", () => {
    setWorkspacePrefixes(["cap-workspace", "gpu-pool"]);
    expect(safeSource("/api/v1/gpu-pool/ui/overview", "ui")).toBe("/api/v1/gpu-pool/ui/overview");
    expect(safeSource("/api/v1/gpu-pool/actions/scale", "actions")).toBe("/api/v1/gpu-pool/actions/scale");
    expect(safeSource("/api/v1/metrics/ui/overview", "ui")).toBeNull();
    expect(safeSource("/api/v1/gpu-pool/ui/%2e%2e/%2e%2e/auth/tokens", "ui")).toBeNull();
  });

  it("merges manifests from multiple components and namespaces colliding tab/route IDs", () => {
    const m1 = normalizeManifest({ version: 1, revision: 2, default_tab: "home", tabs: [{ key: "home", title: "Home", path: "/w/home", enabled: true }], routes: { home: [] } })!;
    const m2 = normalizeManifest({ version: 1, revision: 1, default_tab: "home", tabs: [{ key: "home", title: "GPU Home", path: "/w/home", enabled: true }, { key: "gpus", title: "GPUs", path: "/w/gpus", enabled: true }], routes: { home: [], gpus: [] } })!;
    const merged = mergeManifests([{ prefix: "cap-workspace", manifest: m1 }, { prefix: "gpu-pool", manifest: m2 }])!;
    expect(merged.default_tab).toBe("home");
    expect(merged.revision).toBe(2);
    expect(merged.tabs.map((t) => t.id)).toEqual(["home", "gpu-pool:home", "gpus"]);
    expect(Object.keys(merged.routes)).toEqual(["home", "gpu-pool:home", "gpus"]);
  });
});
