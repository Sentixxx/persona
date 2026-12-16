// Wire types and calls for a project's Issue board (docs/assistant/projects.md, "Issue board and intake"):
// GET /projects/{id}/board, Issue creation and the intake settings.
import { api } from "../../lib/api";

/** The board's four unified Issue states; the hub folds the workspace statuses into them. */
export type BoardLane = "intake" | "in_progress" | "needs_user" | "done";
export const BOARD_LANES: readonly BoardLane[] = ["needs_user", "in_progress", "intake", "done"];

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

export interface ProjectBoard {
  project: { id: string; name: string; master_direction_id?: string };
  counts: BoardCounts;
  issues: BoardIssue[];
  /** How many delivered Issues were left out past the done limit; the counts include them. */
  done_hidden?: number;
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

/** The board with every list and count present, so an older hub's partial answer draws as an empty board. */
export function normalizeBoard(raw: Partial<ProjectBoard>): ProjectBoard {
  return {
    project: raw.project ?? { id: "", name: "" },
    counts: { ...EMPTY_COUNTS, ...raw.counts },
    issues: (raw.issues ?? []).map((issue) => {
      const agents: Partial<BoardAgents> | undefined = issue.agents;
      return { ...issue, agents: { ...agents, count: agents?.count ?? 0, labels: agents?.labels ?? [] } };
    }),
    done_hidden: raw.done_hidden ?? 0,
    generated_at: raw.generated_at ?? "",
  };
}

export async function getProjectBoard(projectId: string, opts: { doneLimit?: number } = {}): Promise<ProjectBoard> {
  const query = { done_limit: String(opts.doneLimit ?? BOARD_DONE_LIMIT) };
  return normalizeBoard(await api<Partial<ProjectBoard>>(`${projectPath(projectId)}/board`, { query }));
}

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
