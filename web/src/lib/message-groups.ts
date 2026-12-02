// Grouping agents' messages in a chat (docs/web/web.md "Message groups"): in a lead's chat or the Assistant's, the
// messages other agents send in (a peer's report, Item.from; a relayed conversation or another source, Item.source)
// each carry a header naming who sent it. Consecutive messages from the same agent within GROUP_WINDOW_MS share the
// first one's header; where one agent's run is followed straight by another's, a subtle separator marks the change.
// The owner's own message ends a run (its bubble already separates), and so does anything that is not an exchange
// (a notice, a compaction, an error, a folded round). Each message stays drawn; only its repeated header is quiet.
import { sourceKey } from "./message-source";
import type { ChatLine, UserMessage } from "./turns";

/** How close in time two messages of one agent must be to share a header. */
export const GROUP_WINDOW_MS = 3 * 60 * 1000;

export interface MessageGroup {
  /** The same agent's previous message is just above: no header of its own. */
  continued: boolean;
  /** Another agent's run ends just above: a separator before this one. */
  separator: boolean;
}

/** Who a message is from: an agent's key, "owner" for the user's own words, undefined for anything else. */
export function messageAuthor(u: UserMessage | undefined): string | undefined {
  if (!u) return undefined;
  if (u.from) return `peer:${u.fromSession || u.from}`;
  if (u.source && u.injected?.kind !== "extension_event") return `source:${sourceKey(u.source)}`;
  if (u.injected) return undefined;
  return "owner";
}

const tsMs = (ts: string | undefined) => (ts ? Date.parse(ts) : NaN);

/** The group marks of the agents' messages among a chat's lines, by message id; messages that start nothing are absent. */
export function messageGroups(lines: readonly ChatLine[]): Map<string, MessageGroup> {
  const out = new Map<string, MessageGroup>();
  // the last agent message of the current stretch (no owner words or other line since)
  let last: { author: string; at: number } | undefined;
  for (const line of lines) {
    if (line.kind !== "segment") { last = undefined; continue; }
    const u = line.seg.user;
    const author = messageAuthor(u);
    if (!u || !author || author === "owner") { last = undefined; continue; }
    const at = tsMs(u.ts);
    const continued = Boolean(last && last.author === author && Number.isFinite(at) && Number.isFinite(last.at) && at - last.at >= 0 && at - last.at <= GROUP_WINDOW_MS);
    const separator = Boolean(last && last.author !== author);
    if (continued || separator) out.set(u.id, { continued, separator });
    last = { author, at };
  }
  return out;
}
