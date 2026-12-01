// The Inbox's single-key shortcuts (the 2026-12 Inbox quick actions; the page's own, apart from the app's Mod shortcuts in
// lib/shortcuts.ts): E Done, T Add to to-dos, B Look into it, R Draft reply, A the hand-off field, J / K the next and
// previous item, ? the list of them. A key counts only where it can't be typing: not in a field or an editable, not
// with ⌘ / Ctrl / Alt, not while a dialog or a menu is open, not while an input method composes.

export type InboxKey = "done" | "todo" | "background" | "draft" | "ask" | "next" | "previous" | "help";

/** The keys, as the list shows them, in its order. */
export const INBOX_KEYS: readonly { key: string; does: InboxKey }[] = [
  { key: "J", does: "next" },
  { key: "K", does: "previous" },
  { key: "E", does: "done" },
  { key: "T", does: "todo" },
  { key: "B", does: "background" },
  { key: "R", does: "draft" },
  { key: "A", does: "ask" },
  { key: "?", does: "help" },
];

const BY_KEY: Record<string, InboxKey> = Object.fromEntries(INBOX_KEYS.map((k) => [k.key.toLowerCase(), k.does]));

/** Field types that take no typing: a key on one of them is still a shortcut. */
const NOT_TYPED = new Set(["checkbox", "radio", "button", "submit", "reset", "range", "file", "image", "color"]);

/** Whether a key on `target` may be typing: a text field, a text area, a select, or anything editable. */
export function typingIn(target: EventTarget | null): boolean {
  if (!target || typeof Element === "undefined" || !(target instanceof Element)) return false;
  if (target instanceof HTMLInputElement) return !NOT_TYPED.has(target.type);
  if (target.closest("textarea, select")) return true;
  const editable = target.closest("[contenteditable]");
  if (editable) return editable.getAttribute("contenteditable") !== "false";
  return Boolean((target as HTMLElement).isContentEditable);
}

/** Whether a dialog, a menu or an alert is open over the page (one closing does not count). */
export function overlayOpen(doc: Document = document): boolean {
  return [...doc.querySelectorAll("[role=dialog],[role=menu],[role=alertdialog]")].some((el) => !el.closest("[data-closing],[inert]"));
}

type KeyLike = Pick<KeyboardEvent, "key" | "metaKey" | "ctrlKey" | "altKey" | "shiftKey" | "repeat" | "isComposing" | "keyCode" | "defaultPrevented" | "target">;

/** The shortcut a key press is, or null. Holding J or K moves on; the others count once per press. */
export function inboxKey(e: KeyLike, doc: Document = document): InboxKey | null {
  if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || e.metaKey || e.ctrlKey || e.altKey) return null;
  const key = e.key.length === 1 ? e.key.toLowerCase() : "";
  const does = BY_KEY[key];
  if (!does) return null;
  // a capital letter is typed with Shift: only ? takes it
  if (e.shiftKey && does !== "help") return null;
  if (e.repeat && does !== "next" && does !== "previous") return null;
  if (typingIn(e.target) || overlayOpen(doc)) return null;
  return does;
}
