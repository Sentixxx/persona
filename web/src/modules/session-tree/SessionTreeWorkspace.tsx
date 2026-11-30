import { useCallback, useEffect, useMemo, useState } from "react";
import { registeredModules, type ModulePageProps } from "../../core/module-host";
import { navigate } from "../../lib/router";
import type { StatusMarkState } from "../../lib/types";
import { Button, cx, Dialog, IconButton, Loading, StatePill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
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

function openSessionChat(node: SessionTreeNode) {
  if (node.depth === 0 && node.kind === "project") {
    navigate({ name: "persona" });
    return;
  }
  navigate({ name: "session", mid: node.machine_id, sid: node.session_id });
}

interface SessionCardProps {
  view: SessionTreeView;
  onDrillDown: (view: SessionTreeView) => void;
  onOpenChat: (node: SessionTreeNode) => void;
  onMoveState: (node: SessionTreeNode, state: SessionTreeState, dirty?: boolean, summary?: string) => void;
}

function SessionCard({ view, onDrillDown, onOpenChat, onMoveState }: SessionCardProps) {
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
          <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium uppercase text-ink-3">
            {n.kind}
          </span>
          <span className="font-mono text-[11px] text-ink-3">d{n.depth}</span>
          <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} dot={n.state === "active" || n.state === "needs_you"} />
        </div>
        <div className="flex shrink-0 items-center gap-0.5" onClick={(e) => e.stopPropagation()}>
          <IconButton icon="chat" label="Open in Assistant" size={14} onClick={() => onOpenChat(n)} />
          <Icon name="chevronRight" size={14} className="text-ink-3" />
        </div>
      </div>

      <div className="mt-2 text-sm font-medium text-ink">{n.title || n.session_id}</div>

      {n.artifact_summary && (
        <p className="mt-1 line-clamp-2 text-xs text-ink-3">{n.artifact_summary}</p>
      )}

      <div className="mt-2.5 flex flex-wrap items-center gap-1.5 text-[11px] text-ink-3">
        <span className="rounded bg-field px-1.5 py-0.5 font-mono">
          {n.workspace.mode === "isolated_worktree" ? `wt:${n.workspace.branch || "isolated"}` : "shared_ro"}
        </span>
        {n.workspace.dirty && <span className="rounded bg-field px-1.5 py-0.5 text-orange">uncommitted</span>}
        {!n.policy.allow_write && <span className="rounded bg-field px-1.5 py-0.5 font-mono">ro</span>}
        <span className="ml-auto font-mono">
          {childCount > 0
            ? `${childCount} child${childCount > 1 ? "ren" : ""}${descendantCount > childCount ? ` (${descendantCount})` : ""}`
            : "open level"}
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
  const [trees, setTrees] = useState<SessionTreeView[]>([]);
  const [pools, setPools] = useState<ExecutionPoolSummary[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [viewMode, setViewMode] = useState<"board" | "list">("board");
  const [detailsOpen, setDetailsOpen] = useState(false);

  // Native Persona Dialogs
  const [rootOpen, setRootOpen] = useState(false);
  const [rootTitle, setRootTitle] = useState("");
  const [rootKind, setRootKind] = useState<SessionTreeNodeKind>("project");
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

  const [promptDraft, setPromptDraft] = useState("");
  const [sending, setSending] = useState(false);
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

  // Multi-level route resolution: path=[] is the root index; path=[seg0, seg1, ...] drills into that exact Session.
  const resolved = useMemo(() => resolveRoutePath(trees, path), [trees, path]);
  const currentView = resolved?.view ?? null;
  const currentNode = currentView?.node ?? null;
  const currentRootTree = resolved?.tree ?? null;
  const ancestors = resolved?.ancestors ?? [];
  const canonicalPath = resolved?.canonicalPath ?? [];

  // Canonicalize legacy 2-segment URLs (/session-tree/mid/sid) to full multi-level nested paths.
  useEffect(() => {
    if (!resolved) return;
    if (path.join("/") !== resolved.canonicalPath.join("/")) {
      goTreeRoute(resolved.canonicalPath, true);
    }
  }, [path, resolved]);

  // Sync spawn dialog defaults whenever the active route level changes.
  useEffect(() => {
    if (!currentNode) return;
    setSpawnMaxDepth(currentNode.policy.max_depth);
    setSpawnMaxChildren(Math.min(currentNode.policy.max_active_children, 2));
    const canWrite = currentNode.policy.allow_write;
    setSpawnAllowWrite(canWrite);
    setSpawnMode(canWrite ? "isolated_worktree" : "shared_ro");
    setSpawnAllowOutbound(false);
    setSpawnAutoCommit(false);
    setSpawnKind(currentNode.depth === 0 ? "issue" : "session");
    setDetailsOpen(false);
  }, [currentNode?.machine_id, currentNode?.session_id]);

  // Homogeneous items at this route level: roots at depth -1, or direct children at depth N.
  const levelItems: readonly SessionTreeView[] = currentView ? (currentView.children ?? []) : trees;

  const byColumn = useMemo(() => {
    const grouped: Record<KanbanColumnId, SessionTreeView[]> = {
      active: [],
      waiting: [],
      in_review: [],
      done: [],
    };
    for (const item of levelItems) {
      grouped[columnForState(item.node.state)].push(item);
    }
    return grouped;
  }, [levelItems]);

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

  const drillInto = (target: SessionTreeView) => {
    const seg = encodeNodeSegment(target.node);
    goTreeRoute(currentView ? [...canonicalPath, seg] : [seg]);
  };

  const goUp = () => {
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
      toast(`Created root session ${created.title || created.session_id}`);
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
        reason: "Canceled from Session Tree",
      });
      setLastCancel(res);
      toast(`Canceled ${res.canceled.length} session(s); preserved ${res.preserved_worktrees?.length ?? 0} worktree(s).`);
      await refresh();
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleSendToAssistant = async () => {
    if (!currentNode || !promptDraft.trim() || sending) return;
    setSending(true);
    try {
      await adapter.sendPrompt(currentNode, promptDraft.trim());
      setPromptDraft("");
      toast(`Sent instruction to ${currentNode.title || currentNode.session_id}`);
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    } finally {
      setSending(false);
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

  return (
    <div className="flex h-full flex-col bg-page">
      {/* Multi-level Route Header with Interactive Breadcrumb */}
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line bg-surface px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label="Sidebar" onClick={onToggleSidebar} className="lg:hidden" />}
        {currentNode && <IconButton icon="chevronLeft" label="Up one level" onClick={goUp} />}
        <Icon name="workflow" size={17} className="shrink-0 text-accent" />

        <nav aria-label="Session hierarchy breadcrumb" className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto text-sm">
          <button
            type="button"
            onClick={() => goTreeRoute([])}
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
                  onClick={() => goTreeRoute(canonicalPath.slice(0, idx + 1))}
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
          <div className="hidden items-center rounded-control border border-line bg-field p-0.5 sm:flex">
            <button
              type="button"
              onClick={() => setViewMode("board")}
              className={cx(
                "rounded-control px-2 py-0.5 text-xs transition-colors",
                viewMode === "board" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
              )}
            >
              Board
            </button>
            <button
              type="button"
              onClick={() => setViewMode("list")}
              className={cx(
                "rounded-control px-2 py-0.5 text-xs transition-colors",
                viewMode === "list" ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
              )}
            >
              List
            </button>
          </div>
          <Button
            tone="secondary"
            size="sm"
            icon="layers"
            onClick={() => navigate({ name: "settings" })}
            className="hidden md:inline-flex"
          >
            Pools
          </Button>
          {currentNode ? (
            <>
              <Button tone="secondary" size="sm" icon="chat" onClick={() => openSessionChat(currentNode)}>
                Open Chat
              </Button>
              <Button tone="primary" size="sm" icon="plus" disabled={!canSpawnHere} onClick={() => setSpawnOpen(true)}>
                Spawn
              </Button>
            </>
          ) : (
            <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
              New Session
            </Button>
          )}
        </div>
      </header>

      {/* Current Session Context Strip (shown when drilled into any Session level) */}
      {currentNode && (
        <div className="shrink-0 border-b border-line bg-surface px-4 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium uppercase text-ink-3">
                {currentNode.kind}
              </span>
              <h1 className="truncate text-base font-semibold text-ink">{currentNode.title || currentNode.session_id}</h1>
              <StatePill state={toStatusMark(currentNode.state)} waiting={currentNode.state === "waiting"} />
              <span className="font-mono text-xs text-ink-3">
                d{currentNode.depth}/{currentNode.policy.max_depth}
              </span>
              <span className="rounded bg-field px-2 py-0.5 font-mono text-xs text-ink-2">
                {currentNode.workspace.mode === "isolated_worktree"
                  ? `wt:${currentNode.workspace.branch || "isolated"}`
                  : "shared_ro"}
              </span>
              {currentNode.workspace.dirty && (
                <span className="rounded bg-field px-2 py-0.5 text-xs text-orange">uncommitted · auto_commit=off</span>
              )}
              <span className="hidden font-mono text-xs text-ink-3 sm:inline">
                children {directActive}/{currentNode.policy.max_active_children} · tree {treeActive}/{currentNode.policy.max_tree_active}
              </span>
            </div>

            <div className="flex flex-wrap items-center gap-1.5">
              {currentNode.state === "in_review" && (
                <Button
                  tone="primary"
                  size="sm"
                  icon="check"
                  onClick={() => void handleMoveState(currentNode, "completed", false, "Approved in Session Board.")}
                >
                  Approve & Complete
                </Button>
              )}
              <Button tone="secondary" size="sm" onClick={() => setDetailsOpen((v) => !v)}>
                {detailsOpen ? "Hide Details" : "Details"}
              </Button>
              {!isTerminalState(currentNode.state) && (
                <Button tone="danger" size="sm" onClick={() => void handleCancelSubtree()}>
                  Cancel Subtree
                </Button>
              )}
            </div>
          </div>

          {/* Direct Assistant steering bar for this Session level */}
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void handleSendToAssistant();
            }}
            className="mt-2.5 flex items-center gap-2"
          >
            <input
              value={promptDraft}
              onChange={(e) => setPromptDraft(e.target.value)}
              placeholder={`Message ${currentNode.title || currentNode.session_id} via ${adapter.label}...`}
              className={cx(field, "py-1.5 text-xs")}
            />
            <Button type="submit" tone="secondary" size="sm" busy={sending} disabled={!promptDraft.trim()}>
              Send
            </Button>
          </form>

          {/* Optional expandable 5-Primitive Inspector (Workspace, Policy Gate, Artifacts, Mounted Plugins) */}
          {detailsOpen && (
            <div className="mt-3 grid gap-3 border-t border-line pt-3 text-xs md:grid-cols-3">
              <div className="rounded-control border border-line bg-page p-3">
                <div className="font-medium text-ink">Workspace</div>
                <div className="mt-1.5 space-y-1 text-ink-2">
                  <div>
                    Host: <span className="font-mono text-ink">{currentNode.machine_id}</span>
                  </div>
                  <div className="truncate" title={currentNode.workspace.path}>
                    Path: <span className="font-mono text-ink">{currentNode.workspace.path || "-"}</span>
                  </div>
                  {currentNode.workspace.branch && (
                    <div>
                      Branch: <span className="font-mono text-ink">{currentNode.workspace.branch}</span>
                    </div>
                  )}
                  <div>
                    Auto-commit: <span className="font-mono text-green">disabled</span>
                  </div>
                </div>
              </div>

              <div className="rounded-control border border-line bg-page p-3">
                <div className="font-medium text-ink">Policy Gate (Monotonic)</div>
                <div className="mt-1.5 space-y-1 text-ink-2">
                  <div>
                    Depth: <span className="font-mono text-ink">{currentNode.depth} / {currentNode.policy.max_depth}</span>
                  </div>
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

              <div className="rounded-control border border-line bg-page p-3">
                <div className="font-medium text-ink">Artifacts & Core Plugins</div>
                <div className="mt-1.5 space-y-1 text-ink-2">
                  <div className="truncate">
                    Profile: <span className="font-mono text-ink">{currentNode.profile_artifact || "default"}</span>
                  </div>
                  {currentNode.artifact_summary && <p className="text-ink">{currentNode.artifact_summary}</p>}
                  <div className="flex flex-wrap gap-1 pt-1">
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
            <div className="mt-2.5 flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-page px-3 py-2 text-xs">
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

      {/* Main Content Area: Recursive Multica Kanban Board or List */}
      <main className="min-h-0 flex-1 overflow-y-auto p-4">
        {loading ? (
          <div className="p-4">
            <Loading label="Loading sessions..." />
          </div>
        ) : error ? (
          <div className="flex h-full flex-col items-center justify-center gap-3 text-center">
            <Icon name="workflow" size={28} className="text-ink-3" />
            <h2 className="text-base font-semibold text-ink">Could not load Sessions</h2>
            <p className="max-w-sm text-sm text-ink-3">{error}</p>
            <Button tone="secondary" onClick={() => void refresh()}>
              Retry
            </Button>
          </div>
        ) : missingRouteNode ? (
          <div className="flex h-full flex-col items-center justify-center gap-3 text-center">
            <Icon name="workflow" size={28} className="text-ink-3" />
            <h2 className="text-base font-semibold text-ink">Session not found in hierarchy</h2>
            <p className="max-w-sm font-mono text-xs text-ink-3">/{["session-tree", ...path].join("/")}</p>
            <Button tone="secondary" onClick={() => goTreeRoute([])}>
              Back to Root Sessions
            </Button>
          </div>
        ) : levelItems.length === 0 ? (
          <div className="mx-auto mt-8 flex max-w-md flex-col items-center gap-3 rounded-card border border-line bg-surface p-6 text-center">
            <Icon name="workflow" size={26} className="text-ink-3" />
            <h2 className="text-sm font-semibold text-ink">
              {currentNode ? `No sub-sessions under ${currentNode.title || currentNode.session_id}` : "No sessions yet"}
            </h2>
            <p className="text-xs text-ink-3">
              {currentNode
                ? canSpawnHere
                  ? `Every Session can recursively spawn sub-sessions (next depth: d${currentNode.depth + 1}/${currentNode.policy.max_depth}).`
                  : isTerminalState(currentNode.state)
                    ? `This session is ${currentNode.state} and cannot spawn new children.`
                    : `Reached monotonic depth limit (${currentNode.depth}/${currentNode.policy.max_depth}).`
                : "Sessions aggregate naturally into Issues and Projects. Create a root Session to start."}
            </p>
            {currentNode ? (
              <div className="flex gap-2">
                <Button tone="secondary" size="sm" icon="chat" onClick={() => openSessionChat(currentNode)}>
                  Open Chat
                </Button>
                {canSpawnHere && (
                  <Button tone="primary" size="sm" icon="plus" onClick={() => setSpawnOpen(true)}>
                    Spawn Sub-session
                  </Button>
                )}
              </div>
            ) : (
              <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
                New Session
              </Button>
            )}
          </div>
        ) : viewMode === "board" ? (
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-4">
            {KANBAN_COLUMNS.map((col) => {
              const colItems = byColumn[col.id];
              return (
                <section
                  key={col.id}
                  data-kanban-column={col.id}
                  className="flex min-h-[220px] flex-col rounded-card border border-line bg-field p-2.5"
                >
                  <div className="mb-2.5 flex items-center justify-between px-1">
                    <div className="flex items-center gap-2">
                      <h2 className="text-xs font-semibold uppercase text-ink-2">{col.label}</h2>
                      <span className="rounded-full bg-surface px-2 py-0.5 font-mono text-[11px] text-ink-3">
                        {colItems.length}
                      </span>
                    </div>
                    {(currentNode ? canSpawnHere : true) && (
                      <IconButton
                        icon="plus"
                        size={14}
                        label={currentNode ? `Spawn in ${col.label}` : `New session in ${col.label}`}
                        onClick={() => (currentNode ? setSpawnOpen(true) : setRootOpen(true))}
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
                          onOpenChat={openSessionChat}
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
            {levelItems.map((item) => {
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
                  <span className="rounded border border-line bg-field px-1.5 py-0.5 text-[10px] font-medium uppercase text-ink-3">
                    {n.kind}
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-sm font-medium text-ink">{n.title || n.session_id}</div>
                    <div className="mt-0.5 flex flex-wrap items-center gap-2 text-xs text-ink-3">
                      <span className="font-mono">d{n.depth}</span>
                      <span className="font-mono">
                        {n.workspace.mode === "isolated_worktree" ? `wt:${n.workspace.branch || "isolated"}` : "shared_ro"}
                      </span>
                      {n.workspace.dirty && <span className="text-orange">uncommitted</span>}
                      <span>{childCount} sub-session(s)</span>
                    </div>
                  </div>
                  <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} />
                  <div className="flex items-center gap-1" onClick={(e) => e.stopPropagation()}>
                    <IconButton icon="chat" size={14} label="Open in Assistant" onClick={() => openSessionChat(n)} />
                  </div>
                  <Icon name="chevronRight" size={14} className="shrink-0 text-ink-3" />
                </div>
              );
            })}
          </div>
        )}
      </main>

      {/* Native Persona Dialog: New Root Session */}
      <Dialog
        open={rootOpen}
        onClose={() => setRootOpen(false)}
        title="New Root Session"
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
            <input value={rootTitle} onChange={(e) => setRootTitle(e.target.value)} placeholder="Persona Core Bootstrap" className={cx(field, "mt-1")} />
          </label>
          <label className="block text-xs text-ink-3">
            Semantic tag (optional, non-binding)
            <select value={rootKind} onChange={(e) => setRootKind(e.target.value as SessionTreeNodeKind)} className={cx(field, "mt-1")}>
              <option value="project">project</option>
              <option value="issue">issue</option>
              <option value="session">session</option>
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
              <option value="session">tag: session</option>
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
              Execution pool (optional, routed via Persona Core pools)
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
