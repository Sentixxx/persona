import { useState } from "react";
import { t } from "../../i18n";
import type { FeedItem } from "../../lib/feed";
import { openAgent, openTask } from "../../lib/handoff";
import { useStore } from "../../lib/store";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { InteractionCard } from "../chat/Interactions";

interface EscalatedAskBody {
  interaction_id?: string;
  machine_id?: string;
  session_id?: string;
  session_title?: string;
  todo_id?: string;
  kind?: string;
  summary?: string;
  question?: string;
  recommend?: string;
  reason?: string;
  state?: "pending" | "resolved" | "withdrawn" | "expired" | "cancelled" | string;
  answer?: string;
  answered_by?: string;
  resolved_at?: string;
}

export default function EscalatedAskLine({ item }: { item: FeedItem }) {
  const [open, setOpen] = useState(false);
  const body = (item.body ?? {}) as EscalatedAskBody;
  const interactionId = body.interaction_id || item.ref || "";
  const liveIx = useStore((s) =>
    interactionId ? s.interactions.find((ix) => ix.id === interactionId && !ix.delegating) : undefined,
  );
  const childSession = useStore((s) =>
    body.machine_id && body.session_id
      ? (s.sessions[body.machine_id] ?? []).find((sess) => sess.session_id === body.session_id)
      : undefined,
  );
  const state = body.state || (liveIx ? "pending" : "withdrawn");

  if (liveIx && state === "pending") {
    return (
      <div data-testid="escalated-ask-live" className="w-full">
        <InteractionCard ix={liveIx} />
      </div>
    );
  }

  const title = body.session_title?.trim() || body.session_id || t("assistant-tasks.task_fallback");
  const canOpen = Boolean(body.todo_id || (body.machine_id && body.session_id));
  const onOpen = () => {
    if (body.todo_id) openTask(body.todo_id);
    else if (body.machine_id && body.session_id) openAgent(body.machine_id, body.session_id);
  };

  let statusText: string;
  let iconName: "check" | "clock" | "x" = "check";
  if (state === "resolved") {
    statusText = body.answer?.trim()
      ? t("assistant-tasks.escalated_chosen", { answer: body.answer.trim() })
      : t("assistant-tasks.answered");
  } else if (state === "withdrawn") {
    const childPhase = childSession?.work?.phase;
    const childLine = childSession?.work?.line?.trim() || "";
    if (childSession?.state === "working") {
      statusText = t("assistant-tasks.escalated_session_working");
      iconName = "clock";
    } else if (childPhase === "done" || childSession?.status === "done") {
      statusText = childLine
        ? t("assistant-tasks.escalated_session_done", { line: childLine })
        : t("assistant-tasks.escalated_session_done_short");
    } else {
      statusText = t("assistant-tasks.escalated_withdrawn");
    }
  } else if (state === "expired") {
    statusText = t("assistant-tasks.escalated_expired");
    iconName = "clock";
  } else {
    statusText = t("assistant-tasks.escalated_cancelled");
    iconName = "x";
  }

  const detail = body.question?.trim() || body.summary?.trim() || "";
  const expandable = Boolean(detail);

  return (
    <div
      data-testid="escalated-ask-receipt"
      data-state={state}
      className={cx(
        "flex max-w-full flex-col self-start bg-field text-label text-ink-2",
        open ? "w-full rounded-card" : "rounded-full",
      )}
    >
      <div className="flex min-w-0 items-center gap-1.5 px-3 py-1.5">
        <Icon name={iconName} size={12} className="shrink-0" />
        {canOpen ? (
          <button
            type="button"
            onClick={onOpen}
            className="max-w-[45%] shrink-0 truncate text-left hover:text-ink hover:underline"
          >
            {title}
          </button>
        ) : (
          <span className="max-w-[45%] shrink-0 truncate">{title}</span>
        )}
        <button
          type="button"
          aria-expanded={expandable ? open : undefined}
          disabled={!expandable}
          onClick={() => setOpen(!open)}
          className="flex min-w-0 flex-1 items-center gap-1 text-left enabled:hover:text-ink"
        >
          <span className="shrink-0 text-ink-3">·</span>
          <span className="truncate">{statusText}</span>
          {expandable && <Icon name={open ? "chevronUp" : "chevronDown"} size={11} className="ml-auto shrink-0 text-ink-3" />}
        </button>
      </div>
      {open && detail && (
        <div className="border-t border-line px-3 py-2 text-label text-ink-2">
          <div className="[overflow-wrap:anywhere]">{detail}</div>
          {body.answer?.trim() && state === "resolved" && (
            <div className="mt-1 font-medium text-ink [overflow-wrap:anywhere]">{statusText}</div>
          )}
        </div>
      )}
    </div>
  );
}
