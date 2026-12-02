// Execution pools, device topology zones, and peer entity links client (docs/assistant/execution-pools.md):
// reads and saves the pools the owner saved with optimistic revision checking, manages pure topology zones,
// resolves pool targets (including per-machine directory translation), and reads/writes peer entity links.
import { api, enc } from "./api";
import type { CombinationLevel, CombinationVerdict, ExecutionCatalog, ExecutionSpec } from "./execution";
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
  key: "chat" | "agent" | "triage" | "supervise";
  label: string;
  hint: string;
  purposeIds: readonly string[];
  requiredKind: ExecutionPoolKind;
  /** When true, saving this slot updates every existing compatible purpose in `purposeIds`. */
  syncAll?: boolean;
  /** Default inheritance label when unset (e.g. supervise inherits Main Chat). */
  inheritLabel?: string;
}

/** Core 3 default capability bindings shown in compact top bars and L1 assistant settings. */
export const PRIMARY_POOL_SLOTS: readonly ExecutionPoolSlotSpec[] = [
  { key: "chat", label: "主对话", hint: "与助理日常对话及主会话执行", purposeIds: ["assistant.main", "assistant"], requiredKind: "node", syncAll: true },
  { key: "agent", label: "默认 Agent", hint: "派发编码或研发 Agent 时的默认执行池", purposeIds: ["agent.new"], requiredKind: "node" },
  { key: "triage", label: "分拣与轻任务", hint: "收件箱分类、会话分拣与轻决策（无状态）", purposeIds: ["inbox.triage", "agent.delegate"], requiredKind: "api", syncAll: true },
];

/** Secondary slot placed alongside Supervision settings (and under "More" in Pools studio). */
export const SUPERVISE_POOL_SLOT: ExecutionPoolSlotSpec = {
  key: "supervise",
  label: "后台督办",
  hint: "独立后台督办巡检所用算力池，未指定时默认跟随主对话",
  purposeIds: ["assistant.supervise"],
  requiredKind: "node",
  inheritLabel: "跟随主对话",
};

export const EXECUTION_POOL_SLOTS: readonly ExecutionPoolSlotSpec[] = [
  ...PRIMARY_POOL_SLOTS,
  SUPERVISE_POOL_SLOT,
];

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

function isNativeChannelId(ch?: string): boolean {
  return Boolean(ch && (ch.startsWith("native:") || ch.startsWith("native.")));
}

function nativeRuntimeName(ch?: string): string {
  if (!ch) return "";
  if (ch.startsWith("native:")) return ch.slice("native:".length);
  if (ch.startsWith("native.")) return ch.slice("native.".length);
  return "";
}

/** Resolves an ExecutionPool into a concrete model-config binding target for a given purpose.
 *  Returns null if the pool's kind is incompatible with the purpose (e.g. node pool on an api purpose). */
export function resolvePoolBindingForPurpose(
  pool: ExecutionPoolConfig,
  purpose: ModelPurpose,
  providers: readonly ModelProvider[],
  execCatalog: ExecutionCatalog | null,
): SlotBindingTarget | null {
  if (!isPoolCompatibleWithPurpose(pool, purpose)) return null;
  const first = poolCandidatesOf(pool)[0];
  if (!first) return null;

  const eligible = eligibleProvidersForPurpose(purpose, providers);
  const ch = first.spec?.channel || "";
  const rt = first.spec?.runtime || nativeRuntimeName(ch) || first.launcher || "";
  const model = first.spec?.model || "";
  const effort = first.spec?.effort || "";
  const permissionMode = first.permission_mode || "";

  // Pure API pool -> strictly match an eligible direct-API provider (never a CLI launcher).
  if (pool.kind === "api" || purpose.kind === "api") {
    const apiProviders = eligible.filter((p) => p.kind === "api");
    if (ch) {
      const exactPrefix = `launcher.${ch}-api-`;
      const byExact =
        apiProviders.find((p) => p.id === `${exactPrefix}messages`) ??
        apiProviders.find((p) => p.id === `${exactPrefix}responses`) ??
        apiProviders.find((p) => p.id === `${exactPrefix}chat`) ??
        apiProviders.find((p) => p.id.startsWith(exactPrefix));
      if (byExact) return { providerId: byExact.id, model, effort, permissionMode };
      const byChannel =
        apiProviders.find((p) => p.id === ch || p.id.endsWith(`.${ch}`) || p.name === ch) ??
        apiProviders.find((p) => p.id.includes(ch) || p.name.includes(ch));
      if (byChannel) return { providerId: byChannel.id, model, effort, permissionMode };
    }
    if (first.launcher) {
      const byLauncher = apiProviders.find((p) => p.id === `launcher.${first.launcher}` || p.id === first.launcher || p.name === first.launcher);
      if (byLauncher) return { providerId: byLauncher.id, model, effort, permissionMode };
    }
    return null;
  }

  // Node pool -> native local CLI channel, managed channel alias, or explicit launcher.
  if (isNativeChannelId(ch) || (!ch && rt)) {
    const launcherId = `launcher.${rt || "claude"}`;
    const matched = eligible.find((p) => p.id === launcherId) ?? eligible.find((p) => p.agent === rt);
    if (matched) return { providerId: matched.id, model, effort, permissionMode };
  }

  if (ch) {
    const alias = execCatalog?.aliases?.find(
      (a) => a.spec.channel === ch && (!rt || !a.spec.runtime || a.spec.runtime === rt),
    );
    if (alias) {
      const byAlias = eligible.find(
        (p) => p.id === `launcher.${alias.launcher}` || p.id === alias.launcher || p.name === alias.launcher,
      );
      if (byAlias) return { providerId: byAlias.id, model, effort, permissionMode };
    }
    const byName =
      eligible.find((p) => p.id === ch || p.id.endsWith(`.${ch}`) || p.name === ch) ??
      eligible.find((p) => p.id.includes(ch));
    if (byName) return { providerId: byName.id, model, effort, permissionMode };
  }

  if (first.launcher) {
    const byLauncher = eligible.find((p) => p.id === `launcher.${first.launcher}` || p.id === first.launcher);
    if (byLauncher) return { providerId: byLauncher.id, model, effort, permissionMode };
  }

  return null;
}

/** Finds the compatible ExecutionPoolView currently matching a ModelPurpose's effective binding. */
export function matchPoolViewForPurpose(
  purpose: ModelPurpose | undefined,
  pools: readonly ExecutionPoolView[],
  providers: readonly ModelProvider[],
  execCatalog: ExecutionCatalog | null,
): ExecutionPoolView | null {
  if (!purpose) return null;
  const effProvider = purpose.override?.provider || purpose.effective?.provider || "";
  const effModel = purpose.override?.model || purpose.effective?.model || "";
  if (!effProvider && !effModel) return null;

  for (const pool of pools) {
    if (!isPoolCompatibleWithPurpose(pool, purpose)) continue;
    const target = resolvePoolBindingForPurpose(pool, purpose, providers, execCatalog);
    if (!target) continue;
    if (target.providerId === effProvider && (!target.model || !effModel || target.model === effModel)) {
      return pool;
    }
  }
  return null;
}

/** Returns `pool:<id>`, `provider:<id>` (only if eligible), or `""` for a ModelPurpose. */
export function matchPoolForPurpose(
  purpose: ModelPurpose | undefined,
  pools: readonly ExecutionPoolView[],
  providers: readonly ModelProvider[],
  execCatalog: ExecutionCatalog | null,
): string {
  if (!purpose) return "";
  const pool = matchPoolViewForPurpose(purpose, pools, providers, execCatalog);
  if (pool) return `pool:${pool.id}`;
  const effProvider = purpose.override?.provider || purpose.effective?.provider || "";
  if (!effProvider || effProvider.startsWith("legacy.")) return "";
  const eligible = eligibleProvidersForPurpose(purpose, providers);
  return eligible.some((p) => p.id === effProvider) ? `provider:${effProvider}` : "";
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
