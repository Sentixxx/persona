// @vitest-environment jsdom
// The optional lark module in minimal Persona Core:
// - Owns only the shortcut row in Settings › Connectors › Lark, gated by `module.lark` and the local module switch.
// - Does not inject pruned non-core pages (such as Messages or Inbox) into the sidebar.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { connectModuleHub, MODULES_FEATURE, registerModule, resetModulesForTest, type ModuleDescriptor } from "../../core/module-host";
import { SettingsRows } from "../../core/SettingsRows";
import { forgetModuleSwitches, setModuleSwitchedOff } from "../../core/module-switch";
import { t } from "../../i18n";
import { setSidebarCollapsed } from "../../lib/layout";
import { setMessagesHome } from "../../lib/messages-home";
import { getState, reset, subscribe } from "../../lib/store";
import { Sidebar } from "../../views/Sidebar";
import { lark } from "./module";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const chunk = vi.fn();
const catalog = vi.fn();
function counted(over: Partial<ModuleDescriptor> = {}): ModuleDescriptor {
  const locales = Object.fromEntries(Object.entries(lark.locales!).map(([lang, load]) => [lang, () => (catalog(lang), load())]));
  return { ...lark, locales, load: () => (chunk(), lark.load()), ...over };
}
const setState = (patch: Partial<ReturnType<typeof getState>>) => Object.assign(getState(), patch);

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 12; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const links = () => [...host.querySelectorAll<HTMLAnchorElement>("a")].map((a) => a.textContent?.trim() ?? "");
const sidebar = async () => {
  act(() => root.render(<Sidebar route={{ name: "machines" }} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
};
const MESSAGES = () => t("sidebar.nav_messages");

beforeEach(() => {
  connectModuleHub(getState, subscribe);
  localStorage.clear();
  forgetModuleSwitches();
  resetModulesForTest();
  chunk.mockClear();
  catalog.mockClear();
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
  resetModulesForTest();
  localStorage.clear();
  forgetModuleSwitches();
  vi.unstubAllGlobals();
});

describe("optional lark module", () => {
  it("shows Messages in the sidebar when messages.home is enabled without loading the optional lark module", async () => {
    registerModule(counted());
    await sidebar();
    expect(links()).not.toContain(MESSAGES());
    act(() => setMessagesHome(true));
    await flush();
    expect(links()).toContain(MESSAGES());
    expect(host.querySelector('a[href="/messages"]')).not.toBeNull();
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
  });

  it("draws its shortcut row in the Lark connector's section when enabled", async () => {
    registerModule(counted());
    act(() => root.render(<SettingsRows place="connectors.lark" />));
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain(t("lark-homeswitch.moved_label"));
    }, { timeout: 10_000 });
    expect(catalog).toHaveBeenCalledTimes(1);
    expect(chunk).toHaveBeenCalledTimes(1);
  });

  it("hides the Lark connector shortcut when switched off", async () => {
    setModuleSwitchedOff("lark", true);
    registerModule(counted());
    act(() => root.render(<SettingsRows place="connectors.lark" />));
    await flush();
    expect(host.textContent).toBe("");
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
  });

  it("gates the Lark connector shortcut on hub flag module.lark", async () => {
    registerModule(counted());
    expect(lark.feature).toBe("module.lark");
    setState({ features: [MODULES_FEATURE], loaded: true });
    act(() => root.render(<SettingsRows place="connectors.lark" />));
    await flush();
    expect(host.textContent).toBe("");
    setState({ features: [MODULES_FEATURE, "module.lark"], loaded: true });
    act(() => root.render(<SettingsRows place="connectors.lark" />));
    await vi.waitFor(async () => {
      await flush();
      expect(host.textContent).toContain(t("lark-homeswitch.moved_label"));
    }, { timeout: 10_000 });
  });
});
