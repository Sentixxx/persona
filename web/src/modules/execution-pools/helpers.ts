import { api } from "../../lib/api";
import type { ChannelConfig, ChannelEndpoint, ExecutionCatalog } from "../../lib/execution";
import type { ProviderModel } from "../../lib/providers";
import type {
  ExecutionPoolCandidate,
  ExecutionPoolConfig,
  ExecutionPoolKind,
  ExecutionPoolMemberMode,
  ExecutionPoolView,
} from "../../lib/execution-pools";
import type { ModelProvider, ModelPurpose } from "../../lib/model-config";
import { modelPatch } from "../../lib/model-config-execution";

export type RouteSource = "local" | "gateway" | "auto";
export type PoolCategory = "hybrid" | "local" | "gateway" | "api";

export interface RouteDraft {
  source: RouteSource;
  cliTool: string; // "" = auto / unspecified runtime
  provider: string; // managed channel name
  model: string;
  effort: string;
  launcher: string;
  speed: string;
  permissionMode: string;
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
  const model = first?.spec?.model?.trim();
  if (pool.kind === "api") {
    return model ? `纯 API · ${model}` : `纯 API · ${first?.spec?.channel || "未指定网关"}`;
  }
  const cat = classifyPool(pool);
  if (cat === "hybrid") return `混合 · ${cands.length} 套方案`;
  if (cat === "local") {
    return model ? `本机登录 · ${model}` : `本机登录 · ${nativeRuntimeOf(first?.spec?.channel) || first?.spec?.runtime || "自动"}`;
  }
  const gw = first?.spec?.channel || "不限引擎";
  return model ? `${gw} · ${model}` : gw;
}

export function candidateToRoute(c: ExecutionPoolCandidate, kind: ExecutionPoolKind): RouteDraft {
  const source = routeSourceOf(c, kind);
  const rawCh = c.spec?.channel || "";
  const cliTool =
    kind === "api"
      ? ""
      : nativeRuntimeOf(rawCh) || c.spec?.runtime || (source === "local" ? c.launcher || "claude" : "");
  return {
    source,
    cliTool,
    provider: isNativeChannel(rawCh) ? "" : rawCh,
    model: c.spec?.model || "",
    effort: c.spec?.effort || "",
    launcher: c.launcher || "",
    speed: c.speed || "",
    permissionMode: c.permission_mode || "",
  };
}

export function routeToCandidate(route: RouteDraft, kind: ExecutionPoolKind): ExecutionPoolCandidate {
  const model = route.model.trim() || undefined;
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

export function poolToDraft(pool: ExecutionPoolView): PoolDraft {
  const kind: ExecutionPoolKind = pool.kind === "api" ? "api" : "node";
  return {
    isNew: false,
    id: pool.id,
    name: pool.name || pool.id,
    description: pool.description || "",
    kind,
    memberMode: (pool.member_mode || "auto_matching") as ExecutionPoolMemberMode,
    machines: pool.machines ? [...pool.machines] : [],
    routes: candidatesOf(pool).map((c) => candidateToRoute(c, kind)),
    aliasesText: (pool.aliases || []).join(", "),
    maxConcurrent: pool.max_concurrent_tasks || 0,
  };
}

export function emptyPoolDraft(preset?: Partial<RouteDraft> & { kind?: ExecutionPoolKind; name?: string }): PoolDraft {
  const kind = preset?.kind ?? "node";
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
        model: preset?.model ?? "",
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
  const candidates = draft.routes.map((r) => routeToCandidate(r, draft.kind));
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

export interface SlotBindingTarget {
  providerId: string;
  model: string;
  effort: string;
  permissionMode: string;
}

/**
 * Resolves a pool's primary supply into a concrete ModelConfiguration provider + model + effort
 * so selecting a pool in the top Default Bindings bar genuinely updates the live Hub's
 * Main Chat / Background / Default Agent model settings.
 */
export function resolvePoolBindingForPurpose(
  pool: ExecutionPoolView,
  purpose: ModelPurpose,
  providers: readonly ModelProvider[],
  execCatalog: ExecutionCatalog | null,
): SlotBindingTarget | null {
  const first = candidatesOf(pool)[0];
  if (!first) return null;
  const ch = first.spec?.channel || "";
  const rt = first.spec?.runtime || nativeRuntimeOf(ch) || first.launcher || "";
  const model = first.spec?.model || "";
  const effort = first.spec?.effort || "";
  const permissionMode = first.permission_mode || "";

  // 1. Native local CLI channel -> launcher.<rt>
  if (isNativeChannel(ch) || (!ch && rt)) {
    const launcherId = `launcher.${rt || "claude"}`;
    const matched = providers.find((p) => p.id === launcherId) ?? providers.find((p) => p.agent === rt);
    if (matched) return { providerId: matched.id, model, effort, permissionMode };
  }

  // 2. Managed channel -> match alias generated by the hub in execCatalog.aliases or providers list
  if (ch) {
    const alias = execCatalog?.aliases?.find(
      (a) => a.spec.channel === ch && (!rt || !a.spec.runtime || a.spec.runtime === rt),
    );
    if (alias) {
      const byAlias = providers.find(
        (p) => p.id === `launcher.${alias.launcher}` || p.id === alias.launcher || p.name === alias.launcher,
      );
      if (byAlias) return { providerId: byAlias.id, model, effort, permissionMode };
    }
    const wantKind = purpose.kind === "api" ? "api" : "launcher";
    const byName =
      providers.find((p) => p.kind === wantKind && (p.id === ch || p.id.endsWith(`.${ch}`) || p.id.includes(ch) || p.name === ch)) ??
      providers.find((p) => p.id === ch || p.id.endsWith(`.${ch}`) || p.name === ch);
    if (byName) return { providerId: byName.id, model, effort, permissionMode };
  }

  // 3. Explicit launcher field
  if (first.launcher) {
    const byLauncher = providers.find((p) => p.id === `launcher.${first.launcher}` || p.id === first.launcher);
    if (byLauncher) return { providerId: byLauncher.id, model, effort, permissionMode };
  }

  return null;
}

/** Finds which pool currently matches a ModelPurpose's effective binding. */
export function matchPoolForPurpose(
  purpose: ModelPurpose | undefined,
  pools: readonly ExecutionPoolView[],
  providers: readonly ModelProvider[],
  execCatalog: ExecutionCatalog | null,
): string {
  if (!purpose) return "";
  const effProvider = purpose.override?.provider || purpose.effective?.provider || "";
  const effModel = purpose.override?.model || purpose.effective?.model || "";
  if (!effProvider && !effModel) return "";

  for (const pool of pools) {
    const target = resolvePoolBindingForPurpose(pool, purpose, providers, execCatalog);
    if (!target) continue;
    if (target.providerId === effProvider && (!target.model || !effModel || target.model === effModel)) {
      return `pool:${pool.id}`;
    }
  }
  return effProvider ? `provider:${effProvider}` : "";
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
