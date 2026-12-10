import { describe, expect, it } from "vitest";
import { DEMO_MANIFEST as M } from "../src/demo";
import { isLockedTab, normalizeLayout, emptyLayout, enabledBlocks, moveBlock, parseLayout, resolveBlocks, toggleBlock, toggleTab, visibleTabs } from "../src/layout";

describe("layout composer", () => {
  it("defaults to manifest order and tabs", () => {
    expect(visibleTabs(M, emptyLayout()).map((t) => t.id)).toEqual(["home", "tree", "pools"]);
    expect(enabledBlocks(M, emptyLayout(), "home").map((b) => b.id)).toEqual(["summary", "attention"]);
  });
  it("toggles and reorders blocks", () => {
    let l = moveBlock(M, emptyLayout(), "home", "attention", -1);
    expect(resolveBlocks(M, l, "home").map((b) => b.id)).toEqual(["attention", "summary"]);
    l = toggleBlock(M, l, "home", "summary");
    expect(enabledBlocks(M, l, "home").map((b) => b.id)).toEqual(["attention"]);
    expect(moveBlock(M, l, "home", "attention", -1)).toBe(l); // at edge: unchanged
  });
  it("never hides the last tab", () => {
    let l = toggleTab(M, emptyLayout(), "tree");
    l = toggleTab(M, l, "pools");
    expect(visibleTabs(M, l).map((t) => t.id)).toEqual(["home"]);
    expect(toggleTab(M, l, "home")).toBe(l);
  });
  it("ignores unknown ids and appends new manifest blocks", () => {
    const l = parseLayout({ blocks: { home: [{ id: "gone", enabled: true }, { id: "attention", enabled: false }] } });
    expect(resolveBlocks(M, l, "home").map((b) => [b.id, b.enabled])).toEqual([["attention", false], ["summary", true]]);
  });
  it("parseLayout tolerates garbage", () => {
    expect(parseLayout("x")).toEqual(emptyLayout());
    expect(parseLayout({ tabs: { a: 1, b: false }, blocks: { r: "no" } })).toEqual({ tabs: { b: false }, blocks: {} });
  });
});

describe("default tab and revision", () => {
  const M2 = { ...M, default_tab: "home", revision: 7 };
  it("never lets the default tab be disabled", () => {
    const l = emptyLayout();
    expect(isLockedTab(M2, "home")).toBe(true);
    expect(toggleTab(M2, l, "home")).toBe(l);
    expect(visibleTabs(M2, { tabs: { home: false }, blocks: {} }).map((t) => t.id)).toContain("home");
    expect(normalizeLayout(M2, { tabs: { home: false, pools: false }, blocks: {} }).tabs).toEqual({ pools: false });
  });
});
