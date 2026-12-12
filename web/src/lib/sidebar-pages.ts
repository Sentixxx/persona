import { editSidebarPrefs, LOCKED, ordered, type PageGroup, type SidebarPrefs } from "./sidebar-layout";

export * from "./sidebar-layout";

export function setPageShown(key: string, on: boolean) {
  if (key === LOCKED) return;
  editSidebarPrefs((prefs) => {
    const shown = prefs.shown.filter((item) => item !== key);
    const hidden = prefs.hidden.filter((item) => item !== key);
    (on ? shown : hidden).push(key);
    return { ...prefs, shown, hidden };
  });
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

export function setPageOrder(keys: readonly string[]) {
  editSidebarPrefs((prefs) => ({ ...prefs, order: keepAbsent(prefs.order, keys) }));
}

export function movePageNextTo(keys: readonly string[], key: string, near: string, after = false) {
  if (key === near || !keys.includes(key) || !keys.includes(near)) return;
  editSidebarPrefs((prefs) => {
    const rest = ordered(keys, prefs.order).filter((item) => item !== key);
    rest.splice(rest.indexOf(near) + (after ? 1 : 0), 0, key);
    return { ...prefs, order: keepAbsent(prefs.order, rest) };
  });
}

export function movePage(keys: readonly string[], key: string, by: -1 | 1) {
  const near = keys[keys.indexOf(key) + by];
  if (near !== undefined) movePageNextTo(keys, key, near, by === 1);
}

export const restoreSidebarPrefs = (prefs: SidebarPrefs) => editSidebarPrefs(() => prefs);

export function resetSidebarPrefs() {
  editSidebarPrefs(() => ({ order: [], shown: [], hidden: [] }));
}

function editGroups(ids: readonly string[], edit: (visible: PageGroup[]) => PageGroup[]) {
  editSidebarPrefs((prefs) => {
    const stored = prefs.groups ?? [];
    const order = stored.map((group) => group.id);
    if (!order.includes("")) order.unshift("");
    const byId = new Map(stored.map((group) => [group.id, group]));
    const visible = edit(ordered(ids, order).map((id) => byId.get(id) ?? { id }));
    for (const group of visible) byId.set(group.id, group);
    const groups = keepAbsent(order, visible.map((group) => group.id)).map((id) => byId.get(id) ?? { id });
    return { ...prefs, groups };
  });
}

export function addPageGroup(ids: readonly string[], title: string): string {
  const id = `u:${Date.now().toString(36)}${Math.floor(Math.random() * 1296).toString(36)}`;
  editGroups(ids, (groups) => [...groups, { id, title: title.trim() }]);
  return id;
}

export function renamePageGroup(ids: readonly string[], id: string, title: string) {
  const name = title.trim();
  editGroups(ids, (groups) => groups.map((group) => {
    if (group.id !== id) return group;
    const { title: _previous, ...rest } = group;
    return name ? { ...rest, title: name } : rest;
  }));
}

export function movePageGroup(ids: readonly string[], id: string, by: -1 | 1) {
  const near = ids[ids.indexOf(id) + by];
  if (!ids.includes(id) || near === undefined) return;
  editGroups(ids, (groups) => {
    const moved = groups.find((group) => group.id === id)!;
    const rest = groups.filter((group) => group.id !== id);
    rest.splice(rest.findIndex((group) => group.id === near) + (by === 1 ? 1 : 0), 0, moved);
    return rest;
  });
}

export function removePageGroup(id: string) {
  if (!id) return;
  editSidebarPrefs((prefs) => {
    const assign = Object.fromEntries(Object.entries(prefs.assign ?? {}).filter(([, group]) => group !== id));
    const groups = (prefs.groups ?? []).filter((group) => group.id !== id);
    const removed = id.startsWith("u:") ? prefs.removed : [...(prefs.removed ?? []).filter((group) => group !== id), id];
    return { ...prefs, groups, assign, removed };
  });
}

export function clearPageGroup(key: string) {
  editSidebarPrefs((prefs) => {
    if (prefs.assign?.[key] === undefined) return prefs;
    const assign = { ...prefs.assign };
    delete assign[key];
    return { ...prefs, assign };
  });
}

export function setPageGroup(key: string, id: string) {
  editSidebarPrefs((prefs) => ({ ...prefs, hidden: prefs.hidden.filter((item) => item !== key), assign: { ...prefs.assign, [key]: id } }));
}
