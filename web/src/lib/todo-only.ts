// A set of to-dos another page sends the To-dos page to (Overview's "N more overdue", 2026-12-01): its list shows just
// them, under a bar that says so with Show all, until that is pressed or the page is left. Kept here, not in the address,
// so opening one of them from the list keeps the set.
import { useSyncExternalStore } from "react";
import { routeAt, subscribeRoute } from "./router";

export type OnlyTodos = { ids: ReadonlySet<string>; count: number };

let only: OnlyTodos | null = null;
const listeners = new Set<() => void>();
const changed = () => listeners.forEach((l) => l());

/** The To-dos list will show just `ids` (the next time it is drawn). */
export function showOnlyTodos(ids: readonly string[]) {
  only = { ids: new Set(ids), count: ids.length };
  changed();
}

export function clearOnlyTodos() {
  if (!only) return;
  only = null;
  changed();
}

// leaving the To-dos page forgets the set (by the route, not the page's unmount, which StrictMode runs at once in dev)
if (typeof window !== "undefined") {
  subscribeRoute(() => {
    if (only && routeAt(location.pathname + location.search)?.name !== "todos") clearOnlyTodos();
  });
}

const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => { listeners.delete(l); };
};
const read = () => only;

export function useOnlyTodos(): OnlyTodos | null {
  return useSyncExternalStore(subscribe, read, read);
}
