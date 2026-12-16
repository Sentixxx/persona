// The team-mode front (docs/assistant/team-mode.md) has no session row: its cards are still answerable.
import { afterEach, expect, it } from "vitest";
import { interactionCanAnswer } from "./format";
import { cardSessionRow, getState, reset } from "./store";
import type { Interaction } from "./types";

afterEach(() => reset());

const card = { id: "ix_team_1", machine_id: "hub", session_id: "team-front", kind: "question", tool_name: "ask_user", questions: [{ question: "Which?", options: [] }] } as unknown as Interaction;

it("answers the front's cards in team mode only", () => {
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", main_mode: "team", main_front: "team-front", conversations: [] } });
  expect(cardSessionRow("hub", "team-front")).toMatchObject({ session_id: "team-front", assistant: true });
  expect(interactionCanAnswer(card, cardSessionRow("hub", "team-front"))).toBe(true);
  expect(cardSessionRow("other", "team-front")).toBeUndefined();
  Object.assign(getState(), { assistant: { machine_id: "hub", main: "main", main_mode: "single_agent", main_front: "team-front", conversations: [] } });
  expect(cardSessionRow("hub", "team-front")).toBeUndefined();
  expect(interactionCanAnswer(card, cardSessionRow("hub", "team-front"))).toBe(false);
});
