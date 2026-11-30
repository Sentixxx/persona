import { useCallback, useEffect, useMemo, useState } from "react";
import { registeredModules, type ModulePageProps } from "../../core/module-host";
import { navigate } from "../../lib/router";
import type { StatusMarkState } from "../../lib/types";
import { Button, cx, Dialog, IconButton, Loading, StatePill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import {
  createHubSessionTreeAdapter,
  findNodeInTrees,
  flattenTree,
  isTerminalState,
  nodeKey,
  preflightSpawnGate,
  type AssistantSessionAdapter,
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

interface TreeRowProps {
  view: SessionTreeView;
  selectedKey: string;
  onSelect: (key: string) => void;
  collapsed: Record<string, boolean>;
  onToggleCollapse: (key: string) => void;
}

function TreeRow({ view, selectedKey, onSelect, collapsed, onToggleCollapse }: TreeRowProps) {
  const n = view.node;
  const key = nodeKey(n);
  const selected = key === selectedKey;
  const hasKids = (view.children?.length ?? 0) > 0;
  const isCollapsed = Boolean(collapsed[key]);

  return (
    <div>
      <div
        role="button"
        tabIndex={0}
        onClick={() => onSelect(key)}
        onKeyDown={(e) => {
          if (e.key === "Enter" || e.key === " ") {
            e.preventDefault();
            onSelect(key);
          }
        }}
        style={{ paddingLeft: `${8 + n.depth * 18}px` }}
        className={cx(
          "flex cursor-pointer items-center gap-2 rounded-control py-2 pr-2.5 text-sm transition-colors",
          selected ? "bg-field text-ink font-medium" : "text-ink-2 hover:bg-field",
        )}
      >
        <button
          type="button"
          aria-label={isCollapsed ? "Expand children" : "Collapse children"}
          onClick={(e) => {
            e.stopPropagation();
            if (hasKids) onToggleCollapse(key);
          }}
          className={cx("flex size-4 shrink-0 items-center justify-center text-ink-3", !hasKids && "invisible")}
        >
          <Icon name={isCollapsed ? "chevronRight" : "chevron"} size={12} />
        </button>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="rounded bg-surface px-1.5 py-0.5 text-[10px] font-medium uppercase text-ink-3 border border-line">
              {n.kind}
            </span>
            <span className="truncate text-[13px] text-ink">{n.title || n.session_id}</span>
          </div>
          <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11px] text-ink-3">
            <span className="font-mono">d{n.depth}</span>
            <span className="font-mono">
              {n.workspace.mode === "isolated_worktree" ? `wt:${n.workspace.branch || "isolated"}` : "shared_ro"}
            </span>
            {n.workspace.dirty && <span className="text-orange">uncommitted</span>}
            {hasKids && <span>· {view.rollup.total} nodes</span>}
          </div>
        </div>
        <StatePill state={toStatusMark(n.state)} waiting={n.state === "waiting"} dot={n.state === "active" || n.state === "needs_you"} />
      </div>
      {hasKids && !isCollapsed && (
        <div className="mt-0.5 space-y-0.5">
          {view.children!.map((child) => (
            <TreeRow
              key={nodeKey(child.node)}
              view={child}
              selectedKey={selectedKey}
              onSelect={onSelect}
              collapsed={collapsed}
              onToggleCollapse={onToggleCollapse}
            />
          ))}
        </div>
      )}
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
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [selectedKey, setSelectedKey] = useState<string>(() => (path.length >= 2 ? `${path[0]}/${path[1]}` : ""));
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({});

  // Native Persona Dialogs
  const [spawnOpen, setSpawnOpen] = useState(false);
  const [rootOpen, setRootOpen] = useState(false);
  const [rootTitle, setRootTitle] = useState("");
  const [rootPath, setRootPath] = useState("/workspace/persona-core");
  const [spawnTitle, setSpawnTitle] = useState("");
  const [spawnKind, setSpawnKind] = useState<SessionTreeNodeKind>("session");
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

  const refresh = useCallback(
    async (preferKey?: string) => {
      setLoading(true);
      setError(null);
      try {
        const list = await adapter.listTrees();
        setTrees(list);
        const target = preferKey || selectedKey;
        if (target && findNodeInTrees(list, target)) {
          setSelectedKey(target);
        } else if (list.length > 0) {
          setSelectedKey(nodeKey(list[0].node));
        } else {
          setSelectedKey("");
        }
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      } finally {
        setLoading(false);
      }
    },
    [adapter, selectedKey],
  );

  useEffect(() => {
    void refresh();
  }, []);

  const selection = useMemo(() => (selectedKey ? findNodeInTrees(trees, selectedKey) : null), [trees, selectedKey]);
  const selectedNode = selection?.view.node ?? null;
  const selectedRootTree = selection?.tree ?? null;
  const breadcrumb = selection?.path ?? [];

  useEffect(() => {
    if (!selectedNode) return;
    setSpawnMaxDepth(selectedNode.policy.max_depth);
    setSpawnMaxChildren(Math.min(selectedNode.policy.max_active_children, 2));
    const canWrite = selectedNode.policy.allow_write;
    setSpawnAllowWrite(canWrite);
    setSpawnMode(canWrite ? "isolated_worktree" : "shared_ro");
    setSpawnAllowOutbound(false);
    setSpawnAutoCommit(false);
  }, [selectedNode?.machine_id, selectedNode?.session_id]);

  const gatePreflight = useMemo(() => {
    if (!selectedNode || !selectedRootTree) return null;
    return preflightSpawnGate(selectedRootTree, selectedNode, {
      allowWrite: spawnAllowWrite,
      allowOutbound: spawnAllowOutbound,
      workspaceMode: spawnMode,
      autoCommit: spawnAutoCommit,
      maxDepth: spawnMaxDepth,
      maxActiveChildren: spawnMaxChildren,
    });
  }, [selectedNode, selectedRootTree, spawnAllowWrite, spawnAllowOutbound, spawnMode, spawnAutoCommit, spawnMaxDepth, spawnMaxChildren]);

  const openInPersonaAssistant = (node: SessionTreeNode) => {
    if (node.depth === 0 && node.kind === "project") {
      navigate({ name: "persona" });
      return;
    }
    navigate({ name: "session", mid: node.machine_id, sid: node.session_id });
  };

  const handleCreateRoot = async () => {
    const sid = `proj-${Date.now().toString(36).slice(-4)}`;
    try {
      const created = await adapter.registerRoot({
        machine_id: "macbook",
        session_id: sid,
        kind: "project",
        title: rootTitle.trim() || `Project ${sid}`,
        workspace: { mode: "shared_ro", path: rootPath.trim() || "/workspace/persona-core", auto_commit: false },
        policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true, allow_outbound: false },
      });
      setRootOpen(false);
      setRootTitle("");
      toast(`Created root session ${created.title || created.session_id}`);
      await refresh(nodeKey(created));
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleSpawn = async () => {
    if (!selectedNode) return;
    try {
      const created = await adapter.spawnChild({
        parent_machine_id: selectedNode.machine_id,
        parent_session_id: selectedNode.session_id,
        kind: spawnKind,
        title: spawnTitle.trim() || `${spawnAllowWrite ? "Worker" : "Reviewer"} (d${selectedNode.depth + 1})`,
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
      await refresh(nodeKey(created));
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleState = async (state: SessionTreeState, dirty?: boolean, summary?: string) => {
    if (!selectedNode) return;
    try {
      await adapter.updateState({
        machine_id: selectedNode.machine_id,
        session_id: selectedNode.session_id,
        state,
        dirty,
        artifact_summary: summary,
      });
      toast(`Marked ${selectedNode.session_id} as ${state}`);
      await refresh(nodeKey(selectedNode));
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleCancelSubtree = async () => {
    if (!selectedNode) return;
    try {
      const res = await adapter.cancelSubtree({
        machine_id: selectedNode.machine_id,
        session_id: selectedNode.session_id,
        reason: "Canceled from Session Tree",
      });
      setLastCancel(res);
      toast(`Canceled ${res.canceled.length} session(s); preserved ${res.preserved_worktrees?.length ?? 0} worktree(s).`);
      await refresh(nodeKey(selectedNode));
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    }
  };

  const handleSendToAssistant = async () => {
    if (!selectedNode || !promptDraft.trim() || sending) return;
    setSending(true);
    try {
      await adapter.sendPrompt(selectedNode, promptDraft.trim());
      setPromptDraft("");
      toast(`Sent instruction to ${selectedNode.title || selectedNode.session_id}`);
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err));
    } finally {
      setSending(false);
    }
  };

  const treeActive = selectedRootTree ? flattenTree(selectedRootTree).filter((n) => !isTerminalState(n.state)).length : 0;
  const directActive =
    selectedRootTree && selectedNode
      ? flattenTree(selectedRootTree).filter(
          (n) => !isTerminalState(n.state) && n.parent_machine_id === selectedNode.machine_id && n.parent_session_id === selectedNode.session_id,
        ).length
      : 0;

  return (
    <div className="flex h-full flex-col bg-page">
      {/* Native Persona page header */}
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line bg-surface px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label="Sidebar" onClick={onToggleSidebar} className="lg:hidden" />}
        <Icon name="workflow" size={18} className="shrink-0 text-accent" />
        <h1 className="min-w-0 flex-1 truncate text-base font-semibold text-ink">Session Tree</h1>
        <span className="hidden text-xs text-ink-3 md:inline">
          {loadedModules.length} plugin(s) mounted on Persona Core
        </span>
        <Button tone="secondary" size="sm" icon="chat" onClick={() => navigate({ name: "persona" })}>
          Assistant
        </Button>
        <Button tone="primary" size="sm" icon="plus" onClick={() => setRootOpen(true)}>
          New Root
        </Button>
      </header>

      {loading ? (
        <div className="p-6">
          <Loading label="Loading session trees..." />
        </div>
      ) : error ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <Icon name="workflow" size={28} className="text-ink-3" />
          <h2 className="text-base font-semibold text-ink">Could not load Session Tree</h2>
          <p className="max-w-sm text-sm text-ink-3">{error}</p>
          <Button tone="secondary" onClick={() => void refresh()}>
            Retry
          </Button>
        </div>
      ) : (
        <div className="grid min-h-0 flex-1 grid-cols-1 lg:grid-cols-[340px_minmax(0,1fr)]">
          {/* Left pane: arbitrary-depth tree list */}
          <section className="flex min-h-0 flex-col border-b border-line bg-surface lg:border-r lg:border-b-0">
            <div className="flex items-center justify-between border-b border-line px-4 py-2.5 text-xs text-ink-3">
              <span>Hierarchy (Session → Issue → Project)</span>
              <span className="font-mono">{trees.length} tree(s)</span>
            </div>
            <div className="flex-1 overflow-y-auto p-2">
              {trees.length === 0 ? (
                <div className="p-4 text-center text-sm text-ink-3">
                  No session trees yet. Create a root Session to start orchestrating.
                </div>
              ) : (
                <div className="space-y-2">
                  {trees.map((tree) => (
                    <div key={nodeKey(tree.node)} className="rounded-card border border-line bg-page p-1.5">
                      <TreeRow
                        view={tree}
                        selectedKey={selectedKey}
                        onSelect={setSelectedKey}
                        collapsed={collapsed}
                        onToggleCollapse={(k) => setCollapsed((prev) => ({ ...prev, [k]: !prev[k] }))}
                      />
                    </div>
                  ))}
                </div>
              )}
            </div>
          </section>

          {/* Right pane: native detail + Assistant handoff + 5-primitive summary */}
          <section className="flex min-h-0 flex-col overflow-y-auto p-4 sm:p-6">
            {!selectedNode ? (
              <div className="flex flex-1 items-center justify-center text-sm text-ink-3">Select a Session node to inspect.</div>
            ) : (
              <div className="mx-auto flex w-full max-w-3xl flex-col gap-4">
                {/* Breadcrumb & Primary Actions */}
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-1 text-xs text-ink-3">
                      {breadcrumb.map((b, idx) => (
                        <span key={nodeKey(b)} className="flex items-center gap-1">
                          {idx > 0 && <span>/</span>}
                          <button
                            type="button"
                            onClick={() => setSelectedKey(nodeKey(b))}
                            className={cx("hover:text-ink", idx === breadcrumb.length - 1 && "font-medium text-ink")}
                          >
                            {b.title || b.session_id}
                          </button>
                        </span>
                      ))}
                    </div>
                    <div className="mt-1 flex flex-wrap items-center gap-2">
                      <h2 className="text-lg font-semibold text-ink">{selectedNode.title || selectedNode.session_id}</h2>
                      <StatePill state={toStatusMark(selectedNode.state)} waiting={selectedNode.state === "waiting"} />
                    </div>
                    <div className="mt-1 font-mono text-xs text-ink-3">
                      session:{selectedNode.machine_id}/{selectedNode.session_id} · depth {selectedNode.depth}/{selectedNode.policy.max_depth}
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Button tone="primary" size="sm" icon="chat" onClick={() => openInPersonaAssistant(selectedNode)}>
                      Open in Assistant
                    </Button>
                    <Button
                      tone="secondary"
                      size="sm"
                      icon="plus"
                      disabled={isTerminalState(selectedNode.state)}
                      onClick={() => setSpawnOpen(true)}
                    >
                      Spawn Child
                    </Button>
                    {!isTerminalState(selectedNode.state) && (
                      <Button tone="danger" size="sm" onClick={() => void handleCancelSubtree()}>
                        Cancel Subtree
                      </Button>
                    )}
                  </div>
                </div>

                {/* Uncommitted Worktree Review Banner */}
                {selectedNode.state === "in_review" && (
                  <div className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-line bg-surface p-4">
                    <div className="min-w-0">
                      <div className="text-sm font-medium text-ink">Ready for Review (uncommitted worktree)</div>
                      <div className="mt-0.5 truncate font-mono text-xs text-ink-3">
                        {selectedNode.workspace.branch} · {selectedNode.workspace.path} · auto_commit=false
                      </div>
                    </div>
                    <Button
                      tone="primary"
                      size="sm"
                      icon="check"
                      onClick={() => void handleState("completed", false, "Approved in Persona Session Tree.")}
                    >
                      Approve & Complete
                    </Button>
                  </div>
                )}

                {/* Assistant Quick Instruction Box (bridges directly into Persona Assistant / Session) */}
                <div className="rounded-card border border-line bg-surface p-4">
                  <div className="mb-2 flex items-center justify-between text-xs text-ink-3">
                    <span className="font-medium text-ink">Send Instruction via {adapter.label}</span>
                    <span>Assistant adapter slot</span>
                  </div>
                  <form
                    onSubmit={(e) => {
                      e.preventDefault();
                      void handleSendToAssistant();
                    }}
                    className="flex gap-2"
                  >
                    <input
                      value={promptDraft}
                      onChange={(e) => setPromptDraft(e.target.value)}
                      placeholder={`Message ${selectedNode.title || selectedNode.session_id}...`}
                      className={field}
                    />
                    <Button type="submit" tone="primary" busy={sending} disabled={!promptDraft.trim()}>
                      Send
                    </Button>
                  </form>
                </div>

                {/* 5-Primitive Details Grid (Workspace + Policy Gate) */}
                <div className="grid gap-4 md:grid-cols-2">
                  <div className="rounded-card border border-line bg-surface p-4">
                    <div className="flex items-center justify-between text-sm font-medium text-ink">
                      <span>Workspace</span>
                      <span className="font-mono text-xs text-ink-3">{selectedNode.workspace.mode}</span>
                    </div>
                    <dl className="mt-3 space-y-1.5 text-xs">
                      <div className="flex justify-between gap-2">
                        <dt className="text-ink-3">Host</dt>
                        <dd className="font-mono text-ink">{selectedNode.machine_id}</dd>
                      </div>
                      <div className="flex justify-between gap-2">
                        <dt className="text-ink-3">Path</dt>
                        <dd className="truncate font-mono text-ink" title={selectedNode.workspace.path}>
                          {selectedNode.workspace.path || "-"}
                        </dd>
                      </div>
                      {selectedNode.workspace.branch && (
                        <div className="flex justify-between gap-2">
                          <dt className="text-ink-3">Branch</dt>
                          <dd className="font-mono text-ink">{selectedNode.workspace.branch}</dd>
                        </div>
                      )}
                      <div className="flex justify-between gap-2">
                        <dt className="text-ink-3">Auto-commit</dt>
                        <dd className="font-mono text-green">disabled</dd>
                      </div>
                      <div className="flex justify-between gap-2">
                        <dt className="text-ink-3">Working tree</dt>
                        <dd className={selectedNode.workspace.dirty ? "text-orange" : "text-ink-2"}>
                          {selectedNode.workspace.dirty ? "Uncommitted changes" : "Clean"}
                        </dd>
                      </div>
                    </dl>
                  </div>

                  <div className="rounded-card border border-line bg-surface p-4">
                    <div className="flex items-center justify-between text-sm font-medium text-ink">
                      <span>Policy Gate</span>
                      <span className="text-xs text-ink-3">Monotonic ↓</span>
                    </div>
                    <dl className="mt-3 space-y-1.5 text-xs">
                      <div className="flex justify-between gap-2">
                        <dt className="text-ink-3">Depth</dt>
                        <dd className="font-mono text-ink">
                          {selectedNode.depth} / {selectedNode.policy.max_depth}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2">
                        <dt className="text-ink-3">Active children</dt>
                        <dd className="font-mono text-ink">
                          {directActive} / {selectedNode.policy.max_active_children}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2">
                        <dt className="text-ink-3">Active in tree</dt>
                        <dd className="font-mono text-ink">
                          {treeActive} / {selectedNode.policy.max_tree_active}
                        </dd>
                      </div>
                      <div className="flex justify-between gap-2">
                        <dt className="text-ink-3">Capabilities</dt>
                        <dd className="font-mono text-ink">
                          write={String(selectedNode.policy.allow_write)} · outbound={String(Boolean(selectedNode.policy.allow_outbound))}
                        </dd>
                      </div>
                    </dl>
                  </div>
                </div>

                {/* Artifacts & Mounted Plugins */}
                <div className="rounded-card border border-line bg-surface p-4">
                  <div className="text-sm font-medium text-ink">Artifacts & Mounted Core Plugins</div>
                  <div className="mt-2 space-y-1 text-xs text-ink-2">
                    <div>
                      <span className="text-ink-3">Profile artifact: </span>
                      <span className="font-mono">{selectedNode.profile_artifact || "default"}</span>
                    </div>
                    <div>
                      <span className="text-ink-3">Policy artifact: </span>
                      <span className="font-mono">{selectedNode.policy.policy_artifact || "inherited"}</span>
                    </div>
                    {selectedNode.artifact_summary && (
                      <p className="mt-2 rounded-control bg-field p-2.5 text-ink">{selectedNode.artifact_summary}</p>
                    )}
                  </div>
                  <div className="mt-3 flex flex-wrap gap-1.5 border-t border-line pt-3">
                    {loadedModules.map((m) => (
                      <span key={m.id} className="rounded-full bg-field px-2.5 py-0.5 font-mono text-[11px] text-ink-2">
                        module:{m.id}
                      </span>
                    ))}
                  </div>
                </div>

                {lastCancel && (
                  <div className="rounded-card border border-line bg-surface p-4 text-xs">
                    <div className="font-medium text-ink">Preserved Worktrees from Last Subtree Cancel</div>
                    <div className="mt-1 text-ink-3">Canceled: {lastCancel.canceled.join(", ") || "none"}</div>
                    {(lastCancel.preserved_worktrees?.length ?? 0) > 0 && (
                      <ul className="mt-2 space-y-1 font-mono text-ink-2">
                        {lastCancel.preserved_worktrees!.map((wt, i) => (
                          <li key={i}>
                            {wt.branch || "(detached)"} → {wt.path}
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                )}
              </div>
            )}
          </section>
        </div>
      )}

      {/* Native Persona Dialog: Register Root */}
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
            Workspace path
            <input value={rootPath} onChange={(e) => setRootPath(e.target.value)} className={cx(field, "mt-1 font-mono")} />
          </label>
        </div>
      </Dialog>

      {/* Native Persona Dialog: Spawn Child with Live Gate Preflight */}
      <Dialog
        open={spawnOpen}
        onClose={() => setSpawnOpen(false)}
        title={selectedNode ? `Spawn Child under ${selectedNode.session_id}` : "Spawn Child"}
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
              <option value="session">kind: session</option>
              <option value="issue">kind: issue</option>
              <option value="project">kind: project</option>
            </select>
            <select value={spawnMode} onChange={(e) => setSpawnMode(e.target.value as WorkspaceMode)} className={field}>
              <option value="isolated_worktree">isolated_worktree</option>
              <option value="shared_ro">shared_ro</option>
            </select>
          </div>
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
