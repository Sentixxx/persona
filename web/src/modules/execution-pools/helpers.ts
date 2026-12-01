import { api } from "../../lib/api";
import type { ChannelConfig, ChannelEndpoint, ExecutionCatalog } from "../../lib/execution";
import type { ProviderModel } from "../../lib/providers";
import {
  eligibleProvidersForPurpose,
  isPoolCompatibleWithPurpose,
  matchPoolForPurpose,
  requiredPoolKindForPurpose,
  resolvePoolBindingForPurpose,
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
  matchPoolForPurpose,
  requiredPoolKindForPurpose,
  resolvePoolBindingForPurpose,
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

export const EFFORT_CHOICES: ReadonlyArray<{ id: string; label: string }> = [
  { id: "", label: "自动" },
  { id: "low", label: "低" },
  { id: "medium", label: "中" },
  { id: "high", label: "高" },
  { id: "max", label: "极致" },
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

export function routeSourceOf(c: ExecutionPoolCandidate, kind: ExecutionPoolKind): RouteSource {
  if (kind === "api") return "gateway";
  const ch = c.spec?.channel || "";
  if (isNativeChannel(ch)) return "local";
  if (ch) return "gateway";
  if (c.launcher && ["claude", "codex", "agy", "grok"].includes(c.launcher)) return "local";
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

/** Collects quick-pick model chips for a route from the selected managed channel, exec catalog, or built-in defaults. */
export function availableModelsForRoute(
  route: RouteDraft,
  managedChannels: readonly ChannelConfig[],
  execCatalog: ExecutionCatalog | null,
): string[] {
  const out: string[] = [];
  const push = (m?: string) => {
    const clean = m?.trim();
    if (clean && !out.includes(clean)) out.push(clean);
  };

  if (route.source === "gateway" && route.provider) {
    const managed = managedChannels.find((c) => c.name === route.provider);
    for (const m of managed?.models ?? []) push(m.canonical);
    const supply = execCatalog?.channels?.find((c) => c.name === route.provider);
    for (const m of supply?.models ?? []) push(m.canonical);
  } else if (route.source === "local" && route.cliTool) {
    const supply = execCatalog?.channels?.find((c) => c.name === `native:${route.cliTool}`);
    for (const m of supply?.models ?? []) push(m.canonical);
  } else {
    for (const ch of managedChannels) {
      for (const m of ch.models ?? []) push(m.canonical);
    }
  }

  for (const fallback of DEFAULT_MODEL_CHIPS) {
    if (route.source === "local" && route.cliTool) {
      const eng = inferEngine([fallback]);
      if (eng && eng !== route.cliTool) continue;
    }
    push(fallback);
  }
  return out;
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
