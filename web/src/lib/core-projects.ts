// Core Projects API client: lightweight cross-machine workspace directory groups
// (1 primary + 0..N secondary directories per machine) with optional default execution pool,
// topology zone, instructions, and orthogonal session linkage via SessionTreeNode.project_id.
import { api, enc } from "./api";

export type ProjectDirectoryRole = "primary" | "secondary";

export interface ProjectDirectory {
  machine_id: string;
  path: string;
  role: ProjectDirectoryRole;
  label?: string;
  read_only?: boolean;
}

export interface CoreProject {
  id: string;
  name: string;
  description?: string;
  repo?: string;
  directories: ProjectDirectory[];
  default_pool?: string;
  zone?: string;
  instructions?: string;
  revision: number;
  created_at?: string;
  updated_at?: string;
}

export interface CoreProjectCatalogView {
  projects: CoreProject[];
}

export interface CoreProjectSaveRequest {
  name: string;
  description?: string;
  repo?: string;
  directories: ProjectDirectory[];
  default_pool?: string;
  zone?: string;
  instructions?: string;
  revision?: number;
}

export const listCoreProjects = () => api<CoreProjectCatalogView>("/projects");

export const getCoreProject = (id: string) => api<{ project: CoreProject }>(`/projects/${enc(id)}`);

export const saveCoreProject = (id: string, req: CoreProjectSaveRequest) =>
  api<{ ok: boolean; project: CoreProject }>(`/projects/${enc(id)}`, {
    method: "PUT",
    json: req,
  });

export const deleteCoreProject = (id: string) =>
  api<{ ok: boolean }>(`/projects/${enc(id)}`, { method: "DELETE" });

/** Derives machine_id -> primary directory path (falling back to first secondary) for pool resolution. */
export function projectMachineDirs(project: Pick<CoreProject, "directories">): Record<string, string> {
  const out: Record<string, string> = {};
  for (const d of project.directories ?? []) {
    const mid = d.machine_id.trim();
    const path = d.path.trim();
    if (!mid || !path) continue;
    if (d.role === "primary") out[mid] = path;
    else if (!(mid in out)) out[mid] = path;
  }
  return out;
}

/** Deduplicated machine IDs referenced by this project's directories. */
export function projectMachines(project: Pick<CoreProject, "directories">): string[] {
  const out: string[] = [];
  for (const d of project.directories ?? []) {
    const mid = d.machine_id.trim();
    if (mid && !out.includes(mid)) out.push(mid);
  }
  return out;
}

export type SessionWorkLocationKind = "none" | "primary" | "secondary" | "custom";

export interface SessionWorkLocation {
  kind: SessionWorkLocationKind;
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

/**
 * Describes where a project-bound Session is actually running relative to its Project's directories.
 * A Session belonging to a Project does NOT have to work inside any of the Project's directories.
 */
export function describeSessionWorkLocation(
  node: { machine_id: string; workspace?: { path?: string; base_cwd?: string } },
  project?: Pick<CoreProject, "directories"> | null,
): SessionWorkLocation {
  const actual = normPath(node.workspace?.path);
  const base = normPath(node.workspace?.base_cwd);
  const effective = actual || base;
  if (!effective) {
    return { kind: "none", label: "无目录对话" };
  }
  if (project) {
    const onMachine = (project.directories ?? []).filter((d) => d.machine_id === node.machine_id);
    for (const d of onMachine) {
      const dp = normPath(d.path);
      if (pathMatches(actual, dp) || pathMatches(base, dp)) {
        if (d.role === "primary") {
          return { kind: "primary", label: d.label ? `主目录 · ${d.label}` : "主目录", path: effective };
        }
        return { kind: "secondary", label: d.label ? `副目录 · ${d.label}` : "副目录", path: effective };
      }
    }
  }
  return { kind: "custom", label: "自定义目录", path: effective };
}

export interface ProjectLinkedSessionNode {
  machine_id: string;
  session_id: string;
  kind: "session" | "issue" | "project";
  title?: string;
  project_id?: string;
  state: "active" | "waiting" | "in_review" | "needs_you" | "completed" | "failed" | "canceled";
  workspace: {
    mode: "shared_ro" | "isolated_worktree";
    path?: string;
    base_cwd?: string;
    branch?: string;
    dirty?: boolean;
  };
  updated_at?: string;
}

export interface ProjectLinkedSessionTree {
  node: ProjectLinkedSessionNode;
  rollup: {
    total: number;
    active?: number;
    waiting?: number;
    in_review?: number;
    needs_you?: number;
    completed?: number;
  };
}

export const listProjectSessions = (projectId: string) =>
  api<{ trees: ProjectLinkedSessionTree[] }>(`/sessions/tree?project_id=${encodeURIComponent(projectId)}&limit=100`);

export const listAllProjectLinkableSessions = () =>
  api<{ trees: ProjectLinkedSessionTree[] }>("/sessions/tree?limit=100");

export const createProjectSessionRoot = (req: {
  machine_id: string;
  session_id: string;
  kind?: "session" | "issue" | "project";
  title?: string;
  project_id: string;
  workspace: {
    mode: "shared_ro" | "isolated_worktree";
    path?: string;
    base_cwd?: string;
    branch?: string;
  };
  policy?: {
    allow_write?: boolean;
    max_depth?: number;
    max_active_children?: number;
    max_tree_active?: number;
  };
}) =>
  api<{ node: ProjectLinkedSessionNode }>("/sessions/tree/roots", {
    method: "POST",
    json: req,
  });

export const setSessionProjectLink = (
  node: Pick<ProjectLinkedSessionNode, "machine_id" | "session_id" | "state">,
  projectId: string,
) =>
  api<{ node: ProjectLinkedSessionNode }>("/sessions/tree/state", {
    method: "POST",
    json: {
      machine_id: node.machine_id,
      session_id: node.session_id,
      state: node.state,
      project_id: projectId,
    },
  });
