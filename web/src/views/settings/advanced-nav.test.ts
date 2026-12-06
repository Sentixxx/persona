// @vitest-environment jsdom
// Verifies the simplified primary navigation + Settings › Advanced group for moved specialist pages.
import { afterEach, describe, expect, it, vi } from "vitest";
import { MODULES } from "../../modules";
import { enabledNavItems } from "../../core/module-host";
import { setModuleSwitchedOff } from "../../core/module-switch";
import { NAV_PAGES } from "../../lib/persona-nav";
import { ADVANCED_PAGE_LINKS, visibleAdvancedPageLinks } from "./nav";
import { searchSettings } from "./search";

const HAS_PROJECTS = MODULES.some((m) => m.id === "projects");
const HAS_POOLS = MODULES.some((m) => m.id === "execution-pools");
const HAS_SESSION_TREE = MODULES.some((m) => m.id === "session-tree");

afterEach(() => {
  setModuleSwitchedOff("execution-pools", false);
  setModuleSwitchedOff("session-tree", false);
});

describe("simplified primary nav and Settings › Advanced group", () => {
  it("puts Projects in module nav and removes routines, pools, providers, topology, and session-tree from primary nav", () => {
    expect(NAV_PAGES).toEqual(["home", "inbox", "messages", "todos", "machines", "terminal", "settings"]);
    expect(NAV_PAGES as readonly string[]).not.toContain("routines");
    const modulePaths = enabledNavItems().map((n) => n.path);
    if (HAS_PROJECTS) {
      expect(modulePaths).toContain("/projects");
    } else {
      expect(modulePaths).not.toContain("/projects");
    }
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
    const expectedVisible = [
      ...(HAS_POOLS ? ["/pools", "/providers", "/topology"] : []),
      ...(HAS_SESSION_TREE ? ["/session-tree"] : []),
      "/routines",
    ];
    expect(visibleAdvancedPageLinks().map((l) => l.path)).toEqual(expectedVisible);

    setModuleSwitchedOff("execution-pools", true);
    expect(visibleAdvancedPageLinks().map((l) => l.path)).toEqual([
      ...(HAS_SESSION_TREE ? ["/session-tree"] : []),
      "/routines",
    ]);

    setModuleSwitchedOff("session-tree", true);
    expect(visibleAdvancedPageLinks().map((l) => l.path)).toEqual(["/routines"]);
  });

  it.each(["en", "zh-Hans", "ja"])("localizes Settings › Advanced links and finds them via Settings search in %s", async (lang) => {
    vi.resetModules();
    const { initI18n } = await import("../../i18n");
    await initI18n(lang);
    const { MODULES: loadedModules } = await import("../../modules");
    const { ADVANCED_PAGE_LINKS: links } = await import("./nav");
    const { searchSettings: search } = await import("./search");
    for (const link of links) {
      const label = link.label();
      expect(label.trim()).not.toBe("");
      expect(link.hint().trim()).not.toBe("");
      if (!link.module || loadedModules.some((m) => m.id === link.module)) {
        expect(search(label).groups).toContainEqual(
          expect.objectContaining({ tab: "advanced", path: link.path }),
        );
      }
    }
  });

  it("indexes routines, pools, providers, topology, and session-tree in default Settings search", () => {
    const visible = visibleAdvancedPageLinks();
    expect(visible.length).toBeGreaterThanOrEqual(1);
    for (const link of visible) {
      expect(searchSettings(link.label()).groups).toContainEqual(
        expect.objectContaining({ tab: "advanced", path: link.path }),
      );
    }
  });
});
