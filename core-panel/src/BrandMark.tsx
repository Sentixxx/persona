import React from "react";
import claudeMark from "./brands/claude.svg";
import codexMark from "./brands/codex.svg";
import agyMark from "./brands/agy.svg";
import grokMark from "./brands/grok.svg";
import geminiMark from "./brands/gemini.svg";
import kimiMark from "./brands/kimi.svg";
import dshMark from "./brands/dsh.svg";
import opencodeMark from "./brands/opencode.svg";
import piMark from "./brands/pi.svg";
import cursorMark from "./brands/cursor.svg";
import copilotMark from "./brands/copilot.svg";
import traeMark from "./brands/trae.svg";

export type BrandId =
  | "claude"
  | "codex"
  | "agy"
  | "grok"
  | "gemini"
  | "kimi"
  | "deepseek"
  | "opencode"
  | "pi"
  | "cursor"
  | "copilot"
  | "trae";

interface MarkMeta {
  src: string;
  template: boolean;
  fit: number;
  label: string;
  accentBg: string;
  accentFg: string;
}

const MARKS: Record<BrandId, MarkMeta> = {
  claude: {
    src: claudeMark,
    template: false,
    fit: 1,
    label: "Claude",
    accentBg: "color-mix(in srgb, #D97757 12%, transparent)",
    accentFg: "#D97757",
  },
  codex: {
    src: codexMark,
    template: true,
    fit: 1,
    label: "Codex",
    accentBg: "color-mix(in srgb, #10A37F 11%, transparent)",
    accentFg: "var(--ink)",
  },
  agy: {
    src: agyMark,
    template: true,
    fit: 0.96,
    label: "Antigravity",
    accentBg: "color-mix(in srgb, #4F6EF7 12%, transparent)",
    accentFg: "#4F6EF7",
  },
  grok: {
    src: grokMark,
    template: true,
    fit: 0.98,
    label: "Grok",
    accentBg: "color-mix(in srgb, var(--ink) 8%, transparent)",
    accentFg: "var(--ink)",
  },
  gemini: {
    src: geminiMark,
    template: true,
    fit: 0.98,
    label: "Gemini",
    accentBg: "color-mix(in srgb, #4285F4 12%, transparent)",
    accentFg: "#4285F4",
  },
  kimi: {
    src: kimiMark,
    template: true,
    fit: 0.88,
    label: "Kimi",
    accentBg: "color-mix(in srgb, var(--ink) 8%, transparent)",
    accentFg: "var(--ink)",
  },
  deepseek: {
    src: dshMark,
    template: true,
    fit: 1,
    label: "DeepSeek",
    accentBg: "color-mix(in srgb, #4D6BFE 12%, transparent)",
    accentFg: "#4D6BFE",
  },
  opencode: {
    src: opencodeMark,
    template: true,
    fit: 0.86,
    label: "OpenCode",
    accentBg: "color-mix(in srgb, var(--ink) 8%, transparent)",
    accentFg: "var(--ink)",
  },
  pi: {
    src: piMark,
    template: true,
    fit: 0.86,
    label: "Pi",
    accentBg: "color-mix(in srgb, var(--ink) 8%, transparent)",
    accentFg: "var(--ink)",
  },
  cursor: {
    src: cursorMark,
    template: true,
    fit: 0.92,
    label: "Cursor",
    accentBg: "color-mix(in srgb, var(--ink) 8%, transparent)",
    accentFg: "var(--ink)",
  },
  copilot: {
    src: copilotMark,
    template: true,
    fit: 0.96,
    label: "Copilot",
    accentBg: "color-mix(in srgb, var(--ink) 8%, transparent)",
    accentFg: "var(--ink)",
  },
  trae: {
    src: traeMark,
    template: true,
    fit: 0.9,
    label: "TRAE",
    accentBg: "color-mix(in srgb, var(--ink) 8%, transparent)",
    accentFg: "var(--ink)",
  },
};

export function inferBrand(hints: Array<string | undefined | null>): BrandId | null {
  const joined = hints
    .filter(Boolean)
    .map((s) => String(s).toLowerCase())
    .join(" ");
  if (!joined) return null;
  if (/\bgrok\b|xai|x-ai/.test(joined)) return "grok";
  if (/\bagy\b|antigravity/.test(joined)) return "agy";
  if (/\bclaude\b|anthropic|sonnet|opus|haiku/.test(joined)) return "claude";
  if (/\bcodex\b|\bgpt[-_ ]|\bo[134][-_\b]|openai/.test(joined)) return "codex";
  if (/\bgemini\b/.test(joined)) return "gemini";
  if (/\bkimi\b|moonshot/.test(joined)) return "kimi";
  if (/deepseek|\bdsh\b/.test(joined)) return "deepseek";
  if (/opencode/.test(joined)) return "opencode";
  if (/cursor/.test(joined)) return "cursor";
  if (/copilot/.test(joined)) return "copilot";
  if (/trae/.test(joined)) return "trae";
  if (/\bpi\b/.test(joined)) return "pi";
  return null;
}

export function BrandMark({
  brand,
  size = 16,
  tile = false,
  tileSize,
}: {
  brand: BrandId | null;
  size?: number;
  tile?: boolean;
  tileSize?: number;
}) {
  const meta = brand ? MARKS[brand] : null;

  const glyph = meta ? (
    meta.template ? (
      <span
        aria-hidden
        style={{
          display: "block",
          width: Math.round(size * meta.fit),
          height: Math.round(size * meta.fit),
          backgroundColor: tile ? meta.accentFg : "currentColor",
          mask: `url("${meta.src}") center / contain no-repeat`,
          WebkitMask: `url("${meta.src}") center / contain no-repeat`,
          flexShrink: 0,
        }}
      />
    ) : (
      <img
        src={meta.src}
        alt={meta.label}
        width={Math.round(size * meta.fit)}
        height={Math.round(size * meta.fit)}
        style={{
          display: "block",
          width: Math.round(size * meta.fit),
          height: Math.round(size * meta.fit),
          flexShrink: 0,
        }}
      />
    )
  ) : (
    <span
      aria-hidden
      style={{
        display: "grid",
        placeItems: "center",
        width: size,
        height: size,
        fontSize: Math.max(9, Math.round(size * 0.62)),
        fontWeight: 650,
        color: "var(--ink-2)",
      }}
    >
      ✦
    </span>
  );

  if (!tile) {
    return (
      <span
        style={{
          display: "inline-flex",
          alignItems: "center",
          justifyContent: "center",
          width: size,
          height: size,
          flexShrink: 0,
        }}
      >
        {glyph}
      </span>
    );
  }

  const box = tileSize ?? Math.round(size * 1.75);
  return (
    <span
      className="brand-tile"
      style={{
        width: box,
        height: box,
        borderRadius: Math.max(7, Math.round(box * 0.27)),
        background: meta ? meta.accentBg : "var(--field)",
      }}
    >
      {glyph}
    </span>
  );
}
