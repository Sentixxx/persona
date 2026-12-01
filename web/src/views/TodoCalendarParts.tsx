// The pieces the to-dos' calendar (TodoCalendar.tsx) draws a to-do with, as the iPhone's after Apple's Calendar
// (#18857, docs/assistant/todos.md "Calendar"): its tick, its one line in a day of the month or the All day row, its line
// on the time axis, and the popover that lists the to-dos folded into one line.
import { useEffect, useLayoutEffect, useRef, useState, type PointerEvent as ReactPointerEvent } from "react";
import { createPortal } from "react-dom";
import { formatDate, t } from "../i18n";
import type { CalendarEntry } from "../lib/todo-calendar";
import { TODO_STATUS_INFO } from "../lib/todos";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { placeMenu, useEscapeClose } from "../ui/overlay";

/** Picks up an entry to drag it (TodoCalendar's useDrag). */
export type DragStart = (e: CalendarEntry, ev: ReactPointerEvent<HTMLElement>) => void;
/** Marks an entry's to-do done, or open again once done (the list's own completion, with Undo in its toast). */
export type TickEntry = (e: CalendarEntry) => void;

/** A time of day in the page's language: "18:00", "6:00 PM". */
export const clock = (ms: number) => formatDate(ms, { hour: "numeric", minute: "2-digit" });

export function formatMonthDay(ms: number): string {
  return formatDate(ms, { month: "short", day: "numeric" });
}

/** An entry's dot (the month's Compact style): its state's color, red once overdue (before the state). */
export function dotColor(e: CalendarEntry): string {
  if (e.overdue) return "bg-red";
  switch (e.tone ?? TODO_STATUS_INFO[e.status].tone) {
    case "red":
      return "bg-red";
    case "green":
      return "bg-green";
    case "amber":
      return "bg-orange";
    case "attention":
      return "bg-attention";
    default:
      return "bg-ink-3";
  }
}

function timeText(e: CalendarEntry): string {
  const at = clock(e.start);
  return e.overdue ? t("todos.calendar_was_due", { when: at }) : at;
}

/** What a screen reader says for an entry: its title, its state and when. */
export function spoken(e: CalendarEntry): string {
  return [e.title, e.statusLabel, e.allDay ? t("todos.calendar_all_day") : timeText(e)].join(", ");
}

/** The tick ring: open (red once overdue), or filled with a check once done. With onTick it is the to-do's checkbox,
 * read as the list's ("<title>", done or not); without it (a ghost being dragged) only drawn. */
export function Tick({ e, onTick }: { e: CalendarEntry; onTick?: TickEntry }) {
  const ring = (
    <span
      aria-hidden
      className={cx(
        "flex size-3 shrink-0 items-center justify-center rounded-full border-[1.5px] transition-colors",
        e.done ? "border-ink-3 bg-ink-3 text-surface" : e.overdue ? "border-red" : "border-ink-3",
        !onTick && !e.done && "text-transparent",
      )}
    >
      <Icon name="check" size={8} stroke={3} />
    </span>
  );
  if (!onTick) return ring;
  return (
    <button
      type="button"
      role="checkbox"
      aria-checked={e.done}
      aria-label={e.title}
      title={e.done ? t("todos.reopen_todo") : t("todos.complete_todo")}
      data-testid="todo-calendar-tick"
      data-todo-id={e.todoId}
      onPointerDown={(ev) => ev.stopPropagation()}
      onClick={(ev) => {
        ev.stopPropagation();
        onTick(e);
      }}
      // a few px round the ring take the click too; open, the ring shows its check under the pointer
      className={cx("touch-hit -m-1 flex shrink-0 items-center justify-center p-1", !e.done && "text-transparent hover:text-accent-ink")}
    >
      {ring}
    </button>
  );
}

/** A to-do as one line in a day of the month or the All day row: its tick, its title (red once overdue), its flag, and
 * in the month its time at the end. A ghost is where a dragged one would land. */
export function EntryLine({
  e,
  onOpen,
  onTick,
  time,
  onDrag,
  moving,
  ghost,
}: {
  e: CalendarEntry;
  onOpen: (id: string) => void;
  onTick?: TickEntry;
  time?: boolean;
  onDrag?: DragStart;
  moving?: boolean;
  ghost?: boolean;
}) {
  return (
    <div
      aria-hidden={ghost || undefined}
      className={cx(
        "flex h-5 min-w-0 shrink-0 items-center gap-1.5 rounded-chip px-1 hover:bg-hover",
        e.done && "opacity-50",
        moving && "opacity-30",
        ghost && "pointer-events-none bg-surface shadow-card ring-2 ring-accent",
      )}
    >
      <Tick e={e} onTick={ghost ? undefined : onTick} />
      <button
        type="button"
        data-testid={ghost ? "todo-calendar-drop" : "todo-calendar-entry"}
        data-todo-id={e.todoId}
        aria-label={spoken(e)}
        tabIndex={ghost ? -1 : undefined}
        onPointerDown={onDrag && ((ev) => onDrag(e, ev))}
        onClick={(ev) => {
          ev.stopPropagation();
          onOpen(e.todoId);
        }}
        className="flex h-full min-w-0 flex-1 items-center gap-1 text-left text-submeta select-none [-webkit-touch-callout:none]"
      >
        <span className={cx("min-w-0 flex-1 truncate", e.overdue ? "text-red" : "text-ink", e.done && "line-through")}>{e.title}</span>
        {e.high && <Icon name="flag" size={10} className="shrink-0 text-orange" />}
        {time && !e.allDay && <span className="shrink-0 text-ink-3 tabular-nums">{clock(e.start)}</span>}
      </button>
    </div>
  );
}

/** A to-do's line on the time axis, its top edge at its due moment, half an hour high: the tick, the title with its
 * flag and at the end one thing, "Overdue" in red. Folded (`more`), it stands for the lines it would overlap: it says
 * "and N more" and a click lists them all (onFold); dragged, it moves its own to-do. */
export function AxisLine({
  e,
  more,
  onOpen,
  onFold,
  onTick,
  onDrag,
  selected,
  moving,
  top,
  height,
  folded,
}: {
  e: CalendarEntry;
  more: number;
  onOpen: (id: string) => void;
  onFold: (anchor: HTMLElement) => void;
  onTick?: TickEntry;
  onDrag?: DragStart;
  selected: boolean;
  moving?: boolean;
  /** Where it sits on its day's column, in px. */
  top: number;
  height: number;
  /** The to-dos it stands for once folded (theirs is the focus back from one opened from its list). */
  folded?: readonly CalendarEntry[];
}) {
  return (
    <div
      className={cx("absolute flex min-w-0 items-center gap-1.5 rounded-chip bg-field px-1.5 hover:bg-hover", e.done && !more && "opacity-50", selected && "ring-2 ring-accent", moving && "opacity-30")}
      style={{ top, height, left: 2, right: 2 }}
    >
      <Tick e={e} onTick={onTick} />
      <button
        type="button"
        data-testid={more ? "todo-calendar-fold" : "todo-calendar-entry"}
        data-todo-id={e.todoId}
        data-todo-ids={more ? folded?.map((f) => f.todoId).join(" ") : undefined}
        aria-label={more ? `${spoken(e)}, ${t("todos.calendar_and_more", { count: more })}` : spoken(e)}
        aria-haspopup={more ? "dialog" : undefined}
        onPointerDown={onDrag && ((ev) => onDrag(e, ev))}
        onClick={(ev) => {
          ev.stopPropagation();
          if (more) onFold(ev.currentTarget);
          else onOpen(e.todoId);
        }}
        className="flex h-full min-w-0 flex-1 items-center gap-1 text-left text-submeta select-none [-webkit-touch-callout:none]"
      >
        <span className={cx("min-w-0 truncate text-ink", e.done && "line-through")}>{e.title}</span>
        {e.high && <Icon name="flag" size={10} className="shrink-0 text-orange" />}
        <span className="flex-1" />
        {more ? (
          <span className="shrink-0 text-ink-3">{t("todos.calendar_and_more", { count: more })}</span>
        ) : (
          e.overdue && <span className="shrink-0 text-red">{t("todos.calendar_overdue")}</span>
        )}
      </button>
    </div>
  );
}

/** The width of the popover that lists folded to-dos, in px. */
const FOLD_W = 264;

/** The to-dos folded into one line ("and N more", "N more"), listed over the page under it: each with its tick, a click
 * opens it. A press elsewhere, Escape or a scroll puts it away; the focus goes back to the line. */
export function FoldPopover({
  anchor,
  title,
  entries,
  onOpen,
  onTick,
  onClose,
}: {
  anchor: HTMLElement;
  title: string;
  entries: CalendarEntry[];
  onOpen: (id: string) => void;
  onTick?: TickEntry;
  onClose: () => void;
}) {
  const box = useRef<HTMLDivElement>(null);
  const [place, setPlace] = useState<{ left: number; top: number } | null>(null);
  const close = useRef(onClose);
  useLayoutEffect(() => {
    close.current = onClose;
  });
  useEscapeClose(true, onClose);
  useLayoutEffect(() => {
    if (!box.current) return;
    const { left, top } = placeMenu(anchor.getBoundingClientRect(), box.current.offsetHeight, { width: FOLD_W, align: "left", side: "bottom", screenW: innerWidth, screenH: innerHeight, gap: 4 });
    setPlace({ left, top });
  }, [anchor, entries.length]);
  useEffect(() => {
    const down = (e: PointerEvent) => {
      const at = e.target as Node;
      if (!box.current?.contains(at) && !anchor.contains(at)) close.current();
    };
    // the axis scrolling under it would leave it behind
    const away = (e: Event) => {
      if (!box.current?.contains(e.target as Node)) close.current();
    };
    addEventListener("pointerdown", down, true);
    addEventListener("scroll", away, true);
    box.current?.querySelector<HTMLElement>('[data-testid="todo-calendar-entry"]')?.focus({ preventScroll: true });
    const el = box.current;
    return () => {
      removeEventListener("pointerdown", down, true);
      removeEventListener("scroll", away, true);
      const active = document.activeElement;
      if (anchor.isConnected && (!active || active === document.body || el?.contains(active))) anchor.focus({ preventScroll: true });
    };
  }, [anchor]);
  return createPortal(
    <div
      ref={box}
      role="dialog"
      aria-label={title}
      data-calendar-popover=""
      data-testid="todo-calendar-fold-list"
      className="fixed z-50 rounded-card bg-surface p-1 shadow-overlay"
      style={{ left: place?.left ?? -9999, top: place?.top ?? -9999, width: FOLD_W }}
    >
      <div className="px-2 pt-1 pb-0.5 text-submeta text-ink-3">{title}</div>
      {entries.map((e) => (
        <div key={e.id} className={cx("flex h-8 min-w-0 items-center gap-2 rounded-[10px] px-2 hover:bg-hover", e.done && "opacity-50")}>
          <Tick e={e} onTick={onTick} />
          <button
            type="button"
            data-testid="todo-calendar-entry"
            data-todo-id={e.todoId}
            aria-label={spoken(e)}
            onClick={() => {
              onClose();
              onOpen(e.todoId);
            }}
            className="flex h-full min-w-0 flex-1 items-center gap-1.5 text-left text-label"
          >
            <span className={cx("min-w-0 truncate", e.overdue ? "text-red" : "text-ink", e.done && "line-through")}>{e.title}</span>
            {e.high && <Icon name="flag" size={11} className="shrink-0 text-orange" />}
            <span className="flex-1" />
            {!e.allDay && <span className={cx("shrink-0 tabular-nums", e.overdue ? "text-red" : "text-ink-3")}>{clock(e.start)}</span>}
          </button>
        </div>
      ))}
    </div>,
    document.body,
  );
}
