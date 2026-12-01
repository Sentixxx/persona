// The "Unread messages below" divider (docs/web/web.md, "Unread divider"): a thin line over the first row of a chat
// that came in after the reader last saw it. The mark is the session's `seen_at` (per user, kept by the hub and synced
// to every device, server/internal/assistant/fleet_seen.go), read as the chat opens, before opening it moves it on.
// The row is picked once, when the first page is in, and kept: what arrives while the chat is open is read as it
// comes, so it never moves the divider. A row counts when the agent's side of it (a reply, its work, a notice, a card
// in the assistant's feed) is newer than the mark; the reader's own message does not make a row unread.
// Inside an exchange the divider goes before its first piece of agent output newer than the mark (unreadNodeIndex,
// drawn by SegmentView), so a reply that came after you left sits under the line and your message above it; an
// exchange whose output has no times keeps it above the whole exchange.
import type { FeedItem } from "../../lib/feed";
import type { ChatLine, Step } from "../../lib/turns";
import type { WorkNode } from "../../lib/work-groups";
import { t } from "../../i18n";

/** A row as the divider sees it: when it last changed, and whether the agent wrote any of it. */
export interface UnreadRow {
  id: string;
  at?: number;
  agent: boolean;
}

const time = (s?: string) => {
  const n = Date.parse(s ?? "");
  return Number.isFinite(n) ? n : undefined;
};
const latest = (ts: (number | undefined)[]) => ts.reduce<number | undefined>((a, b) => (b === undefined ? a : a === undefined ? b : Math.max(a, b)), undefined);

/** When a chat line last changed and whether the agent wrote any of it. */
export function lineUnread(line: ChatLine): { at?: number; agent: boolean } {
  switch (line.kind) {
    case "segment":
      return { at: time(line.seg.end ?? line.seg.start), agent: Boolean(line.seg.answer || line.seg.steps.length) };
    case "notice":
    case "apiError":
      return { at: time(line.item.ts), agent: true };
    case "compact":
      return { at: time(line.item.ts), agent: false };
    case "recaps":
      return { at: latest(line.items.map((i) => time(i.ts))), agent: true };
    case "supervision": {
      const parts = line.lines.map(lineUnread);
      return { at: time(line.until) ?? latest(parts.map((p) => p.at)), agent: !line.completedSilent && parts.some((p) => p.agent) };
    }
  }
}

const stepTime = (s: Step) => time(s.kind === "tool" ? s.use.ts : s.item.ts);

/** When a piece of an exchange's work last changed: a step's own time, a folded group's newest step. */
function nodeTime(n: WorkNode): number | undefined {
  return n.kind === "step" ? stepTime(n.step) : latest(n.children.map(nodeTime));
}

/** Where in an exchange's work nodes (SegmentView: the work, then its last words as the final text node) the divider
 *  goes: before the first node with output newer than `seenAt`, a folded group counting when any step in it is. -1 when
 *  none is, or none has a time: then the divider stays above the exchange. */
export function unreadNodeIndex(nodes: readonly WorkNode[], seenAt: number): number {
  return nodes.findIndex((n) => (nodeTime(n) ?? -Infinity) > seenAt);
}

/** The assistant timeline's rows (lib/feed.ts displayLines, grouped by views/assistant/Handoff.tsx). */
type AssistantRow =
  | { kind: "chat"; id: string; line: ChatLine }
  | { kind: "feed"; id: string; item: FeedItem }
  | { kind: "handoff_run"; id: string; items: FeedItem[] }
  | { kind: "quick" | "day"; id: string };

export function assistantRowUnread(row: AssistantRow): UnreadRow {
  switch (row.kind) {
    case "chat":
      return { id: row.id, ...lineUnread(row.line) };
    case "feed":
      return { id: row.id, at: time(row.item.at), agent: true };
    case "handoff_run":
      return { id: row.id, at: latest(row.items.map((i) => time(i.at))), agent: true };
    default:
      return { id: row.id, agent: false };
  }
}

/** The first row the reader has not seen since `seenAt`, or undefined: none is newer, or nothing before it was seen
 *  (a chat opened for the first time, or one whose every loaded row is new, needs no line to say where reading stops). */
export function firstUnread(rows: readonly UnreadRow[], seenAt: number | undefined): string | undefined {
  if (seenAt === undefined) return undefined;
  let seenBefore = false;
  for (const row of rows) {
    if (row.at === undefined) continue;
    if (row.agent && row.at > seenAt) return seenBefore ? row.id : undefined;
    if (row.at <= seenAt) seenBefore = true;
  }
  return undefined;
}

/** The divider itself: a thin accent rule with its words in the middle. */
export function UnreadDivider() {
  const label = t("chat-chatview.unread_below");
  return (
    <div data-unread-divider="" role="separator" aria-label={label} className="flex items-center gap-3 py-1 text-label font-medium text-accent-ink">
      <span aria-hidden className="h-px flex-1 bg-accent/40" />
      <span>{label}</span>
      <span aria-hidden className="h-px flex-1 bg-accent/40" />
    </div>
  );
}
