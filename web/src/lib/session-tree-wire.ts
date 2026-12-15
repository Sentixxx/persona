// Canonical client-side wire contracts for GET/POST/PUT /api/v1/sessions/tree*
// (mirrors server/internal/proto/session_tree.go).
// Lives in src/lib/ so Core views (e.g. SidebarLiveSessions, TodoSessionIssueSection)
// and feature modules (src/modules/session-tree) share one single definition without
// violating the Core -> module import boundary.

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
  | "retrying"
  | "completed"
  | "failed"
  | "error"
  | "canceled"
  | "archived";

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
  resume_handle?: string;
  hibernated?: boolean;
  hibernated_at?: string;
  handover_pending?: boolean;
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

export type KanbanColumnId = "active" | "waiting" | "in_review" | "done";

export type SessionWorkLocationKind = "none" | "primary" | "secondary" | "custom";

export interface SessionWorkLocation {
  kind: SessionWorkLocationKind;
  label?: string;
  path?: string;
  directory_path?: string;
}

export interface SessionTreeProjection {
  own_status: SessionProjectionStatus;
  status: SessionProjectionStatus;
  bucket: SessionViewBucket;
  kanban_column?: KanbanColumnId | "archived";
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
  project_id?: string;
  project_name?: string;
  place_label?: string;
  /** Folder label sent by older hubs. */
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
  hibernated?: boolean;
  dormant_children?: number;
  retrying?: boolean;
  effective_directories?: SessionDirectory[];
  effective_default_pool?: string;
  directory_owner?: string;
  work_location?: SessionWorkLocation;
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
  include_dormant?: boolean;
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
  ancestors?: SessionTreeNode[];
  children?: SessionTreeView[];
}

export interface SessionTreeTodoMatch {
  node: SessionTreeNode;
  root: SessionTreeNode;
  ancestors?: SessionTreeNode[];
  projection?: SessionTreeProjection;
}

export interface SessionTreeTodoResponse {
  nodes?: SessionTreeNode[];
  matches?: SessionTreeTodoMatch[];
  active_count?: number;
  dormant_count?: number;
}

/** Reports whether a session/issue node is dormant (offline/completed/canceled/archived/hibernated without active live work). */
export function isDormantSessionNode(
  node: Pick<SessionTreeNode, "kind" | "state" | "hibernated">,
  projection?: Pick<SessionTreeProjection, "own_status" | "hibernated">,
): boolean {
  if (node.kind === "project") return false;
  if (projection) {
    if (projection.own_status === "offline") return true;
    if (
      projection.hibernated &&
      projection.own_status !== "working" &&
      projection.own_status !== "needs_you" &&
      projection.own_status !== "error" &&
      projection.own_status !== "unread"
    ) {
      return true;
    }
  }
  if (node.state === "completed" || node.state === "canceled" || node.state === "archived") {
    return true;
  }
  return Boolean(node.hibernated);
}

/** Reports whether a SessionTreeView's own node is dormant. */
export function isDormantSessionView(tv: Pick<SessionTreeView, "node" | "projection">): boolean {
  return isDormantSessionNode(tv.node, tv.projection);
}
