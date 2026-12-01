import { describe, expect, it } from "vitest";
import type { ExecutionPoolView } from "../../lib/execution-pools";
import type { ModelProvider, ModelPurpose } from "../../lib/model-config";
import {
  availableModelsForRoute,
  buildGatewayProbeBody,
  classifyPool,
  draftToPoolConfig,
  eligibleProvidersForPurpose,
  emptyPoolDraft,
  formatContextWindow,
  isPoolCompatibleWithPurpose,
  matchPoolForPurpose,
  poolSubtitle,
  poolToDraft,
  probeApiForEndpoints,
  resolvePoolBindingForPurpose,
  routeModels,
  routeToCandidate,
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
});
