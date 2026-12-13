/// <reference types="node" />
import { readFileSync } from "node:fs";
import { expect, it } from "vitest";
import { pageTokens } from "../../page-tokens";
import { contrast } from "./extension-theme";

const css = readFileSync(new URL("./markdown-links.css", import.meta.url), "utf8");
const pages = pageTokens(readFileSync(new URL("../styles.css", import.meta.url), "utf8"));

for (const scheme of ["light", "dark"] as const) {
  it(`${scheme} linked code stays readable at rest and on hover or focus`, () => {
    expect(css).toContain("color: var(--ink);");
    const page = pages[scheme];
    expect(page.hover).not.toBe(page["hover-2"]);
    for (const fill of ["hover", "hover-2"]) {
      expect(css).toContain(`background-color: var(--${fill});`);
      expect(contrast(page.ink, page[fill])).toBeGreaterThanOrEqual(4.5);
    }
  });
}
