// Roles API client (server/internal/roleswire/roles.go, server/internal/modules/roles/routes.go). Wire shapes match
// roleswire.RoleSpec / RoleRecord; every route is owner-only on the hub.
import { api, ApiError, enc, errorText } from "../../lib/api";
import { itemHeaders } from "../../lib/manager-choice";

export type RoleResidency = "resident" | "on_demand";
export type RoleStatus = "active" | "paused" | "archived";
export type RoleArchetype = "lead" | "specialist" | "reviewer" | "worker";
export type RoleWorkspaceMode = "shared_ro" | "isolated_worktree";

export interface RoleLaunchSettings {
  pool_id?: string;
  machine_id?: string;
  cwd?: string;
  launcher?: string;
  model?: string;
  effort?: string;
}

export interface RoleCapabilities {
  can_spawn: boolean;
  can_delegate: boolean;
  allow_write: boolean;
  allow_outbound: boolean;
  max_active_children: number;
}

export interface RoleSpec {
  scope_kind: string;
  scope_id: string;
  slug: string;
  name: string;
  description?: string;
  charter?: string;
  archetype?: string;
  residency: RoleResidency;
  status: RoleStatus;
  max_instances?: number;
  rulebook_slugs?: string[];
  skills?: string[];
  mcp_servers?: string[];
  launch_settings?: RoleLaunchSettings;
  workspace_mode?: string;
  policy_ceiling?: Record<string, unknown>;
  capabilities: RoleCapabilities;
  /** The id of the role this one reports to, or the anchor a root role hangs from. */
  reports_to?: string;
  /** Optional list of role IDs visible to this role (empty = default visibility). */
  visible_roles?: string[];
  space_id?: string;
  locked_root?: boolean;
}

export interface RoleRecord {
  id: string;
  spec: RoleSpec;
  bound_session_key?: string;
  bound_machine_id?: string;
  bound_session_id?: string;
  /** running, hibernated, not_started or offline. */
  runtime_state?: string;
  revision: number;
  created_at: string;
  updated_at: string;
}

export interface RoleEdge {
  id: string;
  src: string;
  dst: string;
  kind: string;
}

export interface RoleTopology {
  nodes: RoleRecord[];
  edges: RoleEdge[];
  spaces: { id: string; scope_kind: string; scope_id: string; name: string; topology: string; coordinator_role_id?: string }[];
}

/** Request options naming the manager whose roles these are (a Project Detail slot passes the project's manager); none for the default. */
function managerInit(manager?: string): { headers?: Record<string, string> } {
  const headers = itemHeaders(manager);
  return headers ? { headers } : {};
}

/** The hub's own words for a failure (`detail`, `message` or `error` in its answer) before the generic text. */
export function roleErrorText(err: unknown): string {
  if (err instanceof ApiError) {
    for (const key of ["detail", "message", "error"]) {
      const v = err.body?.[key];
      if (typeof v === "string" && v.trim()) return v.trim();
    }
  }
  return errorText(err);
}

const rolePath = (scopeID: string, slug: string) => `/roles/${enc(scopeID)}/${enc(slug)}`;

function scopeQuery(scopeID?: string, scopeKind?: string): string {
  const q = new URLSearchParams();
  if (scopeKind) q.set("scope_kind", scopeKind);
  if (scopeID) q.set("scope_id", scopeID);
  const s = q.toString();
  return s ? `?${s}` : "";
}

/** Roles of one scope, or every scope with no arguments (GET /api/v1/roles). */
export async function listRoles(scopeID?: string, scopeKind?: string, manager?: string): Promise<RoleRecord[]> {
  const res = await api<RoleRecord[] | null>(`/roles${scopeQuery(scopeID, scopeKind)}`, managerInit(manager));
  return Array.isArray(res) ? res : [];
}

export function createRole(spec: RoleSpec, manager?: string): Promise<RoleRecord> {
  return api<RoleRecord>("/roles", { method: "POST", json: spec, ...managerInit(manager) });
}

/** Saves an edit; `expectedRevision` is the revision the editor loaded, so the hub refuses (409) a stale write. */
export function updateRole(scopeID: string, slug: string, spec: RoleSpec, manager?: string, expectedRevision?: number): Promise<RoleRecord> {
  const json = expectedRevision === undefined ? spec : { ...spec, expected_revision: expectedRevision };
  return api<RoleRecord>(rolePath(scopeID, slug), { method: "PUT", json, ...managerInit(manager) });
}

/** Archives the role (DELETE keeps its history; the hub refuses a locked root). */
export function deleteRole(scopeID: string, slug: string, manager?: string): Promise<RoleRecord> {
  return api<RoleRecord>(rolePath(scopeID, slug), { method: "DELETE", ...managerInit(manager) });
}

/** Starts or resumes the role's bound conversation. */
export function openRole(scopeID: string, slug: string, manager?: string): Promise<RoleRecord> {
  return api<RoleRecord>(`${rolePath(scopeID, slug)}/open`, { method: "POST", ...managerInit(manager) });
}

export function messageRole(scopeID: string, slug: string, text: string, manager?: string): Promise<RoleRecord> {
  return api<RoleRecord>(`${rolePath(scopeID, slug)}/message`, { method: "POST", json: { text }, ...managerInit(manager) });
}

export async function getRoleTopology(scopeID?: string, scopeKind?: string, manager?: string): Promise<RoleTopology> {
  const res = await api<Partial<RoleTopology> | null>(`/roles/topology${scopeQuery(scopeID, scopeKind)}`, managerInit(manager));
  return { nodes: res?.nodes ?? [], edges: res?.edges ?? [], spaces: res?.spaces ?? [] };
}
