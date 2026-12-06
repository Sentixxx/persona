// Settings › Models' pages: which one an address asks for, and which a hub has (#18378, #19426).
import { afterEach, describe, expect, it } from "vitest";
import { registerModule, resetModulesForTest, type ModuleModelsPage } from "../../core/module-host";
import { takeImportLink } from "../../lib/import-link";
import { MODELS_VIEW_PARAM, availableModelsPages, modelsPageOfAnchor, requestedModelsPage, shownModelsPage } from "./models-pages";
import { settingsAt } from "./nav";
import { SEARCH_INDEX } from "./search";

const at = (address: string) => {
  const u = new URL(address, "https://hub.example");
  return requestedModelsPage(u.search, u.hash, settingsAt(u.search, u.hash).sub);
};

const syntheticPage: ModuleModelsPage = {
  key: "extra",
  before: "connections",
  label: () => "Extra",
  hint: () => "Extra hint",
  anchors: ["settings-extra-items", "extra-items"],
};

afterEach(() => {
  resetModulesForTest();
});

describe("the page an address asks for", () => {
  it("names none on the plain tab, so the hub's first page is shown", () => {
    expect(at("/settings?tab=models")).toBeNull();
    expect(at("/settings?tab=models&view=nothing")).toBeNull();
  });

  it("opens the core page it names", () => {
    for (const page of ["connections", "computers", "uses"] as const) {
      expect(at(`/settings?tab=models&${MODELS_VIEW_PARAM}=${page}`)).toBe(page);
    }
  });

  it("opens a module-registered page and resolves its anchors only while registered", () => {
    expect(at(`/settings?tab=models&${MODELS_VIEW_PARAM}=extra`)).toBeNull();
    expect(at("/settings?tab=models#settings-extra-items")).toBeNull();
    expect(settingsAt("?tab=models", "#settings-extra-items").section).toBeNull();

    registerModule({
      id: "extra-mod",
      title: () => "Extra",
      description: () => "Extra",
      modelsPages: [syntheticPage],
      settingsSearch: [{ tab: "models", group: () => "Extra rows", anchor: "settings-extra-zones", modelsPage: "computers", anchors: ["settings-extra-zones", "extra-zones"] }],
      load: async () => ({ modelsPages: { extra: () => null } }),
    });

    expect(at(`/settings?tab=models&${MODELS_VIEW_PARAM}=extra`)).toBe("extra");
    expect(at("/settings?tab=models#settings-extra-items")).toBe("extra");
    expect(at("/settings?tab=models#settings-extra-zones")).toBe("computers");
    expect(modelsPageOfAnchor("extra-items")).toBe("extra");
    expect(modelsPageOfAnchor("extra-zones")).toBe("computers");
  });

  it("opens the page that holds a section linked from before the pages", () => {
    expect(at("/settings?tab=models#settings-providers")).toBe("connections");
    expect(at("/settings?tab=models#settings-execution-channels")).toBe("connections");
    expect(at("/settings?tab=models#settings-runtimes")).toBe("computers");
    expect(at("/settings?tab=models#settings-model-config")).toBe("uses");
    expect(at("/settings?tab=model-config")).toBeNull(); // the legacy tab: its section comes from nav.ts
    expect(settingsAt("?tab=model-config").section).toBe("model-config");
    expect(modelsPageOfAnchor(`settings-${settingsAt("?tab=model-config").section}`)).toBe("uses");
  });

  it("opens the model configuration for the links that mean the main chat's model", () => {
    expect(at("/settings?tab=models#settings-model-config")).toBe("uses");
  });

  it("keeps an open use on its page whatever else the address says", () => {
    expect(at("/settings?tab=models&purpose=kb")).toBe("uses");
    expect(at("/settings?tab=models&purpose=kb&view=connections#settings-providers")).toBe("uses");
  });

  it("lets the place a fragment names win over a page named beside it", () => {
    expect(at("/settings?tab=models&view=uses#settings-providers")).toBe("connections");
  });

  it("opens the providers for the links that add or open one", () => {
    expect(at("/settings?tab=models&add=1")).toBe("connections");
    expect(at("/settings?tab=models&launcher=work-claude")).toBe("connections");
    // a provider import link, as main.tsx and App.tsx leave the address (lib/import-link.ts)
    expect(at(takeImportLink("https://hub.example/settings?tab=models#import=eyJr")!.rest)).toBe("connections");
    expect(at(takeImportLink("https://hub.example/overview#import=eyJr")!.rest)).toBe("connections");
    expect(at(takeImportLink("https://hub.example/settings?tab=general#import=eyJr")!.rest)).toBe("connections");
  });
});

describe("the pages a hub has", () => {
  it("inserts module pages before their anchor core page", () => {
    expect(availableModelsPages({ catalog: true }, [syntheticPage])).toEqual(["extra", "connections", "computers", "uses"]);
    expect(availableModelsPages({ catalog: true, missing: new Set(["extra"]) }, [syntheticPage])).toEqual(["connections", "computers", "uses"]);
  });

  it("opens on the providers without module pages, and has no Computers page before the catalog", () => {
    expect(availableModelsPages({ catalog: true }, [])).toEqual(["connections", "computers", "uses"]);
    expect(availableModelsPages({ catalog: false }, [])).toEqual(["connections", "uses"]);
  });

  it("shows the page asked for when the hub has it, else its first", () => {
    const old = availableModelsPages({ catalog: false }, []);
    expect(shownModelsPage(null, old)).toBe("connections");
    expect(shownModelsPage("extra", old)).toBe("connections");
    expect(shownModelsPage("computers", old)).toBe("connections");
    expect(shownModelsPage("uses", old)).toBe("uses");
    const all = availableModelsPages({ catalog: true }, [syntheticPage]);
    expect(shownModelsPage(null, all)).toBe("extra");
    expect(shownModelsPage("computers", all)).toBe("computers");
  });
});

describe("Settings search inside the tab", () => {
  it("knows the page of every place it lists under Models", () => {
    const anchors = SEARCH_INDEX.filter((g) => g.tab === "models" && g.anchor).map((g) => g.anchor!);
    expect(anchors.length).toBeGreaterThan(0);
    for (const anchor of anchors) expect(modelsPageOfAnchor(anchor), anchor).not.toBeNull();
  });
});
