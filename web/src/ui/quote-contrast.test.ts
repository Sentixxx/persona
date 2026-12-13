import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { contrast, MIN_ROLE_CONTRAST, MIN_TEXT_CONTRAST } from "./extension-theme";
import { ACCENT_PRESETS, accentTokens, PRESET_COLORS } from "./look";
import { TONES, toneToken } from "./tone";

const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");

function quoteBackground(page: string, accent: string) {
  const channel = (color: string, offset: number) => parseInt(color.slice(offset, offset + 2), 16);
  return "#" + [1, 3, 5].map((offset) =>
    Math.round(channel(page, offset) * 0.92 + channel(accent, offset) * 0.08).toString(16).padStart(2, "0"),
  ).join("");
}

describe.each(["light", "dark"] as const)("%s quote selection", (scheme) => {
  it.each(TONES)("keeps the selection distinct and readable in %s", (tone) => {
    const selection = /\.prose-j :is\(blockquote, blockquote \*\)::selection\s*\{([^}]+)\}/.exec(css)![1];
    expect(selection).toContain("background-color: var(--accent-ink)");
    expect(selection).toContain("color: var(--page)");
    const page = toneToken(scheme, tone, "page");
    const accents = [
      { "--accent": toneToken(scheme, tone, "accent"), "--accent-ink": toneToken(scheme, tone, "accent-ink") },
      ...ACCENT_PRESETS.map((preset) => accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme]),
    ];
    for (const colors of accents) {
      const quote = quoteBackground(page, colors["--accent"]);
      expect(contrast(colors["--accent-ink"], quote), "selection against the quote").toBeGreaterThanOrEqual(MIN_ROLE_CONTRAST);
      expect(contrast(page, colors["--accent-ink"]), "selected text against the selection").toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
  });
});
