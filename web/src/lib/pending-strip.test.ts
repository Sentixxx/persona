import { describe, expect, it } from "vitest";
import { chatPins, pendingStrip } from "./pending-strip";
import type { Interaction, Session } from "./types";

const ix = (id: string, created_at?: string) => ({ id, machine_id: "m", session_id: "s", kind: "question", created_at } as Interaction);
const pin = (session_id: string, over: Partial<Session> = {}) => ({ machine_id: "m", session_id, ...over } as Session);

describe("pendingStrip", () => {
  it("stays away while it would only repeat the dock", () => {
    expect(pendingStrip({ pending: [], pinned: [], narrow: false, keyboard: false })).toBeNull();
    expect(pendingStrip({ pending: [ix("a")], pinned: [], narrow: false, keyboard: false })).toBeNull();
  });

  it("steps aside on a narrow dock while typing", () => {
    expect(pendingStrip({ pending: [ix("a"), ix("b")], pinned: [pin("p")], narrow: true, keyboard: true })).toBeNull();
    expect(pendingStrip({ pending: [ix("a"), ix("b")], pinned: [], narrow: false, keyboard: true })).not.toBeNull();
  });

  it("counts pending and pinned, with the newest card's line", () => {
    const got = pendingStrip({ pending: [ix("old", "2026-01-01T00:00:00Z"), ix("new", "2026-01-01T00:05:00Z"), ix("mid", "2026-01-01T00:02:00Z")], pinned: [pin("p")], narrow: false, keyboard: false });
    expect(got).toMatchObject({ pending: 3, pinned: 1 });
    expect(got?.latest?.id).toBe("new");
  });

  it("shows pins alone", () => {
    expect(pendingStrip({ pending: [], pinned: [pin("p")], narrow: true, keyboard: false })).toEqual({ pending: 0, pinned: 1, latest: undefined });
  });
});

describe("chatPins", () => {
  const pins = [pin("a", { folded_under: "lead" }), pin("b"), pin("c", { folded_under: "lead", machine_id: "m2", folded_under_machine_id: "m" }), pin("d", { folded_under: "lead", machine_id: "m2" })];
  it("keeps every pin in the Assistant", () => {
    expect(chatPins(pins, { mid: "m", sid: "main", assistant: true }).map((s) => s.session_id)).toEqual(["a", "b", "c", "d"]);
  });
  it("keeps an Agent's pinned children, across computers too", () => {
    expect(chatPins(pins, { mid: "m", sid: "lead", assistant: false }).map((s) => s.session_id)).toEqual(["a", "c"]);
  });
});
