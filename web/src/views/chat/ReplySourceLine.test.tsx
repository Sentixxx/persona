// @vitest-environment jsdom
// The muted source line over a reply to a child's report opens that child.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const opened = vi.hoisted(() => [] as string[]);
vi.mock("../../lib/handoff", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/handoff")>()),
  openAgent: (mid: string, sid: string) => opened.push(`agent ${mid}/${sid}`),
  openTask: (id: string) => opened.push(`task ${id}`),
}));
import { maybeReport, ReplySourceLine } from "./ReplySourceLine";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import type { Segment } from "../../lib/turns";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const seg = (user: Partial<NonNullable<Segment["user"]>>): Pick<Segment, "user" | "steps"> => ({
  user: { id: "u", text: "", images: [], contexts: [], ...user },
  steps: [{ kind: "tool", id: "t", use: { id: "t", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Read" }, images: [] }],
});

beforeEach(() => {
  opened.length = 0;
  Object.assign(getState(), { sessions: { m: [{ machine_id: "m", session_id: "lead" } as Session, { machine_id: "m", session_id: "w1", title: "parser-worker", folded_under: "lead" } as Session] }, todos: [] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("ReplySourceLine", () => {
  it("only looks at messages that can be reports", () => {
    expect(maybeReport(seg({ text: "my own words" }))).toBe(false);
    expect(maybeReport(seg({ from: "x" }))).toBe(true);
  });

  it("says whose report the reply answers and opens that child", async () => {
    await act(async () => root.render(<ReplySourceLine seg={seg({ from: "parser-worker", text: "**Parser done**, 12 tests added\nrest" })} mid="m" sid="lead" />));
    const line = host.querySelector<HTMLButtonElement>("button[data-reply-source]")!;
    expect(line.textContent).toBe("parser-worker · Parser done, 12 tests added");
    await act(async () => line.click());
    expect(opened).toEqual(["agent m/w1"]);
  });
});
