import { moduleOn } from "../../core/module-host";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { type ModulePageProps } from "../../core/module-host";
import { t } from "../../i18n";
import { exactTime, relativeTime } from "../../lib/relative-time";
import { navigate } from "../../lib/router";
import { resolveNodeDisplayTitle } from "../../lib/session-tree-labels";
import { isDormantSessionView } from "../../lib/session-tree-wire";
import { getState, onHubEvent, refreshTodos, useStore } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { StatusMarkState } from "../../lib/types";
import { Button, cx, Dialog, IconButton, Loading, StatePill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ChatView } from "../../views/chat/ChatView";
import { ProjectFoldersPanel } from "./ProjectFoldersPanel";
import { SessionConfigTab } from "./SessionConfigTab";
import { SessionTreeRefresher } from "./session-tree-refresh";
import {
  collectPersistedKeys,
  countsFromProjectedTrees,
  filterProjectedTrees,
  groupProjectedTrees,
  projectionOf,
  type SessionGroupBy,
  type SessionViewFilter,
} from "./session-list-helpers";
import {
  createHubSessionTreeAdapter,
  encodeNodeSegment,
  flattenTree,
  formatWorkLocationLabel,
  isArchivedView,
  isTerminalState,
  KANBAN_COLUMNS,
  kanbanColumnOf,
  nodeKey,
  nodeMachines,
  preflightSpawnGate,
  resolveRoutePath,
  routePathForNode,
  sessionTreeSpawnIntent,
  sessionTreeRuntimeID,
  loadSessionTreeSpawn,
  saveSessionTreeSpawn,
  type AssistantSessionAdapter,
  type ExecutionPoolSummary,
  type KanbanColumnId,
  type SessionTreeCancelResult,
  type SessionTreeConfigRequest,
  type SessionTreeListCounts,
  type SessionTreeNode,
  type SessionTreeNodeKind,
  type SessionTreeReparentRequest,
  type SessionTreeSpawnRequest,
  type SessionTreeState,
  type SessionTreeView,
  type WorkspaceMode,
} from "./contracts";

const field = "w-full rounded-control bg-field px-3 py-2 text-sm text-ink outline-none focus:ring-2 focus:ring-accent";

function countActiveDescendants(view: SessionTreeView): number {
  let total = 0;
  for (const ch of view.children ?? []) {
    if (!isDormantSessionView(ch)) total++;
    total += countActiveDescendants(ch);
  }
  return total;
}

function kindLabel(kind: SessionTreeNodeKind): string {
  switch (kind) {
    case "session":
      return t("session-tree.kind_session");
    case "issue":
      return t("session-tree.kind_issue");
    case "project":
      return t("session-tree.kind_project");
  }
}

function stateLabel(state: SessionTreeState): string {
  switch (state) {
    case "active":
      return t("session-tree.state_active");
    case "retrying":
      return t("sidebar.live_retrying");
    case "waiting":
      return t("session-tree.state_waiting");
    case "in_review":
      return t("session-tree.state_in_review");
    case "needs_you":
      return t("session-tree.state_needs_you");
    case "completed":
      return t("session-tree.state_completed");
    case "failed":
    case "error":
      return t("session-tree.state_failed");
    case "canceled":
      return t("session-tree.state_canceled");
    case "archived":
      return t("session-tree.state_archived");
  }
}

function toStatusMark(state: SessionTreeState, unread = false): StatusMarkState {
  switch (state) {
    case "active":
    case "retrying":
      return "working";
    case "waiting":
      return unread ? "unread" : "idle";
    case "in_review":
    case "needs_you":
      return "needs_you";
    case "completed":
      return "done";
    case "failed":
    case "error":
      return "error";
    case "canceled":
    case "archived":
      return "offline";
  }
}

function goTreeRoute(segments: readonly string[], replace = false) {
  navigate({ name: "module", module: "session-tree", base: "session-tree", path: [...segments] }, replace);
}

type NodeTabId = "board" | "chat" | "config";

interface SessionCardProps {
  view: SessionTreeView;
  todo?: Todo | null;
  onDrillDown: (view: SessionTreeView, preferTab?: NodeTabId) => void;
  onMoveState: (node: SessionTreeNode, state: SessionTreeState, dirty?: boolean, summary?: string) => void;
}

function SessionStatusDot({ view }: { view: SessionTreeView }) {
  const p = projectionOf(view);
  if (p.bucket === "running") {
    return (
      <span className="relative flex h-2.5 w-2.5 shrink-0 items-center justify-center" title={t("session-tree.status_working")}>
        <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-green opacity-40" />
        <span className="relative inline-flex h-2 w-2 rounded-full bg-green" />
      </span>
    );
  }
  if (p.status === "error" || p.has_error) {
    return <span className="h-2 w-2 shrink-0 rounded-full bg-red" title={t("session-tree.status_error")} />;
  }
  if (p.bucket === "attention") {
    return (
      <span
        className={cx("h-2 w-2 shrink-0 rounded-full", p.status === "unread" && !view.rollup.in_review ? "bg-accent" : "bg-orange")}
        title={p.status === "unread" ? t("session-tree.status_unread_reply") : t("session-tree.status_attention_review")}
      />
    );
  }
  if (p.bucket === "idle") {
    return <span className="h-2 w-2 shrink-0 rounded-full bg-ink-3/60" title={t("session-tree.status_idle")} />;
  }
  return <span className="h-2 w-2 shrink-0 rounded-full border border-ink-3/50 bg-transparent" title={t("session-tree.status_history")} />;
}

interface DenseSessionRowProps {
  view: SessionTreeView;
  depth?: number;
  expanded?: boolean;
  todo?: Todo | null;
  machineName: string;
  onToggleExpand?: () => void;
  onDrillDown: (view: SessionTreeView, preferTab?: NodeTabId) => void;
}

function DenseSessionRow({
  view,
  depth = 0,
  expanded = false,
  todo,
  machineName,
  onToggleExpand,
  onDrillDown,
}: DenseSessionRowProps) {
  const n = view.node;
  const p = projectionOf(view);
  const dirCount = n.directories?.length ?? 0;
  const dirMachineCount = dirCount > 0 ? nodeMachines(n).length : 0;
  const reviewCount = view.rollup.in_review ?? 0;
  const dirtyCount = view.rollup.dirty_worktrees ?? 0;
  const sortISO = p.sort_at || n.updated_at;
  const relTime = relativeTime(sortISO);
  const absTime = exactTime(sortISO);
  const activeChildren = (view.children ?? []).filter((ch) => !isDormantSessionView(ch));
  const childCount = activeChildren.length;
  const descendantCount = countActiveDescendants(view);
  const hasChildren = childCount > 0;
  const isOffline = !p.live;
  const isHerdr = p.host === "herdr-core" || p.host === "herdr";
  const title = p.title || n.title || n.session_id;
  const nested = depth > 0;
  const padLeft = depth === 0 ? undefined : { paddingLeft: `${12 + Math.min(depth, 4) * 20}px` };

  return (
    <div
      role="button"
      tabIndex={0}
      style={padLeft}
      onClick={() => onDrillDown(view)}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          onDrillDown(view);
        }
      }}
      className={cx(
        "group flex cursor-pointer items-center gap-2.5 px-3 py-2 transition-colors hover:bg-field/70",
        nested && "bg-field/35",
        isOffline && !nested && "opacity-85 hover:opacity-100",
      )}
    >
      {/* Status indicator + optional nested branch marker */}
      <div className="flex shrink-0 items-center gap-1.5">
        {nested ? (
          <Icon name="cornerDownRight" size={12} className="text-ink-3" />
        ) : null}
        <SessionStatusDot view={view} />
      </div>

      {/* Main readable identity & single-line preview */}
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-1.5">
          {p.worker_name && (
            <span
              className="shrink-0 rounded border border-line bg-field px-1.5 py-0.5 font-mono text-[10.5px] font-medium text-ink-2"
              title={isHerdr ? t("session-tree.herdr_worker_tooltip", { name: p.worker_name }) : p.worker_name}
            >
              {p.worker_name}
            </span>
          )}
          <span
            className={cx(
              "truncate text-[13px] leading-snug",
              isOffline ? "font-normal text-ink-2" : "font-medium text-ink",
            )}
            title={title}
          >
            {title}
          </span>

          {p.activity && (
            <span className="inline-flex shrink-0 items-center gap-1 rounded bg-green/10 px-1.5 py-0.5 text-[10.5px] font-medium text-green">
              <Icon name="bolt" size={10} />
              <span className="max-w-[120px] truncate">{p.activity}</span>
            </span>
          )}

          {p.has_error && (
            <span className="shrink-0 rounded bg-red/10 px-1.5 py-0.5 text-[10px] font-medium text-red">{t("session-tree.badge_error")}</span>
          )}
          {!p.has_error && (n.state === "in_review" || reviewCount > 0) && (
            <span className="shrink-0 rounded bg-orange/12 px-1.5 py-0.5 text-[10px] font-medium text-orange">
              {reviewCount > 1 ? t("session-tree.badge_in_review_count", { count: reviewCount }) : t("session-tree.badge_in_review")}
            </span>
          )}
          {!p.has_error && n.state !== "in_review" && reviewCount === 0 && p.unread && (
            <span className="shrink-0 rounded bg-accent/12 px-1.5 py-0.5 text-[10px] font-medium text-accent-ink">
              {t("session-tree.badge_unread")}
            </span>
          )}
          {!p.has_error && !p.unread && p.needs_you && (
            <span className="shrink-0 rounded bg-orange/12 px-1.5 py-0.5 text-[10px] font-medium text-orange">
              {t("session-tree.badge_needs_you")}
            </span>
          )}
          {(n.workspace.dirty || dirtyCount > 0) && (
            <span className="shrink-0 rounded bg-field px-1.5 py-0.5 text-[10px] text-orange">{t("session-tree.badge_dirty")}</span>
          )}

          {n.kind !== "session" && (
            <span className="shrink-0 rounded border border-line bg-field px-1 py-0.5 text-[10px] text-ink-3">
              {kindLabel(n.kind)}
            </span>
          )}

          {hasChildren && onToggleExpand ? (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                onToggleExpand();
              }}
              className="inline-flex shrink-0 items-center gap-0.5 rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium text-ink-2 transition-colors hover:border-accent hover:text-ink"
              title={t("session-tree.toggle_children_tooltip")}
            >
              <Icon name={expanded ? "chevron" : "chevronRight"} size={10} />
              <span>
                {t("session-tree.children_count", { count: childCount })}
                {descendantCount > childCount ? t("session-tree.descendants_total", { count: descendantCount }) : ""}
              </span>
            </button>
          ) : hasChildren ? (
            <span className="inline-flex shrink-0 items-center gap-0.5 rounded bg-field px-1.5 py-0.5 text-[10px] text-ink-2">
              <Icon name="layers" size={10} />
              <span>
                {childCount}
                {descendantCount > childCount ? `/${descendantCount}` : ""}
              </span>
            </span>
          ) : null}

          {dirCount > 0 && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                onDrillDown(view, "config");
              }}
              className="hidden shrink-0 items-center gap-0.5 rounded border border-line bg-field px-1.5 py-0.5 text-[10px] text-ink-2 hover:border-accent hover:text-ink sm:inline-flex"
              title={t("session-tree.configure_dirs_tooltip")}
            >
              <Icon name="folder" size={10} />
              <span>{t("session-tree.dirs_summary", { machines: dirMachineCount, dirs: dirCount })}</span>
            </button>
          )}

          {n.todo_id && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                navigate({ name: "todos", id: n.todo_id });
              }}
              title={todo ? t("session-tree.todo_tooltip", { title: todo.title }) : t("session-tree.todo_tooltip_id", { id: n.todo_id })}
              className="hidden shrink-0 items-center gap-0.5 rounded border border-line bg-field px-1.5 py-0.5 text-[10px] text-accent-ink hover:border-accent sm:inline-flex"
            >
              <Icon name="todo" size={10} />
              <span>{todo?.done_at ? t("session-tree.todo_badge_done") : t("session-tree.todo_badge")}</span>
            </button>
          )}
        </div>

        {/* Second line: server-projected preview (or full path fallback) */}
        {(p.preview || p.full_path) && (
          <div className="mt-0.5 flex min-w-0 items-center gap-2 text-[11.5px] leading-snug text-ink-3">
            <span className={cx("truncate", p.has_error && "text-red/85")}>
              {p.preview || p.full_path}
            </span>
          </div>
        )}
      </div>

      {/* Column: Place / Branch */}
      <div
        className="hidden w-[168px] shrink-0 items-center gap-1.5 overflow-hidden md:flex"
        title={p.full_path || p.place_label || p.project_label || undefined}
      >
        {(p.place_label ?? p.project_label) ? (
          <span className="max-w-[96px] truncate rounded bg-field px-1.5 py-0.5 text-[11px] text-ink-2">
            {p.place_label ?? p.project_label}
          </span>
        ) : (
          <span className="text-[11px] text-ink-3/50">-</span>
        )}
        {p.branch && (
          <span className="inline-flex min-w-0 items-center gap-0.5 truncate font-mono text-[10.5px] text-ink-3">
            <Icon name="branch" size={10} className="shrink-0" />
            <span className="truncate">{p.branch}</span>
          </span>
        )}
      </div>

      {/* Column: Agent + Model + Context % */}
      <div
        className="hidden w-[184px] shrink-0 items-center justify-end gap-1.5 overflow-hidden lg:flex"
        title={[p.agent, p.raw_model || p.model, p.context_pct !== undefined ? t("session-tree.context_usage", { pct: p.context_pct }) : ""].filter(Boolean).join(" · ") || undefined}
      >
        {p.agent && (
          <span className="shrink-0 rounded bg-field px-1.5 py-0.5 font-mono text-[10.5px] text-ink-2">
            {p.agent}
          </span>
        )}
        {p.model && (
          <span className="truncate font-mono text-[10.5px] text-ink-3">{p.model}</span>
        )}
        {p.context_pct !== undefined && p.context_pct >= 50 && (
          <span
            className={cx(
              "shrink-0 rounded px-1 py-0.5 font-mono text-[10px] tabular-nums",
              p.context_pct >= 80 ? "bg-orange/12 text-orange" : "bg-field text-ink-3",
            )}
          >
            {p.context_pct}%
          </span>
        )}
      </div>

      {/* Column: Machine */}
      <span
        className="hidden w-[66px] shrink-0 truncate text-right font-mono text-[11px] text-ink-3 sm:block"
        title={t("session-tree.machine_tooltip", { name: machineName, id: n.machine_id })}
      >
        {machineName}
      </span>

      {/* Column: Relative Time */}
      <span
        className="w-[56px] shrink-0 text-right font-mono text-[11px] tabular-nums text-ink-3"
        title={absTime || undefined}
      >
        {relTime || "-"}
      </span>

      {/* Quick hover actions */}
      <div
        className="flex shrink-0 items-center gap-0.5 opacity-60 transition-opacity group-hover:opacity-100"
        onClick={(e) => e.stopPropagation()}
      >
        <IconButton icon="folder" size={14} label={t("session-tree.action_config")} onClick={() => onDrillDown(view, "config")} />
        <IconButton icon="chat" size={14} label={t("session-tree.action_open_chat")} onClick={() => onDrillDown(view, "chat")} />
      </div>
    </div>
  );
}

function SessionCard({ view, todo, onDrillDown, onMoveState }: SessionCardProps) {
  const n = view.node;
  const p = projectionOf(view);
  const childCount = (view.children ?? []).filter((ch) => !isDormantSessionView(ch)).length;
  const descendantCount = countActiveDescendants(view);
  const col = kanbanColumnOf(view);
  const workLoc = p.work_location ?? null;
  const ownDirCount = n.directories?.length ?? 0;
  const relTime = relativeTime(p.sort_at || n.updated_at);

  return (
    <div
      role="button"
      tabIndex={0}
      onClick={() => onDrillDown(view)}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          onDrillDown(view);
        }
      }}
      className="group cursor-pointer rounded-card border border-line bg-surface p-2.5 transition-colors hover:border-accent"
    >
      <div className="flex items-start justify-between gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-1">
          <StatePill state={toStatusMark(n.state, Boolean(p.unread))} dot={n.state === "active" || n.state === "needs_you"} />
          {p.worker_name && (
            <span className="rounded border border-line bg-field px-1.5 py-0.5 font-mono text-[10px] font-medium text-ink-2">
              {p.worker_name}
            </span>
          )}
          {n.kind !== "session" && (
            <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium text-ink-3">
              {kindLabel(n.kind)}
            </span>
          )}
          {p.activity && (
            <span className="rounded bg-green/10 px-1.5 py-0.5 text-[10px] text-green">{p.activity}</span>
          )}
          {n.todo_id && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                navigate({ name: "todos", id: n.todo_id });
              }}
              title={todo ? t("session-tree.todo_tooltip", { title: todo.title }) : t("session-tree.todo_tooltip_id", { id: n.todo_id })}
              className="inline-flex items-center gap-1 rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium text-accent-ink hover:border-accent"
            >
              <Icon name="todo" size={10} />
              <span>{todo?.done_at ? t("session-tree.todo_badge_done") : t("session-tree.todo_badge")}</span>
            </button>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-0.5" onClick={(e) => e.stopPropagation()}>
          <IconButton icon="chat" label={t("session-tree.action_open_chat")} size={13} onClick={() => onDrillDown(view, "chat")} />
          <Icon name="chevronRight" size={13} className="text-ink-3" />
        </div>
      </div>

      <div className="mt-1.5 text-[13px] font-medium leading-snug text-ink">{p.title || n.title || n.session_id}</div>

      {p.preview && <p className="mt-1 line-clamp-2 text-[11.5px] leading-snug text-ink-3">{p.preview}</p>}

      <div className="mt-2 flex flex-wrap items-center gap-1 text-[10.5px] text-ink-3">
        <span className="rounded bg-field px-1.5 py-0.5 font-mono">
          {n.workspace.mode === "isolated_worktree"
            ? t("session-tree.workspace_worktree", { branch: n.workspace.branch || t("session-tree.workspace_worktree_default") })
            : t("session-tree.workspace_shared_ro")}
        </span>
        {workLoc && (
          <span
            className="rounded bg-field px-1.5 py-0.5 text-ink-2"
            title={workLoc.path || t("session-tree.workspace_unbound_tooltip")}
          >
            {formatWorkLocationLabel(workLoc)}
          </span>
        )}
        {ownDirCount > 0 && (
          <span className="rounded bg-field px-1.5 py-0.5 text-ink-2">
            {t("session-tree.dirs_count", { count: ownDirCount })}
          </span>
        )}
        {p.agent && <span className="rounded bg-field px-1.5 py-0.5 font-mono text-ink-2">{p.agent}</span>}
        {p.model && <span className="max-w-[110px] truncate font-mono">{p.model}</span>}
        {n.workspace.dirty && <span className="rounded bg-field px-1.5 py-0.5 text-orange">{t("session-tree.badge_dirty")}</span>}
        {!n.policy.allow_write && <span className="rounded bg-field px-1.5 py-0.5">{t("session-tree.badge_readonly")}</span>}
        <span className="ml-auto">
          {childCount > 0
            ? `${t("session-tree.children_count", { count: childCount })}${descendantCount > childCount ? `/${descendantCount}` : ""}`
            : relTime || ""}
        </span>
      </div>

      <div
        className="mt-2 flex flex-wrap items-center justify-between gap-1.5 border-t border-line pt-1.5 text-[11px]"
        onClick={(e) => e.stopPropagation()}
      >
        <span className="truncate font-mono text-ink-3">{n.machine_id}</span>
        <div className="flex items-center gap-1">
          {col === "in_review" ? (
            <Button
              tone="primary"
              size="sm"
              icon="check"
              onClick={() => onMoveState(n, "completed", false, t("session-tree.approve_summary_board"))}
            >
              {t("session-tree.action_approve")}
            </Button>
          ) : col === "active" ? (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "in_review")}>
              {t("session-tree.action_submit_review")}
            </Button>
          ) : col === "waiting" ? (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "active")}>
              {t("session-tree.action_resume")}
            </Button>
          ) : (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "active")}>
              {t("session-tree.action_reopen")}
            </Button>
          )}
        </div>
      </div>
    </div>
  );
}

export interface EmbeddedSessionBoardTarget {
  mid: string;
  sid: string;
  onOpenChat: () => void;
}

export function SessionTreeWorkspace({
  path,
  onToggleSidebar,
  adapter: customAdapter,
  embeddedSession,
}: ModulePageProps & {
  adapter?: AssistantSessionAdapter;
  embeddedSession?: EmbeddedSessionBoardTarget;
}) {
  const adapter = useMemo(() => customAdapter ?? createHubSessionTreeAdapter(), [customAdapter]);
  const assistantState = useStore((s) => s.assistant);
  const machines = useStore((s) => s.machines);
  const todos = useStore((s) => s.todos);

  const todoById = useMemo(() => new Map(todos.map((td) => [td.id, td])), [todos]);
  const openTodos = useMemo(() => todos.filter((td) => !td.done_at), [todos]);

  const defaultMachineId = useMemo(
    () => machines.find((m) => m.online)?.id ?? machines[0]?.id ?? "local",
    [machines],
  );

  const [trees, setTrees] = useState<SessionTreeView[]>([]);
  const [directView, setDirectView] = useState<SessionTreeView | null>(null);
  const [serverCounts, setServerCounts] = useState<SessionTreeListCounts | undefined>(undefined);
  const [pools, setPools] = useState<ExecutionPoolSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  // Root workbench filter, grouping, search & section fold state
  const [viewFilter, setViewFilter] = useState<SessionViewFilter>("active");
  const [machineFilter, setMachineFilter] = useState<string>("all");
  const [groupBy, setGroupBy] = useState<SessionGroupBy>("status");
  const [searchQuery, setSearchQuery] = useState("");
  const [collapsedOverrides, setCollapsedOverrides] = useState<Record<string, boolean>>({});
  const [expandedParents, setExpandedParents] = useState<Record<string, boolean>>({});
  const [historyLimit, setHistoryLimit] = useState(30);
  const [dormantForestLoaded, setDormantForestLoaded] = useState(false);
  const [dormantForestLoading, setDormantForestLoading] = useState(false);
  const dormantForestRef = useRef(false);
  const [nodeDormantOpen, setNodeDormantOpen] = useState(false);
  const [nodeDormantLoading, setNodeDormantLoading] = useState(false);
  const [nodeDormantChildren, setNodeDormantChildren] = useState<Record<string, SessionTreeView[]>>({});
  const [nodeTab, setNodeTab] = useState<NodeTabId>("board");
  const [pendingTab, setPendingTab] = useState<NodeTabId | null>(null);
  const [boardLayout, setBoardLayout] = useState<"board" | "list">("board");
  const projectsOn = useStore((state) => moduleOn("projects", state));
  const folderMode = !embeddedSession && projectsOn && path[0] === "projects";

  // Native Persona Dialogs
  const [rootOpen, setRootOpen] = useState(false);
  const [rootTitle, setRootTitle] = useState("");
  const [rootKind, setRootKind] = useState<SessionTreeNodeKind>("session");
  const [rootPath, setRootPath] = useState("");

  const [spawnOpen, setSpawnOpen] = useState(false);
  const spawnIntent = useRef<SessionTreeSpawnRequest | undefined>(undefined);
  const spawning = useRef(false);
  const [spawnSubmitting, setSpawnSubmitting] = useState(false);
  const [spawnTitle, setSpawnTitle] = useState("");
  const [spawnKind, setSpawnKind] = useState<SessionTreeNodeKind>("session");
  const [spawnPool, setSpawnPool] = useState("");
  const [spawnPath, setSpawnPath] = useState("");
  const [spawnTodoMode, setSpawnTodoMode] = useState<"none" | "auto" | "existing">("none");
  const [spawnTodoId, setSpawnTodoId] = useState("");
  const [spawnAllowWrite, setSpawnAllowWrite] = useState(true);
  const [spawnAllowOutbound, setSpawnAllowOutbound] = useState(false);
  const [spawnMode, setSpawnMode] = useState<WorkspaceMode>("isolated_worktree");
  const [spawnBranch, setSpawnBranch] = useState("");
  const [spawnAutoCommit, setSpawnAutoCommit] = useState(false);
  const [spawnMaxDepth, setSpawnMaxDepth] = useState(3);
  const [spawnMaxChildren, setSpawnMaxChildren] = useState(2);

  const [lastCancel, setLastCancel] = useState<SessionTreeCancelResult | null>(null);

  const embeddedMid = embeddedSession?.mid;
  const embeddedSid = embeddedSession?.sid;

  const refresher = useMemo(
    () =>
      new SessionTreeRefresher(
        adapter,
        embeddedMid && embeddedSid ? { mid: embeddedMid, sid: embeddedSid } : undefined,
        {
          applyForest: (list, counts, includeDormant) => {
            setTrees(list);
            setServerCounts(counts);
            if (includeDormant) {
              dormantForestRef.current = true;
              setDormantForestLoaded(true);
            }
          },
          applyDirect: setDirectView,
          applyPools: setPools,
          setLoading,
          setError,
        },
      ),
    [adapter, embeddedMid, embeddedSid],
  );

  useEffect(() => {
    // A new target must never show the previous Session's subtree while its own loads.
    setDirectView(null);
    refresher.activate();
    return () => refresher.dispose();
  }, [refresher]);

  const refresh = useCallback(
    (silent = false, includeDormant = dormantForestRef.current) => refresher.refresh(silent, includeDormant),
    [refresher],
  );

  useEffect(() => {
    // The embedded board only needs the whole forest for the reparent picker in its config tab.
    if (embeddedSession && nodeTab === "config") void refresher.wantForest(dormantForestRef.current);
  }, [embeddedSession, nodeTab, refresher]);

  const loadDormantForest = useCallback(async () => {
    if (dormantForestRef.current || dormantForestLoading) return;
    dormantForestRef.current = true;
    setDormantForestLoading(true);
    try {
      await refresh(true, true);
    } finally {
      setDormantForestLoading(false);
    }
  }, [dormantForestLoading, refresh]);

  useEffect(() => {
    void refresh(false);
    let timer: ReturnType<typeof setTimeout> | null = null;
    const schedule = () => {
      if (timer) clearTimeout(timer);
      timer = setTimeout(() => void refresh(true), 450);
    };
    const offs = [
      onHubEvent("session_tree", schedule),
      onHubEvent("sessions_list", schedule),
      onHubEvent("sessions", schedule),
      onHubEvent("sessions_delta", schedule),
      onHubEvent("hello", schedule),
    ];
    return () => {
      if (timer) clearTimeout(timer);
      for (const off of offs) off();
    };
  }, [refresh]);

  // All classification, urgency sorting, multi-level herdr/subagent hierarchy, rollups,
  // and auto-expand flags are computed by the Go server and carried in `trees`.
  const allTrees = trees;
  const persistedKeys = useMemo(
    () => collectPersistedKeys(directView ? [...allTrees, directView] : allTrees),
    [allTrees, directView],
  );

  const machineNameById = useMemo(() => {
    const map = new Map<string, string>();
    for (const m of machines) map.set(m.id, m.name || m.id);
    return map;
  }, [machines]);

  const machineLabel = useCallback(
    (id: string) => machineNameById.get(id) || id,
    [machineNameById],
  );

  const machineOptions = useMemo(() => {
    const counts = new Map<string, number>();
    for (const tv of allTrees) {
      const mid = tv.node.machine_id;
      counts.set(mid, (counts.get(mid) ?? 0) + 1);
    }
    return [...counts.entries()]
      .sort((a, b) => b[1] - a[1])
      .map(([id, count]) => ({ id, name: machineLabel(id), count }));
  }, [allTrees, machineLabel]);

  const rootCounts = useMemo(
    () => countsFromProjectedTrees(allTrees, machineFilter, serverCounts),
    [allTrees, machineFilter, serverCounts],
  );

  const filteredRootItems = useMemo(
    () =>
      filterProjectedTrees(allTrees, {
        view: viewFilter,
        machine: machineFilter,
        query: searchQuery,
      }),
    [allTrees, viewFilter, machineFilter, searchQuery],
  );

  const rootSections = useMemo(
    () =>
      groupProjectedTrees(
        filteredRootItems,
        groupBy,
        viewFilter,
        searchQuery.trim().length > 0,
        machineLabel,
      ),
    [filteredRootItems, groupBy, viewFilter, searchQuery, machineLabel],
  );

  const resolved = useMemo(() => {
    if (embeddedMid && embeddedSid) {
      const targetKey = nodeKey({ machine_id: embeddedMid, session_id: embeddedSid });
      const foundPath = routePathForNode(allTrees, targetKey);
      if (foundPath.length > 0) {
        const hit = resolveRoutePath(allTrees, foundPath);
        if (hit) return hit;
      }
      if (directView) {
        const directAncestors =
          directView.ancestors && directView.ancestors.length > 0 ? directView.ancestors : [directView.node];
        return {
          tree: directView,
          view: directView,
          ancestors: directAncestors,
          canonicalPath: directAncestors.map(encodeNodeSegment),
        };
      }
      return null;
    }
    return resolveRoutePath(allTrees, path);
  }, [allTrees, path, embeddedMid, embeddedSid, directView]);
  const currentView = resolved?.view ?? null;
  const currentNode = currentView?.node ?? null;
  const currentRootTree = resolved?.tree ?? null;
  const ancestors = resolved?.ancestors ?? [];
  const canonicalPath = resolved?.canonicalPath ?? [];
  const currentChildren: readonly SessionTreeView[] = currentView?.children ?? [];
  const activeCurrentChildren = useMemo(
    () => currentChildren.filter((ch) => !isDormantSessionView(ch)),
    [currentChildren],
  );
  const inlineDormantCurrentChildren = useMemo(
    () => currentChildren.filter((ch) => isDormantSessionView(ch)),
    [currentChildren],
  );
  const currentNodeKey = currentNode ? nodeKey(currentNode) : "";
  const resolvedDormantChildren =
    (currentNodeKey && nodeDormantChildren[currentNodeKey]) || inlineDormantCurrentChildren;
  const currentDormantChildrenCount =
    currentView?.projection?.dormant_children ?? resolvedDormantChildren.length;

  const handleToggleNodeDormant = useCallback(async () => {
    if (!currentNode) return;
    if (nodeDormantOpen) {
      setNodeDormantOpen(false);
      return;
    }
    const key = nodeKey(currentNode);
    if (key in nodeDormantChildren || inlineDormantCurrentChildren.length > 0) {
      setNodeDormantOpen(true);
      return;
    }
    setNodeDormantLoading(true);
    try {
      const full = await adapter.getTree(currentNode.machine_id, currentNode.session_id, { includeDormant: true });
      const dormant = (full.children ?? []).filter((ch) => isDormantSessionView(ch));
      setNodeDormantChildren((prev) => ({ ...prev, [key]: dormant }));
      setNodeDormantOpen(true);
    } catch {
      setNodeDormantChildren((prev) => ({ ...prev, [key]: [] }));
      setNodeDormantOpen(true);
    } finally {
      setNodeDormantLoading(false);
    }
  }, [adapter, currentNode, inlineDormantCurrentChildren.length, nodeDormantChildren, nodeDormantOpen]);

  useEffect(() => {
    if (embeddedSession || !resolved) return;
    if (path.join("/") !== resolved.canonicalPath.join("/")) {
      goTreeRoute(resolved.canonicalPath, true);
    }
  }, [path, resolved, embeddedSession]);

  const dirContext = useMemo(() => {
    const p = currentView?.projection;
    const ownerRef = p?.directory_owner;
    const owner = ownerRef
      ? ancestors.find((a) => `session:${a.machine_id}/${a.session_id}` === ownerRef) ?? null
      : null;
    return {
      owner,
      directories: p?.effective_directories ?? currentNode?.directories ?? [],
      defaultPool: p?.effective_default_pool ?? currentNode?.default_pool ?? "",
    };
  }, [currentView, currentNode, ancestors]);

  useEffect(() => {
    if (!currentNode) return;
    setNodeDormantOpen(false);
    const hasKids = activeCurrentChildren.length > 0 || currentDormantChildrenCount > 0;
    setNodeTab(embeddedSession ? "board" : (pendingTab ?? (hasKids ? "board" : "chat")));
    setPendingTab(null);
    const draft = loadSessionTreeSpawn(currentNode);
    spawnIntent.current = draft;
    const canWrite = draft?.policy?.allow_write ?? currentNode.policy.allow_write;
    setSpawnTitle(draft?.title ?? "");
    setSpawnBranch(draft?.workspace.branch ?? "");
    setSpawnAllowWrite(canWrite);
    setSpawnMode(draft?.workspace.mode ?? (canWrite ? "isolated_worktree" : "shared_ro"));
    setSpawnAllowOutbound(draft?.policy?.allow_outbound ?? false);
    setSpawnAutoCommit(draft?.workspace.auto_commit ?? false);
    setSpawnKind(draft?.kind ?? "session");
    setSpawnPool(draft ? draft.default_pool ?? "" : dirContext.defaultPool);
    setSpawnPath(draft?.workspace.path ?? "");
    setSpawnTodoMode(draft?.create_todo ? "auto" : draft?.todo_id ? "existing" : "none");
    setSpawnTodoId(draft?.todo_id ?? "");
    setSpawnMaxDepth(draft?.policy?.max_depth ?? currentNode.policy.max_depth);
    setSpawnMaxChildren(draft?.policy?.max_active_children ?? Math.min(currentNode.policy.max_active_children, 2));
  }, [currentNode?.machine_id, currentNode?.session_id]);

  const byColumn = useMemo(() => {
    const grouped: Record<KanbanColumnId, SessionTreeView[]> = {
      active: [],
      waiting: [],
      in_review: [],
      done: [],
    };
    for (const item of activeCurrentChildren) {
      if (isArchivedView(item)) continue;
      grouped[kanbanColumnOf(item)].push(item);
    }
    return grouped;
  }, [activeCurrentChildren]);

  const gatePreflight = useMemo(() => {
    if (!currentNode || !currentRootTree) return null;
    return preflightSpawnGate(currentRootTree, currentNode, {
      allowWrite: spawnAllowWrite,
      allowOutbound: spawnAllowOutbound,
      workspaceMode: spawnMode,
      autoCommit: spawnAutoCommit,
      maxDepth: spawnMaxDepth,
      maxActiveChildren: spawnMaxChildren,
    });
  }, [currentNode, currentRootTree, spawnAllowWrite, spawnAllowOutbound, spawnMode, spawnAutoCommit, spawnMaxDepth, spawnMaxChildren]);

  const drillInto = (target: SessionTreeView, preferTab?: NodeTabId) => {
    if (embeddedSession) {
      navigate({
        name: "session",
        mid: target.node.machine_id,
        sid: sessionTreeRuntimeID(target.node),
        view: preferTab === "chat" ? "chat" : (target.children?.length ?? 0) > 0 ? "board" : "chat",
      });
      return;
    }
    setPendingTab(preferTab ?? null);
    const full = routePathForNode(allTrees, nodeKey(target.node));
    if (full.length > 0) {
      goTreeRoute(full);
      return;
    }
    const seg = encodeNodeSegment(target.node);
    goTreeRoute(currentView ? [...canonicalPath, seg] : [seg]);
  };

  const renderProjectedBranch = (tv: SessionTreeView, depth = 0): ReactNode => {
    const k = nodeKey(tv.node);
    const kids = tv.children ?? [];
    const defaultExpanded = kids.length > 0 && Boolean(tv.projection?.auto_expand);
    const isExpanded = k in expandedParents ? expandedParents[k] : defaultExpanded;
    return (
      <div key={k}>
        <DenseSessionRow
          view={tv}
          depth={depth}
          expanded={isExpanded}
          todo={tv.node.todo_id ? todoById.get(tv.node.todo_id) ?? null : null}
          machineName={machineLabel(tv.node.machine_id)}
          onToggleExpand={
            kids.length > 0
              ? () =>
                  setExpandedParents((prev) => ({
                    ...prev,
                    [k]: !isExpanded,
                  }))
              : undefined
          }
          onDrillDown={drillInto}
        />
        {isExpanded && kids.length > 0 && (
          <div className="divide-y divide-line border-t border-line/70">
            {kids.map((child) => renderProjectedBranch(child, depth + 1))}
          </div>
        )}
      </div>
    );
  };

  const goUp = () => {
    setPendingTab(null);
    if (canonicalPath.length <= 1) {
      goTreeRoute([]);
      return;
    }
    goTreeRoute(canonicalPath.slice(0, -1));
  };

  const ensurePersisted = async (node: SessionTreeNode) => {
    if (persistedKeys.has(nodeKey(node))) return;
    await adapter.registerRoot({
      machine_id: node.machine_id,
      session_id: node.session_id,
      kind: node.kind,
      title: node.title,
      workspace: node.workspace,
      policy: node.policy,
    });
  };

  const handleCreateRoot = async () => {
    const sid = `sess-${Date.now().toString(36).slice(-4)}`;
    try {
      const created = await adapter.registerRoot({
        machine_id: defaultMachineId,
        session_id: sid,
        kind: rootKind,
        title: rootTitle.trim() || `${t("session-tree.default_new_session_title")} ${sid}`,
        workspace: { mode: "shared_ro", path: rootPath.trim(), auto_commit: false },
        policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true, allow_outbound: false },
      });
      setRootOpen(false);
      setRootTitle("");
      setRootPath("");
      toast(t("session-tree.toast_root_created", { title: resolveNodeDisplayTitle(created, getState()) }));
      await refresh();
      goTreeRoute([encodeNodeSegment(created)]);
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleSpawn = async () => {
    if (!currentNode || spawning.current) return;
    const trimmedPath = spawnPath.trim();
    const intent = sessionTreeSpawnIntent(spawnIntent.current, {
      parent_machine_id: currentNode.machine_id,
      parent_session_id: currentNode.session_id,
      kind: spawnKind,
      title:
        spawnTitle.trim() ||
        (spawnAllowWrite
          ? t("session-tree.default_spawn_write_title", { depth: currentNode.depth + 1 })
          : t("session-tree.default_spawn_ro_title", { depth: currentNode.depth + 1 })),
      default_pool: spawnPool || undefined,
      create_todo: spawnTodoMode === "auto" || undefined,
      todo_id: spawnTodoMode === "existing" ? spawnTodoId || undefined : undefined,
      create_worktree: spawnAllowWrite,
      workspace: {
        mode: spawnMode,
        path: trimmedPath || undefined,
        base_cwd: trimmedPath || undefined,
        branch: spawnBranch.trim() || undefined,
        auto_commit: spawnAutoCommit,
      },
      policy: {
        max_depth: spawnMaxDepth,
        max_active_children: spawnMaxChildren,
        allow_write: spawnAllowWrite,
        allow_outbound: spawnAllowOutbound,
      },
    });
    spawnIntent.current = intent;
    saveSessionTreeSpawn(currentNode, intent);
    spawning.current = true;
    setSpawnSubmitting(true);
    try {
      await ensurePersisted(currentNode);
      const created = await adapter.spawnChild(intent);
      spawnIntent.current = undefined;
      saveSessionTreeSpawn(currentNode);
      setSpawnOpen(false);
      setSpawnTitle("");
      setSpawnBranch("");
      setSpawnPath("");
      setSpawnTodoMode("none");
      setSpawnTodoId("");
      const spawnedTitle = resolveNodeDisplayTitle(created, getState());
      toast(
        created.todo_id
          ? t("session-tree.toast_spawned_with_todo", { title: spawnedTitle })
          : t("session-tree.toast_spawned", { title: spawnedTitle }),
      );
      await Promise.all([refresh(), refreshTodos()]);
      setNodeTab("board");
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    } finally {
      spawning.current = false;
      setSpawnSubmitting(false);
    }
  };

  const handleSaveConfig = async (req: SessionTreeConfigRequest) => {
    if (!currentNode) return;
    await ensurePersisted(currentNode);
    await adapter.updateConfig(req);
    await refresh();
  };

  const handleReparent = async (req: SessionTreeReparentRequest) => {
    if (!currentNode) return;
    await ensurePersisted(currentNode);
    if (req.new_parent_machine_id && req.new_parent_session_id) {
      const targetKey = nodeKey({ machine_id: req.new_parent_machine_id, session_id: req.new_parent_session_id });
      if (!persistedKeys.has(targetKey)) {
        const targetTree = allTrees.find((t) => nodeKey(t.node) === targetKey);
        if (targetTree) await ensurePersisted(targetTree.node);
      }
    }
    const updated = await adapter.reparent(req);
    const list = await refresh();
    if (list) {
      const nextPath = routePathForNode(list, nodeKey(updated));
      if (nextPath.length > 0) {
        setPendingTab("config");
        goTreeRoute(nextPath, true);
      }
    }
  };

  const handleMoveState = async (node: SessionTreeNode, state: SessionTreeState, dirty?: boolean, summary?: string) => {
    try {
      await adapter.updateState({
        machine_id: node.machine_id,
        session_id: node.session_id,
        state,
        dirty,
        artifact_summary: summary,
      });
      toast(t("session-tree.toast_state_updated", { title: resolveNodeDisplayTitle(node, getState()), state: stateLabel(state) }));
      await Promise.all([refresh(), refreshTodos()]);
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleCancelSubtree = async () => {
    if (!currentNode) return;
    try {
      const res = await adapter.cancelSubtree({
        machine_id: currentNode.machine_id,
        session_id: currentNode.session_id,
        reason: t("session-tree.cancel_reason_board"),
      });
      setLastCancel(res);
      toast(
        t("session-tree.toast_canceled_subtree", {
          canceled: res.canceled.length,
          preserved: res.preserved_worktrees?.length ?? 0,
        }),
      );
      await refresh();
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const treeActive = currentRootTree ? flattenTree(currentRootTree).filter((n) => !isTerminalState(n.state)).length : 0;
  const directActive =
    currentRootTree && currentNode
      ? flattenTree(currentRootTree).filter(
          (n) => !isTerminalState(n.state) && n.parent_machine_id === currentNode.machine_id && n.parent_session_id === currentNode.session_id,
        ).length
      : 0;
  const canSpawnHere = Boolean(
    currentNode && !isTerminalState(currentNode.state) && currentNode.depth < currentNode.policy.max_depth,
  );
  const missingRouteNode = !loading && !error && (embeddedSession ? !currentNode : path.length > 0 && !currentNode);

  const isAssistantConversation = Boolean(
    currentNode &&
      assistantState &&
      (currentNode.session_id === assistantState.main ||
        assistantState.conversations.some((c) => c.session_id === currentNode.session_id)),
  );

  if (folderMode && !currentNode) {
    return (
      <ProjectFoldersPanel
        onToggleSidebar={onToggleSidebar}
        onSwitchToSessionTree={() => goTreeRoute([])}
      />
    );
  }

  return (
    <div className="flex h-full flex-col bg-page">
      {/* Unified Top Bar with Interactive Multi-Level Breadcrumb */}
      <header className={cx("flex shrink-0 items-center gap-2 border-b border-line bg-surface px-3 sm:px-4", embeddedSession ? "h-10" : "h-12")}>
        {!embeddedSession && onToggleSidebar && <IconButton icon="sidebar" label={t("session-tree.toggle_sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
        {!embeddedSession && currentNode && <IconButton icon="chevronLeft" label={t("session-tree.go_back")} onClick={goUp} />}
        <Icon name="workflow" size={embeddedSession ? 14 : 16} className="shrink-0 text-accent" />

        <nav aria-label={t("session-tree.breadcrumb_aria")} className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto text-sm">
          {!embeddedSession && (
            <button
              type="button"
              onClick={() => {
                setPendingTab(null);
                goTreeRoute([]);
              }}
              className={cx(
                "shrink-0 rounded-control px-1.5 py-0.5 transition-colors hover:bg-field",
                !currentNode ? "font-semibold text-ink" : "text-ink-3 hover:text-ink",
              )}
            >
              {t("session-tree.title_sessions")}
            </button>
          )}
          {!embeddedSession && !currentNode && (
            <div className="ml-1 hidden items-center gap-2 text-[11px] text-ink-3 sm:flex">
              {rootCounts.running > 0 && (
                <span className="inline-flex items-center gap-1 text-green">
                  <span className="h-1.5 w-1.5 rounded-full bg-green" />
                  {t("session-tree.header_running", { count: rootCounts.running })}
                </span>
              )}
              {rootCounts.attention > 0 && (
                <span className="inline-flex items-center gap-1 text-orange">
                  <span className="h-1.5 w-1.5 rounded-full bg-orange" />
                  {t("session-tree.header_attention", { count: rootCounts.attention })}
                </span>
              )}
            </div>
          )}
          {ancestors.map((ancestor, idx) => {
            const isLast = idx === ancestors.length - 1;
            return (
              <span key={nodeKey(ancestor)} className="flex min-w-0 shrink-0 items-center gap-1">
                {(!embeddedSession || idx > 0) && <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />}
                <button
                  type="button"
                  onClick={() => {
                    if (embeddedSession) {
                      if (!isLast) {
                        navigate({
                          name: "session",
                          mid: ancestor.machine_id,
                          sid: sessionTreeRuntimeID(ancestor),
                          view: "board",
                        });
                      }
                      return;
                    }
                    setPendingTab(null);
                    goTreeRoute(canonicalPath.slice(0, idx + 1));
                  }}
                  className={cx(
                    "max-w-[200px] truncate rounded-control px-1.5 py-0.5 transition-colors hover:bg-field",
                    isLast ? "font-semibold text-ink" : "text-ink-3 hover:text-ink",
                  )}
                >
                  {resolveNodeDisplayTitle(ancestor, getState())}
                </button>
              </span>
            );
          })}
        </nav>

        <div className="flex shrink-0 items-center gap-1.5">
          {currentNode?.todo_id && (
            <button
              type="button"
              onClick={() => navigate({ name: "todos", id: currentNode.todo_id })}
              title={todoById.get(currentNode.todo_id)?.title || currentNode.todo_id}
              className="hidden shrink-0 items-center gap-1 rounded-control border border-line bg-field px-2 py-1 text-xs text-accent-ink transition-colors hover:border-accent sm:inline-flex"
            >
              <Icon name="todo" size={12} />
              <span className="max-w-[120px] truncate">{todoById.get(currentNode.todo_id)?.title || t("session-tree.linked_todo_fallback")}</span>
            </button>
          )}
          {currentNode ? (
            <>
              <div className="flex items-center rounded-control border border-line bg-field p-0.5">
                <button
                  type="button"
                  onClick={() => setNodeTab("board")}
                  className={cx(
                    "rounded-control px-2 py-0.5 text-xs transition-colors",
                    nodeTab === "board" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                  )}
                >
                  {t("session-tree.tab_board", { count: activeCurrentChildren.length })}
                </button>
                {!embeddedSession && (
                  <button
                    type="button"
                    onClick={() => setNodeTab("chat")}
                    className={cx(
                      "rounded-control px-2 py-0.5 text-xs transition-colors",
                      nodeTab === "chat" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    {t("session-tree.tab_chat")}
                  </button>
                )}
                <button
                  type="button"
                  onClick={() => setNodeTab("config")}
                  className={cx(
                    "rounded-control px-2 py-0.5 text-xs transition-colors",
                    nodeTab === "config" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                  )}
                >
                  {t("session-tree.tab_config")}
                  {(currentNode.directories?.length ?? 0) > 0 ? ` (${currentNode.directories!.length})` : ""}
                </button>
              </div>
              {currentNode.state === "in_review" && (
                <Button
                  tone="primary"
                  size="sm"
                  icon="check"
                  onClick={() => void handleMoveState(currentNode, "completed", false, t("session-tree.approve_summary"))}
                >
                  {t("session-tree.action_approve")}
                </Button>
              )}
              <Button tone="primary" size="sm" icon="plus" disabled={!canSpawnHere} onClick={() => setSpawnOpen(true)}>
                {t("session-tree.action_spawn")}
              </Button>
            </>
          ) : (
            <>
              {!embeddedSession && projectsOn && (
                <Button tone="secondary" size="sm" onClick={() => goTreeRoute(["projects"])}>
                  {t("session-tree.project_projects")}
                </Button>
              )}
              <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
                {t("session-tree.action_new_session")}
              </Button>
            </>
          )}
        </div>
      </header>

      {/* Compact Dirty Worktree / Cancel Notice Strip */}
      {currentNode && (currentNode.workspace.dirty || lastCancel) && (
        <div className="shrink-0 border-b border-line bg-surface px-4 py-2 text-xs">
          {currentNode.workspace.dirty && (
            <div className="flex flex-wrap items-center gap-2 text-ink-2">
              <StatePill state={toStatusMark(currentNode.state)} waiting={currentNode.state === "waiting"} />
              <span className="rounded bg-field px-1.5 py-0.5 text-orange">{t("session-tree.banner_dirty_no_autocommit")}</span>
              <span className="font-mono text-ink-3">{currentNode.workspace.path || currentNode.workspace.branch || "-"}</span>
            </div>
          )}
          {lastCancel && (
            <div className={cx("flex items-center justify-between rounded-control border border-line bg-page px-3 py-1.5", currentNode.workspace.dirty && "mt-1.5")}>
              <span className="text-ink-2">
                {t("session-tree.banner_canceled_notice", {
                  canceled: lastCancel.canceled.length,
                  preserved: lastCancel.preserved_worktrees?.length ?? 0,
                })}
              </span>
              <button type="button" onClick={() => setLastCancel(null)} className="text-ink-3 hover:text-ink">
                {t("session-tree.action_dismiss")}
              </button>
            </div>
          )}
        </div>
      )}

      {/* Main Workspace Area */}
      {loading ? (
        <div className="p-6">
          <Loading label={t("session-tree.loading_sessions")} />
        </div>
      ) : error ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <Icon name="workflow" size={28} className="text-ink-3" />
          <h2 className="text-base font-semibold text-ink">{t("session-tree.load_error")}</h2>
          <p className="max-w-sm text-sm text-ink-3">{error}</p>
          <Button tone="secondary" onClick={() => void refresh()}>
            {t("session-tree.action_retry")}
          </Button>
        </div>
      ) : missingRouteNode ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <Icon name="workflow" size={28} className="text-ink-3" />
          <h2 className="text-base font-semibold text-ink">{t("session-tree.node_not_found")}</h2>
          <p className="max-w-sm font-mono text-xs text-ink-3">/{["session-tree", ...path].join("/")}</p>
          <Button tone="secondary" onClick={() => goTreeRoute([])}>
            {t("session-tree.action_back_to_list")}
          </Button>
        </div>
      ) : !currentNode ? (
        /* ── Root Level (/session-tree): High-density Sessions Workbench ── */
        <main className="min-h-0 flex-1 overflow-y-auto px-3 py-3 sm:px-5 sm:py-4">
          <div className="mx-auto max-w-6xl">
            {/* Compact Single-Strip Workbench Controls */}
            <div className="mb-3 flex flex-wrap items-center gap-2">
              {/* View Segmented Control */}
              <div className="flex items-center rounded-control border border-line bg-field p-0.5">
                {(
                  [
                    ["active", t("session-tree.view_active"), rootCounts.active],
                    ["attention", t("session-tree.view_attention"), rootCounts.attention],
                    ["trees", t("session-tree.view_trees"), rootCounts.trees],
                    ["all", t("session-tree.view_all"), rootCounts.total],
                  ] as const
                ).map(([id, label, count]) => (
                  <button
                    key={id}
                    type="button"
                    onClick={() => {
                      setViewFilter(id);
                      if (id === "all" && !dormantForestLoaded) {
                        void loadDormantForest();
                      }
                    }}
                    className={cx(
                      "inline-flex items-center gap-1 rounded-control px-2.5 py-1 text-xs transition-colors",
                      viewFilter === id
                        ? "bg-surface font-medium text-ink shadow-xs"
                        : "text-ink-3 hover:text-ink",
                    )}
                  >
                    <span>{label}</span>
                    <span
                      className={cx(
                        "font-mono text-[10.5px] tabular-nums",
                        id === "attention" && count > 0 ? "font-semibold text-orange" : "text-ink-3",
                      )}
                    >
                      {count}
                    </span>
                  </button>
                ))}
              </div>

              {/* Search Input */}
              <div className="relative min-w-[180px] flex-1 sm:max-w-[280px]">
                <Icon
                  name="search"
                  size={13}
                  className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-ink-3"
                />
                <input
                  type="text"
                  value={searchQuery}
                  onChange={(e) => setSearchQuery(e.target.value)}
                  placeholder={t("session-tree.search_placeholder")}
                  aria-label={t("session-tree.search_aria")}
                  className="h-8 w-full rounded-control border border-line bg-surface pl-8 pr-7 text-xs text-ink outline-none placeholder:text-ink-3 focus:border-accent"
                />
                {searchQuery && (
                  <button
                    type="button"
                    onClick={() => setSearchQuery("")}
                    aria-label={t("session-tree.clear_search")}
                    className="absolute right-2 top-1/2 -translate-y-1/2 text-ink-3 hover:text-ink"
                  >
                    <Icon name="x" size={12} />
                  </button>
                )}
              </div>

              {/* Machine Filter (when >1 machine) */}
              {machineOptions.length > 1 && (
                <div className="flex items-center rounded-control border border-line bg-field p-0.5">
                  <button
                    type="button"
                    onClick={() => setMachineFilter("all")}
                    className={cx(
                      "rounded-control px-2 py-1 text-[11.5px] transition-colors",
                      machineFilter === "all" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    {t("session-tree.filter_all_machines")}
                  </button>
                  {machineOptions.map((m) => (
                    <button
                      key={m.id}
                      type="button"
                      onClick={() => setMachineFilter(m.id)}
                      className={cx(
                        "rounded-control px-2 py-1 font-mono text-[11px] transition-colors",
                        machineFilter === m.id ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                      )}
                    >
                      {m.name}
                    </button>
                  ))}
                </div>
              )}

              {/* Group-by Toggle */}
              <div className="ml-auto flex items-center rounded-control border border-line bg-field p-0.5">
                {(
                  [
                    ["status", t("session-tree.group_by_status")],
                    ["project", t("session-tree.group_by_project")],
                    ["machine", t("session-tree.group_by_machine")],
                  ] as const
                ).map(([id, label]) => (
                  <button
                    key={id}
                    type="button"
                    onClick={() => setGroupBy(id)}
                    className={cx(
                      "rounded-control px-2 py-1 text-[11.5px] transition-colors",
                      groupBy === id ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    {label}
                  </button>
                ))}
              </div>
            </div>

            {rootSections.length === 0 ? (
              <div className="flex flex-col items-center gap-3 rounded-card border border-line bg-surface p-8 text-center">
                <Icon name="workflow" size={24} className="text-ink-3" />
                <p className="text-sm text-ink-2">
                  {searchQuery.trim()
                    ? t("session-tree.empty_search", { query: searchQuery.trim() })
                    : t("session-tree.empty_filter")}
                </p>
                <div className="flex items-center gap-2">
                  {(searchQuery.trim() || viewFilter !== "all" || machineFilter !== "all") && (
                    <Button
                      tone="secondary"
                      size="sm"
                      onClick={() => {
                        setSearchQuery("");
                        setViewFilter("all");
                        setMachineFilter("all");
                      }}
                    >
                      {t("session-tree.action_reset_filters")}
                    </Button>
                  )}
                  <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
                    {t("session-tree.action_new_session")}
                  </Button>
                </div>
              </div>
            ) : (
              <div className="space-y-3">
                {/* Subtle Desktop Column Legend */}
                <div className="hidden items-center gap-2.5 px-3 text-[10.5px] font-medium text-ink-3 md:flex">
                  <span className="w-2.5 shrink-0" />
                  <span className="min-w-0 flex-1">{t("session-tree.col_session_status")}</span>
                  <span className="w-[168px] shrink-0">{t("session-tree.col_project_branch")}</span>
                  <span className="hidden w-[184px] shrink-0 text-right lg:block">{t("session-tree.col_engine_model_context")}</span>
                  <span className="w-[66px] shrink-0 text-right">{t("session-tree.col_machine")}</span>
                  <span className="w-[56px] shrink-0 text-right">{t("session-tree.col_activity_time")}</span>
                  <span className="w-[56px] shrink-0 text-right">{t("session-tree.col_actions")}</span>
                </div>

                {rootSections.map((section) => {
                  const collapsed =
                    section.id in collapsedOverrides
                      ? collapsedOverrides[section.id]
                      : Boolean(section.defaultCollapsed);
                  const isHistorySection = section.bucket === "history";
                  const visibleItems =
                    isHistorySection && !collapsed && section.items.length > historyLimit
                      ? section.items.slice(0, historyLimit)
                      : section.items;
                  const remainingCount = section.items.length - visibleItems.length;

                  return (
                    <section key={section.id} className="overflow-hidden rounded-card border border-line bg-surface">
                      <button
                        type="button"
                        onClick={() =>
                          setCollapsedOverrides((prev) => ({ ...prev, [section.id]: !collapsed }))
                        }
                        className="flex w-full items-center justify-between gap-2 bg-field/55 px-3 py-1.5 text-left transition-colors hover:bg-field"
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <Icon
                            name={collapsed ? "chevronRight" : "chevron"}
                            size={12}
                            className="shrink-0 text-ink-3"
                          />
                          {section.bucket === "running" && (
                            <span className="h-2 w-2 shrink-0 rounded-full bg-green" />
                          )}
                          {section.bucket === "attention" && (
                            <span className="h-2 w-2 shrink-0 rounded-full bg-orange" />
                          )}
                          {section.bucket === "idle" && (
                            <span className="h-2 w-2 shrink-0 rounded-full bg-ink-3/60" />
                          )}
                          {section.bucket === "history" && (
                            <Icon name="history" size={12} className="shrink-0 text-ink-3" />
                          )}
                          <span className="truncate text-xs font-semibold text-ink">{section.label}</span>
                          <span className="rounded-full bg-surface px-1.5 py-0.5 font-mono text-[10.5px] tabular-nums text-ink-3">
                            {section.items.length}
                          </span>
                          {!section.bucket && section.attentionCount > 0 && (
                            <span className="rounded bg-orange/12 px-1.5 py-0.5 text-[10px] font-medium text-orange">
                              {t("session-tree.section_attention", { count: section.attentionCount })}
                            </span>
                          )}
                          {!section.bucket && section.activeCount > 0 && (
                            <span className="rounded bg-green/10 px-1.5 py-0.5 text-[10px] font-medium text-green">
                              {t("session-tree.section_running", { count: section.activeCount })}
                            </span>
                          )}
                        </div>
                        <span className="shrink-0 text-[11px] text-ink-3">
                          {collapsed ? t("session-tree.section_click_expand") : ""}
                        </span>
                      </button>

                      {!collapsed && (
                        <div className="divide-y divide-line">
                          {visibleItems.map((tv) => renderProjectedBranch(tv, 0))}

                          {remainingCount > 0 && (
                            <div className="flex items-center justify-center gap-3 bg-field/30 px-3 py-2 text-xs">
                              <button
                                type="button"
                                onClick={() => setHistoryLimit((n) => n + 40)}
                                className="font-medium text-accent-ink hover:underline"
                              >
                                {t("session-tree.section_show_more", { count: remainingCount })}
                              </button>
                              <span className="text-ink-3">·</span>
                              <button
                                type="button"
                                onClick={() => setHistoryLimit(section.items.length)}
                                className="text-ink-3 hover:text-ink"
                              >
                                {t("session-tree.section_expand_all")}
                              </button>
                            </div>
                          )}
                        </div>
                      )}
                    </section>
                  );
                })}
              </div>
            )}
            {viewFilter !== "all" && rootCounts.history > 0 && !dormantForestLoaded && (
              <div className="mt-3 flex justify-center">
                <button
                  type="button"
                  data-testid="root-dormant-sessions-toggle"
                  disabled={dormantForestLoading}
                  onClick={() => {
                    setViewFilter("all");
                    void loadDormantForest();
                  }}
                  className="inline-flex items-center gap-1.5 rounded-control border border-line bg-surface px-3 py-1.5 text-xs text-ink-3 transition-colors hover:border-accent hover:text-ink disabled:opacity-60"
                >
                  <Icon name="history" size={12} />
                  <span>
                    {dormantForestLoading
                      ? t("session-tree.loading_dormant_sessions")
                      : t("session-tree.show_dormant_sessions", { count: rootCounts.history })}
                  </span>
                </button>
              </div>
            )}
          </div>
        </main>
      ) : nodeTab === "chat" ? (
        /* ── Embedded Persona Native ChatView ── */
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
          <ChatView
            key={JSON.stringify([currentNode.machine_id, sessionTreeRuntimeID(currentNode)])}
            mid={currentNode.machine_id}
            sid={sessionTreeRuntimeID(currentNode)}
            assistant={isAssistantConversation}
            embedded
          />
        </div>
      ) : nodeTab === "config" ? (
        /* ── Directory Group, Defaults, Reparenting & Policy Inspector ── */
        <SessionConfigTab
          node={currentNode}
          allTrees={allTrees}
          pools={pools}
          directActive={directActive}
          treeActive={treeActive}
          onSaveConfig={handleSaveConfig}
          onReparent={handleReparent}
          onCancelSubtree={handleCancelSubtree}
        />
      ) : (
        /* ── Multica Kanban Board / List of THIS Session's Direct Sub-sessions ── */
        <main className="min-h-0 flex-1 overflow-y-auto p-4">
          {activeCurrentChildren.length === 0 && currentDormantChildrenCount === 0 ? (
            <div className="mx-auto mt-8 flex max-w-md flex-col items-center gap-3 rounded-card border border-line bg-surface p-6 text-center">
              <Icon name="workflow" size={26} className="text-ink-3" />
              <h2 className="text-sm font-semibold text-ink">{t("session-tree.empty_children_title")}</h2>
              <p className="text-xs text-ink-3">
                {canSpawnHere
                  ? t("session-tree.empty_children_leaf_hint", {
                      depth: `${currentNode.depth + 1}/${currentNode.policy.max_depth}`,
                    })
                  : isTerminalState(currentNode.state)
                    ? t("session-tree.empty_children_terminal_hint", { state: stateLabel(currentNode.state) })
                    : t("session-tree.empty_children_depth_limit", {
                        maxDepth: `${currentNode.depth}/${currentNode.policy.max_depth}`,
                      })}
              </p>
              <div className="flex gap-2">
                <Button
                  tone="secondary"
                  size="sm"
                  icon="chat"
                  onClick={() => (embeddedSession ? embeddedSession.onOpenChat() : setNodeTab("chat"))}
                >
                  {t("session-tree.action_open_chat")}
                </Button>
                {canSpawnHere && (
                  <Button tone="primary" size="sm" icon="plus" onClick={() => setSpawnOpen(true)}>
                    {t("session-tree.action_spawn_child")}
                  </Button>
                )}
              </div>
            </div>
          ) : (
            <>
              <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-3">
                  <span className="text-xs text-ink-3">
                    {t("session-tree.board_children_summary", { count: activeCurrentChildren.length })}
                  </span>
                  {currentDormantChildrenCount > 0 && (
                    <button
                      type="button"
                      data-testid="board-dormant-sessions-toggle"
                      aria-expanded={nodeDormantOpen}
                      disabled={nodeDormantLoading}
                      onClick={() => void handleToggleNodeDormant()}
                      className="inline-flex items-center gap-1 rounded-control border border-line bg-surface px-2 py-0.5 text-xs text-ink-3 transition-colors hover:border-accent hover:text-ink disabled:opacity-60"
                    >
                      <Icon name={nodeDormantOpen ? "chevron" : "chevronRight"} size={11} />
                      <span>
                        {nodeDormantLoading
                          ? t("session-tree.loading_dormant_sessions")
                          : nodeDormantOpen
                            ? t("session-tree.hide_dormant_sessions")
                            : t("session-tree.show_dormant_sessions", { count: currentDormantChildrenCount })}
                      </span>
                    </button>
                  )}
                </div>
                <div className="flex items-center rounded-control border border-line bg-field p-0.5">
                  <button
                    type="button"
                    onClick={() => setBoardLayout("board")}
                    className={cx(
                      "rounded-control px-2 py-0.5 text-xs",
                      boardLayout === "board" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    {t("session-tree.mode_board")}
                  </button>
                  <button
                    type="button"
                    onClick={() => setBoardLayout("list")}
                    className={cx(
                      "rounded-control px-2 py-0.5 text-xs",
                      boardLayout === "list" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    {t("session-tree.mode_list")}
                  </button>
                </div>
              </div>

              {boardLayout === "board" ? (
                <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-4">
                  {KANBAN_COLUMNS.map((col) => {
                    const colItems = byColumn[col.id];
                    const colLabel = t(col.labelKey);
                    return (
                      <section
                        key={col.id}
                        data-kanban-column={col.id}
                        className="flex min-h-[240px] flex-col rounded-card border border-line bg-field p-2.5"
                      >
                        <div className="mb-2.5 flex items-center justify-between px-1">
                          <div className="flex items-center gap-2">
                            <h2 className="text-xs font-semibold text-ink-2">{colLabel}</h2>
                            <span className="rounded-full bg-surface px-2 py-0.5 font-mono text-[11px] text-ink-3">
                              {colItems.length}
                            </span>
                          </div>
                          {canSpawnHere && (
                            <IconButton
                              icon="plus"
                              size={14}
                              label={t("session-tree.spawn_under_tooltip", { title: colLabel })}
                              onClick={() => setSpawnOpen(true)}
                            />
                          )}
                        </div>
                        <div className="flex flex-1 flex-col gap-2">
                          {colItems.length === 0 ? (
                            <div className="flex flex-1 items-center justify-center rounded-control border border-dashed border-line p-4 text-xs text-ink-3">
                              {t("session-tree.column_empty")}
                            </div>
                          ) : (
                            colItems.map((item) => (
                              <SessionCard
                                key={nodeKey(item.node)}
                                view={item}
                                todo={item.node.todo_id ? todoById.get(item.node.todo_id) ?? null : null}
                                onDrillDown={drillInto}
                                onMoveState={(node, state, dirty, summary) => void handleMoveState(node, state, dirty, summary)}
                              />
                            ))
                          )}
                        </div>
                      </section>
                    );
                  })}
                </div>
              ) : (
                <div className="mx-auto max-w-5xl overflow-hidden rounded-card border border-line bg-surface divide-y divide-line">
                  {activeCurrentChildren.map((item) => {
                    const n = item.node;
                    const p = projectionOf(item);
                    const childCount = (item.children ?? []).filter((ch) => !isDormantSessionView(ch)).length;
                    const workLoc = p.work_location ?? null;
                    const relTime = relativeTime(p.sort_at || n.updated_at);
                    return (
                      <div
                        key={nodeKey(n)}
                        role="button"
                        tabIndex={0}
                        onClick={() => drillInto(item)}
                        onKeyDown={(e) => {
                          if (e.key === "Enter" || e.key === " ") {
                            e.preventDefault();
                            drillInto(item);
                          }
                        }}
                        className="group flex cursor-pointer items-center gap-3 px-3 py-2 transition-colors hover:bg-field/70"
                      >
                        <div className="min-w-0 flex-1">
                          <div className="flex items-center gap-2">
                            {p.worker_name && (
                              <span className="shrink-0 rounded border border-line bg-field px-1.5 py-0.5 font-mono text-[10px] font-medium text-ink-2">
                                {p.worker_name}
                              </span>
                            )}
                            <span className="truncate text-[13px] font-medium text-ink">{p.title || n.title || n.session_id}</span>
                            {p.activity && (
                              <span className="shrink-0 rounded bg-green/10 px-1.5 py-0.5 text-[10px] text-green">{p.activity}</span>
                            )}
                            {workLoc && (
                              <span className="hidden shrink-0 rounded bg-field px-1.5 py-0.5 text-[10.5px] text-ink-2 sm:inline" title={workLoc.path || ""}>
                                {formatWorkLocationLabel(workLoc)}
                              </span>
                            )}
                            {n.workspace.dirty && <span className="shrink-0 text-[10.5px] text-orange">{t("session-tree.badge_dirty")}</span>}
                          </div>
                          <div className="mt-0.5 flex items-center gap-2 text-[11.5px] text-ink-3">
                            {p.preview ? (
                              <span className="truncate">{p.preview}</span>
                            ) : (
                              <span className="font-mono">
                                {n.workspace.mode === "isolated_worktree"
                                  ? t("session-tree.workspace_worktree", {
                                      branch: n.workspace.branch || t("session-tree.workspace_worktree_default"),
                                    })
                                  : t("session-tree.workspace_shared_ro")}
                              </span>
                            )}
                            {childCount > 0 && <span className="shrink-0">· {t("session-tree.children_count", { count: childCount })}</span>}
                          </div>
                        </div>
                        <div className="hidden shrink-0 items-center gap-1.5 font-mono text-[10.5px] text-ink-3 lg:flex">
                          {p.agent && <span className="rounded bg-field px-1.5 py-0.5 text-ink-2">{p.agent}</span>}
                          {p.model && <span className="max-w-[120px] truncate">{p.model}</span>}
                        </div>
                        <span className="hidden w-[54px] shrink-0 text-right font-mono text-[11px] tabular-nums text-ink-3 sm:block">
                          {relTime || "-"}
                        </span>
                        <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} />
                        <div className="flex items-center gap-0.5 opacity-60 group-hover:opacity-100" onClick={(e) => e.stopPropagation()}>
                          <IconButton icon="chat" size={14} label={t("session-tree.action_open_chat")} onClick={() => drillInto(item, "chat")} />
                        </div>
                        <Icon name="chevronRight" size={14} className="shrink-0 text-ink-3" />
                      </div>
                    );
                  })}
                </div>
              )}

              {nodeDormantOpen && resolvedDormantChildren.length > 0 && (
                <section className="mt-4" data-testid="board-dormant-sessions-list">
                  <div className="mb-2 flex items-center gap-1.5 text-xs font-medium text-ink-3">
                    <Icon name="history" size={12} />
                    <span>{t("session-tree.dormant_sessions_heading", { count: resolvedDormantChildren.length })}</span>
                  </div>
                  <div className="grid grid-cols-1 gap-2.5 opacity-80 md:grid-cols-2 xl:grid-cols-4">
                    {resolvedDormantChildren.map((item) => (
                      <SessionCard
                        key={nodeKey(item.node)}
                        view={item}
                        todo={item.node.todo_id ? todoById.get(item.node.todo_id) ?? null : null}
                        onDrillDown={drillInto}
                        onMoveState={(node, state, dirty, summary) => void handleMoveState(node, state, dirty, summary)}
                      />
                    ))}
                  </div>
                </section>
              )}
            </>
          )}
        </main>
      )}

      {/* Native Persona Dialog: New Session */}
      <Dialog
        open={rootOpen}
        onClose={() => setRootOpen(false)}
        title={t("session-tree.dialog_new_session_title")}
        footer={
          <div className="flex justify-end gap-2">
            <Button tone="secondary" onClick={() => setRootOpen(false)}>
              {t("session-tree.action_cancel")}
            </Button>
            <Button tone="primary" onClick={() => void handleCreateRoot()}>
              {t("session-tree.action_create")}
            </Button>
          </div>
        }
      >
        <div className="space-y-3">
          <label className="block text-xs text-ink-3">
            {t("session-tree.field_title")}
            <input value={rootTitle} onChange={(e) => setRootTitle(e.target.value)} placeholder={t("session-tree.placeholder_root_title")} className={cx(field, "mt-1")} />
          </label>
          <label className="block text-xs text-ink-3">
            {t("session-tree.field_kind_optional")}
            <select value={rootKind} onChange={(e) => setRootKind(e.target.value as SessionTreeNodeKind)} className={cx(field, "mt-1")}>
              <option value="session">{t("session-tree.kind_option_session")}</option>
              <option value="project">{t("session-tree.kind_option_project")}</option>
              <option value="issue">{t("session-tree.kind_option_issue")}</option>
            </select>
          </label>
          <label className="block text-xs text-ink-3">
            {t("session-tree.field_initial_dir")}
            <input
              value={rootPath}
              onChange={(e) => setRootPath(e.target.value)}
              placeholder={t("session-tree.hint_initial_dir")}
              className={cx(field, "mt-1 font-mono")}
            />
          </label>
        </div>
      </Dialog>

      {/* Native Persona Dialog: Spawn Sub-session */}
      <Dialog
        open={spawnOpen}
        onClose={() => setSpawnOpen(false)}
        title={
          currentNode
            ? t("session-tree.dialog_spawn_title_under", { title: resolveNodeDisplayTitle(currentNode, getState()) })
            : t("session-tree.dialog_spawn_title")
        }
        footer={
          <div className="flex justify-end gap-2">
            <Button tone="secondary" onClick={() => setSpawnOpen(false)}>
              {t("session-tree.action_cancel")}
            </Button>
            <Button tone="primary" disabled={spawnSubmitting} onClick={() => void handleSpawn()}>
              {t("session-tree.action_spawn")}
            </Button>
          </div>
        }
      >
        <div className="space-y-3 text-sm">
          {spawnAllowWrite && <p className="text-sm text-ink-2">{t("session-tree.writer_boundary_advisory")}</p>}
          <input value={spawnTitle} onChange={(e) => setSpawnTitle(e.target.value)} placeholder={t("session-tree.placeholder_spawn_title")} className={field} />
          <div className="grid grid-cols-2 gap-2">
            <select
              value={spawnKind}
              onChange={(e) => {
                const next = e.target.value as SessionTreeNodeKind;
                setSpawnKind(next);
                if (next === "issue" && spawnTodoMode === "none") {
                  setSpawnTodoMode("auto");
                }
              }}
              className={field}
            >
              <option value="session">{t("session-tree.kind_session")}</option>
              <option value="issue">{t("session-tree.kind_option_issue_todo")}</option>
              <option value="project">{t("session-tree.kind_option_project")}</option>
            </select>
            <select value={spawnMode} onChange={(e) => setSpawnMode(e.target.value as WorkspaceMode)} className={field}>
              <option value="isolated_worktree">{t("session-tree.workspace_mode_worktree")}</option>
              <option value="shared_ro">{t("session-tree.workspace_mode_shared_ro")}</option>
            </select>
          </div>
          <div className="space-y-1.5">
            <label className="block text-xs text-ink-3">
              {t("session-tree.field_bind_todo")}
              <select
                value={spawnTodoMode}
                onChange={(e) => setSpawnTodoMode(e.target.value as "none" | "auto" | "existing")}
                className={cx(field, "mt-1")}
              >
                <option value="none">{t("session-tree.todo_mode_none")}</option>
                <option value="auto">{t("session-tree.todo_mode_auto")}</option>
                <option value="existing">{t("session-tree.todo_mode_existing")}</option>
              </select>
            </label>
            {spawnTodoMode === "existing" && (
              <select
                value={spawnTodoId}
                onChange={(e) => setSpawnTodoId(e.target.value)}
                className={field}
              >
                <option value="">{t("session-tree.todo_select_placeholder")}</option>
                {openTodos.map((td) => (
                  <option key={td.id} value={td.id}>
                    {td.title}
                  </option>
                ))}
              </select>
            )}
          </div>
          <div className="space-y-1.5">
            <label className="block text-xs text-ink-3">
              {t("session-tree.field_work_dir_optional")}
              <input
                value={spawnPath}
                onChange={(e) => setSpawnPath(e.target.value)}
                placeholder={t("session-tree.placeholder_work_dir")}
                className={cx(field, "mt-1 font-mono")}
              />
            </label>
            {currentNode && dirContext.directories.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                <span className="text-ink-3">
                  {dirContext.owner && nodeKey(dirContext.owner) !== nodeKey(currentNode)
                    ? t("session-tree.quick_pick_dir_owner", { owner: resolveNodeDisplayTitle(dirContext.owner, getState()) })
                    : t("session-tree.quick_pick_dir")}
                </span>
                <button
                  type="button"
                  onClick={() => setSpawnPath("")}
                  className={cx(
                    "rounded-control border px-2 py-0.5 transition-colors",
                    spawnPath === "" ? "border-accent bg-surface text-ink" : "border-line bg-field text-ink-2 hover:border-accent",
                  )}
                >
                  {t("session-tree.quick_pick_none")}
                </button>
                {dirContext.directories
                  .filter((d) => d.machine_id === currentNode.machine_id)
                  .map((d, i) => (
                    <button
                      key={`${d.path}-${i}`}
                      type="button"
                      onClick={() => setSpawnPath(d.path)}
                      className={cx(
                        "rounded-control border px-2 py-0.5 font-mono transition-colors",
                        spawnPath === d.path ? "border-accent bg-surface text-ink" : "border-line bg-field text-ink-2 hover:border-accent",
                      )}
                    >
                      {d.role === "primary" ? t("session-tree.dir_role_primary") : d.label || t("session-tree.dir_role_secondary")}: {d.path}
                    </button>
                  ))}
              </div>
            )}
          </div>
          {pools.length > 0 && (
            <label className="block text-xs text-ink-3">
              {t("session-tree.field_pool_optional")}
              <select value={spawnPool} onChange={(e) => setSpawnPool(e.target.value)} className={cx(field, "mt-1")}>
                <option value="">{t("session-tree.pool_option_inherit")}</option>
                {pools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name ? `${p.name} (${p.id})` : p.id}
                  </option>
                ))}
              </select>
            </label>
          )}
          <input value={spawnBranch} onChange={(e) => setSpawnBranch(e.target.value)} placeholder={t("session-tree.field_branch_optional")} className={cx(field, "font-mono")} />
          <div className="flex flex-wrap gap-4 text-xs text-ink-2">
            <label className="flex items-center gap-1.5">
              <input
                type="checkbox"
                checked={spawnAllowWrite}
                onChange={(e) => {
                  setSpawnAllowWrite(e.target.checked);
                  setSpawnMode(e.target.checked ? "isolated_worktree" : "shared_ro");
                }}
              />
              {t("session-tree.flag_allow_write")}
            </label>
            <label className="flex items-center gap-1.5">
              <input type="checkbox" checked={spawnAllowOutbound} onChange={(e) => setSpawnAllowOutbound(e.target.checked)} />
              {t("session-tree.flag_allow_outbound")}
            </label>
            <label className="flex items-center gap-1.5 text-red">
              <input type="checkbox" checked={spawnAutoCommit} onChange={(e) => setSpawnAutoCommit(e.target.checked)} />
              {t("session-tree.flag_auto_commit_forbidden")}
            </label>
          </div>
          <div className="grid grid-cols-2 gap-2 text-xs text-ink-3">
            <label>
              {t("session-tree.field_max_depth")}
              <input type="number" min={0} max={16} value={spawnMaxDepth} onChange={(e) => setSpawnMaxDepth(Number(e.target.value))} className={cx(field, "mt-1 font-mono")} />
            </label>
            <label>
              {t("session-tree.field_max_children")}
              <input type="number" min={0} max={32} value={spawnMaxChildren} onChange={(e) => setSpawnMaxChildren(Number(e.target.value))} className={cx(field, "mt-1 font-mono")} />
            </label>
          </div>
          {gatePreflight && <div className="rounded-control bg-danger-wash p-2.5 text-xs text-red">{gatePreflight}</div>}
        </div>
      </Dialog>
    </div>
  );
}
