// Shared execution-pool-first model picker infrastructure used by Main Chat, Assistant Chat,
// Agent Session model panels, and New Agent so every execution surface speaks execution pools first.
import { useEffect, useState, useSyncExternalStore } from "react";
import { agentId, providerAgent } from "./agent-kind";
import { aliasFor, type ChannelModel, type ExecutionCatalog } from "./execution";
import { executionPools, poolCandidatesOf, type ExecutionPoolCandidate, type ExecutionPoolView } from "./execution-pools";
import { effortVariantBase, modelName, withoutEffortQualifier } from "./launcher-models";
import type { PanelProvider } from "./model-panel";
import type { ModelList } from "./session-models";
import type { Launcher } from "./types";

const EFFORT_ORDER = ["none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"] as const;

export const POOL_EFFORT_LABELS: Record<string, string> = {
  "": "自动",
  none: "无",
  minimal: "极低",
  low: "低",
  medium: "中",
  high: "高",
  xhigh: "超高",
  max: "极致",
  ultra: "Ultra",
};

function effortRank(level: string): number {
  const idx = (EFFORT_ORDER as readonly string[]).indexOf(level);
  return idx < 0 ? EFFORT_ORDER.length : idx;
}

function sortEfforts(levels: readonly string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of levels) {
    const clean = raw.trim().toLowerCase();
    if (!clean || seen.has(clean)) continue;
    seen.add(clean);
    out.push(clean);
  }
  return out.sort((a, b) => effortRank(a) - effortRank(b));
}

// ── Lightweight shared node-pools cache ──────────────────────────────────────

const CACHE_TTL_MS = 30_000;
let cachedPools: ExecutionPoolView[] = [];
let cachedAt = 0;
let loadedOnce = false;
let inFlight: Promise<ExecutionPoolView[]> | null = null;
const listeners = new Set<() => void>();

function emit(): void {
  for (const fn of listeners) fn();
}

export function clearNodePoolsCache(): void {
  cachedAt = 0;
  inFlight = null;
}

export function cachedNodePools(): readonly ExecutionPoolView[] {
  return cachedPools;
}

export function subscribeNodePools(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export async function readNodePools(opts: { again?: boolean } = {}): Promise<ExecutionPoolView[]> {
  if (!opts.again && loadedOnce && Date.now() - cachedAt < CACHE_TTL_MS) {
    return cachedPools;
  }
  if (inFlight) return inFlight;
  inFlight = executionPools()
    .then((res) => {
      const next = (res?.pools ?? []).filter((p) => (p.kind || "node") === "node");
      cachedPools = next;
      cachedAt = Date.now();
      loadedOnce = true;
      emit();
      return next;
    })
    .catch(() => cachedPools)
    .finally(() => {
      inFlight = null;
    });
  return inFlight;
}

if (typeof window !== "undefined") {
  window.addEventListener("persona:execution-pools-changed", () => {
    clearNodePoolsCache();
    void readNodePools({ again: true });
  });
}

export function useNodePools(
  enabled = true,
  controlled?: readonly ExecutionPoolView[] | null,
): { pools: readonly ExecutionPoolView[]; loading: boolean } {
  const snapshot = useSyncExternalStore(subscribeNodePools, cachedNodePools, cachedNodePools);
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    if (controlled !== undefined || !enabled) return;
    let alive = true;
    if (!loadedOnce) setLoading(true);
    void readNodePools({ again: Date.now() - cachedAt >= CACHE_TTL_MS }).finally(() => {
      if (alive) setLoading(false);
    });
    return () => { alive = false; };
  }, [enabled, controlled]);

  if (controlled !== undefined) {
    return { pools: controlled ?? [], loading: false };
  }
  return { pools: enabled ? snapshot : [], loading };
}

// ── Pool -> Concrete Launchers & Folded Models ───────────────────────────────

export interface PoolModelChoice {
  key: string;
  /** Concrete model ID sent to backend ("" inherits launcher default). */
  model: string;
  /** Clean folded display ID (e.g. "gemini-4-neon" for effort-suffixed variants). */
  baseModel: string;
  /** Human-readable display label. */
  label: string;
  /** Target launcher name on the current machine. */
  launcher: string;
  runtime: string;
  channel: string;
  engine: string;
  /** Default/configured effort on this pool candidate. */
  effort: string;
  /** Supported thinking efforts for this model. */
  efforts: string[];
  /** Present for effort-suffixed variant families (e.g. Antigravity): effort -> concrete model ID. */
  variants?: Record<string, string>;
  /** All concrete model IDs represented by this choice (including sibling effort variants). */
  concreteIds: string[];
  primary: boolean;
  /** Where this choice came from: explicit primary/fallback candidate or expanded from the candidate's channel catalog. */
  source?: "primary" | "fallback" | "channel";
  unavailable?: string;
}

export interface ResolvedPoolOption {
  pool: ExecutionPoolView;
  id: string;
  name: string;
  engine: string;
  readyCount: number;
  models: PoolModelChoice[];
  available: boolean;
  unavailable?: string;
}

function inferCandidateRuntime(cand: ExecutionPoolCandidate): string {
  const explicit = cand.spec?.runtime?.trim();
  if (explicit) return agentId(explicit);
  const ch = cand.spec?.channel?.trim() ?? "";
  if (ch.startsWith("native:")) return agentId(ch.slice("native:".length));
  const m = (cand.spec?.model ?? "").toLowerCase();
  if (/claude|sonnet|opus|haiku/.test(m)) return "claude";
  if (/gpt-|codex|^o[134]/.test(m)) return "codex";
  if (/gemini/.test(m)) return "agy";
  return "";
}

function resolveCandidateLauncher(
  cand: ExecutionPoolCandidate,
  execCatalog: ExecutionCatalog | null | undefined,
  providers: readonly PanelProvider[],
  launchers: readonly Launcher[] | undefined,
): string {
  const pinned = cand.launcher?.trim();
  if (pinned) return pinned;
  if (cand.spec) {
    const byAlias = aliasFor(execCatalog, cand.spec);
    if (byAlias) return byAlias;
  }
  const ch = cand.spec?.channel?.trim() ?? "";
  const rt = inferCandidateRuntime(cand);
  if (ch.startsWith("native:")) {
    const nativeRt = ch.slice("native:".length);
    const exactLauncher = launchers?.find((l) => l.name === nativeRt);
    if (exactLauncher) return exactLauncher.name;
    const exactProvider = providers.find((p) => p.id === nativeRt);
    if (exactProvider) return exactProvider.id;
    const byEngine = launchers?.find(
      (l) => agentId(providerAgent(l.agent_type || l.agent || "", l.name)) === agentId(nativeRt) && l.source === "builtin",
    );
    if (byEngine) return byEngine.name;
    return nativeRt;
  }
  if (ch) {
    const matchedAlias = execCatalog?.aliases?.find(
      (a) => a.spec.channel === ch && (!rt || agentId(a.spec.runtime || "") === rt),
    );
    if (matchedAlias?.launcher) return matchedAlias.launcher;
    const byName = providers.find((p) => p.id === ch || p.id.startsWith(`${ch}-`));
    if (byName) return byName.id;
  }
  if (rt) {
    const byRt = providers.find((p) => p.id === rt || agentId(p.engine) === rt);
    if (byRt) return byRt.id;
    return rt;
  }
  return "";
}

function collectCatalogModelsForCandidate(
  launcher: string,
  channel: string,
  execCatalog: ExecutionCatalog | null | undefined,
  providers: readonly PanelProvider[],
  listOf?: (launcher: string) => ModelList,
): Array<{ id: string; name?: string; efforts?: string[]; default_effort?: string }> {
  const out: Array<{ id: string; name?: string; efforts?: string[]; default_effort?: string }> = [];
  const seen = new Set<string>();
  const push = (id?: string, name?: string, efforts?: string[], default_effort?: string) => {
    const clean = id?.trim();
    if (!clean || seen.has(clean.toLowerCase())) return;
    seen.add(clean.toLowerCase());
    out.push({ id: clean, name, efforts, default_effort });
  };
  const live = listOf?.(launcher)?.list?.models ?? [];
  for (const m of live) push(m.id, m.name, m.efforts, m.default_effort);
  const prov = providers.find((p) => p.id === launcher);
  for (const m of prov?.models ?? []) push(m.id, m.name, m.efforts, m.defaultEffort);
  const chSupply = execCatalog?.channels?.find((c) => c.name === channel);
  for (const m of (chSupply?.models ?? []) as ChannelModel[]) {
    push(m.canonical, m.name, m.efforts, m.default_effort);
  }
  return out;
}

function resolveModelVariants(
  rawModel: string,
  rawEffort: string,
  catalogRows: readonly { id: string; name?: string; efforts?: string[]; default_effort?: string }[],
  engine: string,
): {
  model: string;
  baseModel: string;
  label: string;
  effort: string;
  efforts: string[];
  variants?: Record<string, string>;
  concreteIds: string[];
} {
  const cleanModel = rawModel.trim();
  const cleanEffort = rawEffort.trim().toLowerCase();
  if (!cleanModel) {
    const fallbackEfforts = engine === "codex" ? ["minimal", "low", "medium", "high", "xhigh", "max", "ultra"] : ["low", "medium", "high", "xhigh", "max"];
    return {
      model: "",
      baseModel: "默认模型",
      label: "默认模型",
      effort: cleanEffort,
      efforts: fallbackEfforts,
      concreteIds: [""],
    };
  }

  // Detect effort-suffixed variant family (e.g. Antigravity gemini-4-neon-low/medium/high/xhigh).
  const matchesVariantBase = (r: { id: string; default_effort?: string }, base: string): boolean => {
    if (r.default_effort && effortVariantBase(r.id, r.default_effort) === base) return true;
    return EFFORT_ORDER.some((eff) => effortVariantBase(r.id, eff) === base);
  };
  let detectedBase = "";
  let detectedLevel = "";
  const exactRow = catalogRows.find((r) => r.id.toLowerCase() === cleanModel.toLowerCase());
  if (exactRow?.default_effort && effortVariantBase(exactRow.id, exactRow.default_effort)) {
    detectedBase = effortVariantBase(exactRow.id, exactRow.default_effort)!;
    detectedLevel = exactRow.default_effort.toLowerCase();
  } else {
    for (const lvl of EFFORT_ORDER) {
      const b = effortVariantBase(cleanModel, lvl);
      if (b) {
        const siblings = catalogRows.filter((r) => matchesVariantBase(r, b));
        if (siblings.length > 1) {
          detectedBase = b;
          detectedLevel = lvl;
          break;
        }
      }
    }
    if (!detectedBase) {
      const siblings = catalogRows.filter((r) => matchesVariantBase(r, cleanModel));
      if (siblings.length > 1) {
        detectedBase = cleanModel;
      }
    }
  }

  if (detectedBase) {
    const variants: Record<string, string> = {};
    const levels: string[] = [];
    const names: string[] = [];
    for (const r of catalogRows) {
      const lvl = (r.default_effort || "").toLowerCase();
      if (lvl && effortVariantBase(r.id, lvl) === detectedBase) {
        variants[lvl] = r.id;
        levels.push(lvl);
        if (r.name) names.push(withoutEffortQualifier(r.name));
      } else {
        for (const eff of EFFORT_ORDER) {
          if (effortVariantBase(r.id, eff) === detectedBase && !variants[eff]) {
            variants[eff] = r.id;
            levels.push(eff);
            if (r.name) names.push(withoutEffortQualifier(r.name));
          }
        }
      }
    }
    const efforts = sortEfforts(levels);
    if (Object.keys(variants).length > 1) {
      const effectiveEffort = cleanEffort || detectedLevel || (efforts.includes("medium") ? "medium" : efforts[0] || "");
      const concrete = variants[effectiveEffort] || (exactRow?.id ?? variants[efforts[0]!] ?? cleanModel);
      const label = names[0] || modelName({ id: detectedBase });
      return {
        model: concrete,
        baseModel: detectedBase,
        label,
        effort: effectiveEffort,
        efforts,
        variants,
        concreteIds: Object.values(variants),
      };
    }
  }

  const efforts = sortEfforts(exactRow?.efforts ?? []);
  const fallbackEfforts =
    efforts.length > 0
      ? efforts
      : engine === "codex"
        ? ["low", "medium", "high", "xhigh", "max", "ultra"]
        : ["low", "medium", "high", "xhigh", "max"];
  return {
    model: cleanModel,
    baseModel: cleanModel,
    label: exactRow?.name ? withoutEffortQualifier(exactRow.name) : modelName({ id: cleanModel }),
    effort: cleanEffort,
    efforts: fallbackEfforts,
    concreteIds: [cleanModel],
  };
}

/** Builds structured pool-first options from configured node pools, resolving launchers and folding effort variants. */
export function buildPoolOptions(
  pools: readonly ExecutionPoolView[],
  opts: {
    execCatalog?: ExecutionCatalog | null;
    providers?: readonly PanelProvider[];
    launchers?: readonly Launcher[];
    listOf?: (launcher: string) => ModelList;
    /** Also expand additional models exposed by each candidate's channel/launcher catalog (for multi-model pools). */
    expandChannelModels?: boolean;
  } = {},
): ResolvedPoolOption[] {
  const providers = opts.providers ?? [];
  const out: ResolvedPoolOption[] = [];

  for (const pool of pools) {
    if ((pool.kind || "node") !== "node") continue;
    const candidates = poolCandidatesOf(pool);
    const models: PoolModelChoice[] = [];
    const seenKeys = new Set<string>();

    const expandedInputs: Array<{
      index: number;
      cand: ExecutionPoolCandidate;
      launcher: string;
      runtime: string;
      engine: string;
      channel: string;
      catalogRows: ReturnType<typeof collectCatalogModelsForCandidate>;
      unavailableReason?: string;
    }> = [];

    // Pass 1: register explicit pool candidates (Primary / Fallback) first so fallback labels stay intact.
    for (let i = 0; i < candidates.length; i++) {
      const cand = candidates[i]!;
      const launcher = resolveCandidateLauncher(cand, opts.execCatalog, providers, opts.launchers);
      const prov = providers.find((p) => p.id === launcher);
      const runtime = inferCandidateRuntime(cand) || (prov?.engine ? agentId(prov.engine) : "");
      const engine = agentId(prov?.engine || runtime || "claude");
      const channel = cand.spec?.channel?.trim() || (runtime ? `native:${runtime}` : "");
      const catalogRows = collectCatalogModelsForCandidate(launcher, channel, opts.execCatalog, providers, opts.listOf);
      const resolved = resolveModelVariants(cand.spec?.model ?? "", cand.spec?.effort ?? "", catalogRows, engine);
      const dedupKey = `${launcher}::${resolved.baseModel.toLowerCase()}`;

      const unavailableReason =
        prov?.unavailable ||
        (providers.length > 0 && launcher && !prov ? "当前会话暂不支持切换到该能力池" : undefined);

      // When expandChannelModels is enabled and a candidate has no pinned model (""),
      // defer to Pass 2 so its channel models are expanded instead of a generic "默认模型" stub.
      const expandOpenCandidate = Boolean(opts.expandChannelModels && !cand.spec?.model?.trim() && catalogRows.length > 0);
      if (!expandOpenCandidate && !seenKeys.has(dedupKey)) {
        seenKeys.add(dedupKey);
        const isPrimary = models.length === 0;
        models.push({
          key: `${pool.id}:${i}:${dedupKey}`,
          model: resolved.model,
          baseModel: resolved.baseModel,
          label: resolved.label,
          launcher,
          runtime,
          channel,
          engine,
          effort: resolved.effort,
          efforts: resolved.efforts,
          variants: resolved.variants,
          concreteIds: resolved.concreteIds,
          primary: isPrimary,
          source: isPrimary ? "primary" : "fallback",
          unavailable: unavailableReason,
        });
      }

      if (opts.expandChannelModels && catalogRows.length > 0) {
        expandedInputs.push({ index: i, cand, launcher, runtime, engine, channel, catalogRows, unavailableReason });
      }
    }

    // Pass 2: append remaining multi-model channel entries exposed by the pool's candidates.
    for (const item of expandedInputs) {
      const expandOpenCandidate = !item.cand.spec?.model?.trim();
      for (const row of item.catalogRows) {
        const catResolved = resolveModelVariants(row.id, item.cand.spec?.effort ?? "", item.catalogRows, item.engine);
        const catKey = `${item.launcher}::${catResolved.baseModel.toLowerCase()}`;
        if (seenKeys.has(catKey)) continue;
        seenKeys.add(catKey);
        const isPrimary = models.length === 0;
        models.push({
          key: `${pool.id}:${item.index}:ch:${catKey}`,
          model: catResolved.model,
          baseModel: catResolved.baseModel,
          label: catResolved.label,
          launcher: item.launcher,
          runtime: item.runtime,
          channel: item.channel,
          engine: item.engine,
          effort: catResolved.effort,
          efforts: catResolved.efforts,
          variants: catResolved.variants,
          concreteIds: catResolved.concreteIds,
          primary: isPrimary,
          source: isPrimary && expandOpenCandidate ? "primary" : "channel",
          unavailable: item.unavailableReason,
        });
      }
    }

    const firstAvailable = models.find((m) => !m.unavailable && m.launcher);
    const firstEngine = models[0]?.engine || "claude";
    out.push({
      pool,
      id: pool.id,
      name: pool.name || pool.id,
      engine: firstEngine,
      readyCount: pool.ready_machines?.length ?? 0,
      models,
      available: Boolean(firstAvailable),
      unavailable: firstAvailable ? undefined : models[0]?.unavailable || "当前电脑暂不支持此能力池",
    });
  }
  return out;
}

/** Resolves the concrete backend model ID when choosing an effort level on a pool model choice. */
export function concreteModelForPoolChoice(choice: PoolModelChoice, effort: string): string {
  if (!choice.variants) return choice.model;
  const clean = effort.trim().toLowerCase();
  if (clean && choice.variants[clean]) return choice.variants[clean]!;
  if (clean && choice.efforts.length > 0) {
    const target = effortRank(clean);
    let best = choice.efforts[0]!;
    let bestDist = Math.abs(effortRank(best) - target);
    for (const c of choice.efforts.slice(1)) {
      const d = Math.abs(effortRank(c) - target);
      if (d < bestDist) {
        best = c;
        bestDist = d;
      }
    }
    return choice.variants[best] ?? choice.model;
  }
  return choice.variants.medium ?? choice.variants[choice.efforts[0]!] ?? choice.model;
}

/** Finds the pool & model choice matching a currently running launcher + model setup. */
export function matchActivePoolChoice(
  options: readonly ResolvedPoolOption[],
  current: { launcher?: string; model?: string; effort?: string },
): { option: ResolvedPoolOption; choice: PoolModelChoice } | null {
  const curLauncher = (current.launcher ?? "").trim();
  const curModel = (current.model ?? "").trim().toLowerCase();
  if (!curLauncher && !curModel) return null;

  // 1. Exact launcher + model (or effort-variant sibling) match.
  for (const opt of options) {
    for (const choice of opt.models) {
      if (curLauncher && choice.launcher && choice.launcher !== curLauncher) continue;
      if (!curModel) continue;
      if (
        choice.model.toLowerCase() === curModel ||
        choice.baseModel.toLowerCase() === curModel ||
        choice.concreteIds.some((cid) => cid.toLowerCase() === curModel)
      ) {
        return { option: opt, choice };
      }
    }
  }
  // 2. Launcher match when pool inherits default model (model === "").
  if (curLauncher) {
    for (const opt of options) {
      for (const choice of opt.models) {
        if (choice.launcher === curLauncher && !choice.model) {
          return { option: opt, choice };
        }
      }
    }
  }
  return null;
}
