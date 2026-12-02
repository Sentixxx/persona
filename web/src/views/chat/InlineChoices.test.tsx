// @vitest-environment jsdom
// A suggestion's options under its reply: one tap answers through the card's own path, the pick then shows in the same
// row, a receded card stays clickable but muted, and anything that is not a suggestion draws nothing.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const calls = vi.hoisted(() => [] as { path: string; body: Record<string, unknown> }[]);
vi.mock("../../lib/ops", () => ({
  apiOp: vi.fn(async (path: string, init: { json: Record<string, unknown> }) => {
    calls.push({ path, body: init.json });
    return {};
  }),
}));
import { InlineChoices } from "./InlineChoices";
import { SuggestionContext } from "./suggestion-context";
import { t } from "../../i18n";
import { getState } from "../../lib/store";
import { choiceOptions, type QuestionCall } from "../../lib/suggestion-cards";
import type { Interaction, Session } from "../../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const card = (over: Partial<Interaction> = {}) => ({
  id: "q1", machine_id: "m", session_id: "s", kind: "question", tool_name: "AskUserQuestion", tool_use_id: "tu1",
  questions: [{ question: "Which way?", options: [{ label: "Left" }, { label: "Right (Recommended)" }] }],
  ...over,
} as Interaction);
const call = (over: Partial<QuestionCall> = {}): QuestionCall => ({ toolUseId: "tu1", question: "Which way?", options: choiceOptions({ options: [{ label: "Left" }, { label: "Right (Recommended)" }] }), settled: false, ...over });

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const buttons = () => [...host.querySelectorAll<HTMLButtonElement>("[data-inline-choices] button")];
const group = () => host.querySelector<HTMLElement>("[data-inline-choices]");

const mount = async (node: React.ReactNode, receded = new Map<string, "receded" | "superseded" | "held">()) => {
  await act(async () => root.render(<SuggestionContext.Provider value={{ receded, tail: [] }}>{node}</SuggestionContext.Provider>));
};

beforeEach(() => {
  calls.length = 0;
  Object.assign(getState(), { sessions: { m: [{ machine_id: "m", session_id: "s" } as Session] }, interactions: [card()], answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("InlineChoices", () => {
  it("draws the recommended option first and filled, with a named group", async () => {
    await mount(<InlineChoices mid="m" sid="s" call={call()} />);
    expect(group()?.getAttribute("role")).toBe("group");
    expect(group()?.getAttribute("aria-label")).toBe(t("chat-choices.options_for", { question: "Which way?" }));
    expect(buttons().map((b) => b.textContent)).toEqual(["Right", "Left"]);
    expect(buttons()[0].className).toContain("bg-ink");
    expect(buttons()[1].className).not.toContain("bg-ink");
    expect(buttons().every((b) => !b.disabled)).toBe(true);
  });

  it("answers through the card's resolve path with the label as sent, then shows the pick in place", async () => {
    await mount(<InlineChoices mid="m" sid="s" call={call()} />);
    await act(async () => buttons()[0].click());
    await flush();
    expect(calls).toEqual([{ path: "/interactions/q1/resolve", body: { answers: { "Which way?": "Right (Recommended)" } } }]);
    expect(group()?.dataset.inlineChoices).toBe("answered");
    const picked = buttons().find((b) => b.getAttribute("aria-pressed") === "true");
    expect(picked?.textContent).toBe("Right");
    // the options not taken are off; the pick stays at full strength, and tapping it again sends nothing
    expect(buttons().filter((b) => b !== picked).every((b) => b.disabled)).toBe(true);
    await act(async () => picked!.click());
    await flush();
    expect(calls).toHaveLength(1);
  });

  it("shows the pick its call's result records once the card is gone", async () => {
    Object.assign(getState(), { interactions: [] });
    await mount(<InlineChoices mid="m" sid="s" call={call({ answer: "Left", settled: true })} />);
    expect(group()?.dataset.inlineChoices).toBe("answered");
    expect(buttons().find((b) => b.getAttribute("aria-pressed") === "true")?.textContent).toBe("Left");
  });

  it("draws nothing for a call nobody can answer any more", async () => {
    Object.assign(getState(), { interactions: [] });
    await mount(<InlineChoices mid="m" sid="s" call={call({ settled: true })} />);
    expect(group()).toBeNull();
  });

  it("keeps a receded card's buttons live but muted", async () => {
    await mount(<InlineChoices mid="m" sid="s" call={call()} />, new Map([["q1", "receded"]]));
    expect(group()?.dataset.inlineChoices).toBe("receded");
    expect(group()?.className).toContain("opacity-60");
    expect(host.textContent).toContain(t("chat-choices.receded"));
    expect(buttons().every((b) => !b.disabled)).toBe(true);
    expect(buttons()[0].className).not.toContain("bg-ink");
  });

  it("keeps a held card (an agent blocked on it) at full strength and says it still waits", async () => {
    await mount(<InlineChoices mid="m" sid="s" call={call()} />, new Map([["q1", "held"]]));
    expect(group()?.dataset.inlineChoices).toBe("held");
    expect(group()?.className).not.toContain("opacity-60");
    expect(buttons()[0].className).toContain("bg-ink");
    expect(host.querySelector("[role=status]")?.textContent).toBe(t("chat-choices.held"));
    expect(buttons().every((b) => !b.disabled)).toBe(true);
  });

  it("never draws an approval as options", async () => {
    Object.assign(getState(), { interactions: [card({ approval_batch_id: "b1" })] });
    await mount(<InlineChoices mid="m" sid="s" call={call()} />);
    expect(group()).toBeNull();
  });

  it("finds a card with no call by its id", async () => {
    Object.assign(getState(), { interactions: [card({ tool_use_id: undefined })] });
    await mount(<InlineChoices mid="m" sid="s" cardId="q1" />);
    expect(buttons()).toHaveLength(2);
  });
});
