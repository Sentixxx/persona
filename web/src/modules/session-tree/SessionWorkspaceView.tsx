// Unified, high-usability Session Tree + Kanban Board workspace component.
// Shared between Projects (/projects/:id) and SessionTree (/session-tree) so users
// never have to jump between two separate session management surfaces.
import { useMemo, useState, type DragEvent, type HTMLAttributes, type MouseEvent, type ReactNode } from "react";
import { t } from "../../i18n";
import { ago } from "../../lib/format";
import { href, navigate, onLinkClick, type Route } from "../../lib/router";
import type {
  KanbanColumnId,
  SessionTreeNode,
  SessionTreeState,
  SessionTreeView,
  WorkspaceMode,
} from "../../lib/session-tree-wire";
import { Button, cx, Dialog, type MenuItem } from "../../ui/atoms";
import { CodingAgentAvatar } from "../../ui/CodingAgentAvatar";
import { Icon } from "../../ui/icons";
import { SegmentedTrack } from "../../ui/Segmented";

export type WorkspaceSessionStatus =
  | "working"
  | "needs_you"
  | "in_review"
  | "unread"
  | "error"
  | "idle"
  | "history";

export interface UnifiedSessionItem {
  key: string;
  machineId: string;
  sessionId: string;
  title: string;
  subtitle?: string;
  route: Route | null;
  status: WorkspaceSessionStatus;
  active: boolean;
  activityAt?: string;
  linkedTodoId?: string;
  linkedTodoTitle?: string;
  dirtyWorktree?: boolean;
  locked?: boolean;
  sourceLabel?: string;
  sourceTooltip?: string;
  searchText: string;
  treeView?: SessionTreeView;
  children?: UnifiedSessionItem[];
  /** Git branch and engine (claude / codex / …) when the tree projection lacks them. */
  branch?: string;
  engine?: string;
  /** Row actions (the move menu); `stageItems` are the column moves it should offer as a submenu. */
  renderActions?: (opts?: { stageItems?: MenuItem[] }) => ReactNode;
}

type SessionFilter = "active" | "all" | "history";
export type WorkspaceViewMode = "tree" | "board";

const BOARD_COLUMNS: readonly { id: KanbanColumnId; labelKey: string }[] = [
  { id: "active", labelKey: "projects.sessions_col_active" },
  { id: "waiting", labelKey: "projects.sessions_col_waiting" },
  { id: "in_review", labelKey: "projects.sessions_col_in_review" },
  { id: "done", labelKey: "projects.sessions_col_done" },
];

/** The one badge shape in the workspace: a 1px hairline outline at rest, a soft tint only when it carries a status. */
export const CHIP_CLASS =
  "inline-flex h-[18px] min-w-0 max-w-full items-center gap-1 whitespace-nowrap rounded-chip px-1.5 text-[11px] font-medium leading-none";

export type ChipTone = "neutral" | "muted" | "accent" | "orange" | "red";

const CHIP_TONE: Record<ChipTone, string> = {
  neutral: "text-ink-2 shadow-hairline",
  muted: "text-ink-3 shadow-hairline",
  accent: "bg-accent-tint text-accent-ink",
  orange: "bg-orange-tint text-orange",
  red: "bg-red-tint text-red",
};

export function chipClass(tone: ChipTone = "neutral"): string {
  return cx(CHIP_CLASS, CHIP_TONE[tone]);
}

export function Chip({
  tone = "neutral",
  title,
  className,
  children,
}: {
  tone?: ChipTone;
  title?: string;
  className?: string;
  children: ReactNode;
}) {
  return (
    <span title={title} className={cx(chipClass(tone), className)}>
      {children}
    </span>
  );
}

export function statusDotClass(status: WorkspaceSessionStatus): string {
  switch (status) {
    case "working":
      return "bg-green";
    case "needs_you":
      return "bg-orange";
    case "in_review":
    case "unread":
      return "bg-accent";
    case "error":
      return "bg-red";
    case "idle":
      return "bg-ink-3/50";
    case "history":
      return "bg-transparent ring-1 ring-inset ring-ink-3/50";
  }
}

/** A calm 8px status dot; a working session breathes with a slow, soft halo (none under reduced motion). */
export function StatusDot({ status, className }: { status: WorkspaceSessionStatus; className?: string }) {
  return (
    <span className={cx("relative inline-flex size-2 shrink-0", className)} title={statusText(status)}>
      {status === "working" && (
        <span
          aria-hidden
          className="absolute -inset-[3px] animate-ping rounded-full bg-green/25 [animation-duration:2.4s] motion-reduce:hidden"
        />
      )}
      <span aria-hidden className={cx("relative inline-block size-2 rounded-full", statusDotClass(status))} />
    </span>
  );
}

function statusText(status: WorkspaceSessionStatus): string {
  return t(`projects.sessions_status_${status}`);
}

/** Statuses worth a labelled chip next to the title; the rest speak through the dot alone. */
export function attentionTone(status: WorkspaceSessionStatus): ChipTone | null {
  switch (status) {
    case "needs_you":
      return "orange";
    case "error":
      return "red";
    case "in_review":
    case "unread":
      return "accent";
    default:
      return null;
  }
}

function StatusChip({ status }: { status: WorkspaceSessionStatus }) {
  const tone = attentionTone(status);
  if (!tone) return null;
  return <Chip tone={tone}>{statusText(status)}</Chip>;
}

function kanbanColumnForItem(item: UnifiedSessionItem): KanbanColumnId {
  const col = item.treeView?.projection?.kanban_column;
  if (col === "active" || col === "waiting" || col === "in_review" || col === "done") return col;
  if (col === "archived") return "done";
  switch (item.status) {
    case "working":
      return "active";
    case "needs_you":
    case "error":
    case "unread":
    case "idle":
      return "waiting";
    case "in_review":
      return "in_review";
    case "history":
      return "done";
  }
}

function flattenItems(items: readonly UnifiedSessionItem[]): UnifiedSessionItem[] {
  const out: UnifiedSessionItem[] = [];
  const walk = (list: readonly UnifiedSessionItem[]) => {
    for (const item of list) {
      out.push(item);
      if (item.children?.length) walk(item.children);
    }
  };
  walk(items);
  return out;
}

function filterTreeItems(
  items: readonly UnifiedSessionItem[],
  filter: SessionFilter,
  query: string,
): UnifiedSessionItem[] {
  const out: UnifiedSessionItem[] = [];
  for (const item of items) {
    const filteredChildren = item.children?.length ? filterTreeItems(item.children, filter, query) : [];
    const matchesFilter =
      filter === "all" || (filter === "active" ? item.active : !item.active);
    const matchesQuery = !query || item.searchText.includes(query);
    if ((matchesFilter && matchesQuery) || filteredChildren.length > 0) {
      out.push(filteredChildren.length > 0 ? { ...item, children: filteredChildren } : { ...item, children: [] });
    }
  }
  return out;
}

function countDescendantNodes(item: UnifiedSessionItem): number {
  if (!item.children?.length) return 0;
  let total = item.children.length;
  for (const child of item.children) total += countDescendantNodes(child);
  return total;
}

/** A compact segmented control on the design system's sliding track. */
export function SegmentedChoice<T extends string>({
  label,
  value,
  options,
  onChange,
  className,
}: {
  label: string;
  value: T;
  options: readonly { id: T; label: ReactNode; title?: string }[];
  onChange: (next: T) => void;
  className?: string;
}) {
  return (
    <SegmentedTrack
      role="radiogroup"
      label={label}
      className={cx("inline-flex h-7 shrink-0 items-center rounded-control p-0.5 text-[12px]", className)}
      thumbClassName="rounded-[6px]"
    >
      {options.map((option) => {
        const selected = option.id === value;
        return (
          <button
            key={option.id}
            type="button"
            role="radio"
            aria-checked={selected}
            data-selected={selected}
            title={option.title}
            onClick={() => onChange(option.id)}
            className={cx(
              "relative z-[1] inline-flex h-6 items-center gap-1.5 whitespace-nowrap rounded-[6px] px-2.5 font-medium transition-colors",
              selected ? "text-ink" : "text-ink-3 hover:text-ink-2",
            )}
          >
            {option.label}
          </button>
        );
      })}
    </SegmentedTrack>
  );
}

/** A quiet, hairline-outlined action for a row's single next step ("Mark done", "Resume"). */
const STEP_BUTTON =
  "inline-flex h-6 shrink-0 items-center whitespace-nowrap rounded-[6px] px-2 text-[11.5px] font-medium text-ink-2 shadow-btn transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-accent";

function TodoChip({ id, title, className }: { id: string; title?: string; className?: string }) {
  return (
    <a
      href={href({ name: "todos", id })}
      onClick={(e) => onLinkClick(e, { name: "todos", id })}
      title={title || id}
      className={cx(chipClass("neutral"), "min-w-0 transition-colors hover:bg-hover hover:text-ink", className)}
    >
      <Icon name="todo" size={10} className="shrink-0" />
      <span className="truncate">{title || t("projects.sessions_todo_linked")}</span>
    </a>
  );
}

function SessionTitle({ item, className }: { item: UnifiedSessionItem; className: string }) {
  return item.route ? (
    <a
      href={href(item.route)}
      onClick={(e) => onLinkClick(e, item.route!)}
      draggable={false}
      title={item.title}
      className={cx(
        className,
        "rounded-[3px] decoration-ink-3/50 underline-offset-[3px] transition-colors hover:text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent",
      )}
    >
      {item.title}
    </a>
  ) : (
    <span title={item.title} className={className}>
      {item.title}
    </span>
  );
}

const TREE_INDENT = 20;

function TreeRow({
  item,
  depth,
  expanded,
  onToggleExpand,
  onSpawnChild,
  onMoveState,
}: {
  item: UnifiedSessionItem;
  depth: number;
  expanded: Record<string, boolean>;
  onToggleExpand: (key: string) => void;
  onSpawnChild?: (parent: SessionTreeNode, meta?: { title?: string; path?: string }) => void;
  onMoveState?: (node: SessionTreeNode, state: SessionTreeState) => void;
}) {
  const hasChildren = Boolean(item.children && item.children.length > 0);
  const isExpanded = expanded[item.key] ?? depth === 0;
  const descendantCount = countDescendantNodes(item);
  const node = item.treeView?.node;
  const guides = Math.min(depth, 4);

  const proj = item.treeView?.projection;
  const previewText = proj?.activity || proj?.preview || "";
  const agentName = proj?.agent || "";
  const modelName = proj?.raw_model || proj?.model || "";
  const branchName = proj?.branch || node?.workspace.branch || "";

  return (
    <>
      <div
        data-member-row={item.key}
        className="group relative flex items-start gap-2 pr-3 pl-2.5 transition-colors hover:bg-hover/50 focus-within:bg-hover/40"
      >
        {guides > 0 && (
          <span aria-hidden className="flex shrink-0 self-stretch">
            {Array.from({ length: guides }, (_, i) => (
              <span key={i} className="relative" style={{ width: TREE_INDENT }}>
                <span className="absolute inset-y-0 left-1/2 w-px bg-line" />
              </span>
            ))}
          </span>
        )}

        <div className="flex w-5 shrink-0 justify-center pt-[13px]">
          {hasChildren ? (
            <button
              type="button"
              onClick={() => onToggleExpand(item.key)}
              aria-expanded={isExpanded}
              aria-label={isExpanded ? t("projects.collapse_subtree") : t("projects.expand_subtree")}
              className="inline-flex size-5 items-center justify-center rounded-[5px] text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink"
            >
              <Icon
                name="chevronRight"
                size={12}
                className={cx("transition-transform duration-150 motion-reduce:transition-none", isExpanded && "rotate-90")}
              />
            </button>
          ) : (
            <span className="mt-1.5 inline-flex">
              <StatusDot status={item.status} />
            </span>
          )}
        </div>

        {agentName && (
          <div className="mt-2.5 shrink-0">
            <CodingAgentAvatar
              session={{ agent: agentName, model: modelName || undefined }}
              size={22}
              ring="surface"
              decorative
            />
          </div>
        )}

        <div className="min-w-0 flex-1 py-2.5">
          <div className="flex min-w-0 items-center gap-2">
            {hasChildren && <StatusDot status={item.status} />}
            <SessionTitle
              item={item}
              className="min-w-0 truncate text-[13.5px] font-medium tracking-[-0.01em] text-ink"
            />
            <StatusChip status={item.status} />
            {branchName && (
              <span className="hidden max-w-[180px] shrink-0 truncate rounded bg-field px-1.5 py-0.5 font-mono text-[10.5px] text-ink-3 sm:inline-block">
                {branchName}
              </span>
            )}
          </div>

          {previewText && (
            <p className="mt-0.5 line-clamp-1 text-[12px] text-ink-2">
              {previewText}
            </p>
          )}

          <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 text-[11px] text-ink-3">
            {item.subtitle && <span className="min-w-0 max-w-full truncate">{item.subtitle}</span>}
            {(item.dirtyWorktree || item.linkedTodoId || descendantCount > 0 || item.locked || item.sourceLabel) && (
              <span className="ml-0.5 inline-flex min-w-0 flex-wrap items-center gap-1">
                {item.dirtyWorktree && <Chip tone="orange">{t("projects.sessions_dirty_worktree")}</Chip>}
                {item.linkedTodoId && (
                  <TodoChip id={item.linkedTodoId} title={item.linkedTodoTitle} className="max-w-[200px]" />
                )}
                {descendantCount > 0 && (
                  <button
                    type="button"
                    onClick={() => onToggleExpand(item.key)}
                    aria-expanded={isExpanded}
                    className={cx(chipClass("muted"), "tabular-nums transition-colors hover:bg-hover hover:text-ink")}
                  >
                    <Icon name="branch" size={10} />
                    {t("projects.sessions_children_count", { count: descendantCount })}
                  </button>
                )}
                {item.locked && (
                  <Chip tone="muted" title={t("projects.locked_hint")}>
                    <Icon name="lock" size={10} />
                  </Chip>
                )}
                {item.sourceLabel && (
                  <Chip tone="muted" title={item.sourceTooltip}>
                    {item.sourceLabel}
                  </Chip>
                )}
              </span>
            )}
          </div>
        </div>

        <div className="flex shrink-0 items-center gap-1.5 self-start pt-[9px]">
          {item.activityAt && (
            <span className="whitespace-nowrap text-[11px] tabular-nums text-ink-3">
              {ago(item.activityAt)}
            </span>
          )}
          {node && onSpawnChild && item.active && (
            <button
              type="button"
              onClick={() => onSpawnChild(node, { title: item.title, path: proj?.full_path || node.workspace.path })}
              title={t("projects.sessions_spawn_child")}
              aria-label={t("projects.sessions_spawn_child")}
              className="touch-hit inline-flex size-7 items-center justify-center rounded-control text-ink-3 transition-[opacity,background-color,color] hover:bg-hover hover:text-ink focus-visible:opacity-100 [@media(hover:hover)]:opacity-0 [@media(hover:hover)]:group-hover:opacity-100"
            >
              <Icon name="plus" size={14} />
            </button>
          )}
          {node && onMoveState && item.status === "in_review" && (
            <button type="button" onClick={() => onMoveState(node, "completed")} className={STEP_BUTTON}>
              <Icon name="check" size={11} className="mr-1 text-ink-3" />
              {t("projects.sessions_action_complete")}
            </button>
          )}
          {item.renderActions?.({ stageItems: stageMenuItems(item, onMoveState) })}
        </div>
      </div>

      {hasChildren &&
        isExpanded &&
        item.children!.map((child) => (
          <TreeRow
            key={child.key}
            item={child}
            depth={depth + 1}
            expanded={expanded}
            onToggleExpand={onToggleExpand}
            onSpawnChild={onSpawnChild}
            onMoveState={onMoveState}
          />
        ))}
    </>
  );
}

/** The state a session takes when it is dropped on (or moved to) each column. */
const COLUMN_STATE: Record<KanbanColumnId, SessionTreeState> = {
  active: "active",
  waiting: "waiting",
  in_review: "in_review",
  done: "completed",
};

function nextBoardAction(col: KanbanColumnId): { labelKey: string; state: SessionTreeState } {
  switch (col) {
    case "in_review":
      return { labelKey: "projects.sessions_action_complete", state: "completed" };
    case "active":
      return { labelKey: "projects.sessions_action_review", state: "in_review" };
    case "waiting":
      return { labelKey: "projects.sessions_action_resume", state: "active" };
    case "done":
      return { labelKey: "projects.sessions_action_reopen", state: "active" };
  }
}

/** Menu rows that move a tree-backed session to another column: the keyboard and touch path beside drag and drop. */
function stageMenuItems(
  item: UnifiedSessionItem,
  onMoveState?: (node: SessionTreeNode, state: SessionTreeState) => void,
): MenuItem[] | undefined {
  const node = item.treeView?.node;
  if (!node || !onMoveState) return undefined;
  const current = kanbanColumnForItem(item);
  return BOARD_COLUMNS.filter((c) => c.id !== current).map(
    (c): MenuItem => ({
      key: `stage:${c.id}`,
      label: t(c.labelKey),
      onSelect: () => onMoveState(node, COLUMN_STATE[c.id]),
    }),
  );
}

const COLUMN_TONE: Record<KanbanColumnId, string> = {
  active: "text-green",
  waiting: "text-orange",
  in_review: "text-accent",
  done: "text-ink-3",
};

/** Linear-style status glyphs drawn in currentColor: half (in progress), dashed (waiting), three quarters (review),
 *  a filled check (done). */
function ColumnGlyph({ id, className }: { id: KanbanColumnId; className?: string }) {
  const svg = { width: 14, height: 14, viewBox: "0 0 14 14", "aria-hidden": true, className: cx("shrink-0", COLUMN_TONE[id], className) };
  const ring = <circle cx="7" cy="7" r="5.25" fill="none" stroke="currentColor" strokeWidth="1.5" />;
  switch (id) {
    case "active":
      return (
        <svg {...svg}>
          {ring}
          <path d="M7 3.5A3.5 3.5 0 0 1 7 10.5Z" fill="currentColor" />
        </svg>
      );
    case "waiting":
      return (
        <svg {...svg}>
          <circle cx="7" cy="7" r="5.25" fill="none" stroke="currentColor" strokeWidth="1.5" strokeDasharray="2.3 1.8" />
        </svg>
      );
    case "in_review":
      return (
        <svg {...svg}>
          {ring}
          <path d="M7 3.5A3.5 3.5 0 1 1 3.5 7H7Z" fill="currentColor" />
        </svg>
      );
    case "done":
      return (
        <svg {...svg}>
          <circle cx="7" cy="7" r="6" fill="currentColor" />
          <path d="M4.4 7.1l1.8 1.8 3.4-3.6" fill="none" stroke="var(--surface)" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      );
  }
}

/** The branch as the card shows it: no `refs/heads/`, and no leading folder segment that repeats the project. */
function displayBranch(item: UnifiedSessionItem): string {
  let branch = (item.branch || item.treeView?.projection?.branch || item.treeView?.node.workspace.branch || "").trim();
  branch = branch.replace(/^refs\/heads\//, "");
  const place = item.treeView?.projection?.place_label?.trim();
  if (place && branch.toLowerCase().startsWith(`${place.toLowerCase()}/`)) branch = branch.slice(place.length + 1);
  return branch;
}

function displayEngine(item: UnifiedSessionItem): string {
  return (item.engine || item.treeView?.projection?.agent || "").trim();
}

/** Sub-sessions under a card, finished over total; null when it has none. */
function subSessionProgress(item: UnifiedSessionItem): { done: number; total: number } | null {
  let done = 0;
  let total = 0;
  const walk = (list?: readonly UnifiedSessionItem[]) => {
    for (const child of list ?? []) {
      total++;
      if (kanbanColumnForItem(child) === "done") done++;
      walk(child.children);
    }
  };
  walk(item.children);
  return total > 0 ? { done, total } : null;
}

/** A borderless, compact next-stage action revealed on a card's hover. */
const QUICK_ACTION =
  "inline-flex h-6 shrink-0 items-center gap-1 whitespace-nowrap rounded-[6px] px-1.5 text-[11.5px] font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-accent";

/** Hidden until hover or focus where the pointer can hover; always shown on touch; kept while its menu is open. */
const REVEAL =
  "transition-opacity duration-150 [@media(hover:hover)]:opacity-0 [@media(hover:hover)]:group-hover:opacity-100 [@media(hover:hover)]:group-focus-within:opacity-100 [@media(hover:hover)]:has-[[aria-expanded=true]]:opacity-100";

const HEADER_ICON =
  "inline-flex size-6 items-center justify-center rounded-[6px] text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-accent";

function BoardCard({
  item,
  column,
  parentTitle,
  dragging,
  onDragStart,
  onDragEnd,
  onMoveState,
}: {
  item: UnifiedSessionItem;
  column: KanbanColumnId;
  parentTitle?: string;
  dragging: boolean;
  onDragStart: (item: UnifiedSessionItem, e: DragEvent<HTMLElement>) => void;
  onDragEnd: () => void;
  onMoveState?: (node: SessionTreeNode, state: SessionTreeState) => void;
}) {
  const node = item.treeView?.node;
  const movable = Boolean(node && onMoveState);
  const action = movable ? nextBoardAction(column) : null;
  const stageItems = stageMenuItems(item, onMoveState);
  const branch = displayBranch(item);
  const engine = displayEngine(item);
  const progress = subSessionProgress(item);
  const attention = item.status === "needs_you" || item.status === "error" ? attentionTone(item.status) : null;
  const hasMeta = Boolean(
    item.status === "working" || attention || branch || engine || item.dirtyWorktree || progress || item.linkedTodoId,
  );

  // The whole card opens the session; links, buttons and the menu (a portal outside the card) keep their own clicks.
  const open = (e: MouseEvent<HTMLElement>) => {
    const target = e.target as HTMLElement;
    if (!item.route || !e.currentTarget.contains(target)) return;
    if (target.closest("a, button, input, select, textarea")) return;
    if (window.getSelection()?.toString()) return;
    navigate(item.route);
  };

  return (
    <article
      data-member-row={item.key}
      data-dragging={dragging || undefined}
      draggable={movable}
      onDragStart={movable ? (e) => onDragStart(item, e) : undefined}
      onDragEnd={movable ? onDragEnd : undefined}
      onClick={open}
      title={item.subtitle}
      className={cx(
        "group relative flex min-w-0 flex-col gap-2 rounded-[10px] bg-surface px-3 pt-2.5 pb-1.5 shadow-hairline transition-[box-shadow,opacity] duration-150 hover:shadow-raised focus-within:shadow-raised",
        item.route && "cursor-pointer",
        movable && "active:cursor-grabbing",
        column === "done" && !dragging && "opacity-80 hover:opacity-100 focus-within:opacity-100",
        dragging && "opacity-40 shadow-none hover:shadow-none",
      )}
    >
      {parentTitle && (
        <p
          className="-mb-1 flex min-w-0 items-center gap-1 text-[11px] text-ink-3"
          title={t("projects.sessions_child_of", { parent: parentTitle })}
        >
          <Icon name="cornerDownRight" size={10} className="shrink-0" />
          <span className="truncate">{parentTitle}</span>
        </p>
      )}

      <SessionTitle
        item={item}
        className="line-clamp-2 min-w-0 text-[13px] font-medium leading-[1.4] tracking-[-0.005em] break-words text-ink [overflow-wrap:anywhere]"
      />

      {hasMeta && (
        <div className="flex min-w-0 flex-wrap items-center gap-1">
          {item.status === "working" && (
            <span className="inline-flex h-[18px] items-center gap-1.5 pr-1 text-[11px] font-medium text-green">
              <StatusDot status="working" />
              {statusText("working")}
            </span>
          )}
          {attention && <Chip tone={attention}>{statusText(item.status)}</Chip>}
          {branch && (
            <Chip tone="muted" title={branch} className="font-mono text-[10.5px] font-normal">
              <Icon name="branch" size={10} className="shrink-0" />
              <span className="truncate">{branch}</span>
            </Chip>
          )}
          {engine && <Chip tone="muted">{engine}</Chip>}
          {item.dirtyWorktree && (
            <Chip tone="orange" title={t("projects.sessions_dirty_worktree")}>
              <span aria-hidden className="size-1.5 rounded-full bg-orange" />
              {t("projects.sessions_dirty_worktree")}
            </Chip>
          )}
          {progress && (
            <Chip tone="muted" className="tabular-nums">
              <Icon name="layers" size={10} className="shrink-0" />
              {t("projects.sessions_children_progress", { done: progress.done, total: progress.total })}
            </Chip>
          )}
          {item.linkedTodoId && <TodoChip id={item.linkedTodoId} title={item.linkedTodoTitle} className="max-w-full" />}
        </div>
      )}

      <div className="flex h-6 min-w-0 items-center gap-1">
        <span className="min-w-0 flex-1 truncate text-[11px] tabular-nums text-ink-3">
          {item.activityAt ? ago(item.activityAt) : ""}
        </span>
        <div className={cx("-mr-1.5 flex shrink-0 items-center gap-0.5", REVEAL)}>
          {action && node && (
            <button type="button" onClick={() => onMoveState?.(node, action.state)} className={QUICK_ACTION}>
              <Icon name="arrowRight" size={11} className="text-ink-3" />
              {t(action.labelKey)}
            </button>
          )}
          {item.renderActions?.({ stageItems })}
        </div>
      </div>
    </article>
  );
}

function BoardColumn({
  id,
  label,
  items,
  parentTitles,
  dragKey,
  dropTarget,
  collapsed,
  onToggleCollapsed,
  onNewSession,
  onCardDragStart,
  onCardDragEnd,
  onMoveState,
  dropHandlers,
}: {
  id: KanbanColumnId;
  label: string;
  items: readonly UnifiedSessionItem[];
  parentTitles: ReadonlyMap<string, string>;
  dragKey: string | null;
  dropTarget: boolean;
  collapsed: boolean;
  onToggleCollapsed?: () => void;
  onNewSession?: () => void;
  onCardDragStart: (item: UnifiedSessionItem, e: DragEvent<HTMLElement>) => void;
  onCardDragEnd: () => void;
  onMoveState?: (node: SessionTreeNode, state: SessionTreeState) => void;
  dropHandlers: Pick<HTMLAttributes<HTMLElement>, "onDragOver" | "onDragLeave" | "onDrop">;
}) {
  const surface = cx(
    "rounded-[12px] bg-field/45 transition-[background-color,box-shadow] duration-150",
    dropTarget && "bg-accent-tint/50 ring-1 ring-accent/40",
  );

  if (collapsed) {
    return (
      <section aria-label={label} data-board-column={id} data-collapsed {...dropHandlers} className={cx("flex w-11 shrink-0", surface)}>
        <button
          type="button"
          aria-expanded={false}
          aria-label={t("projects.sessions_expand_column", { name: label })}
          title={t("projects.sessions_expand_column", { name: label })}
          onClick={onToggleCollapsed}
          className="flex w-full flex-col items-center gap-2 rounded-[12px] py-2.5 text-ink-3 transition-colors hover:bg-hover/60 hover:text-ink-2 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
        >
          <ColumnGlyph id={id} />
          <span className="text-[11.5px] tabular-nums">{items.length}</span>
          <span className="text-[12px] font-medium whitespace-nowrap [writing-mode:vertical-rl]">{label}</span>
        </button>
      </section>
    );
  }

  return (
    <section
      aria-label={label}
      data-board-column={id}
      {...dropHandlers}
      className={cx("flex min-w-[256px] flex-1 basis-0 flex-col gap-2 p-1.5", surface)}
    >
      <header className="flex h-7 items-center gap-2 pr-0.5 pl-1.5">
        <ColumnGlyph id={id} />
        <span className="truncate text-[12.5px] font-medium text-ink">{label}</span>
        <span className="text-[12px] tabular-nums text-ink-3">{items.length}</span>
        <span className="ml-auto flex items-center">
          {id === "active" && onNewSession && (
            <button
              type="button"
              onClick={onNewSession}
              aria-label={t("projects.sessions_new_button")}
              title={t("projects.sessions_new_button")}
              className={HEADER_ICON}
            >
              <Icon name="plus" size={13} />
            </button>
          )}
          {onToggleCollapsed && (
            <button
              type="button"
              aria-expanded
              onClick={onToggleCollapsed}
              aria-label={t("projects.sessions_collapse_column", { name: label })}
              title={t("projects.sessions_collapse_column", { name: label })}
              className={HEADER_ICON}
            >
              <Icon name="chevronRight" size={13} />
            </button>
          )}
        </span>
      </header>
      {items.length === 0 ? (
        <div
          className={cx(
            "rounded-[10px] border border-dashed px-3 py-6 text-center text-[11.5px] text-ink-3 transition-colors",
            dropTarget ? "border-accent/50" : "border-line",
          )}
        >
          {t("projects.sessions_col_empty")}
        </div>
      ) : (
        items.map((item) => (
          <BoardCard
            key={item.key}
            item={item}
            column={id}
            parentTitle={parentTitles.get(item.key)}
            dragging={dragKey === item.key}
            onDragStart={onCardDragStart}
            onDragEnd={onCardDragEnd}
            onMoveState={onMoveState}
          />
        ))
      )}
    </section>
  );
}

export function SessionWorkspaceView({
  items,
  triageSlot,
  hasMore = false,
  loadingMore = false,
  dormantCount = 0,
  dormantLoaded = true,
  dormantLoading = false,
  onLoadDormant,
  viewMode: viewModeProp,
  onViewModeChange,
  onLoadMore,
  onMoveState,
  onSpawnChild,
  onNewSession,
}: {
  items: readonly UnifiedSessionItem[];
  triageSlot?: ReactNode;
  hasMore?: boolean;
  loadingMore?: boolean;
  dormantCount?: number;
  dormantLoaded?: boolean;
  dormantLoading?: boolean;
  onLoadDormant?: () => void;
  /** Controlled layout, so a host page can widen itself for the board. */
  viewMode?: WorkspaceViewMode;
  onViewModeChange?: (mode: WorkspaceViewMode) => void;
  onLoadMore?: () => void;
  onMoveState?: (node: SessionTreeNode, nextState: SessionTreeState) => void;
  onSpawnChild?: (parent: SessionTreeNode, meta?: { title?: string; path?: string }) => void;
  onNewSession?: () => void;
}) {
  const [filterOverride, setFilterOverride] = useState<SessionFilter | null>(null);
  const [localViewMode, setLocalViewMode] = useState<WorkspaceViewMode>("tree");
  const viewMode = viewModeProp ?? localViewMode;
  const setViewMode = (mode: WorkspaceViewMode) => {
    setLocalViewMode(mode);
    onViewModeChange?.(mode);
  };
  const [query, setQuery] = useState("");
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [doneCollapsed, setDoneCollapsed] = useState(false);
  const [dragKey, setDragKey] = useState<string | null>(null);
  const [overColumn, setOverColumn] = useState<KanbanColumnId | null>(null);

  const allFlat = useMemo(() => flattenItems(items), [items]);
  const activeCount = useMemo(() => allFlat.filter((r) => r.active).length, [allFlat]);
  const localHistoryCount = allFlat.length - activeCount;
  const historyCount = dormantLoaded ? localHistoryCount : Math.max(localHistoryCount, dormantCount);
  const effectiveFilter: SessionFilter =
    filterOverride ?? (activeCount > 0 || (!dormantLoaded && dormantCount > 0) ? "active" : "all");

  const handleFilterChange = (next: SessionFilter) => {
    setFilterOverride(next);
    if ((next === "all" || next === "history") && !dormantLoaded) {
      onLoadDormant?.();
    }
  };

  const visibleTree = useMemo(
    () => filterTreeItems(items, effectiveFilter, query.trim().toLowerCase()),
    [effectiveFilter, items, query],
  );
  const visibleFlat = useMemo(() => flattenItems(visibleTree), [visibleTree]);

  const boardGroups = useMemo(() => {
    const groups: Record<KanbanColumnId, UnifiedSessionItem[]> = {
      active: [],
      waiting: [],
      in_review: [],
      done: [],
    };
    for (const item of visibleFlat) {
      groups[kanbanColumnForItem(item)].push(item);
    }
    return groups;
  }, [visibleFlat]);

  const parentTitles = useMemo(() => {
    const map = new Map<string, string>();
    const walk = (list: readonly UnifiedSessionItem[], parent?: UnifiedSessionItem) => {
      for (const item of list) {
        if (parent) map.set(item.key, parent.title);
        if (item.children?.length) walk(item.children, item);
      }
    };
    walk(visibleTree);
    return map;
  }, [visibleTree]);

  const dragItem = dragKey ? visibleFlat.find((item) => item.key === dragKey) : undefined;
  const dragFrom = dragItem ? kanbanColumnForItem(dragItem) : null;
  const endDrag = () => {
    setDragKey(null);
    setOverColumn(null);
  };
  const startDrag = (item: UnifiedSessionItem, e: DragEvent<HTMLElement>) => {
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", item.title);
    setDragKey(item.key);
  };
  const dropHandlers = (col: KanbanColumnId): Pick<HTMLAttributes<HTMLElement>, "onDragOver" | "onDragLeave" | "onDrop"> => ({
    onDragOver: (e) => {
      if (!dragItem || dragFrom === col) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = "move";
      if (overColumn !== col) setOverColumn(col);
    },
    onDragLeave: (e) => {
      if (e.currentTarget.contains(e.relatedTarget as Node | null)) return;
      setOverColumn((current) => (current === col ? null : current));
    },
    onDrop: (e) => {
      e.preventDefault();
      const node = dragItem?.treeView?.node;
      const from = dragFrom;
      endDrag();
      if (node && onMoveState && from !== col) onMoveState(node, COLUMN_STATE[col]);
    },
  });

  const toggleExpand = (key: string) => {
    setExpanded((prev) => ({ ...prev, [key]: !(prev[key] ?? true) }));
  };

  const countLabel = (label: string, count: number) => (
    <>
      {label}
      <span className="text-[11px] font-normal tabular-nums text-ink-3">{count}</span>
    </>
  );

  return (
    <div data-project-sessions-panel>
      {triageSlot}

      {allFlat.length > 0 && (
        <div className="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2.5">
          <SegmentedChoice<SessionFilter>
            label={t("projects.sessions_filter_label")}
            value={effectiveFilter}
            onChange={handleFilterChange}
            options={[
              { id: "active", label: countLabel(t("projects.sessions_filter_active"), activeCount) },
              { id: "all", label: countLabel(t("projects.sessions_filter_all"), activeCount + historyCount) },
              { id: "history", label: countLabel(t("projects.sessions_filter_history"), historyCount) },
            ]}
          />

          <label className="relative flex h-7 min-w-[160px] flex-1 items-center">
            <Icon name="search" size={13} className="pointer-events-none absolute left-2.5 text-ink-3" />
            <input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={t("projects.sessions_search_placeholder")}
              aria-label={t("projects.sessions_search_placeholder")}
              className="h-7 w-full rounded-control bg-transparent pr-2.5 pl-8 text-[12.5px] text-ink shadow-hairline transition-[background-color,box-shadow] outline-none placeholder:text-ink-3 hover:bg-field/50 focus:bg-surface focus:ring-2 focus:ring-accent/25"
            />
          </label>

          <SegmentedChoice<WorkspaceViewMode>
            label={t("projects.sessions_view_label")}
            value={viewMode}
            onChange={setViewMode}
            options={[
              {
                id: "tree",
                label: (
                  <>
                    <Icon name="list" size={12} />
                    <span>{t("projects.sessions_view_tree")}</span>
                  </>
                ),
              },
              {
                id: "board",
                label: (
                  <>
                    <Icon name="grid" size={12} />
                    <span>{t("projects.sessions_view_board")}</span>
                  </>
                ),
              },
            ]}
          />

          {onNewSession && (
            <Button size="sm" tone="secondary" icon="plus" className="whitespace-nowrap" onClick={onNewSession}>
              {t("projects.sessions_new_button")}
            </Button>
          )}
        </div>
      )}

      {allFlat.length > 0 && visibleTree.length === 0 ? (
        <div className="flex flex-col items-center gap-3 px-4 py-10 text-center">
          <span className="inline-flex size-8 items-center justify-center rounded-full text-ink-3 shadow-hairline">
            <Icon name="search" size={14} />
          </span>
          <p className="text-[12.5px] text-ink-3">{t("projects.sessions_no_match")}</p>
          {(effectiveFilter !== "all" || query) && (
            <Button
              size="sm"
              tone="quiet"
              onClick={() => {
                setFilterOverride("all");
                setQuery("");
              }}
            >
              {t("projects.sessions_show_all")}
            </Button>
          )}
        </div>
      ) : viewMode === "tree" ? (
        <div className="divide-y divide-line">
          {visibleTree.map((item) => (
            <TreeRow
              key={item.key}
              item={item}
              depth={0}
              expanded={expanded}
              onToggleExpand={toggleExpand}
              onSpawnChild={onSpawnChild}
              onMoveState={onMoveState}
            />
          ))}
        </div>
      ) : (
        <div className="overflow-x-auto overscroll-x-contain" data-project-sessions-board>
          <div className="flex min-w-full gap-2.5 p-3">
            {BOARD_COLUMNS.map((col) => (
              <BoardColumn
                key={col.id}
                id={col.id}
                label={t(col.labelKey)}
                items={boardGroups[col.id]}
                parentTitles={parentTitles}
                dragKey={dragKey}
                dropTarget={overColumn === col.id && dragFrom !== col.id}
                collapsed={col.id === "done" && doneCollapsed}
                onToggleCollapsed={col.id === "done" ? () => setDoneCollapsed((v) => !v) : undefined}
                onNewSession={onNewSession}
                onCardDragStart={startDrag}
                onCardDragEnd={endDrag}
                onMoveState={onMoveState}
                dropHandlers={dropHandlers(col.id)}
              />
            ))}
          </div>
        </div>
      )}

      {effectiveFilter === "active" && historyCount > 0 && (
        <div className="border-t border-line px-4 py-2 text-center">
          <button
            type="button"
            data-testid="project-sessions-show-dormant"
            disabled={dormantLoading}
            onClick={() => handleFilterChange("all")}
            className="inline-flex items-center gap-1.5 text-xs text-ink-3 transition-colors hover:text-ink disabled:opacity-60"
          >
            <Icon name="history" size={12} />
            <span>
              {dormantLoading
                ? t("projects.sessions_loading_dormant")
                : t("projects.sessions_show_dormant", { count: historyCount })}
            </span>
          </button>
        </div>
      )}

      {hasMore && onLoadMore && (
        <div className="border-t border-line px-4 py-2.5 text-center">
          <Button size="sm" tone="quiet" busy={loadingMore} onClick={onLoadMore}>
            {t("projects.load_more")}
          </Button>
        </div>
      )}
    </div>
  );
}

export function QuickSpawnSessionDialog({
  open,
  parentTitle,
  defaultPath,
  submitting,
  onClose,
  onSubmit,
}: {
  open: boolean;
  parentTitle: string;
  defaultPath?: string;
  submitting: boolean;
  onClose: () => void;
  onSubmit: (opts: { title: string; mode: WorkspaceMode; createTodo: boolean; path?: string }) => void;
}) {
  const [title, setTitle] = useState("");
  const [mode, setMode] = useState<WorkspaceMode>("isolated_worktree");
  const [createTodo, setCreateTodo] = useState(true);

  const handleSubmit = () => {
    const trimmed = title.trim();
    if (!trimmed || submitting) return;
    onSubmit({ title: trimmed, mode, createTodo, path: defaultPath });
    setTitle("");
  };

  return (
    <Dialog
      open={open}
      onClose={() => !submitting && onClose()}
      title={t("projects.sessions_spawn_title", { parent: parentTitle })}
      width={440}
      footer={
        <>
          <Button tone="quiet" onClick={onClose} disabled={submitting}>
            {t("common.cancel")}
          </Button>
          <Button tone="primary" busy={submitting} disabled={!title.trim()} onClick={handleSubmit}>
            {t("projects.sessions_spawn_submit")}
          </Button>
        </>
      }
    >
      <div className="space-y-4 text-[13px]">
        <label className="block space-y-1.5">
          <span className="text-[12px] font-medium text-ink-2">{t("projects.sessions_spawn_label")}</span>
          <input
            type="text"
            autoFocus
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                handleSubmit();
              }
            }}
            placeholder={t("projects.sessions_spawn_placeholder")}
            className="h-9 w-full rounded-control bg-surface px-3 text-[13px] text-ink shadow-btn transition-shadow outline-none placeholder:text-ink-3 focus:ring-2 focus:ring-accent/25"
          />
        </label>

        <div className="flex items-center justify-between gap-2">
          <span className="text-[12px] text-ink-2">{t("projects.sessions_spawn_workspace")}</span>
          <SegmentedChoice<WorkspaceMode>
            label={t("projects.sessions_spawn_workspace")}
            value={mode}
            onChange={setMode}
            options={[
              { id: "isolated_worktree", label: t("projects.sessions_spawn_worktree") },
              { id: "shared_ro", label: t("projects.sessions_spawn_readonly") },
            ]}
          />
        </div>

        <label className="flex cursor-pointer items-center gap-2 text-[12.5px] text-ink-2">
          <input
            type="checkbox"
            checked={createTodo}
            onChange={(e) => setCreateTodo(e.target.checked)}
            className="rounded border-line accent-accent"
          />
          <span>{t("projects.sessions_spawn_create_todo")}</span>
        </label>
      </div>
    </Dialog>
  );
}
