import type { ReactNode } from "react";
import { todayFailedRow, type TodayBody } from "../../lib/feed";
import { openTask } from "../../lib/handoff";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Button, cx } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { formatDate, t } from "../../i18n";

type TodayCardViewProps = {
  body: TodayBody;
  conversation: string;
  waitingText: string;
  rowTitleClass: string;
  board: boolean;
  setBoard: (open: boolean) => void;
  taskBoard?: ReactNode;
};

/** The loaded Today implementation. Its wrapper in Tasks.tsx owns the open-board state and the TaskBoard boundary. */
export function TodayCardView({ body, conversation, waitingText, rowTitleClass, board, setBoard, taskBoard }: TodayCardViewProps) {
  const say = useSayToPersona(conversation);
  const rows: { icon: IconName; tint: string; title: string; detail?: string; lines?: string[]; action?: string; run?: () => void }[] = [];
  if (body.done?.length)
    rows.push({ icon: "check", tint: "bg-green-tint text-green", title: body.done.length === 1 ? t("assistant-tasks.today_done_single", { title: body.done[0].title }) : t("assistant-tasks.today_done_n", { count: body.done.length }), detail: body.done.length > 1 ? body.done.map((d) => d.title).join(t("assistant-tasks.list_separator")) : undefined, action: t("assistant-tasks.look"), run: () => openTask(body.done![0].id) });
  // What did not go through overnight (#4124): "View" opens the newest, a task beside the conversation or a run's Scheduled tasks
  const failed = todayFailedRow(body);
  if (failed) {
    const first = failed.first;
    rows.push({ icon: "info", tint: "bg-red-tint text-red", title: failed.title, detail: failed.detail, action: t("assistant-tasks.go_look"), run: first.kind === "task" ? () => openTask(first.id) : () => navigate({ name: "routines" }) });
  }
  if (body.waiting?.length)
    rows.push({ icon: "hand", tint: "bg-field text-attention", title: body.waiting.length === 1 ? t("assistant-tasks.today_waiting_single", { title: body.waiting[0].title }) : t("assistant-tasks.today_waiting_n", { count: body.waiting.length }), lines: waitingText ? waitingText.split("\n") : undefined, action: t("assistant-tasks.go_look"), run: () => openTask(body.waiting![0].id) });
  if (body.pending_review?.length)
    rows.push({ icon: "hand", tint: "bg-field text-attention", title: body.pending_review.length === 1 ? t("assistant-tasks.today_pending_review_single", { title: body.pending_review[0].title }) : t("assistant-tasks.today_pending_review_n", { count: body.pending_review.length }), action: t("assistant-tasks.go_look"), run: () => openTask(body.pending_review![0].id) });
  if (body.working) rows.push({ icon: "gear", tint: "bg-orange-tint text-orange", title: t("assistant-tasks.today_working", { count: body.working }), action: t("assistant-tasks.all"), run: () => setBoard(true) });
  for (const m of (body.meetings ?? []).slice(0, 3)) {
    const at = formatDate(m.start, { hour: "2-digit", minute: "2-digit" });
    rows.push({ icon: "clock", tint: "bg-accent-tint text-accent", title: t("assistant-tasks.today_meeting", { time: at, title: m.title }), action: t("assistant-tasks.prepare"), run: () => say(t("assistant-tasks.prepare_prompt", { time: at, title: m.title })) });
  }
  if (body.at_me?.length)
    rows.push({
      icon: "at",
      tint: "bg-accent-tint text-accent",
      title: body.unread ? t("assistant-tasks.today_at_me_unread", { count: body.at_me.length, unread: body.unread }) : t("assistant-tasks.today_at_me", { count: body.at_me.length }),
      detail: body.at_me.slice(0, 2).map((c) => (c.preview ? t("assistant-tasks.chat_preview", { name: c.name, preview: c.preview }) : c.name)).join("\n"),
      action: t("assistant-tasks.review"),
      run: () => say(t("assistant-tasks.review_prompt")),
    });
  return (
    <div className="flex flex-col rounded-card bg-surface p-4 shadow-card">
      <div className="mb-2 flex items-center gap-1.5 text-label font-medium text-ink-2">
        <Icon name="sun" size={13} />
        {t("assistant-tasks.today_title")}
      </div>
      {rows.length === 0 && <div className="text-meta text-ink-2">{t("assistant-tasks.today_empty")}</div>}
      {rows.map((r, i) => (
        <div key={i} className={cx("flex items-center gap-3 py-2", i > 0 && "border-t border-line")}>
          <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-control", r.tint)}>
            <Icon name={r.icon} size={15} />
          </span>
          <div className="min-w-0 flex-1">
            <div className={rowTitleClass}>{r.title}</div>
            {r.detail && <div className="line-clamp-2 whitespace-pre-line text-label text-ink-2">{r.detail}</div>}
            {r.lines?.map((l, j) => (
              <div key={j} data-today-line className="truncate text-label text-ink-2" title={l}>
                {l}
              </div>
            ))}
          </div>
          {r.action && r.run && <Button onClick={r.run}>{r.action}</Button>}
        </div>
      ))}
      {board && taskBoard}
    </div>
  );
}

/** Says something to Persona in this conversation (the "Today" card's actions). */
function useSayToPersona(conversation: string) {
  const assistant = useStore((s) => s.assistant);
  return (text: string) => {
    const conv = assistant?.conversations.find((c) => c.session_id === conversation);
    if (!conv) return;
    window.dispatchEvent(new CustomEvent("persona:say", { detail: { mid: conv.machine_id, sid: conv.session_id, text } }));
  };
}
