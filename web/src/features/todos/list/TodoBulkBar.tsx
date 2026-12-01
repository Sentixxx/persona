// The bar at the foot of the list while selecting (2026-12-01): how many are picked, or how far a batch is, or how many
// failed with Retry; Complete (the one filled button), Due date ⌄, Delete (asks first) and Done to stop selecting.
import { useRef, useState } from "react";
import { formatDate, t } from "../../../i18n";
import { parseDayKey } from "../../../lib/todo-calendar";
import type { Todo } from "../../../lib/todos";
import { Button, cx, Dialog, Menu, useMenu } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import type { MenuItem } from "../../../ui/menu-model";
import { dueChoices } from "../../../views/todo-row-menu";
import { TodoDueDialog } from "../dialogs/TodoActionDialogs";
import { useBulkState } from "./bulk-store";
import type { TodoBulk } from "./useTodoBulk";

const BTN = "touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-2.5 text-label font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-45";
const QUIET = "text-ink-2 enabled:hover:bg-hover enabled:hover:text-ink";

/** Pick a date…: the row menu's day picker, starting today; each to-do then keeps its own time (`duePatch`). */
const PICK_FROM = { id: "", title: "", due_at: null, due_date: null } as unknown as Todo;

export function TodoBulkBar({ bulk }: { bulk: TodoBulk }) {
  const s = useBulkState(bulk.store);
  const dueMenu = useMenu();
  const dueButton = useRef<HTMLButtonElement>(null);
  const [confirming, setConfirming] = useState(false);
  const [picking, setPicking] = useState(false);
  if (!s.on) return null;
  const count = s.selected.size;
  const busy = s.progress !== null;
  const none = busy || count === 0;
  const due = dueChoices(Date.now());
  const weekday = (ms: number) => formatDate(ms, { weekday: "short" });
  const dueItems: MenuItem[] = [
    { key: "due-today", label: t("todos-menu.due_today"), hint: weekday(due.today), onSelect: () => bulk.changeDue(due.today) },
    { key: "due-tomorrow", label: t("todos-menu.due_tomorrow"), hint: weekday(due.tomorrow), onSelect: () => bulk.changeDue(due.tomorrow) },
    { key: "due-next-week", label: t("todos-menu.due_next_week"), hint: weekday(due.nextWeek), onSelect: () => bulk.changeDue(due.nextWeek) },
    { key: "due-pick", label: t("todos-menu.due_pick"), onSelect: () => setPicking(true) },
    { key: "due-none", label: t("todos-menu.due_none"), divider: true, onSelect: () => bulk.changeDue(null) },
  ];

  return (
    <div
      role="region"
      aria-label={t("todos.bulk_bar")}
      data-testid="todos-bulk-bar"
      data-busy={busy || undefined}
      className="flex shrink-0 items-center gap-1 border-t border-line bg-surface px-2.5 py-2"
    >
      <span role="status" aria-live="polite" data-testid="todos-bulk-status" className="flex min-w-0 flex-1 items-center gap-1 pl-1 text-label text-ink-2 tabular-nums">
        {busy ? (
          <span className="truncate">{t("todos.bulk_progress", { done: s.progress!.done, total: s.progress!.total })}</span>
        ) : s.failed.size > 0 ? (
          <>
            <span className="truncate font-medium text-red">{t("todos.bulk_failed", { count: s.failed.size })}</span>
            <span aria-hidden className="shrink-0 text-ink-3">·</span>
            <button type="button" data-testid="todos-bulk-retry" onClick={bulk.retry} className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline">
              {t("todos.retry")}
            </button>
          </>
        ) : s.undo && count === 0 ? (
          <>
            <span className="truncate">{t("todos.bulk_completed", { count: s.undo.count })}</span>
            <span aria-hidden className="shrink-0 text-ink-3">·</span>
            <button type="button" data-testid="todos-bulk-undo" onClick={s.undo.run} className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline">
              {t("lib-agents.undo")}
            </button>
          </>
        ) : (
          <span className="truncate">{t("todos.bulk_selected", { count })}</span>
        )}
      </span>
      <button type="button" data-testid="todos-bulk-complete" disabled={none} onClick={bulk.complete} className={cx(BTN, "bg-accent-ink text-surface enabled:hover:brightness-105")}>
        {t("todos.bulk_complete")}
      </button>
      <button
        type="button"
        ref={dueButton}
        data-testid="todos-bulk-due"
        aria-haspopup="menu"
        aria-expanded={Boolean(dueMenu.anchor)}
        disabled={none}
        onClick={() => (dueMenu.anchor ? dueMenu.close() : dueMenu.openAt(dueButton.current))}
        className={cx(BTN, QUIET, dueMenu.anchor && "bg-hover text-ink")}
      >
        {t("todos.bulk_due")}
        <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-60" />
      </button>
      <button type="button" data-testid="todos-bulk-delete" disabled={none} onClick={() => setConfirming(true)} className={cx(BTN, "text-red enabled:hover:bg-hover")}>
        {t("todos.delete")}
      </button>
      <button type="button" data-testid="todos-bulk-exit" disabled={busy} onClick={bulk.exit} className={cx(BTN, QUIET)}>
        {t("todos.bulk_exit")}
      </button>
      {dueMenu.anchor && <Menu anchor={dueMenu.anchor} onClose={dueMenu.close} side="top" align="right" width={200} items={dueItems} />}
      {picking && (
        <TodoDueDialog
          todo={PICK_FROM}
          onClose={() => setPicking(false)}
          onSave={async (patch) => {
            const day = parseDayKey(patch.due_date);
            if (day === undefined) return false;
            bulk.changeDue(day);
            return true;
          }}
        />
      )}
      <Dialog open={confirming} onClose={() => setConfirming(false)} title={t("todos.bulk_delete_title", { count })}>
        <div className="py-2 text-meta text-ink-2">{t("todos.bulk_delete_body", { count })}</div>
        <div className="mt-4 flex justify-end gap-2">
          <Button tone="secondary" onClick={() => setConfirming(false)}>
            {t("common.cancel")}
          </Button>
          <Button
            tone="danger"
            testId="todos-bulk-delete-confirm"
            onClick={() => {
              setConfirming(false);
              bulk.remove();
            }}
          >
            {t("todos.delete")}
          </Button>
        </div>
      </Dialog>
    </div>
  );
}
