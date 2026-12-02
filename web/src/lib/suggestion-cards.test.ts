import { describe, expect, it } from "vitest";
import { blocksAgent, choiceOptions, directMessages, isSuggestionCard, leavesDock, pickedOption, questionCalls, recededCards, RECEDE_WINDOW_MS, settledCalls } from "./suggestion-cards";
import type { Interaction, Item } from "./types";
import type { Step } from "./turns";

const at = (ms: number) => new Date(Date.UTC(2026, 0, 1) + ms).toISOString();
const T0 = Date.UTC(2026, 0, 1);

const card = (over: Partial<Interaction> = {}): Interaction => ({
  id: "q1", machine_id: "m", session_id: "s", kind: "question", tool_name: "AskUserQuestion", created_at: at(0),
  questions: [{ question: "Which way?", options: [{ label: "Left" }, { label: "Right" }] }],
  ...over,
} as Interaction);

describe("isSuggestionCard", () => {
  it("takes a single-choice question with two or more plain options", () => {
    expect(isSuggestionCard(card())).toBe(true);
  });

  it("never takes approvals, plans, permissions, checks or anything secret", () => {
    for (const over of [
      { kind: "permission" }, { kind: "plan" }, { kind: "screen" }, { kind: "elicitation" },
      { approval_batch_id: "b" }, { approval_item_id: "i" }, { owner_proposal: true }, { outward_write: true }, { secret: true },
      { tool_name: "persona_tool_loop" }, { tool_name: "persona_triage" }, { mirror_of: "x" },
    ] as Partial<Interaction>[]) expect(isSuggestionCard(card(over)), JSON.stringify(over)).toBe(false);
  });

  it("needs exactly one question, single choice, two options or more, none of them an action", () => {
    expect(isSuggestionCard(card({ questions: [{ question: "a", options: [{ label: "x" }, { label: "y" }] }, { question: "b", options: [{ label: "x" }, { label: "y" }] }] }))).toBe(false);
    expect(isSuggestionCard(card({ questions: [{ question: "a", multi_select: true, options: [{ label: "x" }, { label: "y" }] }] }))).toBe(false);
    expect(isSuggestionCard(card({ questions: [{ question: "a", options: [{ label: "x" }] }] }))).toBe(false);
    expect(isSuggestionCard(card({ questions: [{ question: "a", options: null }] }))).toBe(false);
    expect(isSuggestionCard(card({ questions: [{ question: "a", options: [{ label: "x" }, { label: "Later", action: "defer" }] }] }))).toBe(false);
  });
});

describe("choiceOptions", () => {
  it("puts the recommended option first and strips its suffix", () => {
    const opts = choiceOptions({ options: [{ label: "Left" }, { label: "Right (Recommended)" }, { label: "Up" }] });
    expect(opts.map((o) => o.text)).toEqual(["Right", "Left", "Up"]);
    expect(opts[0]).toMatchObject({ label: "Right (Recommended)", recommended: true });
  });

  it("takes the question's own or the delegate's recommendation", () => {
    expect(choiceOptions({ options: [{ label: "A" }, { label: "B" }], recommend: "B" })[0].text).toBe("B");
    expect(choiceOptions({ options: [{ label: "A" }, { label: "B" }] }, "B")[0].text).toBe("B");
  });

  it("keeps the agent's order without one", () => {
    expect(choiceOptions({ options: [{ label: "A" }, { label: "B" }] }).map((o) => [o.text, o.recommended])).toEqual([["A", false], ["B", false]]);
  });
});

describe("pickedOption", () => {
  const opts = choiceOptions({ options: [{ label: "A (Recommended)" }, { label: "B" }] });
  it("finds the option by its label or its shown text, not typed words", () => {
    expect(pickedOption(opts, "A (Recommended)")?.text).toBe("A");
    expect(pickedOption(opts, " B ")?.text).toBe("B");
    expect(pickedOption(opts, "something else")).toBeUndefined();
    expect(pickedOption(opts, undefined)).toBeUndefined();
  });
});

describe("questionCalls", () => {
  const use = (id: string, input: Record<string, unknown>, name = "AskUserQuestion"): Item => ({ id, seq: 1, role: "assistant", kind: "tool_use", tool_name: name, tool_use_id: id, tool_input: input });
  const step = (u: Item, result?: string): Step => ({ kind: "tool", id: u.id, use: u, images: [], ...(result !== undefined ? { result: { id: `${u.id}r`, seq: 2, role: "user", kind: "tool_result", text: result } } : {}) });
  const ask = { questions: [{ question: "Which way?", options: [{ label: "Left" }, { label: "Right" }] }] };

  it("reads a waiting call and an answered one, from Claude's result and the hub's", () => {
    const calls = questionCalls([
      step(use("t1", ask)),
      step(use("t2", ask), 'User has answered your questions: "Which way?"="Right". You can now continue.'),
      step(use("t3", ask, "ask_user"), "The user answered:\n- Which way? → Left"),
    ]);
    expect(calls.map((c) => [c.toolUseId, c.answer, c.settled])).toEqual([["t1", undefined, false], ["t2", "Right", true], ["t3", "Left", true]]);
  });

  it("skips other tools, several questions and multi-select", () => {
    expect(questionCalls([
      step(use("b", { command: "ls" }, "Bash")),
      step(use("m", { questions: [{ question: "q", multiSelect: true, options: [{ label: "a" }, { label: "b" }] }] })),
      step(use("two", { questions: [ask.questions[0], { question: "Other?", options: [{ label: "a" }, { label: "b" }] }] })),
    ])).toEqual([]);
  });
});

describe("directMessages", () => {
  const user = (over: Partial<Item>): Item => ({ id: "u", seq: 1, role: "user", kind: "text", ts: at(1000), text: "hi", ...over });
  it("keeps the user's own words and drops peers, relays, notices and wakes", () => {
    const got = directMessages([
      user({ id: "a" }),
      user({ id: "b", from: "worker" }),
      user({ id: "c", source: { kind: "conversation", conversation_id: "x" } }),
      user({ id: "d", injected: { kind: "task_notice", line: "done" } }),
      user({ id: "e", wake: true }),
      user({ id: "f", role: "assistant" }),
      user({ id: "g", ts: undefined }),
    ], [{ at: T0 + 2000, text: "sent here" }]);
    expect(got).toEqual([{ at: T0 + 1000, text: "hi" }, { at: T0 + 2000, text: "sent here" }]);
  });
});

describe("recededCards", () => {
  const msg = (ms: number, text = "never mind, do this instead") => ({ at: T0 + ms, text });
  // nothing waits on these: asked without waiting (an ask_user with wait false, a Codex async ask)
  const free = (over: Partial<Interaction> = {}) => card({ no_wait: true, ...over });

  it("recedes a suggestion nothing waits on after a direct message within five minutes", () => {
    expect(recededCards([free()], [msg(60_000)]).get("q1")).toBe("receded");
    expect(recededCards([free()], [msg(RECEDE_WINDOW_MS)]).get("q1")).toBe("receded");
    expect(leavesDock(recededCards([free()], [msg(60_000)]).get("q1"))).toBe(true);
  });

  it("holds a question an agent is blocked on: it stays in the dock and every count", () => {
    // AskUserQuestion in a terminal: the send is refused (dialog_open) or queued, the agent still waits
    const got = recededCards([card()], [msg(60_000)]).get("q1");
    expect(got).toBe("held");
    expect(leavesDock(got)).toBe(false);
  });

  it("lets a blocking card recede once its call is settled in the transcript", () => {
    expect(recededCards([card()], [msg(60_000)], new Set(["other"])).get("q1")).toBe("held");
    expect(recededCards([card({ tool_use_id: "tu1" })], [msg(60_000)], new Set(["tu1"])).get("q1")).toBe("receded");
    // no call id to look up: still taken as blocking
    expect(recededCards([card({ tool_use_id: undefined })], [msg(60_000)], new Set(["tu1"])).get("q1")).toBe("held");
  });

  it("keeps it when the message came before it, after the window, or quoted something", () => {
    expect(recededCards([free()], [msg(-1)]).size).toBe(0);
    expect(recededCards([free()], [msg(RECEDE_WINDOW_MS + 1)]).size).toBe(0);
    expect(recededCards([free()], [msg(1000, "> Which way?\n\nLeft, but slowly")]).size).toBe(0);
  });

  it("never recedes a permission, plan, approval or check, waiting or not", () => {
    const others = [
      free({ id: "p", kind: "permission" }), free({ id: "pl", kind: "plan" }), free({ id: "ap", approval_batch_id: "b" }),
      free({ id: "loop", tool_name: "persona_tool_loop" }),
    ];
    expect(recededCards(others, [msg(1000)]).size).toBe(0);
  });

  it("lets a newer suggestion with the same options supersede an older one nothing waits on", () => {
    const older = free({ id: "old", created_at: at(0) });
    const newer = free({ id: "new", created_at: at(10_000), questions: [{ question: "Still: which way?", options: [{ label: "Right" }, { label: "Left (Recommended)" }] }] });
    const other = free({ id: "other", created_at: at(20_000), questions: [{ question: "Colour?", options: [{ label: "Red" }, { label: "Blue" }] }] });
    expect([...recededCards([newer, older, other], [])]).toEqual([["old", "superseded"]]);
  });

  it("holds a superseded card that still blocks its agent", () => {
    expect([...recededCards([card({ id: "old", created_at: at(0) }), card({ id: "new", created_at: at(10_000) })], [])]).toEqual([["old", "held"]]);
  });

  it("does not supersede across sessions", () => {
    expect(recededCards([free({ id: "a" }), free({ id: "b", session_id: "s2", created_at: at(5) })], []).size).toBe(0);
  });
});

describe("blocksAgent and settledCalls", () => {
  it("is blocking unless asked without waiting or settled", () => {
    expect(blocksAgent(card(), new Set())).toBe(true);
    expect(blocksAgent(card({ no_wait: true }), new Set())).toBe(false);
    expect(blocksAgent(card({ tool_use_id: "tu1" }), settledCalls([{ id: "r", seq: 2, role: "user", kind: "tool_result", tool_use_id: "tu1" }]))).toBe(false);
  });
});
