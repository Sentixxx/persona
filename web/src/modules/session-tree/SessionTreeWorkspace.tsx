import { useCallback, useEffect, useMemo, useState } from "react";
import { registeredModules, type ModulePageProps } from "../../core/module-host";
import { describeSessionWorkLocation, listCoreProjects, type CoreProject } from "../../lib/core-projects";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { Session, StatusMarkState } from "../../lib/types";
import { Button, cx, Dialog, IconButton, Loading, StatePill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ChatView } from "../../views/chat/ChatView";
import {
  columnForState,
  createHubSessionTreeAdapter,
  encodeNodeSegment,
  flattenTree,
  isTerminalState,
  KANBAN_COLUMNS,
  nodeKey,
  preflightSpawnGate,
  resolveRoutePath,
  type AssistantSessionAdapter,
  type ExecutionPoolSummary,
  type KanbanColumnId,
  type SessionTreeCancelResult,
  type SessionTreeNode,
  type SessionTreeNodeKind,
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

interface SessionCardProps {
  view: SessionTreeView;
  onDrillDown: (view: SessionTreeView, preferTab?: "board" | "chat") => void;
  onMoveState: (node: SessionTreeNode, state: SessionTreeState, dirty?: boolean, summary?: string) => void;
}

function SessionCard({ view, onDrillDown, onMoveState }: SessionCardProps) {
  const n = view.node;
  const childCount = view.children?.length ?? 0;
  const descendantCount = Math.max(0, (view.rollup.total ?? 1) - 1);
  const col = columnForState(n.state);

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
      className="group cursor-pointer rounded-card border border-line bg-surface p-3 transition-colors hover:border-accent"
    >
      <div className="flex items-start justify-between gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-1.5">
          <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} dot={n.state === "active" || n.state === "needs_you"} />
          {n.kind !== "session" && (
            <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium text-ink-3">
              {KIND_LABELS[n.kind]}
            </span>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-0.5" onClick={(e) => e.stopPropagation()}>
          <IconButton icon="chat" label="进入对话" size={14} onClick={() => onDrillDown(view, "chat")} />
          <Icon name="chevronRight" size={14} className="text-ink-3" />
        </div>
      </div>

      <div className="mt-2 text-sm font-medium text-ink">{n.title || n.session_id}</div>

      {n.artifact_summary && <p className="mt-1 line-clamp-2 text-xs text-ink-3">{n.artifact_summary}</p>}

      <div className="mt-2.5 flex flex-wrap items-center gap-1.5 text-[11px] text-ink-3">
        <span className="rounded bg-field px-1.5 py-0.5 font-mono">
          {n.workspace.mode === "isolated_worktree" ? `工作树:${n.workspace.branch || "隔离"}` : "只读共享"}
        </span>
        {n.workspace.dirty && <span className="rounded bg-field px-1.5 py-0.5 text-orange">未提交</span>}
        {!n.policy.allow_write && <span className="rounded bg-field px-1.5 py-0.5">只读</span>}
        <span className="ml-auto">
          {childCount > 0
            ? `${childCount} 个子会话${descendantCount > childCount ? `（共 ${descendantCount}）` : ""}`
            : "直接对话"}
        </span>
      </div>

      <div
        className="mt-2.5 flex flex-wrap items-center justify-between gap-1.5 border-t border-line pt-2 text-[11px]"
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

function hubSessionToState(s: Session): SessionTreeState {
  const st = (s.state || s.status || "").toLowerCase();
  if (st === "needs_you" || st === "waiting_approval") return "needs_you";
  if (st === "waiting" || st === "idle") return "waiting";
  if (st === "done" || st === "completed" || st === "offline") return "completed";
  if (st === "error" || st === "failed") return "failed";
  return "active";
}

function hubSessionToTreeView(s: Session): SessionTreeView {
  const state = hubSessionToState(s);
  return {
    node: {
      machine_id: s.machine_id,
      session_id: s.session_id,
      root_machine_id: s.machine_id,
      root_session_id: s.session_id,
      depth: 0,
      kind: "session",
      title: s.title || s.cwd || s.session_id,
      state,
      workspace: {
        mode: "shared_ro",
        path: s.cwd || "",
        auto_commit: false,
      },
      policy: {
        max_depth: 3,
        max_active_children: 4,
        max_tree_active: 12,
        allow_write: true,
        allow_outbound: false,
      },
    },
    rollup: {
      total: 1,
      active: state === "active" ? 1 : 0,
      waiting: state === "waiting" ? 1 : 0,
      in_review: state === "in_review" ? 1 : 0,
      needs_you: state === "needs_you" ? 1 : 0,
      completed: state === "completed" ? 1 : 0,
    },
  };
}

export function SessionTreeWorkspace({
  path,
  onToggleSidebar,
  adapter: customAdapter,
}: ModulePageProps & { adapter?: AssistantSessionAdapter }) {
  const adapter = useMemo(() => customAdapter ?? createHubSessionTreeAdapter(), [customAdapter]);
  const assistantState = useStore((s) => s.assistant);
  const machines = useStore((s) => s.machines);
  const sessionsByMachine = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);

  const defaultMachineId = useMemo(
    () => machines.find((m) => m.online)?.id ?? machines[0]?.id ?? "local",
    [machines],
  );

  const [trees, setTrees] = useState<SessionTreeView[]>([]);
  const [pools, setPools] = useState<ExecutionPoolSummary[]>([]);
  const [projects, setProjects] = useState<CoreProject[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  // Root filter & per-level view state
  const [rootFilter, setRootFilter] = useState<"all" | "aggregated" | "standalone" | "review">("all");
  const [projectFilter, setProjectFilter] = useState<string>("all");
  const [nodeTab, setNodeTab] = useState<"board" | "chat">("board");
  const [pendingTab, setPendingTab] = useState<"board" | "chat" | null>(null);
  const [boardLayout, setBoardLayout] = useState<"board" | "list">("board");
  const [detailsOpen, setDetailsOpen] = useState(false);

  // Native Persona Dialogs
  const [rootOpen, setRootOpen] = useState(false);
  const [rootTitle, setRootTitle] = useState("");
  const [rootKind, setRootKind] = useState<SessionTreeNodeKind>("session");
  const [rootProjectId, setRootProjectId] = useState("");
  const [rootPath, setRootPath] = useState("");

  const [spawnOpen, setSpawnOpen] = useState(false);
  const [spawnTitle, setSpawnTitle] = useState("");
  const [spawnKind, setSpawnKind] = useState<SessionTreeNodeKind>("session");
  const [spawnPool, setSpawnPool] = useState("");
  const [spawnAllowWrite, setSpawnAllowWrite] = useState(true);
  const [spawnAllowOutbound, setSpawnAllowOutbound] = useState(false);
  const [spawnMode, setSpawnMode] = useState<WorkspaceMode>("isolated_worktree");
  const [spawnBranch, setSpawnBranch] = useState("");
  const [spawnAutoCommit, setSpawnAutoCommit] = useState(false);
  const [spawnMaxDepth, setSpawnMaxDepth] = useState(3);
  const [spawnMaxChildren, setSpawnMaxChildren] = useState(2);

  const [lastCancel, setLastCancel] = useState<SessionTreeCancelResult | null>(null);
  const loadedModules = registeredModules();

  const refresh = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [list, poolList, projRes] = await Promise.all([
        adapter.listTrees(),
        adapter.listPools ? adapter.listPools() : Promise.resolve([]),
        listCoreProjects().catch(() => ({ projects: [] })),
      ]);
      setTrees(list);
      setPools(poolList);
      setProjects(projRes.projects ?? []);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [adapter]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  // Merge persisted hierarchical trees with live Hub standalone sessions so standalone chats
  // without Project/Issue appear naturally alongside multi-level trees.
  const persistedKeys = useMemo(() => {
    const set = new Set<string>();
    for (const t of trees) {
      for (const n of flattenTree(t)) set.add(nodeKey(n));
    }
    return set;
  }, [trees]);

  const allTrees = useMemo(() => {
    const merged: SessionTreeView[] = [...trees];
    const seen = new Set<string>(persistedKeys);
    const liveList: Session[] = [
      ...Object.values(sessionsByMachine).flat(),
      ...sessionSummaries,
    ];
    for (const s of liveList) {
      if (!s.machine_id || !s.session_id || s.deleted || s.assistant) continue;
      const k = `${s.machine_id}/${s.session_id}`;
      if (seen.has(k)) continue;
      seen.add(k);
      merged.push(hubSessionToTreeView(s));
    }
    return merged;
  }, [trees, persistedKeys, sessionsByMachine, sessionSummaries]);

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
    setDetailsOpen(false);
  }, [currentNode?.machine_id, currentNode?.session_id]);

  const projectById = useMemo(() => new Map(projects.map((p) => [p.id, p])), [projects]);

  const filteredRoots = useMemo(() => {
    return allTrees.filter((t) => {
      if (projectFilter === "_none" && t.node.project_id) return false;
      if (projectFilter !== "all" && projectFilter !== "_none" && t.node.project_id !== projectFilter) return false;
      const hasKids = (t.children?.length ?? 0) > 0;
      if (rootFilter === "aggregated") return hasKids;
      if (rootFilter === "standalone") return !hasKids;
      if (rootFilter === "review") return (t.rollup.in_review ?? 0) > 0 || t.node.state === "in_review";
      return true;
    });
  }, [allTrees, rootFilter, projectFilter]);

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

  const drillInto = (target: SessionTreeView, preferTab?: "board" | "chat") => {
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

  const handleCreateRoot = async () => {
    const sid = `sess-${Date.now().toString(36).slice(-4)}`;
    try {
      const created = await adapter.registerRoot({
        machine_id: defaultMachineId,
        session_id: sid,
        kind: rootKind,
        title: rootTitle.trim() || `新会话 ${sid}`,
        project_id: rootProjectId || undefined,
        workspace: { mode: "shared_ro", path: rootPath.trim(), auto_commit: false },
        policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true, allow_outbound: false },
      });
      setRootOpen(false);
      setRootTitle("");
      setRootProjectId("");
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
      // Auto-promote a standalone live Hub session into a persisted root before spawning its first child.
      if (!persistedKeys.has(nodeKey(currentNode))) {
        await adapter.registerRoot({
          machine_id: currentNode.machine_id,
          session_id: currentNode.session_id,
          kind: currentNode.kind,
          title: currentNode.title,
          workspace: currentNode.workspace,
          policy: currentNode.policy,
        });
      }
      const created = await adapter.spawnChild({
        parent_machine_id: currentNode.machine_id,
        parent_session_id: currentNode.session_id,
        kind: spawnKind,
        title: spawnTitle.trim() || `${spawnAllowWrite ? "执行子会话" : "只读审查子会话"} (L${currentNode.depth + 1})`,
        pool: spawnPool || undefined,
        create_worktree: spawnAllowWrite,
        workspace: {
          mode: spawnMode,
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
      toast(`已派生子会话「${created.title || created.session_id}」`);
      await refresh();
      setNodeTab("board");
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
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
      await refresh();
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
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line bg-surface px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label="切换侧边栏" onClick={onToggleSidebar} className="lg:hidden" />}
        {currentNode && <IconButton icon="chevronLeft" label="返回上一级" onClick={goUp} />}
        <Icon name="workflow" size={17} className="shrink-0 text-accent" />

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

        {currentNode?.project_id && (
          <button
            type="button"
            onClick={() => navigate(`/projects/${encodeURIComponent(currentNode.project_id!)}`)}
            className="hidden shrink-0 items-center gap-1 rounded-control border border-line bg-field px-2 py-0.5 text-xs text-ink-2 transition-colors hover:border-accent hover:text-ink sm:inline-flex"
            title="打开归属项目目录组与关联会话"
          >
            <Icon name="folder" size={12} />
            <span>{projectById.get(currentNode.project_id)?.name || currentNode.project_id}</span>
          </button>
        )}

        <div className="flex shrink-0 items-center gap-1.5">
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
              <Button tone="secondary" size="sm" onClick={() => setDetailsOpen((v) => !v)} className="hidden sm:inline-flex">
                {detailsOpen ? "收起详情" : "详情"}
              </Button>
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

      {/* Collapsible 5-Primitive Inspector Strip */}
      {currentNode && (detailsOpen || currentNode.workspace.dirty || lastCancel) && (
        <div className="shrink-0 border-b border-line bg-surface px-4 py-2.5 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2 text-ink-2">
              <StatePill state={toStatusMark(currentNode.state)} waiting={currentNode.state === "waiting"} />
              <span className="font-mono text-ink-3">
                层级 {currentNode.depth}/{currentNode.policy.max_depth}
              </span>
              <span className="rounded bg-field px-1.5 py-0.5 font-mono">
                {currentNode.workspace.mode === "isolated_worktree"
                  ? `工作树:${currentNode.workspace.branch || "隔离"}`
                  : "只读共享"}
              </span>
              {currentNode.workspace.dirty && (
                <span className="rounded bg-field px-1.5 py-0.5 text-orange">有未提交改动 · 已禁自动提交</span>
              )}
              <span className="text-ink-3">
                直属活跃 {directActive}/{currentNode.policy.max_active_children} · 整树活跃 {treeActive}/{currentNode.policy.max_tree_active}
              </span>
            </div>
            <div className="flex items-center gap-1.5">
              {!isTerminalState(currentNode.state) && detailsOpen && (
                <Button tone="danger" size="sm" onClick={() => void handleCancelSubtree()}>
                  取消子树
                </Button>
              )}
            </div>
          </div>

          {detailsOpen && (
            <div className="mt-2.5 grid gap-2.5 border-t border-line pt-2.5 md:grid-cols-3">
              <div className="rounded-control border border-line bg-page p-2.5">
                <div className="font-medium text-ink">工作空间（Workspace）</div>
                <div className="mt-1 space-y-0.5 text-ink-2">
                  <div>
                    主机：<span className="font-mono text-ink">{currentNode.machine_id}</span>
                  </div>
                  <div className="truncate" title={currentNode.workspace.path}>
                    路径：<span className="font-mono text-ink">{currentNode.workspace.path || "-"}</span>
                  </div>
                  <div>
                    自动提交：<span className="text-green">已禁用（保留待审查）</span>
                  </div>
                </div>
              </div>
              <div className="rounded-control border border-line bg-page p-2.5">
                <div className="font-medium text-ink">策略门禁（单调收紧）</div>
                <div className="mt-1 space-y-0.5 text-ink-2">
                  <div>
                    能力边界：
                    <span className="text-ink">
                      {currentNode.policy.allow_write ? "可写" : "只读"} · {currentNode.policy.allow_outbound ? "允许外发" : "禁止外发"}
                    </span>
                  </div>
                  <div className="truncate">
                    策略制品：<span className="font-mono text-ink">{currentNode.policy.policy_artifact || "继承父级"}</span>
                  </div>
                </div>
              </div>
              <div className="rounded-control border border-line bg-page p-2.5">
                <div className="font-medium text-ink">制品与已装配插件</div>
                <div className="mt-1 space-y-1 text-ink-2">
                  <div className="truncate">
                    角色配置：<span className="font-mono text-ink">{currentNode.profile_artifact || "默认"}</span>
                  </div>
                  <div className="flex flex-wrap gap-1">
                    {loadedModules.map((m) => (
                      <span key={m.id} className="rounded bg-field px-1.5 py-0.5 font-mono text-[10px]">
                        插件:{m.id}
                      </span>
                    ))}
                  </div>
                </div>
              </div>
            </div>
          )}

          {lastCancel && (
            <div className="mt-2 flex items-center justify-between rounded-control border border-line bg-page px-3 py-1.5">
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
        /* ── Root Level (/session-tree): Clean list mixing standalone & aggregated Sessions ── */
        <main className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
          <div className="mx-auto max-w-4xl">
            <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1.5">
                {(
                  [
                    ["all", `全部 (${allTrees.length})`],
                    ["aggregated", "多级聚合"],
                    ["standalone", "独立会话"],
                    ["review", "待审查"],
                  ] as const
                ).map(([id, label]) => (
                  <button
                    key={id}
                    type="button"
                    onClick={() => setRootFilter(id)}
                    className={cx(
                      "rounded-control border px-2.5 py-1 text-xs transition-colors",
                      rootFilter === id
                        ? "border-accent bg-surface font-medium text-ink"
                        : "border-line bg-field text-ink-3 hover:text-ink",
                    )}
                  >
                    {label}
                  </button>
                ))}
                {projects.length > 0 && (
                  <select
                    aria-label="按项目筛选"
                    value={projectFilter}
                    onChange={(e) => setProjectFilter(e.target.value)}
                    className="h-7 rounded-control border border-line bg-surface px-2 text-xs text-ink outline-none focus:border-accent"
                  >
                    <option value="all">全部项目</option>
                    <option value="_none">未归属项目</option>
                    {projects.map((p) => (
                      <option key={p.id} value={p.id}>
                        项目：{p.name}
                      </option>
                    ))}
                  </select>
                )}
              </div>
              <span className="text-xs text-ink-3">
                独立会话直接打开对话 · 聚合会话默认展开 Multica 看板
              </span>
            </div>

            {filteredRoots.length === 0 ? (
              <div className="flex flex-col items-center gap-3 rounded-card border border-line bg-surface p-8 text-center">
                <Icon name="workflow" size={26} className="text-ink-3" />
                <p className="text-sm text-ink-2">当前筛选下暂无会话。</p>
                <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
                  新建会话
                </Button>
              </div>
            ) : (
              <div className="space-y-2">
                {filteredRoots.map((tree) => {
                  const n = tree.node;
                  const childCount = tree.children?.length ?? 0;
                  const totalNodes = tree.rollup.total ?? 1;
                  const reviewCount = tree.rollup.in_review ?? 0;
                  const dirtyCount = tree.rollup.dirty_worktrees ?? 0;

                  return (
                    <div
                      key={nodeKey(n)}
                      role="button"
                      tabIndex={0}
                      onClick={() => drillInto(tree)}
                      onKeyDown={(e) => {
                        if (e.key === "Enter" || e.key === " ") {
                          e.preventDefault();
                          drillInto(tree);
                        }
                      }}
                      className="flex cursor-pointer items-center gap-3 rounded-card border border-line bg-surface px-4 py-3.5 transition-colors hover:border-accent"
                    >
                      <Icon name={childCount > 0 ? "layers" : "chat"} size={18} className="shrink-0 text-ink-3" />
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="truncate text-sm font-semibold text-ink">{n.title || n.session_id}</span>
                          <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} dot={n.state === "active"} />
                          {n.kind !== "session" && (
                            <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium text-ink-3">
                              {KIND_LABELS[n.kind]}
                            </span>
                          )}
                          {n.project_id && (
                            <button
                              type="button"
                              onClick={(e) => {
                                e.stopPropagation();
                                navigate(`/projects/${encodeURIComponent(n.project_id!)}`);
                              }}
                              className="inline-flex items-center gap-1 rounded border border-line bg-field px-1.5 py-0.5 text-[10.5px] font-medium text-ink-2 hover:border-accent hover:text-ink"
                            >
                              <Icon name="folder" size={10} />
                              {projectById.get(n.project_id)?.name || n.project_id}
                            </button>
                          )}
                          {n.project_id && (
                            <span className="rounded bg-field px-1.5 py-0.5 text-[10px] text-ink-3">
                              {describeSessionWorkLocation(n, projectById.get(n.project_id)).label}
                            </span>
                          )}
                        </div>
                        {n.artifact_summary && <p className="mt-1 truncate text-xs text-ink-3">{n.artifact_summary}</p>}
                        <div className="mt-1.5 flex flex-wrap items-center gap-2 text-xs text-ink-3">
                          <span className="font-mono">{n.machine_id}</span>
                          <span>·</span>
                          {childCount > 0 ? (
                            <span>
                              {childCount} 个子会话{totalNodes - 1 > childCount ? `（共 ${totalNodes - 1}）` : ""}
                            </span>
                          ) : (
                            <span>独立会话</span>
                          )}
                          {reviewCount > 0 && <span className="text-accent">· {reviewCount} 待审查</span>}
                          {dirtyCount > 0 && <span className="text-orange">· {dirtyCount} 未提交</span>}
                        </div>
                      </div>
                      <div className="flex shrink-0 items-center gap-1" onClick={(e) => e.stopPropagation()}>
                        <IconButton icon="chat" size={15} label="进入对话" onClick={() => drillInto(tree, "chat")} />
                      </div>
                      <Icon name="chevronRight" size={15} className="shrink-0 text-ink-3" />
                    </div>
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
                <div className="mx-auto max-w-4xl space-y-2">
                  {currentChildren.map((item) => {
                    const n = item.node;
                    const childCount = item.children?.length ?? 0;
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
                        className="flex cursor-pointer items-center gap-3 rounded-card border border-line bg-surface px-4 py-3 transition-colors hover:border-accent"
                      >
                        <div className="min-w-0 flex-1">
                          <div className="truncate text-sm font-medium text-ink">{n.title || n.session_id}</div>
                          <div className="mt-0.5 flex flex-wrap items-center gap-2 text-xs text-ink-3">
                            <span className="font-mono">
                              {n.workspace.mode === "isolated_worktree" ? `工作树:${n.workspace.branch || "隔离"}` : "只读共享"}
                            </span>
                            {n.workspace.dirty && <span className="text-orange">未提交</span>}
                            <span>{childCount > 0 ? `${childCount} 个子会话` : "直接对话"}</span>
                          </div>
                        </div>
                        <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} />
                        <div className="flex items-center gap-1" onClick={(e) => e.stopPropagation()}>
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
            可选语义标签（非必填，任意会话都可以随时派生子会话）
            <select value={rootKind} onChange={(e) => setRootKind(e.target.value as SessionTreeNodeKind)} className={cx(field, "mt-1")}>
              <option value="session">无（普通会话）</option>
              <option value="issue">议题（Issue）</option>
              <option value="project">项目（Project）</option>
            </select>
          </label>
          {projects.length > 0 && (
            <label className="block text-xs text-ink-3">
              归属项目（可选，与工作目录解耦）
              <select
                value={rootProjectId}
                onChange={(e) => setRootProjectId(e.target.value)}
                className={cx(field, "mt-1")}
              >
                <option value="">不归属项目（独立会话）</option>
                {projects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name}
                  </option>
                ))}
              </select>
            </label>
          )}
          <label className="block text-xs text-ink-3">
            工作空间路径（可选，留空即无目录对话）
            <input
              value={rootPath}
              onChange={(e) => setRootPath(e.target.value)}
              placeholder="留空为无目录规划/讨论，或填任意目录路径"
              className={cx(field, "mt-1 font-mono")}
            />
          </label>
          {rootProjectId && projectById.get(rootProjectId) && (
            <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
              <span className="text-ink-3">快捷选项目目录：</span>
              <button
                type="button"
                onClick={() => setRootPath("")}
                className="rounded-control border border-line bg-field px-2 py-0.5 text-ink-2 hover:border-accent"
              >
                无目录
              </button>
              {projectById
                .get(rootProjectId)!
                .directories.filter((d) => d.machine_id === defaultMachineId)
                .map((d, i) => (
                  <button
                    key={`${d.path}-${i}`}
                    type="button"
                    onClick={() => setRootPath(d.path)}
                    className="rounded-control border border-line bg-field px-2 py-0.5 font-mono text-ink-2 hover:border-accent"
                  >
                    {d.role === "primary" ? "主目录" : d.label || "副目录"}: {d.path}
                  </button>
                ))}
            </div>
          )}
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
            <select value={spawnKind} onChange={(e) => setSpawnKind(e.target.value as SessionTreeNodeKind)} className={field}>
              <option value="session">普通会话</option>
              <option value="issue">标签：议题</option>
              <option value="project">标签：项目</option>
            </select>
            <select value={spawnMode} onChange={(e) => setSpawnMode(e.target.value as WorkspaceMode)} className={field}>
              <option value="isolated_worktree">隔离工作树（isolated_worktree）</option>
              <option value="shared_ro">只读共享（shared_ro）</option>
            </select>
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
