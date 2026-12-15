import { describe, expect, it } from "vitest";
import {
  PERSONA_PAGES,
  PERSONA_VIEW_PARAM,
  personaPageOfAnchor,
  requestedPersonaPage,
  shownPersonaPage,
} from "./persona-pages";
import { SEARCH_INDEX } from "./search";

const at = (href: string) => {
  const u = new URL(href, "http://hub.example.com");
  return requestedPersonaPage(u.search, u.hash);
};

describe("persona-pages URL and anchor routing", () => {
  it("returns null on plain tab so the default first page is shown", () => {
    expect(at("/settings?tab=persona")).toBeNull();
    expect(shownPersonaPage(null)).toBe("memory");
    expect(shownPersonaPage(undefined)).toBe("memory");
  });

  it("opens each named page via view param", () => {
    for (const page of PERSONA_PAGES) {
      expect(at(`/settings?tab=persona&${PERSONA_VIEW_PARAM}=${page}`)).toBe(page);
      expect(shownPersonaPage(page)).toBe(page);
    }
  });

  it("ignores unknown view values", () => {
    expect(at(`/settings?tab=persona&${PERSONA_VIEW_PARAM}=unknown`)).toBeNull();
  });

  it("resolves anchors to their owning domain page", () => {
    expect(at("/settings?tab=persona#knows")).toBe("memory");
    expect(at("/settings?tab=persona#skills")).toBe("memory");
    expect(at("/settings?tab=persona#memory-dreaming")).toBe("memory");
    expect(at("/settings?tab=persona#triage-auto-continue")).toBe("supervision");
    expect(at("/settings?tab=persona#follow-up-behavior")).toBe("supervision");
    expect(at("/settings?tab=persona#default-permissions")).toBe("security");
    expect(at("/settings?tab=persona#standing-authorizations")).toBe("security");
    expect(at("/settings?tab=persona#runs-on-cwd")).toBe("runtime");
    expect(at("/settings?tab=persona#repositories")).toBe("runtime");
    expect(at("/settings?tab=persona#repository-mirror-defaults")).toBe("runtime");
    expect(at("/settings?tab=persona#claude-interactive")).toBe("runtime");
  });

  it("lets a fragment anchor win over a view parameter", () => {
    expect(at(`/settings?tab=persona&${PERSONA_VIEW_PARAM}=memory#default-permissions`)).toBe("security");
  });

  it("knows the page of every Settings search entry under persona", () => {
    const personaEntries = SEARCH_INDEX.filter((g) => g.tab === "persona");
    expect(personaEntries.length).toBeGreaterThan(10);
    const unmapped = personaEntries.filter((g) => !personaPageOfAnchor(g.anchor)).map((g) => g.anchor);
    expect(unmapped).toEqual([]);
  });
});
