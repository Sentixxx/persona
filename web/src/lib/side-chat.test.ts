import { describe, expect, it } from "vitest";
import { canAskOnTheSide, SIDE_CHAT_FEATURE, sideParentOf } from "./side-chat";
import type { Session } from "./types";

const agent = { machine_id: "m", session_id: "s", status: "working", agent: "agy" } as Session;

describe("canAskOnTheSide", () => {
  it("offers it for an Agent session, running or not, on a hub that has the feature", () => {
    expect(canAskOnTheSide(agent, [SIDE_CHAT_FEATURE])).toBe(true);
    expect(canAskOnTheSide({ ...agent, agent: "codex", status: "idle" }, [SIDE_CHAT_FEATURE])).toBe(true);
  });
  it("never on a hub without it, or before the hub said what it has", () => {
    expect(canAskOnTheSide(agent, ["sessions_side_fold"])).toBe(false);
    expect(canAskOnTheSide(agent, [])).toBe(false);
    expect(canAskOnTheSide(undefined, [SIDE_CHAT_FEATURE])).toBe(false);
  });
  it("never for an Assistant chat, a subagent, an archived or starting session", () => {
    for (const s of [{ assistant: true }, { is_subagent: true }, { archived: true }, { starting: true }, { session_id: "s@sub" }]) {
      expect(canAskOnTheSide({ ...agent, ...s } as Session, [SIDE_CHAT_FEATURE])).toBe(false);
    }
  });
});

describe("sideParentOf", () => {
  it("is the row the session folds under, else the session", () => {
    expect(sideParentOf(agent)).toBe("s");
    expect(sideParentOf({ ...agent, folded_under: "lead", folded_as: "side" })).toBe("lead");
  });
});
