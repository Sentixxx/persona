/// <reference types="node" />
import { readFileSync } from "node:fs";
import { expect, it } from "vitest";
import { pageTokens } from "../../page-tokens";
import { contrast } from "./extension-theme";
import { ACCENT_PRESETS, accentTokens, PRESET_COLORS } from "./look";

const css = readFileSync(new URL("./markdown-links.css", import.meta.url), "utf8");
const pages = pageTokens(readFileSync(new URL("../styles.css", import.meta.url), "utf8"));

function mix(base: string, tint: string, fraction: number) {
  return "#" + [1, 3, 5].map((offset) => {
    const channel = (hex: string) => parseInt(hex.slice(offset, offset + 2), 16);
    return Math.round(channel(base) * (1 - fraction) + channel(tint) * fraction).toString(16).padStart(2, "0");
  }).join("");
}

for (const scheme of ["light", "dark"] as const) {
  it(`${scheme} linked code stays readable at rest and on hover or focus`, () => {
    expect(css).toContain("color-mix(in srgb, var(--accent-ink) 75%, var(--ink))");
    const page = pages[scheme];
    const accents = [
      page,
      ...ACCENT_PRESETS.map((preset) => {
        const tokens = accentTokens(PRESET_COLORS[preset].accent)[scheme];
        return { accent: tokens["--accent"], "accent-ink": tokens["--accent-ink"] };
      }),
    ];
    for (const percent of [8, 16]) {
      expect(css).toContain(`color-mix(in srgb, var(--accent) ${percent}%, transparent)`);
      for (const palette of accents) {
        const ink = mix(palette["accent-ink"], page.ink, 0.25);
        for (const background of ["page", "canvas", "surface", "inset", "hover", "hover-2", "field"]) {
          const fill = mix(page[background], palette.accent, percent / 100);
          expect(contrast(ink, fill), `${ink} on ${fill} (${background})`).toBeGreaterThanOrEqual(4.5);
        }
      }
    }
  });
}
