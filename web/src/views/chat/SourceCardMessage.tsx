import type { ReactNode } from "react";
import "./source-card.css";
import { t } from "../../i18n";
import { cardState, requestRoute } from "../../lib/card-focus";
import { conversationPage, conversationRoute } from "../../lib/conversation-page";
import { href, onLinkClick, type Route } from "../../lib/router";
import {
  parseSourceCard,
  parseSupervisionMessage,
  type A2ACardData,
  type ConversationCardData,
  type NoticeCardData,
  type RoutedCardData,
  type SourceCardData,
  type SupervisionCardData,
  type SupervisionEntryData,
} from "../../lib/source-card";
import { useStore } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { UserMessage } from "../../lib/turns";
import { cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { useChatContext } from "./chat-context";
import { useExpanded } from "./expanded";
import { InteractionCard } from "./Interactions";
import { keepLineBreaks } from "./Messages";
import { useReveal } from "./search-reveal";

const ROUTED_SOURCE_KEY: Record<string, string> = {
  agent_question: "chat-messages.routed_card_agent_question",
  agent_permission: "chat-messages.routed_card_agent_permission",
  confirm_outbound: "chat-messages.routed_card_confirm_outbound",
  extension_approval: "chat-messages.routed_card_extension_approval",
  tool_permission: "chat-messages.routed_card_tool_permission",
  ask_user: "chat-messages.routed_card_ask_user",
};

const ROUTED_KIND_KEY: Record<string, string> = {
  screen: "chat-messages.routed_card_kind_screen",
  permission: "chat-messages.routed_card_kind_permission",
  plan: "chat-messages.routed_card_kind_plan",
  question: "chat-messages.routed_card_kind_question",
};

const SIGNAL_KEY: Record<string, string> = {
  review: "chat-messages.sourcecard_signal_review",
  review_nudge: "chat-messages.sourcecard_signal_review",
  needs_you: "chat-messages.sourcecard_signal_needs_you",
  ask: "chat-messages.sourcecard_signal_needs_you",
  stuck: "chat-messages.sourcecard_signal_stuck",
  stuck_escalated: "chat-messages.sourcecard_signal_stuck",
  leader_stuck: "chat-messages.sourcecard_signal_stuck",
  pr_conflict: "chat-messages.sourcecard_signal_pr_conflict",
  idle: "chat-messages.sourcecard_signal_idle",
  unjudged: "chat-messages.sourcecard_signal_review",
  stalled: "chat-messages.sourcecard_signal_stalled",
  no_progress: "chat-messages.sourcecard_signal_stalled",
  timed_out: "chat-messages.sourcecard_signal_stalled",
  interrupted: "chat-messages.sourcecard_signal_interrupted",
  failed: "chat-messages.sourcecard_signal_failed",
  orphaned: "chat-messages.sourcecard_signal_failed",
  report: "chat-messages.sourcecard_signal_report",
  todo_ready: "chat-messages.sourcecard_signal_ready",
  inbox: "chat-messages.sourcecard_signal_inbox",
};

const NOTICE_BADGE_KEY: Record<NoticeCardData["variant"], string> = {
  spawn_notice: "chat-messages.sourcecard_notice_spawn",
  task_ended: "chat-messages.sourcecard_notice_task_ended",
  relay_refused: "chat-messages.sourcecard_notice_relay_refused",
  pr_followup: "chat-messages.sourcecard_notice_pr_followup",
  chat_reply: "chat-messages.sourcecard_notice_chat_reply",
};

type Tone = "ok" | "warn" | "danger" | "neutral";

const A2A_STATE_KEY: Record<string, string> = {
  submitted: "chat-messages.sourcecard_a2a_state_submitted",
  working: "chat-messages.sourcecard_a2a_state_working",
  input_required: "chat-messages.sourcecard_a2a_state_input_required",
  completed: "chat-messages.sourcecard_a2a_state_completed",
  failed: "chat-messages.sourcecard_a2a_state_failed",
  canceled: "chat-messages.sourcecard_a2a_state_canceled",
  rejected: "chat-messages.sourcecard_a2a_state_rejected",
};

function findLinkedTodo(todos: readonly Todo[], query: { todoId?: string; machine?: string; sessionId?: string }): Todo | undefined {
  if (query.todoId) {
    const direct = todos.find((item) => item.id === query.todoId);
    if (direct) return direct;
  }
  if (query.sessionId) {
    const exact = todos.find((item) =>
      item.agents?.some((a) => a.session_id === query.sessionId && (!query.machine || a.machine_id === query.machine)),
    );
    if (exact) return exact;
    return todos.find((item) => item.agents?.some((a) => a.session_id === query.sessionId));
  }
  return undefined;
}

// Fold only what is genuinely long; a short note reads in full.
function isBodyLong(text: string): boolean {
  return text.length > 360 || text.split("\n").filter((line) => line.trim()).length > 3;
}

/** The letter inside the envelope: the sender's own words as Markdown, folded only when long. */
function RichBody({ text, mid, expandKey, msgId }: { text: string; mid: string; expandKey: string; msgId: string }) {
  const { scope } = useChatContext();
  const [open, setOpen] = useExpanded(`${scope}${expandKey}`);
  const long = isBodyLong(text);
  const folded = long && !open;
  useReveal(scope, [msgId], () => {
    if (!long || open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  return (
    <div className="source-cream-letter min-w-0">
      <div className={cx("chat-source-body", folded && "source-cream-folded")} data-source-folded={folded || undefined}>
        <Markdown text={keepLineBreaks(text)} mid={mid} small />
      </div>
      {long && (
        <button type="button" className="source-cream-toggle" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
          {t(open ? "chat-segmentview.collapse" : "chat-messages.show_more")}
          <Icon name="chevron" size={11} stroke={2.2} className={open ? "rotate-180" : undefined} />
        </button>
      )}
    </div>
  );
}

/** Where things stand, as a small dot and a word in the tone's color. */
function Status({ label, tone = "neutral" }: { label: string; tone?: Tone }) {
  return (
    <span className="source-cream-status" data-tone={tone}>
      <span aria-hidden className="source-cream-dot" />
      {label}
    </span>
  );
}

/** The mark that says the card opens its source. */
function Arrow() {
  return <Icon name="arrowUpRight" size={13} stroke={2} className="source-cream-arrow" />;
}

/** A link to a route or an outside URL, or a plain block when the card has nowhere to go. */
function Target({
  route,
  externalUrl,
  navState,
  className,
  children,
}: {
  route?: Route;
  externalUrl?: string;
  navState?: Record<string, unknown> | null;
  className: string;
  children: ReactNode;
}) {
  if (route) {
    return (
      <a href={href(route)} onClick={(e) => onLinkClick(e, route, navState ?? null)} className={cx("group", className)}>
        {children}
      </a>
    );
  }
  if (externalUrl) {
    return (
      <a href={externalUrl} target="_blank" rel="noreferrer" className={cx("group", className)}>
        {children}
      </a>
    );
  }
  return <div className={className}>{children}</div>;
}

interface HeadProps {
  route?: Route;
  externalUrl?: string;
  navState?: Record<string, unknown> | null;
  icon: IconName;
  kicker: string;
  title: string;
  /** A short message of the sender's own, one line under the title. */
  line?: string;
  taskTitle?: string;
  /** Where it came from and what else to know (session, computer, tool, a short note), quietest last. */
  notes?: (string | undefined)[];
  status?: string;
  statusTone?: Tone;
}

/** The task it belongs to, then the plain notes, each set apart by a hairline. */
function Meta({ taskTitle, notes }: { taskTitle?: string; notes?: (string | undefined)[] }) {
  const shown = (notes ?? []).filter((note): note is string => Boolean(note?.trim()));
  if (!taskTitle && !shown.length) return null;
  return (
    <span className="source-cream-meta">
      {taskTitle && (
        <span className="source-cream-task">
          <Icon name="todo" size={12} stroke={2} className="shrink-0" />
          <span className="truncate">{taskTitle}</span>
        </span>
      )}
      {shown.map((note) => (
        <span key={note} className="source-cream-note">
          {note}
        </span>
      ))}
    </span>
  );
}

function HeadContent({ route, externalUrl, icon, kicker, title, line, taskTitle, notes, status, statusTone }: HeadProps) {
  return (
    <>
      <span className="source-cream-from">
        <Icon name={icon} size={13} stroke={2} className="shrink-0" />
        <span className="truncate">{kicker}</span>
        {status && <Status label={status} tone={statusTone} />}
        <span className="flex-1" />
        {(route || externalUrl) && <Arrow />}
      </span>
      <span className="source-cream-title">{title}</span>
      {line && line !== title && <span className="source-cream-line">{line}</span>}
      <Meta taskTitle={taskTitle && taskTitle !== title ? taskTitle : undefined} notes={notes} />
    </>
  );
}

/**
 * One card for every incoming source, an envelope and its letter: the head says who sent it and links to them, the
 * body (their words, with links of its own) sits on a lighter sheet inside. Without a body the whole card is the link
 * and is as wide as its words.
 */
function SourceCard({ body, mid, msg, ...head }: HeadProps & { body?: string; mid: string; msg: UserMessage }) {
  if (!body) {
    return (
      <Target {...head} className="source-cream-card source-cream-compact">
        <HeadContent {...head} />
      </Target>
    );
  }
  return (
    <div className="source-cream-card">
      <Target {...head} className="source-cream-head">
        <HeadContent {...head} />
      </Target>
      <RichBody text={body} mid={mid} expandKey={`source-card:${msg.id}`} msgId={msg.id} />
    </div>
  );
}

function RoutedCardView({ card, msg, mid }: { card: RoutedCardData; msg: UserMessage; mid: string }) {
  const liveIx = useStore((s) => s.interactions.find((ix) => ix.id === card.interactionId));
  const sessions = useStore((s) => s.sessions);
  const assistant = useStore((s) => s.assistant);
  const machines = useStore((s) => s.machines);
  const todos = useStore((s) => s.todos);

  const linkMid = card.machine || card.targetMachine;
  const linkSid = card.sessionId || card.targetSessionId;
  const route: Route = liveIx
    ? requestRoute(liveIx)
    : linkMid && linkSid
      ? conversationRoute(linkMid, linkSid, sessions, assistant)
      : { name: "request", id: card.interactionId };

  const linkedTodo = findLinkedTodo(todos, { todoId: card.todoId, machine: linkMid, sessionId: linkSid });
  const sessionRow = linkMid && linkSid
    ? sessions[linkMid]?.find((x) => x.session_id === linkSid)
      ?? (assistant?.machine_id === linkMid ? assistant.conversations.find((c) => c.session_id === linkSid) : undefined)
    : undefined;
  const sessionName = sessionRow?.title?.trim() || liveIx?.session_title?.trim() || linkSid;
  const machineName = linkMid ? (machines.find((m) => m.id === linkMid)?.name?.trim() || linkMid) : undefined;

  const badge = t(ROUTED_SOURCE_KEY[card.source] ?? "chat-messages.routed_card_default");
  const kindLabel = ROUTED_KIND_KEY[card.cardKind] ? t(ROUTED_KIND_KEY[card.cardKind]) : undefined;
  const icon: IconName = card.cardKind === "screen" ? "terminal" : card.source === "confirm_outbound" ? "forward" : card.cardKind === "permission" ? "shield" : card.cardKind === "plan" ? "todo" : "chat";

  // A one-line summary is the title; anything longer is a body under the session's name.
  const hasRichBody = Boolean(card.summary && (card.summary.includes("\n") || card.summary.length > 72));
  const title = linkedTodo?.title || (!hasRichBody && card.summary) || sessionName || badge;

  const notes = [
    sessionName && sessionName !== title ? sessionName : undefined,
    machineName,
    card.tool,
    kindLabel && (card.cardKind === "screen" || !ROUTED_SOURCE_KEY[card.source]) ? kindLabel : undefined,
  ];

  const liveInteractive = Boolean(liveIx && !liveIx.delegating);

  return (
    <div className={liveInteractive ? "space-y-2" : "contents"}>
      <SourceCard
        msg={msg}
        mid={mid}
        body={hasRichBody ? card.summary : undefined}
        route={route}
        navState={cardState(card.interactionId)}
        icon={icon}
        kicker={badge}
        title={title}
        line={!hasRichBody ? card.summary : undefined}
        notes={notes}
        status={liveIx ? t("chat-messages.routed_card_pending") : undefined}
        statusTone="warn"
      />
      {liveInteractive && liveIx && <InteractionCard ix={liveIx} />}
    </div>
  );
}

function A2ACardView({ card, msg, mid }: { card: A2ACardData; msg: UserMessage; mid: string }) {
  const sessions = useStore((s) => s.sessions);
  const assistant = useStore((s) => s.assistant);
  const machines = useStore((s) => s.machines);
  const todos = useStore((s) => s.todos);

  const route: Route | undefined = card.machine && card.sessionId
    ? conversationRoute(card.machine, card.sessionId, sessions, assistant)
    : undefined;
  const linkedTodo = findLinkedTodo(todos, { machine: card.machine, sessionId: card.sessionId });
  const sessionRow = card.machine && card.sessionId ? sessions[card.machine]?.find((x) => x.session_id === card.sessionId) : undefined;
  const sessionName = sessionRow?.title?.trim() || card.sessionId || card.sender;
  const machineName = card.machine ? (machines.find((m) => m.id === card.machine)?.name?.trim() || card.machine) : undefined;

  const title = linkedTodo?.title || sessionName;
  const notes = [linkedTodo?.title && sessionName !== linkedTodo.title ? sessionName : undefined, machineName];

  return (
    <SourceCard
      msg={msg}
      mid={mid}
      body={card.body || undefined}
      route={route}
      icon="agent"
      kicker={t("chat-messages.sourcecard_a2a")}
      title={title}
      notes={notes}
      status={A2A_STATE_KEY[card.state] ? t(A2A_STATE_KEY[card.state]) : card.state}
      statusTone={card.state === "failed" ? "danger" : card.state === "input_required" ? "warn" : card.state === "completed" ? "ok" : "neutral"}
    />
  );
}

function NoticeCardView({ card, msg, mid }: { card: NoticeCardData; msg: UserMessage; mid: string }) {
  const sessions = useStore((s) => s.sessions);
  const assistant = useStore((s) => s.assistant);

  let route: Route | undefined;
  let externalUrl: string | undefined;
  if (card.todoId) {
    route = { name: "todos", id: card.todoId };
  } else if (card.conversationId) {
    route = assistant?.machine_id
      ? conversationRoute(assistant.machine_id, card.conversationId, sessions, assistant)
      : conversationPage(card.conversationId);
  } else if (card.url) {
    externalUrl = card.url;
  }

  const icon: IconName = card.variant === "pr_followup"
    ? "git"
    : card.variant === "task_ended"
      ? "todo"
      : card.variant === "chat_reply"
        ? "chat"
        : card.variant === "relay_refused"
          ? "alertCircle"
          : "bell";

  return (
    <SourceCard
      msg={msg}
      mid={mid}
      body={card.body}
      route={route}
      externalUrl={externalUrl}
      icon={icon}
      kicker={t(NOTICE_BADGE_KEY[card.variant])}
      title={card.title}
      notes={[card.subtitle]}
      status={card.status}
      statusTone={card.tone}
    />
  );
}

function signalTone(signal: string): Tone {
  if (signal === "stuck" || signal === "failed" || signal === "pr_conflict") return "danger";
  if (signal === "needs_you" || signal === "ask" || signal === "stalled" || signal === "no_progress") return "warn";
  if (signal === "todo_ready") return "ok";
  return "neutral";
}

function SupervisionEntryRow({
  entry,
  index,
  msg,
  mid,
}: {
  entry: SupervisionEntryData;
  index: number;
  msg: UserMessage;
  mid: string;
}) {
  const sessions = useStore((s) => s.sessions);
  const assistant = useStore((s) => s.assistant);
  const machines = useStore((s) => s.machines);

  let route: Route | undefined;
  let externalUrl: string | undefined;
  if (entry.todoId) {
    route = { name: "todos", id: entry.todoId };
  } else if (entry.machine && entry.sessionId) {
    route = conversationRoute(entry.machine, entry.sessionId, sessions, assistant);
  } else if (entry.originId) {
    route = conversationPage(entry.originId);
  } else if (entry.link) {
    externalUrl = entry.link;
  }

  const machineName = entry.machine ? (machines.find((m) => m.id === entry.machine)?.name?.trim() || entry.machine) : undefined;
  const signalLabel = t(SIGNAL_KEY[entry.signal] ?? "chat-messages.sourcecard_signal_default");

  return (
    <div className="source-cream-row">
      <Target route={route} externalUrl={externalUrl} className="source-cream-head">
        <span className="flex min-w-0 items-start gap-2.5">
          <span className="source-cream-title min-w-0 flex-1">{entry.title}</span>
          <Status label={signalLabel} tone={signalTone(entry.signal)} />
          {(route || externalUrl) && <Arrow />}
        </span>
        <Meta notes={[entry.status, machineName, entry.originTitle]} />
      </Target>
      {entry.body && <RichBody text={entry.body} mid={mid} expandKey={`source-card:${msg.id}:${index}`} msgId={msg.id} />}
    </div>
  );
}

/** A supervisor's batch: one envelope, each task a row of its own that opens it. */
function SupervisionCardView({ card, msg, mid }: { card: SupervisionCardData; msg: UserMessage; mid: string }) {
  return (
    <div className="source-cream-card source-cream-list">
      <span className="source-cream-from source-cream-list-head">
        <Icon name="todo" size={13} stroke={2} className="shrink-0" />
        <span className="truncate">{t("chat-messages.source_supervision")}</span>
        <span className="flex-1" />
        <span className="source-cream-count">{t("chat-messages.sourcecard_supervision_count", { count: card.entries.length })}</span>
      </span>
      {card.entries.map((entry, idx) => (
        <SupervisionEntryRow key={`${entry.todoId ?? entry.title}-${idx}`} entry={entry} index={idx} msg={msg} mid={mid} />
      ))}
    </div>
  );
}

function ConversationCardView({ card, msg, mid }: { card: ConversationCardData; msg: UserMessage; mid: string }) {
  const sessions = useStore((s) => s.sessions);
  const assistant = useStore((s) => s.assistant);
  const todos = useStore((s) => s.todos);

  const route: Route | undefined = card.conversationId
    ? assistant?.machine_id
      ? conversationRoute(assistant.machine_id, card.conversationId, sessions, assistant)
      : conversationPage(card.conversationId)
    : undefined;
  const linkedTodo = card.conversationId
    ? todos.find((x) => x.origin === card.conversationId || x.agents?.some((a) => a.session_id === card.conversationId))
    : undefined;

  return (
    <SourceCard
      msg={msg}
      mid={mid}
      body={card.body || undefined}
      route={route}
      icon="chat"
      kicker={t("chat-messages.source_conversation")}
      title={card.title}
      taskTitle={linkedTodo?.title}
    />
  );
}

export default SourceCardMessage;
export function SourceCardMessage({
  msg,
  card: preParsed,
  text,
  rawSupervision,
  mid,
  extras,
  fallback = null,
}: {
  msg: UserMessage;
  card?: SourceCardData | null;
  text?: string;
  rawSupervision?: string | null;
  mid: string;
  extras?: ReactNode;
  fallback?: ReactNode;
}) {
  const card = preParsed !== undefined
    ? preParsed
    : rawSupervision
      ? parseSupervisionMessage(rawSupervision)
      : text !== undefined
        ? parseSourceCard(text, msg.source)
        : null;
  if (!card) return <>{fallback}</>;
  return (
    <div
      className="flex min-w-0 w-full flex-col items-start gap-1.5"
      data-message-source={msg.source!.kind}
      data-source-conversation={msg.source!.conversation_id}
      data-source-card={card.kind}
      data-routed-card={card.kind === "routed_card" ? card.interactionId : undefined}
      data-items={[msg.id, ...msg.images.map((item) => item.id)].join(" ")}
    >
      {card.kind === "routed_card" && <RoutedCardView card={card} msg={msg} mid={mid} />}
      {card.kind === "a2a" && <A2ACardView card={card} msg={msg} mid={mid} />}
      {card.kind === "notice" && <NoticeCardView card={card} msg={msg} mid={mid} />}
      {card.kind === "supervision" && <SupervisionCardView card={card} msg={msg} mid={mid} />}
      {card.kind === "conversation" && <ConversationCardView card={card} msg={msg} mid={mid} />}
      {extras}
    </div>
  );
}
