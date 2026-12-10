import type { BlockRef, Layout, Manifest, TabRef } from "./types";

export const LAYOUT_KEY = "persona.workspace.layout";
export const DEMO_LAYOUT_KEY = "persona.workspace.layout.demo";

export function emptyLayout(): Layout { return { tabs: {}, blocks: {} }; }

/** Visible tabs: manifest default (enabled !== false) overridden by layout. Never returns zero tabs if the manifest has any. */
export function visibleTabs(m: Manifest, l: Layout): TabRef[] {
  const tabs = m.tabs.filter((t) => t.id === m.default_tab || (l.tabs[t.id] ?? t.enabled !== false));
  return tabs.length || !m.tabs.length ? tabs : [m.tabs[0]];
}

/** All blocks of a route in layout order (unknown ids dropped, new manifest blocks appended), with `enabled` resolved. */
export function resolveBlocks(m: Manifest, l: Layout, routeId: string): (BlockRef & { enabled: boolean })[] {
  const base = m.routes[routeId]?.blocks ?? [];
  const byId = new Map(base.map((b) => [b.id, b]));
  const out: (BlockRef & { enabled: boolean })[] = [];
  const seen = new Set<string>();
  for (const s of l.blocks[routeId] ?? []) {
    const b = byId.get(s.id);
    if (b && !seen.has(s.id)) { seen.add(s.id); out.push({ ...b, enabled: s.enabled }); }
  }
  for (const b of base) if (!seen.has(b.id)) out.push({ ...b, enabled: b.enabled !== false });
  return out;
}

export const enabledBlocks = (m: Manifest, l: Layout, r: string) => resolveBlocks(m, l, r).filter((b) => b.enabled);

/** The Hub rejects layouts that disable `default_tab`, so it is never togglable. */
export const isLockedTab = (m: Manifest, id: string) => m.default_tab === id;

/** Drop local overrides the Hub would reject (unknown tab/route/block IDs or disabling default_tab). */
export function normalizeLayout(m: Manifest, l: Layout): Layout {
  const tabIds = new Set(m.tabs.map((t) => t.id));
  const tabs: Record<string, boolean> = {};
  for (const [id, enabled] of Object.entries(l.tabs)) {
    if (!tabIds.has(id)) continue;
    if (id === m.default_tab && !enabled) continue;
    tabs[id] = enabled;
  }
  const blocks: Layout["blocks"] = {};
  for (const [routeId, list] of Object.entries(l.blocks)) {
    const route = m.routes[routeId];
    if (!route) continue;
    const valid = new Set(route.blocks.map((b) => b.id));
    const seen = new Set<string>();
    const kept = list.filter((b) => valid.has(b.id) && !seen.has(b.id) && (seen.add(b.id), true));
    if (kept.length) blocks[routeId] = kept;
  }
  return { tabs, blocks };
}

export function toggleTab(m: Manifest, l: Layout, id: string): Layout {
  if (isLockedTab(m, id)) return l;
  const cur = visibleTabs(m, l).some((t) => t.id === id);
  if (cur && visibleTabs(m, l).length <= 1) return l; // keep at least one tab
  return { ...l, tabs: { ...l.tabs, [id]: !cur } };
}

export function toggleBlock(m: Manifest, l: Layout, routeId: string, id: string): Layout {
  const list = resolveBlocks(m, l, routeId).map((b) => ({ id: b.id, enabled: b.id === id ? !b.enabled : b.enabled }));
  return { ...l, blocks: { ...l.blocks, [routeId]: list } };
}

export function moveBlock(m: Manifest, l: Layout, routeId: string, id: string, dir: -1 | 1): Layout {
  const list = resolveBlocks(m, l, routeId).map((b) => ({ id: b.id, enabled: b.enabled }));
  const i = list.findIndex((b) => b.id === id);
  const j = i + dir;
  if (i < 0 || j < 0 || j >= list.length) return l;
  [list[i], list[j]] = [list[j], list[i]];
  return { ...l, blocks: { ...l.blocks, [routeId]: list } };
}

export function parseLayout(raw: unknown): Layout {
  const l = emptyLayout();
  if (!raw || typeof raw !== "object") return l;
  const r = raw as Record<string, unknown>;
  if (r.tabs && typeof r.tabs === "object") for (const [k, v] of Object.entries(r.tabs)) if (typeof v === "boolean") l.tabs[k] = v;
  if (r.blocks && typeof r.blocks === "object") {
    for (const [k, v] of Object.entries(r.blocks)) {
      if (!Array.isArray(v)) continue;
      l.blocks[k] = v.filter((b): b is { id: string; enabled: boolean } => !!b && typeof b.id === "string").map((b) => ({ id: b.id, enabled: b.enabled !== false }));
    }
  }
  return l;
}
