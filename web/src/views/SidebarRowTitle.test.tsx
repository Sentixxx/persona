// An agent row with a tab's name or a pane's code keeps room for its title: the code follows the title and gives way
// first, and a tab with several panes (endRoom) leaves its source mark to its pane rows.
import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import type { Session } from "../lib/types";

// the sidebar's modules read the colour scheme and this browser's settings when they load
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  const kept = new Map<string, string>();
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
});

const { SessionRow } = await import("./Sidebar");

// a herdr pane: its source is "Terminal"
const s: Session = { machine_id: "mac", session_id: "s1", title: "整理发布说明", cwd: "/code", status: "idle", state: "idle", pane_id: "p1" };
const props = { s, k: "s:mac/s1", reg: () => () => {}, hover: () => {}, active: false, to: { name: "session", mid: "mac", sid: "s1" } as const, go: () => () => {} };
const titleOf = (html: string) => html.match(/<span class="([^"]*)">整理发布说明<\/span>/)?.[1] ?? "";

describe("a pinned direction row's title beside long metadata", () => {
  it("keeps a nonzero minimum while launcher, counts, and time metadata truncate first", () => {
    const html = renderToStaticMarkup(<SessionRow {...props} hint="Antigravity · Needs you 12 · 123 minutes ago" hintFull showState={false} keepTrailing onMenu={() => {}} />);
    expect(titleOf(html)).toContain("min-w-(--row-title-min)");
    const metadata = html.match(/<span class="([^"]*)">Antigravity · Needs you 12 · 123 minutes ago<\/span>/)?.[1] ?? "";
    expect(metadata).toContain("min-w-0");
    expect(metadata).toContain("shrink-[20]");
    expect(metadata).toContain("truncate");
    expect(metadata).not.toContain("shrink-0");
  });
  it("keeps the ordinary title basis when there is no trailing metadata", () => {
    const html = renderToStaticMarkup(<SessionRow {...props} hintFull showState={false} keepTrailing onMenu={() => {}} />);
    expect(titleOf(html)).toContain("min-w-0");
    expect(titleOf(html)).not.toContain("--row-title-min");
  });
  it("keeps the same minimum on the title column when a draft adds a second line", () => {
    localStorage.setItem("draft:mac/s1", "unfinished");
    try {
      const html = renderToStaticMarkup(<SessionRow {...props} hint="Antigravity · Needs you 12 · 123 minutes ago" hintFull showState={false} keepTrailing onMenu={() => {}} />);
      expect(html).toContain('data-draft=""');
      // the column holds the title's line (the title, then any code after it) and the draft's line under it
      const column = html.match(/<span class="([^"]*)"><span class="flex min-w-0 items-baseline[^"]*"><span class="[^"]*truncate text-\[13px\][^"]*">整理发布说明<\/span><\/span><span data-row-line="true" data-draft=""/)?.[1] ?? "";
      expect(column).toContain("min-w-(--row-title-min)");
      expect(column).not.toContain("min-w-0");
    } finally {
      localStorage.removeItem("draft:mac/s1");
    }
  });
});

describe("an agent row's title with a prefix after it", () => {
  it("keeps its named minimum width on the title and its code, the code after the title giving way first", () => {
    const html = renderToStaticMarkup(<SessionRow {...props} prefix="release" prefixClass="min-w-0 shrink truncate" />);
    // the title and the code after it share one line whose minimum is the title's room
    const line = html.match(/<span class="([^"]*)"><span class="[^"]*">整理发布说明<\/span><span class="[^"]*">release<\/span><\/span>/)?.[1] ?? "";
    expect(line).toContain("min-w-(--row-title-min)");
    expect(line).not.toContain("min-w-0");
    // the code comes after the title (the title is what a row is read by) and shrinks well before it
    expect(html.indexOf("整理发布说明")).toBeLessThan(html.indexOf(">release<"));
    const code = html.match(/<span class="([^"]*)">release<\/span>/)?.[1] ?? "";
    expect(code).toContain("shrink-[20]");
    expect(code).toContain("truncate");
    expect(titleOf(html)).toContain("truncate");
  });

  it("without a prefix it is what it was", () => {
    const html = renderToStaticMarkup(<SessionRow {...props} />);
    expect(titleOf(html)).toContain("min-w-0");
    expect(html).not.toContain("--row-title-min");
  });

  it("draws no 终端 mark for a terminal pane, and a tab with several panes leaves a desktop mark to its pane rows", () => {
    // most rows are terminals: the row's end says when it last moved instead of a terminal mark on every row
    expect(renderToStaticMarkup(<SessionRow {...props} prefix="release" />)).not.toContain("data-source=");
    const desktop = { ...s, pane_id: undefined, space_kind: "codex_app", source_kind: "codex_history" };
    expect(renderToStaticMarkup(<SessionRow {...props} s={desktop} prefix="release" />)).toContain('data-source="desktop"');
    expect(renderToStaticMarkup(<SessionRow {...props} s={desktop} prefix="release" endRoom />)).not.toContain("data-source=");
  });
});
