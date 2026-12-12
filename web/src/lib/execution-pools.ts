// Execution pools, device topology zones, and peer entity links client (docs/assistant/execution-pools.md):
// reads and saves the pools the owner saved with optimistic revision checking, manages pure topology zones,
// resolves pool targets (including per-machine directory translation), and reads/writes peer entity links.
import { api, enc } from "./api";
import type { CombinationLevel, CombinationVerdict, ExecutionSpec } from "./execution";
import type { ModelProvider, ModelPurpose } from "./model-config";
import {
  purposePool,
  purposePoolSlot,
  registerPoolBindingSlot,
  registerPoolSlotGroup,
  saveRoutingPool,
  type PoolBindingContext,
  type PoolBindingSlot,
  type PoolSlotGroup,
} from "./pool-slots";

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

export const executionPools = (options?: { dedupe?: boolean }) => api<ExecutionPoolCatalogView>("/execution/pools", options);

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

export const executionTopology = (options?: { dedupe?: boolean }) => api<ExecutionTopologyView>("/execution/topology", options);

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

/** A core binding slot: the pool-slot registry's binding slot (lib/pool-slots.ts). */
export type ExecutionPoolSlotSpec = PoolBindingSlot;

/** The core slot groups: the assistant's own conversations, and the light background work around them. */
export const ASSISTANT_SLOT_GROUP: PoolSlotGroup = { id: "assistant", labelKey: "execution.pool_group_assistant", order: 10, defaultOpen: true };
export const BACKGROUND_SLOT_GROUP: PoolSlotGroup = { id: "background", labelKey: "execution.pool_group_background", order: 20 };
/** Where modules put the parts of work that run on pools (projects, roles) and the connectors' Agents. */
export const WORK_SLOT_GROUP: PoolSlotGroup = { id: "work", labelKey: "execution.pool_group_work", order: 30 };
export const CONNECTORS_SLOT_GROUP: PoolSlotGroup = { id: "connectors", labelKey: "execution.pool_group_connectors", order: 40 };

const triagePool = (ctx: PoolBindingContext) =>
  ctx.routing?.triagePoolId ?? purposePool("inbox.triage")(ctx);

/** Core default capability bindings shown in compact top bars and L1 assistant settings. The slots store a pool
 *  reference the server resolves at every start (docs/assistant/execution-pools.md "Assistant purposes"). */
export const PRIMARY_POOL_SLOTS: readonly ExecutionPoolSlotSpec[] = [
  purposePoolSlot({ id: "chat", group: "assistant", order: 10, labelKey: "execution.pool_slot_chat", hintKey: "execution.pool_slot_chat_hint", purposeIds: ["assistant.main", "assistant"], requiredKind: "node" }),
  purposePoolSlot({ id: "agent", group: "assistant", order: 20, labelKey: "execution.pool_slot_agent", hintKey: "execution.pool_slot_agent_hint", inheritKey: "execution.pool_slot_agent_inherit", inheritFrom: "chat", purposeIds: ["agent.new"], requiredKind: "node" }),
  {
    id: "triage",
    group: "background",
    order: 10,
    labelKey: "execution.pool_slot_triage",
    hintKey: "execution.pool_slot_triage_hint",
    purposeIds: ["inbox.triage", "agent.delegate"],
    requiredKind: "api",
    // Session routing's triage pool is the one control for sorting; the purpose's own pool is read while it is unset.
    read: triagePool,
    write: (poolId, ctx) => saveRoutingPool("triage_pool_id", poolId, ctx.manager),
  },
];

/** Secondary slot placed alongside Supervision settings (and in the background group in Pools studio). */
export const SUPERVISE_POOL_SLOT: ExecutionPoolSlotSpec = purposePoolSlot({
  id: "supervise",
  group: "background",
  order: 20,
  labelKey: "execution.pool_slot_supervise",
  hintKey: "execution.pool_slot_supervise_hint",
  inheritKey: "execution.pool_slot_supervise_inherit",
  inheritFrom: "chat",
  purposeIds: ["assistant.supervise"],
  requiredKind: "node",
});

/** Secondary slot for automatic session naming (pure API pool; unset follows triage). */
export const NAMING_POOL_SLOT: ExecutionPoolSlotSpec = {
  id: "naming",
  group: "background",
  order: 30,
  labelKey: "execution.pool_slot_naming",
  hintKey: "execution.pool_slot_naming_hint",
  inheritKey: "execution.pool_slot_naming_inherit",
  inheritFrom: "triage",
  purposeIds: [],
  requiredKind: "api",
  read: (ctx) => ctx.routing?.namingPoolId ?? "",
  write: (poolId, ctx) => saveRoutingPool("naming_pool_id", poolId, ctx.manager),
};

/** Secondary slot for scheduled tasks (node pool; unset follows main chat). */
export const SCHEDULE_POOL_SLOT: ExecutionPoolSlotSpec = purposePoolSlot({
  id: "schedule",
  group: "assistant",
  order: 30,
  labelKey: "execution.pool_slot_schedule",
  hintKey: "execution.pool_slot_schedule_hint",
  inheritKey: "execution.pool_slot_schedule_inherit",
  inheritFrom: "chat",
  purposeIds: ["schedule"],
  requiredKind: "node",
});

/** Secondary slot for in-meeting room conversations (node pool; unset follows main chat). */
export const MEETING_ROOM_POOL_SLOT: ExecutionPoolSlotSpec = purposePoolSlot({
  id: "meeting.room",
  group: "assistant",
  order: 40,
  labelKey: "execution.pool_slot_meeting_room",
  hintKey: "execution.pool_slot_meeting_room_hint",
  inheritKey: "execution.pool_slot_meeting_room_inherit",
  inheritFrom: "chat",
  purposeIds: ["meeting.room"],
  requiredKind: "node",
});

/** Secondary slot for knowledge and information processing (pure API pool). */
export const KB_POOL_SLOT: ExecutionPoolSlotSpec = purposePoolSlot({
  id: "kb",
  group: "background",
  order: 40,
  labelKey: "execution.pool_slot_kb",
  hintKey: "execution.pool_slot_kb_hint",
  purposeIds: ["kb"],
  requiredKind: "api",
});

/** Secondary slot for translation calls (pure API pool). */
export const TRANSLATE_POOL_SLOT: ExecutionPoolSlotSpec = purposePoolSlot({
  id: "translate",
  group: "background",
  order: 50,
  labelKey: "execution.pool_slot_translate",
  hintKey: "execution.pool_slot_translate_hint",
  purposeIds: ["translate"],
  requiredKind: "api",
});

/** Read-only connector slot for inbox AI twin conversations (follows Default Agent). */
export const INBOX_AGENT_POOL_SLOT: ExecutionPoolSlotSpec = {
  id: "inbox.agent",
  group: "connectors",
  order: 20,
  labelKey: "execution.pool_slot_inbox_agent",
  hintKey: "execution.pool_slot_inbox_agent_hint",
  inheritKey: "execution.pool_slot_inbox_agent_inherit",
  inheritFrom: "agent",
  purposeIds: ["inbox.agent"],
  requiredKind: "node",
  read: () => "",
};

export const EXECUTION_POOL_SLOTS: readonly ExecutionPoolSlotSpec[] = [
  ...PRIMARY_POOL_SLOTS,
  SCHEDULE_POOL_SLOT,
  MEETING_ROOM_POOL_SLOT,
  SUPERVISE_POOL_SLOT,
  NAMING_POOL_SLOT,
  KB_POOL_SLOT,
  TRANSLATE_POOL_SLOT,
  INBOX_AGENT_POOL_SLOT,
];

for (const g of [ASSISTANT_SLOT_GROUP, BACKGROUND_SLOT_GROUP, WORK_SLOT_GROUP, CONNECTORS_SLOT_GROUP]) registerPoolSlotGroup(g);
for (const slot of EXECUTION_POOL_SLOTS) registerPoolBindingSlot(slot);

/** The pool a slot names ("" none): the slot purpose's stored reference, or session routing's triage/naming pool. */
export function slotPoolId(
  slot: ExecutionPoolSlotSpec,
  purposes: readonly ModelPurpose[],
  triagePoolId?: string,
  namingPoolId?: string,
): string {
  return slot.read({ purposes, routing: { triagePoolId, namingPoolId } });
}

/** Saves a slot's pool reference ("" clears it): the purpose keeps its own model settings as the fallback. */
export async function saveSlotPool(
  slot: ExecutionPoolSlotSpec,
  poolId: string,
  purposes: readonly ModelPurpose[],
  manager?: string,
): Promise<void> {
  if (!slot.write) throw new Error(slot.id);
  await slot.write(poolId, { purposes, manager });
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
