// @vitest-environment jsdom
// The item's hand-off bar (the 2026-12 quick actions, InboxHandOff.tsx): a chip hands the item off at once behind a toast
// with Undo and View, in the words its manager gave on the item's page (#19151), and the page stays; Undo takes it back
// (typed words go back into the field); an older hub's item keeps this client's words. The page's single keys: B is
// the background chip, A the field, T the to-do's due times, none of them while typing. The hub is faked; data made up.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import type { InboxItem } from "../../lib/inbox";
import { resetTypedAsksForTests } from "../../lib/inbox-handoff";
import { resetManagerChoice, settleRosterDefault } from "../../lib/manager-choice";
import { InboxDetail } from "./InboxDetail";
import { handOffs } from "./handoff-send";
import { HandOffToasts } from "./InboxHandOff";
import { resetKBChatsForTests } from "./InboxKBChat";

vi.mock("../../lib/extension-slots", () => ({ useInboxItemPlace: () => undefined }));
vi.mock("../../lib/translate", () => ({ useTranslatePrefs: () => ({ enabled: false }), hubTranslation: () => undefined }));
vi.mock("./ConnectorThread", async (original) => ({ ...(await original<typeof import("./ConnectorThread")>()), ConnectorBody: () => null }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item: InboxItem = {
  id: "gh:o/r#7", source: "github", kind: "mention", account: "gh", account_name: "GitHub", title: "Release notes", preview: "Can you check the dates?",
  count: 1, tier: "action", connector: { thread: "o/r#7", can_reply: true },
};
const handoff = {
  presets: [
    { id: "summarize", title: "Sum up", ask: "HUB: summarize it" },
    { id: "background", title: "Dig in", ask: "HUB: look into the background" },
    { id: "handle", title: "Do it", ask: "HUB: handle it" },
  ],
  targets: [{ machine_id: "m1", session_id: "s1", title: "Weather app", machine: "Laptop", active_at: "2026-12-01T00:00:00Z" }],
  more: 0,
};

let host: HTMLDivElement;
let root: Root;
let page: Record<string, unknown>;
let posts: { path: string; body: Record<string, unknown> }[];

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const chip = (id: string) => host.querySelector<HTMLButtonElement>(`[data-handoff-chip="${id}"]`);
const field = () => host.querySelector<HTMLTextAreaElement>("[data-handoff-field]")!;
const toast = () => host.querySelector<HTMLElement>("[data-handoff-toast]");
const toastButton = (label: string) => [...(toast()?.querySelectorAll("button") ?? [])].find((b) => b.textContent === label)!;
const handOffPosts = () => posts.filter((p) => p.path.endsWith("/handoff"));
const press = (key: string, target: EventTarget = document.body, over: KeyboardEventInit = {}) =>
  act(() => { target.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...over })); });

beforeEach(async () => {
  await initI18n("en");
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  resetManagerChoice();
  settleRosterDefault();
  resetKBChatsForTests();
  resetTypedAsksForTests();
  handOffs.reset();
  localStorage.clear();
  setToken("synthetic-owner-a");
  page = { ...item, context: "Can you check the dates?", handoff };
  posts = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const path = decodeURIComponent(new URL(url, "http://hub").pathname.replace(/^\/api\/v1/, ""));
    const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    if (init?.method === "POST") {
      posts.push({ path, body: JSON.parse(String(init.body ?? "{}")) });
      if (path.endsWith("/handoff")) return json({ session: { machine_id: "server", session_id: "main-1" } });
      return json({});
    }
    if (path === `/inbox/${item.id}`) return json(page);
    return json({});
  }));
  history.replaceState(null, "", "/inbox/gh:o%2Fr%237");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  handOffs.reset();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  resetManagerChoice();
  history.replaceState(null, "", "/");
});

const draw = async () => {
  await act(async () => root.render(<><InboxDetail item={item} loaded /><HandOffToasts /></>));
  // the item's page read
  await act(async () => { await vi.advanceTimersByTimeAsync(50); });
  await flush();
};

describe("the item's hand-off bar", () => {
  it("hands off in the manager's words five seconds after a chip, and stays on the page", async () => {
    await draw();
    expect([chip("summarize"), chip("background"), chip("handle")].map((c) => c?.textContent)).toEqual(["Sum up", "Dig in", "Do it"]);
    act(() => chip("background")!.click());
    expect(toast()?.textContent).toContain(t("inbox-quick.handing", { target: t("inbox-quick.target_main"), what: "Dig in" }));
    await act(async () => { await vi.advanceTimersByTimeAsync(4000); });
    expect(handOffPosts()).toEqual([]);
    await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
    await flush();
    expect(handOffPosts()).toHaveLength(1);
    const text = String(handOffPosts()[0].body.text);
    expect(text).toContain("<persona-context");
    expect(text.trim().endsWith("HUB: look into the background")).toBe(true);
    expect(toast()?.getAttribute("data-handoff-toast")).toBe("sent");
    expect(toast()?.textContent).toContain(t("inbox-quick.handed", { target: t("inbox-quick.target_main") }));
    expect(location.pathname).toBe("/inbox/gh:o%2Fr%237");
  });

  it("Undo takes a typed ask back into the field, and nothing goes", async () => {
    await draw();
    act(() => {
      const el = field();
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, "Ask Ana about the dates");
      el.dispatchEvent(new Event("input", { bubbles: true }));
    });
    press("Enter", field(), { metaKey: true });
    expect(field().value).toBe("");
    act(() => toastButton(t("lib-inbox.undo")).click());
    expect(field().value).toBe("Ask Ana about the dates");
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
    await flush();
    expect(handOffPosts()).toEqual([]);
    expect(toast()).toBeNull();
  });

  it("keeps this client's words for an older hub's item", async () => {
    page = { ...item, context: "Can you check the dates?" };
    await draw();
    expect(chip("background")?.textContent).toBe(t("inbox-quick.preset_background"));
    act(() => chip("background")!.click());
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    await flush();
    expect(String(handOffPosts()[0]?.body.text).trim().endsWith(t("lib-inbox-page.handoff_research"))).toBe(true);
  });

  it("offers Draft reply as the manager says", async () => {
    await act(async () => root.render(<InboxDetail item={{ ...item, can_draft: false }} loaded />));
    await flush();
    expect(chip("draft")).toBeNull();
    await act(async () => root.render(<InboxDetail item={{ ...item, id: "gh:o/r#8", connector: { thread: "o/r#8", can_reply: false }, can_draft: true }} loaded />));
    await flush();
    expect(chip("draft")?.textContent).toBe(t("inbox-quick.draft_reply"));
  });
});

describe("the page's single keys", () => {
  it("B hands off the background ask, A goes to the field, and neither counts while typing", async () => {
    await draw();
    press("a");
    expect(document.activeElement).toBe(field());
    press("b", field());
    expect(toast()).toBeNull();
    act(() => field().blur());
    press("b");
    expect(toast()?.getAttribute("data-handoff-toast")).toBe("queued");
    expect(toast()?.textContent).toContain("Dig in");
  });

  it("T opens the due times, Tomorrow among them", async () => {
    await draw();
    press("t");
    const rows = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((r) => r.textContent);
    expect(rows).toEqual([t("inbox-inboxlist.todo_hour"), t("inbox-inboxlist.todo_today"), t("inbox-quick.todo_tomorrow"), t("inbox-quick.todo_pick"), t("inbox-quick.todo_none")]);
    // the menu is open: the keys wait
    press("b");
    expect(toast()).toBeNull();
  });
});
