import { useCallback, useEffect, useMemo, useState } from "react";
import "./session-tree.css";
import {
  createDemoAssistantBridge,
  createHubAssistantBridge,
  DEFAULT_ASSEMBLED_PLUGINS,
  findNodeInTrees,
  flattenTree,
  isTerminalState,
  nodeKey,
  preflightSpawnGate,
  type AssembledPlugin,
  type AssistantMessage,
  type AssistantPluginBridge,
  type SessionTreeCancelResult,
  type SessionTreeNode,
  type SessionTreeNodeKind,
  type SessionTreeState,
  type SessionTreeView,
  type WorkspaceMode,
} from "./contracts";

export interface SessionTreeWorkspaceProps {
  /** Initial bridge mode: "demo" for standalone preview, "hub" when mounted inside Persona Core Web. */
  defaultMode?: "hub" | "demo";
  /** Optional custom Assistant plugin bridge injected by an external assistant plugin. */
  customBridge?: AssistantPluginBridge;
  /** Optional sidebar toggle handed down by Persona Core's shell (ModulePageProps). */
  onToggleSidebar?: () => void;
}

const STATE_LABEL: Record<SessionTreeState, string> = {
  active: "Active",
  waiting: "Waiting",
  in_review: "In Review",
  needs_you: "Needs You",
  completed: "Completed",
  failed: "Failed",
  canceled: "Canceled",
};

function initialMessagesFor(node: SessionTreeNode): AssistantMessage[] {
  const msgs: AssistantMessage[] = [
    {
      id: `init_${node.session_id}`,
      role: "assistant",
      text:
        node.depth === 0
          ? `I am the Root Assistant for "${node.title || node.session_id}". Describe an objective and I will organize child Issue / Worker sessions under this tree while enforcing depth, concurrency, and isolated worktree guardrails.`
          : `You are talking to the Assistant bound to "${node.title || node.session_id}" (depth ${node.depth}/${node.policy.max_depth}, ${node.kind}). Ask for status, request a read-only review, or delegate a bounded child session.`,
      timestamp: node.updated_at || new Date().toISOString(),
      foldedTool: {
        summary: `${node.workspace.mode} · ${node.workspace.branch ? `branch ${node.workspace.branch}` : node.workspace.path || "workspace"} · auto_commit=false`,
        details: [
          `Entity: session:${node.machine_id}/${node.session_id}`,
          `Profile Artifact: ${node.profile_artifact || "default"}`,
          `Policy Artifact: ${node.policy.policy_artifact || "inherited"}`,
          `Budgets: depth ${node.depth}/${node.policy.max_depth}, children <= ${node.policy.max_active_children}, tree <= ${node.policy.max_tree_active}`,
        ],
        status: node.state === "in_review" ? "review" : node.state === "needs_you" ? "blocked" : "done",
      },
    },
  ];
  if (node.artifact_summary) {
    msgs.push({
      id: `art_${node.session_id}`,
      role: "system",
      text: node.artifact_summary,
      timestamp: node.updated_at || new Date().toISOString(),
      suggestedAction:
        node.state === "in_review"
          ? { label: "Approve & Mark Completed", kind: "mark_completed" }
          : node.policy.allow_write
            ? { label: "Spawn Isolated Worktree Worker", kind: "spawn_worker" }
            : undefined,
    });
  }
  return msgs;
}

function FoldedSummary({ tool }: { tool: NonNullable<AssistantMessage["foldedTool"]> }) {
  const [open, setOpen] = useState(false);
  return (
    <div className="st-folded">
      <button type="button" onClick={() => setOpen((v) => !v)} className="st-folded-btn">
        <span style={{ fontWeight: 700, textTransform: "uppercase" }}>{tool.status}</span>
        <span style={{ flex: 1, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>{tool.summary}</span>
        <span>{open ? "Hide" : "Details"}</span>
      </button>
      {open && (
        <ul style={{ margin: "6px 0 0", padding: "6px 0 0 14px", borderTop: "1px solid var(--st-border)", fontFamily: "ui-monospace, monospace" }}>
          {tool.details.map((d, idx) => (
            <li key={idx}>{d}</li>
          ))}
        </ul>
      )}
    </div>
  );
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
        style={{ paddingLeft: `${6 + n.depth * 16}px` }}
        className={`st-tree-row${selected ? " st-selected" : ""}`}
      >
        <button
          type="button"
          aria-label={isCollapsed ? "Expand children" : "Collapse children"}
          onClick={(e) => {
            e.stopPropagation();
            if (hasKids) onToggleCollapse(key);
          }}
          style={{
            width: 16,
            height: 16,
            border: "none",
            background: "transparent",
            color: "var(--st-muted)",
            cursor: hasKids ? "pointer" : "default",
            visibility: hasKids ? "visible" : "hidden",
            flexShrink: 0,
            padding: 0,
          }}
        >
          {isCollapsed ? "▸" : "▾"}
        </button>
        <span className={`st-dot st-dot-${n.state}`} title={STATE_LABEL[n.state]} />
        <div style={{ minWidth: 0, flex: 1 }}>
          <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
            <span className={`st-pill st-pill-${n.kind}`}>{n.kind}</span>
            <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", fontSize: 12, fontWeight: 500 }}>
              {n.title || n.session_id}
            </span>
          </div>
          <div style={{ display: "flex", flexWrap: "wrap", gap: 4, marginTop: 4, fontSize: 10, color: "var(--st-muted)" }}>
            <span className="st-mono-chip">d{n.depth}</span>
            {n.workspace.mode === "isolated_worktree" ? (
              <span className="st-pill st-pill-wt">wt:{n.workspace.branch || "isolated"}</span>
            ) : (
              <span className="st-mono-chip">shared_ro</span>
            )}
            {n.workspace.dirty && <span className="st-pill st-pill-dirty">uncommitted</span>}
            {(view.rollup.in_review ?? 0) > 0 && hasKids && <span className="st-pill st-pill-in_review">{view.rollup.in_review} review</span>}
            {(view.rollup.needs_you ?? 0) > 0 && hasKids && <span className="st-pill st-pill-needs_you">{view.rollup.needs_you} needs you</span>}
          </div>
        </div>
      </div>
      {hasKids && !isCollapsed && (
        <div>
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

export function SessionTreeWorkspace({ defaultMode = "hub", customBridge, onToggleSidebar }: SessionTreeWorkspaceProps) {
  const [bridgeMode, setBridgeMode] = useState<"hub" | "demo">(customBridge?.mode ?? defaultMode);
  const demoBridge = useMemo(() => createDemoAssistantBridge(), []);
  const hubBridge = useMemo(() => createHubAssistantBridge(), []);
  const bridge: AssistantPluginBridge = customBridge ?? (bridgeMode === "hub" ? hubBridge : demoBridge);

  const [trees, setTrees] = useState<SessionTreeView[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [selectedKey, setSelectedKey] = useState<string>("");
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({});
  const [plugins, setPlugins] = useState<AssembledPlugin[]>(() => [...DEFAULT_ASSEMBLED_PLUGINS]);
  const [showPluginDrawer, setShowPluginDrawer] = useState(false);

  const [threads, setThreads] = useState<Record<string, AssistantMessage[]>>({});
  const [draft, setDraft] = useState("");
  const [sending, setSending] = useState(false);

  const [showSpawn, setShowSpawn] = useState(false);
  const [spawnTitle, setSpawnTitle] = useState("");
  const [spawnKind, setSpawnKind] = useState<SessionTreeNodeKind>("session");
  const [spawnAllowWrite, setSpawnAllowWrite] = useState(true);
  const [spawnAllowOutbound, setSpawnAllowOutbound] = useState(false);
  const [spawnMode, setSpawnMode] = useState<WorkspaceMode>("isolated_worktree");
  const [spawnBranch, setSpawnBranch] = useState("");
  const [spawnAutoCommit, setSpawnAutoCommit] = useState(false);
  const [spawnMaxDepth, setSpawnMaxDepth] = useState(3);
  const [spawnMaxChildren, setSpawnMaxChildren] = useState(2);
  const [spawnPrompt, setSpawnPrompt] = useState("");
  const [actionBanner, setActionBanner] = useState<{ tone: "ok" | "err" | "warn"; text: string } | null>(null);
  const [lastCancel, setLastCancel] = useState<SessionTreeCancelResult | null>(null);

  const pluginOn = useCallback((id: string) => plugins.some((p) => p.id === id && p.enabled), [plugins]);
  const enabledPluginCount = plugins.filter((p) => p.enabled).length;

  const refresh = useCallback(
    async (preferKey?: string) => {
      setLoading(true);
      setLoadError(null);
      try {
        const list = await bridge.listTrees();
        setTrees(list);
        const candidate = preferKey || selectedKey;
        if (candidate && findNodeInTrees(list, candidate)) {
          setSelectedKey(candidate);
        } else if (list.length > 0) {
          setSelectedKey(nodeKey(list[0].node));
        } else {
          setSelectedKey("");
        }
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        if (bridgeMode === "hub" && !customBridge) {
          setLoadError(`Live Hub unreachable (${msg}). Switch to Interactive Demo or start persona-hub.`);
        } else {
          setLoadError(msg);
        }
      } finally {
        setLoading(false);
      }
    },
    [bridge, bridgeMode, customBridge, selectedKey],
  );

  useEffect(() => {
    void refresh();
  }, [bridgeMode]);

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

  const activeMessages = useMemo(() => {
    if (!selectedNode) return [];
    const key = nodeKey(selectedNode);
    return threads[key] ?? initialMessagesFor(selectedNode);
  }, [selectedNode, threads]);

  const appendMessages = (key: string, node: SessionTreeNode, incoming: AssistantMessage[]) => {
    setThreads((prev) => ({
      ...prev,
      [key]: [...(prev[key] ?? initialMessagesFor(node)), ...incoming],
    }));
  };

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

  const handleSend = async (overrideText?: string) => {
    if (!selectedNode) return;
    const text = (overrideText ?? draft).trim();
    if (!text || sending) return;
    setSending(true);
    setActionBanner(null);
    const key = nodeKey(selectedNode);
    appendMessages(key, selectedNode, [{ id: `u_${Date.now()}`, role: "user", text, timestamp: new Date().toISOString() }]);
    if (!overrideText) setDraft("");
    try {
      const reply = await bridge.sendAssistantMessage(selectedNode, text);
      appendMessages(key, selectedNode, [reply]);
    } catch (err) {
      setActionBanner({ tone: "err", text: err instanceof Error ? err.message : String(err) });
    } finally {
      setSending(false);
    }
  };

  const handleQuickSpawn = async (preset: "worker" | "reviewer" | "issue") => {
    if (!selectedNode) return;
    setActionBanner(null);
    const ts = Date.now().toString(36).slice(-4);
    const isWrite = preset === "worker" || (preset === "issue" && selectedNode.policy.allow_write);
    try {
      const created = await bridge.spawnChild({
        parent_machine_id: selectedNode.machine_id,
        parent_session_id: selectedNode.session_id,
        kind: preset === "issue" ? "issue" : "session",
        title:
          preset === "worker"
            ? `Worker · Code Task (${ts})`
            : preset === "reviewer"
              ? `Reviewer · Read-Only Audit (${ts})`
              : `Issue · Scoped Deliverable (${ts})`,
        create_worktree: isWrite,
        workspace: {
          mode: isWrite ? "isolated_worktree" : "shared_ro",
          branch: isWrite ? `${preset}/${ts}` : undefined,
          path: isWrite ? undefined : selectedNode.workspace.path,
          auto_commit: false,
        },
        policy: {
          max_depth: selectedNode.policy.max_depth,
          max_active_children: Math.min(selectedNode.policy.max_active_children, 2),
          allow_write: isWrite,
          allow_outbound: false,
        },
      });
      setActionBanner({
        tone: "ok",
        text: `Spawned ${created.kind} "${created.title}" at depth ${created.depth} (${created.workspace.mode}${created.workspace.branch ? ` · ${created.workspace.branch}` : ""}).`,
      });
      await refresh(nodeKey(created));
    } catch (err) {
      setActionBanner({ tone: "err", text: err instanceof Error ? err.message : String(err) });
    }
  };

  const handleCustomSpawn = async () => {
    if (!selectedNode) return;
    setActionBanner(null);
    try {
      const created = await bridge.spawnChild({
        parent_machine_id: selectedNode.machine_id,
        parent_session_id: selectedNode.session_id,
        kind: spawnKind,
        title: spawnTitle.trim() || `${spawnAllowWrite ? "Worker" : "Reviewer"} · d${selectedNode.depth + 1}`,
        prompt: spawnPrompt.trim() || undefined,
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
      setShowSpawn(false);
      setSpawnTitle("");
      setSpawnBranch("");
      setSpawnPrompt("");
      setActionBanner({ tone: "ok", text: `Spawned "${created.title}" (depth ${created.depth}, ${created.workspace.mode}, auto_commit=false).` });
      await refresh(nodeKey(created));
    } catch (err) {
      setActionBanner({ tone: "err", text: err instanceof Error ? err.message : String(err) });
    }
  };

  const handleStateChange = async (state: SessionTreeState, dirty?: boolean, summary?: string) => {
    if (!selectedNode) return;
    setActionBanner(null);
    try {
      await bridge.updateState({
        machine_id: selectedNode.machine_id,
        session_id: selectedNode.session_id,
        state,
        dirty,
        artifact_summary: summary,
      });
      setActionBanner({ tone: "ok", text: `Updated "${selectedNode.title || selectedNode.session_id}" to ${state}.` });
      await refresh(nodeKey(selectedNode));
    } catch (err) {
      setActionBanner({ tone: "err", text: err instanceof Error ? err.message : String(err) });
    }
  };

  const handleCancelSubtree = async () => {
    if (!selectedNode) return;
    setActionBanner(null);
    try {
      const res = await bridge.cancelSubtree({
        machine_id: selectedNode.machine_id,
        session_id: selectedNode.session_id,
        reason: "Canceled from Assistant Workspace",
      });
      setLastCancel(res);
      setActionBanner({
        tone: "warn",
        text: `Canceled ${res.canceled.length} session(s); preserved ${res.preserved_worktrees?.length ?? 0} isolated worktree(s) with uncommitted changes intact.`,
      });
      await refresh(nodeKey(selectedNode));
    } catch (err) {
      setActionBanner({ tone: "err", text: err instanceof Error ? err.message : String(err) });
    }
  };

  const handleNewRoot = async () => {
    const id = `proj-${Date.now().toString(36).slice(-4)}`;
    try {
      const created = await bridge.registerRoot({
        machine_id: "devbox",
        session_id: id,
        kind: "project",
        title: `Project · ${id}`,
        workspace: { mode: "shared_ro", path: "/workspace/persona-core", auto_commit: false },
        policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true, allow_outbound: false },
      });
      setActionBanner({ tone: "ok", text: `Created root project session "${created.title}".` });
      await refresh(nodeKey(created));
    } catch (err) {
      setActionBanner({ tone: "err", text: err instanceof Error ? err.message : String(err) });
    }
  };

  const togglePlugin = (id: string) => {
    setPlugins((prev) => prev.map((p) => (p.id === id && !p.builtIn ? { ...p, enabled: !p.enabled } : p)));
  };

  const treeActiveCount = selectedRootTree ? flattenTree(selectedRootTree).filter((n) => !isTerminalState(n.state)).length : 0;
  const directActiveCount =
    selectedRootTree && selectedNode
      ? flattenTree(selectedRootTree).filter(
          (n) => !isTerminalState(n.state) && n.parent_machine_id === selectedNode.machine_id && n.parent_session_id === selectedNode.session_id,
        ).length
      : 0;

  return (
    <div className="st-root">
      <header className="st-header">
        {onToggleSidebar && (
          <button type="button" onClick={onToggleSidebar} className="st-btn">
            Menu
          </button>
        )}
        <div className="st-brand">
          <div className="st-logo">P</div>
          <div>
            <div className="st-title-row">
              <h1 className="st-title">Persona Core · Assistant Workspace</h1>
              <span className="st-pill st-pill-issue">Plugin-Assembled</span>
            </div>
            <div className="st-primitives">
              <span>5 Primitives:</span>
              {["Session", "Model", "Workspace", "Connection", "Artifact"].map((prim) => (
                <span key={prim} className="st-mono-chip">
                  {prim}
                </span>
              ))}
            </div>
          </div>
        </div>

        <div className="st-header-actions">
          <button
            type="button"
            onClick={() => setShowPluginDrawer((v) => !v)}
            className={`st-btn${showPluginDrawer ? " st-btn-active" : ""}`}
          >
            <span className="st-dot st-dot-active" style={{ marginTop: 0 }} />
            <span>
              Plugins ({enabledPluginCount}/{plugins.length})
            </span>
          </button>

          {!customBridge && (
            <div className="st-segmented">
              <button type="button" onClick={() => setBridgeMode("demo")} className={bridgeMode === "demo" ? "st-seg-on" : ""}>
                Interactive Demo
              </button>
              <button type="button" onClick={() => setBridgeMode("hub")} className={bridgeMode === "hub" ? "st-seg-on" : ""}>
                Live Hub API
              </button>
            </div>
          )}
        </div>
      </header>

      {showPluginDrawer && (
        <section className="st-plugin-drawer">
          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", fontSize: 12, fontWeight: 600 }}>
            <span>Assembled Plugins on Persona Core Host (toggle optional plugins live — Core stays untouched)</span>
            <button type="button" onClick={() => setShowPluginDrawer(false)} className="st-btn">
              Close
            </button>
          </div>
          <div className="st-plugin-grid">
            {plugins.map((p) => (
              <div key={p.id} className={`st-plugin-card${p.enabled ? "" : " st-plugin-off"}`}>
                <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                  <span style={{ fontWeight: 600, fontSize: 12 }}>{p.name}</span>
                  <button
                    type="button"
                    disabled={p.builtIn}
                    onClick={() => togglePlugin(p.id)}
                    className={`st-pill ${p.enabled ? "st-pill-active" : "st-pill-canceled"}`}
                    style={{ cursor: p.builtIn ? "default" : "pointer" }}
                  >
                    {p.builtIn ? "Host" : p.enabled ? "ON" : "OFF"}
                  </button>
                </div>
                <p style={{ margin: "6px 0", fontSize: 11, color: "var(--st-muted)" }}>{p.description}</p>
                <div style={{ display: "flex", flexWrap: "wrap", gap: 4 }}>
                  <span className="st-pill st-pill-issue">{p.primitive}</span>
                  {p.slots.map((slot) => (
                    <span key={slot} className="st-mono-chip">
                      {slot}
                    </span>
                  ))}
                </div>
              </div>
            ))}
          </div>
        </section>
      )}

      {(actionBanner || loadError) && (
        <div
          className={`st-banner ${
            loadError || actionBanner?.tone === "err"
              ? "st-banner-err"
              : actionBanner?.tone === "warn"
                ? "st-banner-warn"
                : "st-banner-ok"
          }`}
        >
          <span>{loadError || actionBanner?.text}</span>
          <div style={{ display: "flex", gap: 8 }}>
            {loadError && bridgeMode === "hub" && !customBridge && (
              <button type="button" onClick={() => setBridgeMode("demo")} className="st-btn st-btn-primary">
                Switch to Demo
              </button>
            )}
            <button
              type="button"
              onClick={() => {
                setActionBanner(null);
                setLoadError(null);
              }}
              className="st-btn"
            >
              Dismiss
            </button>
          </div>
        </div>
      )}

      <div className="st-body">
        <aside className="st-rail">
          <div className="st-rail-head">
            <div>
              <div style={{ fontSize: 12, fontWeight: 600 }}>Session Tree</div>
              <div style={{ fontSize: 10, color: "var(--st-muted)" }}>Homogeneous Sessions → Issue → Project</div>
            </div>
            <button type="button" onClick={() => void handleNewRoot()} className="st-btn">
              + Root
            </button>
          </div>

          <div className="st-rail-scroll">
            {loading ? (
              <div style={{ padding: 12, fontSize: 12, color: "var(--st-muted)" }}>Loading session trees...</div>
            ) : !pluginOn("session-tree") ? (
              <div className="st-card" style={{ borderStyle: "dashed", color: "var(--st-muted)" }}>
                The <code>session-tree</code> plugin is turned OFF. Re-enable it in the Plugins bar above to mount the hierarchical navigator.
              </div>
            ) : trees.length === 0 ? (
              <div className="st-card" style={{ borderStyle: "dashed", color: "var(--st-muted)" }}>
                No session trees yet. Click <strong>+ Root</strong> to start a Project / Assistant root session.
              </div>
            ) : (
              trees.map((tree) => (
                <div key={nodeKey(tree.node)} className="st-tree-box">
                  <TreeRow
                    view={tree}
                    selectedKey={selectedKey}
                    onSelect={setSelectedKey}
                    collapsed={collapsed}
                    onToggleCollapse={(k) => setCollapsed((prev) => ({ ...prev, [k]: !prev[k] }))}
                  />
                </div>
              ))
            )}
          </div>

          {selectedRootTree && (
            <div style={{ padding: "8px 12px", borderTop: "1px solid var(--st-border)", background: "var(--st-surface-alt)", fontSize: 11, color: "var(--st-muted)" }}>
              <div style={{ display: "flex", justifyContent: "space-between" }}>
                <span>Tree Rollup</span>
                <span style={{ fontFamily: "ui-monospace, monospace" }}>
                  {selectedRootTree.rollup.total} nodes · max d{selectedRootTree.rollup.max_depth ?? 0}
                </span>
              </div>
              <div style={{ marginTop: 4, display: "flex", flexWrap: "wrap", gap: 8, fontSize: 10 }}>
                <span>Active: {selectedRootTree.rollup.active ?? 0}</span>
                <span>Review: {selectedRootTree.rollup.in_review ?? 0}</span>
                <span>
                  Worktrees: {selectedRootTree.rollup.isolated_worktrees ?? 0} ({selectedRootTree.rollup.dirty_worktrees ?? 0} dirty)
                </span>
              </div>
            </div>
          )}
        </aside>

        <main className="st-stage">
          {!selectedNode ? (
            <div style={{ flex: 1, display: "flex", alignItems: "center", justifyContent: "center", color: "var(--st-muted)" }}>
              Select a Session node to open its Assistant thread.
            </div>
          ) : (
            <>
              <div className="st-stage-head">
                <div className="st-breadcrumb">
                  {breadcrumb.map((b, idx) => (
                    <span key={nodeKey(b)} style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
                      {idx > 0 && <span>/</span>}
                      <button
                        type="button"
                        onClick={() => setSelectedKey(nodeKey(b))}
                        style={idx === breadcrumb.length - 1 ? { fontWeight: 600, color: "var(--st-ink)" } : undefined}
                      >
                        {b.title || b.session_id}
                      </button>
                    </span>
                  ))}
                </div>
                <div style={{ marginTop: 6, display: "flex", flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                  <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                    <span className={`st-pill st-pill-${selectedNode.state}`}>{STATE_LABEL[selectedNode.state]}</span>
                    <span style={{ fontFamily: "ui-monospace, monospace", fontSize: 11, color: "var(--st-muted)" }}>
                      {selectedNode.machine_id}/{selectedNode.session_id}
                    </span>
                  </div>
                  <div style={{ display: "flex", alignItems: "center", gap: 6, fontSize: 11, color: "var(--st-muted)" }}>
                    <span className="st-dot st-dot-waiting" style={{ marginTop: 0 }} />
                    <span>Assistant Slot:</span>
                    <strong style={{ color: "var(--st-ink)" }}>{bridge.label}</strong>
                  </div>
                </div>
              </div>

              {selectedNode.state === "in_review" && (
                <div className="st-review-bar">
                  <div>
                    <div style={{ fontWeight: 600 }}>Ready for Parent / Human Review (uncommitted worktree)</div>
                    <div style={{ fontFamily: "ui-monospace, monospace", fontSize: 11, marginTop: 2 }}>
                      {selectedNode.workspace.branch} · {selectedNode.workspace.path} · auto_commit=false
                    </div>
                  </div>
                  <div style={{ display: "flex", gap: 6 }}>
                    <button
                      type="button"
                      onClick={() => void handleStateChange("completed", false, "Approved by reviewer; ready for explicit commit.")}
                      className="st-btn st-btn-emerald"
                    >
                      Approve & Complete
                    </button>
                    <button type="button" onClick={() => void handleQuickSpawn("reviewer")} className="st-btn">
                      + Read-Only Reviewer
                    </button>
                  </div>
                </div>
              )}

              <div className="st-messages">
                {activeMessages.map((msg) => (
                  <div key={msg.id} className={`st-msg-row st-msg-${msg.role}`}>
                    <div className="st-msg-bubble">
                      <div style={{ whiteSpace: "pre-wrap" }}>{msg.text}</div>
                      {msg.foldedTool && <FoldedSummary tool={msg.foldedTool} />}
                      {msg.suggestedAction && (
                        <div style={{ marginTop: 10 }}>
                          <button
                            type="button"
                            onClick={() => {
                              if (msg.suggestedAction?.kind === "spawn_worker") void handleQuickSpawn("worker");
                              else if (msg.suggestedAction?.kind === "spawn_reviewer") void handleQuickSpawn("reviewer");
                              else if (msg.suggestedAction?.kind === "mark_completed") void handleStateChange("completed", false);
                            }}
                            className="st-btn st-btn-active"
                          >
                            {msg.suggestedAction.label}
                          </button>
                        </div>
                      )}
                    </div>
                  </div>
                ))}

                {lastCancel && (
                  <div className="st-card" style={{ borderColor: "rgba(217, 119, 6, 0.35)", background: "var(--st-amber-soft)" }}>
                    <div style={{ fontWeight: 600, fontSize: 12 }}>Subtree Cancel Report · Preserved Isolated Worktrees</div>
                    <div style={{ marginTop: 4, fontSize: 11 }}>Canceled: {lastCancel.canceled.join(", ") || "(none)"}</div>
                    {(lastCancel.preserved_worktrees?.length ?? 0) > 0 && (
                      <ul style={{ margin: "6px 0 0", paddingLeft: 16, fontFamily: "ui-monospace, monospace", fontSize: 11 }}>
                        {lastCancel.preserved_worktrees!.map((wt, i) => (
                          <li key={i}>
                            {wt.branch || "(detached)"} → {wt.path} {wt.dirty ? "[uncommitted preserved]" : ""}
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                )}
              </div>

              <div className="st-composer">
                <div className="st-chips">
                  <button
                    type="button"
                    disabled={isTerminalState(selectedNode.state)}
                    onClick={() => void handleQuickSpawn("worker")}
                    className="st-chip"
                  >
                    + Code Worker (Worktree)
                  </button>
                  <button
                    type="button"
                    disabled={isTerminalState(selectedNode.state)}
                    onClick={() => void handleQuickSpawn("reviewer")}
                    className="st-chip"
                  >
                    + Read-Only Reviewer
                  </button>
                  <button
                    type="button"
                    disabled={isTerminalState(selectedNode.state)}
                    onClick={() => void handleQuickSpawn("issue")}
                    className="st-chip"
                  >
                    + Child Issue
                  </button>
                  <button type="button" onClick={() => setShowSpawn((v) => !v)} className="st-chip">
                    {showSpawn ? "Hide Spawn Gate Form" : "Custom Spawn & Gate Test"}
                  </button>
                  {!isTerminalState(selectedNode.state) && (
                    <button
                      type="button"
                      onClick={() => void handleCancelSubtree()}
                      className="st-btn st-btn-danger"
                      style={{ marginLeft: "auto", padding: "3px 10px", fontSize: 11 }}
                    >
                      Cancel Subtree
                    </button>
                  )}
                </div>

                <form
                  onSubmit={(e) => {
                    e.preventDefault();
                    void handleSend();
                  }}
                  style={{ display: "flex", alignItems: "flex-end", gap: 8 }}
                >
                  <textarea
                    rows={2}
                    value={draft}
                    onChange={(e) => setDraft(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter" && !e.shiftKey) {
                        e.preventDefault();
                        void handleSend();
                      }
                    }}
                    placeholder={`Ask Assistant in "${selectedNode.title || selectedNode.session_id}" (try: "implement Postgres tests with a worker" or "review diff")...`}
                    className="st-textarea"
                  />
                  <button type="submit" disabled={sending || !draft.trim()} className="st-btn st-btn-primary" style={{ padding: "10px 16px" }}>
                    {sending ? "Sending..." : "Send"}
                  </button>
                </form>
              </div>
            </>
          )}
        </main>

        <aside className="st-inspector">
          {!selectedNode ? (
            <div style={{ color: "var(--st-muted)", fontSize: 12 }}>No active Session selected.</div>
          ) : (
            <>
              {showSpawn && (
                <div className="st-card st-card-accent">
                  <div className="st-card-head">
                    <span>Spawn Child Session (Kernel Gate Preflight)</span>
                  </div>
                  <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                    <input
                      value={spawnTitle}
                      onChange={(e) => setSpawnTitle(e.target.value)}
                      placeholder="Title (e.g. Worker · Add MCP Tool)"
                      className="st-input"
                    />
                    <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 6 }}>
                      <select value={spawnKind} onChange={(e) => setSpawnKind(e.target.value as SessionTreeNodeKind)} className="st-input">
                        <option value="session">kind: session</option>
                        <option value="issue">kind: issue</option>
                        <option value="project">kind: project</option>
                      </select>
                      <select value={spawnMode} onChange={(e) => setSpawnMode(e.target.value as WorkspaceMode)} className="st-input">
                        <option value="isolated_worktree">isolated_worktree</option>
                        <option value="shared_ro">shared_ro</option>
                      </select>
                    </div>
                    <input
                      value={spawnBranch}
                      onChange={(e) => setSpawnBranch(e.target.value)}
                      placeholder="Branch (optional, e.g. worker/mcp-spawn)"
                      className="st-input"
                      style={{ fontFamily: "ui-monospace, monospace" }}
                    />
                    <div style={{ display: "flex", flexWrap: "wrap", gap: 10, fontSize: 11 }}>
                      <label style={{ display: "flex", alignItems: "center", gap: 4 }}>
                        <input
                          type="checkbox"
                          checked={spawnAllowWrite}
                          onChange={(e) => {
                            setSpawnAllowWrite(e.target.checked);
                            setSpawnMode(e.target.checked ? "isolated_worktree" : "shared_ro");
                          }}
                        />
                        <span>allow_write</span>
                      </label>
                      <label style={{ display: "flex", alignItems: "center", gap: 4 }}>
                        <input type="checkbox" checked={spawnAllowOutbound} onChange={(e) => setSpawnAllowOutbound(e.target.checked)} />
                        <span>allow_outbound</span>
                      </label>
                      <label style={{ display: "flex", alignItems: "center", gap: 4, color: "var(--st-rose)" }}>
                        <input type="checkbox" checked={spawnAutoCommit} onChange={(e) => setSpawnAutoCommit(e.target.checked)} />
                        <span>auto_commit (test block)</span>
                      </label>
                    </div>
                    <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 6, fontSize: 11, color: "var(--st-muted)" }}>
                      <label>
                        max_depth
                        <input
                          type="number"
                          min={0}
                          max={16}
                          value={spawnMaxDepth}
                          onChange={(e) => setSpawnMaxDepth(Number(e.target.value))}
                          className="st-input"
                          style={{ marginTop: 2, fontFamily: "ui-monospace, monospace" }}
                        />
                      </label>
                      <label>
                        max_children
                        <input
                          type="number"
                          min={0}
                          max={32}
                          value={spawnMaxChildren}
                          onChange={(e) => setSpawnMaxChildren(Number(e.target.value))}
                          className="st-input"
                          style={{ marginTop: 2, fontFamily: "ui-monospace, monospace" }}
                        />
                      </label>
                    </div>
                    {gatePreflight && <div className="st-gate-err">{gatePreflight}</div>}
                    <button type="button" onClick={() => void handleCustomSpawn()} className="st-btn st-btn-indigo" style={{ justifyContent: "center" }}>
                      Spawn Under {selectedNode.session_id}
                    </button>
                  </div>
                </div>
              )}

              {pluginOn("workspace-worktree") && (
                <div className="st-card">
                  <div className="st-card-head">
                    <span>Workspace</span>
                    <span className="st-pill st-pill-wt">{selectedNode.workspace.mode}</span>
                  </div>
                  <dl style={{ margin: 0 }}>
                    <div className="st-kv">
                      <dt>Host</dt>
                      <dd>
                        {selectedNode.machine_id} ({selectedNode.workspace.engine_kind || "node"})
                      </dd>
                    </div>
                    <div className="st-kv">
                      <dt>Path</dt>
                      <dd title={selectedNode.workspace.path}>{selectedNode.workspace.path || "-"}</dd>
                    </div>
                    {selectedNode.workspace.branch && (
                      <div className="st-kv">
                        <dt>Branch</dt>
                        <dd style={{ color: "var(--st-indigo)" }}>{selectedNode.workspace.branch}</dd>
                      </div>
                    )}
                    <div className="st-kv">
                      <dt>Auto-Commit</dt>
                      <dd style={{ color: "var(--st-emerald)", fontWeight: 600 }}>LOCKED OFF</dd>
                    </div>
                    <div className="st-kv">
                      <dt>Working Tree</dt>
                      <dd style={{ color: selectedNode.workspace.dirty ? "var(--st-amber)" : "var(--st-muted)" }}>
                        {selectedNode.workspace.dirty ? "Uncommitted (review)" : "Clean"}
                      </dd>
                    </div>
                  </dl>
                  {selectedNode.workspace.mode === "isolated_worktree" && selectedNode.state === "active" && (
                    <button
                      type="button"
                      onClick={() =>
                        void handleStateChange(
                          "in_review",
                          true,
                          `Worktree ${selectedNode.workspace.branch || selectedNode.session_id} has uncommitted edits ready for review.`,
                        )
                      }
                      className="st-btn"
                      style={{ width: "100%", justifyContent: "center", marginTop: 10, borderColor: "rgba(217, 119, 6, 0.35)", color: "var(--st-amber)" }}
                    >
                      Simulate Worker Ready → In Review
                    </button>
                  )}
                </div>
              )}

              {pluginOn("policy-gate") && (
                <div className="st-card">
                  <div className="st-card-head">
                    <span>Policy Gate</span>
                    <span style={{ fontSize: 10, color: "var(--st-muted)" }}>Monotonic ↓</span>
                  </div>
                  <div className="st-stat-grid">
                    <div className="st-stat">
                      <div style={{ fontSize: 10, color: "var(--st-muted)" }}>Depth</div>
                      <div style={{ fontWeight: 600 }}>
                        {selectedNode.depth}/{selectedNode.policy.max_depth}
                      </div>
                    </div>
                    <div className="st-stat">
                      <div style={{ fontSize: 10, color: "var(--st-muted)" }}>Children</div>
                      <div style={{ fontWeight: 600 }}>
                        {directActiveCount}/{selectedNode.policy.max_active_children}
                      </div>
                    </div>
                    <div className="st-stat">
                      <div style={{ fontSize: 10, color: "var(--st-muted)" }}>Tree</div>
                      <div style={{ fontWeight: 600 }}>
                        {treeActiveCount}/{selectedNode.policy.max_tree_active}
                      </div>
                    </div>
                  </div>
                  <div style={{ marginTop: 8, display: "flex", gap: 6 }}>
                    <span className={`st-pill ${selectedNode.policy.allow_write ? "st-pill-active" : "st-pill-canceled"}`}>
                      write:{selectedNode.policy.allow_write ? "yes" : "no"}
                    </span>
                    <span className={`st-pill ${selectedNode.policy.allow_outbound ? "st-pill-in_review" : "st-pill-canceled"}`}>
                      outbound:{selectedNode.policy.allow_outbound ? "yes" : "gated"}
                    </span>
                  </div>
                </div>
              )}

              {pluginOn("profile-artifacts") && (
                <div className="st-card">
                  <div className="st-card-head">
                    <span>Artifacts & Profile</span>
                  </div>
                  <dl style={{ margin: 0 }}>
                    <div className="st-kv">
                      <dt>Profile</dt>
                      <dd>{selectedNode.profile_artifact || "default"}</dd>
                    </div>
                    <div className="st-kv">
                      <dt>Policy Spec</dt>
                      <dd>{selectedNode.policy.policy_artifact || "inherited"}</dd>
                    </div>
                  </dl>
                  {selectedNode.artifact_summary && (
                    <div style={{ marginTop: 8, padding: 8, borderRadius: 8, background: "var(--st-surface-alt)", fontSize: 11, color: "var(--st-muted)" }}>
                      {selectedNode.artifact_summary}
                    </div>
                  )}
                </div>
              )}

              {(pluginOn("model-pools") || pluginOn("lark") || pluginOn("github")) && (
                <div className="st-card">
                  <div className="st-card-head">
                    <span>Model & Connection Plugins</span>
                  </div>
                  <dl style={{ margin: 0 }}>
                    {pluginOn("model-pools") && (
                      <div className="st-kv">
                        <dt>Model Pool</dt>
                        <dd>{selectedNode.depth === 0 ? "tier:coordinator" : selectedNode.policy.allow_write ? "tier:coder" : "tier:reviewer"}</dd>
                      </div>
                    )}
                    {pluginOn("lark") && (
                      <div className="st-kv">
                        <dt>Lark Trigger</dt>
                        <dd style={{ color: "var(--st-emerald)" }}>Connected (plugin)</dd>
                      </div>
                    )}
                    {pluginOn("github") && (
                      <div className="st-kv">
                        <dt>GitHub PR/CI</dt>
                        <dd style={{ color: "var(--st-emerald)" }}>Connected (plugin)</dd>
                      </div>
                    )}
                  </dl>
                </div>
              )}
            </>
          )}
        </aside>
      </div>
    </div>
  );
}
