// @vitest-environment jsdom
// The Inbox by keyboard. Audit item 71: Select and Done are one button, so the focus stays on it as it turns, and comes
// back to it when selecting ends from elsewhere (Esc on a row's tick). Audit item 74: on a narrow page the opened item has
// the list's place, so the focus that went with the row moves to the item's title; ‹, Esc or Back returns it to that row,
// or to the row now in its place when the item went to Done, and Esc goes back only there (a wide page has the list
// beside the item, and is left alone).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

type BulkChange = { action: "done" | "reopen"; items: { id: string; version: string }[] };
const calls = vi.hoisted(() => ({ items: [] as InboxItem[], bulk: [] as BulkChange[] }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: { json?: BulkChange }) => {
    if (path.startsWith("/inbox?")) return Promise.resolve({ items: calls.items });
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [] });
    if (path === "/inbox/bulk" && init?.json) {
      const request = init.json;
      calls.bulk.push(request);
      const ids = new Set(request.items.map((it) => it.id));
      const done = request.action === "done";
      calls.items = calls.items.map((it) => ids.has(it.id) ? {
        ...it, done_at: done ? new Date().toISOString() : null, done_by: done ? "user" : null,
      } : it);
      return Promise.resolve({ changed: calls.items.filter((it) => ids.has(it.id)), unchanged: [], skipped: [] });
    }
    return Promise.resolve({});
  },
}));
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })) };
});
vi.mock("../../lib/extension-slots", () => ({ useInboxItemPlace: () => undefined }));
vi.mock("../../lib/translate", () => ({ useTranslatePrefs: () => ({ enabled: false }), hubTranslation: () => undefined }));
vi.mock("./LarkThread", () => ({ LarkThread: () => null, chatOfItem: () => ({}) }));

import { reloadInbox, resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { settleRosterDefault } from "../../lib/manager-choice";
import { t } from "../../i18n";
import { Toasts } from "../../ui/atoms";
import { Inbox } from "./Inbox";

settleRosterDefault();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (id: string): InboxItem => ({
  id, source: "lark", kind: "group", account: "feishu", account_name: "Lark", title: `chat ${id}`, preview: "text", count: 1,
  updated_at: "2026-11-09T04:00:00Z", tier: "action", version: `v-${id}`, lark: { feed_id: id, is_group: true },
});

let host: HTMLDivElement;
let root: Root;
// jsdom lays nothing out: what the page draws is what this says (the list hidden while an item has its place: narrow)
let drawn: (el: Element) => boolean;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const render = async (id?: string, toasts = false) => {
  act(() => root.render(<><Inbox id={id} onToggleSidebar={() => {}} />{toasts && <Toasts />}</>));
  await flush();
};
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === text);
const rowLink = (id: string) => host.querySelector<HTMLAnchorElement>(`[data-item="${id}"] > a`)!;
const detail = () => host.querySelector<HTMLElement>(`section[aria-label="${t("inbox-inbox.detail")}"]`)!;
const title = () => detail().querySelector<HTMLElement>("h2[data-item-title]")!;
const popped = (go: () => void) =>
  new Promise<void>((done, fail) => {
    const timer = setTimeout(() => fail(new Error("no Back happened")), 1_000);
    addEventListener("popstate", () => (clearTimeout(timer), done()), { once: true });
    go();
  });

beforeEach(async () => {
  calls.bulk = [];
  calls.items = [item("a1"), item("a2"), item("a3"), { ...item("d1"), done_at: new Date().toISOString(), done_by: "user" }];
  resetInboxForTests();
  vi.stubGlobal("CSS", { escape: (v: string) => v });
  // as a browser that answers a scroll with a promise (an effect handing it back to React broke the page)
  Element.prototype.scrollIntoView = vi.fn(() => Promise.resolve()) as unknown as Element["scrollIntoView"];
  drawn = () => true;
  Object.defineProperty(Element.prototype, "checkVisibility", { configurable: true, value(this: Element) { return drawn(this); } });
  history.pushState(null, "", "/inbox");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await render();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  delete (Element.prototype as { checkVisibility?: unknown }).checkVisibility;
  history.replaceState(null, "", "/");
});

describe("J / K and ? (the Inbox's single keys)", () => {
  const press = (key: string, target: EventTarget = document.body, over: KeyboardEventInit = {}) =>
    act(() => { target.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...over })); });

  it("moves one row from an older item opened through the conversation switcher", async () => {
    await loadConversation();
    press("j");
    expect(location.pathname).toBe("/inbox/a1");
    await render("a1");
    const older = chatSwitcher()?.querySelector<HTMLAnchorElement>('a[href="/inbox/a3"]')!;
    expect(older.textContent).toContain("Member B");
    expect(older.textContent).toContain("Confirm the string length");
    expect(chatSwitcher()?.textContent).not.toContain("Demo Group");
    act(() => older.focus());
    act(() => older.click());
    expect(location.pathname).toBe("/inbox/a3");
    await render("a3");
    expect(older.getAttribute("aria-current")).toBe("page");
    expect(document.activeElement).toBe(older);
    expect(title().textContent).toContain("Demo Group");
    expect(rowLink("a1").getAttribute("aria-current")).toBe("page");
    expect(rowLink("a3")).toBeNull();
    press("j", older);
    expect(location.pathname).toBe("/inbox/a2");
    await render("a2");
    expect(chatSwitcher()).toBeNull();
    press("k");
    expect(location.pathname).toBe("/inbox/a1");
  });

});

const chatSwitcher = () => detail().querySelector("[data-inbox-chat-switcher]");

async function loadConversation() {
  const [latest, other, earlier, filed] = calls.items;
  const chat = { feed_id: "demo-chat", is_group: true };
  calls.items = [
    { ...latest, lark: chat, title: "Choose a kite color", where: "Demo Group", sender: "Member A" },
    other,
    { ...earlier, lark: chat, title: "Demo Group：Check an earlier item", where: "Demo Group", sender: "Member B", summary: "Confirm the string length" },
    { ...filed, lark: chat },
    { ...item("fyi"), lark: chat, tier: "fyi" },
  ];
  await act(() => reloadInbox());
  await flush();
}

it("marks the current section's conversation items done and reopens them through Undo", async () => {
  await loadConversation();
  act(() => rowLink("a1").click());
  await render("a1", true);
  const strip = chatSwitcher()!;
  expect([...strip.querySelectorAll("a")].map((a) => a.getAttribute("href"))).toEqual(["/inbox/a1", "/inbox/a3"]);
  expect(strip.querySelector("[aria-current=page]")?.getAttribute("href")).toBe("/inbox/a1");
  const allDone = button(t("inbox-inboxdetail.chat_mark_all_done"))!;
  await popped(() => act(() => allDone.click()));
  await render(undefined, true);
  expect(location.pathname).toBe("/inbox");
  expect(rowLink("a1")).toBeNull();
  expect(rowLink("a2")).not.toBeNull();
  const items = [{ id: "a1", version: "v-a1" }, { id: "a3", version: "v-a3" }];
  expect(calls.bulk).toEqual([{ action: "done", items }]);
  const undo = [...document.querySelectorAll("button")].findLast((b) => b.textContent?.trim() === t("lib-inbox.undo"))!;
  await act(async () => undo.click());
  await flush();
  expect(calls.bulk).toEqual([{ action: "done", items }, { action: "reopen", items }]);
  expect(rowLink("a1")).not.toBeNull();
  expect(rowLink("a3")).toBeNull();
});
