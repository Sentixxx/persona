// Settings › Labs' terminal renderer as this browser keeps it (#9877, docs/web/web.md "Labs"). The Labs page shows it
// through the generic configuration form (lib/labs-terminal.ts turns it into a Document). Both terminal views read it
// when they open.
//
// Scope: this browser only (localStorage). GPU support differs per browser and machine, so the choice never reaches the
// hub, another browser, another device or another user, and it grants nothing: it picks between two renderers the page
// already has.
//
// Storage: WebGL keeps the old "1" value. Standard uses "0", which an older build also renders as Standard. With no
// override the current default applies. Unknown values stay in place until a choice replaces them.

export type TerminalRenderer = "standard" | "webgl";
export const DEFAULT_TERMINAL_RENDERER: TerminalRenderer = "webgl";
export const TERMINAL_RENDERER_KEY = "persona.terminal.webgl";

/** Where the value read came from. "invalid": something this build does not recognize was saved (left in place);
 *  "unreadable": this browser does not let the page read its storage. Both read as the default. */
export type LabSource = "default" | "saved" | "invalid" | "unreadable";

export interface LabState<V> {
  value: V;
  source: LabSource;
  /** What is stored, for telling one saved state from another (null: nothing, or unreadable). */
  raw: string | null;
}

export type LabWrite = { ok: true } | { ok: false; reason: "invalid" | "storage" };

/** The renderer chosen, and where that came from. Read it once where a terminal opens. */
export function readTerminalRenderer(): LabState<TerminalRenderer> {
  let raw: string | null;
  try {
    raw = localStorage.getItem(TERMINAL_RENDERER_KEY);
  } catch {
    return { value: DEFAULT_TERMINAL_RENDERER, source: "unreadable", raw: null };
  }
  if (raw === "1") return { value: "webgl", source: "saved", raw };
  if (raw === "0") return { value: "standard", source: "saved", raw };
  return { value: DEFAULT_TERMINAL_RENDERER, source: raw === null ? "default" : "invalid", raw };
}

const listeners = new Set<() => void>();

/** Keeps a renderer as an explicit choice. A value the source does not offer is refused. */
export function writeTerminalRenderer(value: TerminalRenderer): LabWrite {
  if (value === "webgl") return storeTerminalRenderer("1");
  if (value === "standard") return storeTerminalRenderer("0");
  return { ok: false, reason: "invalid" };
}

export function resetTerminalRenderer(): LabWrite {
  return storeTerminalRenderer(null);
}

function storeTerminalRenderer(raw: "0" | "1" | null): LabWrite {
  try {
    if (raw === null) localStorage.removeItem(TERMINAL_RENDERER_KEY);
    else localStorage.setItem(TERMINAL_RENDERER_KEY, raw);
    if (localStorage.getItem(TERMINAL_RENDERER_KEY) !== raw) return { ok: false, reason: "storage" };
  } catch {
    return { ok: false, reason: "storage" };
  }
  listeners.forEach((l) => l());
  return { ok: true };
}

/** Called when the choice may have changed: a write here, or another tab of this browser. */
export function subscribeTerminalRenderer(l: () => void): () => void {
  listeners.add(l);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === TERMINAL_RENDERER_KEY) l();
  };
  if (typeof window !== "undefined") window.addEventListener("storage", storage);
  return () => {
    listeners.delete(l);
    if (typeof window !== "undefined") window.removeEventListener("storage", storage);
  };
}
