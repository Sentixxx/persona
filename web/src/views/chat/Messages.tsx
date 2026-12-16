// Messages that are not plain bubbles (iOS MergedUserBubble / PeerMessage / LoopTickRow): a finished exchange's several
// messages in one bubble, a message another Claude session sent, and a /loop waking the agent again.
import { openTask } from "../../lib/handoff";
import { useState } from "react";
import { clock } from "../../lib/format";
import { splitQuotes } from "../../lib/drafts";
import { taskOfInjected } from "../../lib/injected";
import { fullItem } from "../../lib/api";
import { getSession, useStore } from "../../lib/store";
import { withoutCutMark } from "../../lib/tool-detail";
import type { Injected, Item } from "../../lib/types";
import { parseUserText, type UserMessage } from "../../lib/turns";
import { cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { AttachedPhotos, LazyFileCards } from "./LazyFileCards";
import { MessageActions } from "./MessageActions";
import { QuoteStack } from "./Quote";
import { Markdown } from "../../ui/Markdown";
import { PathText } from "../../ui/PathLinks";
import { Thumb } from "./Steps";
import { FoldedReport, isHandbackText } from "./FoldedReport";
import { t } from "../../i18n";
import { useFullText } from "./FullText";
import { GroupSeparator, useMessageGroup } from "./message-group-context";

export function MergedBubble({ msg, mid, sid }: { msg: UserMessage; mid: string; sid: string }) {
  const parts = msg.parts ?? [msg.text];
  const rawTexts = msg.rawInput?.filter((item) => item.kind === "text") ?? [];
  const canMapParts = rawTexts.length === parts.length;
  const fallbackCut = canMapParts ? undefined : rawTexts.find((item) => item.full_size);
  const fallbackFull = useFullText(fallbackCut, mid, sid);
  const loadFull = rawTexts.some((item) => item.full_size) && mid && sid ? async () => (
    await Promise.all(rawTexts.map(async (it) => parseUserText(it.full_size ? (await fullItem(mid, sid, it.id)).text ?? "" : it.text ?? "").text))
  ).filter(Boolean).join("\n\n") : undefined;
  return (
    <div className="flex flex-col items-end gap-1.5 pl-[12%]" data-items={msg.id} data-source-fingerprint={msg.rawInput?.[0]?.source_fingerprint}>
      {msg.images.length > 0 && (
        <div className="flex flex-wrap justify-end gap-1.5">
          {msg.images.map((im) => (
            <Thumb key={im.id} item={im} mid={mid} sid={sid} size={96} />
          ))}
        </div>
      )}
      {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
      {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
      <MessageActions text={parts.join("\n\n")} loadFull={loadFull} isUser ts={msg.ts} side starSource={{ mid, sid, item: msg.id, fingerprint: msg.rawInput?.[0]?.source_fingerprint, userInputs: msg.rawInput, merged: true }} className="max-w-full">
        <div className="flex max-w-full flex-col gap-2 rounded-[14px] bg-user-bubble px-3.5 py-2 text-[length:var(--chat-secondary)] leading-[1.55] text-ink" title={clock(msg.ts)} aria-label={t("chat-messages.message_count", { count: parts.length })}>
          {parts.map((part, i) => (
            <div key={i} className="flex flex-col gap-2">
              {i > 0 && <span aria-hidden className="mx-auto h-[2px] w-6 rounded-full bg-ink/20" />}
              <MergedPart text={part} item={canMapParts ? rawTexts[i] : undefined} mid={mid} sid={sid} />
            </div>
          ))}
        </div>
      </MessageActions>
      {fallbackFull.more}
    </div>
  );
}

/** One of the merged messages; one sent with "Quote" starts with its quote card (Quote.tsx). */
function MergedPart({ text, item, mid, sid }: { text: string; item?: Item; mid: string; sid: string }) {
  const full = useFullText(item, mid, sid);
  const resolved = full.loaded && full.text ? parseUserText(full.text).text : full.more ? withoutCutMark(text) : text;
  const split = splitQuotes(resolved);
  const words = split ? split.rest : resolved;
  return (
    <>
      {split && <QuoteStack blocks={split.quotes} mid={mid} sid={sid} />}
      {words && (
        <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">
          <PathText text={words} mid={mid} cwd={getSession(mid, sid)?.cwd} />
        </span>
      )}
      {full.more}
    </>
  );
}

// Its words are Markdown like an answer: agents write Markdown, and the hub turns a teammate's JSON status notes into it.
// A single line break stays one, as in the message it was (iOS: markdownSoftBreakMode(.lineBreak)).
// A subagent's report that a node from before #6381 handed on as a peer's message (Claude Code's hand-back frame at its
// start) starts folded like the other reports; another session's own message is shown as it was.
export function PeerMessage({ msg, mid, sid }: { msg: UserMessage; mid?: string; sid?: string }) {
  const full = useFullText(msg.rawInput?.find((item) => item.kind === "text" && item.full_size), mid, sid);
  const shown = full.loaded && full.text ? parseUserText(full.text).text : full.more ? withoutCutMark(msg.text) : msg.text;
  const words = <Markdown text={keepLineBreaks(shown)} small />;
  const group = useMessageGroup(msg.id);
  return (
    <>
    {group?.separator && <GroupSeparator />}
    <div className="flex min-w-0 flex-col gap-1.5 rounded-card bg-inset px-3.5 py-2.5 shadow-hairline sm:mr-[12%]" title={clock(msg.ts)}
      data-group={group?.continued ? "continued" : undefined} aria-label={group?.continued ? t("chat-messages.from", { name: msg.from ?? "" }) : undefined}>
      {!group?.continued && <span className="flex items-center gap-1.5 text-[12px] font-medium whitespace-nowrap text-ink-3">
        <Icon name="loop" size={12} />
        {t("chat-messages.from", { name: msg.from ?? "" })}
      </span>}
      {isHandbackText(shown) ? (
        <FoldedReport id={`peer:${msg.id}`} text={shown} className="text-[13px] leading-relaxed">
          {words}
        </FoldedReport>
      ) : (
        words
      )}
      {full.more}
    </div>
    </>
  );
}

// Markdown joins the lines of a paragraph; two spaces before the newline keep it a line break.
export function keepLineBreaks(text: string): string {
  return text.replace(/([^\n])\n(?=[^\n])/g, "$1  \n");
}

export function LoopTick({ msg }: { msg: UserMessage }) {
  const rest = msg.text.slice(5).trim();
  return (
    <div className="flex justify-end">
      <span className="flex max-w-full min-w-0 items-center gap-1.5 rounded-full bg-inset px-3 py-1 text-[12px] text-ink-2 shadow-hairline">
        <Icon name="loop" size={12} className="shrink-0" />
        <span className="shrink-0 font-medium whitespace-nowrap">{t("chat-messages.loop_tick")}</span>
        {msg.ts && <span className="shrink-0 tabular-nums">{clock(msg.ts)}</span>}
        {rest && <span className="min-w-0 truncate text-ink-3">{rest}</span>}
      </span>
    </div>
  );
}

function injectedIcon(n: Injected): { name: IconName; tone: string } {
  if (n.kind === "task_notice") {
    if (n.state === "needs") return { name: "hand", tone: "text-accent" };
    if (n.state === "interrupted" || n.state === "failed") return { name: "warning", tone: "text-red" };
    return { name: "check", tone: "text-green" };
  }
  if (n.kind === "followup") return n.state === "wake" ? { name: "bell", tone: "text-accent" } : { name: "clock", tone: "text-accent" };
  if (n.kind === "extension_event") {
    if (n.state === "critical") return { name: "warning", tone: "text-red" };
    if (n.state === "warning") return { name: "warning", tone: "text-accent" };
    return { name: "extension", tone: "text-ink-3" };
  }
  if (n.kind === "system" && n.state === "team_notice") {
    // team mode's own notices (docs/assistant/team-mode.md): their title is what happened
    if (n.title === "delegated") return { name: "check", tone: "text-green" };
    if (n.title === "stopped") return { name: "info", tone: "text-ink-3" };
    return { name: "warning", tone: "text-accent" };
  }
  return { name: "info", tone: "text-ink-3" };
}

/** An execution report in the team-mode front (docs/assistant/team-mode.md "Reports"): what the execution layer's
 *  turn came to, shown whole as a card, not folded into a line. */
function TeamDigestCard({ msg }: { msg: UserMessage }) {
  const n = msg.injected!;
  return (
    <div className="flex justify-center" data-injected="team_digest">
      <div className="w-full max-w-[560px] rounded-card bg-inset px-3 py-2 shadow-hairline">
        <div className="flex min-w-0 items-center gap-1.5 text-[12px] text-ink-2">
          <Icon name="terminal" size={12} className="shrink-0 text-ink-3" />
          <span className="min-w-0 flex-1 truncate font-medium">{n.line}</span>
          {msg.ts && <span className="shrink-0 text-ink-3 tabular-nums">{clock(msg.ts)}</span>}
        </div>
        {n.detail && (
          <div className="mt-1.5 text-[12.5px] leading-relaxed text-ink-2">
            <Markdown text={keepLineBreaks(n.detail)} small />
          </div>
        )}
      </div>
    </div>
  );
}

/** A message Persona typed in for the model (a task's notice, a scheduled run…): one centered line, never its words.
 *  A task's opens the task; a scheduled run's shows what the task asks. docs/protocol/protocol.md "Messages injected by Persona". */
export function InjectedHint({ msg, sid }: { msg: UserMessage; sid: string }) {
  const n = msg.injected!;
  const todos = useStore((s) => s.todos);
  const [open, setOpen] = useState(false);
  const todo = n.kind === "task_notice" ? taskOfInjected(n, todos, sid) : undefined;
  if (n.kind === "system" && n.state === "team_digest") return <TeamDigestCard msg={msg} />;
  const icon = injectedIcon(n);
  const body = (
    <>
      <Icon name={icon.name} size={12} className={cx("shrink-0", icon.tone)} />
      <span className="min-w-0 truncate">{n.line}</span>
      {msg.ts && <span className="shrink-0 text-ink-3 tabular-nums">{clock(msg.ts)}</span>}
      {(todo || n.detail) && <Icon name={todo ? "chevronRight" : open ? "up" : "chevron"} size={11} className="shrink-0 text-ink-3" />}
    </>
  );
  const pill = "flex max-w-full min-w-0 items-center gap-1.5 rounded-full bg-inset px-3 py-1 text-[12px] text-ink-2 shadow-hairline";
  return (
    <div className="flex flex-col items-center gap-2" data-injected={n.kind}>
      {todo ? (
        <button type="button" className={cx(pill, "hover:bg-hover")} onClick={() => openTask(todo)} aria-label={t("chat-messages.open_task", { line: n.line })}>
          {body}
        </button>
      ) : n.detail ? (
        <button type="button" className={cx(pill, "hover:bg-hover")} onClick={() => setOpen((o) => !o)} aria-expanded={open}>
          {body}
        </button>
      ) : (
        <span className={pill}>{body}</span>
      )}
      {open && n.detail && (
        <div className="w-full max-w-[560px] rounded-card bg-inset px-3 py-2 text-[12.5px] leading-relaxed text-ink-2 shadow-hairline">
          <Markdown text={keepLineBreaks(n.detail)} small />
        </div>
      )}
    </div>
  );
}
