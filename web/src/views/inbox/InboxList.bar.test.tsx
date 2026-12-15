// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const hub = vi.hoisted(() => ({ items: [] as unknown[] }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => {
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [{ id: "a1", email: "me@example.com" }] });
    if (path.startsWith("/inbox?")) return Promise.resolve({ items: hub.items });
    return Promise.resolve({});
  },
}));
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })) };
});

import { InboxList } from "./InboxList";
import { t } from "../../i18n";
import { resetInboxForTests, type InboxChannelKind, type InboxItem } from "../../lib/inbox";
import { resetMailForTests } from "../../lib/mail";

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
const show = async () => {
  act(() => root.render(<InboxList />));
  await flush();
};

beforeEach(() => {
  hub.items = [];
  localStorage.clear();
  resetInboxForTests();
  resetMailForTests();
  vi.stubGlobal("CSS", { escape: (v: string) => v });
  Element.prototype.scrollIntoView = vi.fn();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  localStorage.clear();
});
describe("By channel in the grouping menu", () => {
  const conn = (id: string, channel?: { id: string; kind: InboxChannelKind; name?: string }) =>
    item(id, { source: "examplechat", account: "examplechat", account_name: "Example chat", lark: undefined, connector: { thread: id, ...(channel && { channel }) } });
  const grouping = () => host.querySelector<HTMLButtonElement>(`[data-inbox-bar] button[aria-label="${t("inbox-inboxlist.grouping")}"]`)!;
  const radios = () => [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
  const options = () => radios().map((el) => [el.textContent, el.getAttribute("aria-checked")]);
  const groups = () => [...host.querySelectorAll<HTMLElement>('[data-section="action"] [data-group]')].map((g) => g.dataset.group!.split("|")[2]);
  const [bySource, byChannel, byTime] = [t("inbox-inboxlist.by_source"), t("inbox-inboxlist.by_channel"), t("inbox-inboxlist.by_time")];

  it("is not offered while no item names a channel", async () => {
    hub.items = [item("l1"), conn("g1")];
    await show();
    act(() => grouping().click());
    expect(options()).toEqual([[bySource, "true"], [byTime, "false"]]);
  });

  it("is offered once one does, groups a connector's items by channel, and is kept on this device", async () => {
    hub.items = [item("l1"), conn("c1", { id: "oc_a", kind: "group", name: "Room A" }), conn("c2", { id: "oc_b", kind: "group", name: "Room B" })];
    await show();
    expect(groups()).toEqual(["lark", "c:examplechat"]);
    act(() => grouping().click());
    expect(options()).toEqual([[bySource, "true"], [byChannel, "false"], [byTime, "false"]]);
    await act(async () => radios().find((el) => el.textContent === byChannel)!.click());
    await flush();
    expect(localStorage.getItem("inbox.grouping")).toBe("channel");
    expect(groups()).toEqual(["lark", "ch:examplechat:oc_a", "ch:examplechat:oc_b"]);
    expect(host.querySelector('[data-group="|action|ch:examplechat:oc_a"]')?.textContent).toContain("Room A");
  });

  it("stays in the menu while chosen, and draws as By source with no channel", async () => {
    localStorage.setItem("inbox.grouping", "channel");
    hub.items = [item("l1"), conn("g1")];
    await show();
    expect(groups()).toEqual(["lark", "c:examplechat"]);
    act(() => grouping().click());
    expect(options()).toEqual([[bySource, "false"], [byChannel, "true"], [byTime, "false"]]);
  });
});
