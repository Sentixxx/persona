// Typed REST client for Persona Core Hub (/api/v1/*).

const TOKEN_KEY = "persona_core_panel_token";

export function getStoredToken(): string {
  try {
    return localStorage.getItem(TOKEN_KEY) || "";
  } catch {
    return "";
  }
}

export function setStoredToken(token: string) {
  try {
    if (token) localStorage.setItem(TOKEN_KEY, token);
    else localStorage.removeItem(TOKEN_KEY);
  } catch {
    // ignore storage errors
  }
}

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
    public body?: Record<string, unknown>,
  ) {
    super(message);
  }
}

async function req<T>(path: string, opts: { method?: string; json?: unknown; token?: string } = {}): Promise<T> {
  const token = opts.token ?? getStoredToken();
  const headers: Record<string, string> = {};
  if (token) headers["Authorization"] = `Bearer ${token}`;
  if (opts.json !== undefined) headers["Content-Type"] = "application/json";

  const res = await fetch(`/api/v1${path}`, {
    method: opts.method ?? "GET",
    headers,
    body: opts.json !== undefined ? JSON.stringify(opts.json) : undefined,
  });

  const text = await res.text();
  let data: Record<string, unknown> = {};
  try {
    data = text ? JSON.parse(text) : {};
  } catch {
    data = { error: text };
  }
  if (!res.ok) {
    const msg = typeof data.error === "string" && data.error ? data.error : `HTTP ${res.status}`;
    throw new ApiError(res.status, msg, data);
  }
  return data as T;
}

// ── Wire types ──────────────────────────────────────────────────────────────

export interface HealthView {
  ok: boolean;
  version?: string;
  edition?: string;
  features?: string[];
}

export interface ExecutionSpec {
  runtime?: string;
  channel?: string;
  model?: string;
  effort?: string;
}

export type ExecutionPoolKind = "node" | "api";
export type ExecutionPoolMemberMode = "auto_matching" | "explicit";
export type ExecutionPoolSource = "explicit" | "legacy_tier" | "legacy_purpose";

export interface ExecutionPoolCandidate {
  spec?: ExecutionSpec;
  launcher?: string;
  speed?: string;
  permission_mode?: string;
}

export interface ExecutionPoolConfig {
  id: string;
  name?: string;
  description?: string;
  kind?: ExecutionPoolKind;
  member_mode?: ExecutionPoolMemberMode;
  machines?: string[];
  spec?: ExecutionSpec;
  launcher?: string;
  speed?: string;
  permission_mode?: string;
  candidates?: ExecutionPoolCandidate[];
  aliases?: string[];
  max_concurrent_tasks?: number;
  source?: ExecutionPoolSource;
  legacy_ref?: string;
  updated?: string;
}

export interface ExecutionPoolView extends ExecutionPoolConfig {
  materialized: boolean;
  ready_machines: string[];
  active_tasks: number;
  available_slots: number;
}

export interface ExecutionPoolDefaultSlots {
  chat?: string;
  background?: string;
  agent?: string;
}

export interface ExecutionPoolRevision {
  revision: number;
  at: string;
  action: string;
  pool?: string;
  ids: string[];
}

export interface ExecutionPoolCatalogView {
  revision: number;
  pools: ExecutionPoolView[];
  default_slots?: ExecutionPoolDefaultSlots;
  rollbacks: ExecutionPoolRevision[];
}

export interface TopologyZone {
  id: string;
  name?: string;
  description?: string;
  machines?: string[];
}

export interface ProjectRoute {
  id: string;
  name?: string;
  match?: string;
  zone?: string;
  machines?: string[];
  default_pool?: string;
}

export interface ExecutionTopologyView {
  revision: number;
  zones: TopologyZone[];
  project_routes: ProjectRoute[];
}

export interface CombinationReason {
  code: string;
  dimension?: string;
  text: string;
}

export interface CombinationVerdict {
  spec: ExecutionSpec;
  level: "allowed" | "notice" | "blocked";
  tier?: string;
  protocol?: string;
  wire_model?: string;
  wire_effort?: string;
  launcher?: string;
  recommended: boolean;
  reasons?: CombinationReason[];
}

export interface ExecutionPoolCandidateCheck {
  machine?: string;
  online?: boolean;
  candidate: number;
  launcher?: string;
  spec?: ExecutionSpec;
  level: "allowed" | "notice" | "blocked";
  headroom_known?: boolean;
  headroom_percent?: number;
  reason?: string;
}

export interface ExecutionPoolResolveResult {
  pool_id: string;
  pool_name?: string;
  kind: ExecutionPoolKind;
  matched_project?: string;
  allowed_machines?: string[];
  resolved_cwd?: string;
  machine?: string;
  sticky_hit?: boolean;
  candidate: number;
  of: number;
  spec: ExecutionSpec;
  launcher?: string;
  speed?: string;
  permission_mode?: string;
  reason: string;
  verdict: CombinationVerdict;
  active_tasks: number;
  max_concurrent_tasks?: number;
  saturated?: boolean;
  checks?: ExecutionPoolCandidateCheck[];
}

export interface RuntimeCapability {
  runtime: string;
  protocols?: string[];
  effort_via?: string;
  efforts?: string[];
  live_switch?: string[];
  managed?: boolean;
}

export interface ChannelEdge {
  protocol: string;
  tier: "native" | "bridged_stable" | "bridged_experimental";
  wire_model?: string;
  effort_via?: string;
}

export interface ChannelModel {
  canonical: string;
  name?: string;
  efforts?: string[];
  default_effort?: string;
  edges?: ChannelEdge[];
}

export interface ChannelSupply {
  name: string;
  display_name?: string;
  kind: "native" | "managed" | "external_shell";
  runtimes?: string[];
  endpoints?: string[];
  models?: ChannelModel[];
  aliases?: string[];
}

export interface MachineReadiness {
  machine: string;
  name?: string;
  online: boolean;
  known: boolean;
  runtimes?: string[];
  channels?: string[];
}

export interface ExecutionCatalog {
  runtimes: RuntimeCapability[];
  channels: ChannelSupply[];
  machines: MachineReadiness[];
  aliases: Array<{ launcher: string; spec: ExecutionSpec }>;
}

export interface ManagedChannelBinding {
  runtime: string;
  alias: string;
  model?: string;
  effort?: string;
}

export interface ManagedChannelConfig {
  name: string;
  display_name?: string;
  base_url: string;
  api_key?: string;
  has_key?: boolean;
  endpoints: string[];
  models?: ChannelModel[];
  bindings: ManagedChannelBinding[];
  share?: string;
  scope_machines?: string[];
}

export interface ManagedChannelCatalogView {
  revision: number;
  channels: ManagedChannelConfig[];
}

export interface MachineSummary {
  id: string;
  name?: string;
  online?: boolean;
  reachable?: boolean;
  os?: string;
  arch?: string;
  home?: string;
  version?: string;
}

export interface SessionSummary {
  session_id: string;
  machine_id: string;
  name?: string;
  title?: string;
  cwd?: string;
  agent?: string;
  launcher?: string;
  model?: string;
  state?: string;
  updated_at?: string;
}

// ── Work Tree (Project -> Issue / Direct Session -> Resource Entities) ──────

export type WorkIssueStatus = "open" | "in_progress" | "review" | "done" | "archived";
export type WorkResourceKind = "mr" | "doc" | "link" | "branch" | "note";
export type WorkTargetKind = "project" | "issue" | "session";

export interface WorkProject {
  id: string;
  name: string;
  description?: string;
  repo?: string;
  zone?: string;
  machines?: string[];
  machine_dirs?: Record<string, string>;
  default_pool?: string;
  updated?: string;
}

export interface WorkIssue {
  id: string;
  project: string;
  parent?: string;
  title: string;
  description?: string;
  status: WorkIssueStatus;
  pool?: string;
  labels?: string[];
  created?: string;
  updated?: string;
}

export interface WorkSessionLink {
  id: string;
  project?: string;
  issue?: string;
  title?: string;
  machine?: string;
  session_ref?: string;
  pool?: string;
  runtime?: string;
  model?: string;
  cwd?: string;
  state?: string;
  updated?: string;
}

export interface WorkResource {
  id: string;
  target_kind: WorkTargetKind;
  target_ref: string;
  kind: WorkResourceKind;
  title: string;
  url?: string;
  status?: string;
  summary?: string;
  updated?: string;
}

export interface WorkTreeView {
  revision: number;
  projects: WorkProject[];
  issues: WorkIssue[];
  sessions: WorkSessionLink[];
  resources: WorkResource[];
}

// ── Helpers ─────────────────────────────────────────────────────────────────

export function isNativeChannel(channel?: string): boolean {
  return Boolean(channel && channel.startsWith("native:"));
}

export function nativeRuntimeOf(channel?: string): string {
  if (!channel || !channel.startsWith("native:")) return "";
  return channel.slice("native:".length);
}

// ── API calls ───────────────────────────────────────────────────────────────

export const fetchHealth = () => req<HealthView>("/health");

export const fetchPools = (token?: string) => req<ExecutionPoolCatalogView>("/execution/pools", { token });

export const savePool = (pool: ExecutionPoolConfig, revision?: number) =>
  req<{ ok: boolean; pool: ExecutionPoolConfig; revision: number }>(`/execution/pools/${encodeURIComponent(pool.id)}`, {
    method: "PUT",
    json: { ...pool, ...(revision !== undefined ? { revision } : {}) },
  });

export const deletePool = (id: string, revision: number) =>
  req<{ ok: boolean; revision: number }>(
    `/execution/pools/${encodeURIComponent(id)}?revision=${encodeURIComponent(String(revision))}`,
    { method: "DELETE" },
  );

export const rollbackPools = (revision?: number) =>
  req<{ ok: boolean; revision: number }>("/execution/pools/rollback", {
    method: "POST",
    json: revision !== undefined ? { revision } : {},
  });

export const resolvePool = (body: {
  pool: string;
  project?: string;
  sticky_machine?: string;
  allowed_machines?: string[];
  machine_dirs?: Record<string, string>;
  spec_override?: ExecutionSpec;
}) =>
  req<ExecutionPoolResolveResult>("/execution/pools/resolve", {
    method: "POST",
    json: body,
  });

export const savePoolSlots = (slots: ExecutionPoolDefaultSlots) =>
  req<{ ok: boolean; default_slots: ExecutionPoolDefaultSlots; revision: number }>("/execution/pools/slots", {
    method: "PUT",
    json: slots,
  });

export const fetchTopology = () => req<ExecutionTopologyView>("/execution/topology");

export const saveTopology = (
  payload: { zones: TopologyZone[]; project_routes: ProjectRoute[] },
  revision?: number,
) =>
  req<{ ok: boolean; revision: number; zones: TopologyZone[]; project_routes: ProjectRoute[] }>(
    "/execution/topology",
    {
      method: "PUT",
      json: { ...payload, ...(revision !== undefined ? { revision } : {}) },
    },
  );

export const fetchCatalog = () => req<ExecutionCatalog>("/execution/catalog");

export const fetchManagedChannels = () => req<ManagedChannelCatalogView>("/execution/channels");

export const saveManagedChannel = (channel: ManagedChannelConfig, revision?: number) =>
  req<{ ok: boolean; revision: number }>(`/execution/channels/${encodeURIComponent(channel.name)}`, {
    method: "PUT",
    json: { ...channel, ...(revision !== undefined ? { revision } : {}) },
  });

export const deleteManagedChannel = (name: string, revision: number) =>
  req<{ ok: boolean; revision: number }>(
    `/execution/channels/${encodeURIComponent(name)}?revision=${encodeURIComponent(String(revision))}`,
    { method: "DELETE" },
  );

export const fetchMachines = () => req<{ machines: MachineSummary[] }>("/machines");

export const fetchSessions = () => req<{ sessions: SessionSummary[] }>("/sessions");

export const startSession = (payload: {
  machine_id: string;
  cwd: string;
  prompt?: string;
  launcher?: string;
  model?: string;
  effort?: string;
  speed?: string;
  permission_mode?: string;
}) =>
  req<Record<string, unknown>>("/sessions", {
    method: "POST",
    json: payload,
  });

export const closeSession = (machineId: string, sessionId: string) =>
  req<Record<string, unknown>>(`/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/close`, {
    method: "POST",
  });

export const fetchWorkTree = () => req<WorkTreeView>("/workboard/board");

export const saveWorkProject = (p: WorkProject) =>
  req<{ ok: boolean; project: WorkProject; revision: number }>(`/workboard/projects/${encodeURIComponent(p.id)}`, {
    method: "PUT",
    json: p,
  });

export const deleteWorkProject = (id: string) =>
  req<{ ok: boolean; revision: number }>(`/workboard/projects/${encodeURIComponent(id)}`, { method: "DELETE" });

export const saveWorkIssue = (issue: WorkIssue) =>
  req<{ ok: boolean; issue: WorkIssue; revision: number }>(`/workboard/issues/${encodeURIComponent(issue.id)}`, {
    method: "PUT",
    json: issue,
  });

export const deleteWorkIssue = (id: string) =>
  req<{ ok: boolean; revision: number }>(`/workboard/issues/${encodeURIComponent(id)}`, { method: "DELETE" });

export const saveWorkSession = (s: WorkSessionLink) =>
  req<{ ok: boolean; session: WorkSessionLink; revision: number }>(`/workboard/sessions/${encodeURIComponent(s.id)}`, {
    method: "PUT",
    json: s,
  });

export const deleteWorkSession = (id: string) =>
  req<{ ok: boolean; revision: number }>(`/workboard/sessions/${encodeURIComponent(id)}`, { method: "DELETE" });

export const aggregateWorkSessions = (body: {
  project: string;
  session_ids: string[];
  issue_id?: string;
  new_issue_id?: string;
  new_issue_title?: string;
  status?: WorkIssueStatus;
}) =>
  req<{ ok: boolean; issue: WorkIssue; sessions: WorkSessionLink[]; revision: number }>(
    "/workboard/sessions/aggregate",
    {
      method: "POST",
      json: body,
    },
  );

export const saveWorkResource = (r: WorkResource) =>
  req<{ ok: boolean; resource: WorkResource; revision: number }>(`/workboard/resources/${encodeURIComponent(r.id)}`, {
    method: "PUT",
    json: r,
  });

export const deleteWorkResource = (id: string) =>
  req<{ ok: boolean; revision: number }>(`/workboard/resources/${encodeURIComponent(id)}`, { method: "DELETE" });

export interface ExtensionSummary {
  id: string;
  name?: string;
  version?: string;
  enabled?: boolean;
  state?: string;
  source?: string;
}

export const fetchExtensions = () => req<{ extensions?: ExtensionSummary[] }>("/extensions");

export const toggleExtension = (id: string, enable: boolean) =>
  req<Record<string, unknown>>(`/extensions/${encodeURIComponent(id)}/-/enabled`, {
    method: "PUT",
    json: { enabled: enable },
  });
