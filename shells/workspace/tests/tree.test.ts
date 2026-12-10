import { describe, expect, it } from "vitest";
import { buildTree } from "../src/tree";

const n = (key: string, parent_id?: string, extra = {}) => ({ key, parent_id, title: key, ...extra });

describe("buildTree", () => {
  it("indents children and hides collapsed subtrees", () => {
    const nodes = [n("a", undefined, { default_expanded: true }), n("b", "a"), n("c", "b"), n("d")];
    const rows = buildTree(nodes);
    expect(rows.map((r) => [r.node.key, r.depth])).toEqual([["a", 0], ["b", 1], ["d", 0]]);
    expect(rows[1].hasChildren && !rows[1].expanded).toBe(true);
  });
  it("honours expansion overrides", () => {
    const rows = buildTree([n("a", undefined, { default_expanded: true }), n("b", "a"), n("c", "b")], { b: true, a: false });
    expect(rows.map((r) => r.node.key)).toEqual(["a"]);
    expect(buildTree([n("a"), n("b", "a")], { a: true }).map((r) => r.node.key)).toEqual(["a", "b"]);
  });
  it("treats orphans, self parents and cycles as roots", () => {
    const rows = buildTree([n("x", "missing"), n("s", "s"), n("p", "q"), n("q", "p")]);
    expect(rows.map((r) => r.depth)).toEqual([0, 0, 0, 0]);
    expect(rows).toHaveLength(4);
  });
  it("marks expandable leaves", () => {
    expect(buildTree([n("a", undefined, { expandable: true })])[0].hasChildren).toBe(true);
  });
});
