// Execution pool slots (docs/assistant/execution-pools.md "Pool slots"): the one registry through which a part of the
// app says "I run on a pool the owner picks". Pools Studio draws whatever is registered here, grouped and folded, and
// shows on every pool card which slots point at it, so the pool page never names the parts that use pools.
//
// Two layers:
//   - Binding slots: one pool reference with a read and a write adapter (a model-config purpose's `pool`, or a
//     session-routing field). Studio draws a pool picker for each.
//   - Component panels: a small, lazily loaded panel for a part that keeps many references (every project's default
//     pool, every role's launch pool). Studio draws its title, a count of what it references, and loads the panel
//     itself only when it is opened.
//
// Core slots are registered by lib/execution-pools.ts; a module registers its own from src/modules/<id>/pool-slots.ts,
// which the module list (src/modules/index.ts) names as a source to load when Pools Studio opens. Nothing here imports
// a module.
import type { ComponentType } from "react";
import { api, enc } from "./api";
import { MANAGER_HEADER } from "./manager-choice";
import type { ModelPurpose } from "./model-config";

export type PoolSlotKind = "node" | "api";

/** What a binding slot's adapters read from and write through. */
export interface PoolBindingContext {
  purposes: readonly ModelPurpose[];
  /** Session routing's pool fields as loaded (absent: not loaded or not served). */
  routing?: { triagePoolId?: string; namingPoolId?: string } | null;
  manager?: string;
}

export interface PoolBindingSlot {
  /** Unique across the registry (`chat`, `lark.agent`). */
  id: string;
  /** The module that registered it; absent for core slots. Studio leaves a slot out while its module is off. */
  ownerModule?: string;
  /** The group it is drawn in (registerPoolSlotGroup). */
  group: string;
  /** Order within its group, smallest first. */
  order?: number;
  /** i18n keys: its name, what it is for, and the unset option when it follows another slot. */
  labelKey: string;
  hintKey: string;
  inheritKey?: string;
  requiredKind: PoolSlotKind;
  /** The slot whose pool runs this one while it is unset. */
  inheritFrom?: string;
  /** The model-config purposes it covers; the first holds the slot's own model settings. Empty: a pool-only slot,
   *  with no direct provider choice. */
  purposeIds: readonly string[];
  /** The pool it names ("" none). */
  read: (ctx: PoolBindingContext) => string;
  /** Saves its pool ("" clears it). Absent: the hub keeps no pool of the slot's own and it always runs on the slot it
   *  follows (`inheritFrom`); Studio shows where it runs without a picker. */
  write?: (poolId: string, ctx: PoolBindingContext) => Promise<void>;
}

/** One pool reference a component panel keeps, for the pool cards' "used by" marks and the panel's folded count. */
export interface PoolSlotReference {
  poolId: string;
  /** Who refers to it, in words (a project's or a role's name). */
  label: string;
}

export interface PoolPanelPool {
  id: string;
  name?: string;
  kind?: PoolSlotKind;
}

export interface PoolPanelProps {
  pools: readonly PoolPanelPool[];
  /** Call after a save so Studio reads the references again. */
  onChanged: () => void;
}

export interface PoolComponentPanel {
  id: string;
  ownerModule?: string;
  group: string;
  order?: number;
  titleKey: string;
  hintKey: string;
  /** The references it keeps; read when Studio opens and after each change. A failure leaves the count out. */
  references?: () => Promise<readonly PoolSlotReference[]>;
  /** The panel itself, loaded on first open. */
  load: () => Promise<ComponentType<PoolPanelProps>>;
}

export interface PoolSlotGroup {
  id: string;
  labelKey: string;
  order: number;
  /** Open on first visit (default open; the user's own folding is kept per browser). */
  defaultOpen?: boolean;
}

const slots = new Map<string, PoolBindingSlot>();
const panels = new Map<string, PoolComponentPanel>();
const groups = new Map<string, PoolSlotGroup>();
const listeners = new Set<() => void>();
let version = 0;

const changed = () => {
  version++;
  for (const l of listeners) l();
};

function claim(id: string) {
  if (!id.trim()) throw new Error("a pool slot needs an id");
  if (slots.has(id) || panels.has(id)) throw new Error(`pool slot "${id}" is already registered`);
}

/** Registers a binding slot. A second registration of the same object is a no-op (hot reload, a test importing twice);
 *  another slot with a taken id throws. */
export function registerPoolBindingSlot(slot: PoolBindingSlot): void {
  if (slots.get(slot.id) === slot) return;
  claim(slot.id);
  slots.set(slot.id, slot);
  changed();
}

export function registerPoolPanel(panel: PoolComponentPanel): void {
  if (panels.get(panel.id) === panel) return;
  claim(panel.id);
  panels.set(panel.id, panel);
  changed();
}

export function registerPoolSlotGroup(group: PoolSlotGroup): void {
  if (groups.get(group.id) === group) return;
  if (groups.has(group.id)) throw new Error(`pool slot group "${group.id}" is already registered`);
  groups.set(group.id, group);
  changed();
}

const byOrder = <T extends { order?: number; id: string }>(a: T, b: T) => (a.order ?? 100) - (b.order ?? 100) || a.id.localeCompare(b.id);

export const poolBindingSlots = (): PoolBindingSlot[] => [...slots.values()].sort(byOrder);
export const poolBindingSlot = (id: string): PoolBindingSlot | undefined => slots.get(id);
export const poolPanels = (): PoolComponentPanel[] => [...panels.values()].sort(byOrder);
/** Groups in order; a group named by a slot or panel but never registered is drawn last under its own id. */
export function poolSlotGroups(): PoolSlotGroup[] {
  const named = new Set([...slots.values(), ...panels.values()].map((s) => s.group));
  const out = [...groups.values()];
  for (const id of named) if (!groups.has(id)) out.push({ id, labelKey: id, order: 1000 });
  return out.sort(byOrder);
}

export function subscribePoolSlots(l: () => void): () => void {
  listeners.add(l);
  return () => listeners.delete(l);
}
export const poolSlotsVersion = () => version;

const sources: Array<() => Promise<unknown>> = [];
let sourcesLoaded: Promise<void> | null = null;

/** Adds where more slots are declared (a module's pool-slots file, as a dynamic import), so declaring them costs the
 *  first screen nothing; Pools Studio loads them all when it opens (loadPoolSlotSources). */
export function addPoolSlotSource(load: () => Promise<unknown>): void {
  if (sources.includes(load)) return;
  sources.push(load);
  sourcesLoaded = null;
}

/** Loads every declared source once; one that fails is left out (its slots are absent) and the rest still register. */
export function loadPoolSlotSources(): Promise<void> {
  sourcesLoaded ??= Promise.all(sources.map((load) => load().catch(() => undefined))).then(() => undefined);
  return sourcesLoaded;
}

/** Test hook: forget everything registered after `keep` (the core slots stay). */
export function resetPoolSlotsForTest(keep: (id: string) => boolean = () => false): void {
  for (const id of [...slots.keys()]) if (!keep(id)) slots.delete(id);
  for (const id of [...panels.keys()]) if (!keep(id)) panels.delete(id);
  changed();
}

/** The pool a slot runs on now: its own, or (unset) the one of the slot it follows. */
export function effectiveSlotPool(slot: PoolBindingSlot, ctx: PoolBindingContext, seen = new Set<string>()): { poolId: string; inherited: boolean } {
  const own = slot.read(ctx);
  if (own || !slot.inheritFrom || seen.has(slot.id)) return { poolId: own, inherited: false };
  seen.add(slot.id);
  const parent = slots.get(slot.inheritFrom);
  if (!parent) return { poolId: "", inherited: false };
  const up = effectiveSlotPool(parent, ctx, seen);
  return { poolId: up.poolId, inherited: Boolean(up.poolId) };
}

/** Who refers to each pool: binding slots by their own reference (not an inherited one), panels by their references.
 *  `label` turns a slot into words (the caller's t()). */
export function poolReferenceIndex(
  bindings: readonly PoolBindingSlot[],
  ctx: PoolBindingContext,
  panelRefs: Readonly<Record<string, readonly PoolSlotReference[] | undefined>>,
  label: (slot: PoolBindingSlot) => string,
): Map<string, string[]> {
  const out = new Map<string, string[]>();
  const add = (poolId: string, who: string) => {
    if (!poolId) return;
    const list = out.get(poolId) ?? [];
    if (!list.includes(who)) list.push(who);
    out.set(poolId, list);
  };
  for (const s of bindings) add(s.read(ctx), label(s));
  for (const refs of Object.values(panelRefs)) for (const r of refs ?? []) add(r.poolId, r.label);
  return out;
}

// ── Adapters ────────────────────────────────────────────────────────────────

/** Reads the pool stored on a model-config purpose's record. */
export const purposePool = (purposeId: string) => (ctx: PoolBindingContext): string =>
  ctx.purposes.find((p) => p.id === purposeId)?.pool ?? "";

/** Writes the pool on a model-config purpose's record; the purpose keeps its own model settings as the fallback. */
export const savePurposePool = (purposeId: string) => async (poolId: string, ctx: PoolBindingContext): Promise<void> => {
  const purpose = ctx.purposes.find((p) => p.id === purposeId);
  if (!purpose) throw new Error(purposeId);
  await api(`/model-config/purposes/${enc(purpose.id)}`, {
    method: "PATCH",
    json: { revision: purpose.revision, pool: poolId || null },
    headers: ctx.manager ? { [MANAGER_HEADER]: ctx.manager } : undefined,
  });
};

/** A slot backed by one model-config purpose (the common case: a module's own purpose such as `lark.agent`). */
export function purposePoolSlot(
  spec: Omit<PoolBindingSlot, "read" | "write" | "purposeIds"> & { purposeIds: readonly [string, ...string[]] },
): PoolBindingSlot & Required<Pick<PoolBindingSlot, "write">> {
  return { ...spec, read: purposePool(spec.purposeIds[0]), write: savePurposePool(spec.purposeIds[0]) };
}

export type RoutingPoolField = "triage_pool_id" | "naming_pool_id";

/** The session routing fields the routing PUT takes back; anything else the GET returns is read-only. */
const ROUTING_KEEP = [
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

/** Updates one session-routing pool field, sending the rest of the routing preferences back as they were. */
export async function saveRoutingPool(field: RoutingPoolField, poolId: string, manager?: string): Promise<void> {
  const path = manager ? `/assistant/routing?manager=${enc(manager)}` : "/assistant/routing";
  const { config } = await api<{ config: Record<string, unknown> }>(path);
  const body: Record<string, unknown> = {};
  for (const k of ROUTING_KEEP) if (config[k] !== undefined) body[k] = config[k];
  body[field] = poolId;
  await api(path, { method: "PUT", body: JSON.stringify(body) });
}
