// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { togglePinnedConversation, unpinAllConversations } from "../../lib/conversation-pins";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { AllChatsPopover } from "./AllChatsPopover";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
const assistantBefore = getState().assistant;
const row = document.createElement("button");
const input = () => document.querySelector<HTMLInputElement>("[data-all-chats] input")!;
const options = () => [...document.querySelectorAll('[role="option"]')].map((item) => item.textContent);
const firstGroup = () => document.querySelector('[role="group"]')?.getAttribute("aria-label");
const chat = (id: string, title: string, last_text = "") =>
  ({ machine_id: "demo", session_id: id, title, last_text, assistant: true, updated_at: "2026-12-01T10:00:00Z" }) as Session;

function draw(chats: Session[]) {
  const onClose = vi.fn();
  act(() => root.render(<AllChatsPopover open onClose={onClose} anchor={row} chats={chats} activeKey="" routeOf={() => ({ name: "history" })} />));
  return onClose;
}

function search(value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input(), value);
    input().dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(() => {
  root = createRoot(document.createElement("div"));
});

afterEach(async () => {
  act(() => root.unmount());
  getState().assistant = assistantBefore;
  unpinAllConversations();
  await initI18n("zh-Hans");
});

describe("All Persona chats beside the sidebar", () => {
  it("keeps matching chats in sidebar pin order without duplicates", () => {
    getState().assistant = { leaders: ["a", "b"] } as NonNullable<ReturnType<typeof getState>["assistant"]>;
    togglePinnedConversation("c");
    togglePinnedConversation("a");
    draw([chat("new", "Release notes"), chat("b", "Build updates"), chat("a", "Release checklist"), chat("c", "Reading list")]);
    expect(firstGroup()).toBe(t("sidebar.pinned"));
    expect(options()).toEqual(["Release checklist", "Build updates", "Reading list", "Release notes"].map((title) => expect.stringContaining(title)));
    search("RELEASE");
    expect(options()).toEqual([expect.stringContaining("Release checklist"), expect.stringContaining("Release notes")]);
    search("notes");
    expect(firstGroup()).not.toBe(t("sidebar.pinned"));
  });

  it.each([
    ["en", "Search titles or last messages", "Clear search", "Pinned"],
    ["zh-Hans", "搜索标题或最新消息", "清除搜索", "已置顶"],
    ["ja", "タイトルや最後のメッセージを検索", "検索をクリア", "ピン留め済み"],
  ] as const)("localizes search in %s and returns focus after clearing", async (language, placeholder, clear, pinned) => {
    await initI18n(language);
    togglePinnedConversation("a");
    const onClose = draw([chat("a", "Planning", "Draft schedule"), chat("b", "Reviews")]);
    const clearButton = () => document.querySelector<HTMLButtonElement>(`button[aria-label="${clear}"]`);
    expect(input().placeholder).toBe(placeholder);
    expect(document.activeElement).toBe(input());
    expect(clearButton()).toBeNull();
    search("DRAFT");
    expect(options()).toHaveLength(1);
    expect(firstGroup()).toBe(pinned);
    act(() => { input().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true, bubbles: true })); });
    search("no match");
    expect(document.querySelector('[role="status"]')?.textContent).toBe(t("sidebar.no_match"));
    expect(firstGroup()).toBeUndefined();
    clearButton()!.focus();
    act(() => clearButton()!.click());
    expect(input().value).toBe("");
    expect(document.activeElement).toBe(input());
    expect(clearButton()).toBeNull();
    expect(options()).toHaveLength(2);
    expect(onClose).not.toHaveBeenCalled();
  });
});
