// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { api } from "../../lib/api";
import { SessionRoutingSettings } from "./SessionRoutingSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("../../lib/api", () => ({
  api: vi.fn(),
  ApiError: class ApiError extends Error {
    status: number;
    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  },
  errorText: (e: unknown) => (e instanceof Error ? e.message : String(e)),
}));

vi.mock("../../lib/store", () => ({
  useStore: (sel: (s: { machines: { id: string; name: string }[] }) => unknown) =>
    sel({ machines: [{ id: "devbox", name: "Devbox" }] }),
}));

const apiMock = vi.mocked(api);

let container: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  apiMock.mockReset();
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

describe("SessionRoutingSettings", () => {
  it("loads routing config with execution pools and adds a folder-to-master rule with a node pool", async () => {
    apiMock.mockImplementation(async (path, init) => {
      if (path === "/assistant/routing" && (!init || !init.method)) {
        return {
          config: {
            enabled: false,
            hide_routed_from_main: false,
            auto_triage: false,
            kb_project_fallback: false,
            triage_pool_id: "",
            rules: [],
          },
          leaders: [{ id: "lead-core", name: "Persona Core", project: "persona" }],
          api_pools: [{ id: "pool-triage-api", name: "Fast Triage API", kind: "api" }],
          node_pools: [{ id: "pool-core", name: "Core Coding Pool", kind: "node" }],
          can_write: true,
        };
      }
      if (path === "/assistant/routing" && init?.method === "PUT") {
        return {
          config: (init as { json: unknown }).json,
          leaders: [{ id: "lead-core", name: "Persona Core", project: "persona" }],
          api_pools: [{ id: "pool-triage-api", name: "Fast Triage API", kind: "api" }],
          node_pools: [{ id: "pool-core", name: "Core Coding Pool", kind: "node" }],
          can_write: true,
        };
      }
      throw new Error(`unexpected ${path}`);
    });

    await act(async () => root.render(<SessionRoutingSettings manager="assistant" />));
    expect(container.textContent).toContain("Project Master routing & session triage");

    const poolSelect = container.querySelector('select[aria-label="Default node execution pool"]') as HTMLSelectElement;
    expect(poolSelect).toBeTruthy();
    await act(async () => {
      poolSelect.value = "pool-core";
      poolSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });

    const input = container.querySelector('input[type="text"]') as HTMLInputElement;
    expect(input).toBeTruthy();
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
      setter?.call(input, "~/persona-core");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });

    const addBtn = Array.from(container.querySelectorAll("button")).find((b) => b.textContent?.includes("Add rule"));
    expect(addBtn).toBeTruthy();
    await act(async () => addBtn!.click());

    const putCall = apiMock.mock.calls.find(([p, i]) => p === "/assistant/routing" && i?.method === "PUT");
    expect(putCall).toBeTruthy();
    expect((putCall?.[1] as { json: { rules: unknown[] } }).json.rules).toEqual([
      { machine_id: "*", pattern: "~/persona-core", direction_id: "lead-core", pool_id: "pool-core", enabled: true },
    ]);
  });

  it("loads live routing preview with Level-2 badges and resolved node execution pool", async () => {
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/routing") {
        return {
          config: { enabled: true, hide_routed_from_main: true, auto_triage: true, kb_project_fallback: false, rules: [] },
          leaders: [{ id: "lead-core", name: "Persona Core" }],
          api_pools: [],
          node_pools: [{ id: "pool-core", name: "Core Coding Pool", kind: "node" }],
          can_write: true,
        };
      }
      if (path === "/assistant/routing/sessions") {
        return {
          enabled: true,
          sessions: [
            {
              machine_id: "devbox",
              session_id: "s-1",
              title: "Fix routing race",
              cwd: "/home/dev/persona-core",
              state: "working",
              direction_id: "lead-core",
              direction_name: "Persona Core",
              default_pool: "pool-core",
              source: "rule",
              hidden_from_main: true,
              classification: {
                machine_id: "devbox",
                session_id: "s-1",
                category: "bugfix",
                topic: "race",
                urgency: "normal",
                action: "notify_master",
                source: "triage",
              },
            },
          ],
        };
      }
      throw new Error(`unexpected ${path}`);
    });

    await act(async () => root.render(<SessionRoutingSettings />));
    const previewBtn = Array.from(container.querySelectorAll("button")).find((b) => b.textContent?.includes("Refresh preview"));
    expect(previewBtn).toBeTruthy();
    await act(async () => previewBtn!.click());

    expect(container.textContent).toContain("Fix routing race");
    expect(container.textContent).toContain("Core Coding Pool");
    expect(container.textContent).toContain("bugfix/race");
    expect(container.textContent).toContain("Hidden from main");
  });
});
