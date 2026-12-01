// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { ExecutionCatalog } from "../../lib/execution";
import type { ExecutionPoolCatalogView } from "../../lib/execution-pools";
import { PoolsStudioView } from "./PoolsStudioView";

const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));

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

    // Auto-fetched native:agy with refresh: false
    const autoCalls = calls.filter((c) => c.url.includes("native%3Aagy/refresh-models"));
    expect(autoCalls).toHaveLength(1);
    expect(autoCalls[0]?.body).toEqual({ refresh: false });
    expect(host.textContent).toContain("已从 Mac Studio 获取 2 个本机模型");
    expect(host.textContent).toContain("claude-sonnet-4-6");

    // Manual refresh triggers refresh: true
    const fetchBtn = host.querySelector('[data-testid="pool-route-fetch-local-0"]') as HTMLButtonElement;
    expect(fetchBtn).toBeTruthy();
    await act(async () => { fetchBtn.click(); });
    await flush();
    const afterManual = calls.filter((c) => c.url.includes("native%3Aagy/refresh-models"));
    expect(afterManual).toHaveLength(2);
    expect(afterManual[1]?.body).toEqual({ refresh: true });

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
});
