import { api } from "../../lib/api";

export type IssueStatus = "backlog" | "in_progress" | "needs_you" | "in_review" | "done";
export type IssueAssigneeKind = "none" | "pool" | "master" | "role";
export type RoleScope = "global" | "project";
export type RoleWorkspaceMode = "isolated_worktree" | "shared_ro";

export interface AgentRoleRecord {
  id: string;
  name: string;
  description?: string;
  scope: RoleScope;
  project_id?: string;
  agents_md?: string;
  skills?: string[];
  mcp_servers?: string[];
  pool_id?: string;
  workspace_mode?: RoleWorkspaceMode;
  builtin?: boolean;
  updated_at?: string;
}

export interface ProjectIssueCounts {
  backlog: number;
  in_progress: number;
  needs_you: number;
  in_review: number;
  done: number;
  open: number;
}

export interface ProjectFolderSummary {
  id: string;
  name: string;
  description?: string;
  is_general?: boolean;
  machine_id?: string;
  folders?: string[];
  default_pool_id?: string;
  master_id?: string;
  master_name?: string;
  master_machine_id?: string;
  master_status: "ready" | "starting" | "unassigned" | "error";
  master_error?: string;
  enabled: boolean;
  issue_counts: ProjectIssueCounts;
  session_count: number;
  routine_count: number;
}

export interface ProjectIssueComment {
  id: string;
  author: string;
  body: string;
  created_at: string;
}

export interface ProjectIssueRun {
  machine_id: string;
  session_id: string;
  title?: string;
  cwd?: string;
  agent?: string;
  state?: string;
  start_error?: string;
  active: boolean;
  linked_at: string;
  released_at?: string;
}

export interface ProjectIssue {
  id: string;
  project_id: string;
  project_name?: string;
  title: string;
  notes: string;
  status: IssueStatus;
  assignee_kind: IssueAssigneeKind;
  assignee_pool_id?: string;
  assignee_pool_name?: string;
  assignee_master_id?: string;
  assignee_role_id?: string;
  assignee_role_name?: string;
  done_when?: string[];
  origin: string;
  pr_url?: string;
  stage?: string;
  needs_you: boolean;
  runs: ProjectIssueRun[];
  comments: ProjectIssueComment[];
  created_at: string;
  updated_at: string;
  done_at?: string;
  dispatched_at?: string;
}

export interface ProjectSessionRow {
  machine_id: string;
  session_id: string;
  title?: string;
  cwd?: string;
  state?: string;
  project_id?: string;
  project_name?: string;
  source: string;
  issue_id?: string;
  issue_title?: string;
}

export interface NodePoolSummary {
  id: string;
  name: string;
  kind: string;
}

export interface ProjectsListResponse {
  projects: ProjectFolderSummary[];
  needs_you: ProjectIssue[];
  node_pools: NodePoolSummary[];
  can_write: boolean;
  generated_at: string;
}

export interface ProjectWorkspaceResponse {
  project: ProjectFolderSummary;
  projects: ProjectFolderSummary[];
  issues: ProjectIssue[];
  sessions: ProjectSessionRow[];
  routines: { id: string; title: string; schedule?: string; enabled: boolean }[];
  node_pools: NodePoolSummary[];
  roles: AgentRoleRecord[];
  can_write: boolean;
  generated_at: string;
}

export function listProjectFolders(): Promise<ProjectsListResponse> {
  return api<ProjectsListResponse>("/api/v1/projects");
}

export function getProjectFolderWorkspace(projectId: string): Promise<ProjectWorkspaceResponse> {
  return api<ProjectWorkspaceResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/workspace`);
}

export function createProjectIssue(
  projectId: string,
  payload: {
    title: string;
    notes?: string;
    done_when?: string[];
    assignee_kind?: IssueAssigneeKind;
    pool_id?: string;
    role_id?: string;
  },
): Promise<{ issue: ProjectIssue; dispatch: string }> {
  return api(`/api/v1/projects/${encodeURIComponent(projectId)}/issues`, {
    method: "POST",
    body: JSON.stringify(payload),
  });
}

export function updateProjectIssue(
  projectId: string,
  issueId: string,
  payload: { status?: IssueStatus; title?: string; notes?: string },
): Promise<{ issue: ProjectIssue }> {
  return api(`/api/v1/projects/${encodeURIComponent(projectId)}/issues/${encodeURIComponent(issueId)}`, {
    method: "PATCH",
    body: JSON.stringify(payload),
  });
}

export function deleteProjectIssue(projectId: string, issueId: string): Promise<{ deleted: boolean }> {
  return api(`/api/v1/projects/${encodeURIComponent(projectId)}/issues/${encodeURIComponent(issueId)}`, {
    method: "DELETE",
  });
}

export function assignProjectIssue(
  projectId: string,
  issueId: string,
  payload: { assignee_kind: IssueAssigneeKind; pool_id?: string; role_id?: string },
): Promise<{ issue: ProjectIssue; dispatch: string }> {
  return api(`/api/v1/projects/${encodeURIComponent(projectId)}/issues/${encodeURIComponent(issueId)}/assign`, {
    method: "POST",
    body: JSON.stringify(payload),
  });
}

export function commentProjectIssue(
  projectId: string,
  issueId: string,
  body: string,
): Promise<{ issue: ProjectIssue; delivered: string }> {
  return api(`/api/v1/projects/${encodeURIComponent(projectId)}/issues/${encodeURIComponent(issueId)}/comment`, {
    method: "POST",
    body: JSON.stringify({ body }),
  });
}

export function moveProjectSession(
  projectId: string,
  machineId: string,
  sessionId: string,
  payload: { target_project_id: string; remember_folder: boolean },
): Promise<{ moved: boolean; project_id: string; rule_added: boolean }> {
  return api(
    `/api/v1/projects/${encodeURIComponent(projectId)}/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/move`,
    {
      method: "POST",
      body: JSON.stringify(payload),
    },
  );
}

export function promoteProjectSession(
  projectId: string,
  machineId: string,
  sessionId: string,
  payload: { title?: string; notes?: string } = {},
): Promise<{ issue: ProjectIssue }> {
  return api(
    `/api/v1/projects/${encodeURIComponent(projectId)}/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/promote`,
    {
      method: "POST",
      body: JSON.stringify(payload),
    },
  );
}

export function createProjectFolder(payload: {
  name: string;
  description?: string;
  folders?: string[];
  pool_id?: string;
  start_now?: boolean;
}): Promise<unknown> {
  return api("/api/v1/assistant/routing/masters", {
    method: "POST",
    body: JSON.stringify(payload),
  });
}

export function saveAgentRole(payload: {
  id?: string;
  name: string;
  description?: string;
  scope: RoleScope;
  project_id?: string;
  agents_md?: string;
  skills?: string[];
  mcp_servers?: string[];
  pool_id?: string;
  workspace_mode?: RoleWorkspaceMode;
}): Promise<{ role: AgentRoleRecord }> {
  return api("/api/v1/roles", {
    method: "POST",
    body: JSON.stringify(payload),
  });
}

export function deleteAgentRole(id: string): Promise<{ deleted: boolean }> {
  return api(`/api/v1/roles/${encodeURIComponent(id)}`, { method: "DELETE" });
}
