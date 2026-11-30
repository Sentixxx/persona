// Pure contracts, Assistant plugin bridge, plugin assembly registry, and client-side gate helpers
// for the Session Tree feature module (zero Core modifications; wired via core/module-host.ts).
import { api } from "../../lib/api";

export type SessionTreeNodeKind = "session" | "issue" | "project";

export type SessionTreeState =
  | "active"
  | "waiting"
  | "in_review"
  | "needs_you"
  | "completed"
  | "failed"
  | "canceled";

export type WorkspaceMode = "shared_ro" | "isolated_worktree";

export interface SessionWorkspaceBinding {
  mode: WorkspaceMode;
  path?: string;
  base_cwd?: string;
  branch?: string;
  engine_kind?: string;
  dirty?: boolean;
  auto_commit?: boolean;
}

export interface SessionTreePolicy {
  max_depth: number;
  max_active_children: number;
  max_tree_active: number;
  allow_write: boolean;
  allow_outbound?: boolean;
  policy_artifact?: string;
}

export interface SessionTreeNode {
  machine_id: string;
  session_id: string;
  parent_machine_id?: string;
  parent_session_id?: string;
  root_machine_id: string;
  root_session_id: string;
  depth: number;
  kind: SessionTreeNodeKind;
  title?: string;
  state: SessionTreeState;
  profile_artifact?: string;
  workspace: SessionWorkspaceBinding;
  policy: SessionTreePolicy;
  artifact_summary?: string;
  created_at?: string;
  updated_at?: string;
}

export interface SessionTreeRollup {
  total: number;
  active?: number;
  waiting?: number;
  in_review?: number;
  needs_you?: number;
  completed?: number;
  failed?: number;
  canceled?: number;
  isolated_worktrees?: number;
  dirty_worktrees?: number;
  max_depth?: number;
  issues?: number;
  projects?: number;
}

export interface SessionTreeView {
  node: SessionTreeNode;
  rollup: SessionTreeRollup;
  children?: SessionTreeView[];
}

export interface SessionTreeRootRequest {
  machine_id: string;
  session_id: string;
  kind?: SessionTreeNodeKind;
  title?: string;
  profile_artifact?: string;
  workspace: SessionWorkspaceBinding;
  policy?: Partial<SessionTreePolicy>;
}

export interface SessionTreeSpawnRequest {
  parent_machine_id: string;
  parent_session_id: string;
  machine_id?: string;
  session_id?: string;
  kind?: SessionTreeNodeKind;
  title?: string;
  prompt?: string;
  launcher?: string;
  tier?: string;
  profile_artifact?: string;
  workspace: SessionWorkspaceBinding;
  policy?: Partial<SessionTreePolicy>;
  create_worktree?: boolean;
}

export interface SessionTreeStateRequest {
  machine_id: string;
  session_id: string;
  state: SessionTreeState;
  dirty?: boolean;
  artifact_summary?: string;
}

export interface SessionTreeCancelRequest {
  machine_id: string;
  session_id: string;
  reason?: string;
}

export interface SessionTreeCancelResult {
  canceled: string[];
  preserved_worktrees?: SessionWorkspaceBinding[];
}

/** One entry in the Assistant conversation stage bound to a Session node. */
export interface AssistantMessage {
  id: string;
  role: "user" | "assistant" | "system";
  text: string;
  timestamp: string;
  /** Collapsible tool / child-session summary (folded by default per Persona UX). */
  foldedTool?: {
    summary: string;
    details: string[];
    status: "running" | "done" | "review" | "blocked";
  };
  /** Optional quick action proposed by the assistant (e.g. spawn worker / approve review). */
  suggestedAction?: {
    label: string;
    kind: "spawn_worker" | "spawn_reviewer" | "mark_completed" | "open_node";
    targetKey?: string;
  };
}

/** Plugin-level contract for attaching any Assistant implementation to a Session Tree workspace. */
export interface AssistantPluginBridge {
  readonly id: string;
  readonly label: string;
  readonly mode: "hub" | "demo";
  readonly description: string;
  listTrees(): Promise<SessionTreeView[]>;
  getTree(machineId: string, sessionId: string): Promise<SessionTreeView>;
  registerRoot(req: SessionTreeRootRequest): Promise<SessionTreeNode>;
  spawnChild(req: SessionTreeSpawnRequest): Promise<SessionTreeNode>;
  updateState(req: SessionTreeStateRequest): Promise<SessionTreeNode>;
  cancelSubtree(req: SessionTreeCancelRequest): Promise<SessionTreeCancelResult>;
  sendAssistantMessage(node: SessionTreeNode, text: string): Promise<AssistantMessage>;
}

/** Describes one assembled plugin attached to the Persona Core shell. */
export interface AssembledPlugin {
  id: string;
  name: string;
  primitive: "Session" | "Model" | "Workspace" | "Connection" | "Artifact" | "Gate";
  slots: string[];
  description: string;
  enabled: boolean;
  builtIn?: boolean;
}

export const DEFAULT_ASSEMBLED_PLUGINS: readonly AssembledPlugin[] = [
  {
    id: "assistant-bridge",
    name: "Assistant Conversation Bridge",
    primitive: "Session",
    slots: ["chat.stage", "composer", "handoff.route"],
    description: "Natural-language assistant front door bound to any level of the Session tree.",
    enabled: true,
    builtIn: true,
  },
  {
    id: "session-tree",
    name: "Session Tree Orchestrator",
    primitive: "Session",
    slots: ["routes:/session-tree", "nav:session-tree", "chat.bar"],
    description: "Arbitrary-depth Session hierarchy (Session -> Issue -> Project) with live rollups.",
    enabled: true,
  },
  {
    id: "workspace-worktree",
    name: "Engine Worktree Isolation",
    primitive: "Workspace",
    slots: ["workspace.allocate", "worktree.guard"],
    description: "Assigns isolated git worktrees to code-writing workers; auto_commit locked OFF.",
    enabled: true,
  },
  {
    id: "policy-gate",
    name: "Monotonic Capability Gate",
    primitive: "Gate",
    slots: ["gate.spawn", "gate.workspace", "gate.outbound"],
    description: "Kernel-enforced max_depth, concurrency budgets, and monotonic policy attenuation.",
    enabled: true,
  },
  {
    id: "model-pools",
    name: "Execution Model Pools",
    primitive: "Model",
    slots: ["model.resolve", "pool.reserve"],
    description: "Routes reasoning tiers across execution pools and provider quotas.",
    enabled: true,
  },
  {
    id: "lark",
    name: "Lark / Feishu Connector",
    primitive: "Connection",
    slots: ["trigger.inbound", "channel.outbound", "settings:connectors.lark"],
    description: "Inbound Feishu triggers and outbound approval / progress notifications.",
    enabled: true,
  },
  {
    id: "github",
    name: "GitHub Connector",
    primitive: "Connection",
    slots: ["trigger.ci", "artifact.pr", "mcp:github_*"],
    description: "Tracks PR checks, issue triggers, and links commits/PR artifacts to Sessions.",
    enabled: true,
  },
  {
    id: "profile-artifacts",
    name: "Profile & Policy Artifacts",
    primitive: "Artifact",
    slots: ["artifact.profile", "artifact.policy", "artifact.diff"],
    description: "Versioned prompts, skills, policy specs, and uncommitted review diffs.",
    enabled: true,
  },
];

export function nodeKey(n: Pick<SessionTreeNode, "machine_id" | "session_id">): string {
  return `${n.machine_id}/${n.session_id}`;
}

export function isTerminalState(state: SessionTreeState): boolean {
  return state === "completed" || state === "failed" || state === "canceled";
}

export function flattenTree(view: SessionTreeView): SessionTreeNode[] {
  const out: SessionTreeNode[] = [view.node];
  for (const child of view.children ?? []) {
    out.push(...flattenTree(child));
  }
  return out;
}

export function findNodeInTrees(trees: readonly SessionTreeView[], key: string): { tree: SessionTreeView; view: SessionTreeView; path: SessionTreeNode[] } | null {
  for (const tree of trees) {
    const stack: SessionTreeNode[] = [];
    const walk = (v: SessionTreeView): SessionTreeView | null => {
      stack.push(v.node);
      if (nodeKey(v.node) === key) return v;
      for (const c of v.children ?? []) {
        const hit = walk(c);
        if (hit) return hit;
      }
      stack.pop();
      return null;
    };
    const found = walk(tree);
    if (found) return { tree, view: found, path: [...stack] };
  }
  return null;
}

/** Client-side preflight matching the Go kernel's monotonic capability gates in server/internal/sessiontree. */
export function preflightSpawnGate(
  rootTree: SessionTreeView,
  parent: SessionTreeNode,
  req: {
    allowWrite: boolean;
    allowOutbound: boolean;
    workspaceMode: WorkspaceMode;
    autoCommit: boolean;
    maxDepth: number;
    maxActiveChildren: number;
  },
): string | null {
  if (isTerminalState(parent.state)) {
    return `Cannot spawn child under terminal session (${parent.state}).`;
  }
  if (req.autoCommit) {
    return "Blocked by Kernel Gate: auto_commit is forbidden; leave uncommitted changes for review.";
  }
  const nextDepth = parent.depth + 1;
  if (nextDepth > parent.policy.max_depth) {
    return `Blocked by Depth Gate: child depth ${nextDepth} exceeds max_depth ${parent.policy.max_depth}.`;
  }
  if (req.maxDepth > parent.policy.max_depth) {
    return `Blocked by Monotonic Gate: child max_depth (${req.maxDepth}) cannot exceed parent (${parent.policy.max_depth}).`;
  }
  if (req.maxActiveChildren > parent.policy.max_active_children) {
    return `Blocked by Monotonic Gate: child max_active_children (${req.maxActiveChildren}) cannot exceed parent (${parent.policy.max_active_children}).`;
  }
  if (req.allowWrite && !parent.policy.allow_write) {
    return "Blocked by Monotonic Gate: a read-only parent session cannot grant allow_write.";
  }
  if (req.allowOutbound && !parent.policy.allow_outbound) {
    return "Blocked by Monotonic Gate: parent without allow_outbound cannot escalate outbound permission.";
  }
  if (req.allowWrite && req.workspaceMode !== "isolated_worktree") {
    return "Blocked by Workspace Gate: code-writing workers must use isolated_worktree, never shared_ro.";
  }
  if (!req.allowWrite && req.workspaceMode === "isolated_worktree") {
    return "Blocked by Workspace Gate: read-only sessions share shared_ro and must not allocate a worktree.";
  }
  const all = flattenTree(rootTree);
  const directActive = all.filter(
    (n) => !isTerminalState(n.state) && n.parent_machine_id === parent.machine_id && n.parent_session_id === parent.session_id,
  ).length;
  if (parent.policy.max_active_children > 0 && directActive >= parent.policy.max_active_children) {
    return `Blocked by Concurrency Gate: active direct children ${directActive}/${parent.policy.max_active_children} reached.`;
  }
  const treeActive = all.filter((n) => !isTerminalState(n.state)).length;
  const treeCap = Math.min(rootTree.node.policy.max_tree_active, parent.policy.max_tree_active || rootTree.node.policy.max_tree_active);
  if (treeCap > 0 && treeActive >= treeCap) {
    return `Blocked by Tree Budget Gate: active sessions ${treeActive}/${treeCap} reached.`;
  }
  return null;
}

/** Live Hub Assistant Bridge: talks directly to /api/v1/sessions/tree* and existing Hub session send API. */
export function createHubAssistantBridge(): AssistantPluginBridge {
  return {
    id: "hub-assistant",
    label: "Persona Core Assistant (Live Hub)",
    mode: "hub",
    description: "Connected to live /api/v1/sessions/tree* and Hub Assistant session messaging.",
    async listTrees() {
      const res = await api<{ trees: SessionTreeView[] }>("/sessions/tree");
      return res.trees ?? [];
    },
    async getTree(machineId, sessionId) {
      const q = new URLSearchParams({ machine_id: machineId, session_id: sessionId });
      return api<SessionTreeView>(`/sessions/tree?${q.toString()}`);
    },
    async registerRoot(req) {
      const res = await api<{ node: SessionTreeNode }>("/sessions/tree/roots", { method: "POST", json: req });
      return res.node;
    },
    async spawnChild(req) {
      const res = await api<{ node: SessionTreeNode }>("/sessions/tree/spawn", { method: "POST", json: req });
      return res.node;
    },
    async updateState(req) {
      const res = await api<{ node: SessionTreeNode }>("/sessions/tree/state", { method: "POST", json: req });
      return res.node;
    },
    async cancelSubtree(req) {
      return api<SessionTreeCancelResult>("/sessions/tree/cancel", { method: "POST", json: req });
    },
    async sendAssistantMessage(node, text) {
      // Connects to Persona Core's existing session message delivery endpoint when the session is live on a node.
      await api(`/sessions/${encodeURIComponent(node.machine_id)}/${encodeURIComponent(node.session_id)}/send`, {
        method: "POST",
        json: { text },
      });
      return {
        id: `msg_${Date.now()}`,
        role: "assistant",
        text: `Dispatched to live session ${node.machine_id}/${node.session_id}. Live transcript and child rollups will update as the turn progresses.`,
        timestamp: new Date().toISOString(),
        foldedTool: {
          summary: `POST /api/v1/sessions/${node.machine_id}/${node.session_id}/send`,
          details: [`Target workspace: ${node.workspace.path || "(shared)"}`, `Mode: ${node.workspace.mode}`],
          status: "running",
        },
      };
    },
  };
}

function buildRollup(node: SessionTreeNode, children: SessionTreeView[]): SessionTreeRollup {
  const r: SessionTreeRollup = {
    total: 1,
    active: node.state === "active" ? 1 : 0,
    waiting: node.state === "waiting" ? 1 : 0,
    in_review: node.state === "in_review" ? 1 : 0,
    needs_you: node.state === "needs_you" ? 1 : 0,
    completed: node.state === "completed" ? 1 : 0,
    failed: node.state === "failed" ? 1 : 0,
    canceled: node.state === "canceled" ? 1 : 0,
    isolated_worktrees: node.workspace.mode === "isolated_worktree" ? 1 : 0,
    dirty_worktrees: node.workspace.mode === "isolated_worktree" && node.workspace.dirty ? 1 : 0,
    max_depth: node.depth,
    issues: node.kind === "issue" ? 1 : 0,
    projects: node.kind === "project" ? 1 : 0,
  };
  for (const c of children) {
    r.total += c.rollup.total;
    r.active = (r.active ?? 0) + (c.rollup.active ?? 0);
    r.waiting = (r.waiting ?? 0) + (c.rollup.waiting ?? 0);
    r.in_review = (r.in_review ?? 0) + (c.rollup.in_review ?? 0);
    r.needs_you = (r.needs_you ?? 0) + (c.rollup.needs_you ?? 0);
    r.completed = (r.completed ?? 0) + (c.rollup.completed ?? 0);
    r.failed = (r.failed ?? 0) + (c.rollup.failed ?? 0);
    r.canceled = (r.canceled ?? 0) + (c.rollup.canceled ?? 0);
    r.isolated_worktrees = (r.isolated_worktrees ?? 0) + (c.rollup.isolated_worktrees ?? 0);
    r.dirty_worktrees = (r.dirty_worktrees ?? 0) + (c.rollup.dirty_worktrees ?? 0);
    r.max_depth = Math.max(r.max_depth ?? 0, c.rollup.max_depth ?? 0);
    r.issues = (r.issues ?? 0) + (c.rollup.issues ?? 0);
    r.projects = (r.projects ?? 0) + (c.rollup.projects ?? 0);
  }
  return r;
}

function buildTreeFromNodes(all: SessionTreeNode[], rootKey: string): SessionTreeView {
  const byKey = new Map(all.map((n) => [nodeKey(n), n]));
  const kids = new Map<string, SessionTreeNode[]>();
  for (const n of all) {
    if (n.parent_machine_id && n.parent_session_id) {
      const pk = `${n.parent_machine_id}/${n.parent_session_id}`;
      const list = kids.get(pk) ?? [];
      list.push(n);
      kids.set(pk, list);
    }
  }
  const make = (k: string): SessionTreeView => {
    const node = byKey.get(k)!;
    const childViews = (kids.get(k) ?? []).map((c) => make(nodeKey(c)));
    return { node, rollup: buildRollup(node, childViews), children: childViews.length ? childViews : undefined };
  };
  return make(rootKey);
}

/** Interactive Demo Assistant Bridge: lets you inspect and test the full Assistant + Session Tree UX standalone. */
export function createDemoAssistantBridge(): AssistantPluginBridge {
  const now = new Date().toISOString();
  const nodes: SessionTreeNode[] = [
    {
      machine_id: "devbox",
      session_id: "proj-bootstrap",
      root_machine_id: "devbox",
      root_session_id: "proj-bootstrap",
      depth: 0,
      kind: "project",
      title: "Persona Core × Remi Bootstrap",
      state: "active",
      profile_artifact: "artifact:profile/root-assistant-v1",
      workspace: { mode: "shared_ro", path: "/workspace/persona-core", auto_commit: false },
      policy: {
        max_depth: 3,
        max_active_children: 4,
        max_tree_active: 12,
        allow_write: true,
        allow_outbound: false,
        policy_artifact: "artifact:policy/bootstrap-guardrails",
      },
      artifact_summary: "5-primitive core active (Session, Model, Workspace, Connection, Artifact); 2 issues orchestrated.",
      created_at: now,
      updated_at: now,
    },
    {
      machine_id: "devbox",
      session_id: "issue-session-tree",
      parent_machine_id: "devbox",
      parent_session_id: "proj-bootstrap",
      root_machine_id: "devbox",
      root_session_id: "proj-bootstrap",
      depth: 1,
      kind: "issue",
      title: "Issue #1 · Hierarchical Session Tree & Capability Gates",
      state: "active",
      profile_artifact: "artifact:profile/issue-coordinator",
      workspace: {
        mode: "isolated_worktree",
        path: "/worktrees/persona-core/issue-session-tree",
        base_cwd: "/workspace/persona-core",
        branch: "feat/session-tree",
        engine_kind: "herdr",
        dirty: false,
        auto_commit: false,
      },
      policy: {
        max_depth: 3,
        max_active_children: 3,
        max_tree_active: 12,
        allow_write: true,
        allow_outbound: false,
        policy_artifact: "artifact:policy/bootstrap-guardrails",
      },
      artifact_summary: "Domain package + Postgres migration landed; awaiting review on worker worktree.",
      created_at: now,
      updated_at: now,
    },
    {
      machine_id: "devbox",
      session_id: "worker-pg-tests",
      parent_machine_id: "devbox",
      parent_session_id: "issue-session-tree",
      root_machine_id: "devbox",
      root_session_id: "proj-bootstrap",
      depth: 2,
      kind: "session",
      title: "Worker · Postgres Concurrency Lock Tests",
      state: "in_review",
      profile_artifact: "artifact:profile/go-coder",
      workspace: {
        mode: "isolated_worktree",
        path: "/worktrees/persona-core/worker-pg-tests",
        base_cwd: "/workspace/persona-core",
        branch: "worker/pg-concurrency-tests",
        engine_kind: "herdr",
        dirty: true,
        auto_commit: false,
      },
      policy: {
        max_depth: 3,
        max_active_children: 2,
        max_tree_active: 12,
        allow_write: true,
        allow_outbound: false,
        policy_artifact: "artifact:policy/bootstrap-guardrails",
      },
      artifact_summary: "2 files changed (+184/-6) in isolated worktree; go test -race passed. Left uncommitted for review.",
      created_at: now,
      updated_at: now,
    },
    {
      machine_id: "devbox",
      session_id: "reviewer-gates",
      parent_machine_id: "devbox",
      parent_session_id: "issue-session-tree",
      root_machine_id: "devbox",
      root_session_id: "proj-bootstrap",
      depth: 2,
      kind: "session",
      title: "Reviewer · Verify Monotonic Policy Attenuation",
      state: "active",
      profile_artifact: "artifact:profile/readonly-reviewer",
      workspace: {
        mode: "shared_ro",
        path: "/worktrees/persona-core/worker-pg-tests",
        auto_commit: false,
      },
      policy: {
        max_depth: 3,
        max_active_children: 1,
        max_tree_active: 12,
        allow_write: false,
        allow_outbound: false,
        policy_artifact: "artifact:policy/readonly-reviewer",
      },
      artifact_summary: "Inspecting worker-pg-tests uncommitted diff (read-only shared workspace).",
      created_at: now,
      updated_at: now,
    },
    {
      machine_id: "devbox",
      session_id: "issue-assistant-plugin",
      parent_machine_id: "devbox",
      parent_session_id: "proj-bootstrap",
      root_machine_id: "devbox",
      root_session_id: "proj-bootstrap",
      depth: 1,
      kind: "issue",
      title: "Issue #2 · Plugin-Assembled Assistant Workspace",
      state: "needs_you",
      profile_artifact: "artifact:profile/issue-coordinator",
      workspace: { mode: "shared_ro", path: "/workspace/persona-core", auto_commit: false },
      policy: {
        max_depth: 3,
        max_active_children: 2,
        max_tree_active: 12,
        allow_write: false,
        allow_outbound: false,
      },
      artifact_summary: "Waiting for owner approval to connect outbound Lark notification plugin.",
      created_at: now,
      updated_at: now,
    },
  ];

  const roots = () => nodes.filter((n) => n.depth === 0).map((r) => buildTreeFromNodes(nodes, nodeKey(r)));

  return {
    id: "demo-assistant",
    label: "Demo Assistant Bridge (Standalone Preview)",
    mode: "demo",
    description: "Interactive in-memory simulation enforcing the exact Go kernel gates and worktree isolation.",
    async listTrees() {
      return roots();
    },
    async getTree(machineId, sessionId) {
      const hit = findNodeInTrees(roots(), `${machineId}/${sessionId}`);
      if (!hit) throw new Error(`Session ${machineId}/${sessionId} not found`);
      return hit.view;
    },
    async registerRoot(req) {
      const ts = new Date().toISOString();
      const created: SessionTreeNode = {
        machine_id: req.machine_id.trim() || "devbox",
        session_id: req.session_id.trim() || `root-${Date.now().toString(36)}`,
        root_machine_id: req.machine_id.trim() || "devbox",
        root_session_id: req.session_id.trim() || `root-${Date.now().toString(36)}`,
        depth: 0,
        kind: req.kind ?? "project",
        title: req.title?.trim() || req.session_id,
        state: "active",
        profile_artifact: req.profile_artifact || "artifact:profile/root-assistant-v1",
        workspace: { ...req.workspace, auto_commit: false },
        policy: {
          max_depth: req.policy?.max_depth ?? 3,
          max_active_children: req.policy?.max_active_children ?? 4,
          max_tree_active: req.policy?.max_tree_active ?? 12,
          allow_write: req.policy?.allow_write ?? true,
          allow_outbound: req.policy?.allow_outbound ?? false,
          policy_artifact: req.policy?.policy_artifact,
        },
        created_at: ts,
        updated_at: ts,
      };
      nodes.unshift(created);
      return created;
    },
    async spawnChild(req) {
      const parentKey = `${req.parent_machine_id}/${req.parent_session_id}`;
      const hit = findNodeInTrees(roots(), parentKey);
      if (!hit) throw new Error(`Parent ${parentKey} not found`);
      const parent = hit.view.node;
      const allowWrite = Boolean(req.policy?.allow_write);
      const allowOutbound = Boolean(req.policy?.allow_outbound);
      const mode: WorkspaceMode = req.workspace.mode || (allowWrite ? "isolated_worktree" : "shared_ro");
      const maxDepth = req.policy?.max_depth ?? parent.policy.max_depth;
      const maxActiveChildren = req.policy?.max_active_children ?? parent.policy.max_active_children;
      const err = preflightSpawnGate(hit.tree, parent, {
        allowWrite,
        allowOutbound,
        workspaceMode: mode,
        autoCommit: Boolean(req.workspace.auto_commit),
        maxDepth,
        maxActiveChildren,
      });
      if (err) throw new Error(err);

      const sid = req.session_id?.trim() || `st_${Math.random().toString(36).slice(2, 8)}`;
      const mid = req.machine_id?.trim() || parent.machine_id;
      const branch = req.workspace.branch?.trim() || `worker/${sid}`;
      const ts = new Date().toISOString();
      const child: SessionTreeNode = {
        machine_id: mid,
        session_id: sid,
        parent_machine_id: parent.machine_id,
        parent_session_id: parent.session_id,
        root_machine_id: parent.root_machine_id,
        root_session_id: parent.root_session_id,
        depth: parent.depth + 1,
        kind: req.kind ?? "session",
        title: req.title?.trim() || sid,
        state: "active",
        profile_artifact: req.profile_artifact || (allowWrite ? "artifact:profile/go-coder" : "artifact:profile/readonly-reviewer"),
        workspace:
          mode === "isolated_worktree"
            ? {
                mode: "isolated_worktree",
                path: req.workspace.path?.trim() || `/worktrees/persona-core/${sid}`,
                base_cwd: req.workspace.base_cwd?.trim() || parent.workspace.base_cwd || parent.workspace.path || "/workspace/persona-core",
                branch,
                engine_kind: req.workspace.engine_kind || "herdr",
                dirty: false,
                auto_commit: false,
              }
            : {
                mode: "shared_ro",
                path: req.workspace.path?.trim() || parent.workspace.path || "/workspace/persona-core",
                auto_commit: false,
              },
        policy: {
          max_depth: maxDepth,
          max_active_children: maxActiveChildren,
          max_tree_active: req.policy?.max_tree_active ?? parent.policy.max_tree_active,
          allow_write: allowWrite,
          allow_outbound: allowOutbound,
          policy_artifact: req.policy?.policy_artifact || parent.policy.policy_artifact,
        },
        artifact_summary: req.prompt ? `Task: ${req.prompt}` : undefined,
        created_at: ts,
        updated_at: ts,
      };
      nodes.push(child);
      return child;
    },
    async updateState(req) {
      const target = nodes.find((n) => n.machine_id === req.machine_id && n.session_id === req.session_id);
      if (!target) throw new Error(`Session ${req.machine_id}/${req.session_id} not found`);
      target.state = req.state;
      if (req.dirty !== undefined) target.workspace.dirty = req.dirty;
      if (req.artifact_summary !== undefined) target.artifact_summary = req.artifact_summary;
      target.updated_at = new Date().toISOString();
      return { ...target };
    },
    async cancelSubtree(req) {
      const hit = findNodeInTrees(roots(), `${req.machine_id}/${req.session_id}`);
      if (!hit) throw new Error(`Session ${req.machine_id}/${req.session_id} not found`);
      const targets = flattenTree(hit.view);
      const canceled: string[] = [];
      const preserved: SessionWorkspaceBinding[] = [];
      for (const t of targets) {
        const ref = nodes.find((n) => n.machine_id === t.machine_id && n.session_id === t.session_id);
        if (!ref) continue;
        if (ref.workspace.mode === "isolated_worktree" && ref.workspace.path) {
          preserved.push({ ...ref.workspace });
        }
        if (!isTerminalState(ref.state)) {
          ref.state = "canceled";
          ref.updated_at = new Date().toISOString();
          canceled.push(`session:${ref.machine_id}/${ref.session_id}`);
        }
      }
      return { canceled, preserved_worktrees: preserved };
    },
    async sendAssistantMessage(node, text) {
      const lower = text.toLowerCase();
      if (lower.includes("worker") || lower.includes("implement") || lower.includes("code") || lower.includes("fix")) {
        return {
          id: `msg_${Date.now()}`,
          role: "assistant",
          text: `Got it. Under "${node.title || node.session_id}" (depth ${node.depth}/${node.policy.max_depth}), I can delegate this to a code-writing worker in an engine-managed isolated worktree (auto_commit locked OFF so you can review the diff first).`,
          timestamp: new Date().toISOString(),
          foldedTool: {
            summary: `Evaluated Policy Gate: allow_write=${node.policy.allow_write}, depth ${node.depth + 1}/${node.policy.max_depth}`,
            details: [
              `Workspace strategy: isolated_worktree (base: ${node.workspace.base_cwd || node.workspace.path || "/workspace/persona-core"})`,
              "Auto-commit invariant: false (uncommitted changes preserved for parent/human review)",
            ],
            status: node.policy.allow_write ? "done" : "blocked",
          },
          suggestedAction: node.policy.allow_write
            ? { label: "Spawn Isolated Worktree Worker", kind: "spawn_worker" }
            : { label: "Spawn Read-Only Reviewer", kind: "spawn_reviewer" },
        };
      }
      if (lower.includes("review") || lower.includes("check") || lower.includes("audit")) {
        return {
          id: `msg_${Date.now()}`,
          role: "assistant",
          text: `I recommend spawning a read-only Reviewer session sharing "${node.workspace.path || "/workspace/persona-core"}" (shared_ro, zero extra worktree overhead) to inspect the diff and test output.`,
          timestamp: new Date().toISOString(),
          foldedTool: {
            summary: "Prepared read-only reviewer plan (shared_ro)",
            details: [`Mounted workspace: ${node.workspace.path || "/workspace/persona-core"}`, "Capabilities: allow_write=false, allow_outbound=false"],
            status: "review",
          },
          suggestedAction: { label: "Spawn Read-Only Reviewer", kind: "spawn_reviewer" },
        };
      }
      return {
        id: `msg_${Date.now()}`,
        role: "assistant",
        text: `Acknowledged in "${node.title || node.session_id}". This node is wired through the AssistantPluginBridge slot — in Live Hub mode this message routes straight to the real Persona Assistant, while child Sessions and Artifacts roll up into this thread.`,
        timestamp: new Date().toISOString(),
        foldedTool: {
          summary: `Context loaded · ${node.kind} (depth ${node.depth}) · ${node.workspace.mode}`,
          details: [
            `Profile artifact: ${node.profile_artifact || "default"}`,
            `Policy artifact: ${node.policy.policy_artifact || "inherited"}`,
            `Workspace: ${node.workspace.path || "(none)"}`,
          ],
          status: "done",
        },
      };
    },
  };
}
