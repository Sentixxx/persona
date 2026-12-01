// Headless contracts, Hub API client, Assistant bridge hook, and client-side gate preflight
// for the Session Tree feature module (mounted via core/module-host.ts without editing Core).
import { api } from "../../lib/api";

export type SessionTreeNodeKind = "session" | "issue" | "project";

export type SessionDirectoryRole = "primary" | "secondary";

export interface SessionDirectory {
  machine_id: string;
  path: string;
  role: SessionDirectoryRole;
  label?: string;
  read_only?: boolean;
}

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
  description?: string;
  repo?: string;
  directories?: SessionDirectory[];
  default_pool?: string;
  zone?: string;
  instructions?: string;
  todo_id?: string;
  state: SessionTreeState;
  profile_artifact?: string;
  workspace: SessionWorkspaceBinding;
  policy: SessionTreePolicy;
  artifact_summary?: string;
  created_at?: string;
  updated_at?: string;
}

export type SessionProjectionStatus =
  | "needs_you"
  | "error"
  | "working"
  | "unread"
  | "idle"
  | "offline";

export type SessionViewBucket = "attention" | "running" | "idle" | "history";

export interface SessionTreeProjection {
  own_status: SessionProjectionStatus;
  status: SessionProjectionStatus;
  bucket: SessionViewBucket;
  sort_rank: number;
  sort_at?: string;
  auto_expand?: boolean;
  live?: boolean;
  persisted?: boolean;
  views?: string[];
  title?: string;
  preview?: string;
  activity?: string;
  worker_name?: string;
  project_label?: string;
  full_path?: string;
  branch?: string;
  agent?: string;
  model?: string;
  raw_model?: string;
  context_pct?: number;
  host?: string;
  unread?: boolean;
  needs_you?: boolean;
  has_error?: boolean;
}

export interface SessionTreeListCounts {
  total: number;
  active: number;
  running: number;
  attention: number;
  needs_you: number;
  unread: number;
  trees: number;
  history: number;
}

export interface SessionTreeListQuery {
  scope?: "trees" | "live" | "all";
  view?: "active" | "attention" | "trees" | "all";
  machine?: string;
  q?: string;
  limit?: number;
}

export interface SessionTreeListResponse {
  trees: SessionTreeView[];
  counts?: SessionTreeListCounts;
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
  working?: number;
  unread?: number;
  error?: number;
  idle?: number;
  offline?: number;
  attention?: number;
  isolated_worktrees?: number;
  dirty_worktrees?: number;
  max_depth?: number;
  issues?: number;
  projects?: number;
}

export interface SessionTreeView {
  node: SessionTreeNode;
  rollup: SessionTreeRollup;
  projection?: SessionTreeProjection;
  children?: SessionTreeView[];
}

export interface SessionTreeRootRequest {
  machine_id: string;
  session_id: string;
  kind?: SessionTreeNodeKind;
  title?: string;
  description?: string;
  repo?: string;
  directories?: SessionDirectory[];
  default_pool?: string;
  zone?: string;
  instructions?: string;
  todo_id?: string;
  create_todo?: boolean;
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
  description?: string;
  repo?: string;
  directories?: SessionDirectory[];
  default_pool?: string;
  zone?: string;
  instructions?: string;
  todo_id?: string;
  create_todo?: boolean;
  prompt?: string;
  pool?: string;
  launcher?: string;
  tier?: string;
  profile_artifact?: string;
  workspace: SessionWorkspaceBinding;
  policy?: Partial<SessionTreePolicy>;
  create_worktree?: boolean;
}

export interface SessionTreeConfigRequest {
  machine_id: string;
  session_id: string;
  title?: string;
  kind?: SessionTreeNodeKind;
  description?: string;
  repo?: string;
  directories?: SessionDirectory[];
  default_pool?: string;
  zone?: string;
  instructions?: string;
  todo_id?: string;
}

export interface SessionTreeReparentRequest {
  machine_id: string;
  session_id: string;
  new_parent_machine_id?: string;
  new_parent_session_id?: string;
}

export interface ExecutionPoolSummary {
  id: string;
  name?: string;
  kind?: string;
  ready_machines?: number;
  max_concurrency?: number;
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

/**
 * Extension point for attaching any Assistant runtime to a Session node.
 * Default implementation routes straight into Persona Core's Hub API and native Assistant/Agent chat views.
 */
export interface AssistantSessionAdapter {
  readonly id: string;
  readonly label: string;
  listTrees(): Promise<SessionTreeView[]>;
  listProjectedTrees?(query?: SessionTreeListQuery): Promise<SessionTreeListResponse>;
  getTree(machineId: string, sessionId: string): Promise<SessionTreeView>;
  listPools?(): Promise<ExecutionPoolSummary[]>;
  registerRoot(req: SessionTreeRootRequest): Promise<SessionTreeNode>;
  spawnChild(req: SessionTreeSpawnRequest): Promise<SessionTreeNode>;
  updateState(req: SessionTreeStateRequest): Promise<SessionTreeNode>;
  updateConfig(req: SessionTreeConfigRequest): Promise<SessionTreeNode>;
  reparent(req: SessionTreeReparentRequest): Promise<SessionTreeNode>;
  cancelSubtree(req: SessionTreeCancelRequest): Promise<SessionTreeCancelResult>;
  sendPrompt(node: SessionTreeNode, text: string): Promise<void>;
}

/** Derives machine_id -> primary directory path (falling back to first secondary) from a Session's directory group. */
export function nodeMachineDirs(node: Pick<SessionTreeNode, "directories">): Record<string, string> {
  const out: Record<string, string> = {};
  for (const d of node.directories ?? []) {
    const mid = d.machine_id.trim();
    const path = d.path.trim();
    if (!mid || !path) continue;
    if (d.role === "primary") out[mid] = path;
    else if (!(mid in out)) out[mid] = path;
  }
  return out;
}

/** Returns deduplicated machine IDs referenced by a Session's directory group. */
export function nodeMachines(node: Pick<SessionTreeNode, "directories">): string[] {
  const out: string[] = [];
  for (const d of node.directories ?? []) {
    const mid = d.machine_id.trim();
    if (mid && !out.includes(mid)) out.push(mid);
  }
  return out;
}

/** Walks up an ancestor chain (root -> ... -> current) and returns the nearest configured directory group and default pool. */
export function effectiveDirectoryContext(ancestors: readonly SessionTreeNode[]): {
  owner: SessionTreeNode | null;
  directories: SessionDirectory[];
  defaultPool: string;
} {
  let owner: SessionTreeNode | null = null;
  let directories: SessionDirectory[] = [];
  let defaultPool = "";
  for (let i = ancestors.length - 1; i >= 0; i--) {
    const a = ancestors[i]!;
    if (!defaultPool && a.default_pool) defaultPool = a.default_pool;
    if (directories.length === 0 && a.directories && a.directories.length > 0) {
      owner = a;
      directories = a.directories;
    }
  }
  return { owner, directories, defaultPool };
}

export interface SessionWorkLocation {
  kind: "none" | "primary" | "secondary" | "custom";
  label: string;
  path?: string;
}

function normPath(p?: string): string {
  return (p ?? "").trim().replace(/\/+$/, "");
}

function pathMatches(target: string, dirPath: string): boolean {
  if (!target || !dirPath) return false;
  return target === dirPath || target.startsWith(`${dirPath}/`);
}

/** Classifies where a Session is physically running relative to a directory group (orthogonal to tree parent). */
export function describeWorkLocation(
  node: Pick<SessionTreeNode, "machine_id" | "workspace">,
  directories: readonly SessionDirectory[],
): SessionWorkLocation {
  const actual = normPath(node.workspace?.path);
  const base = normPath(node.workspace?.base_cwd);
  const effective = actual || base;
  if (!effective) return { kind: "none", label: "无目录对话" };
  const onMachine = directories.filter((d) => d.machine_id === node.machine_id);
  for (const d of onMachine) {
    const dp = normPath(d.path);
    if (pathMatches(actual, dp) || pathMatches(base, dp)) {
      return d.role === "primary"
        ? { kind: "primary", label: d.label ? `主目录 · ${d.label}` : "主目录", path: effective }
        : { kind: "secondary", label: d.label ? `副目录 · ${d.label}` : "副目录", path: effective };
    }
  }
  return { kind: "custom", label: "自定义目录", path: effective };
}

export function nodeKey(n: Pick<SessionTreeNode, "machine_id" | "session_id">): string {
  return `${n.machine_id}/${n.session_id}`;
}

/** Encodes a Session node as one URL-clean nested route segment (e.g. "macbook~sid"). */
export function encodeNodeSegment(n: Pick<SessionTreeNode, "machine_id" | "session_id">): string {
  return `${n.machine_id}~${n.session_id}`;
}

/** Decodes a nested route segment ("mid~sid" or "mid:sid") back into a canonical nodeKey ("mid/sid"). */
export function decodeNodeSegment(segment: string): string | null {
  const s = segment.trim();
  const tilde = s.indexOf("~");
  if (tilde > 0 && tilde < s.length - 1) return `${s.slice(0, tilde)}/${s.slice(tilde + 1)}`;
  const colon = s.indexOf(":");
  if (colon > 0 && colon < s.length - 1) return `${s.slice(0, colon)}/${s.slice(colon + 1)}`;
  return null;
}

export type KanbanColumnId = "active" | "waiting" | "in_review" | "done";

export interface KanbanColumnSpec {
  id: KanbanColumnId;
  label: string;
  targetState: SessionTreeState;
  states: readonly SessionTreeState[];
}

/** Multica-style Kanban columns mapped cleanly onto homogeneous Session states. */
export const KANBAN_COLUMNS: readonly KanbanColumnSpec[] = [
  { id: "active", label: "进行中", targetState: "active", states: ["active"] },
  { id: "waiting", label: "等待中", targetState: "waiting", states: ["waiting"] },
  { id: "in_review", label: "待审查", targetState: "in_review", states: ["in_review", "needs_you"] },
  { id: "done", label: "已完成", targetState: "completed", states: ["completed", "failed", "canceled"] },
];

export function columnForState(state: SessionTreeState): KanbanColumnId {
  for (const col of KANBAN_COLUMNS) {
    if (col.states.includes(state)) return col.id;
  }
  return "active";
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

export function findNodeInTrees(
  trees: readonly SessionTreeView[],
  key: string,
): { tree: SessionTreeView; view: SessionTreeView; path: SessionTreeNode[] } | null {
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

/** Resolves a multi-level nested route path (/session-tree/seg0/seg1/...) to the target Session and its ancestor chain. */
export function resolveRoutePath(
  trees: readonly SessionTreeView[],
  path: readonly string[],
): { tree: SessionTreeView; view: SessionTreeView; ancestors: SessionTreeNode[]; canonicalPath: string[] } | null {
  if (path.length === 0) return null;
  // Support legacy 2-segment [mid, sid] links when neither segment contains "~" or ":".
  if (path.length === 2 && !path[0].includes("~") && !path[0].includes(":") && !path[1].includes("~") && !path[1].includes(":")) {
    const legacy = findNodeInTrees(trees, `${path[0]}/${path[1]}`);
    if (legacy) {
      return {
        tree: legacy.tree,
        view: legacy.view,
        ancestors: legacy.path,
        canonicalPath: legacy.path.map(encodeNodeSegment),
      };
    }
  }
  const lastKey = decodeNodeSegment(path[path.length - 1]);
  if (!lastKey) return null;
  const hit = findNodeInTrees(trees, lastKey);
  if (!hit) return null;
  return {
    tree: hit.tree,
    view: hit.view,
    ancestors: hit.path,
    canonicalPath: hit.path.map(encodeNodeSegment),
  };
}

export function routePathForNode(trees: readonly SessionTreeView[], key: string): string[] {
  const hit = findNodeInTrees(trees, key);
  return hit ? hit.path.map(encodeNodeSegment) : [];
}

/** Mirrors the Go kernel's monotonic capability and worktree isolation gates (server/internal/sessiontree). */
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
    return "Blocked by Policy Gate: auto_commit is forbidden; leave uncommitted changes for review.";
  }
  const nextDepth = parent.depth + 1;
  if (nextDepth > parent.policy.max_depth) {
    return `Blocked by Depth Gate: depth ${nextDepth} exceeds max_depth ${parent.policy.max_depth}.`;
  }
  if (req.maxDepth > parent.policy.max_depth) {
    return `Blocked by Monotonic Gate: max_depth (${req.maxDepth}) cannot exceed parent (${parent.policy.max_depth}).`;
  }
  if (req.maxActiveChildren > parent.policy.max_active_children) {
    return `Blocked by Monotonic Gate: max_active_children (${req.maxActiveChildren}) cannot exceed parent (${parent.policy.max_active_children}).`;
  }
  if (req.allowWrite && !parent.policy.allow_write) {
    return "Blocked by Monotonic Gate: read-only parent session cannot grant allow_write.";
  }
  if (req.allowOutbound && !parent.policy.allow_outbound) {
    return "Blocked by Monotonic Gate: parent without allow_outbound cannot grant it.";
  }
  if (req.allowWrite && req.workspaceMode !== "isolated_worktree") {
    return "Blocked by Workspace Gate: code-writing worker must use isolated_worktree.";
  }
  if (!req.allowWrite && req.workspaceMode === "isolated_worktree") {
    return "Blocked by Workspace Gate: read-only session must use shared_ro.";
  }
  const all = flattenTree(rootTree);
  const directActive = all.filter(
    (n) => !isTerminalState(n.state) && n.parent_machine_id === parent.machine_id && n.parent_session_id === parent.session_id,
  ).length;
  if (parent.policy.max_active_children > 0 && directActive >= parent.policy.max_active_children) {
    return `Blocked by Concurrency Gate: active children ${directActive}/${parent.policy.max_active_children}.`;
  }
  const treeActive = all.filter((n) => !isTerminalState(n.state)).length;
  const treeCap = Math.min(rootTree.node.policy.max_tree_active, parent.policy.max_tree_active || rootTree.node.policy.max_tree_active);
  if (treeCap > 0 && treeActive >= treeCap) {
    return `Blocked by Tree Budget Gate: active sessions ${treeActive}/${treeCap}.`;
  }
  return null;
}

/** Default adapter wired directly to Persona Core's Hub routes (/api/v1/sessions/tree* and /api/v1/sessions/*). */
export function createHubSessionTreeAdapter(): AssistantSessionAdapter {
  return {
    id: "persona-hub",
    label: "Persona Assistant",
    async listTrees() {
      const res = await api<{ trees?: SessionTreeView[] }>("/sessions/tree");
      return res.trees ?? [];
    },
    async listProjectedTrees(query) {
      const q = new URLSearchParams();
      if (query?.scope) q.set("scope", query.scope);
      if (query?.view) q.set("view", query.view);
      if (query?.machine && query.machine !== "all") q.set("machine", query.machine);
      if (query?.q?.trim()) q.set("q", query.q.trim());
      if (query?.limit && query.limit > 0) q.set("limit", String(query.limit));
      const suffix = q.toString() ? `?${q.toString()}` : "";
      const res = await api<{ trees?: SessionTreeView[]; counts?: SessionTreeListCounts }>(`/sessions/tree${suffix}`);
      return { trees: res.trees ?? [], counts: res.counts };
    },
    async getTree(machineId, sessionId) {
      const q = new URLSearchParams({ machine_id: machineId, session_id: sessionId });
      return api<SessionTreeView>(`/sessions/tree?${q.toString()}`);
    },
    async listPools() {
      try {
        const res = await api<{ pools?: Array<{ id: string; name?: string; kind?: string; ready_machines?: number; max_concurrency?: number }> }>("/execution/pools");
        return (res.pools ?? []).map((p) => ({
          id: p.id,
          name: p.name,
          kind: p.kind,
          ready_machines: p.ready_machines,
          max_concurrency: p.max_concurrency,
        }));
      } catch {
        return [];
      }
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
    async updateConfig(req) {
      const res = await api<{ node: SessionTreeNode }>("/sessions/tree/config", { method: "PUT", json: req });
      return res.node;
    },
    async reparent(req) {
      const res = await api<{ node: SessionTreeNode }>("/sessions/tree/reparent", { method: "POST", json: req });
      return res.node;
    },
    async cancelSubtree(req) {
      return api<SessionTreeCancelResult>("/sessions/tree/cancel", { method: "POST", json: req });
    },
    async sendPrompt(node, text) {
      await api(`/sessions/${encodeURIComponent(node.machine_id)}/${encodeURIComponent(node.session_id)}/send`, {
        method: "POST",
        json: { text },
      });
    },
  };
}
