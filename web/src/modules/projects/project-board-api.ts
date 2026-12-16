// Wire types and calls for a project's directions board (docs/assistant/projects.md, "Directions and Issue intake"):
// GET /projects/{id}/board, the /streams routes, PUT /projects/{id}/issues/{issue_id}/stream and the intake settings.
import { api } from "../../lib/api";

/** The board's four unified Issue states; the hub folds the workspace statuses into them. */
export type BoardLane = "intake" | "in_progress" | "needs_user" | "done";
export const BOARD_LANES: readonly BoardLane[] = ["needs_user", "in_progress", "intake", "done"];

export type ProjectStreamStatus = "active" | "archived";

export interface ProjectStream {
  id: string;
  project_id: string;
  name: string;
  description?: string;
  status: ProjectStreamStatus;
  sort_order: number;
  created_at: string;
  updated_at: string;
}

export interface BoardCounts {
  intake: number;
  in_progress: number;
  needs_user: number;
  done: number;
  open: number;
}

export interface BoardAgents {
  count: number;
  labels: string[];
  dormant_count?: number;
}

export interface BoardIssue {
  id: string;
  title: string;
  lane: BoardLane;
  status: string;
  stream_id?: string;
  summary?: string;
  agents: BoardAgents;
  needs_you: boolean;
  assignee_kind: string;
  stage?: string;
  pr_url?: string;
  created_at: string;
  updated_at: string;
  done_at?: string;
}

export interface BoardGroup {
  /** null for the unfiled group: Issues under no direction, or under an archived one when those are left out. */
  stream: ProjectStream | null;
  counts: BoardCounts;
  issues: BoardIssue[];
  done_hidden?: number;
}

export interface ProjectBoard {
  project: { id: string; name: string; master_direction_id?: string };
  counts: BoardCounts;
  streams: BoardGroup[];
  unfiled: BoardGroup;
  generated_at: string;
}

export interface IntakeSettings {
  disabled?: boolean;
  interval_minutes?: number;
  cooldown_minutes?: number;
  max_issues_per_wake?: number;
}

export interface IntakeSettingsResponse {
  settings: IntakeSettings;
  effective: { enabled: boolean; interval_minutes: number; cooldown_minutes: number; max_issues_per_wake: number };
}

/** One execution session behind an Issue, read on demand from the project workspace. */
export interface IssueRun {
  machine_id: string;
  session_id: string;
  title?: string;
  agent?: string;
  state?: string;
  active: boolean;
  released_at?: string;
}

const enc = encodeURIComponent;
const projectPath = (projectId: string) => `/projects/${enc(projectId)}`;

export const BOARD_DONE_LIMIT = 20;
export const BOARD_DONE_LIMIT_MAX = 200;

const EMPTY_COUNTS: BoardCounts = { intake: 0, in_progress: 0, needs_user: 0, done: 0, open: 0 };

function normalizeGroup(group: Partial<BoardGroup> | undefined): BoardGroup {
  return {
    stream: group?.stream ?? null,
    counts: { ...EMPTY_COUNTS, ...group?.counts },
    issues: (group?.issues ?? []).map((issue) => {
      const agents: Partial<BoardAgents> | undefined = issue.agents;
      return { ...issue, agents: { ...agents, count: agents?.count ?? 0, labels: agents?.labels ?? [] } };
    }),
    done_hidden: group?.done_hidden ?? 0,
  };
}

/** The board with every list and count present, so an older hub's partial answer draws as empty groups. */
export function normalizeBoard(raw: Partial<ProjectBoard>): ProjectBoard {
  return {
    project: raw.project ?? { id: "", name: "" },
    counts: { ...EMPTY_COUNTS, ...raw.counts },
    streams: (raw.streams ?? []).map(normalizeGroup),
    unfiled: normalizeGroup(raw.unfiled),
    generated_at: raw.generated_at ?? "",
  };
}

export async function getProjectBoard(
  projectId: string,
  opts: { includeArchived?: boolean; doneLimit?: number } = {},
): Promise<ProjectBoard> {
  const query = {
    include_archived: opts.includeArchived ? "1" : "0",
    done_limit: String(opts.doneLimit ?? BOARD_DONE_LIMIT),
  };
  return normalizeBoard(await api<Partial<ProjectBoard>>(`${projectPath(projectId)}/board`, { query }));
}

export async function createProjectStream(
  projectId: string,
  input: { name: string; description?: string; sort_order?: number },
): Promise<ProjectStream> {
  const res = await api<{ stream: ProjectStream }>(`${projectPath(projectId)}/streams`, { method: "POST", json: input });
  return res.stream;
}

export async function updateProjectStream(
  projectId: string,
  streamId: string,
  patch: { name?: string; description?: string; status?: ProjectStreamStatus; sort_order?: number },
): Promise<ProjectStream> {
  const res = await api<{ stream: ProjectStream }>(`${projectPath(projectId)}/streams/${enc(streamId)}`, {
    method: "PATCH",
    json: patch,
  });
  return res.stream;
}

export async function archiveProjectStream(projectId: string, streamId: string): Promise<ProjectStream> {
  const res = await api<{ stream: ProjectStream }>(`${projectPath(projectId)}/streams/${enc(streamId)}/archive`, {
    method: "POST",
  });
  return res.stream;
}

/** Files an Issue under a direction; "" files it out to the unfiled group. */
export async function setIssueStream(projectId: string, issueId: string, streamId: string): Promise<void> {
  await api(`${projectPath(projectId)}/issues/${enc(issueId)}/stream`, { method: "PUT", json: { stream_id: streamId } });
}

/** Adds an Issue with no assignee, so the project's manager picks it up on its next intake pass. */
export async function createBoardIssue(projectId: string, title: string): Promise<{ id: string }> {
  const res = await api<{ issue: { id: string } }>(`${projectPath(projectId)}/issues`, {
    method: "POST",
    json: { title, assignee_kind: "none" },
  });
  return res.issue;
}

export function getIntakeSettings(): Promise<IntakeSettingsResponse> {
  return api<IntakeSettingsResponse>("/projects/intake-settings");
}

export function saveIntakeSettings(settings: IntakeSettings): Promise<IntakeSettingsResponse> {
  return api<IntakeSettingsResponse>("/projects/intake-settings", { method: "PUT", json: settings });
}

/** The execution sessions behind each Issue of a project, dormant ones included, keyed by Issue id. */
export async function getIssueRuns(projectId: string): Promise<Record<string, IssueRun[]>> {
  const res = await api<{ issues?: { id: string; runs?: IssueRun[] }[] }>(`${projectPath(projectId)}/workspace`, {
    query: { include_dormant: "1" },
  });
  const out: Record<string, IssueRun[]> = {};
  for (const issue of res.issues ?? []) out[issue.id] = issue.runs ?? [];
  return out;
}
