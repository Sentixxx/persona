// Projects API client and pure helpers (docs/assistant/projects.md).
// Wire shapes match server/internal/assistantwire/projects.go and server/internal/assistant/projects.go.
// Loaded only from the lazy Projects chunk so nothing here enters the first screen.
import { api, enc } from "./api";
import { currentHeaders, MANAGER_HEADER, otherManager } from "./manager-choice";
import type { Route } from "./router";

export type ProjectApiOptions = Parameters<typeof api>[1];

export type ProjectStatus = "active" | "paused" | "archived" | "merged";
export type ProjectSubjectKind = "session" | "todo" | "inbox_item";
export type ProjectFilingState = "assigned" | "suggested" | "unassigned" | "held_out";
export type ProjectFilingSource =
  | "user"
  | "todo_link"
  | "parent_inherit"
  | "explicit_binding"
  | "rule"
  | "model"
  | "import";

export interface ProjectFolder {
  machine_id: string;
  pattern: string;
}

export interface ProjectSignals {
  priority?: number;
  folders?: ProjectFolder[];
  repos?: string[];
  external_refs?: string[];
  keywords?: string[];
}

export interface ProjectSpec {
  id: string;
  name: string;
  aliases?: string[];
  description?: string;
  scope?: string;
  status: ProjectStatus | string;
  merged_into?: string;
  parent_id?: string;
  master_direction_id?: string;
  default_pool?: string;
  kb_slug?: string;
  signals: ProjectSignals;
}

export interface ProjectRecord extends ProjectSpec {
  revision: number;
  created_at: string;
  updated_at: string;
}

export interface ProjectAssignment {
  candidates?: string[];
  subject_kind: ProjectSubjectKind;
  subject_id: string;
  project_id: string;
  state: ProjectFilingState | string;
  source: ProjectFilingSource | string;
  locked: boolean;
  confidence: number;
  reason?: string;
  updated_at: string;
}

export interface ProjectAssignmentPage {
  assignments: ProjectAssignment[];
  next_cursor?: string;
}

export interface MemberCounts {
  session: number;
  todo: number;
  inbox_item: number;
  total: number;
  hasMore?: boolean;
  sessionHasMore?: boolean;
  todoHasMore?: boolean;
  inboxHasMore?: boolean;
}

export interface CreateProjectInput {
  id: string;
  name: string;
  description?: string;
  scope?: string;
  status?: ProjectStatus;
  signals?: ProjectSignals;
}

export interface AssignProjectInput {
  subject_kind: ProjectSubjectKind;
  subject_id: string;
  /** Empty string files the subject as held_out ("No project"), locked by the owner. */
  project_id: string;
  reason?: string;
}

/** Reserved IDs rejected by server/internal/project/values.go ParseProjectID. */
export const RESERVED_PROJECT_IDS: ReadonlySet<string> = new Set(["general", "assignments", "unsorted"]);

const PROJECT_ID_RE = /^[a-z0-9](?:[a-z0-9_-]{0,126}[a-z0-9])?$/;

/** Matches server/internal/project/values.go ParseProjectID. */
export function isValidProjectId(raw: string): boolean {
  return raw.length > 0 && raw.length <= 128 && PROJECT_ID_RE.test(raw) && !RESERVED_PROJECT_IDS.has(raw);
}

/** Derives a URL-safe project slug from a display name, falling back cleanly for non-ASCII names. */
export function slugifyProjectName(name: string, existingIds?: ReadonlySet<string>): string {
  const ascii = name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 64)
    .replace(/-+$/, "");
  let base = ascii && !RESERVED_PROJECT_IDS.has(ascii) ? ascii : "";
  if (!base) {
    // Deterministic short base36 hash of the trimmed name so non-ASCII names still produce a clean stable slug.
    const trimmed = name.trim();
    let h = 2166136261;
    for (let i = 0; i < trimmed.length; i++) {
      h ^= trimmed.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    base = `project-${(h >>> 0).toString(36).slice(0, 6) || "1"}`;
  }
  if (!existingIds || !existingIds.has(base)) return base;
  for (let n = 2; n < 1000; n++) {
    const candidate = `${base}-${n}`;
    if (!existingIds.has(candidate) && isValidProjectId(candidate)) return candidate;
  }
  return `${base}-${Date.now().toString(36)}`;
}

/** Parses a canonical session subject_id (`["machine_id","session_id"]`). */
export function parseSessionSubjectId(subjectId: string): { mid: string; sid: string } | null {
  try {
    const parsed: unknown = JSON.parse(subjectId);
    if (
      Array.isArray(parsed) &&
      parsed.length === 2 &&
      typeof parsed[0] === "string" &&
      typeof parsed[1] === "string" &&
      parsed[0].trim() !== "" &&
      parsed[1].trim() !== ""
    ) {
      return { mid: parsed[0], sid: parsed[1] };
    }
  } catch {
    // malformed session key
  }
  return null;
}

/** App route that opens the existing view for a filed subject, preserving a non-default manager. */
export function subjectRoute(kind: ProjectSubjectKind, subjectId: string, manager?: string): Route | null {
  const owner = otherManager(manager);
  switch (kind) {
    case "session": {
      const ref = parseSessionSubjectId(subjectId);
      return ref ? { name: "session", mid: ref.mid, sid: ref.sid } : null;
    }
    case "todo":
      return subjectId ? { name: "todos", id: subjectId, ...(owner ? { manager: owner } : {}) } : null;
    case "inbox_item":
      return subjectId ? { name: "inbox", id: subjectId, ...(owner ? { manager: owner } : {}) } : null;
  }
}

export function tallyAssignments(assignments: readonly ProjectAssignment[], hasMore = false): MemberCounts {
  let session = 0;
  let todo = 0;
  let inbox_item = 0;
  for (const a of assignments) {
    if (a.subject_kind === "session") session++;
    else if (a.subject_kind === "todo") todo++;
    else if (a.subject_kind === "inbox_item") inbox_item++;
  }
  return { session, todo, inbox_item, total: session + todo + inbox_item, ...(hasMore ? { hasMore: true } : {}) };
}

export function partitionProjects(projects: readonly ProjectRecord[]): {
  active: ProjectRecord[];
  archived: ProjectRecord[];
} {
  const active: ProjectRecord[] = [];
  const archived: ProjectRecord[] = [];
  for (const p of projects) {
    if (p.status === "archived" || p.status === "merged") archived.push(p);
    else active.push(p);
  }
  return { active, archived };
}

// ── Manager API calls ────────────────────────────────────────────────

/** Scopes a Projects request to the currently selected assistant (docs/assistant/managers.md),
 *  while preserving any explicit manager header or opt-out supplied by the caller. */
function withProjectManager(opts?: ProjectApiOptions): ProjectApiOptions | undefined {
  if (opts?.skipManagerSelection) return opts;
  const scoped = currentHeaders();
  if (!scoped) return opts;
  const headers = new Headers(opts?.headers);
  if (!headers.has(MANAGER_HEADER)) {
    headers.set(MANAGER_HEADER, scoped[MANAGER_HEADER]);
  }
  return { ...opts, headers };
}

export async function listProjects(opts?: ProjectApiOptions): Promise<ProjectRecord[]> {
  const res = await api<{ projects?: ProjectRecord[] }>("/projects", withProjectManager(opts));
  return res.projects ?? [];
}

export async function getProject(id: string, opts?: ProjectApiOptions): Promise<ProjectRecord> {
  return api<ProjectRecord>(`/projects/${enc(id)}`, withProjectManager(opts));
}

export async function createProject(input: CreateProjectInput, opts?: ProjectApiOptions): Promise<ProjectRecord> {
  return api<ProjectRecord>(
    "/projects",
    withProjectManager({
      ...opts,
      method: "POST",
      json: {
        id: input.id.trim(),
        name: input.name.trim(),
        description: input.description?.trim() ?? "",
        scope: input.scope?.trim() ?? "",
        status: input.status ?? "active",
        signals: input.signals ?? {},
      },
    }),
  );
}

export async function updateProject(id: string, record: ProjectRecord, opts?: ProjectApiOptions): Promise<ProjectRecord> {
  return api<ProjectRecord>(
    `/projects/${enc(id)}`,
    withProjectManager({
      ...opts,
      method: "PUT",
      json: record,
    }),
  );
}

export async function archiveProject(id: string, revision?: number, opts?: ProjectApiOptions): Promise<ProjectRecord> {
  return api<ProjectRecord>(
    `/projects/${enc(id)}/archive`,
    withProjectManager({
      ...opts,
      method: "POST",
      json: revision !== undefined ? { revision } : {},
    }),
  );
}

function assignmentQuery(params?: { kind?: ProjectSubjectKind; cursor?: string; limit?: number }): string {
  const q = new URLSearchParams();
  if (params?.kind) q.set("kind", params.kind);
  if (params?.cursor) q.set("cursor", params.cursor);
  if (params?.limit) q.set("limit", String(params.limit));
  const s = q.toString();
  return s ? `?${s}` : "";
}

export async function listProjectMembers(
  id: string,
  params?: { kind?: ProjectSubjectKind; cursor?: string; limit?: number },
  opts?: ProjectApiOptions,
): Promise<ProjectAssignmentPage> {
  const res = await api<ProjectAssignmentPage>(
    `/projects/${enc(id)}/members${assignmentQuery(params)}`,
    withProjectManager(opts),
  );
  return { assignments: res.assignments ?? [], next_cursor: res.next_cursor };
}

/** Counts a project's members per subject kind so a large volume of one kind never masks the others. */
export async function countProjectMembers(
  id: string,
  limit = 100,
  opts?: ProjectApiOptions,
): Promise<MemberCounts> {
  const [sessions, todos, inbox] = await Promise.all([
    listProjectMembers(id, { kind: "session", limit }, opts),
    listProjectMembers(id, { kind: "todo", limit }, opts),
    listProjectMembers(id, { kind: "inbox_item", limit }, opts),
  ]);
  const sessionHasMore = Boolean(sessions.next_cursor);
  const todoHasMore = Boolean(todos.next_cursor);
  const inboxHasMore = Boolean(inbox.next_cursor);
  const session = sessions.assignments.length;
  const todo = todos.assignments.length;
  const inbox_item = inbox.assignments.length;
  return {
    session,
    todo,
    inbox_item,
    total: session + todo + inbox_item,
    hasMore: sessionHasMore || todoHasMore || inboxHasMore,
    sessionHasMore,
    todoHasMore,
    inboxHasMore,
  };
}

export async function listUnsortedAssignments(
  params?: { kind?: ProjectSubjectKind; cursor?: string; limit?: number },
  opts?: ProjectApiOptions,
): Promise<ProjectAssignmentPage> {
  const res = await api<ProjectAssignmentPage>(
    `/projects/unsorted${assignmentQuery(params)}`,
    withProjectManager(opts),
  );
  return { assignments: res.assignments ?? [], next_cursor: res.next_cursor };
}

export async function getProjectAssignment(
  subjectKind: ProjectSubjectKind,
  subjectId: string,
  opts?: ProjectApiOptions,
): Promise<ProjectAssignment> {
  const q = new URLSearchParams({ subject_kind: subjectKind, subject_id: subjectId });
  return api<ProjectAssignment>(`/projects/assignments?${q.toString()}`, withProjectManager(opts));
}

export async function assignProject(input: AssignProjectInput, opts?: ProjectApiOptions): Promise<ProjectAssignment> {
  return api<ProjectAssignment>(
    "/projects/assignments",
    withProjectManager({
      ...opts,
      method: "PUT",
      json: {
        subject_kind: input.subject_kind,
        subject_id: input.subject_id,
        project_id: input.project_id,
        ...(input.reason ? { reason: input.reason } : {}),
      },
    }),
  );
}
