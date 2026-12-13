import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { pageTokens } from "../../page-tokens";
import { contrast, MIN_TEXT_CONTRAST } from "./extension-theme";
import { ACCENT_PRESETS, accentTokens, PRESET_COLORS } from "./look";
import { TONES } from "./tone";

const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
const palette = pageTokens(css);
const PENDING_APART = { light: 1.15, dark: 1.9 };

function mix(base: string, color: string, share: number) {
  const channel = (hex: string, offset: number) => parseInt(hex.slice(offset, offset + 2), 16);
  return "#" + [1, 3, 5].map((offset) =>
    Math.round(channel(base, offset) * (1 - share) + channel(color, offset) * share).toString(16).padStart(2, "0"),
  ).join("");
}

function rule(selector: string) {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const body = new RegExp(`(?:^|\\n)${escaped}\\s*\\{([^}]+)\\}`).exec(css)?.[1];
  expect(body, selector).toBeTruthy();
  return {
    fill: /background(?:-color)?:\s*([^;]+)/.exec(body!)![1].trim(),
    ink: /(?:^|;)\s*color:\s*var\(--([\w-]+)\)/.exec(body!)?.[1],
  };
}

const quoted = (pseudo: string) => `.prose-j :is(blockquote, blockquote *)${pseudo}`;
const TEXT = ["ink", "ink-2", "ink-3", "accent-ink", "attention", "green", "orange", "red", "ai", "source-desktop"];
const contexts = [
  { name: "page", words: TEXT, own: (pseudo: string) => pseudo },
  { name: "reply", words: ["ink"], own: (pseudo: string) => pseudo === "::selection" ? `[data-chat-scroll] ${pseudo}` : pseudo },
  { name: "quote", words: ["ink-2"], own: (pseudo: string) => css.includes(`${quoted(pseudo)} {`) ? quoted(pseudo) : pseudo },
];
const states = [
  { name: "pending", pseudo: "::highlight(persona-comment-draft)", underSelection: true },
  { name: "commented", pseudo: "::highlight(persona-comment)", underSelection: true },
  { name: "flashing", pseudo: "::highlight(persona-comment-flash)", underSelection: false },
];

describe.each(["light", "dark"] as const)("%s comment contrast", (scheme) => {
  it.each(TONES)("keeps selected and highlighted words readable and pending comments distinct in %s", (tone) => {
    const tokens = { ...palette[scheme], ...palette.tones[scheme][tone] };
    const accents: Record<string, string>[] = [tokens, ...ACCENT_PRESETS.map((preset) => {
      const roles = accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme];
      const tint = /^color-mix\(in srgb, (#[0-9a-f]{6}) (\d+)%, var\(--surface\)\)$/i.exec(roles["--accent-tint"]);
      expect(tint, roles["--accent-tint"]).toBeTruthy();
      return { ...tokens, accent: roles["--accent"], "accent-ink": roles["--accent-ink"], "accent-tint": mix(tokens.surface, tint![1], Number(tint![2]) / 100) };
    })];
    for (const colors of accents) {
      const resolve = (value: string, below: string): string => {
        const share = /^color-mix\(in srgb, var\(--([\w-]+)\) (\d+)%, (transparent|var\(--[\w-]+\))\)$/.exec(value);
        if (share) return mix(share[3] === "transparent" ? below : resolve(share[3], below), colors[share[1]], Number(share[2]) / 100);
        const token = /^var\(--([\w-]+)\)$/.exec(value)?.[1];
        expect(token, value).toBeTruthy();
        const selector = scheme === "dark" ? "\\.dark" : ":root";
        const own = new RegExp(`(?:^|\\n)${selector} \\{ --${token}: ([^;]+); \\}`).exec(css)?.[1];
        return own ? resolve(own, below) : colors[token!];
      };
      const paint = (below: { fill: string; ink: string }, layer: ReturnType<typeof rule>) => {
        const fill = resolve(layer.fill, below.fill);
        expect(fill, layer.fill).toMatch(/^#[0-9a-f]{6}$/i);
        return { fill, ink: layer.ink ? colors[layer.ink] : below.ink };
      };
      for (const context of contexts) for (const role of context.words) {
        const words = { fill: context.name === "quote" ? mix(tokens.page, colors.accent, 0.08) : tokens.page, ink: colors[role] };
        const selection = rule(context.own("::selection"));
        const painted = [{ state: "selected", ...paint(words, selection) }];
        for (const state of states) {
          const lit = paint(words, rule(context.own(state.pseudo)));
          painted.push({ state: state.name, ...lit });
          if (state.underSelection) painted.push({ state: `${state.name}, selected`, ...paint(lit, selection) });
        }
        for (const { state, fill, ink } of painted) {
          expect(contrast(ink, fill), `${context.name}: --${role} ${state} (accent ${colors.accent})`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
        }
      }
      const page = { fill: tokens.page, ink: tokens.ink };
      const pending = paint(page, rule("::highlight(persona-comment-draft)")).fill;
      expect(contrast(pending, page.fill), `pending fill against the page (accent ${colors.accent})`).toBeGreaterThanOrEqual(PENDING_APART[scheme]);
      if (scheme === "light") {
        const selected = paint(page, rule("::selection")).fill;
        expect(contrast(selected, page.fill), `page-wide selection against the page (accent ${colors.accent})`).toBeGreaterThanOrEqual(PENDING_APART.light);
      }
    }
  });
});
