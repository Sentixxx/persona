import { useCallback, useEffect, useMemo, useState } from "react";
import { registeredModules, type ModulePageProps } from "../../core/module-host";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { StatusMarkState } from "../../lib/types";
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
            <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium uppercase text-ink-3">
              {n.kind}
            </span>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-0.5" onClick={(e) => e.stopPropagation()}>
          <IconButton icon="chat" label="Open conversation" size={14} onClick={() => onDrillDown(view, "chat")} />
          <Icon name="chevronRight" size={14} className="text-ink-3" />
        </div>
      </div>

      <div className="mt-2 text-sm font-medium text-ink">{n.title || n.session_id}</div>

      {n.artifact_summary && <p className="mt-1 line-clamp-2 text-xs text-ink-3">{n.artifact_summary}</p>}

      <div className="mt-2.5 flex flex-wrap items-center gap-1.5 text-[11px] text-ink-3">
        <span className="rounded bg-field px-1.5 py-0.5 font-mono">
          {n.workspace.mode === "isolated_worktree" ? `wt:${n.workspace.branch || "isolated"}` : "shared_ro"}
        </span>
        {n.workspace.dirty && <span className="rounded bg-field px-1.5 py-0.5 text-orange">uncommitted</span>}
        {!n.policy.allow_write && <span className="rounded bg-field px-1.5 py-0.5 font-mono">ro</span>}
        <span className="ml-auto font-mono">
          {childCount > 0
            ? `${childCount} sub${descendantCount > childCount ? ` · ${descendantCount} total` : ""}`
            : "chat"}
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
              onClick={() => onMoveState(n, "completed", false, "Approved from board.")}
            >
              Approve
            </Button>
          ) : col === "active" ? (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "in_review")}>
              Review
            </Button>
          ) : col === "waiting" ? (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "active")}>
              Resume
            </Button>
          ) : (
            <Button tone="secondary" size="sm" onClick={() => onMoveState(n, "active")}>
              Reopen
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

  const [trees, setTrees] = useState<SessionTreeView[]>([]);
  const [pools, setPools] = useState<ExecutionPoolSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  // Root filter & per-level view state
  const [rootFilter, setRootFilter] = useState<"all" | "aggregated" | "standalone" | "review">("all");
  const [nodeTab, setNodeTab] = useState<"board" | "chat">("board");
  const [pendingTab, setPendingTab] = useState<"board" | "chat" | null>(null);
  const [boardLayout, setBoardLayout] = useState<"board" | "list">("board");
  const [detailsOpen, setDetailsOpen] = useState(false);

  // Native Persona Dialogs
  const [rootOpen, setRootOpen] = useState(false);
  const [rootTitle, setRootTitle] = useState("");
  const [rootKind, setRootKind] = useState<SessionTreeNodeKind>("session");
  const [rootPath, setRootPath] = useState("/workspace/persona-core");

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
      const [list, poolList] = await Promise.all([
        adapter.listTrees(),
        adapter.listPools ? adapter.listPools() : Promise.resolve([]),
      ]);
      setTrees(list);
      setPools(poolList);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [adapter]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  // Multi-level nested route resolution:
  //   path = []                   -> Root Sessions overview (clean list, mixes standalone & aggregated sessions)
  //   path = [seg0, seg1, ...]    -> Inside that exact Session (adaptive: Board if it has children, embedded Chat if leaf)
  const resolved = useMemo(() => resolveRoutePath(trees, path), [trees, path]);
  const currentView = resolved?.view ?? null;
  const currentNode = currentView?.node ?? null;
  const currentRootTree = resolved?.tree ?? null;
  const ancestors = resolved?.ancestors ?? [];
  const canonicalPath = resolved?.canonicalPath ?? [];
  const currentChildren: readonly SessionTreeView[] = currentView?.children ?? [];

  // Canonicalize legacy 2-segment URLs (/session-tree/mid/sid) to full multi-level nested paths.
  useEffect(() => {
    if (!resolved) return;
    if (path.join("/") !== resolved.canonicalPath.join("/")) {
      goTreeRoute(resolved.canonicalPath, true);
    }
  }, [path, resolved]);

  // Adaptive default whenever the route node changes:
  //   - Explicit click on Chat icon -> "chat"
  //   - Node has sub-sessions       -> "board" (Multica Kanban of its direct children)
  //   - Leaf / standalone session   -> "chat" (embedded Persona native ChatView)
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

  const filteredRoots = useMemo(() => {
    return trees.filter((t) => {
      const hasKids = (t.children?.length ?? 0) > 0;
      if (rootFilter === "aggregated") return hasKids;
      if (rootFilter === "standalone") return !hasKids;
      if (rootFilter === "review") return (t.rollup.in_review ?? 0) > 0 || t.node.state === "in_review";
      return true;
    });
  }, [trees, rootFilter]);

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
        machine_id: "macbook",
        session_id: sid,
        kind: rootKind,
        title: rootTitle.trim() || `Session ${sid}`,
        workspace: { mode: "shared_ro", path: rootPath.trim() || "/workspace/persona-core", auto_commit: false },
        policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true, allow_outbound: false },
      });
      setRootOpen(false);
      setRootTitle("");
      toast(`Created session ${created.title || created.session_id}`);
      await refresh();
      goTreeRoute([encodeNodeSegment(created)]);
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleSpawn = async () => {
    if (!currentNode) return;
    try {
      const created = await adapter.spawnChild({
        parent_machine_id: currentNode.machine_id,
        parent_session_id: currentNode.session_id,
        kind: spawnKind,
        title: spawnTitle.trim() || `${spawnAllowWrite ? "Worker" : "Reviewer"} (d${currentNode.depth + 1})`,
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
      toast(`Spawned ${created.title || created.session_id} (${created.workspace.mode})`);
      await refresh();
      // Naturally transition to Board when spawning a child under a previously leaf Session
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
      toast(`Marked ${node.title || node.session_id} as ${state}`);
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
        reason: "Canceled from Sessions",
      });
      setLastCancel(res);
      toast(`Canceled ${res.canceled.length} session(s); preserved ${res.preserved_worktrees?.length ?? 0} worktree(s).`);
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

  // Detect whether currentNode is one of Persona Assistant's own conversations so ChatView renders it in assistant mode.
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
        {onToggleSidebar && <IconButton icon="sidebar" label="Sidebar" onClick={onToggleSidebar} className="lg:hidden" />}
        {currentNode && <IconButton icon="chevronLeft" label="Up one level" onClick={goUp} />}
        <Icon name="workflow" size={17} className="shrink-0 text-accent" />

        <nav aria-label="Session hierarchy breadcrumb" className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto text-sm">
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
            Sessions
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
                  Board ({currentChildren.length})
                </button>
                <button
                  type="button"
                  onClick={() => setNodeTab("chat")}
                  className={cx(
                    "rounded-control px-2 py-0.5 text-xs transition-colors",
                    nodeTab === "chat" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                  )}
                >
                  Chat
                </button>
              </div>
              {currentNode.state === "in_review" && (
                <Button
                  tone="primary"
                  size="sm"
                  icon="check"
                  onClick={() => void handleMoveState(currentNode, "completed", false, "Approved.")}
                >
                  Approve
                </Button>
              )}
              <Button tone="secondary" size="sm" onClick={() => setDetailsOpen((v) => !v)} className="hidden sm:inline-flex">
                {detailsOpen ? "Hide Info" : "Info"}
              </Button>
              <Button tone="primary" size="sm" icon="plus" disabled={!canSpawnHere} onClick={() => setSpawnOpen(true)}>
                Spawn
              </Button>
            </>
          ) : (
            <>
              <Button
                tone="secondary"
                size="sm"
                icon="layers"
                onClick={() => navigate({ name: "settings" })}
                className="hidden sm:inline-flex"
              >
                Pools
              </Button>
              <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
                New Session
              </Button>
            </>
          )}
        </div>
      </header>

      {/* Collapsible 5-Primitive Inspector Strip (hidden by default so Board or Chat stays uncluttered) */}
      {currentNode && (detailsOpen || currentNode.workspace.dirty || lastCancel) && (
        <div className="shrink-0 border-b border-line bg-surface px-4 py-2.5 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2 text-ink-2">
              <StatePill state={toStatusMark(currentNode.state)} waiting={currentNode.state === "waiting"} />
              <span className="font-mono text-ink-3">
                d{currentNode.depth}/{currentNode.policy.max_depth}
              </span>
              <span className="rounded bg-field px-1.5 py-0.5 font-mono">
                {currentNode.workspace.mode === "isolated_worktree"
                  ? `wt:${currentNode.workspace.branch || "isolated"}`
                  : "shared_ro"}
              </span>
              {currentNode.workspace.dirty && (
                <span className="rounded bg-field px-1.5 py-0.5 text-orange">uncommitted · auto_commit=off</span>
              )}
              <span className="font-mono text-ink-3">
                children {directActive}/{currentNode.policy.max_active_children} · tree {treeActive}/{currentNode.policy.max_tree_active}
              </span>
            </div>
            <div className="flex items-center gap-1.5">
              {!isTerminalState(currentNode.state) && detailsOpen && (
                <Button tone="danger" size="sm" onClick={() => void handleCancelSubtree()}>
                  Cancel Subtree
                </Button>
              )}
            </div>
          </div>

          {detailsOpen && (
            <div className="mt-2.5 grid gap-2.5 border-t border-line pt-2.5 md:grid-cols-3">
              <div className="rounded-control border border-line bg-page p-2.5">
                <div className="font-medium text-ink">Workspace</div>
                <div className="mt-1 space-y-0.5 text-ink-2">
                  <div>
                    Host: <span className="font-mono text-ink">{currentNode.machine_id}</span>
                  </div>
                  <div className="truncate" title={currentNode.workspace.path}>
                    Path: <span className="font-mono text-ink">{currentNode.workspace.path || "-"}</span>
                  </div>
                  <div>
                    Auto-commit: <span className="font-mono text-green">disabled</span>
                  </div>
                </div>
              </div>
              <div className="rounded-control border border-line bg-page p-2.5">
                <div className="font-medium text-ink">Policy Gate (Monotonic)</div>
                <div className="mt-1 space-y-0.5 text-ink-2">
                  <div>
                    Capabilities:{" "}
                    <span className="font-mono text-ink">
                      write={String(currentNode.policy.allow_write)} · outbound={String(Boolean(currentNode.policy.allow_outbound))}
                    </span>
                  </div>
                  <div className="truncate">
                    Policy: <span className="font-mono text-ink">{currentNode.policy.policy_artifact || "inherited"}</span>
                  </div>
                </div>
              </div>
              <div className="rounded-control border border-line bg-page p-2.5">
                <div className="font-medium text-ink">Artifacts & Plugins</div>
                <div className="mt-1 space-y-1 text-ink-2">
                  <div className="truncate">
                    Profile: <span className="font-mono text-ink">{currentNode.profile_artifact || "default"}</span>
                  </div>
                  <div className="flex flex-wrap gap-1">
                    {loadedModules.map((m) => (
                      <span key={m.id} className="rounded bg-field px-1.5 py-0.5 font-mono text-[10px]">
                        module:{m.id}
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
                Canceled {lastCancel.canceled.length} session(s); preserved {lastCancel.preserved_worktrees?.length ?? 0} worktree(s).
              </span>
              <button type="button" onClick={() => setLastCancel(null)} className="text-ink-3 hover:text-ink">
                Dismiss
              </button>
            </div>
          )}
        </div>
      )}

      {/* Main Workspace Area */}
      {loading ? (
        <div className="p-6">
          <Loading label="Loading sessions..." />
        </div>
      ) : error ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <Icon name="workflow" size={28} className="text-ink-3" />
          <h2 className="text-base font-semibold text-ink">Could not load Sessions</h2>
          <p className="max-w-sm text-sm text-ink-3">{error}</p>
          <Button tone="secondary" onClick={() => void refresh()}>
            Retry
          </Button>
        </div>
      ) : missingRouteNode ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <Icon name="workflow" size={28} className="text-ink-3" />
          <h2 className="text-base font-semibold text-ink">Session not found</h2>
          <p className="max-w-sm font-mono text-xs text-ink-3">/{["session-tree", ...path].join("/")}</p>
          <Button tone="secondary" onClick={() => goTreeRoute([])}>
            Back to Sessions
          </Button>
        </div>
      ) : !currentNode ? (
        /* ── Root Level (/session-tree): Clean list mixing standalone Sessions and aggregated Sessions ── */
        <main className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
          <div className="mx-auto max-w-4xl">
            <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1.5">
                {(
                  [
                    ["all", `All (${trees.length})`],
                    ["aggregated", "With Sub-sessions"],
                    ["standalone", "Standalone"],
                    ["review", "In Review"],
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
              </div>
              <span className="text-xs text-ink-3">
                Standalone sessions open directly in Chat · Aggregated sessions open as a Multica Board
              </span>
            </div>

            {filteredRoots.length === 0 ? (
              <div className="flex flex-col items-center gap-3 rounded-card border border-line bg-surface p-8 text-center">
                <Icon name="workflow" size={26} className="text-ink-3" />
                <p className="text-sm text-ink-2">No sessions match this filter.</p>
                <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
                  New Session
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
                            <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium uppercase text-ink-3">
                              {n.kind}
                            </span>
                          )}
                        </div>
                        {n.artifact_summary && <p className="mt-1 truncate text-xs text-ink-3">{n.artifact_summary}</p>}
                        <div className="mt-1.5 flex flex-wrap items-center gap-2 text-xs text-ink-3">
                          <span className="font-mono">{n.machine_id}</span>
                          <span>·</span>
                          {childCount > 0 ? (
                            <span>
                              {childCount} sub-session{childCount > 1 ? "s" : ""}
                              {totalNodes - 1 > childCount ? ` (${totalNodes - 1} total)` : ""}
                            </span>
                          ) : (
                            <span>Standalone session</span>
                          )}
                          {reviewCount > 0 && <span className="text-accent">· {reviewCount} in review</span>}
                          {dirtyCount > 0 && <span className="text-orange">· {dirtyCount} uncommitted</span>}
                        </div>
                      </div>
                      <div className="flex shrink-0 items-center gap-1" onClick={(e) => e.stopPropagation()}>
                        <IconButton icon="chat" size={15} label="Open chat" onClick={() => drillInto(tree, "chat")} />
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
        /* ── Embedded Persona Native ChatView (stays inside the multi-level route!) ── */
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
              <h2 className="text-sm font-semibold text-ink">No sub-sessions yet</h2>
              <p className="text-xs text-ink-3">
                {canSpawnHere
                  ? `This is currently a standalone leaf session. Spawn sub-sessions anytime to turn it into a Multica board (depth ${currentNode.depth + 1}/${currentNode.policy.max_depth}).`
                  : isTerminalState(currentNode.state)
                    ? `This session is ${currentNode.state}.`
                    : `Reached monotonic depth limit (${currentNode.depth}/${currentNode.policy.max_depth}).`}
              </p>
              <div className="flex gap-2">
                <Button tone="secondary" size="sm" icon="chat" onClick={() => setNodeTab("chat")}>
                  Open Chat
                </Button>
                {canSpawnHere && (
                  <Button tone="primary" size="sm" icon="plus" onClick={() => setSpawnOpen(true)}>
                    Spawn Sub-session
                  </Button>
                )}
              </div>
            </div>
          ) : (
            <>
              <div className="mb-3 flex items-center justify-between">
                <span className="text-xs text-ink-3">
                  {currentChildren.length} direct sub-session{currentChildren.length > 1 ? "s" : ""} · click any card to drill down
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
                    Kanban
                  </button>
                  <button
                    type="button"
                    onClick={() => setBoardLayout("list")}
                    className={cx(
                      "rounded-control px-2 py-0.5 text-xs",
                      boardLayout === "list" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    List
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
                            <h2 className="text-xs font-semibold uppercase text-ink-2">{col.label}</h2>
                            <span className="rounded-full bg-surface px-2 py-0.5 font-mono text-[11px] text-ink-3">
                              {colItems.length}
                            </span>
                          </div>
                          {canSpawnHere && (
                            <IconButton
                              icon="plus"
                              size={14}
                              label={`Spawn in ${col.label}`}
                              onClick={() => setSpawnOpen(true)}
                            />
                          )}
                        </div>
                        <div className="flex flex-1 flex-col gap-2">
                          {colItems.length === 0 ? (
                            <div className="flex flex-1 items-center justify-center rounded-control border border-dashed border-line p-4 text-xs text-ink-3">
                              Empty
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
                              {n.workspace.mode === "isolated_worktree" ? `wt:${n.workspace.branch || "isolated"}` : "shared_ro"}
                            </span>
                            {n.workspace.dirty && <span className="text-orange">uncommitted</span>}
                            <span>{childCount > 0 ? `${childCount} sub-session(s)` : "leaf chat"}</span>
                          </div>
                        </div>
                        <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} />
                        <div className="flex items-center gap-1" onClick={(e) => e.stopPropagation()}>
                          <IconButton icon="chat" size={14} label="Open chat" onClick={() => drillInto(item, "chat")} />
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

      {/* Native Persona Dialog: New Session (no forced Project/Issue required) */}
      <Dialog
        open={rootOpen}
        onClose={() => setRootOpen(false)}
        title="New Session"
        footer={
          <div className="flex justify-end gap-2">
            <Button tone="secondary" onClick={() => setRootOpen(false)}>
              Cancel
            </Button>
            <Button tone="primary" onClick={() => void handleCreateRoot()}>
              Create
            </Button>
          </div>
        }
      >
        <div className="space-y-3">
          <label className="block text-xs text-ink-3">
            Title
            <input value={rootTitle} onChange={(e) => setRootTitle(e.target.value)} placeholder="e.g. Fix /orders latency" className={cx(field, "mt-1")} />
          </label>
          <label className="block text-xs text-ink-3">
            Optional tag (never required; any Session can spawn sub-sessions)
            <select value={rootKind} onChange={(e) => setRootKind(e.target.value as SessionTreeNodeKind)} className={cx(field, "mt-1")}>
              <option value="session">None (plain Session)</option>
              <option value="issue">issue</option>
              <option value="project">project</option>
            </select>
          </label>
          <label className="block text-xs text-ink-3">
            Workspace path
            <input value={rootPath} onChange={(e) => setRootPath(e.target.value)} className={cx(field, "mt-1 font-mono")} />
          </label>
        </div>
      </Dialog>

      {/* Native Persona Dialog: Spawn Sub-session with Pool Picker & Monotonic Gate Preflight */}
      <Dialog
        open={spawnOpen}
        onClose={() => setSpawnOpen(false)}
        title={currentNode ? `Spawn Sub-session under ${currentNode.title || currentNode.session_id}` : "Spawn Sub-session"}
        footer={
          <div className="flex justify-end gap-2">
            <Button tone="secondary" onClick={() => setSpawnOpen(false)}>
              Cancel
            </Button>
            <Button tone="primary" onClick={() => void handleSpawn()}>
              Spawn
            </Button>
          </div>
        }
      >
        <div className="space-y-3 text-sm">
          <input value={spawnTitle} onChange={(e) => setSpawnTitle(e.target.value)} placeholder="Title (e.g. Worker · Postgres tests)" className={field} />
          <div className="grid grid-cols-2 gap-2">
            <select value={spawnKind} onChange={(e) => setSpawnKind(e.target.value as SessionTreeNodeKind)} className={field}>
              <option value="session">plain Session</option>
              <option value="issue">tag: issue</option>
              <option value="project">tag: project</option>
            </select>
            <select value={spawnMode} onChange={(e) => setSpawnMode(e.target.value as WorkspaceMode)} className={field}>
              <option value="isolated_worktree">isolated_worktree</option>
              <option value="shared_ro">shared_ro</option>
            </select>
          </div>
          {pools.length > 0 && (
            <label className="block text-xs text-ink-3">
              Execution pool (optional)
              <select value={spawnPool} onChange={(e) => setSpawnPool(e.target.value)} className={cx(field, "mt-1")}>
                <option value="">Default / Inherited runtime</option>
                {pools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name ? `${p.name} (${p.id})` : p.id}
                  </option>
                ))}
              </select>
            </label>
          )}
          <input value={spawnBranch} onChange={(e) => setSpawnBranch(e.target.value)} placeholder="Branch (optional)" className={cx(field, "font-mono")} />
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
              allow_write
            </label>
            <label className="flex items-center gap-1.5">
              <input type="checkbox" checked={spawnAllowOutbound} onChange={(e) => setSpawnAllowOutbound(e.target.checked)} />
              allow_outbound
            </label>
            <label className="flex items-center gap-1.5 text-red">
              <input type="checkbox" checked={spawnAutoCommit} onChange={(e) => setSpawnAutoCommit(e.target.checked)} />
              auto_commit (forbidden)
            </label>
          </div>
          <div className="grid grid-cols-2 gap-2 text-xs text-ink-3">
            <label>
              max_depth
              <input type="number" min={0} max={16} value={spawnMaxDepth} onChange={(e) => setSpawnMaxDepth(Number(e.target.value))} className={cx(field, "mt-1 font-mono")} />
            </label>
            <label>
              max_active_children
              <input type="number" min={0} max={32} value={spawnMaxChildren} onChange={(e) => setSpawnMaxChildren(Number(e.target.value))} className={cx(field, "mt-1 font-mono")} />
            </label>
          </div>
          {gatePreflight && <div className="rounded-control bg-danger-wash p-2.5 text-xs text-red">{gatePreflight}</div>}
        </div>
      </Dialog>
    </div>
  );
}
