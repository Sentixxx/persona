import { describe, expect, it } from "vitest";
import { ApiError } from "../../lib/api";
import type { ExecutionCatalog } from "../../lib/execution";
import type { ExecutionPoolView } from "../../lib/execution-pools";
import type { ModelProvider, ModelPurpose } from "../../lib/model-config";
import {
  availableModelsForRoute,
  buildGatewayProbeBody,
  classifyPool,
  classifyPoolModelFetchError,
  defaultPullMachineForTool,
  displayModelForSelected,
  draftToPoolConfig,
  effortsForRoute,
  eligibleProvidersForPurpose,
  emptyPoolDraft,
  foldChannelModels,
  formatContextWindow,
  isPoolCompatibleWithPurpose,
  localModelsCacheKey,
  matchPoolForPurpose,
  poolSubtitle,
  poolToDraft,
  probeApiForEndpoints,
  resolveConcreteModelForEffort,
  resolvePoolBindingForPurpose,
  resolveRouteModelCatalog,
  rewriteModelsForEffort,
  routeModels,
  routeSourceOf,
  routeToCandidate,
  switchRouteCliTool,
  switchRouteProvider,
  switchRouteSource,
} from "./helpers";
import { executionPoolsModule } from "./module";

describe("execution-pools module", () => {
  it("exposes pools, providers, and topology routes and sidebar entries", () => {
    expect(executionPoolsModule.id).toBe("execution-pools");
    expect(executionPoolsModule.routes?.map((r) => r.base)).toEqual(["pools", "providers", "topology"]);
    expect(executionPoolsModule.navItems?.map((n) => n.path)).toEqual(["/pools", "/topology", "/providers"]);
  });

  it("classifies local, gateway, hybrid, and pure API pools accurately", () => {
    const base: ExecutionPoolView = {
      id: "p1",
      name: "Claude Local",
      kind: "node",
      candidates: [{ spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6" } }],
      ready_machines: ["local"],
      active_tasks: 0,
      available_slots: 4,
    };
    expect(classifyPool(base)).toBe("local");

    expect(
      classifyPool({
        ...base,
        id: "p2",
        kind: "api",
        candidates: [{ spec: { channel: "demo-gw", model: "claude-sonnet-4-6" } }],
      }),
    ).toBe("api");

    expect(
      classifyPool({
        ...base,
        id: "p3",
        candidates: [
          { spec: { runtime: "claude", channel: "native:claude", model: "claude-sonnet-4-6" } },
          { spec: { runtime: "codex", channel: "demo-gw", model: "gpt-5.4" } },
        ],
      }),
    ).toBe("hybrid");
  });

  it("round-trips draft <-> ExecutionPoolConfig cleanly for local and gateway routes", () => {
    const draft = emptyPoolDraft({ name: "Antigravity 本机登录", source: "local", cliTool: "agy", model: "gemini-2.5-pro", effort: "high" });
    draft.routes.push({
      source: "gateway",
      cliTool: "",
      provider: "demo-gw",
      model: "gpt-5.4",
      effort: "medium",
      launcher: "",
      speed: "",
      permissionMode: "",
    });
    const cfg = draftToPoolConfig(draft, new Set());
    expect(cfg.id).toBe("antigravity");
    expect(cfg.candidates).toHaveLength(2);
    expect(cfg.candidates?.[0]?.spec).toEqual({ runtime: "agy", channel: "native:agy", model: "gemini-2.5-pro", effort: "high" });
    expect(cfg.candidates?.[1]?.spec).toEqual({ runtime: undefined, channel: "demo-gw", model: "gpt-5.4", effort: "medium" });

    const back = poolToDraft({ ...cfg, ready_machines: [], active_tasks: 0, available_slots: 0 });
    expect(back.routes[0]?.source).toBe("local");
    expect(back.routes[0]?.cliTool).toBe("agy");
    expect(back.routes[1]?.source).toBe("gateway");
    expect(back.routes[1]?.provider).toBe("demo-gw");
  });

  it("expands and regroups multiple fallback models on a single supply route", () => {
    const draft = emptyPoolDraft({
      name: "Claude 多模型池",
      source: "gateway",
      provider: "demo-gw",
      cliTool: "claude",
      models: ["claude-opus-5", "claude-sonnet-5", "claude-haiku-5"],
      effort: "high",
    });
    const cfg = draftToPoolConfig(draft, new Set());
    expect(cfg.candidates).toHaveLength(3);
    expect(cfg.candidates?.map((c) => c.spec?.model)).toEqual(["claude-opus-5", "claude-sonnet-5", "claude-haiku-5"]);
    expect(cfg.candidates?.every((c) => c.spec?.channel === "demo-gw" && c.spec?.runtime === "claude")).toBe(true);

    const view: ExecutionPoolView = { ...cfg, ready_machines: ["local"], active_tasks: 0, available_slots: -1 };
    expect(poolSubtitle(view)).toBe("demo-gw · claude-opus-5 (+2 备选)");

    const back = poolToDraft(view);
    expect(back.routes).toHaveLength(1);
    expect(routeModels(back.routes[0]!)).toEqual(["claude-opus-5", "claude-sonnet-5", "claude-haiku-5"]);
  });

  it("resolves and matches default slot bindings against model-config providers", () => {
    const providers: ModelProvider[] = [
      { id: "launcher.claude", name: "Claude Code", kind: "launcher", agent: "claude" },
      { id: "launcher.agy", name: "Antigravity CLI", kind: "launcher", agent: "agy" },
    ];
    const pool: ExecutionPoolView = {
      id: "claude-local",
      name: "Claude 本机登录",
      kind: "node",
      candidates: [
        routeToCandidate(
          { source: "local", cliTool: "claude", provider: "", model: "claude-sonnet-4-6", effort: "high", launcher: "", speed: "", permissionMode: "" },
          "node",
        ),
      ],
      ready_machines: ["local"],
      active_tasks: 0,
      available_slots: 4,
    };
    const purpose: ModelPurpose = {
      id: "assistant.main",
      name: "主对话",
      group: "headless",
      kind: "launcher",
      override: { provider: "launcher.claude", model: "claude-sonnet-4-6", effort: "high" },
      effective: { provider: "launcher.claude", model: "claude-sonnet-4-6", effort: "high" },
      revision: 1,
    };
    const binding = resolvePoolBindingForPurpose(pool, purpose, providers, null);
    expect(binding?.providerId).toBe("launcher.claude");
    expect(binding?.model).toBe("claude-sonnet-4-6");
    expect(matchPoolForPurpose(purpose, [pool], providers, null)).toBe("pool:claude-local");
  });

  it("enforces strict node vs pure-API pool isolation per purpose kind", () => {
    const providers: ModelProvider[] = [
      { id: "launcher.gw-api-messages", name: "gw-api-messages", kind: "api", api: "messages" },
      { id: "launcher.gw-claude", name: "gw-claude", kind: "launcher", agent: "claude" },
      { id: "launcher.claude", name: "Claude Code", kind: "launcher", agent: "claude" },
    ];
    const nodePool: ExecutionPoolView = {
      id: "claude-node",
      name: "Claude 节点池",
      kind: "node",
      candidates: [{ spec: { runtime: "claude", channel: "gw", model: "claude-sonnet-5" } }],
      ready_machines: ["local"],
      active_tasks: 0,
      available_slots: 4,
    };
    const apiPool: ExecutionPoolView = {
      id: "fast-api",
      name: "Haiku 纯 API 池",
      kind: "api",
      candidates: [{ spec: { channel: "gw", model: "claude-haiku-5" } }],
      ready_machines: [],
      active_tasks: 0,
      available_slots: -1,
    };
    const apiPurpose: ModelPurpose = {
      id: "inbox.triage",
      name: "收件箱分拣",
      group: "api",
      kind: "api",
      override: { provider: "launcher.gw-api-messages", model: "claude-haiku-5" },
      effective: { provider: "launcher.gw-api-messages", model: "claude-haiku-5" },
      revision: 1,
    };
    const launcherPurpose: ModelPurpose = {
      id: "assistant.supervise",
      name: "后台督办",
      group: "headless",
      kind: "launcher",
      override: { provider: "launcher.gw-claude", model: "claude-sonnet-5" },
      effective: { provider: "launcher.gw-claude", model: "claude-sonnet-5" },
      revision: 1,
    };

    // api purpose strictly requires pure API pools and direct-API providers
    expect(isPoolCompatibleWithPurpose(apiPool, apiPurpose)).toBe(true);
    expect(isPoolCompatibleWithPurpose(nodePool, apiPurpose)).toBe(false);
    expect(resolvePoolBindingForPurpose(nodePool, apiPurpose, providers, null)).toBeNull();
    expect(resolvePoolBindingForPurpose(apiPool, apiPurpose, providers, null)?.providerId).toBe("launcher.gw-api-messages");
    expect(eligibleProvidersForPurpose(apiPurpose, providers).map((p) => p.id)).toEqual(["launcher.gw-api-messages"]);
    expect(matchPoolForPurpose(apiPurpose, [nodePool, apiPool], providers, null)).toBe("pool:fast-api");

    // launcher purpose strictly requires node pools and rejects pure API pools
    expect(isPoolCompatibleWithPurpose(nodePool, launcherPurpose)).toBe(true);
    expect(isPoolCompatibleWithPurpose(apiPool, launcherPurpose)).toBe(false);
    expect(resolvePoolBindingForPurpose(apiPool, launcherPurpose, providers, null)).toBeNull();
  });

  it("merges gateway models ahead of fallback chips", () => {
    const models = availableModelsForRoute(
      { source: "gateway", cliTool: "", provider: "demo", model: "", effort: "", launcher: "", speed: "", permissionMode: "" },
      [{ name: "demo", base_url: "https://example.com", endpoints: [{ protocol: "anthropic_messages" }], models: [{ canonical: "custom-model-v1" }] }],
      null,
    );
    expect(models[0]).toBe("custom-model-v1");
  });

  it("builds gateway discovery probe payloads for new and stored gateways", () => {
    expect(probeApiForEndpoints([{ protocol: "anthropic_messages" }, { protocol: "openai_responses" }])).toBe("messages");
    expect(probeApiForEndpoints([{ protocol: "openai_responses" }])).toBe("responses");
    expect(probeApiForEndpoints([{ protocol: "openai_chat" }])).toBe("chat");

    const newBody = buildGatewayProbeBody({
      baseUrl: "https://gw.example.com",
      apiKey: "sk-demo",
      endpoints: [{ protocol: "openai_chat" }],
    });
    expect(newBody).toEqual({
      base_url: "https://gw.example.com",
      api: "chat",
      auth: "auto",
      api_key: "sk-demo",
    });

    const storedBody = buildGatewayProbeBody({
      baseUrl: "https://gw.example.com/",
      storedBaseUrl: "https://gw.example.com",
      storedAlias: "demo-claude",
      endpoints: [{ protocol: "anthropic_messages" }],
    });
    expect(storedBody).toEqual({
      base_url: "https://gw.example.com/",
      api: "messages",
      auth: "auto",
      name: "demo-claude",
    });

    expect(formatContextWindow(200_000)).toBe("200k");
    expect(formatContextWindow(1_000_000)).toBe("1M");
  });

  it("classifies prefix-free native candidates as local and preserves slash-prefixed model IDs", () => {
    expect(routeSourceOf({ spec: { runtime: "claude", model: "claude-sonnet-4-6" } }, "node")).toBe("local");
    expect(routeSourceOf({ spec: { runtime: "codex" }, launcher: "gw-codex" }, "node")).toBe("auto");

    const draft = emptyPoolDraft({
      kind: "api",
      name: "Seed API",
      source: "gateway",
      provider: "super-relay",
      models: ["super-relay/model_api/seed-serving-dev-test-20261128", "model_api/seed-serving-dev-test-20261128"],
    });
    const cfg = draftToPoolConfig(draft, new Set());
    expect(cfg.candidates?.map((c) => c.spec?.model)).toEqual([
      "super-relay/model_api/seed-serving-dev-test-20261128",
      "model_api/seed-serving-dev-test-20261128",
    ]);
  });

  it("clears stale launcher and incompatible models when switching source, CLI engine, or gateway provider", () => {
    const execCatalog: ExecutionCatalog = {
      runtimes: [{ runtime: "claude" }, { runtime: "codex" }, { runtime: "agy" }],
      channels: [
        { name: "native:claude", kind: "native", runtime: "claude", models: [{ canonical: "claude-opus-4-6" }] },
        { name: "native:agy", kind: "native", runtime: "agy", models: [{ canonical: "gemini-4-neon", name: "Gemini 4 Neon" }] },
        { name: "gw-openai", kind: "managed", runtimes: ["codex"], model_policy: { mode: "fixed" }, models: [{ canonical: "gpt-5.4" }] },
        { name: "super-relay", kind: "managed", runtimes: ["claude", "codex"], model_policy: { mode: "passthrough" }, models: [{ canonical: "claude-sonnet-4-6" }] },
      ],
      machines: [{ machine: "m1", online: true, known: true, runtimes: ["agy", "claude"], channels: ["native:agy", "native:claude"] }],
      aliases: [],
    };
    const channels = [
      { name: "gw-openai", base_url: "https://openai.example.com", endpoints: [{ protocol: "openai_responses" }], model_policy: { mode: "fixed" as const }, models: [{ canonical: "gpt-5.4" }] },
      { name: "super-relay", base_url: "https://relay.example.com", endpoints: [{ protocol: "anthropic_messages" }], model_policy: { mode: "passthrough" as const }, models: [{ canonical: "claude-sonnet-4-6" }] },
    ];

    // Switching local CLI engine claude -> agy clears stale launcher and claude model.
    const localClaude = {
      source: "local" as const,
      cliTool: "claude",
      provider: "",
      model: "claude-opus-4-6",
      models: ["claude-opus-4-6"],
      effort: "high",
      launcher: "claude",
      speed: "",
      permissionMode: "",
    };
    const localAgy = switchRouteCliTool(localClaude, "agy", channels, execCatalog);
    expect(localAgy.cliTool).toBe("agy");
    expect(localAgy.launcher).toBe("");
    expect(routeModels(localAgy)).toEqual([]);

    // Switching local -> gateway clears stale native launcher and incompatible model.
    const asGw = switchRouteSource(localClaude, "gateway", channels, execCatalog);
    expect(asGw.source).toBe("gateway");
    expect(asGw.provider).toBe("super-relay");
    expect(asGw.launcher).toBe("");
    expect(routeModels(asGw)).toEqual([]);

    // Switching gateway -> fixed gateway drops unlisted models and incompatible cliTool; passthrough keeps slash-prefixed IDs.
    const gwRelay = {
      ...asGw,
      cliTool: "claude",
      provider: "super-relay",
      model: "super-relay/model_api/seed-serving-dev-test-20261128",
      models: ["super-relay/model_api/seed-serving-dev-test-20261128"],
      launcher: "super-relay-claude",
    };
    const toFixed = switchRouteProvider(gwRelay, "gw-openai", channels, execCatalog);
    expect(toFixed.launcher).toBe("");
    expect(toFixed.cliTool).toBe("");
    expect(routeModels(toFixed)).toEqual([]);

    const backToPassthrough = switchRouteProvider(
      { ...toFixed, model: "super-relay/model_api/seed-serving-dev-test-20261128", models: ["super-relay/model_api/seed-serving-dev-test-20261128"] },
      "super-relay",
      channels,
      execCatalog,
    );
    expect(routeModels(backToPassthrough)).toEqual(["super-relay/model_api/seed-serving-dev-test-20261128"]);

    // Live native models take over completely without mixing in stale fallback chips.
    const agyCatalog = resolveRouteModelCatalog(localAgy, channels, execCatalog, {
      agy: { models: [{ canonical: "gemini-4-neon", name: "Gemini 4 Neon" }], machines: ["m1"] },
    });
    expect(agyCatalog.live).toBe(true);
    expect(agyCatalog.models).toEqual(["gemini-4-neon"]);
    expect(agyCatalog.machines).toEqual(["m1"]);
  });

  it("classifies quota_exhausted, node_offline, native_auth_or_empty, and gateway errors distinctly", () => {
    expect(
      classifyPoolModelFetchError(new ApiError(429, "quota_exhausted: resets 14:52 UTC", { code: "quota_exhausted" })).kind,
    ).toBe("quota_exhausted");
    expect(
      classifyPoolModelFetchError(new ApiError(503, "all computers offline", { code: "node_offline" })).kind,
    ).toBe("node_offline");
    expect(
      classifyPoolModelFetchError(new ApiError(401, "not signed in", { code: "not_logged_in" })).kind,
    ).toBe("native_auth_or_empty");
    expect(
      classifyPoolModelFetchError(new ApiError(400, "claude_artifacts_enabled: set enableArtifact=false", {})).kind,
    ).toBe("gateway_error");
  });

  it("folds effort-suffixed variants into base models, syncs concrete IDs on effort change, and isolates per-machine catalogs", () => {
    const options = foldChannelModels([
      { canonical: "gemini-4-neon-high", name: "Gemini 4 Neon (High)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "high" },
      { canonical: "gemini-4-neon-xhigh", name: "Gemini 4 Neon (XHigh)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "xhigh" },
      { canonical: "gemini-4-neon-medium", name: "Gemini 4 Neon (Medium)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "medium" },
      { canonical: "gemini-4-neon-low", name: "Gemini 4 Neon (Low)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "low" },
      { canonical: "gemini-pro-orchestrator-neon", name: "Orchestrator (Neon)" },
      { canonical: "claude-opus-5-5-low", name: "Claude Opus 5.5 (Low)", efforts: ["low", "medium", "high"], default_effort: "low" },
      { canonical: "claude-opus-5-5-medium", name: "Claude Opus 5.5 (Medium)", efforts: ["low", "medium", "high"], default_effort: "medium" },
      { canonical: "claude-opus-5-5-high", name: "Claude Opus 5.5 (High)", efforts: ["low", "medium", "high"], default_effort: "high" },
    ]);
    expect(options.map((o) => o.id)).toEqual(["gemini-4-neon", "gemini-pro-orchestrator-neon", "claude-opus-5-5"]);
    expect(options[0]?.label).toBe("Gemini 4 Neon");
    expect(options[0]?.efforts).toEqual(["low", "medium", "high", "xhigh"]);
    expect(resolveConcreteModelForEffort(options[0]!, "")).toBe("gemini-4-neon-medium");
    expect(resolveConcreteModelForEffort(options[0]!, "xhigh")).toBe("gemini-4-neon-xhigh");
    expect(displayModelForSelected("gemini-4-neon-xhigh", options)).toMatchObject({
      baseId: "gemini-4-neon",
      variantEffort: "xhigh",
    });

    // Rewriting effort to xhigh picks xhigh on gemini-4-neon and nearest supported (high) on claude-opus-5-5.
    expect(rewriteModelsForEffort(["gemini-4-neon-medium", "claude-opus-5-5-medium"], "xhigh", options)).toEqual([
      "gemini-4-neon-xhigh",
      "claude-opus-5-5-high",
    ]);
    // Dynamic effort choices for gemini-4-neon include xhigh and omit unsupported max.
    expect(effortsForRoute(["gemini-4-neon-medium"], options, "agy").map((e) => e.id)).toEqual([
      "",
      "low",
      "medium",
      "high",
      "xhigh",
    ]);

    // Per-machine catalog scope strictly isolates local from merged multi-machine execCatalog models.
    const execCatalog: ExecutionCatalog = {
      runtimes: [{ runtime: "codex" }],
      channels: [
        {
          name: "native:codex",
          kind: "native",
          runtime: "codex",
          models: [{ canonical: "gpt-6.2-sol" }, { canonical: "super-relay/model_api/seed" }],
        },
      ],
      machines: [
        { machine: "devbox", name: "Devbox", online: true, known: true, runtimes: ["codex"], channels: ["native:codex"] },
        { machine: "local", name: "Local", online: true, known: true, runtimes: ["codex"], channels: ["native:codex"] },
      ],
      aliases: [],
    };
    expect(defaultPullMachineForTool(execCatalog, [], "codex")).toBe("local");

    const localRoute = {
      source: "local" as const,
      cliTool: "codex",
      provider: "",
      model: "",
      models: [],
      effort: "",
      launcher: "",
      speed: "",
      permissionMode: "",
    };
    const localOnly = resolveRouteModelCatalog(
      localRoute,
      [],
      execCatalog,
      {
        [localModelsCacheKey("codex", "local")]: {
          models: [{ canonical: "gpt-6.2-sol" }],
          machines: ["local"],
        },
      },
      {},
      "local",
    );
    expect(localOnly.live).toBe(true);
    expect(localOnly.models).toEqual(["gpt-6.2-sol"]);
    expect(localOnly.machines).toEqual(["local"]);
  });
});
