// `import tokens from "./styles.css?page-tokens"` gives the stylesheet's page color tokens without shipping the
// stylesheet: the hex colors of its first `:root {}` and `.dark {}` blocks, plus each light and dark tone's overrides. The look
// code (src/ui/extension-theme.ts pageToken) runs before the first paint, so its chunk is preloaded; inlining the
// whole stylesheet as a string there cost about 7 KiB gzipped, and the same CSS already ships as a .css file.
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import type { Plugin } from "vite";

export interface PageTokens {
  light: Record<string, string>;
  dark: Record<string, string>;
  tones: Record<"light" | "dark", Record<string, Record<string, string>>>;
}

// Only hex values count: a token set from another one (var(--x)) or a non-color is left out, and the first
// declaration of a name in the block wins.
function hexTokens(block: string): Record<string, string> {
  const tokens: Record<string, string> = {};
  for (const [, name, value] of block.matchAll(/--([\w-]+):\s*(#[0-9a-f]+)/gi)) tokens[name] ??= value;
  return tokens;
}

// A tone block: `:root[data-light-theme="x"]:not(.dark) {}` or `:root.dark[data-dark-theme="x"] {}` (src/ui/tone.ts).
// Its --canvas and --page are var(--tone-canvas) / var(--tone-page), so frosted glass can mix them; they count as those.
function toneBlocks(css: string, pattern: RegExp): Record<string, Record<string, string>> {
  return Object.fromEntries([...css.matchAll(pattern)].map(([, tone, block]) => {
    const colors = hexTokens(block);
    for (const [, name, base] of block.matchAll(/--(canvas|page):\s*var\(--([\w-]+)\);/g)) colors[name] = colors[base];
    return [tone, colors];
  }));
}

export function pageTokens(css: string): PageTokens {
  return {
    light: hexTokens(/:root\s*\{([^}]+)\}/.exec(css)?.[1] ?? ""),
    dark: hexTokens(/\.dark\s*\{([^}]+)\}/.exec(css)?.[1] ?? ""),
    tones: {
      light: toneBlocks(css, /:root\[data-light-theme="([\w-]+)"\]:not\(\.dark\)\s*\{([^}]+)\}/g),
      dark: toneBlocks(css, /:root\.dark\[data-dark-theme="([\w-]+)"\]\s*\{([^}]+)\}/g),
    },
  };
}

const PREFIX = "\0page-tokens:";

export const pageTokensPlugin: Plugin = {
  name: "page-tokens",
  enforce: "pre",
  resolveId(source, importer) {
    const [path, query] = source.split("?");
    if (query !== "page-tokens" || !path.endsWith(".css")) return;
    const absolute = path.startsWith(".") && importer ? join(dirname(importer.split("?")[0]), path) : path;
    return `${PREFIX}${absolute}.js`;
  },
  load(id) {
    if (!id.startsWith(PREFIX)) return;
    const path = id.slice(PREFIX.length, -".js".length);
    this.addWatchFile(path);
    return `export default ${JSON.stringify(pageTokens(readFileSync(path, "utf8")))};`;
  },
};
