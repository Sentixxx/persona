// @vitest-environment jsdom
// Verifies the simplified primary navigation + Settings › Advanced group for moved specialist pages.
import { afterEach, describe, expect, it, vi } from "vitest";
import "../../modules";
import { enabledNavItems } from "../../core/module-host";
import { setModuleSwitchedOff } from "../../core/module-switch";
import { NAV_PAGES } from "../../lib/persona-nav";
import { ADVANCED_PAGE_LINKS, visibleAdvancedPageLinks } from "./nav";
import { searchSettings } from "./search";

afterEach(() => {
  setModuleSwitchedOff("execution-pools", false);
  setModuleSwitchedOff("session-tree", false);
});

describe("simplified primary nav and Settings › Advanced group", () => {
  it("puts Projects in module nav and removes routines, pools, providers, topology, and session-tree from primary nav", () => {
    expect(NAV_PAGES).toEqual(["home", "inbox", "messages", "todos", "machines", "terminal", "settings"]);
    expect(NAV_PAGES as readonly string[]).not.toContain("routines");
    const modulePaths = enabledNavItems().map((n) => n.path);
    expect(modulePaths).toContain("/projects");
    for (const moved of ["/pools", "/providers", "/topology", "/session-tree"]) {
      expect(modulePaths).not.toContain(moved);
    }
  });

  it("keeps all five moved advanced pages reachable under Settings › Advanced and respects module switches", () => {
    expect(ADVANCED_PAGE_LINKS.map((l) => l.path)).toEqual([
      "/pools",
      "/providers",
      "/topology",
      "/session-tree",
      "/routines",
    ]);
    expect(visibleAdvancedPageLinks().map((l) => l.path)).toEqual([
      "/pools",
      "/providers",
      "/topology",
      "/session-tree",
      "/routines",
    ]);

    setModuleSwitchedOff("execution-pools", true);
    expect(visibleAdvancedPageLinks().map((l) => l.path)).toEqual(["/session-tree", "/routines"]);

    setModuleSwitchedOff("session-tree", true);
    expect(visibleAdvancedPageLinks().map((l) => l.path)).toEqual(["/routines"]);
  });

  it.each(["en", "zh-Hans", "ja"])("localizes Settings › Advanced links and finds them via Settings search in %s", async (lang) => {
    vi.resetModules();
    const { initI18n } = await import("../../i18n");
    await initI18n(lang);
    await import("../../modules");
    const { ADVANCED_PAGE_LINKS: links } = await import("./nav");
    const { searchSettings: search } = await import("./search");
    for (const link of links) {
      const label = link.label();
      expect(label.trim()).not.toBe("");
      expect(link.hint().trim()).not.toBe("");
      expect(search(label).groups).toContainEqual(
        expect.objectContaining({ tab: "advanced", path: link.path }),
      );
    }
  });

  it("indexes routines, pools, providers, topology, and session-tree in default Settings search", () => {
    for (const link of ADVANCED_PAGE_LINKS) {
      expect(searchSettings(link.label()).groups).toContainEqual(
        expect.objectContaining({ tab: "advanced", path: link.path }),
      );
    }
  });
});
