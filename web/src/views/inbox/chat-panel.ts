// An Inbox chat item's conversation in the side panel (the owner, 2026-12-01): it opens from the right beside the item
// instead of under it, with its own reply box, while the item page keeps the event and the hand-off bar. The item page
// hands the chat over here by its item key and opens the panel; the panel (InboxChatPanel) draws what is handed over.
import { useSyncExternalStore } from "react";
import { closePanel, getPanel, openPanel } from "../../lib/panel";
import type { LarkChatRef } from "./LarkThread";

export interface InboxChat {
  chat: LarkChatRef;
  /** The chat's pinned messages are open (the item's ⋯ › Pin messages). */
  pins: boolean;
  onPins: (open: boolean) => void;
}

const chats = new Map<string, InboxChat>();
const listeners = new Set<() => void>();
const changed = () => listeners.forEach((l) => l());

/** Hands item `key`'s chat to the panel (again when it moves: a timeline entry's message, the pins) and opens it. */
export function showInboxChat(key: string, chat: InboxChat) {
  chats.set(key, chat);
  changed();
  const p = getPanel();
  if (p?.kind !== "inbox-chat" || p.key !== key) openPanel({ kind: "inbox-chat", key }, { push: false });
}

/** Closes item `key`'s chat if the panel shows it (the item closed it, or the page moved on). */
export function hideInboxChat(key: string) {
  const p = getPanel();
  if (p?.kind === "inbox-chat" && p.key === key) closePanel();
  chats.delete(key);
  changed();
}

const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => { listeners.delete(l); };
};

export function useInboxChat(key: string): InboxChat | undefined {
  return useSyncExternalStore(subscribe, () => chats.get(key), () => chats.get(key));
}
