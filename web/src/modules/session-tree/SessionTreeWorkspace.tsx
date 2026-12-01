import { useCallback, useEffect, useMemo, useState } from "react";
import { type ModulePageProps } from "../../core/module-host";
import { exactTime, relativeTime } from "../../lib/relative-time";
import { navigate } from "../../lib/router";
import { refreshTodos, useStore } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Session, StatusMarkState } from "../../lib/types";
import { Button, cx, Dialog, IconButton, Loading, StatePill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ChatView } from "../../views/chat/ChatView";
import { SessionConfigTab } from "./SessionConfigTab";
import {
  cleanSingleLine,
  compactModelName,
  filterEnrichedSessions,
  groupEnrichedSessions,
  mergeAndEnrichRootSessions,
  type EnrichedSessionItem,
  type SessionGroupBy,
  type SessionViewFilter,
} from "./session-list-helpers";
import {
  columnForState,
  createHubSessionTreeAdapter,
  describeWorkLocation,
  effectiveDirectoryContext,
  encodeNodeSegment,
  flattenTree,
  isTerminalState,
  KANBAN_COLUMNS,
  nodeKey,
  nodeMachines,
  preflightSpawnGate,
  resolveRoutePath,
  routePathForNode,
  type AssistantSessionAdapter,
  type ExecutionPoolSummary,
  type KanbanColumnId,
  type SessionDirectory,
  type SessionTreeCancelResult,
  type SessionTreeConfigRequest,
  type SessionTreeNode,
  type SessionTreeNodeKind,
  type SessionTreeReparentRequest,
  type SessionTreeState,
  type SessionTreeView,
  type WorkspaceMode,
} from "./contracts";

const field = "w-full rounded-control bg-field px-3 py-2 text-sm text-ink outline-none focus:ring-2 focus:ring-accent";

const KIND_LABELS: Record<SessionTreeNodeKind, string> = {
  session: "会话",
  issue: "议题",
  project: "项目",
};

const STATE_LABELS: Record<SessionTreeState, string> = {
  active: "进行中",
  waiting: "等待中",
  in_review: "待审查",
  needs_you: "等你处理",
  completed: "已完成",
  failed: "已失败",
  canceled: "已取消",
};

function toStatusMark(state: SessionTreeState): StatusMarkState {
  switch (state) {
    case "active":
    case "waiting":
      return "working";
    case "in_review":
    case "needs_you":
      return "needs_you";
    case "completed":
      return "done";
    case "failed":
      return "error";
    case "canceled":
      return "offline";
  }
}

function goTreeRoute(segments: readonly string[], replace = false) {
  navigate({ name: "module", module: "session-tree", base: "session-tree", path: [...segments] }, replace);
}

type NodeTabId = "board" | "chat" | "config";

interface SessionCardProps {
  view: SessionTreeView;
  live?: Session;
  directories?: readonly SessionDirectory[];
  todo?: Todo | null;
  onDrillDown: (view: SessionTreeView, preferTab?: NodeTabId) => void;
  onMoveState: (node: SessionTreeNode, state: SessionTreeState, dirty?: boolean, summary?: string) => void;
}

function SessionStatusDot({ item }: { item: EnrichedSessionItem }) {
  if (item.bucket === "running") {
    return (
      <span className="relative flex h-2.5 w-2.5 shrink-0 items-center justify-center" title="运行中">
        <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-green opacity-40" />
        <span className="relative inline-flex h-2 w-2 rounded-full bg-green" />
      </span>
    );
  }
  if (item.hasError) {
    return <span className="h-2 w-2 shrink-0 rounded-full bg-red" title="执行出错" />;
  }
  if (item.bucket === "attention") {
    return (
      <span
        className={cx("h-2 w-2 shrink-0 rounded-full", item.unread && !item.tree.rollup.in_review ? "bg-accent" : "bg-orange")}
        title={item.unread ? "有未读回复" : "待处理 / 待审查"}
      />
    );
  }
  if (item.bucket === "idle") {
    return <span className="h-2 w-2 shrink-0 rounded-full bg-ink-3/60" title="在线空闲" />;
  }
  return <span className="h-2 w-2 shrink-0 rounded-full border border-ink-3/50 bg-transparent" title="历史 / 离线" />;
}

interface DenseSessionRowProps {
  item: EnrichedSessionItem;
  nested?: boolean;
  expanded?: boolean;
  todo?: Todo | null;
  machineName: string;
  onToggleExpand?: () => void;
  onDrillDown: (view: SessionTreeView, preferTab?: NodeTabId) => void;
}

function DenseSessionRow({
  item,
  nested = false,
  expanded = false,
  todo,
  machineName,
  onToggleExpand,
  onDrillDown,
}: DenseSessionRowProps) {
  const n = item.tree.node;
  const dirCount = n.directories?.length ?? 0;
  const dirMachineCount = dirCount > 0 ? nodeMachines(n).length : 0;
  const reviewCount = item.tree.rollup.in_review ?? 0;
  const dirtyCount = item.tree.rollup.dirty_worktrees ?? 0;
  const relTime = relativeTime(item.updatedISO);
  const absTime = exactTime(item.updatedISO);
  const hasFolded = item.foldedChildren.length > 0;

  return (
    <div
      role="button"
      tabIndex={0}
      onClick={() => onDrillDown(item.tree)}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          onDrillDown(item.tree);
        }
      }}
      className={cx(
        "group flex cursor-pointer items-center gap-2.5 px-3 py-2 transition-colors hover:bg-field/70",
        nested && "bg-field/35 pl-8",
        item.isOffline && !nested && "opacity-85 hover:opacity-100",
      )}
    >
      {/* Status indicator + optional fold chevron */}
      <div className="flex shrink-0 items-center gap-1.5">
        {nested ? (
          <Icon name="cornerDownRight" size={12} className="text-ink-3" />
        ) : null}
        <SessionStatusDot item={item} />
      </div>

      {/* Main readable identity & single-line preview */}
      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 items-center gap-1.5">
          <span
            className={cx(
              "truncate text-[13px] leading-snug",
              item.isOffline ? "font-normal text-ink-2" : "font-medium text-ink",
            )}
            title={item.title}
          >
            {item.title}
          </span>

          {item.activity && (
            <span className="inline-flex shrink-0 items-center gap-1 rounded bg-green/10 px-1.5 py-0.5 text-[10.5px] font-medium text-green">
              <Icon name="bolt" size={10} />
              <span className="max-w-[120px] truncate">{item.activity}</span>
            </span>
          )}

          {item.hasError && (
            <span className="shrink-0 rounded bg-red/10 px-1.5 py-0.5 text-[10px] font-medium text-red">出错</span>
          )}
          {!item.hasError && (n.state === "in_review" || reviewCount > 0) && (
            <span className="shrink-0 rounded bg-orange/12 px-1.5 py-0.5 text-[10px] font-medium text-orange">
              {reviewCount > 1 ? `${reviewCount} 待审查` : "待审查"}
            </span>
          )}
          {!item.hasError && n.state !== "in_review" && reviewCount === 0 && item.unread && (
            <span className="shrink-0 rounded bg-accent/12 px-1.5 py-0.5 text-[10px] font-medium text-accent-ink">
              未读
            </span>
          )}
          {!item.hasError && !item.unread && n.state === "needs_you" && (
            <span className="shrink-0 rounded bg-orange/12 px-1.5 py-0.5 text-[10px] font-medium text-orange">
              等你处理
            </span>
          )}
          {(n.workspace.dirty || dirtyCount > 0) && (
            <span className="shrink-0 rounded bg-field px-1.5 py-0.5 text-[10px] text-orange">未提交</span>
          )}

          {n.kind !== "session" && (
            <span className="shrink-0 rounded border border-line bg-field px-1 py-0.5 text-[10px] text-ink-3">
              {KIND_LABELS[n.kind]}
            </span>
          )}

          {hasFolded && onToggleExpand ? (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                onToggleExpand();
              }}
              className="inline-flex shrink-0 items-center gap-0.5 rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium text-ink-2 transition-colors hover:border-accent hover:text-ink"
              title="展开/收起挂载子会话"
            >
              <Icon name={expanded ? "chevron" : "chevronRight"} size={10} />
              <span>{item.foldedChildren.length} 子会话</span>
            </button>
          ) : item.childCount > 0 ? (
            <span className="inline-flex shrink-0 items-center gap-0.5 rounded bg-field px-1.5 py-0.5 text-[10px] text-ink-2">
              <Icon name="layers" size={10} />
              <span>
                {item.childCount}
                {item.descendantCount > item.childCount ? `/${item.descendantCount}` : ""}
              </span>
            </span>
          ) : null}

          {dirCount > 0 && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                onDrillDown(item.tree, "config");
              }}
              className="hidden shrink-0 items-center gap-0.5 rounded border border-line bg-field px-1.5 py-0.5 text-[10px] text-ink-2 hover:border-accent hover:text-ink sm:inline-flex"
              title="配置跨机器目录组"
            >
              <Icon name="folder" size={10} />
              <span>
                {dirMachineCount}机·{dirCount}目录
              </span>
            </button>
          )}

          {n.todo_id && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                navigate({ name: "todos", id: n.todo_id });
              }}
              title={todo ? `关联待办：${todo.title}` : `关联待办 ${n.todo_id}`}
              className="hidden shrink-0 items-center gap-0.5 rounded border border-line bg-field px-1.5 py-0.5 text-[10px] text-accent-ink hover:border-accent sm:inline-flex"
            >
              <Icon name="todo" size={10} />
              <span>{todo?.done_at ? "已完成" : "待办"}</span>
            </button>
          )}
        </div>

        {/* Second line: latest readable message / error / summary (or path fallback) */}
        {(item.preview || item.fullPath) && (
          <div className="mt-0.5 flex min-w-0 items-center gap-2 text-[11.5px] leading-snug text-ink-3">
            <span className={cx("truncate", item.hasError && "text-red/85")}>
              {item.preview || item.fullPath}
            </span>
          </div>
        )}
      </div>

      {/* Column: Project / Branch */}
      <div
        className="hidden w-[168px] shrink-0 items-center gap-1.5 overflow-hidden md:flex"
        title={item.fullPath || item.projectLabel || undefined}
      >
        {item.projectLabel ? (
          <span className="max-w-[96px] truncate rounded bg-field px-1.5 py-0.5 text-[11px] text-ink-2">
            {item.projectLabel}
          </span>
        ) : (
          <span className="text-[11px] text-ink-3/50">-</span>
        )}
        {item.branch && (
          <span className="inline-flex min-w-0 items-center gap-0.5 truncate font-mono text-[10.5px] text-ink-3">
            <Icon name="branch" size={10} className="shrink-0" />
            <span className="truncate">{item.branch}</span>
          </span>
        )}
      </div>

      {/* Column: Agent + Model + Context % */}
      <div
        className="hidden w-[184px] shrink-0 items-center justify-end gap-1.5 overflow-hidden lg:flex"
        title={[item.agentLabel, item.live?.model || item.shortModel, item.contextPct !== null ? `上下文 ${item.contextPct}%` : ""].filter(Boolean).join(" · ") || undefined}
      >
        {item.agentLabel && (
          <span className="shrink-0 rounded bg-field px-1.5 py-0.5 font-mono text-[10.5px] text-ink-2">
            {item.agentLabel}
          </span>
        )}
        {item.shortModel && (
          <span className="truncate font-mono text-[10.5px] text-ink-3">{item.shortModel}</span>
        )}
        {item.contextPct !== null && item.contextPct >= 50 && (
          <span
            className={cx(
              "shrink-0 rounded px-1 py-0.5 font-mono text-[10px] tabular-nums",
              item.contextPct >= 80 ? "bg-orange/12 text-orange" : "bg-field text-ink-3",
            )}
          >
            {item.contextPct}%
          </span>
        )}
      </div>

      {/* Column: Machine */}
      <span
        className="hidden w-[66px] shrink-0 truncate text-right font-mono text-[11px] text-ink-3 sm:block"
        title={`机器: ${machineName} (${n.machine_id})`}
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
        <IconButton icon="folder" size={14} label="目录与配置" onClick={() => onDrillDown(item.tree, "config")} />
        <IconButton icon="chat" size={14} label="进入对话" onClick={() => onDrillDown(item.tree, "chat")} />
      </div>
    </div>
  );
}

function SessionCard({ view, live, directories, todo, onDrillDown, onMoveState }: SessionCardProps) {
  const n = view.node;
  const childCount = view.children?.length ?? 0;
  const descendantCount = Math.max(0, (view.rollup.total ?? 1) - 1);
  const col = columnForState(n.state);
  const workLoc = directories && directories.length > 0 ? describeWorkLocation(n, directories) : null;
  const ownDirCount = n.directories?.length ?? 0;
  const preview = cleanSingleLine(live?.asks || live?.last_text || n.artifact_summary || n.description, 120);
  const modelTag = compactModelName(live?.model || live?.requested_model);
  const relTime = relativeTime(live?.updated_at || n.updated_at);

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
          <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} dot={n.state === "active" || n.state === "needs_you"} />
          {n.kind !== "session" && (
            <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium text-ink-3">
              {KIND_LABELS[n.kind]}
            </span>
          )}
          {live?.activity && (
            <span className="rounded bg-green/10 px-1.5 py-0.5 text-[10px] text-green">{live.activity}</span>
          )}
          {n.todo_id && (
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                navigate({ name: "todos", id: n.todo_id });
              }}
              title={todo ? `关联待办：${todo.title}` : `关联待办 ${n.todo_id}`}
              className="inline-flex items-center gap-1 rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium text-accent-ink hover:border-accent"
            >
              <Icon name="todo" size={10} />
              <span>{todo?.done_at ? "已完成" : "待办"}</span>
            </button>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-0.5" onClick={(e) => e.stopPropagation()}>
          <IconButton icon="chat" label="进入对话" size={13} onClick={() => onDrillDown(view, "chat")} />
          <Icon name="chevronRight" size={13} className="text-ink-3" />
        </div>
      </div>

      <div className="mt-1.5 text-[13px] font-medium leading-snug text-ink">{n.title || n.session_id}</div>

      {preview && <p className="mt-1 line-clamp-2 text-[11.5px] leading-snug text-ink-3">{preview}</p>}

      <div className="mt-2 flex flex-wrap items-center gap-1 text-[10.5px] text-ink-3">
        <span className="rounded bg-field px-1.5 py-0.5 font-mono">
          {n.workspace.mode === "isolated_worktree" ? `工作树:${n.workspace.branch || "隔离"}` : "只读共享"}
        </span>
        {workLoc && (
          <span
            className="rounded bg-field px-1.5 py-0.5 text-ink-2"
            title={workLoc.path || "未绑定物理工作目录"}
          >
            {workLoc.label}
          </span>
        )}
        {ownDirCount > 0 && (
          <span className="rounded bg-field px-1.5 py-0.5 text-ink-2">
            目录:{ownDirCount}
          </span>
        )}
        {live?.agent && <span className="rounded bg-field px-1.5 py-0.5 font-mono text-ink-2">{live.agent}</span>}
        {modelTag && <span className="max-w-[110px] truncate font-mono">{modelTag}</span>}
        {n.workspace.dirty && <span className="rounded bg-field px-1.5 py-0.5 text-orange">未提交</span>}
        {!n.policy.allow_write && <span className="rounded bg-field px-1.5 py-0.5">只读</span>}
        <span className="ml-auto">
          {childCount > 0
            ? `${childCount} 子会话${descendantCount > childCount ? `/${descendantCount}` : ""}`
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
              onClick={() => onMoveState(n, "completed", false, "已在看板审批通过。")}
            >
              审批通过
            </Button>
          ) : col === "active" ? (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "in_review")}>
              提交审查
            </Button>
          ) : col === "waiting" ? (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "active")}>
              继续执行
            </Button>
          ) : (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "active")}>
              重新打开
            </Button>
          )}
        </div>
      </div>
    </div>
  );
}

export function SessionTreeWorkspace({
  path,
  onToggleSidebar,
  adapter: customAdapter,
}: ModulePageProps & { adapter?: AssistantSessionAdapter }) {
  const adapter = useMemo(() => customAdapter ?? createHubSessionTreeAdapter(), [customAdapter]);
  const assistantState = useStore((s) => s.assistant);
  const machines = useStore((s) => s.machines);
  const todos = useStore((s) => s.todos);
  const sessionsByMachine = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);

  const todoById = useMemo(() => new Map(todos.map((td) => [td.id, td])), [todos]);
  const openTodos = useMemo(() => todos.filter((td) => !td.done_at), [todos]);

  const defaultMachineId = useMemo(
    () => machines.find((m) => m.online)?.id ?? machines[0]?.id ?? "local",
    [machines],
  );

  const [trees, setTrees] = useState<SessionTreeView[]>([]);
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
  const [nodeTab, setNodeTab] = useState<NodeTabId>("board");
  const [pendingTab, setPendingTab] = useState<NodeTabId | null>(null);
  const [boardLayout, setBoardLayout] = useState<"board" | "list">("board");

  // Native Persona Dialogs
  const [rootOpen, setRootOpen] = useState(false);
  const [rootTitle, setRootTitle] = useState("");
  const [rootKind, setRootKind] = useState<SessionTreeNodeKind>("session");
  const [rootPath, setRootPath] = useState("");

  const [spawnOpen, setSpawnOpen] = useState(false);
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

  const refresh = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [list, poolList] = await Promise.all([
        adapter.listTrees(),
        adapter.listPools ? adapter.listPools() : Promise.resolve([]),
      ]);
      setTrees(list);
      setPools(poolList);
      return list;
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      return null;
    } finally {
      setLoading(false);
    }
  }, [adapter]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  // Merge persisted hierarchical trees with live Hub standalone sessions, enriching every
  // entry with live telemetry (last_text, activity, agent/model, branch, updated_at) and
  // folding side/worker children under their parent.
  const persistedKeys = useMemo(() => {
    const set = new Set<string>();
    for (const t of trees) {
      for (const n of flattenTree(t)) set.add(nodeKey(n));
    }
    return set;
  }, [trees]);

  const {
    roots: enrichedRoots,
    liveByKey,
    allMergedTrees: allTrees,
  } = useMemo(() => {
    const liveList: Session[] = [
      ...Object.values(sessionsByMachine).flat(),
      ...sessionSummaries,
    ];
    return mergeAndEnrichRootSessions(trees, liveList);
  }, [trees, sessionsByMachine, sessionSummaries]);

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
    for (const item of enrichedRoots) {
      const mid = item.tree.node.machine_id;
      counts.set(mid, (counts.get(mid) ?? 0) + 1);
    }
    return [...counts.entries()]
      .sort((a, b) => b[1] - a[1])
      .map(([id, count]) => ({ id, name: machineLabel(id), count }));
  }, [enrichedRoots, machineLabel]);

  const rootCounts = useMemo(() => {
    let active = 0;
    let attention = 0;
    let running = 0;
    let treesCount = 0;
    for (const item of enrichedRoots) {
      if (machineFilter !== "all" && item.tree.node.machine_id !== machineFilter) continue;
      if (item.bucket !== "history") active++;
      if (item.bucket === "attention") attention++;
      if (item.bucket === "running") running++;
      if ((item.tree.node.directories?.length ?? 0) > 0 || item.childCount > 0 || item.persisted) treesCount++;
    }
    return {
      total: enrichedRoots.filter((it) => machineFilter === "all" || it.tree.node.machine_id === machineFilter).length,
      active,
      attention,
      running,
      trees: treesCount,
    };
  }, [enrichedRoots, machineFilter]);

  const filteredRootItems = useMemo(
    () =>
      filterEnrichedSessions(enrichedRoots, {
        view: viewFilter,
        machine: machineFilter,
        query: searchQuery,
      }),
    [enrichedRoots, viewFilter, machineFilter, searchQuery],
  );

  const rootSections = useMemo(
    () =>
      groupEnrichedSessions(
        filteredRootItems,
        groupBy,
        viewFilter,
        searchQuery.trim().length > 0,
        machineLabel,
      ),
    [filteredRootItems, groupBy, viewFilter, searchQuery, machineLabel],
  );

  const resolved = useMemo(() => resolveRoutePath(allTrees, path), [allTrees, path]);
  const currentView = resolved?.view ?? null;
  const currentNode = currentView?.node ?? null;
  const currentRootTree = resolved?.tree ?? null;
  const ancestors = resolved?.ancestors ?? [];
  const canonicalPath = resolved?.canonicalPath ?? [];
  const currentChildren: readonly SessionTreeView[] = currentView?.children ?? [];

  useEffect(() => {
    if (!resolved) return;
    if (path.join("/") !== resolved.canonicalPath.join("/")) {
      goTreeRoute(resolved.canonicalPath, true);
    }
  }, [path, resolved]);

  const dirContext = useMemo(() => effectiveDirectoryContext(ancestors), [ancestors]);

  useEffect(() => {
    if (!currentNode) return;
    const hasKids = currentChildren.length > 0;
    setNodeTab(pendingTab ?? (hasKids ? "board" : "chat"));
    setPendingTab(null);
    setSpawnMaxDepth(currentNode.policy.max_depth);
    setSpawnMaxChildren(Math.min(currentNode.policy.max_active_children, 2));
    const canWrite = currentNode.policy.allow_write;
    setSpawnAllowWrite(canWrite);
    setSpawnMode(canWrite ? "isolated_worktree" : "shared_ro");
    setSpawnAllowOutbound(false);
    setSpawnAutoCommit(false);
    setSpawnKind("session");
    setSpawnPool(dirContext.defaultPool);
    setSpawnPath("");
    setSpawnTodoMode("none");
    setSpawnTodoId("");
  }, [currentNode?.machine_id, currentNode?.session_id]);

  const byColumn = useMemo(() => {
    const grouped: Record<KanbanColumnId, SessionTreeView[]> = {
      active: [],
      waiting: [],
      in_review: [],
      done: [],
    };
    for (const item of currentChildren) {
      grouped[columnForState(item.node.state)].push(item);
    }
    return grouped;
  }, [currentChildren]);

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
    setPendingTab(preferTab ?? null);
    const seg = encodeNodeSegment(target.node);
    goTreeRoute(currentView ? [...canonicalPath, seg] : [seg]);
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
        title: rootTitle.trim() || `新会话 ${sid}`,
        workspace: { mode: "shared_ro", path: rootPath.trim(), auto_commit: false },
        policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true, allow_outbound: false },
      });
      setRootOpen(false);
      setRootTitle("");
      setRootPath("");
      toast(`已创建会话「${created.title || created.session_id}」`);
      await refresh();
      goTreeRoute([encodeNodeSegment(created)]);
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleSpawn = async () => {
    if (!currentNode) return;
    try {
      await ensurePersisted(currentNode);
      const trimmedPath = spawnPath.trim();
      const created = await adapter.spawnChild({
        parent_machine_id: currentNode.machine_id,
        parent_session_id: currentNode.session_id,
        kind: spawnKind,
        title: spawnTitle.trim() || `${spawnAllowWrite ? "执行子会话" : "只读审查子会话"} (L${currentNode.depth + 1})`,
        pool: spawnPool || undefined,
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
      setSpawnOpen(false);
      setSpawnTitle("");
      setSpawnBranch("");
      setSpawnPath("");
      setSpawnTodoMode("none");
      setSpawnTodoId("");
      toast(`已派生子会话「${created.title || created.session_id}」${created.todo_id ? "（已绑定待办）" : ""}`);
      await Promise.all([refresh(), refreshTodos()]);
      setNodeTab("board");
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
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
      const targetKey = `${req.new_parent_machine_id}/${req.new_parent_session_id}`;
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
      toast(`已将「${node.title || node.session_id}」标记为${STATE_LABELS[state]}`);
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
        reason: "已在会话看板取消子树",
      });
      setLastCancel(res);
      toast(`已取消 ${res.canceled.length} 个会话，保留 ${res.preserved_worktrees?.length ?? 0} 个隔离工作树。`);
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
  const missingRouteNode = !loading && !error && path.length > 0 && !currentNode;

  const isAssistantConversation = Boolean(
    currentNode &&
      assistantState &&
      (currentNode.session_id === assistantState.main ||
        assistantState.conversations.some((c) => c.session_id === currentNode.session_id)),
  );

  return (
    <div className="flex h-full flex-col bg-page">
      {/* Unified Top Bar with Interactive Multi-Level Breadcrumb */}
      <header className="flex h-12 shrink-0 items-center gap-2 border-b border-line bg-surface px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label="切换侧边栏" onClick={onToggleSidebar} className="lg:hidden" />}
        {currentNode && <IconButton icon="chevronLeft" label="返回上一级" onClick={goUp} />}
        <Icon name="workflow" size={16} className="shrink-0 text-accent" />

        <nav aria-label="会话层级路径" className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto text-sm">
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
            会话
          </button>
          {!currentNode && (
            <div className="ml-1 hidden items-center gap-2 text-[11px] text-ink-3 sm:flex">
              {rootCounts.running > 0 && (
                <span className="inline-flex items-center gap-1 text-green">
                  <span className="h-1.5 w-1.5 rounded-full bg-green" />
                  {rootCounts.running} 运行中
                </span>
              )}
              {rootCounts.attention > 0 && (
                <span className="inline-flex items-center gap-1 text-orange">
                  <span className="h-1.5 w-1.5 rounded-full bg-orange" />
                  {rootCounts.attention} 待处理
                </span>
              )}
            </div>
          )}
          {ancestors.map((ancestor, idx) => {
            const isLast = idx === ancestors.length - 1;
            return (
              <span key={nodeKey(ancestor)} className="flex min-w-0 shrink-0 items-center gap-1">
                <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
                <button
                  type="button"
                  onClick={() => {
                    setPendingTab(null);
                    goTreeRoute(canonicalPath.slice(0, idx + 1));
                  }}
                  className={cx(
                    "max-w-[200px] truncate rounded-control px-1.5 py-0.5 transition-colors hover:bg-field",
                    isLast ? "font-semibold text-ink" : "text-ink-3 hover:text-ink",
                  )}
                >
                  {ancestor.title || ancestor.session_id}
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
              <span className="max-w-[120px] truncate">{todoById.get(currentNode.todo_id)?.title || "关联待办"}</span>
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
                  看板 ({currentChildren.length})
                </button>
                <button
                  type="button"
                  onClick={() => setNodeTab("chat")}
                  className={cx(
                    "rounded-control px-2 py-0.5 text-xs transition-colors",
                    nodeTab === "chat" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                  )}
                >
                  对话
                </button>
                <button
                  type="button"
                  onClick={() => setNodeTab("config")}
                  className={cx(
                    "rounded-control px-2 py-0.5 text-xs transition-colors",
                    nodeTab === "config" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                  )}
                >
                  目录与配置{(currentNode.directories?.length ?? 0) > 0 ? ` (${currentNode.directories!.length})` : ""}
                </button>
              </div>
              {currentNode.state === "in_review" && (
                <Button
                  tone="primary"
                  size="sm"
                  icon="check"
                  onClick={() => void handleMoveState(currentNode, "completed", false, "已审批通过。")}
                >
                  审批通过
                </Button>
              )}
              <Button tone="primary" size="sm" icon="plus" disabled={!canSpawnHere} onClick={() => setSpawnOpen(true)}>
                派生
              </Button>
            </>
          ) : (
            <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
              新建会话
            </Button>
          )}
        </div>
      </header>

      {/* Compact Dirty Worktree / Cancel Notice Strip */}
      {currentNode && (currentNode.workspace.dirty || lastCancel) && (
        <div className="shrink-0 border-b border-line bg-surface px-4 py-2 text-xs">
          {currentNode.workspace.dirty && (
            <div className="flex flex-wrap items-center gap-2 text-ink-2">
              <StatePill state={toStatusMark(currentNode.state)} waiting={currentNode.state === "waiting"} />
              <span className="rounded bg-field px-1.5 py-0.5 text-orange">有未提交改动 · 已禁自动提交</span>
              <span className="font-mono text-ink-3">{currentNode.workspace.path || currentNode.workspace.branch || "-"}</span>
            </div>
          )}
          {lastCancel && (
            <div className={cx("flex items-center justify-between rounded-control border border-line bg-page px-3 py-1.5", currentNode.workspace.dirty && "mt-1.5")}>
              <span className="text-ink-2">
                已取消 {lastCancel.canceled.length} 个会话，保留 {lastCancel.preserved_worktrees?.length ?? 0} 个隔离工作树未提交内容。
              </span>
              <button type="button" onClick={() => setLastCancel(null)} className="text-ink-3 hover:text-ink">
                关闭
              </button>
            </div>
          )}
        </div>
      )}

      {/* Main Workspace Area */}
      {loading ? (
        <div className="p-6">
          <Loading label="正在加载会话..." />
        </div>
      ) : error ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <Icon name="workflow" size={28} className="text-ink-3" />
          <h2 className="text-base font-semibold text-ink">无法加载会话列表</h2>
          <p className="max-w-sm text-sm text-ink-3">{error}</p>
          <Button tone="secondary" onClick={() => void refresh()}>
            重试
          </Button>
        </div>
      ) : missingRouteNode ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <Icon name="workflow" size={28} className="text-ink-3" />
          <h2 className="text-base font-semibold text-ink">未找到该会话节点</h2>
          <p className="max-w-sm font-mono text-xs text-ink-3">/{["session-tree", ...path].join("/")}</p>
          <Button tone="secondary" onClick={() => goTreeRoute([])}>
            返回会话列表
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
                    ["active", "活跃", rootCounts.active],
                    ["attention", "待处理", rootCounts.attention],
                    ["trees", "项目树", rootCounts.trees],
                    ["all", "全部", rootCounts.total],
                  ] as const
                ).map(([id, label, count]) => (
                  <button
                    key={id}
                    type="button"
                    onClick={() => setViewFilter(id)}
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
                  placeholder="搜索标题、回复、项目、分支、模型..."
                  aria-label="搜索会话"
                  className="h-8 w-full rounded-control border border-line bg-surface pl-8 pr-7 text-xs text-ink outline-none placeholder:text-ink-3 focus:border-accent"
                />
                {searchQuery && (
                  <button
                    type="button"
                    onClick={() => setSearchQuery("")}
                    aria-label="清除搜索"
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
                    全部机器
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
                    ["status", "按状态"],
                    ["project", "按项目"],
                    ["machine", "按机器"],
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
                  {searchQuery.trim() ? `未找到匹配「${searchQuery.trim()}」的会话。` : "当前筛选下暂无会话。"}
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
                      重置筛选
                    </Button>
                  )}
                  <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
                    新建会话
                  </Button>
                </div>
              </div>
            ) : (
              <div className="space-y-3">
                {/* Subtle Desktop Column Legend */}
                <div className="hidden items-center gap-2.5 px-3 text-[10.5px] font-medium text-ink-3 md:flex">
                  <span className="w-2.5 shrink-0" />
                  <span className="min-w-0 flex-1">会话 · 最新状态与回复</span>
                  <span className="w-[168px] shrink-0">项目 / 分支</span>
                  <span className="hidden w-[184px] shrink-0 text-right lg:block">引擎 · 模型 · 上下文</span>
                  <span className="w-[66px] shrink-0 text-right">机器</span>
                  <span className="w-[56px] shrink-0 text-right">活跃时间</span>
                  <span className="w-[56px] shrink-0 text-right">操作</span>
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
                              {section.attentionCount} 待处理
                            </span>
                          )}
                          {!section.bucket && section.activeCount > 0 && (
                            <span className="rounded bg-green/10 px-1.5 py-0.5 text-[10px] font-medium text-green">
                              {section.activeCount} 运行中
                            </span>
                          )}
                        </div>
                        <span className="shrink-0 text-[11px] text-ink-3">
                          {collapsed ? "点击展开" : ""}
                        </span>
                      </button>

                      {!collapsed && (
                        <div className="divide-y divide-line">
                          {visibleItems.map((item) => {
                            const isExpanded = Boolean(expandedParents[item.key]);
                            return (
                              <div key={item.key}>
                                <DenseSessionRow
                                  item={item}
                                  expanded={isExpanded}
                                  todo={item.tree.node.todo_id ? todoById.get(item.tree.node.todo_id) ?? null : null}
                                  machineName={machineLabel(item.tree.node.machine_id)}
                                  onToggleExpand={
                                    item.foldedChildren.length > 0
                                      ? () =>
                                          setExpandedParents((prev) => ({
                                            ...prev,
                                            [item.key]: !prev[item.key],
                                          }))
                                      : undefined
                                  }
                                  onDrillDown={drillInto}
                                />
                                {isExpanded && item.foldedChildren.length > 0 && (
                                  <div className="divide-y divide-line border-t border-line/70">
                                    {item.foldedChildren.map((child) => (
                                      <DenseSessionRow
                                        key={child.key}
                                        item={child}
                                        nested
                                        todo={child.tree.node.todo_id ? todoById.get(child.tree.node.todo_id) ?? null : null}
                                        machineName={machineLabel(child.tree.node.machine_id)}
                                        onDrillDown={drillInto}
                                      />
                                    ))}
                                  </div>
                                )}
                              </div>
                            );
                          })}

                          {remainingCount > 0 && (
                            <div className="flex items-center justify-center gap-3 bg-field/30 px-3 py-2 text-xs">
                              <button
                                type="button"
                                onClick={() => setHistoryLimit((n) => n + 40)}
                                className="font-medium text-accent-ink hover:underline"
                              >
                                显示更多（剩余 {remainingCount} 条）
                              </button>
                              <span className="text-ink-3">·</span>
                              <button
                                type="button"
                                onClick={() => setHistoryLimit(section.items.length)}
                                className="text-ink-3 hover:text-ink"
                              >
                                全部展开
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
          </div>
        </main>
      ) : nodeTab === "chat" ? (
        /* ── Embedded Persona Native ChatView ── */
        <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
          <ChatView
            key={nodeKey(currentNode)}
            mid={currentNode.machine_id}
            sid={currentNode.session_id}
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
          {currentChildren.length === 0 ? (
            <div className="mx-auto mt-8 flex max-w-md flex-col items-center gap-3 rounded-card border border-line bg-surface p-6 text-center">
              <Icon name="workflow" size={26} className="text-ink-3" />
              <h2 className="text-sm font-semibold text-ink">还没有子会话</h2>
              <p className="text-xs text-ink-3">
                {canSpawnHere
                  ? `当前是独立的叶子会话。随时可以派生子会话，自然演变为 Multica 看板（下一层深度 ${currentNode.depth + 1}/${currentNode.policy.max_depth}）。`
                  : isTerminalState(currentNode.state)
                    ? `当前会话状态为「${STATE_LABELS[currentNode.state]}」，无法继续派生。`
                    : `已达到单调深度上限（${currentNode.depth}/${currentNode.policy.max_depth}）。`}
              </p>
              <div className="flex gap-2">
                <Button tone="secondary" size="sm" icon="chat" onClick={() => setNodeTab("chat")}>
                  打开对话
                </Button>
                {canSpawnHere && (
                  <Button tone="primary" size="sm" icon="plus" onClick={() => setSpawnOpen(true)}>
                    派生子会话
                  </Button>
                )}
              </div>
            </div>
          ) : (
            <>
              <div className="mb-3 flex items-center justify-between">
                <span className="text-xs text-ink-3">
                  共 {currentChildren.length} 个直属子会话 · 点击任意卡片继续下钻
                </span>
                <div className="flex items-center rounded-control border border-line bg-field p-0.5">
                  <button
                    type="button"
                    onClick={() => setBoardLayout("board")}
                    className={cx(
                      "rounded-control px-2 py-0.5 text-xs",
                      boardLayout === "board" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    看板
                  </button>
                  <button
                    type="button"
                    onClick={() => setBoardLayout("list")}
                    className={cx(
                      "rounded-control px-2 py-0.5 text-xs",
                      boardLayout === "list" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    列表
                  </button>
                </div>
              </div>

              {boardLayout === "board" ? (
                <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-4">
                  {KANBAN_COLUMNS.map((col) => {
                    const colItems = byColumn[col.id];
                    return (
                      <section
                        key={col.id}
                        data-kanban-column={col.id}
                        className="flex min-h-[240px] flex-col rounded-card border border-line bg-field p-2.5"
                      >
                        <div className="mb-2.5 flex items-center justify-between px-1">
                          <div className="flex items-center gap-2">
                            <h2 className="text-xs font-semibold text-ink-2">{col.label}</h2>
                            <span className="rounded-full bg-surface px-2 py-0.5 font-mono text-[11px] text-ink-3">
                              {colItems.length}
                            </span>
                          </div>
                          {canSpawnHere && (
                            <IconButton
                              icon="plus"
                              size={14}
                              label={`在「${col.label}」下派生`}
                              onClick={() => setSpawnOpen(true)}
                            />
                          )}
                        </div>
                        <div className="flex flex-1 flex-col gap-2">
                          {colItems.length === 0 ? (
                            <div className="flex flex-1 items-center justify-center rounded-control border border-dashed border-line p-4 text-xs text-ink-3">
                              暂无会话
                            </div>
                          ) : (
                            colItems.map((item) => (
                              <SessionCard
                                key={nodeKey(item.node)}
                                view={item}
                                live={liveByKey.get(nodeKey(item.node))}
                                directories={dirContext.directories}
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
                  {currentChildren.map((item) => {
                    const n = item.node;
                    const live = liveByKey.get(nodeKey(n));
                    const childCount = item.children?.length ?? 0;
                    const workLoc = dirContext.directories.length > 0 ? describeWorkLocation(n, dirContext.directories) : null;
                    const preview = cleanSingleLine(live?.asks || live?.last_text || n.artifact_summary || n.description, 120);
                    const modelTag = compactModelName(live?.model || live?.requested_model);
                    const relTime = relativeTime(live?.updated_at || n.updated_at);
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
                            <span className="truncate text-[13px] font-medium text-ink">{n.title || n.session_id}</span>
                            {live?.activity && (
                              <span className="shrink-0 rounded bg-green/10 px-1.5 py-0.5 text-[10px] text-green">{live.activity}</span>
                            )}
                            {workLoc && (
                              <span className="hidden shrink-0 rounded bg-field px-1.5 py-0.5 text-[10.5px] text-ink-2 sm:inline" title={workLoc.path || ""}>
                                {workLoc.label}
                              </span>
                            )}
                            {n.workspace.dirty && <span className="shrink-0 text-[10.5px] text-orange">未提交</span>}
                          </div>
                          <div className="mt-0.5 flex items-center gap-2 text-[11.5px] text-ink-3">
                            {preview ? (
                              <span className="truncate">{preview}</span>
                            ) : (
                              <span className="font-mono">
                                {n.workspace.mode === "isolated_worktree" ? `工作树:${n.workspace.branch || "隔离"}` : "只读共享"}
                              </span>
                            )}
                            {childCount > 0 && <span className="shrink-0">· {childCount} 子会话</span>}
                          </div>
                        </div>
                        <div className="hidden shrink-0 items-center gap-1.5 font-mono text-[10.5px] text-ink-3 lg:flex">
                          {live?.agent && <span className="rounded bg-field px-1.5 py-0.5 text-ink-2">{live.agent}</span>}
                          {modelTag && <span className="max-w-[120px] truncate">{modelTag}</span>}
                        </div>
                        <span className="hidden w-[54px] shrink-0 text-right font-mono text-[11px] tabular-nums text-ink-3 sm:block">
                          {relTime || "-"}
                        </span>
                        <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} />
                        <div className="flex items-center gap-0.5 opacity-60 group-hover:opacity-100" onClick={(e) => e.stopPropagation()}>
                          <IconButton icon="chat" size={14} label="进入对话" onClick={() => drillInto(item, "chat")} />
                        </div>
                        <Icon name="chevronRight" size={14} className="shrink-0 text-ink-3" />
                      </div>
                    );
                  })}
                </div>
              )}
            </>
          )}
        </main>
      )}

      {/* Native Persona Dialog: New Session */}
      <Dialog
        open={rootOpen}
        onClose={() => setRootOpen(false)}
        title="新建会话"
        footer={
          <div className="flex justify-end gap-2">
            <Button tone="secondary" onClick={() => setRootOpen(false)}>
              取消
            </Button>
            <Button tone="primary" onClick={() => void handleCreateRoot()}>
              创建
            </Button>
          </div>
        }
      >
        <div className="space-y-3">
          <label className="block text-xs text-ink-3">
            标题
            <input value={rootTitle} onChange={(e) => setRootTitle(e.target.value)} placeholder="例如：排查 /orders 接口慢查询" className={cx(field, "mt-1")} />
          </label>
          <label className="block text-xs text-ink-3">
            可选语义标签（非必填，任意会话均可配置目录组并派生子会话）
            <select value={rootKind} onChange={(e) => setRootKind(e.target.value as SessionTreeNodeKind)} className={cx(field, "mt-1")}>
              <option value="session">无（普通会话）</option>
              <option value="project">项目（Project）</option>
              <option value="issue">议题（Issue）</option>
            </select>
          </label>
          <label className="block text-xs text-ink-3">
            初始工作目录（可选，留空即无目录对话）
            <input
              value={rootPath}
              onChange={(e) => setRootPath(e.target.value)}
              placeholder="留空为无目录规划/讨论，创建后可在「目录与配置」添加跨机器目录组"
              className={cx(field, "mt-1 font-mono")}
            />
          </label>
        </div>
      </Dialog>

      {/* Native Persona Dialog: Spawn Sub-session */}
      <Dialog
        open={spawnOpen}
        onClose={() => setSpawnOpen(false)}
        title={currentNode ? `在「${currentNode.title || currentNode.session_id}」下派生子会话` : "派生子会话"}
        footer={
          <div className="flex justify-end gap-2">
            <Button tone="secondary" onClick={() => setSpawnOpen(false)}>
              取消
            </Button>
            <Button tone="primary" onClick={() => void handleSpawn()}>
              派生
            </Button>
          </div>
        }
      >
        <div className="space-y-3 text-sm">
          <input value={spawnTitle} onChange={(e) => setSpawnTitle(e.target.value)} placeholder="子会话标题（例如：补齐 Postgres 并发锁测试）" className={field} />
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
              <option value="session">普通会话</option>
              <option value="issue">议题（Issue · 推荐挂督办）</option>
              <option value="project">项目（Project）</option>
            </select>
            <select value={spawnMode} onChange={(e) => setSpawnMode(e.target.value as WorkspaceMode)} className={field}>
              <option value="isolated_worktree">隔离工作树（isolated_worktree）</option>
              <option value="shared_ro">只读共享（shared_ro）</option>
            </select>
          </div>
          <div className="space-y-1.5">
            <label className="block text-xs text-ink-3">
              绑定待办 / 督办（完成状态双向同步）
              <select
                value={spawnTodoMode}
                onChange={(e) => setSpawnTodoMode(e.target.value as "none" | "auto" | "existing")}
                className={cx(field, "mt-1")}
              >
                <option value="none">不绑定待办</option>
                <option value="auto">自动新建待办并开启督办</option>
                <option value="existing">关联已有待办…</option>
              </select>
            </label>
            {spawnTodoMode === "existing" && (
              <select
                value={spawnTodoId}
                onChange={(e) => setSpawnTodoId(e.target.value)}
                className={field}
              >
                <option value="">选择进行中待办…</option>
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
              物理工作目录（可选，与逻辑父会话解耦；留空即无目录或沿用默认）
              <input
                value={spawnPath}
                onChange={(e) => setSpawnPath(e.target.value)}
                placeholder="可留空、点选下方目录组，或填任意自定义路径"
                className={cx(field, "mt-1 font-mono")}
              />
            </label>
            {currentNode && dirContext.directories.length > 0 && (
              <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                <span className="text-ink-3">
                  快捷选{dirContext.owner && nodeKey(dirContext.owner) !== nodeKey(currentNode) ? `「${dirContext.owner.title || dirContext.owner.session_id}」` : ""}目录：
                </span>
                <button
                  type="button"
                  onClick={() => setSpawnPath("")}
                  className={cx(
                    "rounded-control border px-2 py-0.5 transition-colors",
                    spawnPath === "" ? "border-accent bg-surface text-ink" : "border-line bg-field text-ink-2 hover:border-accent",
                  )}
                >
                  无目录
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
                      {d.role === "primary" ? "主目录" : d.label || "副目录"}: {d.path}
                    </button>
                  ))}
              </div>
            )}
          </div>
          {pools.length > 0 && (
            <label className="block text-xs text-ink-3">
              执行能力池（可选）
              <select value={spawnPool} onChange={(e) => setSpawnPool(e.target.value)} className={cx(field, "mt-1")}>
                <option value="">默认 / 继承父级运行时</option>
                {pools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name ? `${p.name} (${p.id})` : p.id}
                  </option>
                ))}
              </select>
            </label>
          )}
          <input value={spawnBranch} onChange={(e) => setSpawnBranch(e.target.value)} placeholder="分支名（可选）" className={cx(field, "font-mono")} />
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
              允许写代码
            </label>
            <label className="flex items-center gap-1.5">
              <input type="checkbox" checked={spawnAllowOutbound} onChange={(e) => setSpawnAllowOutbound(e.target.checked)} />
              允许对外发送
            </label>
            <label className="flex items-center gap-1.5 text-red">
              <input type="checkbox" checked={spawnAutoCommit} onChange={(e) => setSpawnAutoCommit(e.target.checked)} />
              自动提交（门禁禁止）
            </label>
          </div>
          <div className="grid grid-cols-2 gap-2 text-xs text-ink-3">
            <label>
              最大递归深度
              <input type="number" min={0} max={16} value={spawnMaxDepth} onChange={(e) => setSpawnMaxDepth(Number(e.target.value))} className={cx(field, "mt-1 font-mono")} />
            </label>
            <label>
              最大并发子会话数
              <input type="number" min={0} max={32} value={spawnMaxChildren} onChange={(e) => setSpawnMaxChildren(Number(e.target.value))} className={cx(field, "mt-1 font-mono")} />
            </label>
          </div>
          {gatePreflight && <div className="rounded-control bg-danger-wash p-2.5 text-xs text-red">{gatePreflight}</div>}
        </div>
      </Dialog>
    </div>
  );
}
