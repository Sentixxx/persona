import { ApiError, api, errorText } from "../../lib/api";
import {
  refreshExecutionChannelModels,
  type ChannelConfig,
  type ChannelEndpoint,
  type ChannelModel,
  type ExecutionCatalog,
  type NativeMachineModelGroup,
} from "../../lib/execution";
import { effortVariantBase } from "../../lib/launcher-models";
import { defaultVariant, groupVariants, variantName } from "../../lib/model-variant-groups";
import type { ProviderModel } from "../../lib/providers";
import {
  eligibleProvidersForPurpose,
  isPoolCompatibleWithPurpose,
  requiredPoolKindForPurpose,
  type ExecutionPoolCandidate,
  type ExecutionPoolConfig,
  type ExecutionPoolKind,
  type ExecutionPoolMemberMode,
  type ExecutionPoolView,
  type SlotBindingTarget,
} from "../../lib/execution-pools";
import type { ModelPurpose } from "../../lib/model-config";
import { modelPatch } from "../../lib/model-config-execution";

export {
  eligibleProvidersForPurpose,
  isPoolCompatibleWithPurpose,
  requiredPoolKindForPurpose,
  type SlotBindingTarget,
};

export type RouteSource = "local" | "gateway" | "auto";
export type PoolCategory = "hybrid" | "local" | "gateway" | "api";

export interface RouteDraft {
  source: RouteSource;
  cliTool: string; // "" = auto / unspecified runtime
  provider: string; // managed channel name
  model: string; // primary model (mirrors models[0] ?? "")
  models?: string[]; // ordered primary + fallback models within this supply route
  effort: string;
  launcher: string;
  speed: string;
  permissionMode: string;
}

/** Normalized deduplicated list of models (primary first, followed by fallback models) for a route draft. */
export function routeModels(route: Pick<RouteDraft, "model" | "models">): string[] {
  const raw = route.models !== undefined ? route.models : route.model ? [route.model] : [];
  const out: string[] = [];
  const seen = new Set<string>();
  for (const item of raw) {
    const trimmed = item.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

export interface PoolDraft {
  isNew: boolean;
  id: string;
  name: string;
  description: string;
  kind: ExecutionPoolKind;
  memberMode: ExecutionPoolMemberMode;
  machines: string[];
  routes: RouteDraft[];
  aliasesText: string;
  maxConcurrent: number;
}

export const CLI_TOOLS: ReadonlyArray<{ id: string; label: string; hint: string }> = [
  { id: "claude", label: "Claude Code", hint: "claude login · Anthropic 原生登录态" },
  { id: "codex", label: "Codex", hint: "codex login · OpenAI 原生登录态" },
  { id: "agy", label: "Antigravity", hint: "agy · Gemini ACP 原生登录态" },
  { id: "grok", label: "Grok", hint: "xAI 原生登录态" },
];

export const EFFORT_ORDER = ["none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"] as const;

export const EFFORT_LABELS: Record<string, string> = {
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

export const EFFORT_CHOICES: ReadonlyArray<{ id: string; label: string }> = [
  { id: "", label: EFFORT_LABELS[""] },
  { id: "low", label: EFFORT_LABELS.low },
  { id: "medium", label: EFFORT_LABELS.medium },
  { id: "high", label: EFFORT_LABELS.high },
  { id: "xhigh", label: EFFORT_LABELS.xhigh },
  { id: "max", label: EFFORT_LABELS.max },
];

export const CONCURRENCY_CHOICES = [0, 1, 2, 4, 8] as const;

export const PROTOCOL_OPTIONS: ReadonlyArray<{
  id: string;
  label: string;
  short: string;
  runtime?: string;
  supportsApi: boolean;
}> = [
  { id: "anthropic_messages", label: "Anthropic Messages", short: "Anthropic", runtime: "claude", supportsApi: true },
  { id: "openai_responses", label: "OpenAI Responses", short: "OpenAI Resp", runtime: "codex", supportsApi: true },
  { id: "openai_chat", label: "OpenAI Chat", short: "OpenAI Chat", supportsApi: true },
  { id: "gemini_native", label: "Gemini Native", short: "Gemini", runtime: "agy", supportsApi: false },
];

export const DEFAULT_MODEL_CHIPS = [
  "claude-sonnet-4-6",
  "claude-opus-4-6",
  "gpt-5.4",
  "gemini-2.5-pro",
  "grok-4",
] as const;

export const PERMISSION_MODES: ReadonlyArray<{ id: string; label: string }> = [
  { id: "", label: "继承默认" },
  { id: "default", label: "默认确认" },
  { id: "acceptEdits", label: "自动接受编辑" },
  { id: "plan", label: "仅规划 (Plan)" },
  { id: "bypassPermissions", label: "全自动免确认" },
];

export function isNativeChannel(channel?: string): boolean {
  return Boolean(channel && channel.startsWith("native:"));
}

export function nativeRuntimeOf(channel?: string): string {
  if (!channel || !channel.startsWith("native:")) return "";
  return channel.slice("native:".length);
}

export function inferEngine(hints: Array<string | undefined>): string {
  const joined = hints.filter(Boolean).join(" ").toLowerCase();
  if (/claude|sonnet|opus|haiku|anthropic/.test(joined)) return "claude";
  if (/codex|gpt-|openai|\bo[134]\b/.test(joined)) return "codex";
  if (/\bagy\b|antigravity|gemini/.test(joined)) return "agy";
  if (/grok|xai/.test(joined)) return "grok";
  if (/opencode/.test(joined)) return "opencode";
  if (/kimi/.test(joined)) return "kimi";
  return "";
}

export function candidatesOf(pool: ExecutionPoolView): ExecutionPoolCandidate[] {
  if (pool.candidates && pool.candidates.length > 0) return pool.candidates;
  return [{ spec: pool.spec, launcher: pool.launcher, speed: pool.speed, permission_mode: pool.permission_mode }];
}

const BUILTIN_NATIVE_RUNTIMES = new Set(["claude", "codex", "agy", "grok", "omp", "pi"]);

export function availableCliTools(
  execCatalog: ExecutionCatalog | null,
): ReadonlyArray<{ id: string; label: string; hint: string }> {
  const known = new Set(CLI_TOOLS.map((t) => t.id));
  const extra: Array<{ id: string; label: string; hint: string }> = [];
  for (const r of execCatalog?.runtimes ?? []) {
    const id = r.runtime?.trim();
    if (!id || known.has(id)) continue;
    known.add(id);
    extra.push({ id, label: id === "omp" ? "Oh My Pi" : id === "pi" ? "Pi" : id, hint: `${id} 原生登录态` });
  }
  return extra.length > 0 ? [...CLI_TOOLS, ...extra] : CLI_TOOLS;
}

export function preferredLocalCliTool(
  execCatalog: ExecutionCatalog | null,
  machines?: readonly string[],
): string {
  const scope = machines?.length ? new Set(machines) : null;
  const eligible = (execCatalog?.machines ?? []).filter((m) => !scope || scope.has(m.machine));
  const ordered = [...eligible.filter((m) => m.online), ...eligible.filter((m) => !m.online)];
  for (const m of ordered) {
    for (const ch of m.channels ?? []) {
      const rt = nativeRuntimeOf(ch);
      if (rt) return rt;
    }
  }
  return "claude";
}

export function routeSourceOf(c: ExecutionPoolCandidate, kind: ExecutionPoolKind): RouteSource {
  if (kind === "api") return "gateway";
  const ch = c.spec?.channel?.trim() || "";
  if (isNativeChannel(ch)) return "local";
  if (ch) return "gateway";
  const launcher = c.launcher?.trim() || "";
  const rt = c.spec?.runtime?.trim() || "";
  const launcherIsNative = !launcher || BUILTIN_NATIVE_RUNTIMES.has(launcher);
  if (rt && launcherIsNative) return "local";
  if (launcher && BUILTIN_NATIVE_RUNTIMES.has(launcher)) return "local";
  return "auto";
}

export function classifyPool(pool: ExecutionPoolView): PoolCategory {
  if (pool.kind === "api") return "api";
  const cands = candidatesOf(pool);
  if (cands.length > 1) {
    const sources = new Set(cands.map((c) => routeSourceOf(c, "node")));
    const engines = new Set(
      cands.map((c) => inferEngine([c.spec?.model, c.spec?.runtime, c.launcher, c.spec?.channel])).filter(Boolean),
    );
    if (sources.size > 1 || engines.size > 1) return "hybrid";
  }
  const s0 = routeSourceOf(cands[0] || {}, "node");
  return s0 === "local" ? "local" : "gateway";
}

export function poolPrimaryEngine(pool: ExecutionPoolView): string {
  const first = candidatesOf(pool)[0];
  return (
    inferEngine([
      first?.spec?.runtime,
      nativeRuntimeOf(first?.spec?.channel),
      first?.spec?.model,
      first?.launcher,
      pool.name,
      pool.id,
    ]) || "claude"
  );
}

export function poolSubtitle(pool: ExecutionPoolView): string {
  const cands = candidatesOf(pool);
  const first = cands[0];
  const models: string[] = [];
  for (const c of cands) {
    const m = c.spec?.model?.trim();
    if (m && !models.includes(m)) models.push(m);
  }
  const primaryModel = models[0] || "";
  const extraModels = models.length > 1 ? ` (+${models.length - 1} 备选)` : "";
  if (pool.kind === "api") {
    return primaryModel ? `纯 API · ${primaryModel}${extraModels}` : `纯 API · ${first?.spec?.channel || "未指定网关"}`;
  }
  const cat = classifyPool(pool);
  if (cat === "hybrid") {
    return primaryModel ? `混合 · ${primaryModel}${extraModels || ` (${cands.length} 方案)`}` : `混合 · ${cands.length} 套方案`;
  }
  if (cat === "local") {
    return primaryModel
      ? `本机登录 · ${primaryModel}${extraModels}`
      : `本机登录 · ${nativeRuntimeOf(first?.spec?.channel) || first?.spec?.runtime || "自动"}`;
  }
  const gw = first?.spec?.channel || "不限引擎";
  return primaryModel ? `${gw} · ${primaryModel}${extraModels}` : gw;
}

export function candidateToRoute(c: ExecutionPoolCandidate, kind: ExecutionPoolKind): RouteDraft {
  const source = routeSourceOf(c, kind);
  const rawCh = c.spec?.channel || "";
  const cliTool =
    kind === "api"
      ? ""
      : nativeRuntimeOf(rawCh) || c.spec?.runtime || (source === "local" ? c.launcher || "claude" : "");
  const model = c.spec?.model || "";
  return {
    source,
    cliTool,
    provider: isNativeChannel(rawCh) ? "" : rawCh,
    model,
    models: model ? [model] : [],
    effort: c.spec?.effort || "",
    launcher: c.launcher || "",
    speed: c.speed || "",
    permissionMode: c.permission_mode || "",
  };
}

export function routeToCandidate(route: RouteDraft, kind: ExecutionPoolKind, explicitModel?: string): ExecutionPoolCandidate {
  const model = (explicitModel !== undefined ? explicitModel : routeModels(route)[0] ?? "").trim() || undefined;
  const effort = route.effort.trim() || undefined;
  const launcher = route.launcher.trim() || undefined;
  const speed = route.speed.trim() || undefined;
  const permission_mode = route.permissionMode.trim() || undefined;

  if (kind === "api") {
    return {
      spec: {
        channel: route.provider.trim() || undefined,
        model,
        effort,
      },
      speed,
      permission_mode,
    };
  }
  if (route.source === "local") {
    const rt = route.cliTool.trim() || "claude";
    return {
      spec: {
        runtime: rt,
        channel: `native:${rt}`,
        model,
        effort,
      },
      launcher,
      speed,
      permission_mode,
    };
  }
  if (route.source === "gateway") {
    return {
      spec: {
        runtime: route.cliTool.trim() || undefined,
        channel: route.provider.trim() || undefined,
        model,
        effort,
      },
      launcher,
      speed,
      permission_mode,
    };
  }
  return {
    spec: {
      runtime: route.cliTool.trim() || undefined,
      model,
      effort,
    },
    launcher,
    speed,
    permission_mode,
  };
}

/** Expands one RouteDraft (with 0, 1, or multiple ordered models) into ExecutionPoolCandidate entries. */
export function routeToCandidates(route: RouteDraft, kind: ExecutionPoolKind): ExecutionPoolCandidate[] {
  const models = routeModels(route);
  if (models.length === 0) return [routeToCandidate(route, kind, "")];
  return models.map((m) => routeToCandidate(route, kind, m));
}

function routeGroupKey(r: RouteDraft): string {
  return JSON.stringify([r.source, r.cliTool, r.provider, r.effort, r.launcher, r.speed, r.permissionMode]);
}

export function poolToDraft(pool: ExecutionPoolView): PoolDraft {
  const kind: ExecutionPoolKind = pool.kind === "api" ? "api" : "node";
  // Group candidates that share the same supply route (source/provider/cliTool/effort/...) into one RouteDraft with `models[]`.
  const merged: RouteDraft[] = [];
  const byKey = new Map<string, RouteDraft>();
  for (const c of candidatesOf(pool)) {
    const row = candidateToRoute(c, kind);
    const key = routeGroupKey(row);
    const existing = byKey.get(key);
    if (existing) {
      const nextModels = routeModels({ model: "", models: [...routeModels(existing), ...routeModels(row)] });
      existing.models = nextModels;
      existing.model = nextModels[0] ?? "";
    } else {
      byKey.set(key, row);
      merged.push(row);
    }
  }
  return {
    isNew: false,
    id: pool.id,
    name: pool.name || pool.id,
    description: pool.description || "",
    kind,
    memberMode: (pool.member_mode || "auto_matching") as ExecutionPoolMemberMode,
    machines: pool.machines ? [...pool.machines] : [],
    routes: merged,
    aliasesText: (pool.aliases || []).join(", "),
    maxConcurrent: pool.max_concurrent_tasks || 0,
  };
}

export function emptyPoolDraft(preset?: Partial<RouteDraft> & { kind?: ExecutionPoolKind; name?: string }): PoolDraft {
  const kind = preset?.kind ?? "node";
  const models = routeModels({ model: preset?.model ?? "", models: preset?.models });
  return {
    isNew: true,
    id: "",
    name: preset?.name ?? "",
    description: "",
    kind,
    memberMode: "auto_matching",
    machines: [],
    routes: [
      {
        source: preset?.source ?? (kind === "api" ? "gateway" : "local"),
        cliTool: preset?.cliTool ?? (kind === "api" ? "" : "claude"),
        provider: preset?.provider ?? "",
        model: models[0] ?? "",
        models,
        effort: preset?.effort ?? "",
        launcher: "",
        speed: "",
        permissionMode: "",
      },
    ],
    aliasesText: "",
    maxConcurrent: 0,
  };
}

export function slugifyId(input: string, fallback = "pool"): string {
  const slug = input
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^[-_]+|[-_]+$/g, "")
    .slice(0, 32);
  return slug && /^[a-z0-9]/.test(slug) ? slug : fallback;
}

export function unusedSlug(base: string, fallback: string, taken: Set<string>): string {
  const root = slugifyId(base, fallback);
  if (!taken.has(root)) return root;
  for (let i = 2; i < 99; i++) {
    const candidate = `${root.slice(0, 28)}-${i}`;
    if (!taken.has(candidate)) return candidate;
  }
  return `${root.slice(0, 24)}-${Date.now().toString(36).slice(-4)}`;
}

export function draftToPoolConfig(draft: PoolDraft, existingIds: Set<string>): ExecutionPoolConfig {
  const id = draft.isNew ? unusedSlug(draft.id || draft.name, "pool", existingIds) : draft.id.trim();
  const candidates = draft.routes.flatMap((r) => routeToCandidates(r, draft.kind));
  const aliases = draft.aliasesText
    .split(/[,，\s]+/)
    .map((s) => s.trim())
    .filter(Boolean);
  return {
    id,
    name: draft.name.trim() || id,
    description: draft.description.trim() || undefined,
    kind: draft.kind,
    member_mode: draft.kind === "api" ? "auto_matching" : draft.memberMode,
    machines: draft.kind === "node" && draft.memberMode === "explicit" ? draft.machines : undefined,
    candidates,
    aliases: aliases.length > 0 ? aliases : undefined,
    max_concurrent_tasks: draft.maxConcurrent > 0 ? draft.maxConcurrent : undefined,
  };
}

export function defaultProtocolsForModel(name: string): string[] {
  const s = name.toLowerCase();
  if (/claude|sonnet|opus|haiku/.test(s)) return ["anthropic_messages"];
  if (/gpt-|codex|^o[134]/.test(s)) return ["openai_responses"];
  if (/gemini/.test(s)) return ["gemini_native"];
  return ["anthropic_messages", "openai_responses"];
}

export const ALL_MACHINES_SCOPE = "__all__";

export function localModelsCacheKey(cliTool: string, machineScope?: string): string {
  const rt = cliTool.trim();
  const scope = machineScope?.trim();
  return scope ? `${rt}::${scope}` : rt;
}

export interface NativeMachineOption {
  id: string;
  name: string;
  online: boolean;
  kind?: string;
}

/** Returns machines eligible to pull native:<cliTool> models from (preferring online machines exposing that native channel). */
export function nativeMachinesForTool(
  execCatalog: ExecutionCatalog | null,
  machines: ReadonlyArray<{ id: string; name?: string; online?: boolean; kind?: string }>,
  cliTool: string,
  explicitMachines?: readonly string[],
): NativeMachineOption[] {
  const allow = explicitMachines?.length ? new Set(explicitMachines) : null;
  const nativeCh = cliTool.trim() ? `native:${cliTool.trim()}` : "";
  const catalogById = new Map((execCatalog?.machines ?? []).map((m) => [m.machine, m]));
  const nameById = new Map<string, string>();
  const onlineById = new Map<string, boolean>();
  const kindById = new Map<string, string>();
  const order: string[] = [];
  const register = (id: string, name?: string, online?: boolean, kind?: string) => {
    if (!id || (allow && !allow.has(id))) return;
    if (!order.includes(id)) order.push(id);
    if (name && !nameById.has(id)) nameById.set(id, name);
    if (online !== undefined) onlineById.set(id, online);
    if (kind && !kindById.has(id)) kindById.set(id, kind);
  };
  for (const m of machines) register(m.id, m.name || m.id, Boolean(m.online), m.kind);
  for (const m of execCatalog?.machines ?? []) register(m.machine, m.name || m.machine, onlineById.get(m.machine) ?? m.online);

  const onlineAll = order.filter((id) => onlineById.get(id));
  const withNative = nativeCh
    ? onlineAll.filter((id) => catalogById.get(id)?.channels?.includes(nativeCh))
    : onlineAll;
  const picked = withNative.length > 0 ? withNative : onlineAll;
  return picked.map((id) => ({
    id,
    name: nameById.get(id) || id,
    online: Boolean(onlineById.get(id)),
    kind: kindById.get(id),
  }));
}

/** Default single machine to pull local sign-in models from (hub-local kind preferred when eligible, else first online). */
export function defaultPullMachineForTool(
  execCatalog: ExecutionCatalog | null,
  machines: ReadonlyArray<{ id: string; name?: string; online?: boolean; kind?: string }>,
  cliTool: string,
  explicitMachines?: readonly string[],
): string {
  const opts = nativeMachinesForTool(execCatalog, machines, cliTool, explicitMachines);
  if (opts.length === 0) return "";
  const local = opts.find((m) => m.kind === "local" || m.id === "local");
  return local ? local.id : opts[0]!.id;
}

/**
 * Re-clamps a stored per-route pull-machine scope against the currently eligible online machines so
 * going offline or unchecking a machine in explicit member mode never leaves a stale target.
 */
export function clampPullMachineScope(
  storedScope: string | undefined,
  eligible: ReadonlyArray<{ id: string }>,
  defaultMachine: string,
): string {
  const clean = storedScope?.trim() ?? "";
  if (clean === ALL_MACHINES_SCOPE) {
    return eligible.length > 1 ? ALL_MACHINES_SCOPE : eligible[0]?.id || "";
  }
  if (clean && eligible.some((m) => m.id === clean)) {
    return clean;
  }
  return defaultMachine || eligible[0]?.id || "";
}

export interface FoldedModelOption {
  /** Base display ID (e.g. "gemini-4-neon" for effort-suffixed variants, or canonical ID for standalone models). */
  id: string;
  /** Human-readable name without effort qualifier (e.g. "Gemini 4 Neon"). */
  label: string;
  /** Supported thinking efforts in canonical order. */
  efforts: string[];
  /** Default effort level (prefers "medium" for folded variants). */
  defaultEffort: string;
  /** Present when effort levels are encoded as model ID suffixes (e.g. Antigravity); maps effort -> concrete variant ID. */
  variants?: Record<string, string>;
  /** All concrete backend model IDs represented by this option. */
  concreteIds: string[];
}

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

function channelModelVariantLevel(m: ChannelModel): string | undefined {
  const def = m.default_effort?.trim().toLowerCase();
  if (def && effortVariantBase(m.canonical, def)) return def;
  for (const eff of m.efforts ?? []) {
    const clean = eff.trim().toLowerCase();
    if (clean && effortVariantBase(m.canonical, clean)) return clean;
  }
  for (const level of EFFORT_ORDER) {
    if (effortVariantBase(m.canonical, level)) return level;
  }
  return undefined;
}

function channelModelVariantBase(m: ChannelModel): string | undefined {
  const level = channelModelVariantLevel(m);
  return level ? effortVariantBase(m.canonical, level) : undefined;
}

/** Folds effort-suffixed model variants (e.g. gemini-4-neon-low/medium/high/xhigh) into one base option with variants map. */
export function foldChannelModels(models: readonly ChannelModel[]): FoldedModelOption[] {
  return groupVariants(models, channelModelVariantBase).map((group) => {
    if (group.length === 1) {
      const m = group[0]!;
      return {
        id: m.canonical,
        label: m.name?.trim() || m.canonical,
        efforts: sortEfforts(m.efforts ?? []),
        defaultEffort: m.default_effort?.trim().toLowerCase() || "",
        concreteIds: [m.canonical],
      };
    }
    const base = channelModelVariantBase(group[0]!) ?? group[0]!.canonical;
    const variants: Record<string, string> = {};
    const effortSet: string[] = [];
    for (const m of group) {
      const level = channelModelVariantLevel(m);
      if (level && !variants[level]) {
        variants[level] = m.canonical;
        effortSet.push(level);
      }
    }
    const efforts = sortEfforts(effortSet);
    const rec = defaultVariant(group, channelModelVariantLevel);
    const defaultEffort = (rec && channelModelVariantLevel(rec)) || efforts[0] || "";
    const label = variantName(
      group.map((m) => m.name?.trim() || m.canonical),
      base,
    );
    return {
      id: base,
      label,
      efforts,
      defaultEffort,
      variants,
      concreteIds: group.map((m) => m.canonical),
    };
  });
}

/** Picks the concrete backend model ID for an option given the route's chosen effort level. */
export function resolveConcreteModelForEffort(option: FoldedModelOption, effort: string): string {
  if (!option.variants) return option.id;
  const clean = effort.trim().toLowerCase();
  if (clean && option.variants[clean]) return option.variants[clean]!;
  if (clean && option.efforts.length > 0) {
    const targetRank = effortRank(clean);
    let best = option.efforts[0]!;
    let bestDist = Math.abs(effortRank(best) - targetRank);
    for (const candidate of option.efforts.slice(1)) {
      const dist = Math.abs(effortRank(candidate) - targetRank);
      if (dist < bestDist) {
        best = candidate;
        bestDist = dist;
      }
    }
    return option.variants[best] ?? option.concreteIds[0] ?? option.id;
  }
  return option.variants[option.defaultEffort] ?? option.concreteIds[0] ?? option.id;
}

/** Finds the folded option that owns a concrete model ID (or base ID). */
export function findFoldedOption(
  modelId: string,
  options: readonly FoldedModelOption[],
): FoldedModelOption | undefined {
  const clean = modelId.trim();
  if (!clean) return undefined;
  return options.find((opt) => opt.id === clean || opt.concreteIds.includes(clean));
}

/** Returns clean display info for a selected concrete model ID (stripping folded effort suffix for display). */
export function displayModelForSelected(
  modelId: string,
  options: readonly FoldedModelOption[],
): { baseId: string; variantEffort?: string; option?: FoldedModelOption } {
  const opt = findFoldedOption(modelId, options);
  if (!opt?.variants) return { baseId: modelId, option: opt };
  const variantEffort = Object.entries(opt.variants).find(([, id]) => id === modelId)?.[0];
  return { baseId: opt.id, variantEffort, option: opt };
}

/** Rewrites any selected folded-variant concrete IDs to match the newly chosen effort level. */
export function rewriteModelsForEffort(
  selectedModels: readonly string[],
  nextEffort: string,
  options: readonly FoldedModelOption[],
): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (const m of selectedModels) {
    const opt = findFoldedOption(m, options);
    const next = opt?.variants ? resolveConcreteModelForEffort(opt, nextEffort) : m;
    if (next && !seen.has(next)) {
      seen.add(next);
      out.push(next);
    }
  }
  return out;
}

/** Computes available thinking effort choices for a route based on selected models (or catalog metadata). */
export function effortsForRoute(
  selectedModels: readonly string[],
  options: readonly FoldedModelOption[],
  cliTool: string,
): ReadonlyArray<{ id: string; label: string }> {
  const matched = selectedModels
    .map((m) => findFoldedOption(m, options))
    .filter((o): o is FoldedModelOption => Boolean(o && o.efforts.length > 0));
  const pool = matched.length > 0 ? matched : options.filter((o) => o.efforts.length > 0);
  if (pool.length > 0) {
    const merged = sortEfforts(pool.flatMap((o) => o.efforts));
    if (merged.length > 0) {
      return [{ id: "", label: EFFORT_LABELS[""] }, ...merged.map((id) => ({ id, label: EFFORT_LABELS[id] ?? id }))];
    }
  }
  if (cliTool === "codex") {
    return ["", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"].map((id) => ({
      id,
      label: EFFORT_LABELS[id] ?? id,
    }));
  }
  return EFFORT_CHOICES;
}

export interface LiveNativeModelsEntry {
  models: ChannelModel[];
  gatewayModels?: ChannelModel[];
  machines: string[];
  machineGroups?: NativeMachineModelGroup[];
}

export interface FoldedMachineModelGroup {
  machineId: string;
  machineName: string;
  source: string;
  nativeOptions: FoldedModelOption[];
  gatewayOptions: FoldedModelOption[];
}

export interface RouteModelCatalog {
  /** Concrete native (or gateway) model IDs (kept for compatibility & validation). */
  models: string[];
  /** Folded model options for UI chips (effort-suffixed variants collapsed into one base model). */
  options: FoldedModelOption[];
  /** CLI-configured custom gateway/relay models separated out from native models (never mixed by default). */
  gatewayOptions: FoldedModelOption[];
  /** Per-machine folded model groups (used to render grouped by machine instead of flattening). */
  machineGroups: FoldedMachineModelGroup[];
  labels: Record<string, string>;
  /** True when models came from a live/discovered or catalog-backed list rather than static fallback chips. */
  live: boolean;
  machines: string[];
}

function isCLIGatewayModelId(m: ChannelModel): boolean {
  const id = m.canonical?.trim() ?? "";
  if (!id) return false;
  if (id.includes("/")) return true;
  const lowerName = (m.name ?? "").toLowerCase();
  return lowerName.includes("· super relay") || lowerName.includes("· routing group");
}

export function splitNativeModelsList(list: readonly ChannelModel[]): {
  native: ChannelModel[];
  gateway: ChannelModel[];
} {
  const native: ChannelModel[] = [];
  const gateway: ChannelModel[] = [];
  for (const m of list) {
    if (isCLIGatewayModelId(m)) gateway.push(m);
    else native.push(m);
  }
  return { native, gateway };
}

/** Resolves quick-pick models for a route with live/catalog models prioritized and static presets used only as fallback. */
export function resolveRouteModelCatalog(
  route: RouteDraft,
  managedChannels: readonly ChannelConfig[],
  execCatalog: ExecutionCatalog | null,
  liveLocalModels: Record<string, LiveNativeModelsEntry> = {},
  liveGatewayModels: Record<string, string[]> = {},
  machineScope?: string,
): RouteModelCatalog {
  const rawModels: ChannelModel[] = [];
  const rawGatewayModels: ChannelModel[] = [];
  const byId = new Map<string, ChannelModel>();
  const gwById = new Map<string, ChannelModel>();
  const labels: Record<string, string> = {};
  const pushInto = (list: ChannelModel[], map: Map<string, ChannelModel>, m: ChannelModel) => {
    const clean = m.canonical?.trim();
    if (!clean || clean.toLowerCase() === "default") return;
    const existing = map.get(clean);
    if (!existing) {
      const copy: ChannelModel = {
        canonical: clean,
        name: m.name?.trim() || undefined,
        efforts: m.efforts ? [...m.efforts] : undefined,
        default_effort: m.default_effort?.trim() || undefined,
      };
      map.set(clean, copy);
      list.push(copy);
    } else {
      if (!existing.name && m.name?.trim()) existing.name = m.name.trim();
      if (!existing.efforts?.length && m.efforts?.length) existing.efforts = [...m.efforts];
      if (!existing.default_effort && m.default_effort?.trim()) existing.default_effort = m.default_effort.trim();
    }
    if (m.name?.trim() && !labels[clean]) labels[clean] = m.name.trim();
  };
  const pushModel = (m: ChannelModel) => pushInto(rawModels, byId, m);
  const pushGatewayModel = (m: ChannelModel) => pushInto(rawGatewayModels, gwById, m);
  const pushId = (id?: string, name?: string) => {
    const clean = id?.trim();
    if (!clean) return;
    pushModel({ canonical: clean, name });
  };

  let machines: string[] = [];
  let machineGroups: FoldedMachineModelGroup[] = [];

  if (route.source === "gateway" && route.provider) {
    for (const id of liveGatewayModels[route.provider] ?? []) pushId(id);
    const managed = managedChannels.find((c) => c.name === route.provider);
    for (const m of managed?.models ?? []) pushModel(m);
    const supply = execCatalog?.channels?.find((c) => c.name === route.provider);
    for (const m of supply?.models ?? []) pushModel(m);
  } else if (route.source === "local" && route.cliTool) {
    const scope = machineScope?.trim();
    const ingestLiveEntry = (liveEntry: LiveNativeModelsEntry | undefined) => {
      if (!liveEntry) return;
      machines = liveEntry.machines;
      if (liveEntry.machineGroups?.length) {
        machineGroups = liveEntry.machineGroups.map((g) => {
          const split = splitNativeModelsList(g.models ?? []);
          const gwCombined = [...split.gateway, ...(g.gateway_models ?? [])];
          for (const m of split.native) pushModel(m);
          for (const m of gwCombined) pushGatewayModel(m);
          return {
            machineId: g.machine_id,
            machineName: g.machine_name?.trim() || g.machine_id,
            source: g.source || (gwCombined.length > 0 ? "native+cli_gateway" : "native"),
            nativeOptions: foldChannelModels(split.native),
            gatewayOptions: foldChannelModels(gwCombined),
          };
        });
      } else {
        const split = splitNativeModelsList(liveEntry.models ?? []);
        for (const m of split.native) pushModel(m);
        for (const m of [...split.gateway, ...(liveEntry.gatewayModels ?? [])]) pushGatewayModel(m);
      }
    };
    if (scope && scope !== ALL_MACHINES_SCOPE) {
      // Strictly scoped to one machine — never mix in merged multi-machine catalog models.
      ingestLiveEntry(liveLocalModels[localModelsCacheKey(route.cliTool, scope)]);
    } else {
      const liveEntry =
        liveLocalModels[localModelsCacheKey(route.cliTool, ALL_MACHINES_SCOPE)] ??
        liveLocalModels[route.cliTool];
      ingestLiveEntry(liveEntry);
      if (rawModels.length === 0 && rawGatewayModels.length === 0) {
        const supply = execCatalog?.channels?.find((c) => c.name === `native:${route.cliTool}`);
        const split = splitNativeModelsList(supply?.models ?? []);
        for (const m of split.native) pushModel(m);
        for (const m of split.gateway) pushGatewayModel(m);
      }
    }
  } else {
    for (const ch of managedChannels) {
      for (const m of ch.models ?? []) pushModel(m);
    }
  }

  const live = rawModels.length > 0 || rawGatewayModels.length > 0;
  if (!live) {
    for (const fallback of DEFAULT_MODEL_CHIPS) {
      if (route.source === "local" && route.cliTool) {
        const eng = inferEngine([fallback]);
        if (eng && eng !== route.cliTool) continue;
      }
      pushId(fallback);
    }
  }
  const options = foldChannelModels(rawModels);
  const gatewayOptions = foldChannelModels(rawGatewayModels);
  for (const opt of [...options, ...gatewayOptions]) {
    if (opt.label && !labels[opt.id]) labels[opt.id] = opt.label;
  }
  return {
    models: rawModels.map((m) => m.canonical),
    options,
    gatewayOptions,
    machineGroups,
    labels,
    live,
    machines,
  };
}

/** Collects quick-pick model chips for a route from the selected managed channel, exec catalog, or built-in defaults. */
export function availableModelsForRoute(
  route: RouteDraft,
  managedChannels: readonly ChannelConfig[],
  execCatalog: ExecutionCatalog | null,
): string[] {
  return resolveRouteModelCatalog(route, managedChannels, execCatalog).models;
}

export function gatewayRuntimesForChannel(
  channelName: string,
  managedChannels: readonly ChannelConfig[],
  execCatalog: ExecutionCatalog | null,
): string[] {
  const supply = execCatalog?.channels?.find((c) => c.name === channelName);
  if (supply?.runtimes?.length) return supply.runtimes;
  const managed = managedChannels.find((c) => c.name === channelName);
  if (!managed?.endpoints?.length) return [];
  const out: string[] = [];
  for (const ep of managed.endpoints) {
    const opt = PROTOCOL_OPTIONS.find((p) => p.id === ep.protocol);
    if (opt?.runtime && !out.includes(opt.runtime)) out.push(opt.runtime);
  }
  return out;
}

/** Switches supply source (local / gateway / auto), clearing stale launcher pins and incompatible models. */
export function switchRouteSource(
  route: RouteDraft,
  nextSource: RouteSource,
  managedChannels: readonly ChannelConfig[],
  execCatalog: ExecutionCatalog | null,
  opts: {
    machines?: readonly string[];
    machineScope?: string;
    liveLocalModels?: Record<string, LiveNativeModelsEntry>;
    liveGatewayModels?: Record<string, string[]>;
  } = {},
): RouteDraft {
  if (nextSource === route.source) return route;
  const currentModels = routeModels(route);

  if (nextSource === "local") {
    const tools = availableCliTools(execCatalog);
    const cliTool =
      route.cliTool && tools.some((t) => t.id === route.cliTool)
        ? route.cliTool
        : preferredLocalCliTool(execCatalog, opts.machines);
    const catalog = resolveRouteModelCatalog(
      { ...route, source: "local", cliTool, provider: "" },
      managedChannels,
      execCatalog,
      opts.liveLocalModels,
      opts.liveGatewayModels,
      opts.machineScope,
    );
    const kept = catalog.live ? currentModels.filter((m) => catalog.models.includes(m)) : [];
    const allowedEfforts = effortsForRoute(kept, catalog.options, cliTool).map((e) => e.id);
    const effort = route.effort && allowedEfforts.includes(route.effort) ? route.effort : "";
    return {
      ...route,
      source: "local",
      cliTool,
      provider: "",
      launcher: "",
      effort,
      models: kept,
      model: kept[0] ?? "",
    };
  }

  if (nextSource === "gateway") {
    const compatible = route.cliTool
      ? managedChannels.find((ch) => {
          const rts = gatewayRuntimesForChannel(ch.name, managedChannels, execCatalog);
          return rts.length === 0 || rts.includes(route.cliTool);
        })
      : undefined;
    const picked = managedChannels.find((c) => c.name === route.provider) ?? compatible ?? managedChannels[0];
    const provider = picked?.name ?? "";
    const rts = provider ? gatewayRuntimesForChannel(provider, managedChannels, execCatalog) : [];
    const cliTool = route.cliTool && (rts.length === 0 || rts.includes(route.cliTool)) ? route.cliTool : "";
    const catalog = resolveRouteModelCatalog(
      { ...route, source: "gateway", cliTool, provider },
      managedChannels,
      execCatalog,
      opts.liveLocalModels,
      opts.liveGatewayModels,
    );
    const kept = catalog.live ? currentModels.filter((m) => catalog.models.includes(m)) : [];
    return {
      ...route,
      source: "gateway",
      provider,
      cliTool,
      launcher: "",
      models: kept,
      model: kept[0] ?? "",
    };
  }

  return {
    ...route,
    source: "auto",
    provider: "",
    launcher: "",
  };
}

/** Switches the CLI engine on a route, always clearing stale launcher pins and incompatible local models. */
export function switchRouteCliTool(
  route: RouteDraft,
  nextCliTool: string,
  managedChannels: readonly ChannelConfig[],
  execCatalog: ExecutionCatalog | null,
  opts: {
    machineScope?: string;
    liveLocalModels?: Record<string, LiveNativeModelsEntry>;
    liveGatewayModels?: Record<string, string[]>;
  } = {},
): RouteDraft {
  if (nextCliTool === route.cliTool) return route;
  const currentModels = routeModels(route);
  if (route.source === "local") {
    const catalog = resolveRouteModelCatalog(
      { ...route, cliTool: nextCliTool },
      managedChannels,
      execCatalog,
      opts.liveLocalModels,
      opts.liveGatewayModels,
      opts.machineScope,
    );
    const kept = catalog.live ? currentModels.filter((m) => catalog.models.includes(m)) : [];
    const allowedEfforts = effortsForRoute(kept, catalog.options, nextCliTool).map((e) => e.id);
    const effort = route.effort && allowedEfforts.includes(route.effort) ? route.effort : "";
    return {
      ...route,
      cliTool: nextCliTool,
      launcher: "",
      effort,
      models: kept,
      model: kept[0] ?? "",
    };
  }
  return {
    ...route,
    cliTool: nextCliTool,
    launcher: "",
  };
}

/** Switches the gateway provider on a route, clearing stale launcher pins and incompatible cliTool/fixed models. */
export function switchRouteProvider(
  route: RouteDraft,
  nextProvider: string,
  managedChannels: readonly ChannelConfig[],
  execCatalog: ExecutionCatalog | null,
  opts: {
    liveLocalModels?: Record<string, LiveNativeModelsEntry>;
    liveGatewayModels?: Record<string, string[]>;
  } = {},
): RouteDraft {
  if (nextProvider === route.provider) return route;
  const rts = nextProvider ? gatewayRuntimesForChannel(nextProvider, managedChannels, execCatalog) : [];
  const cliTool = route.cliTool && (rts.length === 0 || rts.includes(route.cliTool)) ? route.cliTool : "";
  const managed = managedChannels.find((c) => c.name === nextProvider);
  const supply = execCatalog?.channels?.find((c) => c.name === nextProvider);
  const policyMode =
    supply?.model_policy?.mode ??
    managed?.model_policy?.mode ??
    ((managed?.models?.length ?? supply?.models?.length ?? 0) > 0 ? "fixed" : "passthrough");
  const currentModels = routeModels(route);
  const catalog = resolveRouteModelCatalog(
    { ...route, provider: nextProvider, cliTool },
    managedChannels,
    execCatalog,
    opts.liveLocalModels,
    opts.liveGatewayModels,
  );
  const kept =
    !nextProvider
      ? []
      : policyMode === "fixed" && catalog.live
        ? currentModels.filter((m) => catalog.models.includes(m))
        : currentModels;
  return {
    ...route,
    provider: nextProvider,
    cliTool,
    launcher: "",
    models: kept,
    model: kept[0] ?? "",
  };
}

export type PoolModelFetchErrorKind =
  | "quota_exhausted"
  | "node_offline"
  | "native_auth_or_empty"
  | "gateway_error";

export interface PoolModelFetchIssue {
  kind: PoolModelFetchErrorKind;
  detail: string;
}

const QUOTA_ERROR_CODES = new Set(["quota_exhausted", "rate_limited", "rate_limit_exceeded"]);
const OFFLINE_ERROR_CODES = new Set(["node_offline", "all_offline", "machine_offline", "err_all_offline"]);
const AUTH_EMPTY_ERROR_CODES = new Set(["not_logged_in", "native_not_logged_in", "auth_required", "models_empty", "unauthenticated"]);

/** Classifies model discovery/refresh errors into quota, offline node, native auth/empty, or gateway/upstream failures. */
export function classifyPoolModelFetchError(err: unknown): PoolModelFetchIssue {
  const detail = errorText(err);
  const status = err instanceof ApiError ? err.status : 0;
  const code = (err instanceof ApiError ? err.code : "")?.toLowerCase() ?? "";

  if (status === 429 || QUOTA_ERROR_CODES.has(code) || /\b429\b|quota[_\s-]?exhausted|rate[_\s-]?limit|usage limit/i.test(detail)) {
    return { kind: "quota_exhausted", detail };
  }
  if (
    status === 503 ||
    OFFLINE_ERROR_CODES.has(code) ||
    /\ball offline\b|no online|node.*offline|computer.*offline|machine.*offline|离线/i.test(detail)
  ) {
    return { kind: "node_offline", detail };
  }
  if (
    status === 401 ||
    status === 403 ||
    AUTH_EMPTY_ERROR_CODES.has(code) ||
    /not[_\s-]?logged[_\s-]?in|unauthenticated|unauthorized|sign[_\s-]?in|login.*expired|no models|未登录/i.test(detail)
  ) {
    return { kind: "native_auth_or_empty", detail };
  }
  return { kind: "gateway_error", detail };
}

export function formatPoolModelFetchIssue(issue: PoolModelFetchIssue): string {
  switch (issue.kind) {
    case "quota_exhausted":
      return `上游配额已用尽，请稍后重试或切换线路（${issue.detail}）`;
    case "node_offline":
      return `暂无在线电脑可拉取模型列表（${issue.detail}）`;
    case "native_auth_or_empty":
      return issue.detail
        ? `本机登录态未就绪或未返回可用模型（${issue.detail}），请检查电脑上的 CLI 登录状态或手动输入模型 ID`
        : "本机登录态未就绪或未返回可用模型，请检查电脑上的 CLI 登录状态或手动输入模型 ID";
    case "gateway_error":
      return `拉取模型失败（${issue.detail}）`;
  }
}

export interface NativeModelsDiscoverResult {
  models: ChannelModel[];
  gatewayModels: ChannelModel[];
  machines: string[];
  byMachine?: Record<string, ChannelModel[]>;
  machineGroups?: NativeMachineModelGroup[];
  code?: string;
  reason?: string;
}

/** Fetches models for a native local sign-in channel ("native:<runtime>") across selected or online machines. */
export async function discoverNativeModels(
  runtime: string,
  opts: { machines?: string[]; refresh?: boolean; signal?: AbortSignal } = {},
): Promise<NativeModelsDiscoverResult> {
  const res = await refreshExecutionChannelModels(`native:${runtime}`, opts);
  return {
    models: Array.isArray(res?.models) ? res.models : [],
    gatewayModels: Array.isArray(res?.gateway_models) ? res.gateway_models : [],
    machines: Array.isArray(res?.machines) ? res.machines : [],
    byMachine: res?.by_machine,
    machineGroups: Array.isArray(res?.machine_groups) ? res.machine_groups : undefined,
    code: res?.code,
    reason: res?.reason,
  };
}

/** Builds a valid PATCH payload for /api/v1/model-config/purposes/{id}. */
export function buildPurposePatch(purpose: ModelPurpose, target: SlotBindingTarget) {
  return modelPatch(purpose, {
    provider: target.providerId,
    model: target.model,
    effort: target.effort,
    permission_mode: target.permissionMode,
    runtime: purpose.override?.runtime || purpose.effective?.runtime || "",
    config_dir: purpose.override?.config_dir || purpose.effective?.config_dir,
  });
}

export type ProbeApiKind = "messages" | "responses" | "chat";

/** Maps a managed channel's protocol endpoints to the probe API expected by /api/v1/launchers/discover & /test. */
export function probeApiForEndpoints(endpoints: readonly Pick<ChannelEndpoint, "protocol">[]): ProbeApiKind {
  const protos = new Set(endpoints.map((e) => e.protocol));
  if (protos.has("anthropic_messages")) return "messages";
  if (protos.has("openai_responses")) return "responses";
  return "chat";
}

export interface GatewayProbeInput {
  baseUrl: string;
  apiKey?: string;
  storedAlias?: string;
  storedBaseUrl?: string;
  endpoints: readonly Pick<ChannelEndpoint, "protocol">[];
  model?: string;
}

export interface GatewayDiscoverResponse {
  models: ProviderModel[];
  error?: string;
  code?: string;
}

export interface GatewayTestResponse {
  ok: boolean;
  ms?: number;
  model?: string;
  error?: string;
  code?: string;
  auth?: string;
}

/** Builds the request payload for POST /api/v1/launchers/discover or /test, reusing stored alias credentials when unchanged. */
export function buildGatewayProbeBody(input: GatewayProbeInput): Record<string, unknown> {
  const baseUrl = input.baseUrl.trim();
  const apiKey = input.apiKey?.trim() ?? "";
  const body: Record<string, unknown> = {
    base_url: baseUrl,
    api: probeApiForEndpoints(input.endpoints),
    auth: "auto",
  };
  const baseUnchanged =
    !input.storedBaseUrl || baseUrl.replace(/\/+$/, "") === input.storedBaseUrl.trim().replace(/\/+$/, "");
  if (input.storedAlias && (!apiKey || baseUnchanged)) {
    body.name = input.storedAlias;
  }
  if (apiKey) body.api_key = apiKey;
  if (input.model?.trim()) body.model = input.model.trim();
  return body;
}

/** Calls the real hub endpoint POST /api/v1/launchers/discover to fetch models directly from a gateway. */
export async function discoverGatewayModels(input: GatewayProbeInput): Promise<GatewayDiscoverResponse> {
  const res = await api<{ models?: ProviderModel[]; error?: string; code?: string }>("/launchers/discover", {
    method: "POST",
    json: buildGatewayProbeBody(input),
  });
  return {
    models: Array.isArray(res.models) ? res.models : [],
    error: res.error,
    code: res.code,
  };
}

/** Calls the real hub endpoint POST /api/v1/launchers/test to verify connectivity to a gateway. */
export async function testGatewayConnection(input: GatewayProbeInput): Promise<GatewayTestResponse> {
  return api<GatewayTestResponse>("/launchers/test", {
    method: "POST",
    json: buildGatewayProbeBody(input),
  });
}

/** Formats a token context window into a compact readable label (e.g. 200000 -> "200k", 1048576 -> "1M"). */
export function formatContextWindow(tokens?: number): string {
  if (!tokens || tokens <= 0) return "";
  if (tokens >= 1_000_000) {
    const m = tokens / 1_000_000;
    return `${Number.isInteger(m) ? m : m.toFixed(1)}M`;
  }
  return `${Math.round(tokens / 1000)}k`;
}
