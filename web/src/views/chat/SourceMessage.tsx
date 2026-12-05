import { lazy, Suspense, useState } from "react";
import { t } from "../../i18n";
import { isRelayContext, sourceLabel } from "../../lib/message-source";
import { parseSourceCard, parseSupervisionMessage } from "../../lib/source-card";
import { parseUserText } from "../../lib/turns";
import type { UserMessage } from "../../lib/turns";
import { cx } from "../../ui/atoms";
import { Markdown } from "../../ui/Markdown";
import { useChatContext } from "./chat-context";
import { useExpanded } from "./expanded";
import { useFullText } from "./FullText";
import { keepLineBreaks } from "./Messages";
import { useReveal } from "./search-reveal";
import { AttachedPhotos } from "./AttachedPhotos";
import { LazyFileCards } from "./LazyFileCards";
import { Thumb } from "./Steps";
import { ContextGroup } from "./ContextGroup";
import { GroupSeparator, useMessageGroup } from "./message-group-context";
import { SourceCardMessage } from "./SourceCardMessage";

export type SourceProps = { msg: UserMessage; mid: string; sid: string };

// Keep the scheduled-task disclosure off the startup path for chats without one.
const ScheduledTaskMessage = lazy(() => import("./ScheduledTaskMessage"));

/** Relayed words and automatic inputs are sources in one chat, never participants or user bubbles. */
export function SourceMessage(props: SourceProps) {
  const group = useMessageGroup(props.msg.id);
  const body = props.msg.source?.kind === "scheduled_task"
    ? <Suspense fallback={<div className="h-24" aria-hidden="true" />}><ScheduledTaskMessage {...props} /></Suspense>
    : <RelayedSourceMessage {...props} continued={group?.continued} />;
  return group?.separator ? <><GroupSeparator />{body}</> : body;
}

/** `continued`: the same source's message within the group window is just above (lib/message-groups.ts): no label. */
function RelayedSourceMessage({ msg, mid, sid, continued }: SourceProps & { continued?: boolean }) {
  const { scope } = useChatContext();
  const [open, setOpen] = useExpanded(`${scope}source:${msg.id}`);
  const [measuredLong, setMeasuredLong] = useState(false);
  const full = useFullText(msg.injected ? undefined : msg.rawInput?.find((item) => item.kind === "text" && item.full_size), mid, sid);
  // a scheduled task's prompt stays out of the main conversation while background rounds fold (promptHidden)
  const text = msg.injected ? (msg.promptHidden ? "" : msg.injected.detail) || msg.injected.line : full.text ? parseUserText(full.text).text : msg.text;
  const rawSupervision = msg.injected?.state === "supervise"
    ? (full.text ? parseUserText(full.text).text : msg.rawInput?.find((item) => item.kind === "text")?.text ?? msg.text)
    : null;
  const sourceCard = rawSupervision
    ? parseSupervisionMessage(rawSupervision)
    : !msg.injected
      ? parseSourceCard(text, msg.source)
      : null;
  const long = !sourceCard && (measuredLong || text.length > 180 || text.split("\n").length > 3);
  useReveal(scope, [msg.id], () => {
    if (sourceCard || open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  const label = sourceLabel(msg.source!);
  const contexts = (full.text ? parseUserText(full.text).contexts : msg.contexts).filter((context) => context.kind !== "message-source" && !isRelayContext(context));
  if (sourceCard) {
    const extras = (
      <>
        {contexts.length > 0 && <ContextGroup contexts={contexts} />}
        {msg.images.length > 0 && <div className="flex flex-wrap gap-1.5">{msg.images.map((image) => <Thumb key={image.id} item={image} mid={mid} sid={sid} />)}</div>}
        {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
        {!msg.injected && full.more}
      </>
    );
    return <SourceCardMessage msg={msg} card={sourceCard} mid={mid} extras={extras} />;
  }
  const promoted = msg.promotedRelay === true;
  const collapsed = promoted && !open;
  return (
    <div className="chat-source" data-message-source={msg.source!.kind} data-source-conversation={msg.source!.conversation_id} data-items={[msg.id, ...msg.images.map((item) => item.id)].join(" ")}>
      {((!msg.continuedSource && !continued) || promoted) && <span className="chat-source-label" title={label}>@{label}</span>}
      {!collapsed && <div className={cx("chat-source-body", long && !open && "chat-source-folded")} data-source-folded={long && !open || undefined} ref={(el) => {
        if (!el || open) return;
        const line = parseFloat(getComputedStyle(el).lineHeight);
        if (line && el.scrollHeight > line * 3.5 && !measuredLong) setMeasuredLong(true);
      }}>
        <Markdown text={keepLineBreaks(text)} mid={mid} small />
      </div>}
      {(long || promoted) && <button type="button" className="chat-source-toggle" onClick={() => setOpen((value) => !value)} aria-expanded={open}>
        {t(open ? "chat-segmentview.collapse" : "chat-segmentview.expand")}
      </button>}
      {!collapsed && <>
        {contexts.length > 0 && <ContextGroup contexts={contexts} />}
        {msg.images.length > 0 && <div className="flex flex-wrap gap-1.5">{msg.images.map((image) => <Thumb key={image.id} item={image} mid={mid} sid={sid} />)}</div>}
        {msg.photos && <AttachedPhotos paths={msg.photos} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
        {!msg.injected && full.more}
      </>}
    </div>
  );
}
