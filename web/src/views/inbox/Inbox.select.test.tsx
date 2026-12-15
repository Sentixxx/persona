// @vitest-environment jsdom
// Selecting in the inbox (#2059): "Select" at the top right turns the open items in sight into checkboxes (the agents waiting
// and the done items stay as they are, dimmed), the bar under the list says how many are picked, "Select all" picks what the
// list shows, "Mark as done" files the picked ones in one bulk request and ends selecting; Done or Esc ends it too. Marking
// is Persona's only (the user's choice): no "Mark as read", nothing written back to Lark or mail.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const calls = vi.hoisted(() => ({ list: [] as { path: string; method: string; json?: unknown }[], items: [] as unknown[], cleanAll: undefined as (() => void) | undefined }));
vi.mock("../../ui/atoms", async (orig) => {
  const m = await orig<typeof import("../../ui/atoms")>();
  return {
    ...m,
    Menu: (props: React.ComponentProps<typeof m.Menu>) => {
      const entry = props.items.find((item) => item.key === "clean-all");
      if (entry) calls.cleanAll = entry.onSelect;
      return <m.Menu {...props} />;
    },
  };
});
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: { method?: string; json?: { items?: { id: string }[] } }) => {
    calls.list.push({ path, method: init?.method ?? "GET", json: init?.json });
    if (path.startsWith("/inbox?")) return Promise.resolve({ items: calls.items });
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [] });
    if (path === "/inbox/bulk") {
      const ids = new Set((init?.json?.items ?? []).map((x) => x.id));
      const changed = (calls.items as { id: string }[]).filter((x) => ids.has(x.id)).map((x) => ({ ...x, done_at: "2026-11-09T05:00:00Z", done_by: "user" }));
      return Promise.resolve({ changed, unchanged: [], skipped: [] });
    }
    return Promise.resolve({});
  },
}));
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })) };
});

import { t } from "../../i18n";
import { reloadInbox, resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { Inbox } from "./Inbox";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (id: string, patch: Partial<InboxItem> = {}): InboxItem => ({
  id, source: "lark", kind: "group", account: "feishu", account_name: "Lark", title: `chat ${id}`, preview: "text", count: 1,
  updated_at: "2026-11-09T04:00:00Z", tier: "action", version: `v-${id}`, lark: { feed_id: id, is_group: true }, ...patch,
});

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === text);
// the rows in sight: a closed section keeps its rows, inert
const boxes = () => [...host.querySelectorAll<HTMLElement>('[role="checkbox"]')].filter((b) => !b.closest("[inert]"));
const bar = () => host.querySelector("[data-pick-bar]");
const click = async (el: Element | undefined) => {
  expect(el).toBeDefined();
  await act(async () => (el as HTMLElement).click());
  await flush();
};

beforeEach(async () => {
  calls.list = [];
  calls.cleanAll = undefined;
  // two in Needs you, one in FYI, one in Collapsed (closed at first), one done
  calls.items = [item("a1", { agent: { state: "drafted", draft: "好的，周五前给你。" } as InboxItem["agent"] }), item("a2"), item("f1", { tier: "fyi" }), item("n1", { tier: "noise" }), item("d1", { done_at: "2026-11-09T03:00:00Z", done_by: "user" })];
  resetInboxForTests();
  vi.stubGlobal("CSS", { escape: (v: string) => v });
  Element.prototype.scrollIntoView = vi.fn();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<Inbox onToggleSidebar={() => {}} />));
  await flush();
  // the section bar opens on Needs you (#9053): these cases start on the stacked page, All
  await click(choice("all"));
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const choice = (id: string) => host.querySelector<HTMLButtonElement>(`[data-bar-choice="${id}"]`) ?? undefined;
describe("inbox selection (#2059)", () => {
  it("picks and unpicks every matching item from one conversation checkbox", async () => {
    const chat = { feed_id: "demo-chat", is_group: true };
    calls.items = [
      item("a1", { lark: chat, title: "Choose a kite color" }),
      item("a2", { lark: chat, title: "Check the string length" }),
      item("f1", { lark: chat, tier: "fyi" }),
    ];
    await act(() => reloadInbox());
    await click(button("选择"));
    const search = host.querySelector<HTMLInputElement>(`input[aria-label="${t("inbox-inboxlist.search_label")}"]`)!;
    const query = async (value: string) => {
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, value);
        search.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await flush();
    };
    await query("string length");
    await click(boxes()[0]);
    await query("");
    const box = boxes()[0];
    expect(box.closest("[data-item]")?.getAttribute("data-item")).toBe("a1");
    expect(box.getAttribute("aria-checked")).toBe("mixed");
    await click(box);
    expect(box.getAttribute("aria-checked")).toBe("true");
    expect(bar()?.textContent).toContain("已选 2 项");
    expect(boxes()[1].getAttribute("aria-checked")).toBe("false");
    await click(box);
    expect(box.getAttribute("aria-checked")).toBe("false");
    expect(bar()?.textContent).toContain("已选 0 项");
    await click(box);
    await click(button("标为已处理"));
    expect(calls.list.find((c) => c.path === "/inbox/bulk")?.json).toEqual({
      action: "done", items: [{ id: "a1", version: "v-a1" }, { id: "a2", version: "v-a2" }],
    });
  });

});
