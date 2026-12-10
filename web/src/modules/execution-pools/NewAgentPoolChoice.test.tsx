// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ExecutionCatalog } from "../../lib/execution";
import type { ExecutionPoolView } from "../../lib/execution-pools";

const executionPoolsMock = vi.fn(async () => ({ pools: [] as ExecutionPoolView[] }));
const readExecutionCatalogMock = vi.fn(async (): Promise<ExecutionCatalog | null> => null);
const apiMock = vi.fn(async (_path: string): Promise<unknown> => ({ purposes: [] }));

vi.mock("../../lib/execution-pools", async (orig) => ({
  ...(await orig<typeof import("../../lib/execution-pools")>()),
  executionPools: () => executionPoolsMock(),
}));

vi.mock("../../lib/execution", async (orig) => ({
  ...(await orig<typeof import("../../lib/execution")>()),
  readExecutionCatalog: () => readExecutionCatalogMock(),
}));

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => apiMock(path),
}));

const { initI18n } = await import("../../i18n");
const { NewAgentPoolChoice } = await import("./NewAgentPoolChoice");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("NewAgentPoolChoice unified pool & multi-model picker", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 4; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(async () => {
    await initI18n("en");
    executionPoolsMock.mockReset();
    readExecutionCatalogMock.mockReset();
    apiMock.mockReset();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
  });

  it("exposes multi-model choices for default pool (including channel models) and reports selected model via offer", async () => {
    executionPoolsMock.mockResolvedValueOnce({
      pools: [
        {
          id: "pool-main",
          name: "Main Coding Pool",
          kind: "node",
          ready_machines: ["local"],
          active_tasks: 0,
          available_slots: 4,
          candidates: [
            { spec: { runtime: "claude", channel: "magpie", model: "claude-opus-5-5" } },
            { spec: { runtime: "claude", channel: "magpie", model: "claude-sonnet-4-6" } },
          ],
        },
      ],
    });
    readExecutionCatalogMock.mockResolvedValueOnce({
      channels: [
        {
          name: "magpie",
          models: [
            { canonical: "claude-opus-5-5", name: "Claude Opus 5.5", efforts: ["low", "medium", "high"] },
            { canonical: "claude-sonnet-4-6", name: "Claude Sonnet 4.6", efforts: ["low", "medium", "high"] },
            { canonical: "claude-haiku-4-5", name: "Claude Haiku 4.5", efforts: ["low", "medium"] },
          ],
        },
      ],
      aliases: [],
    } as unknown as ExecutionCatalog);
    apiMock.mockResolvedValueOnce({
      purposes: [
        { id: "agent.new", pool: "pool-main" },
      ],
    });

    const offer = vi.fn();
    await act(async () => {
      root.render(<NewAgentPoolChoice open={true} machineId="local" offer={offer} />);
    });
    await flush();

    const modelButtons = Array.from(host.querySelectorAll<HTMLButtonElement>('[data-testid="new-agent-pool-model-choice"]'));
    expect(modelButtons.map((b) => b.textContent)).toEqual([
      "claude-opus-5-5Primary",
      "claude-sonnet-4-6Fallback",
      "claude-haiku-4-5",
    ]);

    // Click the third (channel-expanded) model while still on Default pool
    await act(async () => {
      modelButtons[2]!.click();
    });
    await flush();

    expect(offer).toHaveBeenLastCalledWith(
      expect.objectContaining({
        pool: "pool-main",
        stickyMachine: "local",
        launcher: "",
        model: "claude-haiku-4-5",
        displayLauncher: "Main Coding Pool",
        displayModel: "claude-haiku-4-5",
      }),
    );
  });
});
