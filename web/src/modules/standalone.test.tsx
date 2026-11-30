// @vitest-environment jsdom
// The modules with a page of their own (src/modules/standalone.ts, #14404; docs/web/web.md "Modules"): what main.tsx
// draws in place of the app on such a page's address, before App and before anything is registered, and nothing at all
// on any other address or while the module is switched off.
import { createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { isValidElement } from "react";
import { forgetModuleSwitches, setModuleSwitchedOff } from "../core/module-switch";
import { rememberHubModules } from "../core/module-hub-storage";
import { registeredModules, resetModulesForTest, type ModuleDescriptor } from "../core/module-host";
import { hubServesHere, STANDALONE_MODULES, standalonePage } from "./standalone";

vi.mock("../views/theme", () => ({})); // follows the system theme through matchMedia, which jsdom has none of

function FakeStandaloneView() {
  return createElement("div", null, "standalone");
}

const chunk = vi.fn();
const catalog = vi.fn();

const fakeCatalog = {
  default: { "demo-standalone.title": "Demo" },
  fallbacks: { en: { "demo-standalone.title": "Demo" }, "zh-Hans": {}, ja: {} },
};

const fakeStandalone: ModuleDescriptor = {
  id: "demo-standalone",
  feature: "module.demo-standalone",
  title: () => "Demo Standalone",
  description: () => "Demo standalone module",
  standalonePages: ["demo"],
  locales: {
    en: async () => fakeCatalog,
    "zh-Hans": async () => fakeCatalog,
    ja: async () => fakeCatalog,
  },
  load: async () => ({
    Standalone: () => createElement(FakeStandaloneView),
  }),
};

function counted(): ModuleDescriptor {
  const locales = Object.fromEntries(Object.entries(fakeStandalone.locales!).map(([lang, load]) => [lang, () => (catalog(lang), load())]));
  return { ...fakeStandalone, locales, load: () => (chunk(), fakeStandalone.load()) };
}

// no hello in time: the hub flag rule's "no hello yet", every module on
const noHello = async () => null;
const helloWith = (features: string[]) => async () => features;

beforeEach(() => {
  localStorage.clear();
  forgetModuleSwitches();
  resetModulesForTest();
  chunk.mockClear();
  catalog.mockClear();
});

afterEach(() => {
  localStorage.clear();
  forgetModuleSwitches();
  resetModulesForTest();
  window.history.replaceState(null, "", "/");
});

describe("the modules' pages of their own", () => {
  it("is what main.tsx draws in place of the app on its addresses, before anything is registered", async () => {
    expect(Array.isArray(STANDALONE_MODULES)).toBe(true);
    const list = [counted()];
    // another address is the app's: nothing registered, loaded or taken
    window.history.replaceState(null, "", "/kb/notes#token=t1");
    expect(await standalonePage(window.location.href, list, noHello)).toBeNull();
    expect(window.location.hash).toBe("#token=t1");
    expect(chunk).not.toHaveBeenCalled();
    window.history.replaceState(null, "", "/demo/mac#token=t1");
    const page = await standalonePage(window.location.href, list, noHello);
    expect(isValidElement(page) && page.type).toBe(FakeStandaloneView);
    expect(window.location.hash).toBe("#token=t1");
    expect(catalog).toHaveBeenCalledTimes(1);
    expect(chunk).toHaveBeenCalledTimes(1);
    // the host's registry is App's: the page needed none of it
    expect(registeredModules()).toEqual([]);
  });

  it("switched off, leaves its address to the app with the fragment dropped, loading nothing", async () => {
    setModuleSwitchedOff("demo-standalone", true);
    window.history.replaceState(null, "", "/demo/mac#token=t1&embed=1");
    expect(await standalonePage(window.location.href, [counted()], noHello)).toBeNull();
    expect(window.location.hash).toBe("");
    expect(window.location.pathname).toBe("/demo/mac");
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
  });

  it("follows the hub's hello: off where it publishes module flags without the module's, loading nothing", async () => {
    window.history.replaceState(null, "", "/demo/mac#token=t1&embed=1");
    expect(await standalonePage(window.location.href, [counted()], helloWith(["modules", "lark"]))).toBeNull();
    expect(window.location.hash).toBe("");
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
    window.history.replaceState(null, "", "/demo/mac#token=t1");
    expect(isValidElement(await standalonePage(window.location.href, [counted()], helloWith(["modules", "module.demo-standalone"])))).toBe(true);
  });

  it("keeps a remembered hub-off module absent when no new hello arrives, and allows a live hello to turn it on", async () => {
    const key = `persona.modules.hub:${location.origin}`;
    rememberHubModules(["modules"], location.origin, "");
    window.history.replaceState(null, "", "/demo/mac#token=t1&embed=1");
    expect(await standalonePage(window.location.href, [counted()], noHello)).toBeNull();
    expect(window.location.hash).toBe("");
    expect(chunk).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();

    window.history.replaceState(null, "", "/demo/mac#token=t1");
    expect(isValidElement(await standalonePage(window.location.href, [counted()], helloWith(["terminal_stream"])))).toBe(true);
    expect(localStorage.getItem(key)).toBeNull();

    window.history.replaceState(null, "", "/demo/mac#token=t1");
    expect(isValidElement(await standalonePage(window.location.href, [counted()], helloWith(["modules", "module.demo-standalone"])))).toBe(true);
    expect(localStorage.getItem(key)).toBe(JSON.stringify(["module.demo-standalone"]));
    expect(chunk).toHaveBeenCalledTimes(2);
    expect(catalog).toHaveBeenCalledTimes(2);
  });

  it("asks the hub with the page's own token, and takes no hello or an older hub as on", async () => {
    const seen: string[] = [];
    const hello = (features: string[] | null) => async (token: string) => (seen.push(token), features);
    expect(await hubServesHere(fakeStandalone, "t1", hello(null))).toBe(true);
    expect(await hubServesHere(fakeStandalone, "t1", hello(["lark"]))).toBe(true);
    expect(await hubServesHere(fakeStandalone, "t1", hello(["modules"]))).toBe(false);
    expect(await hubServesHere({ ...fakeStandalone, feature: undefined }, "t1", hello(["modules"]))).toBe(true);
    window.history.replaceState(null, "", "/demo/mac#token=from-app");
    await standalonePage(window.location.href, [counted()], hello(null));
    expect(seen.at(-1)).toBe("from-app");
  });
});
