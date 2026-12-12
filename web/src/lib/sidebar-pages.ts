// The sidebar's pages as the user arranged them (Settings › General › Sidebar pages, docs/web/web.md "The sidebar's pages"): their order, which
// stay in the list and which wait under More, and the groups they are in (#9071). Kept on the hub for every device of
// the user where it has the route (lib/start-page.ts reads it at the hello and is told each change here), and in this
// browser as its copy (and alone on a hub without it).
//
// Groups: the built-in Pages group ("") and the ones extensions' nav_pages name (`group` of the place), and the user's
// own ("u:<id>"). A page goes in the group the user moved it to, else its extension's, else Pages. A group the user
// removes gives its pages back to where they would be without it; nothing is ever lost.
//
// Single source of truth for visibility across the desktop sidebar, collapsed rail, phone drawer, and Settings ›
// General › Sidebar pages. Core keeps every built-in page in the list by default (its own pages, such as execution
// pools and topology, included) and Settings always in it (it is where all this is changed); an extension's page stays
// in the list while fewer than EXTENSION_CAP extension pages are in it, and waits under More after that, so installing
// a tenth extension does not make the list longer. More appears only while it holds pages.
import { useSyncExternalStore } from "react";

const KEY = "sidebar.pages";

/** Everyday built-in pages that stay in the sidebar list by default (unless moved to a group or put under More). */
export const TOP_PAGES: ReadonlySet<string> = new Set(["home", "inbox", "todos"]);

/** The page that is never put away. */
export const LOCKED = "settings";

/** How many extension pages the list takes before the next ones wait under More (the user's own choices aside). */
export const EXTENSION_CAP = 3;

/** A group in the user's order: its id ("" Pages, "u:<id>" the user's own, else an extension's) and the title the user
 *  gave it (none: its own). */
export type PageGroup = { id: string; title?: string };

/** What the user chose: an order (keys, the first ones first) and, per key, shown in the list or put under More; the
 *  groups in their order, the group a page was moved to, and the extensions' groups removed. */
export type SidebarPrefs = { order: string[]; shown: string[]; hidden: string[]; more?: boolean; groups?: PageGroup[]; assign?: Record<string, string>; removed?: string[] };

const NONE: SidebarPrefs = { order: [], shown: [], hidden: [] };

const isExtensionPage = (k: string) => k.startsWith("p:");

const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === "string" && x !== "") : []);

/** Older Harmony clients saved their native space keys in the shared arrangement. */
function pageKey(key: string): string {
  if (key === "knowledge") return "kb";
  if (key === "schedules") return "routines";
  return key;
}

const pageKeys = (v: unknown): string[] => [...new Set(strings(v).map(pageKey))];

/** Choices as stored or as the hub sends them. Preserve fields this client does not edit for the next full pages write. */
export function readPrefs(v: unknown): SidebarPrefs {
  if (!v || typeof v !== "object" || Array.isArray(v)) return NONE;
  const { order, shown, hidden, more, groups, assign, removed, ...other } = v as Record<string, unknown>;
  const p: SidebarPrefs = { ...other, order: pageKeys(order), shown: pageKeys(shown), hidden: pageKeys(hidden) };
  const groupList = (Array.isArray(groups) ? groups : [])
    .filter((g): g is PageGroup => typeof g?.id === "string")
    .map(({ title, ...group }) => (title ? { ...group, title: String(title) } : group));
  const assignments = new Map<string, string>();
  for (const [key, group] of Object.entries(assign && typeof assign === "object" ? assign : {})) {
    if (typeof group !== "string") continue;
    const canonical = pageKey(key);
    if (key === canonical || !assignments.has(canonical)) assignments.set(canonical, group);
  }
  const removedIds = strings(removed);
  if (typeof more === "boolean") p.more = more;
  if (groupList.length) p.groups = groupList;
  if (assignments.size) p.assign = Object.fromEntries(assignments);
  if (removedIds.length) p.removed = removedIds;
  return p;
}

/** The stored choices (an unreadable or broken value is none). */
export function parsePrefs(raw: string | null): SidebarPrefs {
  try {
    return raw ? readPrefs(JSON.parse(raw)) : NONE;
  } catch {
    return NONE;
  }
}

/** Whether `p` holds any choice at all. */
export function chosen({ order, shown, hidden, groups, assign, removed, ...other }: SidebarPrefs): boolean {
  return Boolean(order.length || shown.length || hidden.length || groups?.length || removed?.length || Object.keys(assign ?? {}).length || Object.keys(other).length);
}

/** `keys` in the user's order: the ordered ones as ordered; one the order does not know (a page added since, a new
 *  extension) right before the page that comes after it by default, so a new extension's page lands before Settings as it
 *  would have anyway, and Settings stays last. */
export function ordered(keys: readonly string[], order: readonly string[]): string[] {
  const present = new Set(keys);
  const out = order.filter((k, i) => present.has(k) && order.indexOf(k) === i);
  const known = new Set(out);
  keys.forEach((k, i) => {
    if (known.has(k)) return;
    const next = keys.slice(i + 1).find((p) => known.has(p));
    out.splice(next === undefined ? out.length : out.indexOf(next), 0, k);
  });
  return out;
}

/** A page entry (or bare key) accepted by `inList`. */
export type SidebarPageLike = string | { k: string; group?: { id: string; title: string } };

/** Whether each page is in the sidebar list rather than waiting under More: Settings always is; an explicit hide wins
 *  over everything else, then an explicit show, a valid group assignment, every built-in page, and extension pages
 *  while fewer than `EXTENSION_CAP` of them are in the list (counted in the order shown). */
export function inList(pages: readonly SidebarPageLike[], prefs: SidebarPrefs): Set<string> {
  const items = pages.map((p) => (typeof p === "string" ? { k: p } : p));
  const ids = new Set(pageGroups(items, prefs).map((g) => g.id));
  const shown = new Set(prefs.shown);
  const hidden = new Set(prefs.hidden);
  const placed = (k: string) => {
    const moved = prefs.assign?.[k];
    return moved !== undefined && ids.has(moved);
  };
  let extensions = items.filter((p) => isExtensionPage(p.k) && !hidden.has(p.k) && (shown.has(p.k) || placed(p.k))).length;
  const out = new Set<string>();
  for (const p of items) {
    const { k } = p;
    if (k === LOCKED) {
      out.add(k);
      continue;
    }
    if (hidden.has(k)) continue;
    if (shown.has(k) || placed(k) || TOP_PAGES.has(k) || !isExtensionPage(k)) {
      out.add(k);
    } else if (isExtensionPage(k) && extensions < EXTENSION_CAP) {
      out.add(k);
      extensions++;
    }
  }
  return out;
}

/** The pages split as the sidebar draws them: the list, then what waits under More, both in the user's order. */
export function arrangePages<T extends { k: string; group?: { id: string; title: string } }>(pages: readonly T[], prefs: SidebarPrefs): { shown: T[]; more: T[] } {
  const byKey = new Map(pages.map((p) => [p.k, p]));
  const all = ordered(pages.map((p) => p.k), prefs.order).map((k) => byKey.get(k)!);
  const listed = inList(all, prefs);
  return { shown: all.filter((p) => listed.has(p.k)), more: all.filter((p) => !listed.has(p.k)) };
}

/** One group of the sidebar's pages as drawn: its id, its title (none: Pages, which the app names) and its pages. */
export type PageSection<T> = { id: string; title?: string; pages: T[] };

/** The groups in the user's order, with their titles: Pages first unless moved, the user's own, then the extensions'
 *  (`pages`' `group`, first named first) not removed. */
export function pageGroups(pages: readonly { group?: { id: string; title: string } }[], prefs: SidebarPrefs): { id: string; title?: string }[] {
  const named = new Map<string, string>();
  for (const p of pages) if (p.group && !prefs.removed?.includes(p.group.id) && !named.has(p.group.id)) named.set(p.group.id, p.group.title);
  const out: { id: string; title?: string }[] = [];
  const add = (id: string, title?: string) => out.some((g) => g.id === id) || out.push({ id, ...(title ? { title } : {}) });
  if (!prefs.groups?.some((g) => g.id === "")) add("");
  for (const g of prefs.groups ?? []) if (g.id === "" || g.id.startsWith("u:") || named.has(g.id)) add(g.id, g.title?.trim() || named.get(g.id));
  for (const [id, title] of named) add(id, title);
  return out;
}

/** The pages split into their groups, in order, and what waits under More (drawn at the end of Pages). */
export function arrangeSections<T extends { k: string; group?: { id: string; title: string } }>(pages: readonly T[], prefs: SidebarPrefs): { sections: PageSection<T>[]; more: T[] } {
  const { shown, more } = arrangePages(pages, prefs);
  const groups = pageGroups(pages, prefs);
  const ids = new Set(groups.map((g) => g.id));
  const groupOf = (p: T) => {
    const moved = prefs.assign?.[p.k];
    return p.k === LOCKED ? "" : moved !== undefined && ids.has(moved) ? moved : p.group && ids.has(p.group.id) ? p.group.id : "";
  };
  return { sections: groups.map((g) => ({ ...g, pages: shown.filter((p) => groupOf(p) === g.id) })), more };
}

// ── the stored choices ───────────────────────────────────

const listeners = new Set<() => void>();
let cached: { raw: string | null; prefs: SidebarPrefs } = { raw: null, prefs: NONE };
let volatile: { raw: string | null; prefs: SidebarPrefs } | null = null;

export function getSidebarPrefs(): SidebarPrefs {
  if (volatile) return volatile.prefs;
  let raw: string | null = null;
  try {
    raw = localStorage.getItem(KEY);
  } catch {
    // storage blocked: the defaults
  }
  if (raw !== cached.raw) cached = { raw, prefs: parsePrefs(raw) };
  return cached.prefs;
}

// The hub's copy is told each change made here (lib/start-page.ts), not the ones it sent (adoptSidebarPrefs).
let told: ((p: SidebarPrefs) => void) | null = null;
export const onSidebarPrefsSaved = (f: (p: SidebarPrefs) => void) => void (told = f);

/** Takes the hub's choices as this browser's. */
export function adoptSidebarPrefs(v: unknown) {
  keep(readPrefs(v));
}

function save(p: SidebarPrefs) {
  keep(p);
  told?.(p);
}

function keep(p: SidebarPrefs) {
  const raw = chosen(p) ? JSON.stringify(p) : null;
  try {
    if (raw !== null) localStorage.setItem(KEY, raw);
    else localStorage.removeItem(KEY);
    volatile = null;
  } catch {
    volatile = { raw, prefs: p }; // storage blocked: the change lasts until the page reloads at most
  }
  cached = { raw, prefs: p };
  listeners.forEach((l) => l());
}

/** Puts page `k` in the list (`on`) or under More; the choice sticks over the default. Settings cannot be put away. */
export function setPageShown(k: string, on: boolean) {
  if (k === LOCKED) return;
  const p = getSidebarPrefs();
  save({ ...p, shown: on ? [...p.shown.filter((x) => x !== k), k] : p.shown.filter((x) => x !== k), hidden: on ? p.hidden.filter((x) => x !== k) : [...p.hidden.filter((x) => x !== k), k] });
}

/** A page the user has just turned on in Settings (Messages, Starred, the workflow board, a feature module's page)
 *  goes in the list on top, where they see it, unless they already put it somewhere (under More or in a group):
 *  their own placement wins (the owner, 2026-12-01). */
export function showTurnedOnPage(k: string) {
  const p = getSidebarPrefs();
  if (p.shown.includes(k) || p.hidden.includes(k) || p.assign?.[k] !== undefined) return;
  setPageShown(k, true);
}

function keepAbsent(order: readonly string[], next: readonly string[]): string[] {
  const visible = [...new Set(next)];
  const present = new Set(visible);
  const result: string[] = [];
  let index = 0;
  let spare = 256 - visible.length;
  for (const key of new Set(order)) {
    if (present.has(key)) result.push(visible[index++]);
    else if (spare-- > 0) result.push(key);
  }
  return result.concat(visible.slice(index));
}

/** The whole order, as the settings list now has it. */
export function setPageOrder(keys: readonly string[]) {
  const prefs = getSidebarPrefs();
  save({ ...prefs, order: keepAbsent(prefs.order, keys) });
}

/** Moves `k` one place up (-1) or down (+1) among `keys` (the order shown). */
export function movePage(keys: readonly string[], k: string, by: -1 | 1) {
  const i = keys.indexOf(k);
  const j = i + by;
  if (i < 0 || j < 0 || j >= keys.length) return;
  const next = [...keys];
  [next[i], next[j]] = [next[j], next[i]];
  setPageOrder(next);
}

/** Puts back choices as they were (a removed group's Undo). */
export const restoreSidebarPrefs = (p: SidebarPrefs) => save(p);

/** Back to the defaults: order, list, More and groups as if nothing had been chosen. */
export function resetSidebarPrefs() {
  save(NONE);
}

// ── groups (#9071) ───────────────────────────────────────
// `ids` is the groups' order as drawn (pageGroups): the first change to it writes the whole order down.

const listed = (ids: readonly string[], p: SidebarPrefs): PageGroup[] => ids.map((id) => p.groups?.find((g) => g.id === id) ?? { id });

/** Fill the saved slots of the visible groups. Groups from other assistants keep their slots and metadata. */
function savePageGroups(p: SidebarPrefs, visible: PageGroup[]) {
  const stored = p.groups ?? [];
  const order = stored.map((g) => g.id);
  if (!order.includes("")) order.unshift(""); // Pages is first until explicitly moved.
  const byId = new Map([...stored, ...visible].map((g) => [g.id, g]));
  const groups = keepAbsent(order, visible.map((g) => g.id)).map((id) => byId.get(id) ?? { id });
  save({ ...p, groups });
}

/** Makes a group of the user's own at the end, named `title`; its id. */
export function addPageGroup(ids: readonly string[], title: string): string {
  const p = getSidebarPrefs();
  const id = `u:${Date.now().toString(36)}${Math.floor(Math.random() * 1296).toString(36)}`;
  savePageGroups(p, [...listed(ids, p), { id, title: title.trim() }]);
  return id;
}

/** Names group `id` `title` (a blank one gives an extension's group its own name back). */
export function renamePageGroup(ids: readonly string[], id: string, title: string) {
  const p = getSidebarPrefs();
  const name = title.trim();
  const groups = listed(ids, p).map((g) => {
    if (g.id !== id) return g;
    const { title: _previous, ...group } = g;
    return name ? { ...group, title: name } : group;
  });
  savePageGroups(p, groups);
}

/** Moves group `id` one place up (-1) or down (+1). */
export function movePageGroup(ids: readonly string[], id: string, by: -1 | 1) {
  const p = getSidebarPrefs();
  const groups = listed(ids, p);
  const i = groups.findIndex((g) => g.id === id);
  const j = i + by;
  if (i < 0 || j < 0 || j >= groups.length) return;
  [groups[i], groups[j]] = [groups[j], groups[i]];
  savePageGroups(p, groups);
}

/** Removes group `id`: its pages go back to where they would be without it (their extension's group, else Pages). An
 *  extension's group stays away until Reset. Pages cannot be removed. */
export function removePageGroup(id: string) {
  if (!id) return;
  const p = getSidebarPrefs();
  const assign = Object.fromEntries(Object.entries(p.assign ?? {}).filter(([, g]) => g !== id));
  save({ ...p, groups: (p.groups ?? []).filter((g) => g.id !== id), assign, removed: id.startsWith("u:") ? p.removed : [...(p.removed ?? []).filter((g) => g !== id), id] });
}

/** Takes page `k` out of the group it was moved to, back where the default puts it. */
export function clearPageGroup(k: string) {
  const p = getSidebarPrefs();
  if (p.assign?.[k] === undefined) return;
  const assign = { ...p.assign };
  delete assign[k];
  save({ ...p, assign });
}

/** Moves page `k` into group `id` ("" Pages) and clears any explicit hide so the moved page appears there. */
export function setPageGroup(k: string, id: string) {
  const p = getSidebarPrefs();
  save({ ...p, hidden: p.hidden.filter((x) => x !== k), assign: { ...p.assign, [k]: id } });
}

if (typeof window !== "undefined") {
  // another tab changed it
  window.addEventListener("storage", (e) => {
    if (e.key === KEY || e.key === null) {
      volatile = null;
      listeners.forEach((l) => l());
    }
  });
}

const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

export function useSidebarPrefs(): SidebarPrefs {
  return useSyncExternalStore(subscribe, getSidebarPrefs, () => cached.prefs);
}
