// The conversational background behind a permission card: the assistant's own
// explanation immediately before the call (the "why"), and the owner request
// that opened the turn. The card is often shown detached from the transcript
// (the To decide dock, a needs-you row), so it has to carry a short excerpt and
// a stable message id to land on. Correlation follows the same rules as
// decision-details.ts and approval-wait.ts: the runtime's tool_use id first,
// then the normalized command.
import { commandFromToolInput } from "./approval-wait";
import type { Interaction, Item } from "./types";

export interface PermissionSourceText {
  id: string;
  text: string;
}

export interface PermissionContext {
  /** The assistant message that explains the call, nearest before it. */
  rationale?: PermissionSourceText;
  /** The owner message that requested the work. */
  request?: PermissionSourceText;
  /** The message a jump should land on (the rationale when present). */
  sourceItemId?: string;
}

/** Items scanned backwards from the call: a long turn still keeps the search bounded. */
const WINDOW = 400;

function isVisibleText(item: Item | undefined): item is Item & { text: string } {
  return Boolean(item?.id && item.kind === "text" && item.text?.trim() && !item.withdrawn &&
    !item.injected && !item.wake && !item.codex_heartbeat_quiet && !item.from_session && !item.from);
}

export function stripPermissionProtocol(text: string): string {
  const open = /<persona-[\w-]*(?=[\s/>]|$)/gi;
  let result = "";
  let from = 0;
  for (let match = open.exec(text); match; match = open.exec(text)) {
    result += text.slice(from, match.index);
    const end = text.indexOf(">", open.lastIndex);
    if (end < 0) return result.trim();
    if (text[end - 1] === "/") {
      from = end + 1;
    } else {
      const close = new RegExp(`</${match[0].slice(1)}\\s*>`, "gi");
      close.lastIndex = end + 1;
      const found = close.exec(text);
      if (!found) return result.trim();
      from = close.lastIndex;
    }
    open.lastIndex = from;
  }
  return (result + text.slice(from)).trim();
}

/** Normalize for excerpt display and matching: collapse whitespace, drop markdown emphasis. */
export function permissionExcerpt(text: string, max = 240): string {
  const flat = text.replace(/\*\*|__|`/g, "").replace(/\s+/g, " ").trim();
  return flat.length > max ? `${flat.slice(0, max - 1)}…` : flat;
}

function findCallIndex(ix: Interaction, items: readonly Item[]): number {
  const lo = Math.max(0, items.length - WINDOW);
  const command = ix.tool_use_id ? "" : commandFromToolInput(ix.tool_input ?? {});
  if (!ix.tool_use_id && !command) return -1;
  const cardAt = Date.parse(ix.created_at ?? "");
  for (let i = items.length - 1; i >= lo; i--) {
    const item = items[i]!;
    if (item.kind !== "tool_use" || item.withdrawn || item.injected || item.from_session || item.from) continue;
    if (ix.tool_use_id) {
      if (item.tool_use_id === ix.tool_use_id) return i;
    } else if (!(Date.parse(item.ts ?? "") > cardAt) && commandFromToolInput(item.tool_input ?? {}) === command) return i;
  }
  return -1;
}

/** Extract the motivating messages around a permission card. Returns an empty object when the transcript does not
 *  contain the call or any usable text (older hubs, folded summaries, other machines). */
export function permissionContext(ix: Interaction, items: readonly Item[], visible?: ReadonlySet<string>): PermissionContext {
  if (ix.kind !== "permission" || ix.agent_id || ix.agent_type || items.length === 0) return {};
  const call = findCallIndex(ix, items);
  // A call we cannot pin: fall back to the last assistant explanation before the card's creation time within the
  // window, so id-less/non-command cards still gain context in the common single-turn case.
  let rationaleIndex = -1;
  let requestIndex = -1;
  const scanFrom = call >= 0 ? call - 1 : items.length - 1;
  for (let i = scanFrom; i >= Math.max(0, items.length - WINDOW); i--) {
    const item = items[i]!;
    if (visible && !visible.has(item.id)) {
      if (item.role === "user" && item.kind === "text" && !item.tool_use_id) break;
      continue;
    }
    if (!isVisibleText(item) || !stripPermissionProtocol(item.text)) continue;
    if (rationaleIndex < 0 && item.role === "assistant") rationaleIndex = i;
    if (requestIndex < 0 && item.role === "user" && !item.tool_use_id) {
      requestIndex = i;
      break;
    }
    if (rationaleIndex >= 0 && requestIndex >= 0) break;
  }
  // Without a pinned call, only trust a rationale that predates the card; otherwise the last text may belong to a later turn.
  if (call < 0) {
    const cardAt = Date.parse(ix.created_at ?? "") || 0;
    if (cardAt && Date.parse(items[rationaleIndex]?.ts ?? "") > cardAt) rationaleIndex = -1;
    if (cardAt && Date.parse(items[requestIndex]?.ts ?? "") > cardAt) requestIndex = -1;
  }
  const out: PermissionContext = {};
  if (rationaleIndex >= 0) {
    const item = items[rationaleIndex]!;
    // Bounded excerpt, not the whole message: the card is a short background cue, and the jump opens the full one.
    out.rationale = { id: item.id, text: permissionExcerpt(stripPermissionProtocol(item.text!)) };
    if (call >= 0) out.sourceItemId = item.id;
  }
  if (requestIndex >= 0) {
    const item = items[requestIndex]!;
    out.request = { id: item.id, text: permissionExcerpt(stripPermissionProtocol(item.text!)) };
    if (call >= 0) out.sourceItemId ??= item.id;
  }
  return out;
}
