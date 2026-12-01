// Settings › Appearance › "Processing & working status": browser-local icon & capsule background choices.
// Defaults ("auto", "plain") write nothing so fresh installs match a clean build.
import { useSyncExternalStore } from "react";

export const TURN_LOADING_ICONS = ["auto", "persona", "arc", "ring", "grid", "pulse"] as const;
export type TurnLoadingIcon = (typeof TURN_LOADING_ICONS)[number];

export const TURN_LOADING_SURFACES = ["plain", "capsule", "glow"] as const;
export type TurnLoadingSurface = (typeof TURN_LOADING_SURFACES)[number];

export const TURN_LOADING_ICON_KEY = "persona.turn-loading-icon";
export const TURN_LOADING_SURFACE_KEY = "persona.turn-loading-surface";

const listeners = new Set<() => void>();
const notify = () => listeners.forEach((l) => l());
const subscribe = (l: () => void) => (listeners.add(l), () => void listeners.delete(l));

function localChoice<T extends string>(key: string, valid: readonly T[], def: T) {
  let mem = def;
  let memFallback = false;
  const get = (): T => {
    try {
      if (typeof localStorage === "undefined") return memFallback ? mem : def;
      const raw = localStorage.getItem(key);
      if (raw !== null && (valid as readonly string[]).includes(raw)) return raw as T;
      return memFallback ? mem : def;
    } catch {
      return mem;
    }
  };
  const set = (v: T) => {
    const next = (valid as readonly string[]).includes(v) ? v : def;
    mem = next;
    try {
      if (typeof localStorage === "undefined") {
        memFallback = true;
      } else {
        if (next === def) localStorage.removeItem(key);
        else localStorage.setItem(key, next);
        memFallback = false;
      }
    } catch {
      // not kept: the next page starts with the default
      memFallback = true;
    }
    notify();
  };
  const sync = () => {
    memFallback = false;
    notify();
  };
  return [get, set, () => useSyncExternalStore(subscribe, get, get), sync] as const;
}

export const [turnLoadingIcon, setTurnLoadingIcon, useTurnLoadingIcon, syncTurnLoadingIcon] = localChoice(TURN_LOADING_ICON_KEY, TURN_LOADING_ICONS, "auto");
export const [turnLoadingSurface, setTurnLoadingSurface, useTurnLoadingSurface, syncTurnLoadingSurface] = localChoice(TURN_LOADING_SURFACE_KEY, TURN_LOADING_SURFACES, "plain");

export const resolveTurnLoadingIcon = (choice: TurnLoadingIcon, mode: "assistant" | "agents"): Exclude<TurnLoadingIcon, "auto"> =>
  choice === "auto" ? (mode === "assistant" ? "persona" : "arc") : choice;

if (typeof window !== "undefined") {
  window.addEventListener("storage", (e) => {
    if (e.key === null || e.key === TURN_LOADING_ICON_KEY) syncTurnLoadingIcon();
    if (e.key === null || e.key === TURN_LOADING_SURFACE_KEY) syncTurnLoadingSurface();
  });
}
