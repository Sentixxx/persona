// An Inbox item's knowledge base chat (#15356, docs/assistant/knowledge.md "A chat's Inbox items"): the item's own read
// (GET /inbox/{id}, shared with the page's other reader, item-page.ts) names it as kb_chat, and "Knowledge page" in the
// item's ⋯ opens that chat's page through the shared route table (lib/deep-links.ts). Asked once per item a page shows;
// an item with no chat, or of another assistant than the knowledge pages read, has no such row.
import { useEffect, useState } from "react";
import { pagePath } from "../../lib/deep-links";
import { itemKey, type InboxItem } from "../../lib/inbox";
import { sameManager, shownManager } from "../../lib/manager-choice";
import { readItemPage } from "./item-page";

/** Each item's chat as its read said, by itemKey: its id, or null for none. A read that failed is asked again. */
const chats = new Map<string, string | null>();

/** Tests: forget what the reads said. */
export function resetKBChatsForTests() {
  chats.clear();
}

/** The id of the knowledge base chat item came from, once its read says; null for none (or not said yet). Only items
 *  of a chat or a mail correspondent can have one. */
export function useKBChat(item: InboxItem | undefined): string | null {
  const key = item ? itemKey(item) : "";
  const asks = Boolean(item && (item.lark || item.mail || item.connector));
  const [chat, setChat] = useState(() => chats.get(key) ?? null);
  useEffect(() => {
    if (!item || !asks) return;
    if (chats.has(key)) {
      setChat(chats.get(key) ?? null);
      return;
    }
    let live = true;
    readItemPage(item)
      .then((r) => {
        const id = r?.kb_chat?.id || null;
        chats.set(key, id);
        if (live) setChat(id);
      })
      .catch(() => undefined);
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the item is its key; its other fields change with every list
  }, [key, asks]);
  return asks ? chat : null;
}

/** "Knowledge page" as a row of the item's ⋯ menu: where it goes, or nothing when the item has no chat of the knowledge
 *  pages' assistant. */
export function useKBChatPath(item: InboxItem | undefined): string | null {
  const chat = useKBChat(item);
  return item && chat && sameManager(item.manager, shownManager()) ? pagePath({ page: "knowledge-entry", kind: "chats", id: chat }) : null;
}
