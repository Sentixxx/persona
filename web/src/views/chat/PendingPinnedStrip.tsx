// "Pending (N) · Pinned (M)" over the composer (docs/web/web.md "Pending and pinned strip", lib/pending-strip.ts): the
// newest waiting card's one line, and, opened, a list that jumps to each card in the dock (a suggestion's options are
// right there too, InlineChoices) and opens each pinned agent. It never answers a card any other way than the dock does.
import { useId, useState } from "react";
import { sessionTitle } from "../../lib/format";
import { openAgent } from "../../lib/handoff";
import { pendingStrip } from "../../lib/pending-strip";
import { isSuggestionCard } from "../../lib/suggestion-cards";
import type { Interaction, Session } from "../../lib/types";
import { plainMarkdown } from "../../lib/plain-markdown";
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { cardLine, STRIP_LIST_MAX } from "./dock";
import { InlineChoices } from "./InlineChoices";

const oneLine = (ix: Interaction) => plainMarkdown(cardLine(ix)).replace(/\s+/g, " ").trim();

export function PendingPinnedStrip({ pending, pinned, narrow, keyboard, onJump }: {
  pending: readonly Interaction[];
  pinned: readonly Session[];
  narrow: boolean;
  keyboard: boolean;
  /** Brings a card to the front of the dock and into view. */
  onJump: (ix: Interaction) => void;
}) {
  const [open, setOpen] = useState(false);
  const listId = useId();
  const strip = pendingStrip({ pending, pinned, narrow, keyboard });
  if (!strip) return null;
  const counts = [
    strip.pending ? t("chat-pendingstrip.pending", { count: strip.pending }) : "",
    strip.pinned ? t("chat-pendingstrip.pinned", { count: strip.pinned }) : "",
  ].filter(Boolean).join(" · ");
  const latest = strip.latest ? oneLine(strip.latest) : "";
  return (
    <div data-pending-strip className="flex shrink-0 flex-col overflow-clip rounded-card bg-inset shadow-hairline">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={listId}
        onClick={() => setOpen((o) => !o)}
        className="flex min-h-9 min-w-0 items-center gap-2 px-3 py-1.5 text-left text-[12.5px] text-ink-2 hover:bg-hover"
      >
        <span className="shrink-0 font-medium text-ink">{counts}</span>
        {latest && <span className="min-w-0 flex-1 truncate">{latest}</span>}
        {!latest && <span className="flex-1" />}
        <Icon name={open ? "up" : "chevron"} size={12} className="shrink-0 text-ink-3" />
      </button>
      {open && (
        <div id={listId} className="flex flex-col gap-0.5 overflow-y-auto overscroll-contain border-t border-line px-1.5 py-1.5" style={{ maxHeight: STRIP_LIST_MAX }}>
          {strip.pending > 0 && <span className="px-1.5 pt-0.5 text-[11px] font-medium tracking-wide text-ink-3 uppercase">{t("chat-pendingstrip.pending_heading")}</span>}
          {pending.map((ix) => (
            <div key={ix.id} className="flex min-w-0 flex-col gap-1 rounded-[8px] px-1.5 py-1">
              <button type="button" className="flex min-w-0 items-center gap-1.5 rounded-[6px] text-left text-[12.5px] text-ink hover:text-accent-ink"
                onClick={() => onJump(ix)} aria-label={t("chat-pendingstrip.jump", { line: oneLine(ix) })}>
                <Icon name="chevronRight" size={11} className="shrink-0 text-ink-3" />
                <span className="min-w-0 truncate">{oneLine(ix)}</span>
              </button>
              {isSuggestionCard(ix) && <div className="pl-4"><InlineChoices mid={ix.machine_id} sid={ix.session_id} cardId={ix.id} showQuestion={false} /></div>}
            </div>
          ))}
          {strip.pinned > 0 && <span className={cx("px-1.5 text-[11px] font-medium tracking-wide text-ink-3 uppercase", strip.pending > 0 && "pt-1.5")}>{t("chat-pendingstrip.pinned_heading")}</span>}
          {pinned.map((s) => (
            <button key={`${s.machine_id}/${s.session_id}`} type="button" onClick={() => openAgent(s.machine_id, s.session_id)}
              className="flex min-w-0 items-center gap-1.5 rounded-[6px] px-1.5 py-1 text-left text-[12.5px] text-ink hover:bg-hover"
              aria-label={t("chat-pendingstrip.open_pin", { name: sessionTitle(s) })}>
              <Icon name="pin" size={12} className="shrink-0 text-ink-3" />
              <span className="min-w-0 truncate">{sessionTitle(s)}</span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
