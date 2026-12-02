// The muted quote line over a reply that answers a child session's report (docs/web/web.md "Source line on replies",
// lib/reply-source.ts): "<child> · <first line of its report>", which opens the child.
import { useMemo } from "react";
import { openAgent, openTask } from "../../lib/handoff";
import { sessionTitle } from "../../lib/format";
import { replySource, type ReplySource, type SourceTarget } from "../../lib/reply-source";
import { useStore } from "../../lib/store";
import type { Segment } from "../../lib/turns";
import { t } from "../../i18n";
import { Icon } from "../../ui/icons";

/** Whether an exchange's message could be a child's report at all: only then is the store read for its source. */
export function maybeReport(seg: Pick<Segment, "user">): boolean {
  const u = seg.user;
  return Boolean(u && (u.from || u.source?.kind === "conversation" || u.injected?.kind === "task_notice"));
}

function open(target: SourceTarget) {
  if (target.kind === "task") openTask(target.id);
  else openAgent(target.mid, target.sid);
}

export function ReplySourceLine({ seg, mid, sid }: { seg: Pick<Segment, "user" | "steps">; mid: string; sid: string }) {
  // a string, so the line draws again only when what it says changes, not with every session push
  const key = useStore((s) => JSON.stringify(replySource(seg, { mid, sid, todos: s.todos, sessions: s.sessions, title: (row) => sessionTitle(row) })));
  const source = useMemo(() => JSON.parse(key) as ReplySource | null, [key]);
  if (!source) return null;
  const words = source.line ? `${source.name} · ${source.line}` : source.name;
  const body = (
    <>
      <span aria-hidden className="w-[2px] shrink-0 self-stretch rounded-full bg-line-strong" />
      <Icon name="quote" size={12} className="shrink-0" />
      <span className="min-w-0 truncate">
        <span className="font-medium">{source.name}</span>
        {source.line && <span> · {source.line}</span>}
      </span>
    </>
  );
  const row = "flex max-w-full min-w-0 items-center gap-1.5 self-start text-[12px] leading-[1.4] text-ink-3";
  return source.target ? (
    <button type="button" className={`${row} rounded-[6px] text-left hover:text-ink-2 focus-visible:text-ink-2`} data-reply-source onClick={() => open(source.target!)}
      aria-label={t("chat-replysource.open", { name: source.name, line: source.line })} title={words}>
      {body}
    </button>
  ) : (
    <div className={row} data-reply-source title={words} aria-label={t("chat-replysource.replying_to", { name: source.name, line: source.line })} role="note">
      {body}
    </div>
  );
}
