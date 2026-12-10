import { describe, expect, it } from "vitest";
import { parseDiff, parseInline, parseMarkdown } from "../src/sdui/markdown";
import { safeSource, topicOf } from "../src/api";
import { formatNav, parseNav } from "../src/router";
import { demoBlock } from "../src/demo";

describe("markdown (structured, no HTML)", () => {
  it("parses headings, lists, paragraphs and code", () => {
    const b = parseMarkdown("# T\nhello\nworld\n\n- a\n- b\n```\nx<y>\n```");
    expect(b).toEqual([{ t: "h", level: 1, text: "T" }, { t: "p", text: "hello world" }, { t: "ul", items: ["a", "b"] }, { t: "code", text: "x<y>" }]);
  });
  it("keeps markup as inert text", () => {
    expect(parseInline("<img onerror=x> **b** `c`")).toEqual([{ k: "text", s: "<img onerror=x> " }, { k: "b", s: "b" }, { k: "text", s: " " }, { k: "code", s: "c" }]);
  });
});

describe("diff", () => {
  it("classifies lines", () => {
    expect(parseDiff("--- a\n+++ b\n@@ -1 +1 @@\n-x\n+y\n z").map((l) => l.kind)).toEqual(["ctx", "ctx", "hunk", "del", "add", "ctx"]);
  });
});

describe("sources, topics and routes", () => {
  it("only allows cap-workspace sources", () => {
    expect(safeSource("/api/v1/cap-workspace/ui/x")).toBe("/api/v1/cap-workspace/ui/x");
    for (const s of ["https://evil.example/x", "/api/v1/other", "/api/v1/cap-workspace/../sessions", "javascript:1"]) expect(safeSource(s)).toBeNull();
  });
  it("extracts event topics", () => {
    expect(topicOf('{"type":"cap.tree.changed"}')).toBe("cap.tree.changed");
    expect(topicOf('{"topic":"cap.pools.changed"}')).toBe("cap.pools.changed");
    expect(topicOf("nope")).toBe("");
  });
  it("parses deep links", () => {
    expect(parseNav("/w/pools")).toEqual({ route: "pools" });
    expect(parseNav("#/w/tree/n2")).toEqual({ route: "tree", param: "n2" });
    expect(parseNav("")).toEqual({ route: "home" });
    expect(parseNav(formatNav({ route: "tree", param: "a/b c" }))).toEqual({ route: "tree", param: "a/b c" });
  });
  it("demo content covers node sheets", () => {
    expect(demoBlock("/api/v1/cap-workspace/ui/node/n2")?.title).toBe("Node n2");
  });
});
