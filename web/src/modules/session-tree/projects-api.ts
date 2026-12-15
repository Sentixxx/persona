import { api } from "../../lib/api";

export type IssueStatus = "backlog" | "in_progress" | "needs_you" | "in_review" | "done";
export type IssueAssigneeKind = "none" | "pool" | "master" | "role" | "agent";
export interface IssueRole {
  id: string;
  name: string;
  description?: string;
}

export interface IssueAssignment {
  assignee_kind: IssueAssigneeKind;
  pool_id?: string;
  role_id?: string;
  machine_id?: string;
  session_id?: string;
  instruction?: string;
  retry?: boolean;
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
  dormant_session_count?: number;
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
  dormant_run_count?: number;
  comments: ProjectIssueComment[];
  created_at: string;
  updated_at: string;
  done_at?: string;
  dispatched_at?: string;
  delivery_pending?: boolean;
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
  roles: IssueRole[];
  can_write: boolean;
  generated_at: string;
}

export function listProjectFolders(opts?: { includeDormant?: boolean }): Promise<ProjectsListResponse> {
  const q = opts?.includeDormant !== undefined ? `?include_dormant=${opts.includeDormant ? "1" : "0"}` : "";
  return api<ProjectsListResponse>(`/projects/workspaces/list${q}`);
}

export function getProjectFolderWorkspace(
  projectId: string,
  opts?: { includeDormant?: boolean },
): Promise<ProjectWorkspaceResponse> {
  const q = opts?.includeDormant !== undefined ? `?include_dormant=${opts.includeDormant ? "1" : "0"}` : "";
  return api<ProjectWorkspaceResponse>(`/projects/${encodeURIComponent(projectId)}/workspace${q}`);
}

export function createProjectIssue(
  projectId: string,
  payload: {
    title: string;
    notes?: string;
    done_when?: string[];
  } & Partial<IssueAssignment>,
): Promise<{ issue: ProjectIssue; dispatch: string }> {
  return api(`/projects/${encodeURIComponent(projectId)}/issues`, {
    method: "POST",
    json: payload,
  });
}

export function updateProjectIssue(
  projectId: string,
  issueId: string,
  payload: { done?: boolean; title?: string; notes?: string; project_id?: string; done_when?: string[] },
): Promise<{ issue: ProjectIssue }> {
  return api(`/projects/${encodeURIComponent(projectId)}/issues/${encodeURIComponent(issueId)}`, {
    method: "PATCH",
    json: payload,
  });
}

export function deleteProjectIssue(projectId: string, issueId: string): Promise<{ deleted: boolean }> {
  return api(`/projects/${encodeURIComponent(projectId)}/issues/${encodeURIComponent(issueId)}`, {
    method: "DELETE",
  });
}

export function assignProjectIssue(
  projectId: string,
  issueId: string,
  payload: IssueAssignment,
): Promise<{ issue: ProjectIssue; dispatch: string }> {
  return api(`/projects/${encodeURIComponent(projectId)}/issues/${encodeURIComponent(issueId)}/assign`, {
    method: "POST",
    json: payload,
  });
}

export function commentProjectIssue(
  projectId: string,
  issueId: string,
  body: string,
): Promise<{ issue: ProjectIssue; delivered: string }> {
  return api(`/projects/${encodeURIComponent(projectId)}/issues/${encodeURIComponent(issueId)}/comment`, {
    method: "POST",
    json: { body },
  });
}

export function moveProjectSession(
  projectId: string,
  machineId: string,
  sessionId: string,
  payload: { target_project_id: string; remember_folder: boolean },
): Promise<{ moved: boolean; project_id: string; rule_added: boolean; rule_failed?: boolean }> {
  return api(
    `/projects/${encodeURIComponent(projectId)}/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/move`,
    {
      method: "POST",
      json: payload,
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
    `/projects/${encodeURIComponent(projectId)}/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/promote`,
    {
      method: "POST",
      json: payload,
    },
  );
}
