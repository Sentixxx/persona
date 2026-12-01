import { useSyncExternalStore } from "react";
import tokens from "../styles.css?page-tokens";

export const DARK_TONES = ["default", "graphite", "dimmed", "warm"] as const;
export type DarkTone = (typeof DARK_TONES)[number];

const KEY = "persona.darkTheme";
const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

export function darkTone(): DarkTone {
  try {
    const value = localStorage.getItem(KEY);
    return DARK_TONES.find((tone) => tone === value) ?? "default";
  } catch {
    // Storage may be unavailable in a restricted browser context.
  }
  return "default";
}

export function darkToneCanvas(tone: DarkTone): string {
  return tokens.darkTones[tone]?.canvas ?? tokens.dark.canvas;
}

function applyDarkTone() {
  const tone = darkTone();
  const root = document.documentElement;
  if (tone === "default") delete root.dataset.darkTheme;
  else root.dataset.darkTheme = tone;
  const meta = document.querySelector<HTMLMetaElement>('meta[name="theme-color"][data-scheme="dark"]');
  if (meta) meta.content = darkToneCanvas(tone);
  listeners.forEach((listener) => listener());
}

export function setDarkTone(tone: DarkTone) {
  localStorage.setItem(KEY, tone);
  applyDarkTone();
}

if (typeof window !== "undefined") {
  applyDarkTone();
  window.addEventListener("storage", (event) => {
    if (event.key === KEY || event.key === null) applyDarkTone();
  });
}

export const useDarkTone = () => useSyncExternalStore(subscribe, darkTone);
