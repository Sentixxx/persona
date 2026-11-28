// Execution pools API client (docs/assistant/execution-pools.md): reads all effective pools (materialized plus
// lazily auto-migrated legacy model_profiles tiers and direct-API purposes), saves/materializes with optimistic
// revision checking, deletes, rolls back, and resolves pool targets with sticky affinity diagnostics.
import { api, enc } from "./api";
import type { CombinationLevel, CombinationVerdict, ExecutionSpec } from "./execution";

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

export interface ExecutionPoolRevision {
  revision: number;
  at: string;
  action: string;
  pool?: string;
  ids: string[];
}

export interface ExecutionPoolDefaultSlots {
  chat?: string;
  background?: string;
  agent?: string;
}

export interface ExecutionPoolCatalogView {
  revision: number;
  pools: ExecutionPoolView[];
  default_slots?: ExecutionPoolDefaultSlots;
  rollbacks: ExecutionPoolRevision[];
}

export interface ExecutionPoolResolveRequest {
  pool: string;
  sticky_machine?: string;
  allowed_machines?: string[];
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

export const executionPools = () => api<ExecutionPoolCatalogView>("/execution/pools");

export const saveExecutionPool = (pool: ExecutionPoolConfig, revision?: number) =>
  api<{ ok: boolean; pool: ExecutionPoolConfig; revision: number }>(`/execution/pools/${enc(pool.id)}`, {
    method: "PUT",
    json: { ...pool, ...(revision !== undefined ? { revision } : {}) },
  });

export const deleteExecutionPool = (id: string, revision: number) =>
  api<{ ok: boolean; revision: number }>(`/execution/pools/${enc(id)}?revision=${encodeURIComponent(String(revision))}`, {
    method: "DELETE",
  });

export const rollbackExecutionPools = (revision?: number) =>
  api<{ ok: boolean; revision: number }>("/execution/pools/rollback", {
    method: "POST",
    json: revision !== undefined ? { revision } : {},
  });

export const resolveExecutionPool = (req: ExecutionPoolResolveRequest) =>
  api<ExecutionPoolResolveResult>("/execution/pools/resolve", {
    method: "POST",
    json: req,
  });

export const saveExecutionPoolSlots = (slots: ExecutionPoolDefaultSlots) =>
  api<{ ok: boolean; default_slots: ExecutionPoolDefaultSlots; revision: number }>("/execution/pools/slots", {
    method: "PUT",
    json: slots,
  });
