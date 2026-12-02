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
  enc: encodeURIComponent,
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

vi.mock("../../lib/router", () => ({
  navigate: vi.fn(),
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
  it("creates a Project Master in place with folder and node pool", async () => {
    apiMock.mockImplementation(async (path, init) => {
      if (path === "/assistant/routing" && (!init || !init.method)) {
        return {
          config: { enabled: false, hide_routed_from_main: false, auto_triage: false, kb_project_fallback: false, rules: [] },
          leaders: [],
          assistants: [{ id: "main-1", name: "Main", is_main: true }],
          candidates: [],
          api_pools: [{ id: "codex", name: "Codex API", kind: "api" }],
          node_pools: [{ id: "neon", name: "Neon Pool", kind: "node" }],
          can_write: true,
        };
      }
      if (path === "/assistant/routing/sessions") {
        return { enabled: false, sessions: [] };
      }
      if (path === "/assistant/routing/masters" && init?.method === "POST") {
        return {
          leader: { id: "lead-core", name: "Persona Core" },
          config: {
            enabled: false,
            hide_routed_from_main: false,
            auto_triage: false,
            kb_project_fallback: false,
            rules: [{ id: "r_1", machine_id: "*", pattern: "~/persona-core", direction_id: "lead-core", pool_id: "neon", enabled: true }],
          },
          leaders: [{ id: "lead-core", name: "Persona Core", escalation_targets: ["main-1"] }],
          assistants: [{ id: "main-1", name: "Main", is_main: true }],
          candidates: [],
          api_pools: [{ id: "codex", name: "Codex API", kind: "api" }],
          node_pools: [{ id: "neon", name: "Neon Pool", kind: "node" }],
          can_write: true,
        };
      }
      throw new Error(`unexpected ${path}`);
    });

    await act(async () => root.render(<SessionRoutingSettings manager="assistant" />));

    const openBtn = Array.from(container.querySelectorAll("button")).find((b) => b.textContent?.includes("+ New Project Master"));
    expect(openBtn).toBeTruthy();
    await act(async () => openBtn!.click());

    const nameInput = container.querySelector('input[placeholder*="Master name"]') as HTMLInputElement;
    expect(nameInput).toBeTruthy();
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
      setter?.call(nameInput, "Persona Core");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    });

    const submitBtn = Array.from(container.querySelectorAll("button")).find((b) => b.textContent?.includes("Create Project Master"));
    expect(submitBtn).toBeTruthy();
    await act(async () => submitBtn!.click());

    const postCall = apiMock.mock.calls.find(([p, i]) => p === "/assistant/routing/masters" && i?.method === "POST");
    expect(postCall).toBeTruthy();
    expect((postCall?.[1] as { json: { name: string } }).json.name).toBe("Persona Core");
    expect(container.textContent).toContain("Persona Core");
  });

  it("renders topology, rule match reason, model rationale, and inline session controls", async () => {
    apiMock.mockImplementation(async (path, init) => {
      if (path === "/assistant/routing") {
        return {
          config: {
            enabled: true,
            hide_routed_from_main: true,
            auto_triage: true,
            kb_project_fallback: false,
            triage_pool_id: "codex",
            rules: [
              { id: "r_1", machine_id: "*", pattern: "~/persona-core", direction_id: "lead-core", report_to: ["asst-ops"], pool_id: "neon", enabled: true },
            ],
          },
          leaders: [{ id: "lead-core", name: "Persona Core", escalation_targets: ["main-1", "asst-ops"] }],
          assistants: [
            { id: "main-1", name: "Main", is_main: true },
            { id: "asst-ops", name: "Ops Assistant", is_main: false },
          ],
          candidates: [],
          api_pools: [{ id: "codex", name: "Codex API", kind: "api" }],
          node_pools: [{ id: "neon", name: "Neon Pool", kind: "node" }],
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
              report_to: ["asst-ops"],
              default_pool: "neon",
              source: "rule",
              matched_rule_id: "r_1",
              matched_pattern: "~/persona-core",
              match_reason: "matched rule r_1 (~/persona-core on *, priority 0)",
              hidden_from_main: true,
              classification: {
                machine_id: "devbox",
                session_id: "s-1",
                category: "bugfix",
                topic: "race",
                urgency: "normal",
                action: "notify_master",
                reason: "Fixing Go mutex ordering in assistant package",
                pool_used: "codex",
                model_used: "seed-lite",
                source: "triage",
              },
            },
          ],
        };
      }
      if (path === "/assistant/routing/triage" && init?.method === "POST") {
        return { evaluated: 1, cached: 0, items: [] };
      }
      throw new Error(`unexpected ${path}`);
    });

    await act(async () => root.render(<SessionRoutingSettings />));
    await act(async () => {
      await Promise.resolve();
    });

    expect(container.textContent).toContain("Routing topology");
    expect(container.textContent).toContain("Ops Assistant");
    expect(container.textContent).toContain("matched rule r_1");
    expect(container.textContent).toContain("Fixing Go mutex ordering in assistant package");
    expect(container.textContent).toContain("codex / seed-lite");
    expect(container.textContent).toContain("bugfix/race");

    const retriageBtn = Array.from(container.querySelectorAll("button")).find((b) => b.textContent?.includes("Re-triage"));
    expect(retriageBtn).toBeTruthy();
    await act(async () => retriageBtn!.click());
    expect(apiMock.mock.calls.some(([p, i]) => p === "/assistant/routing/triage" && i?.method === "POST")).toBe(true);
  });
});
