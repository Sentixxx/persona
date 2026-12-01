// The to-dos as a calendar (#2029, docs/assistant/todos.md "Calendar"): a day, a week, a month or a year of those with a
// due date, drawn as the iPhone's after Apple's Calendar (#18857): a to-do is one line with its tick (a click marks it
// done, or open again, with Undo), red once overdue, faded once done. Clicking one opens it, clicking the empty axis
// makes a new one due there; those without a due date are counted under it, a click from the list. The page (Todos.tsx)
// keeps the mode and the day in the address. A to-do can be dragged to another time or day (#2045, useDrag below),
// saved at once. What goes where: lib/todo-calendar.ts; the lines and the popover: TodoCalendarParts.tsx; the month and
// the year: TodoCalendarMonth.tsx.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type RefObject } from "react";
import { currentLanguage, t } from "../i18n";
import { repoGatePRLook } from "../features/todos/repo-gate";
import { useTodoPreference } from "../features/todos/preferences";
import { lunarDay } from "../lib/calendar-lunar";
import {
  MORNING,
  calendarDays,
  calendarEntries,
  calendarHeading,
  calendarRange,
  dropOnAxis,
  dropOnDay,
  dropPatch,
  entriesOn,
  firstHour,
  fitDay,
  foldRows,
  minutesInto,
  movedTodo,
  sameDay,
  slotAt,
  startOfDay,
  stepAnchor,
  undatedCount,
  weekdayNames,
  weekendDays,
  weekStartDay,
  type CalendarDrop,
  type CalendarEntry,
  type CalendarMode,
  type DuePatch,
} from "../lib/todo-calendar";
import { here } from "../lib/hubs";
import { getState } from "../lib/store";
import { downloadDeadlines } from "../lib/todo-calendar-export";
import type { SessionLookup, Todo } from "../lib/todos";
import { PHONE, useMedia } from "../lib/viewport";
import { Menu, cx, useMenu, useNow, type MenuItem } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { Segmented } from "./assistant/parts";
import { DayFigure, Month, Year, type MonthStyle } from "./TodoCalendarMonth";
import { AxisLine, EntryLine, FoldPopover, clock, formatMonthDay, type DragStart, type TickEntry } from "./TodoCalendarParts";

/** An hour on the axis, in px: a to-do's line (ROW px high) takes half of one. */
const HOUR = 48;
const ROW = HOUR / 2;
const ROW_MINUTES = (ROW / HOUR) * 60;
const GUTTER = 60;
/** Room the axis opens with above its first hour: that hour's label sits across its line and would be cut. */
const LABEL_ROOM = HOUR / 4;
/** Lines a day's All day row shows: its to-dos, or one fewer and "N more". */
const ALL_DAY_LINES = 2;

/** A touch drags after this long held still (before it, a swipe scrolls and turns pages); a mouse after MOVE_SLOP px. */
const HOLD_MS = 350;
const MOVE_SLOP = 5;
/** Within this many px of the axis's top or bottom edge, a drag scrolls it. */
const EDGE = 32;

/** The calendar's choices kept per device (#18857): the month's style, and the Chinese calendar's days in Simplified
 *  Chinese (on unless turned off). */
const MONTH_STYLE_KEY = "persona.todos.calendar.monthStyle";
const LUNAR_KEY = "persona.todos.calendar.lunar";
const readStyle = (v: string | null): MonthStyle => (v === "compact" ? "compact" : "stacked");
const readLunar = (v: string | null) => (v === "0" ? "0" : "1");

/** Where a new to-do made on the calendar is due: at `at`, or all day on `day` without it. */
export interface CalendarSlot {
  day: number;
  at?: number;
}

/** The to-dos folded into one line, listed in a popover under it (FoldPopover). */
interface Fold {
  anchor: HTMLElement;
  title: string;
  ids: string[];
}

/** A day's head over the axis: its weekday, its figure (today's red disc) and the Chinese calendar's day. */
function DayHead({ day, name, now, weekend, lunar, onPick }: { day: number; name: string; now: number; weekend: boolean; lunar: boolean; onPick?: () => void }) {
  const inner = (
    <>
      <span className={cx("text-label", weekend ? "text-ink-3" : "text-ink-2")}>{name}</span>
      <DayFigure day={day} now={now} weekend={weekend} />
      {lunar && <span className="min-w-0 truncate text-submeta text-ink-3">{lunarDay(day)}</span>}
    </>
  );
  const cls = "flex min-w-0 items-center justify-center gap-1.5 border-l border-line px-1.5 py-1.5";
  return onPick ? (
    <button type="button" data-testid="todo-calendar-day-header" onClick={onPick} className={cx(cls, "hover:bg-hover")}>
      {inner}
    </button>
  ) : (
    <div data-testid="todo-calendar-day-header" className={cls}>
      {inner}
    </div>
  );
}

/** A day or a week on a time axis: the days' heads, the All day row (two lines a day, else one and "N more"), then the
 * hours, each to-do a line at its due moment, those that would overlap folded into the first ("and N more", a click
 * lists them). The moment is a red line on today with its time in a red capsule, faint across the week's other days.
 * Clicking the empty axis offers a new to-do due there. */
function Axis({
  days,
  entries,
  now,
  weekend,
  lunar,
  selectedId,
  onOpen,
  onTick,
  onAdd,
  onPickDay,
  onFold,
  drag,
  onDrag,
}: {
  days: number[];
  entries: CalendarEntry[];
  now: number;
  weekend: readonly number[];
  lunar: boolean;
  selectedId?: string;
  onOpen: (id: string) => void;
  onTick?: TickEntry;
  onAdd: (slot: CalendarSlot) => void;
  onPickDay: (day: number) => void;
  onFold: (fold: Fold) => void;
  drag: Dragging | null;
  onDrag?: DragStart;
}) {
  const scroller = useRef<HTMLDivElement>(null);
  const names = weekdayNames(new Date(days[0]).getDay(), false);
  const timed = entries.filter((e) => !e.allDay);
  const today = days.find((d) => sameDay(d, now));
  const isWeekend = (d: number) => days.length > 1 && weekend.includes(new Date(d).getDay());
  // Open where the day's to-dos and the moment are in sight; again whenever the days change.
  const start = firstHour(days, timed, now);
  useLayoutEffect(() => {
    if (scroller.current) scroller.current.scrollTop = Math.max(0, start * HOUR - LABEL_ROOM);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [days[0], days.length]);
  const cols = { gridTemplateColumns: `${GUTTER}px repeat(${days.length}, minmax(0, 1fr))` };
  // the moment's height on the clock: on today's column, and faint across the week's other days
  const nowY = today !== undefined ? (minutesInto(now, today) / 60) * HOUR : undefined;

  return (
    <div className="flex h-full flex-col" data-testid="todo-calendar-axis">
      <div className="grid shrink-0 border-b border-line" style={cols}>
        <span />
        {days.map((d, i) => (
          <DayHead key={d} day={d} name={names[i]} now={now} weekend={isWeekend(d)} lunar={lunar} onPick={days.length > 1 ? () => onPickDay(d) : undefined} />
        ))}
      </div>
      <div className="grid shrink-0 border-b border-line-strong" style={cols}>
        <span className="pt-1.5 pr-2 text-right text-submeta text-ink-3">{t("todos.calendar_all_day")}</span>
        {days.map((d) => {
          const target = drag?.drop && drag.drop.at === undefined && sameDay(drag.drop.day, d);
          const dayLabel = formatMonthDay(d);
          const allDay = entriesOn(d, entries).filter((e) => e.allDay);
          const fit = fitDay(allDay, ALL_DAY_LINES);
          return (
            <div
              key={d}
              role="button"
              tabIndex={0}
              aria-label={t("todos.v2_calendar_add_all_day", { day: dayLabel })}
              data-testid="todo-calendar-all-day"
              data-drop="all-day"
              data-day={d}
              onClick={() => onAdd({ day: d })}
              onKeyDown={(ev) => {
                if (ev.target !== ev.currentTarget || (ev.key !== "Enter" && ev.key !== " ")) return;
                ev.preventDefault();
                onAdd({ day: d });
              }}
              className={cx(
                "flex min-h-7 min-w-0 cursor-cell flex-col gap-px border-l border-line p-1 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent",
                isWeekend(d) && "bg-inset",
                target && "bg-accent/10",
              )}
            >
              {fit.shown.map((e) => (
                <EntryLine key={e.id} e={e} onOpen={onOpen} onTick={onTick} onDrag={onDrag} moving={drag?.entry.id === e.id} />
              ))}
              {fit.more > 0 && (
                <button
                  type="button"
                  data-testid="todo-calendar-more"
                  aria-haspopup="dialog"
                  onClick={(ev) => {
                    ev.stopPropagation();
                    onFold({ anchor: ev.currentTarget, title: `${formatMonthDay(d)} · ${t("todos.calendar_all_day")}`, ids: allDay.map((e) => e.id) });
                  }}
                  className="truncate rounded-chip px-1 text-left text-submeta text-ink-3 hover:bg-hover hover:text-ink"
                >
                  {t("todos.calendar_more", { count: fit.more })}
                </button>
              )}
              {target && <EntryLine e={drag.entry} onOpen={() => {}} ghost />}
            </div>
          );
        })}
      </div>
      <div ref={scroller} data-drop-scroll className="relative min-h-0 flex-1 overflow-y-auto">
        <div className="relative grid" style={{ ...cols, height: 24 * HOUR }}>
          <div className="relative">
            {Array.from({ length: 23 }, (_, i) => i + 1)
              .filter((h) => nowY === undefined || Math.abs(h * HOUR - nowY) > HOUR / 3)
              .map((h) => (
                <span key={h} className="absolute right-2 -translate-y-1/2 text-submeta whitespace-nowrap text-ink-3 tabular-nums" style={{ top: h * HOUR }}>
                  {clock(new Date(2023, 0, 1, h).getTime())}
                </span>
              ))}
            {nowY !== undefined && (
              <span data-testid="todo-calendar-now-time" className="absolute right-1 z-10 -translate-y-1/2 rounded-full bg-danger-fill px-1.5 text-submeta font-semibold whitespace-nowrap text-white tabular-nums" style={{ top: nowY }}>
                {clock(now)}
              </span>
            )}
          </div>
          {days.map((d) => {
            const dayLabel = formatMonthDay(d);
            return (
              <div
                key={d}
                role="button"
                tabIndex={0}
                aria-label={t("todos.v2_calendar_add_on_day", { day: dayLabel })}
                data-testid="todo-calendar-column"
                data-drop="axis"
                data-day={d}
                className={cx("relative cursor-cell border-l border-line focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent", isWeekend(d) && "bg-inset")}
                style={{ backgroundImage: `repeating-linear-gradient(to bottom, var(--line) 0 1px, transparent 1px ${HOUR}px)` }}
                onClick={(ev) => {
                  const box = ev.currentTarget.getBoundingClientRect();
                  onAdd({ day: d, at: slotAt(d, ((ev.clientY - box.top) / HOUR) * 60) });
                }}
                onKeyDown={(ev) => {
                  if (ev.target !== ev.currentTarget || (ev.key !== "Enter" && ev.key !== " ")) return;
                  ev.preventDefault();
                  onAdd({ day: d, at: slotAt(d, MORNING * 60) });
                }}
              >
                {foldRows(entriesOn(d, timed), ROW_MINUTES).map(({ entry: e, folded }) => (
                  <AxisLine
                    key={e.id}
                    e={e}
                    more={folded.length - 1}
                    folded={folded}
                    top={(minutesInto(e.start, d) / 60) * HOUR + 1}
                    height={ROW - 2}
                    onOpen={onOpen}
                    onTick={onTick}
                    onFold={(anchor) => onFold({ anchor, title: `${formatMonthDay(d)} ${clock(e.start)}`, ids: folded.map((f) => f.id) })}
                    onDrag={onDrag}
                    selected={folded.some((f) => f.todoId === selectedId)}
                    moving={drag?.entry.id === e.id}
                  />
                ))}
                {drag?.drop?.at !== undefined && sameDay(drag.drop.day, d) && <DropLine e={drag.entry} at={drag.drop.at} day={d} />}
                {nowY !== undefined && (
                  <div
                    aria-hidden
                    data-testid={sameDay(d, now) ? "todo-calendar-now" : undefined}
                    className={cx("pointer-events-none absolute right-0 left-0 -translate-y-1/2 bg-danger-fill", !sameDay(d, now) && "opacity-50")}
                    style={{ top: nowY, height: sameDay(d, now) ? 1.5 : 1 }}
                  >
                    {sameDay(d, now) && <span className="absolute -left-1 size-2 rounded-full bg-danger-fill" style={{ top: -3.25 }} />}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}

/** Where a dragged to-do would land on the axis, and the time it would be due. */
function DropLine({ e, at, day }: { e: CalendarEntry; at: number; day: number }) {
  const top = (minutesInto(at, day) / 60) * HOUR;
  return (
    <div
      data-testid="todo-calendar-drop"
      aria-hidden
      className="pointer-events-none absolute z-10 flex items-center gap-1.5 rounded-chip bg-surface px-1.5 text-submeta shadow-card ring-2 ring-accent"
      style={{ top: top + 1, height: ROW - 2, left: 2, right: 2 }}
    >
      <span className="min-w-0 truncate text-ink">{e.title}</span>
      <span className="flex-1" />
      <span data-testid="todo-calendar-drop-time" className="shrink-0 font-semibold text-accent-ink tabular-nums">
        {clock(at)}
      </span>
    </div>
  );
}

/** A to-do being dragged (#2045), and where it would land now (none: nowhere it can go). */
interface Dragging {
  entry: CalendarEntry;
  drop?: CalendarDrop;
}

/** Where entry would land with the pointer at x, y: on an axis column its top edge `grab` px above the pointer (it
 * stays where it was picked up), on a day's All day row all day, on a day of the month at the same time. */
function dropAt(entry: CalendarEntry, x: number, y: number, grab: number): CalendarDrop | undefined {
  const el = document.elementFromPoint(x, y)?.closest<HTMLElement>("[data-drop]");
  const day = Number(el?.dataset.day);
  if (!el || !Number.isFinite(day)) return undefined;
  switch (el.dataset.drop) {
    case "axis":
      return dropOnAxis(day, ((y - grab - el.getBoundingClientRect().top) / HOUR) * 60);
    case "all-day":
      return dropOnDay(entry, day, true);
    case "month":
      return dropOnDay(entry, day);
  }
  return undefined;
}

/** The click a drag ends with (on the entry, or the axis under it) neither opens the to-do nor makes a new one. */
function swallowNextClick() {
  const stop = (e: MouseEvent) => {
    e.stopPropagation();
    e.preventDefault();
  };
  window.addEventListener("click", stop, { capture: true, once: true });
  setTimeout(() => window.removeEventListener("click", stop, { capture: true }), 0);
}

/** Dragging an entry to another time or day: a mouse once it moves a few px (a click still opens the to-do), a touch
 * once it is held still (a swipe still scrolls and turns pages). The axis scrolls when the pointer nears its edge;
 * Escape puts it back; letting go where it can land calls onDrop. */
function useDrag(root: RefObject<HTMLElement | null>, onDrop: (entry: CalendarEntry, drop: CalendarDrop) => void) {
  const [dragging, setDragging] = useState<Dragging | null>(null);
  const start = useCallback<DragStart>(
    (entry, ev) => {
      if (ev.button !== 0 || ev.ctrlKey || ev.metaKey || ev.shiftKey || ev.altKey) return;
      const el = ev.currentTarget;
      const id = ev.pointerId;
      const x0 = ev.clientX;
      const y0 = ev.clientY;
      const grab = y0 - el.getBoundingClientRect().top;
      const touch = ev.pointerType === "touch";
      let active = false;
      let cancelled = false;
      let current: Dragging | null = null;
      const show = (d: Dragging | null) => {
        current = d;
        setDragging(d);
      };
      const begin = () => {
        active = true;
        try {
          el.setPointerCapture(id);
        } catch {
          // the pointer is gone already: its up or cancel ends this
        }
        show({ entry });
      };
      const hold = touch ? setTimeout(begin, HOLD_MS) : undefined;
      const scroll = (y: number) => {
        const box = root.current?.querySelector<HTMLElement>("[data-drop-scroll]");
        if (!box) return;
        const r = box.getBoundingClientRect();
        if (y < r.top + EDGE) box.scrollTop -= EDGE / 2;
        else if (y > r.bottom - EDGE) box.scrollTop += EDGE / 2;
      };
      const move = (e: PointerEvent) => {
        if (e.pointerId !== id || cancelled) return;
        if (!active) {
          if (Math.hypot(e.clientX - x0, e.clientY - y0) <= MOVE_SLOP) return;
          if (touch) return end(); // moved before the hold: a swipe, the page's to scroll
          begin();
        }
        scroll(e.clientY);
        show({ entry, drop: dropAt(entry, e.clientX, e.clientY, grab) });
      };
      // once held, a touch moves the to-do, not the page
      const still = (e: TouchEvent) => {
        if (active) e.preventDefault();
      };
      const up = (e: PointerEvent) => {
        if (e.pointerId !== id) return;
        const drop = current?.drop;
        end();
        if (!active) return;
        swallowNextClick();
        if (!cancelled && drop) onDrop(entry, drop);
      };
      const lost = (e: PointerEvent) => {
        if (e.pointerId === id) end();
      };
      const key = (e: KeyboardEvent) => {
        if (e.key !== "Escape" || !active || cancelled) return;
        e.preventDefault();
        e.stopPropagation();
        cancelled = true;
        show(null);
      };
      const menu = (e: Event) => {
        if (active) e.preventDefault();
      };
      function end() {
        clearTimeout(hold);
        window.removeEventListener("pointermove", move);
        window.removeEventListener("pointerup", up);
        window.removeEventListener("pointercancel", lost);
        window.removeEventListener("keydown", key, true);
        window.removeEventListener("touchmove", still);
        window.removeEventListener("contextmenu", menu, true);
        if (current) show(null);
      }
      window.addEventListener("pointermove", move);
      window.addEventListener("pointerup", up);
      window.addEventListener("pointercancel", lost);
      window.addEventListener("keydown", key, true);
      window.addEventListener("touchmove", still, { passive: false });
      window.addEventListener("contextmenu", menu, true);
    },
    [root, onDrop],
  );
  return { dragging, start };
}

export function TodoCalendar({
  todos,
  lookup,
  mode,
  anchor,
  showDone,
  todosV2,
  selectedId,
  onMode,
  onAnchor,
  onShowDone,
  onOpen,
  onAdd,
  onShowList,
  onMove,
  onToggleDone,
}: {
  todos: readonly Todo[];
  lookup: SessionLookup;
  mode: CalendarMode;
  anchor: number;
  showDone: boolean;
  todosV2?: boolean;
  selectedId?: string;
  onMode: (mode: CalendarMode, day?: number) => void;
  onAnchor: (day: number) => void;
  onShowDone: (on: boolean) => void;
  onOpen: (id: string) => void;
  onAdd: (slot: CalendarSlot) => void;
  onShowList: () => void;
  /** Saves a to-do dragged to another time or day (#2045); resolves once saved, or failed (said by the page). Without
   * it nothing is dragged. */
  onMove?: (id: string, patch: DuePatch) => Promise<unknown>;
  /** The list's completion (#18857): marks a to-do done (`done` true) or open again, with Undo in its toast. Without it
   * the ticks are only drawn. */
  onToggleDone?: (todo: Todo, done: boolean) => void;
}) {
  const phone = useMedia(PHONE);
  const now = useNow(60_000);
  const first = useMemo(() => weekStartDay(), []);
  const weekend = useMemo(() => weekendDays(), []);
  const [monthStyle, setMonthStyle] = useTodoPreference(MONTH_STYLE_KEY, readStyle);
  const [lunarPref, setLunarPref] = useTodoPreference(LUNAR_KEY, readLunar);
  // The Chinese calendar's days are offered in Simplified Chinese only, as on iOS.
  const lunarOffered = currentLanguage() === "zh-Hans";
  const lunar = lunarOffered && lunarPref === "1";
  // A phone's width has no room for seven columns: its week is the day.
  const shown: CalendarMode = phone && mode === "week" ? "day" : mode;
  const [from, to] = calendarRange(shown, anchor, first);
  // A to-do dropped somewhere is drawn there at once, and back where it was if saving it fails.
  const [moves, setMoves] = useState<Record<string, DuePatch>>({});
  const shownTodos = useMemo(() => (Object.keys(moves).length ? todos.map((td) => (moves[td.id] ? movedTodo(td, moves[td.id]) : td)) : todos), [todos, moves]);
  const entries = useMemo(
    () => calendarEntries(shownTodos, { lookup, showDone, from, to, now, repoGateLook: todosV2 ? repoGatePRLook : undefined }),
    [shownTodos, lookup, showDone, from, to, now, todosV2],
  );
  const download = () => {
    const hub = getState().mesh.find(h => h.self)?.hub_id || here();
    downloadDeadlines(entries, from, hub);
  };
  const drop = useCallback(
    async (entry: CalendarEntry, at: CalendarDrop) => {
      const patch = dropPatch(entry, at);
      if (!patch || !onMove) return;
      setMoves((m) => ({ ...m, [entry.todoId]: patch }));
      try {
        await onMove(entry.todoId, patch);
      } finally {
        setMoves(({ [entry.todoId]: _done, ...rest }) => rest);
      }
    },
    [onMove],
  );
  const tick = useMemo<TickEntry | undefined>(
    () =>
      onToggleDone &&
      ((e) => {
        const todo = todos.find((td) => td.id === e.todoId && td.manager === e.manager) ?? todos.find((td) => td.id === e.todoId);
        if (todo) onToggleDone(todo, !e.done);
      }),
    [todos, onToggleDone],
  );
  const root = useRef<HTMLDivElement>(null);
  const { dragging, start: startDrag } = useDrag(root, drop);
  const onDrag = onMove ? startDrag : undefined;
  const undated = useMemo(() => undatedCount(todos, now), [todos, now]);
  const step = useCallback((n: number) => onAnchor(stepAnchor(anchor, shown, n)), [anchor, shown, onAnchor]);
  const menu = useMenu();
  const [fold, setFold] = useState<Fold | null>(null);
  const folded = fold ? fold.ids.flatMap((id) => entries.filter((e) => e.id === id)) : [];
  // the page turned, or the last of them went (ticked while Show done is off): nothing left to list
  useEffect(() => {
    if (fold && (!fold.anchor.isConnected || !folded.length)) setFold(null);
  }, [fold, folded.length]);

  // ← → turn the page and T comes back to today, while nothing is being typed.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement | null;
      if (e.metaKey || e.ctrlKey || e.altKey || (el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName) || el.closest?.("[data-calendar-popover], [role=menu]")))) return;
      if (e.key === "ArrowLeft") step(-1);
      else if (e.key === "ArrowRight") step(1);
      else if (e.key === "t" || e.key === "T") onAnchor(startOfDay(Date.now()));
      else return;
      e.preventDefault();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [step, onAnchor]);

  const modes: CalendarMode[] = phone ? ["day", "month", "year"] : ["day", "week", "month", "year"];
  const modeName: Record<CalendarMode, string> = { day: t("todos.calendar_day"), week: t("todos.calendar_week"), month: t("todos.calendar_month"), year: t("todos.calendar_year") };
  const heading = calendarHeading(shown, anchor);
  const styleName: Record<MonthStyle, string> = { stacked: t("todos.calendar_style_stacked"), compact: t("todos.calendar_style_compact") };
  const items: MenuItem[] = [
    {
      key: "style",
      label: t("todos.calendar_month_style"),
      hint: styleName[monthStyle],
      onSelect: () => {},
      children: (["stacked", "compact"] as const).map((v) => ({ key: v, label: styleName[v], radio: true, checked: monthStyle === v, onSelect: () => setMonthStyle(v) })),
    },
    { key: "done", label: t("todos.calendar_show_done"), checked: showDone, onSelect: () => onShowDone(!showDone) },
    ...(lunarOffered ? [{ key: "lunar", label: t("todos.calendar_lunar"), checked: lunar, onSelect: () => setLunarPref(lunar ? "0" : "1") }] : []),
    { key: "ics", label: t("todos.calendar_download"), hint: ".ics", disabled: !entries.length, divider: true, onSelect: download },
  ];

  return (
    <div ref={root} className={cx("flex min-h-0 flex-1 flex-col", dragging && "cursor-grabbing select-none")} data-testid="todo-calendar" data-mode={shown} data-dragging={dragging ? "" : undefined}>
      <div className="flex shrink-0 flex-wrap items-center gap-2 px-3 py-3 sm:px-6">
        <h2 data-testid="todo-calendar-title" className="mr-auto min-w-0 truncate pl-1 text-xl text-ink">
          {heading.month && <span className="font-bold">{heading.month}</span>}
          {heading.month && " "}
          <span className={heading.month ? "text-ink-3" : "font-bold"}>{heading.year}</span>
        </h2>
        <div className="flex items-center gap-2">
          <Segmented label={t("todos.calendar_mode")} value={shown} options={modes.map((v) => ({ v, label: modeName[v] }))} onChange={(v) => onMode(v)} compact />
          <div className="flex h-8 shrink-0 items-center rounded-control bg-surface shadow-btn">
            <button type="button" onClick={() => step(-1)} aria-label={t("todos.calendar_previous")} title={t("todos.calendar_previous")} className="touch-hit flex h-full items-center px-2 text-ink-2 hover:text-ink">
              <Icon name="chevronLeft" size={14} />
            </button>
            <button type="button" data-testid="todo-calendar-today" onClick={() => onAnchor(startOfDay(Date.now()))} className="h-full px-1 text-tree-row font-medium text-ink">
              {t("todos.calendar_today")}
            </button>
            <button type="button" onClick={() => step(1)} aria-label={t("todos.calendar_next")} title={t("todos.calendar_next")} className="touch-hit flex h-full items-center px-2 text-ink-2 hover:text-ink">
              <Icon name="chevronRight" size={14} />
            </button>
          </div>
          <button
            type="button"
            data-testid="todo-calendar-menu"
            aria-label={t("todos.calendar_options")}
            title={t("todos.calendar_options")}
            aria-haspopup="menu"
            aria-expanded={Boolean(menu.anchor)}
            onClick={menu.open}
            className={cx("touch-hit flex size-8 shrink-0 items-center justify-center rounded-control hover:bg-hover hover:text-ink", menu.anchor ? "bg-hover text-ink" : "text-ink-2")}
          >
            <Icon name="more" size={16} />
          </button>
          {menu.anchor && <Menu items={items} anchor={menu.anchor} onClose={menu.close} align="right" width={240} />}
        </div>
      </div>
      <div className="mx-3 min-h-0 flex-1 overflow-hidden rounded-card bg-surface shadow-card sm:mx-6">
        {shown === "year" ? (
          <Year anchor={anchor} first={first} weekend={weekend} entries={entries} now={now} onPickMonth={(d) => onMode("month", d)} />
        ) : shown === "month" ? (
          <Month
            anchor={anchor}
            first={first}
            weekend={weekend}
            entries={entries}
            now={now}
            style={monthStyle}
            narrow={phone}
            lunar={lunar}
            onOpen={onOpen}
            onTick={tick}
            onPickDay={(d) => onMode("day", d)}
            drag={dragging}
            onDrag={onDrag}
          />
        ) : (
          <Axis
            days={shown === "day" ? [startOfDay(anchor)] : calendarDays("week", anchor, first)}
            entries={entries}
            now={now}
            weekend={weekend}
            lunar={lunar}
            selectedId={selectedId}
            onOpen={onOpen}
            onTick={tick}
            onAdd={onAdd}
            onPickDay={(d) => onMode("day", d)}
            onFold={setFold}
            drag={dragging}
            onDrag={onDrag}
          />
        )}
      </div>
      <div className="flex h-11 shrink-0 items-center gap-1.5 px-4 text-label text-ink-3 sm:px-7">
        {undated > 0 && (
          <>
            <span>{t("todos.calendar_undated", { count: undated })}</span>
            <span aria-hidden>·</span>
            <button type="button" data-testid="todo-calendar-undated" onClick={onShowList} className="text-accent-ink hover:underline">
              {t("todos.calendar_see_list")}
            </button>
          </>
        )}
      </div>
      {fold && folded.length > 0 && <FoldPopover anchor={fold.anchor} title={fold.title} entries={folded} onOpen={onOpen} onTick={tick} onClose={() => setFold(null)} />}
    </div>
  );
}
