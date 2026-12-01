// @vitest-environment jsdom
// The pages put away in Settings › General › Sidebar pages wait under More (docs/web/web.md "The sidebar's pages"): a
// fold at the end of the page list, folded until opened and kept open while one of its pages is open. The pages used
// now and then (Scheduled tasks, Knowledge, Machines, Settings) wait there too until the user puts them in the list (the
// owner, 2026-12-01). The rail and the settings list follow the same choices; the rail and a phone's grid keep a More menu.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { setSidebarCollapsed } from "../lib/layout";
import { getSidebarPrefs, resetSidebarPrefs, setPageGroup, setPageShown } from "../lib/sidebar-pages";
import { reset } from "../lib/store";
import { SidebarPagesGroup } from "./settings/SidebarPages";
import { NavGrid, Sidebar, SidebarRail } from "./Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};
const pageLinks = () => [...host.querySelectorAll<HTMLAnchorElement>("a")].map((a) => a.textContent?.trim() ?? "");
const moreButton = () => [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("更多"));
/** The names of the pages drawn under the page list's More. */
const moreRows = () => [...host.querySelectorAll<HTMLAnchorElement>('[data-page-list] [data-page-group="more"] a')].map((a) => a.textContent?.trim() ?? "");
const menuRows = () => [...document.body.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].map((r) => r.textContent ?? "");
const closeMenu = async () => {
  act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  await flush();
};
/** The head's assistant menu, opened (its chunk loads on the first click): its rows' text. */
const headMenuRows = async () => {
  act(() => host.querySelector<HTMLElement>("[data-assistant-switcher]")!.click());
  await act(() => vi.dynamicImportSettled());
  await flush();
  const rows = menuRows();
  await closeMenu();
  return rows;
};

beforeEach(() => {
  localStorage.clear();
  setSidebarCollapsed(false);
  vi.stubGlobal("fetch", vi.fn(() => Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }))));
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetSidebarPrefs();
  vi.unstubAllGlobals();
});

describe("更多 in the sidebar", () => {
  it("is not there while every page is in the list", async () => {
    for (const k of ["routines", "kb", "machines"]) setPageShown(k, true);
    setPageGroup("settings", ""); // Settings is never hidden or shown by choice: put on top by its group
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(moreButton()).toBeUndefined();
  });

  it("holds the daily pages put away in a fold at the list's end, folded until opened, and opens to them", async () => {
    setPageShown("inbox", false);
    setPageShown("todos", false);
    setPageShown("kb", false);
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const more = moreButton()!;
    expect(more.textContent?.trim()).toBe("更多");
    expect(more.getAttribute("aria-expanded")).toBe("false");
    // the page list's last group
    const group = more.closest<HTMLElement>("[data-page-group]")!;
    expect(group.getAttribute("data-page-group")).toBe("more");
    expect(group.parentElement!.matches("[data-page-list]")).toBe(true);
    expect(group.nextElementSibling).toBeNull();
    // the folded More draws none of its pages; opened, it lists them as rows, and stays open next time
    expect(pageLinks()).not.toContain("收件箱");
    expect(pageLinks()).not.toContain("待办");
    act(() => more.click());
    expect(more.getAttribute("aria-expanded")).toBe("true");
    expect(moreRows()).toEqual(["定时任务", "机器", "设置", "收件箱", "待办", "知识库"]);
    expect(localStorage.getItem("fold:pages:more")).toBe("0");
    // the head's assistant menu lists no pages, only its own Settings row
    const head = await headMenuRows();
    expect(head).toContain("设置");
    expect(head).not.toContain("定时任务");
  });

  it("is open while one of its pages is open, that page's row current, without keeping the fold open", async () => {
    setPageShown("inbox", false);
    act(() => root.render(<Sidebar route={{ name: "inbox" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const more = moreButton()!;
    expect(more.getAttribute("aria-expanded")).toBe("true");
    expect(more.querySelector("span.font-medium")?.textContent).toBe("更多");
    const inbox = host.querySelector<HTMLAnchorElement>('[data-page-group="more"] a[href="/inbox"]')!;
    expect(inbox.textContent?.trim()).toBe("收件箱");
    expect(inbox.getAttribute("aria-current")).toBe("page");
    // opened to show the page, not by the user: the next load starts folded again
    expect(localStorage.getItem("fold:pages:more")).toBeNull();
  });

  it("keeps More available for pages put away in an older arrangement", async () => {
    setPageShown("inbox", false);
    setPageShown("kb", false);
    localStorage.setItem("sidebar.pages", JSON.stringify({ ...getSidebarPrefs(), more: false }));
    act(() => root.render(<Sidebar route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    expect(moreButton()).toBeTruthy();
    expect(getSidebarPrefs()).not.toHaveProperty("more");
    expect(pageLinks()).not.toContain("收件箱");
    act(() => moreButton()!.click());
    await flush();
    expect(moreRows()).toEqual(expect.arrayContaining(["收件箱", "知识库", "设置"]));
  });

  it("is a ⋯ on the rail that lists them", async () => {
    setPageShown("inbox", false);
    act(() => root.render(<SidebarRail route={{ name: "home" }} onSearch={() => {}} onNewAgent={() => {}} />));
    await flush();
    const labels = [...host.querySelectorAll("nav a")].map((a) => a.getAttribute("aria-label"));
    expect(labels).not.toContain("收件箱");
    const more = host.querySelector<HTMLButtonElement>('nav button[aria-haspopup="menu"]')!;
    // Inbox, put away, and the pages used now and then
    expect(more.getAttribute("aria-label")).toBe("更多（5 个页面）");
    act(() => more.click());
    await flush();
    expect(menuRows()).toContain("收件箱");
  });

  it("is a ⋯ in the phone drawer's grid whose pick closes the drawer", async () => {
    const onNavigate = vi.fn();
    const page = (k: string, label: string) => ({ k, to: { name: k } as never, icon: "gear" as const, label });
    act(() => root.render(<NavGrid pages={[page("home", "总览")]} more={[page("kb", "知识库")]} activeKey="home" go={() => () => {}} onNavigate={onNavigate} />));
    act(() => host.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!.click());
    await flush();
    const row = [...document.querySelectorAll<HTMLElement>('[role="menuitem"], [role="menuitemcheckbox"]')].find((el) => el.textContent?.includes("知识库"))!;
    act(() => row.click());
    await flush();
    expect(location.pathname).toBe("/kb");
    expect(onNavigate).toHaveBeenCalledTimes(1);
  });
});

describe("设置 › 通用 › 侧栏", () => {
  it("switches a page between the list and 更多, and 设置 cannot be switched off", async () => {
    act(() => root.render(<SidebarPagesGroup />));
    await flush();
    const sw = (name: string) => host.querySelector<HTMLButtonElement>(`button[role="switch"][aria-label="在侧边栏显示「${name}」"]`)!;
    expect(sw("知识库").getAttribute("aria-checked")).toBe("true");
    act(() => sw("知识库").click());
    expect(getSidebarPrefs().hidden).toEqual(["kb"]);
    expect(sw("知识库").getAttribute("aria-checked")).toBe("false");
    expect(host.textContent).toContain("位于「更多」中");
    expect(sw("设置").disabled).toBe(true);
    // a built-in page's line says where it is, not its badge's explanation
    const inbox = host.querySelector('li[data-page="inbox"]')!;
    expect(inbox.textContent).not.toContain("·");
  });

  it("moves a page with its arrows, and 恢复默认 forgets every choice", async () => {
    act(() => root.render(<SidebarPagesGroup />));
    await flush();
    const order = () => [...host.querySelectorAll("li[data-page]")].map((li) => li.getAttribute("data-page"));
    const first = order()[0]!;
    const second = order()[1]!;
    const down = host.querySelector<HTMLButtonElement>(`li[data-page="${first}"] button[aria-label^="下移"]`)!;
    act(() => down.click());
    expect(order().slice(0, 2)).toEqual([second, first]);
    const reset = [...host.querySelectorAll("button")].find((b) => b.textContent === "恢复默认")!;
    act(() => reset.click());
    expect(order().slice(0, 2)).toEqual([first, second]);
    expect(getSidebarPrefs()).toEqual({ order: [], shown: [], hidden: [] });
  });

  it("has no hide-More control while keeping put-away pages in the normal list", async () => {
    setPageShown("kb", false);
    act(() => root.render(<SidebarPagesGroup />));
    await flush();
    expect(host.querySelector("[data-sidebar-more]")).toBeNull();
    expect(host.textContent).not.toContain("显示「更多」");
    expect(getSidebarPrefs().hidden).toEqual(["kb"]);
    expect(host.textContent).toContain("位于「更多」中");
  });
});
