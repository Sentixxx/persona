// Execution pools, device topology zones, and peer entity links client (docs/assistant/execution-pools.md):
// reads and saves the pools the owner saved with optimistic revision checking, manages pure topology zones,
// resolves pool targets (including per-machine directory translation), and reads/writes peer entity links.
import { api, enc } from "./api";
import { MANAGER_HEADER } from "./manager-choice";
import type { CombinationLevel, CombinationVerdict, ExecutionSpec } from "./execution";
import type { ModelProvider, ModelPurpose } from "./model-config";

export type ExecutionPoolKind = "node" | "api";
export type ExecutionPoolMemberMode = "auto_matching" | "explicit";
export type ExecutionPoolSource = "explicit";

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
  ready_machines: string[];
  active_tasks: number;
  available_slots: number;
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
  rollbacks: ExecutionPoolRevision[];
}

export interface ExecutionPoolResolveRequest {
  pool: string;
  project?: string;
  sticky_machine?: string;
  allowed_machines?: string[];
  machine_dirs?: Record<string, string>;
  spec_override?: ExecutionSpec;
}

export interface ExecutionPoolCandidateCheck {
  machine?: string;
  online?: boolean;
  candidate: number;
  launcher?: string;
  spec?: ExecutionSpec;
  level: CombinationLevel;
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

export type ResourceEntityKind = "pr" | "issue" | "doc" | "branch" | "commit" | "link" | "note";
/** Where the resource stands in its own system; the hub refuses any other value (proto.ResourceEntityStatus). */
export type ResourceEntityStatus = "open" | "draft" | "merged" | "closed" | "done";
export type EntityLinkRelation = "parent" | "produced" | "references" | "fixes" | "continues" | "relates";

export interface ResourceEntity {
  id: string;
  kind: ResourceEntityKind;
  uri?: string;
  title: string;
  status?: ResourceEntityStatus;
  summary?: string;
  updated?: string;
}

export interface EntityLink {
  id: string;
  from: string;
  to: string;
  relation: EntityLinkRelation;
  note?: string;
  created?: string;
  updated?: string;
}

export interface EntityLinkInput {
  id?: string;
  peer: string;
  direction?: "to" | "from";
  relation?: EntityLinkRelation;
  note?: string;
}

export interface EntityResourcesView {
  revision: number;
  resources: ResourceEntity[];
}

export interface EntityLinksView {
  revision: number;
  links: EntityLink[];
  resources: ResourceEntity[];
}

const notifyPoolsChanged = () => {
  if (typeof window !== "undefined") {
    window.dispatchEvent(new CustomEvent("persona:execution-pools-changed"));
  }
};

export const executionPools = () => api<ExecutionPoolCatalogView>("/execution/pools");

export const saveExecutionPool = (pool: ExecutionPoolConfig, revision?: number) =>
  api<{ ok: boolean; pool: ExecutionPoolConfig; revision: number }>(`/execution/pools/${enc(pool.id)}`, {
    method: "PUT",
    json: { ...pool, ...(revision !== undefined ? { revision } : {}) },
  }).then((res) => {
    notifyPoolsChanged();
    return res;
  });

export const deleteExecutionPool = (id: string, revision: number) =>
  api<{ ok: boolean; revision: number }>(`/execution/pools/${enc(id)}?revision=${encodeURIComponent(String(revision))}`, {
    method: "DELETE",
  }).then((res) => {
    notifyPoolsChanged();
    return res;
  });

export const rollbackExecutionPools = (revision?: number) =>
  api<{ ok: boolean; revision: number }>("/execution/pools/rollback", {
    method: "POST",
    json: revision !== undefined ? { revision } : {},
  }).then((res) => {
    notifyPoolsChanged();
    return res;
  });

export const resolveExecutionPool = (req: ExecutionPoolResolveRequest) =>
  api<ExecutionPoolResolveResult>("/execution/pools/resolve", {
    method: "POST",
    json: req,
  });

export const executionTopology = () => api<ExecutionTopologyView>("/execution/topology");

export const saveExecutionTopology = (
  payload: { zones: TopologyZone[]; project_routes?: ProjectRoute[] },
  revision?: number,
) =>
  api<{ ok: boolean; revision: number; zones: TopologyZone[]; project_routes: ProjectRoute[] }>("/execution/topology", {
    method: "PUT",
    json: { ...payload, ...(revision !== undefined ? { revision } : {}) },
  });

export const entityResources = (params?: { kind?: string; uri?: string; q?: string }) => {
  const sp = new URLSearchParams();
  if (params?.kind) sp.set("kind", params.kind);
  if (params?.uri) sp.set("uri", params.uri);
  if (params?.q) sp.set("q", params.q);
  const qs = sp.toString();
  return api<EntityResourcesView>(`/entities/resources${qs ? `?${qs}` : ""}`);
};

export const saveEntityResource = (r: ResourceEntity) =>
  api<{ ok: boolean; resource: ResourceEntity; revision: number }>(`/entities/resources/${enc(r.id)}`, {
    method: "PUT",
    json: r,
  });

export const deleteEntityResource = (id: string) =>
  api<{ ok: boolean; revision: number }>(`/entities/resources/${enc(id)}`, { method: "DELETE" });

export const entityLinks = (params?: { node?: string; from?: string; to?: string; relation?: string }) => {
  const sp = new URLSearchParams();
  if (params?.node) sp.set("node", params.node);
  if (params?.from) sp.set("from", params.from);
  if (params?.to) sp.set("to", params.to);
  if (params?.relation) sp.set("relation", params.relation);
  const qs = sp.toString();
  return api<EntityLinksView>(`/entities/links${qs ? `?${qs}` : ""}`);
};

export const saveEntityLink = (l: EntityLink) =>
  api<{ ok: boolean; link: EntityLink; revision: number }>(`/entities/links/${enc(l.id)}`, {
    method: "PUT",
    json: l,
  });

export const deleteEntityLink = (id: string) =>
  api<{ ok: boolean; revision: number }>(`/entities/links/${enc(id)}`, { method: "DELETE" });

// ── Purpose ↔ Pool Kind Compatibility & Binding Helpers ──────────────────

export interface ExecutionPoolSlotSpec {
  key: "chat" | "agent" | "triage" | "supervise" | "naming";
  /** i18n keys of the slot's name, what it is for and (when it follows another slot) its unset option. */
  labelKey: string;
  hintKey: string;
  inheritKey?: string;
  /** The model-config purposes the slot covers; the first is the one whose record stores the slot's pool. */
  purposeIds: readonly string[];
  requiredKind: ExecutionPoolKind;
  /** Where the pool reference lives: a purpose's model-config record, or session routing's triage/naming pool. */
  store: "purpose" | "triage" | "naming";
}

/** Core default capability bindings shown in compact top bars and L1 assistant settings. The slots store a pool
 *  reference the server resolves at every start (docs/assistant/execution-pools.md "Assistant purposes"). */
export const PRIMARY_POOL_SLOTS: readonly ExecutionPoolSlotSpec[] = [
  { key: "chat", labelKey: "execution.pool_slot_chat", hintKey: "execution.pool_slot_chat_hint", purposeIds: ["assistant.main", "assistant"], requiredKind: "node", store: "purpose" },
  { key: "agent", labelKey: "execution.pool_slot_agent", hintKey: "execution.pool_slot_agent_hint", purposeIds: ["agent.new"], requiredKind: "node", store: "purpose" },
  { key: "triage", labelKey: "execution.pool_slot_triage", hintKey: "execution.pool_slot_triage_hint", purposeIds: ["inbox.triage", "agent.delegate"], requiredKind: "api", store: "triage" },
];

/** Secondary slot placed alongside Supervision settings (and under "More" in Pools studio). */
export const SUPERVISE_POOL_SLOT: ExecutionPoolSlotSpec = {
  key: "supervise",
  labelKey: "execution.pool_slot_supervise",
  hintKey: "execution.pool_slot_supervise_hint",
  inheritKey: "execution.pool_slot_supervise_inherit",
  purposeIds: ["assistant.supervise"],
  requiredKind: "node",
  store: "purpose",
};

/** Secondary slot for automatic session naming (pure API pool; unset follows triage). */
export const NAMING_POOL_SLOT: ExecutionPoolSlotSpec = {
  key: "naming",
  labelKey: "execution.pool_slot_naming",
  hintKey: "execution.pool_slot_naming_hint",
  inheritKey: "execution.pool_slot_naming_inherit",
  purposeIds: [],
  requiredKind: "api",
  store: "naming",
};

export const EXECUTION_POOL_SLOTS: readonly ExecutionPoolSlotSpec[] = [
  ...PRIMARY_POOL_SLOTS,
  SUPERVISE_POOL_SLOT,
  NAMING_POOL_SLOT,
];

/** The pool a slot names ("" none): the slot purpose's stored reference, or session routing's triage/naming pool. */
export function slotPoolId(
  slot: ExecutionPoolSlotSpec,
  purposes: readonly ModelPurpose[],
  triagePoolId?: string,
  namingPoolId?: string,
): string {
  if (slot.store === "naming") return namingPoolId ?? "";
  if (slot.store === "triage") return triagePoolId ?? purposes.find((p) => p.id === slot.purposeIds[0])?.pool ?? "";
  return purposes.find((p) => p.id === slot.purposeIds[0])?.pool ?? "";
}

/** The session routing preferences body the routing PUT takes, updating one routing pool field while preserving the rest. */
async function saveRoutingPool(field: "triage_pool_id" | "naming_pool_id", poolId: string, manager?: string): Promise<void> {
  const path = manager ? `/assistant/routing?manager=${enc(manager)}` : "/assistant/routing";
  const { config } = await api<{ config: Record<string, unknown> }>(path);
  const keep = [
    "enabled",
    "hide_routed_from_main",
    "auto_triage",
    "kb_project_fallback",
    "triage_pool_id",
    "naming_pool_id",
    "project_model_sort",
    "triage_prompt",
    "general_master_id",
    "general_escalations",
    "task_assignments",
    "master_escalations",
  ] as const;
  const body: Record<string, unknown> = {};
  for (const k of keep) if (config[k] !== undefined) body[k] = config[k];
  body[field] = poolId;
  await api(path, { method: "PUT", body: JSON.stringify(body) });
}

/** Saves a slot's pool reference ("" clears it): the purpose keeps its own model settings as the fallback. */
export async function saveSlotPool(
  slot: ExecutionPoolSlotSpec,
  poolId: string,
  purposes: readonly ModelPurpose[],
  manager?: string,
): Promise<void> {
  if (slot.store === "triage") {
    await saveRoutingPool("triage_pool_id", poolId, manager);
    return;
  }
  if (slot.store === "naming") {
    await saveRoutingPool("naming_pool_id", poolId, manager);
    return;
  }
  const purpose = purposes.find((p) => p.id === slot.purposeIds[0]);
  if (!purpose) throw new Error(slot.purposeIds[0]);
  await api(`/model-config/purposes/${enc(purpose.id)}`, {
    method: "PATCH",
    json: { revision: purpose.revision, pool: poolId || null },
    headers: manager ? { [MANAGER_HEADER]: manager } : undefined,
  });
}

export interface SlotBindingTarget {
  providerId: string;
  model: string;
  effort: string;
  permissionMode: string;
}

export function poolCandidatesOf(pool: Pick<ExecutionPoolConfig, "candidates" | "spec" | "launcher">): ExecutionPoolCandidate[] {
  if (pool.candidates?.length) return pool.candidates;
  if (pool.spec || pool.launcher) return [{ spec: pool.spec, launcher: pool.launcher }];
  return [];
}

/** Returns the pool kind required by a model-config purpose: `api` purposes strictly require pure API pools. */
export function requiredPoolKindForPurpose(purpose?: Pick<ModelPurpose, "kind">): ExecutionPoolKind {
  return purpose?.kind === "api" ? "api" : "node";
}

/** Enforces strict pool-kind compatibility: `api` purposes only accept `api` pools; `launcher` purposes only accept `node` pools. */
export function isPoolCompatibleWithPurpose(
  pool: Pick<ExecutionPoolConfig, "kind">,
  purpose?: Pick<ModelPurpose, "kind">,
  fallbackKind: ExecutionPoolKind = "node",
): boolean {
  const poolKind: ExecutionPoolKind = pool.kind === "api" ? "api" : "node";
  const needed: ExecutionPoolKind = purpose ? requiredPoolKindForPurpose(purpose) : fallbackKind;
  return poolKind === needed;
}

/** Filters model-config providers eligible for a purpose, enforcing pure-API isolation for `api` purposes. */
export function eligibleProvidersForPurpose(
  purpose: ModelPurpose | undefined,
  providers: readonly ModelProvider[],
  fallbackKind: ExecutionPoolKind = "node",
): ModelProvider[] {
  const needed = purpose ? requiredPoolKindForPurpose(purpose) : fallbackKind;
  let list = purpose?.provider_ids?.length
    ? providers.filter((p) => purpose.provider_ids!.includes(p.id))
    : [...providers];
  if (needed === "api") {
    list = list.filter((p) => p.kind === "api");
  }
  return list;
}

/** Formats a human-readable summary of a purpose's active binding without exposing raw `launcher.` / `legacy.` IDs. */
export function formatReadablePurposeBinding(
  purpose: ModelPurpose | undefined,
  matchedPool: ExecutionPoolView | null,
  providers: readonly ModelProvider[],
): string {
  if (!purpose) return "未绑定（跟随默认）";
  const model = purpose.override?.model || purpose.effective?.model || "";
  if (matchedPool) {
    const poolModel = model || poolCandidatesOf(matchedPool)[0]?.spec?.model || "";
    return [matchedPool.name || matchedPool.id, poolModel].filter(Boolean).join(" · ");
  }
  const rawProvider = purpose.override?.provider || purpose.effective?.provider || "";
  if (!rawProvider || rawProvider.startsWith("legacy.")) {
    return model || "未绑定（跟随默认）";
  }
  const providerObj = providers.find((p) => p.id === rawProvider);
  const label = providerObj?.name || rawProvider.replace(/^launcher\./, "");
  return [label, model].filter(Boolean).join(" · ");
}
