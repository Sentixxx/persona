import { describe, expect, it } from "vitest";
import type { ChatLine, Segment } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { assistantRowUnread, firstUnread, lineUnread, type UnreadRow } from "./unread-divider";

const at = (iso: string) => Date.parse(iso);
const seg = (id: string, o: Partial<Segment>): ChatLine => ({ kind: "segment", id, live: false, seg: { id, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [], ...o } });
const item = (ts: string): Item => ({ id: ts, seq: 1, ts, role: "assistant", kind: "notice" });

describe("firstUnread", () => {
  const rows: UnreadRow[] = [
    { id: "a", at: 1, agent: true },
    { id: "b", at: 5, agent: false },
    { id: "c", at: 6, agent: true },
    { id: "d", at: 7, agent: true },
  ];

  it("is the first agent row newer than the mark", () => {
    expect(firstUnread(rows, 3)).toBe("c");
    expect(firstUnread(rows, 6)).toBe("d");
  });

  it("is none when nothing is newer, nothing was seen, or there is no mark", () => {
    expect(firstUnread(rows, 7)).toBeUndefined();
    expect(firstUnread(rows, 0)).toBeUndefined();
    expect(firstUnread(rows, undefined)).toBeUndefined();
  });

  it("skips rows without a time", () => {
    expect(firstUnread([{ id: "x", agent: true }, { id: "a", at: 1, agent: true }, { id: "b", at: 9, agent: true }], 2)).toBe("b");
  });
});

describe("lineUnread", () => {
  it("counts an exchange by its end, and only when the agent wrote in it", () => {
    const answered = seg("s1", { start: "2026-01-01T10:00:00Z", end: "2026-01-01T10:05:00Z", answer: item("2026-01-01T10:05:00Z") });
    expect(lineUnread(answered)).toEqual({ at: at("2026-01-01T10:05:00Z"), agent: true });
    expect(lineUnread(seg("s2", { start: "2026-01-01T11:00:00Z" }))).toEqual({ at: at("2026-01-01T11:00:00Z"), agent: false });
  });

  it("reads notices, compactions and silent rounds", () => {
    expect(lineUnread({ kind: "notice", id: "n", item: item("2026-01-01T10:00:00Z") }).agent).toBe(true);
    expect(lineUnread({ kind: "compact", id: "c", item: item("2026-01-01T10:00:00Z") }).agent).toBe(false);
    const inner = seg("s", { end: "2026-01-01T10:00:00Z", answer: item("2026-01-01T10:00:00Z") });
    expect(lineUnread({ kind: "supervision", id: "v", lines: [inner], live: false, completedSilent: true }).agent).toBe(false);
    expect(lineUnread({ kind: "supervision", id: "v", lines: [inner], live: false, until: "2026-01-01T12:00:00Z" })).toEqual({ at: at("2026-01-01T12:00:00Z"), agent: true });
  });

  it("reads the assistant's feed cards by their time", () => {
    expect(assistantRowUnread({ kind: "feed", id: "f", item: { id: "f", conversation: "c", at: "2026-01-01T10:00:00Z", kind: "task" } })).toEqual({ id: "f", at: at("2026-01-01T10:00:00Z"), agent: true });
    expect(assistantRowUnread({ kind: "day", id: "d" })).toEqual({ id: "d", agent: false });
  });
});
