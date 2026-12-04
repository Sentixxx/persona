// Projects API client and pure helpers (docs/assistant/projects.md).
// Wire shapes match server/internal/assistantwire/projects.go, project_rules.go, and server/internal/assistant/projects*.go.
// Loaded only from the lazy Projects chunk so nothing here enters the first screen.
import { t } from "../i18n";
import { api, ApiError, enc, errorText } from "./api";
import { currentHeaders, MANAGER_HEADER, otherManager } from "./manager-choice";
import { conversationPage } from "./conversation-page";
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
  manager_settings?: LeaderSettings;
  escalation_targets?: string[];
  kb_slug?: string;
  signals: ProjectSignals;
}

/** Where and on what a leader runs: its execution pool (none: the assistant's supervisor pool, then its main chat
 *  pool, then the supervisor's model settings), an optional computer pin and the working directory. */
export interface LeaderSettings {
  pool_id?: string;
  machine_id?: string;
  cwd?: string;
  /** Read only: what a leader saved before pools. Still honored; the server keeps it while the pool stays as it was
   *  and never takes it from a save. */
  launcher?: string;
  model?: string;
  effort?: string;
}

export interface UnsortedLeader {
  manager?: ProjectManager;
  manager_settings?: LeaderSettings;
}

export type ProjectManagerState = "running" | "hibernated" | "not_started" | "needs_device" | "offline";

export interface ProjectManager {
  direction_id?: string;
  name?: string;
  machine_id?: string;
  session_id?: string;
  state: ProjectManagerState | string;
}

export interface ProjectManagerOpenResponse {
  direction_id?: string;
  name?: string;
  machine_id?: string;
  session_id?: string;
  state?: ProjectManagerState | string;
  manager?: ProjectManager;
}

export interface ProjectRecord extends ProjectSpec {
  node_key?: string;
  manager_session_id?: string;
  manager?: ProjectManager;
  revision: number;
  created_at: string;
  updated_at: string;
}

export interface ExternalRef {
  kind: string;
  account?: string;
  id: string;
  scope?: string;
}

export interface ProjectRuleConditions {
  folders?: ProjectFolder[];
  repos?: string[];
  keywords?: string[];
  channels?: string[];
  channel_refs?: ExternalRef[];
}

export interface ProjectRuleSpec {
  enabled: boolean;
  subject_kinds: ProjectSubjectKind[];
  conditions: ProjectRuleConditions;
  node_key?: string;
  project_id: string;
  note?: string;
}

export interface ProjectRuleInput {
  enabled?: boolean;
  subject_kinds: ProjectSubjectKind[];
  conditions: ProjectRuleConditions;
  node_key?: string;
  project_id: string;
  note?: string;
  priority?: number;
}

export interface ProjectRule extends ProjectRuleSpec {
  id: string;
  priority: number;
  created_at: string;
  updated_at: string;
}

export interface ProjectRuleset {
  revision: number;
  rules: ProjectRule[];
}

export interface ProjectRuleOrder {
  revision: number;
  ids: string[];
}

export interface ProjectRuleAttributes {
  kind: ProjectSubjectKind;
  machine_id?: string;
  folder?: string;
  repos?: string[];
  title?: string;
  summary?: string;
  channels?: string[];
  channel_refs?: ExternalRef[];
}

export interface ProjectRuleTestInput {
  subject_kind?: ProjectSubjectKind;
  subject_id?: string;
  attributes?: ProjectRuleAttributes;
}

export interface ProjectRuleEvaluation {
  rule_id: string;
  matched: boolean;
  reason: string;
  message: string;
  conditions?: string[];
}

export interface ProjectEffective {
  project_id: string;
  node_key?: string;
  path: string;
}

export interface ProjectRuleTestResult {
  locked: boolean;
  matched_rule: ProjectRule | null;
  evaluated: ProjectRuleEvaluation[];
  effective_project: ProjectEffective | null;
}

export interface ProjectRuleWarning {
  rule_id: string;
  reason: string;
  message: string;
  shadowed_by?: string;
}

export interface ProjectTodoSession {
  machine_id: string;
  session_id: string;
  title?: string;
  state?: string;
  live_state?: string;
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
  suggestion_actions?: boolean;
  reason?: string;
  updated_at: string;
  title?: string;
  todo_done?: boolean;
  sessions?: ProjectTodoSession[];
  older?: boolean;
  children?: ProjectAssignment[];
}

export interface ProjectSortMove {
  subject_kind: ProjectSubjectKind;
  subject_id: string;
  title?: string;
  from: string;
  to: string;
  rule_id?: string;
  reason: "matched_rule" | "no_match";
}

export interface ProjectSortResult {
  scanned: number;
  moved: number;
  moves: ProjectSortMove[];
}

export interface ProjectAssignmentPage extends UnsortedLeader {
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
  default_pool?: string;
  escalation_targets?: string[];
  signals?: ProjectSignals;
}

export interface ProjectRoutingOptions {
  nodePools: { id: string; name: string }[];
  assistants: { id: string; name: string; is_main?: boolean }[];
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

/** Extracts manager metadata from POST /projects/{id}/manager/open (supports flat or nested `manager`). */
export function extractOpenedManager(res: ProjectManagerOpenResponse, fallback?: ProjectManager): ProjectManager {
  const src = res.manager ?? res;
  return {
    direction_id: src.direction_id ?? fallback?.direction_id,
    name: src.name ?? fallback?.name,
    machine_id: src.machine_id ?? fallback?.machine_id,
    session_id: src.session_id ?? fallback?.session_id,
    state: src.state ?? fallback?.state ?? "running",
  };
}

/** Resolves the in-app route for a project's bound manager session or direction. */
export function projectManagerRoute(
  manager: Pick<ProjectManager, "machine_id" | "session_id" | "direction_id">,
  ownerManager?: string,
): Route | null {
  const owner = otherManager(ownerManager);
  if (manager.machine_id && manager.session_id) {
    // A project manager is an Assistant leader conversation: it opens on the Persona page, not an agent's /s/ page.
    return conversationPage(manager.session_id, manager.machine_id, ownerManager, undefined, true);
  }
  const sid = manager.direction_id || manager.session_id;
  if (sid) {
    return { name: "persona", sid, ...(owner ? { manager: owner } : {}) };
  }
  return null;
}

/** Whether an API failure indicates a stale ruleset/project revision conflict (HTTP 409). */
export function isStaleRevisionError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 409;
}

const RULE_ERROR_CODE_KEYS: Record<string, string> = {
  "project.rule_conditions_required": "projects.rule_err_conditions_required",
  "project.rule_kinds_required": "projects.rule_err_kinds_required",
  "project.invalid_folder_pattern": "projects.rule_err_invalid_folder",
  "project.link_target_missing": "projects.rule_err_target_missing",
  "project.rule_priority_conflict": "projects.rule_err_priority_conflict",
  "project.invalid_rule": "projects.rule_err_invalid",
  "project.invalid_rule_order": "projects.rule_err_invalid_order",
  "project.invalid_subject": "projects.rule_err_invalid_subject",
};

/** Maps server rule validation errors to a specific inline message while preserving explicit server wording. */
export function ruleValidationMessage(err: unknown): string {
  if (err instanceof ApiError) {
    const userMessage = typeof err.body.user_message === "string" ? err.body.user_message.trim() : "";
    if (userMessage) return userMessage;
    const mapped = err.code ? RULE_ERROR_CODE_KEYS[err.code] : undefined;
    if (mapped) return t(mapped);
  }
  return errorText(err);
}

/** Moves a rule from `fromIndex` to `toIndex`, returning a new ordered list. */
export function moveRuleInList(rules: readonly ProjectRule[], fromIndex: number, toIndex: number): ProjectRule[] {
  if (
    fromIndex < 0 ||
    toIndex < 0 ||
    fromIndex >= rules.length ||
    toIndex >= rules.length ||
    fromIndex === toIndex
  ) {
    return [...rules];
  }
  const next = [...rules];
  const [item] = next.splice(fromIndex, 1);
  next.splice(toIndex, 0, item);
  return next;
}

export function formatExternalRef(ref: ExternalRef): string {
  return `${ref.kind}:${ref.id}`;
}

export function formatChannelList(conditions: ProjectRuleConditions): string[] {
  return [
    ...(conditions.channels ?? []),
    ...(conditions.channel_refs ?? []).map(formatExternalRef),
  ].filter((v) => v.trim() !== "");
}

/** Builds a readable one-line summary of a rule's conditions (e.g. "on macbook under ~/code/persona, repo github.com/x/y"). */
export function formatRuleSummary(
  conditions: ProjectRuleConditions,
  machineName?: (machineId: string) => string,
): string {
  const parts: string[] = [];
  const orSep = t("projects.rule_summary_or");

  const folders = (conditions.folders ?? []).filter((f) => f.pattern.trim() !== "");
  if (folders.length > 0) {
    const formatted = folders.map((f) => {
      const mid = f.machine_id?.trim() || "*";
      if (mid === "*") return t("projects.rule_summary_folder_any", { pattern: f.pattern });
      const label = machineName ? machineName(mid) : mid;
      return t("projects.rule_summary_folder_machine", { machine: label || mid, pattern: f.pattern });
    });
    parts.push(formatted.join(orSep));
  }

  const repos = (conditions.repos ?? []).filter((r) => r.trim() !== "");
  if (repos.length > 0) {
    parts.push(t("projects.rule_summary_repo", { repos: repos.join(orSep) }));
  }

  const keywords = (conditions.keywords ?? []).filter((k) => k.trim() !== "");
  if (keywords.length > 0) {
    parts.push(t("projects.rule_summary_keywords", { keywords: keywords.join(orSep) }));
  }

  const channels = formatChannelList(conditions);
  if (channels.length > 0) {
    parts.push(t("projects.rule_summary_channel", { channels: channels.join(orSep) }));
  }

  return parts.length > 0 ? parts.join(t("projects.rule_summary_sep")) : t("projects.rule_summary_empty");
}

/** Returns rules targeting a project along with their 1-based global priority position. */
export function rulesForProject(
  rules: readonly ProjectRule[],
  project: Pick<ProjectRecord, "id" | "node_key">,
): { rule: ProjectRule; position: number }[] {
  const out: { rule: ProjectRule; position: number }[] = [];
  for (let i = 0; i < rules.length; i++) {
    const rule = rules[i];
    if (rule.project_id === project.id || (project.node_key && rule.node_key && rule.node_key === project.node_key)) {
      out.push({ rule, position: i + 1 });
    }
  }
  return out;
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
        ...(input.default_pool !== undefined ? { default_pool: input.default_pool.trim() } : {}),
        ...(input.escalation_targets !== undefined ? { escalation_targets: input.escalation_targets } : {}),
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
  return { ...res, assignments: res.assignments ?? [] };
}

export async function updateUnsortedLeaderSettings(settings: LeaderSettings): Promise<UnsortedLeader> {
  return api<UnsortedLeader>(
    "/projects/unsorted",
    withProjectManager({ method: "PUT", json: { manager_settings: settings } }),
  );
}

export async function sortAllProjects(dryRun: boolean, opts?: ProjectApiOptions): Promise<ProjectSortResult> {
  return api<ProjectSortResult>(
    "/projects/sort-all",
    withProjectManager({ ...opts, method: "POST", json: { dry_run: dryRun } }),
  );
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

export async function resolveProjectSuggestion(
  assignment: ProjectAssignment,
  action: "confirm" | "dismiss",
): Promise<ProjectAssignment> {
  const path = `/projects/suggestions/${enc(assignment.subject_kind)}/${enc(assignment.subject_id)}/${action}`;
  return api<ProjectAssignment>(path, withProjectManager({
    method: "POST",
    json: { project_id: assignment.project_id, updated_at: assignment.updated_at },
  }));
}

/** Starts or resumes a project's bound manager on demand (POST /api/v1/projects/{id}/manager/open). */
export async function openProjectManager(id: string, opts?: ProjectApiOptions): Promise<ProjectManagerOpenResponse> {
  return api<ProjectManagerOpenResponse>(
    `/projects/${enc(id)}/manager/open`,
    withProjectManager({
      ...opts,
      method: "POST",
    }),
  );
}

// ── Project Rules API calls ──────────────────────────────────────────

function normalizeRuleset(res: Partial<ProjectRuleset> | null | undefined): ProjectRuleset {
  return {
    revision: typeof res?.revision === "number" ? res.revision : 0,
    rules: Array.isArray(res?.rules) ? res.rules : [],
  };
}

export async function listProjectRules(opts?: ProjectApiOptions): Promise<ProjectRuleset> {
  const res = await api<ProjectRuleset>("/project-rules", withProjectManager(opts));
  return normalizeRuleset(res);
}

export async function createProjectRule(input: ProjectRuleInput, opts?: ProjectApiOptions): Promise<ProjectRuleset> {
  const res = await api<ProjectRuleset>(
    "/project-rules",
    withProjectManager({
      ...opts,
      method: "POST",
      json: input,
    }),
  );
  return normalizeRuleset(res);
}

export async function updateProjectRule(
  id: string,
  input: ProjectRuleInput,
  opts?: ProjectApiOptions,
): Promise<ProjectRuleset> {
  const res = await api<ProjectRuleset>(
    `/project-rules/${enc(id)}`,
    withProjectManager({
      ...opts,
      method: "PUT",
      json: input,
    }),
  );
  return normalizeRuleset(res);
}

export async function deleteProjectRule(id: string, opts?: ProjectApiOptions): Promise<ProjectRuleset> {
  const res = await api<ProjectRuleset>(
    `/project-rules/${enc(id)}`,
    withProjectManager({
      ...opts,
      method: "DELETE",
    }),
  );
  return normalizeRuleset(res);
}

export async function reorderProjectRules(order: ProjectRuleOrder, opts?: ProjectApiOptions): Promise<ProjectRuleset> {
  const res = await api<ProjectRuleset>(
    "/project-rules/order",
    withProjectManager({
      ...opts,
      method: "PUT",
      json: order,
    }),
  );
  return normalizeRuleset(res);
}

export async function testProjectRules(
  input: ProjectRuleTestInput,
  opts?: ProjectApiOptions,
): Promise<ProjectRuleTestResult> {
  const res = await api<ProjectRuleTestResult>(
    "/project-rules/test",
    withProjectManager({
      ...opts,
      method: "POST",
      json: input,
    }),
  );
  return {
    locked: Boolean(res.locked),
    matched_rule: res.matched_rule ?? null,
    evaluated: Array.isArray(res.evaluated) ? res.evaluated : [],
    effective_project: res.effective_project ?? null,
  };
}

export async function listProjectRuleConflicts(opts?: ProjectApiOptions): Promise<ProjectRuleWarning[]> {
  const res = await api<{ warnings?: ProjectRuleWarning[] }>("/project-rules/conflicts", withProjectManager(opts));
  return Array.isArray(res?.warnings) ? res.warnings : [];
}

/** Best-effort lookup of node execution pools and assistants for Project pool/escalation fields. */
export async function listProjectRoutingOptions(opts?: ProjectApiOptions): Promise<ProjectRoutingOptions> {
  try {
    const res = await api<{
      node_pools?: { id: string; name: string }[];
      assistants?: { id: string; name: string; is_main?: boolean }[];
    }>("/assistant/routing", withProjectManager(opts));
    return {
      nodePools: Array.isArray(res?.node_pools) ? res.node_pools : [],
      assistants: Array.isArray(res?.assistants) ? res.assistants : [],
    };
  } catch {
    return { nodePools: [], assistants: [] };
  }
}

/** Sends a message to a project's manager conversation, starting/resuming it if needed. */
export async function sendProjectMessage(
  id: string,
  text: string,
  clientMsgId?: string,
  opts?: ProjectApiOptions,
): Promise<void> {
  await api(
    `/projects/${enc(id)}/messages`,
    withProjectManager({
      ...opts,
      method: "POST",
      json: {
        text,
        client_msg_id: clientMsgId || `proj-dispatch-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`,
      },
    }),
  );
}

/** Binds a session-tree node to a to-do via PUT /api/v1/sessions/tree/config (writes task_links). */
export async function bindProjectSessionTodo(
  machineId: string,
  sessionId: string,
  todoId: string,
  opts?: ProjectApiOptions,
): Promise<void> {
  await api(
    "/sessions/tree/config",
    withProjectManager({
      ...opts,
      method: "PUT",
      json: {
        machine_id: machineId,
        session_id: sessionId,
        todo_id: todoId,
      },
    }),
  );
}
