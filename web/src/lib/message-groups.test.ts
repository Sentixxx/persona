import { describe, expect, it } from "vitest";
import { GROUP_WINDOW_MS, messageAuthor, messageGroups } from "./message-groups";
import type { ChatLine, UserMessage } from "./turns";

const T0 = Date.UTC(2026, 0, 1);
const at = (ms: number) => new Date(T0 + ms).toISOString();
let n = 0;
const seg = (user: Partial<UserMessage> | undefined): ChatLine => {
  const id = `m${++n}`;
  return { kind: "segment", id, live: false, seg: { id, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [], ...(user ? { user: { id, text: "x", images: [], contexts: [], ...user } } : {}) } };
};
const peer = (from: string, ms: number, fromSession?: string) => seg({ from, fromSession, ts: at(ms) });
const owner = (ms: number) => seg({ ts: at(ms) });
const marks = (lines: ChatLine[]) => lines.map((l) => (l.kind === "segment" ? messageGroups(lines).get(l.seg.user?.id ?? "") ?? null : null));

describe("messageAuthor", () => {
  it("tells agents, the owner and the rest apart", () => {
    expect(messageAuthor({ id: "a", text: "", images: [], contexts: [], from: "w", fromSession: "s1" })).toBe("peer:s1");
    expect(messageAuthor({ id: "a", text: "", images: [], contexts: [], from: "w" })).toBe("peer:w");
    expect(messageAuthor({ id: "a", text: "", images: [], contexts: [], source: { kind: "conversation", conversation_id: "c" } })?.startsWith("source:")).toBe(true);
    expect(messageAuthor({ id: "a", text: "", images: [], contexts: [] })).toBe("owner");
    expect(messageAuthor({ id: "a", text: "", images: [], contexts: [], injected: { kind: "task_notice", line: "x" } })).toBeUndefined();
  });
});

describe("messageGroups", () => {
  it("lets one agent's consecutive messages within the window share the first header", () => {
    expect(marks([peer("w", 0), peer("w", 60_000), peer("w", 60_000 + GROUP_WINDOW_MS)])).toEqual([
      null, { continued: true, separator: false }, { continued: true, separator: false },
    ]);
  });

  it("starts a new header past the window, without a separator for the same agent", () => {
    expect(marks([peer("w", 0), peer("w", GROUP_WINDOW_MS + 1)])).toEqual([null, null]);
  });

  it("puts a separator where another agent's run follows straight on", () => {
    expect(marks([peer("a", 0), peer("b", 1000), peer("b", 2000)])).toEqual([
      null, { continued: false, separator: true }, { continued: true, separator: false },
    ]);
  });

  it("groups by the session id when the envelope gives one: two agents of one name stay apart", () => {
    expect(marks([peer("worker", 0, "s1"), peer("worker", 1000, "s2")])).toEqual([null, { continued: false, separator: true }]);
  });

  it("lets the owner's words, a notice or anything else end a run", () => {
    expect(marks([peer("w", 0), owner(1000), peer("w", 2000)])).toEqual([null, null, null]);
    const notice: ChatLine = { kind: "notice", id: "n", item: { id: "n", seq: 1, role: "system", kind: "notice" } };
    const lines = [peer("w", 0), notice, peer("w", 2000)];
    expect(messageGroups(lines).size).toBe(0);
  });

  it("groups a relayed conversation's messages as one agent", () => {
    const src = (ms: number) => seg({ ts: at(ms), source: { kind: "conversation", conversation_id: "c1", title: "Release" } });
    expect(marks([src(0), src(1000)])).toEqual([null, { continued: true, separator: false }]);
  });
});
