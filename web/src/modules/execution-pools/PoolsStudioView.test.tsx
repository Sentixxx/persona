// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { ExecutionCatalog } from "../../lib/execution";
import type { ExecutionPoolCatalogView } from "../../lib/execution-pools";
import type { Session } from "../../lib/types";
import { PoolsStudioView } from "./PoolsStudioView";
import { ExecutionStudioWorkspace } from "./ExecutionStudioWorkspace";

const toast = vi.hoisted(() => vi.fn());
const storeMocks = vi.hoisted(() => ({
  assistant: null as { machine_id: string; main: string } | null,
  session: undefined as Session | undefined,
  refreshAssistant: vi.fn(),
}));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  useStore: (sel: (s: { assistant: unknown; machines: never[] }) => unknown) => sel({ assistant: storeMocks.assistant, machines: [] }),
  refresh: vi.fn(),
  getSession: () => storeMocks.session,
  refreshAssistant: (...args: unknown[]) => storeMocks.refreshAssistant(...args),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Call = { url: string; method: string; body?: Record<string, unknown> };
let calls: Call[];
let host: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("zh-Hans");
  localStorage.clear();
  toast.mockClear();
  calls = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("PoolsStudioView local sign-in model alignment", () => {
  const poolCatalog: ExecutionPoolCatalogView = {
    revision: 2,
    pools: [
      {
        id: "agy-local",
        name: "Antigravity 本机登录",
        kind: "node",
        member_mode: "auto_matching",
        candidates: [{ spec: { runtime: "agy", channel: "native:agy", model: "gemini-4-neon" }, launcher: "agy" }],
        ready_machines: ["m1"],
        active_tasks: 0,
        available_slots: -1,
      },
    ],
    rollbacks: [],
  };

  const execCatalog: ExecutionCatalog = {
    runtimes: [{ runtime: "claude" }, { runtime: "codex" }, { runtime: "agy" }],
    channels: [
      { name: "native:agy", kind: "native", runtime: "agy" },
      { name: "native:codex", kind: "native", runtime: "codex" },
    ],
    machines: [
      { machine: "m1", name: "Mac Studio", online: true, known: true, runtimes: ["agy", "codex"], channels: ["native:agy", "native:codex"] },
    ],
    aliases: [],
  };

  it("ignores an older catalog read and drops the deleted pool even before the next catalog arrives", async () => {
    const reads: Array<(response: Response) => void> = [];
    const deletes: Array<(response: Response) => void> = [];
    const first = poolCatalog.pools[0]!;
    const second = { ...first, id: "other", name: "Other pool" };
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.endsWith("/execution/pools")) return new Promise<Response>((resolve) => reads.push(resolve));
      if (init?.method === "DELETE") return new Promise<Response>((resolve) => deletes.push(resolve));
      if (url.endsWith("/execution/catalog")) return json(execCatalog);
      return json({});
    }));
    const button = (text: string) => [...host.querySelectorAll("button")].find((item) => item.textContent?.trim() === text)!;
    const name = () => host.querySelector<HTMLInputElement>("input[placeholder*='能力池名称']")?.value;
    await act(async () => root.render(<ExecutionStudioWorkspace path={[first.id]} />));
    await act(async () => button("刷新").click());
    expect(reads).toHaveLength(2);
    await act(async () => reads[1](json({ ...poolCatalog, pools: [second, first] })));
    await flush();
    expect(name()).toBe(first.name);
    await act(async () => reads[0](json({ ...poolCatalog, pools: [] })));
    await flush();
    expect(name()).toBe(first.name);
    await act(async () => button("删除").click());
    await act(async () => { button("确认删除").click(); button("确认删除").click(); });
    expect(deletes).toHaveLength(1);
    await act(async () => deletes[0](json({ ok: true, revision: 3 })));
    await flush();
    expect(name()).toBe(second.name);
    expect(host.textContent).not.toContain(first.name);
    await act(async () => reads[2](json({ revision: 3, pools: [second] })));
    await flush();
    expect(name()).toBe(second.name);
    await act(async () => button("刷新").click());
    await act(async () => reads[3](json({ revision: 4, pools: [] })));
    await flush();
    expect(name()).toBeUndefined();
  });

  it("serializes slot writes and suppresses toast and reload after unmount", async () => {
    const writes: Array<(response: Response) => void> = [];
    const reload = vi.fn(async () => {});
    const pool = { ...poolCatalog.pools[0]!, kind: "api" as const, id: "shared", candidates: [] };
    vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "PUT") return new Promise<Response>((resolve) => writes.push(resolve));
      return json({ config: { enabled: true } });
    }));
    await act(async () => root.render(
      <PoolsStudioView
        poolCatalog={{ ...poolCatalog, pools: [pool] }} execCatalog={execCatalog}
        managedChannels={[]} topology={null} modelConfig={null} machines={[]}
        onReload={reload} onOpenProviders={vi.fn()} onOpenTopology={vi.fn()}
      />,
    ));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="pool-usage-entry"]')!.click());
    const select = host.querySelector<HTMLSelectElement>('select[aria-label="自动命名"]')!;
    const change = () => {
      select.value = "pool:shared";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    };
    await act(async () => { change(); change(); });
    await flush();
    expect(writes).toHaveLength(1);
    expect([...host.querySelectorAll<HTMLSelectElement>("[data-pool-slot] select")].every((item) => item.disabled)).toBe(true);
    act(() => root.unmount());
    await act(async () => writes[0](json({ ok: true })));
    await flush();
    expect(toast).not.toHaveBeenCalled();
    expect(reload).not.toHaveBeenCalled();
  });

  it("auto-fetches native models when catalog cache is empty and supports manual refresh", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ url, method: init?.method ?? "GET", body });
      if (url.includes("/execution/channels/native%3Aagy/refresh-models")) {
        return json({
          ok: true,
          channel: "native:agy",
          machines: ["m1"],
          models: [
            { canonical: "gemini-4-neon", name: "Gemini 4 Neon" },
            { canonical: "claude-sonnet-4-6", name: "Claude Sonnet 4.6" },
          ],
        });
      }
      if (url.includes("/execution/channels/native%3Acodex/refresh-models")) {
        return json({
          ok: true,
          channel: "native:codex",
          machines: ["m1"],
          models: [{ canonical: "gpt-5.4-codex", name: "GPT-5.4 Codex" }],
        });
      }
      return json({ ok: true });
    }));

    await act(async () => {
      root.render(
        <PoolsStudioView
          poolCatalog={poolCatalog}
          execCatalog={execCatalog}
          managedChannels={[]}
          topology={null}
          modelConfig={null}
          machines={[{ id: "m1", name: "Mac Studio", online: true } as never]}
          onReload={async () => undefined}
          onOpenProviders={() => undefined}
          onOpenTopology={() => undefined}
        />,
      );
    });
    await flush();

    // Auto-fetched native:agy scoped to default machine m1 with refresh: false
    const autoCalls = calls.filter((c) => c.url.includes("native%3Aagy/refresh-models"));
    expect(autoCalls).toHaveLength(1);
    expect(autoCalls[0]?.body).toEqual({ machines: ["m1"], refresh: false });
    expect(host.textContent).toContain("已从 Mac Studio 获取 2 个本机模型");
    expect(host.textContent).toContain("claude-sonnet-4-6");

    // Manual refresh triggers refresh: true for selected machine m1
    const fetchBtn = host.querySelector('[data-testid="pool-route-fetch-local-0"]') as HTMLButtonElement;
    expect(fetchBtn).toBeTruthy();
    await act(async () => { fetchBtn.click(); });
    await flush();
    const afterManual = calls.filter((c) => c.url.includes("native%3Aagy/refresh-models"));
    expect(afterManual).toHaveLength(2);
    expect(afterManual[1]?.body).toEqual({ machines: ["m1"], refresh: true });

    // Switching CLI engine to Codex clears old agy model and auto-fetches native:codex
    const codexBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === "Codex");
    expect(codexBtn).toBeTruthy();
    await act(async () => { codexBtn!.click(); });
    await flush();

    expect(calls.some((c) => c.url.includes("native%3Acodex/refresh-models"))).toBe(true);
    expect(host.textContent).toContain("gpt-5.4-codex");
  });

  it("renders classified inline error alerts for 429 quota exhaustion and 503 offline nodes", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      calls.push({ url, method: init?.method ?? "GET" });
      if (url.includes("native%3Aagy/refresh-models")) {
        return json({ code: "quota_exhausted", error: "429 quota_exhausted: resets at 14:52 UTC" }, 429);
      }
      if (url.includes("native%3Acodex/refresh-models")) {
        return json({ code: "node_offline", error: "all computers offline" }, 503);
      }
      return json({ ok: true });
    }));

    await act(async () => {
      root.render(
        <PoolsStudioView
          poolCatalog={poolCatalog}
          execCatalog={execCatalog}
          managedChannels={[]}
          topology={null}
          modelConfig={null}
          machines={[{ id: "m1", name: "Mac Studio", online: true } as never]}
          onReload={async () => undefined}
          onOpenProviders={() => undefined}
          onOpenTopology={() => undefined}
        />,
      );
    });
    await flush();

    const quotaIssue = host.querySelector('[data-testid="pool-route-fetch-issue-0"]');
    expect(quotaIssue?.getAttribute("data-issue-kind")).toBe("quota_exhausted");
    expect(quotaIssue?.textContent).toContain("上游配额已用尽");

    const codexBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.trim() === "Codex");
    await act(async () => { codexBtn!.click(); });
    await flush();

    const offlineIssue = host.querySelector('[data-testid="pool-route-fetch-issue-0"]');
    expect(offlineIssue?.getAttribute("data-issue-kind")).toBe("node_offline");
    expect(offlineIssue?.textContent).toContain("暂无在线电脑可拉取模型列表");
  });

  it("pulls per selected machine without mixing machines and folds agy effort-suffixed variants", async () => {
    const multiMachineCatalog: ExecutionCatalog = {
      runtimes: [{ runtime: "agy" }, { runtime: "codex" }],
      channels: [
        {
          name: "native:agy",
          kind: "native",
          runtime: "agy",
          models: [{ canonical: "stale-merged-model" }],
        },
        { name: "native:codex", kind: "native", runtime: "codex" },
      ],
      machines: [
        { machine: "devbox", name: "Devbox", online: true, known: true, runtimes: ["agy", "codex"], channels: ["native:agy", "native:codex"] },
        { machine: "local", name: "本机", online: true, known: true, runtimes: ["agy", "codex"], channels: ["native:agy", "native:codex"] },
      ],
      aliases: [],
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ url, method: init?.method ?? "GET", body });
      if (url.includes("native%3Aagy/refresh-models")) {
        const reqMachines: string[] = Array.isArray(body?.machines) ? body.machines : [];
        if (reqMachines.includes("devbox")) {
          return json({
            ok: true,
            channel: "native:agy",
            machines: ["devbox"],
            models: [{ canonical: "gemini-4-carbon-high", name: "Gemini 4 Carbon (High)", efforts: ["low", "medium", "high"], default_effort: "high" }],
          });
        }
        return json({
          ok: true,
          channel: "native:agy",
          machines: ["local"],
          models: [
            { canonical: "gemini-4-neon-high", name: "Gemini 4 Neon (High)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "high" },
            { canonical: "gemini-4-neon-xhigh", name: "Gemini 4 Neon (XHigh)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "xhigh" },
            { canonical: "gemini-4-neon-medium", name: "Gemini 4 Neon (Medium)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "medium" },
            { canonical: "gemini-4-neon-low", name: "Gemini 4 Neon (Low)", efforts: ["low", "medium", "high", "xhigh"], default_effort: "low" },
          ],
        });
      }
      return json({ ok: true });
    }));

    await act(async () => {
      root.render(
        <PoolsStudioView
          poolCatalog={poolCatalog}
          execCatalog={multiMachineCatalog}
          managedChannels={[]}
          topology={null}
          modelConfig={null}
          machines={[
            { id: "devbox", name: "Devbox", online: true } as never,
            { id: "local", name: "本机", online: true } as never,
          ]}
          onReload={async () => undefined}
          onOpenProviders={() => undefined}
          onOpenTopology={() => undefined}
        />,
      );
    });
    await flush();

    // Defaults to "local" only (never stale-merged-model) and folds the 4 gemini-4-neon-* variants into 1 base chip.
    const machineSelect = host.querySelector('[data-testid="pool-route-machine-select-0"]') as HTMLSelectElement;
    expect(machineSelect?.value).toBe("local");
    expect(calls[0]?.body).toEqual({ machines: ["local"], refresh: false });
    expect(host.textContent).toContain("已从 本机 获取 1 个本机模型");
    expect(host.textContent).not.toContain("stale-merged-model");
    expect(host.textContent).not.toContain("gemini-4-neon-xhigh");
    expect(host.textContent).toContain("超高");

    // Switching machine selector to devbox pulls only devbox models.
    await act(async () => {
      machineSelect.value = "devbox";
      machineSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(calls.some((c) => JSON.stringify(c.body) === JSON.stringify({ machines: ["devbox"], refresh: false }))).toBe(true);
    expect(host.textContent).toContain("已从 Devbox 获取 1 个本机模型");
  });

  it("renders per-machine groups when 'all machines' is selected and separates CLI-configured gateway models from native models", async () => {
    const codexPoolCatalog: ExecutionPoolCatalogView = {
      revision: 3,
      pools: [
        {
          id: "codex-local",
          name: "Codex 本机登录",
          kind: "node",
          member_mode: "auto_matching",
          candidates: [{ spec: { runtime: "codex", channel: "native:codex" } }],
          ready_machines: ["local", "devbox"],
          active_tasks: 0,
          available_slots: -1,
        },
      ],
      rollbacks: [],
    };
    const multiCatalog: ExecutionCatalog = {
      runtimes: [{ runtime: "codex" }, { runtime: "agy" }],
      channels: [
        { name: "native:codex", kind: "native", runtime: "codex" },
        { name: "native:agy", kind: "native", runtime: "agy" },
      ],
      machines: [
        { machine: "local", name: "本机", online: true, known: true, runtimes: ["codex", "agy"], channels: ["native:codex", "native:agy"] },
        { machine: "devbox", name: "Devbox", online: true, known: true, runtimes: ["codex", "agy"], channels: ["native:codex", "native:agy"] },
      ],
      aliases: [],
    };

    const localGroup = {
      machine_id: "local",
      machine_name: "本机",
      launcher: "codex",
      source: "native",
      models: [{ canonical: "gpt-6.2-sol", name: "GPT-6.2-Sol" }],
    };
    const devboxGroup = {
      machine_id: "devbox",
      machine_name: "Devbox",
      launcher: "codex",
      source: "native+cli_gateway",
      models: [{ canonical: "gpt-6.1-sol", name: "GPT-6.1-Sol" }],
      gateway_models: [
        { canonical: "auto/gpt-6.1-sol", name: "GPT-6.1 Sol" },
        { canonical: "super-relay/model_api/seed-serving-dev-test-20261128", name: "seed-serving · Super Relay" },
      ],
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ url, method: init?.method ?? "GET", body });
      if (url.includes("native%3Acodex/refresh-models")) {
        const reqMachines: string[] = Array.isArray(body?.machines) ? body.machines : [];
        if (reqMachines.length === 1 && reqMachines[0] === "local") {
          return json({ ok: true, channel: "native:codex", machines: ["local"], models: localGroup.models, machine_groups: [localGroup] });
        }
        if (reqMachines.length === 1 && reqMachines[0] === "devbox") {
          return json({
            ok: true,
            channel: "native:codex",
            machines: ["devbox"],
            models: devboxGroup.models,
            gateway_models: devboxGroup.gateway_models,
            machine_groups: [devboxGroup],
          });
        }
        return json({
          ok: true,
          channel: "native:codex",
          machines: ["local", "devbox"],
          models: [...localGroup.models, ...devboxGroup.models],
          gateway_models: devboxGroup.gateway_models,
          machine_groups: [localGroup, devboxGroup],
        });
      }
      if (url.includes("/execution/pools/codex-local") && init?.method === "PUT") {
        return json({ ok: true, revision: 4, pool: { ...codexPoolCatalog.pools[0], ...body } });
      }
      return json({ ok: true });
    }));

    await act(async () => {
      root.render(
        <PoolsStudioView
          poolCatalog={codexPoolCatalog}
          execCatalog={multiCatalog}
          managedChannels={[]}
          topology={null}
          modelConfig={null}
          machines={[
            { id: "local", name: "本机", online: true } as never,
            { id: "devbox", name: "Devbox", online: true } as never,
          ]}
          onReload={async () => undefined}
          onOpenProviders={() => undefined}
          onOpenTopology={() => undefined}
        />,
      );
    });
    await flush();

    // Switch machine scope to "__all__" (全部在线机器) -> renders grouped per machine, never flattened.
    const machineSelect = host.querySelector('[data-testid="pool-route-machine-select-0"]') as HTMLSelectElement;
    await act(async () => {
      machineSelect.value = "__all__";
      machineSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const localGroupEl = host.querySelector('[data-testid="pool-route-machine-group-local"]');
    const devboxGroupEl = host.querySelector('[data-testid="pool-route-machine-group-devbox"]');
    expect(localGroupEl).toBeTruthy();
    expect(devboxGroupEl).toBeTruthy();
    expect(localGroupEl?.textContent).toContain("gpt-6.2-sol");
    expect(localGroupEl?.textContent).not.toContain("super-relay/");
    expect(devboxGroupEl?.textContent).toContain("gpt-6.1-sol");
    // CLI-configured gateway models on devbox are separated and collapsed by default.
    expect(devboxGroupEl?.textContent).toContain("该机器 CLI 配置的网关模型（2）");
    expect(devboxGroupEl?.textContent).not.toContain("super-relay/model_api/seed-serving-dev-test-20261128");

    // Expanding reveals the CLI-configured gateway models in their dedicated subsection.
    const toggleBtn = host.querySelector('[data-testid="pool-route-cli-gateway-toggle-0-devbox"]') as HTMLButtonElement;
    await act(async () => { toggleBtn.click(); });
    await flush();
    expect(devboxGroupEl?.textContent).toContain("super-relay/model_api/seed-serving-dev-test-20261128");
  });

  it("offers one-click main conversation switch when changing 主对话 slot across engines", async () => {
    const dualCatalog: ExecutionCatalog = {
      machines: [],
      runtimes: [
        { runtime: "claude", efforts: ["low", "high"] },
        { runtime: "agy", efforts: ["medium", "high"] },
      ],
      channels: [
        {
          name: "magpie",
          kind: "managed",
          models: [{ canonical: "auto/claude-opus-5-5", name: "Opus 5.5" }],
        },
        {
          name: "native:agy",
          kind: "native",
          models: [{ canonical: "gemini-4-neon-medium", name: "Gemini 4 Neon (Medium)" }],
        },
      ],
      aliases: [
        { launcher: "magpie", spec: { runtime: "claude", channel: "magpie" } },
        { launcher: "agy", spec: { runtime: "agy", channel: "native:agy" } },
      ],
    };
    const dualPools: ExecutionPoolCatalogView = {
      revision: 5,
      rollbacks: [],
      pools: [
        {
          id: "claude-api",
          name: "Claude API",
          kind: "node",
          ready_machines: ["local"],
          active_tasks: 0,
          available_slots: 4,
          candidates: [
            { launcher: "magpie", spec: { runtime: "claude", channel: "magpie", model: "auto/claude-opus-5-5" } },
          ],
        },
        {
          id: "neon",
          name: "neon",
          kind: "node",
          ready_machines: ["local"],
          active_tasks: 0,
          available_slots: 4,
          candidates: [
            { launcher: "agy", spec: { runtime: "agy", channel: "native:agy", model: "gemini-4-neon-medium", effort: "medium" } },
          ],
        },
      ],
    };

    storeMocks.assistant = { machine_id: "local", main: "conv-main-live" };
    storeMocks.session = {
      machine_id: "local",
      session_id: "conv-main-live",
      title: "Assistant",
      cwd: "/workspace",
      status: "idle",
      state: "idle",
      assistant: true,
      agent: "claude",
      launcher: "magpie",
      model: "auto/claude-opus-5-5",
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      calls.push({ url, method: init?.method ?? "GET", body });
      if (url.includes("/assistant/conversations/conv-main-live/segments")) {
        return json({ enabled: true, epoch: 3 });
      }
      if (url.includes("/assistant/conversations/conv-main-live/switch")) {
        return json({ ok: true });
      }
      return json({ ok: true });
    }));

    await act(async () => {
      root.render(
        <PoolsStudioView
          poolCatalog={dualPools}
          execCatalog={dualCatalog}
          managedChannels={[]}
          topology={null}
          modelConfig={{
            purposes: [
              {
                id: "assistant.main",
                label: "Main Chat",
                provider_id: "launcher.magpie",
                effective: { provider_id: "launcher.magpie", model: "auto/claude-opus-5-5" },
              },
            ],
            providers: [
              { id: "launcher.magpie", name: "Magpie", kind: "launcher", agent: "claude", configured: true },
              { id: "launcher.agy", name: "Antigravity", kind: "launcher", agent: "agy", configured: true },
            ],
          } as never}
          machines={[{ id: "local", name: "本机", online: true } as never]}
          onReload={async () => undefined}
          onOpenProviders={() => undefined}
          onOpenTopology={() => undefined}
        />,
      );
    });
    await flush();

    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="pool-usage-entry"]')!.click(); });
    await flush();
    const mainSlotSelect = host.querySelector('select[aria-label="主对话"]') as HTMLSelectElement;
    expect(mainSlotSelect).toBeTruthy();
    await act(async () => {
      mainSlotSelect.value = "pool:neon";
      mainSlotSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const banner = host.querySelector('[data-testid="pool-main-switch-banner"]');
    expect(banner).toBeTruthy();
    expect(banner?.textContent).toContain("neon");

    const confirmBtn = host.querySelector('[data-testid="pool-main-switch-confirm"]') as HTMLButtonElement;
    expect(confirmBtn).toBeTruthy();
    await act(async () => { confirmBtn.click(); });
    await flush();

    expect(calls.some((c) => c.url.includes("/assistant/conversations/conv-main-live/segments"))).toBe(true);
    const submitCall = calls.find((c) => c.url.endsWith("/assistant/conversations/conv-main-live/switch"));
    expect(submitCall).toBeTruthy();
    expect(submitCall?.body).toMatchObject({
      expected_epoch: 3,
      launcher: "agy",
      runtime: "agy",
      channel: "native:agy",
      model: "gemini-4-neon-medium",
    });
    storeMocks.assistant = null;
    storeMocks.session = undefined;
  });

  it("renders and saves the auto-naming API pool slot on the usage page without dropping triage_pool_id", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method ?? "GET").toUpperCase();
      const body = init?.body ? JSON.parse(String(init.body)) as Record<string, unknown> : undefined;
      calls.push({ url, method, body });
      if (url.endsWith("/assistant/routing") && method === "GET") {
        return json({ config: { enabled: true, triage_pool_id: "triage-api", naming_pool_id: "naming-old" } });
      }
      if (url.endsWith("/assistant/routing") && method === "PUT") {
        return json({ ok: true });
      }
      return json({});
    }));

    const apiPools: ExecutionPoolCatalogView = {
      revision: 3,
      pools: [
        {
          id: "naming-old",
          name: "旧命名池",
          kind: "api",
          member_mode: "auto_matching",
          candidates: [{ spec: { channel: "gw-fast", model: "fast-1" } }],
          ready_machines: [],
          active_tasks: 0,
          available_slots: -1,
        },
        {
          id: "naming-new",
          name: "新命名池",
          kind: "api",
          member_mode: "auto_matching",
          candidates: [{ spec: { channel: "gw-fast", model: "fast-2" } }],
          ready_machines: [],
          active_tasks: 0,
          available_slots: -1,
        },
        {
          id: "node-only",
          name: "节点池",
          kind: "node",
          member_mode: "auto_matching",
          candidates: [{ spec: { runtime: "claude", channel: "native:claude", model: "sonnet" }, launcher: "claude" }],
          ready_machines: ["local"],
          active_tasks: 0,
          available_slots: -1,
        },
      ],
      rollbacks: [],
    };

    await act(async () => {
      root.render(
        <PoolsStudioView
          poolCatalog={apiPools}
          execCatalog={{ runtimes: [], channels: [], machines: [] }}
          managedChannels={[]}
          topology={null}
          modelConfig={{
            purposes: [
              { id: "assistant.main", name: "主对话", group: "", kind: "launcher", override: {}, effective: {}, revision: 1 },
              { id: "agent.new", name: "默认 Agent", group: "", kind: "launcher", override: {}, effective: {}, revision: 1 },
              { id: "inbox.triage", name: "分拣", group: "", kind: "api", pool: "triage-api", override: {}, effective: {}, revision: 1 },
              { id: "assistant.supervise", name: "后台督办", group: "", kind: "launcher", override: {}, effective: {}, revision: 1 },
            ],
            providers: [
              { id: "launcher.relay-claude", name: "relay", kind: "launcher" },
              { id: "launcher.relay-api-messages", name: "relay", kind: "api" },
              { id: "launcher.codex", name: "Codex", kind: "launcher" },
            ],
          } as never}
          routingPools={{ triagePoolId: "triage-api", namingPoolId: "naming-old" }}
          machines={[]}
          onReload={async () => undefined}
          onOpenProviders={() => undefined}
          onOpenTopology={() => undefined}
        />,
      );
    });
    await flush();

    // The slots live on the "Where pools are used" page, opened from the top of the pool list.
    expect(host.querySelector('select[aria-label="自动命名"]')).toBeNull();
    const entry = host.querySelector<HTMLButtonElement>('[data-testid="pool-usage-entry"]');
    expect(entry).toBeTruthy();
    await act(async () => { entry!.click(); });
    await flush();
    expect(entry!.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-testid="pool-slot-group-summary-background"]')?.textContent).toContain("2/5");
    // The pools the slots name say so in the list.
    expect(host.querySelectorAll('[data-testid="pool-usage-badge"]').length).toBe(1);

    const namingSelect = host.querySelector('select[aria-label="自动命名"]') as HTMLSelectElement;
    expect(namingSelect).toBeTruthy();
    expect(namingSelect.value).toBe("pool:naming-old");
    // Only pure API pools are listed for auto-naming, and only node pools for supervision (never direct providers/CLIs).
    expect(Array.from(namingSelect.options).map((o) => o.value)).toEqual(["", "pool:naming-old", "pool:naming-new"]);
    expect(namingSelect.querySelectorAll("optgroup")).toHaveLength(0);
    const superviseSelect = host.querySelector('[data-pool-slot="supervise"] select') as HTMLSelectElement;
    expect(superviseSelect).toBeTruthy();
    expect(Array.from(superviseSelect.options).map((o) => o.value)).toEqual(["", "pool:node-only"]);
    expect(superviseSelect.querySelectorAll("optgroup")).toHaveLength(0);
    // Required slots without inheritance never offer an enabled "no pool" option: unset has a disabled placeholder, bound has pools only.
    const chatSelect = host.querySelector('[data-pool-slot="chat"] select') as HTMLSelectElement;
    expect(Array.from(chatSelect.options).map((o) => [o.value, o.disabled])).toEqual([
      ["", true],
      ["pool:node-only", false],
    ]);
    const triageSelect = host.querySelector('[data-pool-slot="triage"] select') as HTMLSelectElement;
    expect(Array.from(triageSelect.options).map((o) => o.value)).toEqual(["pool:triage-api", "pool:naming-old", "pool:naming-new"]);

    await act(async () => {
      namingSelect.value = "pool:naming-new";
      namingSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();

    const putCall = calls.find((c) => c.url.endsWith("/assistant/routing") && c.method === "PUT");
    expect(putCall).toBeTruthy();
    expect(putCall?.body).toMatchObject({
      triage_pool_id: "triage-api",
      naming_pool_id: "naming-new",
    });
  });
});
