// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { SessionRoutingSettings } from "./SessionRoutingSettings";

const apiMock = vi.fn();

vi.mock("../../lib/api", () => ({
  api: (...args: unknown[]) => apiMock(...args),
  enc: (s: string) => encodeURIComponent(s),
  errorText: (e: unknown) => (e instanceof Error ? e.message : String(e)),
}));

vi.mock("../../lib/store", () => ({
  useStore: (selector: (s: { machines: { id: string; name: string }[] }) => unknown) =>
    selector({ machines: [{ id: "box", name: "Box" }] }),
}));

vi.mock("../../lib/router", () => ({
  navigate: vi.fn(),
}));

const BASE_ROUTING = {
  config: {
    enabled: true,
    hide_routed_from_main: true,
    auto_triage: true,
    kb_project_fallback: false,
    triage_pool_id: "pool",
    triage_prompt: "Escalate prod deploys",
    general_master_id: "lead-general",
    general_escalations: ["main-conv"],
    projects: [
      {
        id: "proj_core",
        name: "Persona Core",
        description: "Core server and web UI",
        machine_id: "*",
        folders: ["~/persona-core"],
        master_id: "lead-core",
        default_pool_id: "neon",
        escalation_targets: ["main-conv", "asst-ops"],
        enabled: true,
      },
    ],
    task_assignments: {},
    master_escalations: {},
    rules: [],
  },
  projects: [
    {
      id: "proj_core",
      name: "Persona Core",
      description: "Core server and web UI",
      machine_id: "*",
      folders: ["~/persona-core"],
      master_id: "lead-core",
      master_name: "Persona Core",
      master_machine_id: "box",
      master_status: "ready",
      default_pool_id: "neon",
      escalation_targets: ["main-conv", "asst-ops"],
      effective_escalations: ["main-conv", "asst-ops"],
      session_count: 1,
      routine_count: 1,
      enabled: true,
    },
  ],
  general_master: {
    id: "lead-general",
    name: "通用主管",
    machine_id: "box",
    status: "ready",
    escalation_targets: ["main-conv"],
    session_count: 1,
    routine_count: 1,
  },
  leaders: [
    { id: "lead-core", name: "Persona Core", project_id: "proj_core", project_name: "Persona Core", machine_id: "box" },
    { id: "lead-general", name: "通用主管", is_general: true, machine_id: "box" },
  ],
  assistants: [
    { id: "main-conv", name: "Main", machine_id: "box", is_main: true },
    { id: "asst-ops", name: "Ops Assistant", machine_id: "box" },
  ],
  candidates: [{ id: "asst-ops", title: "Ops Assistant", machine_id: "box" }],
  routines: [
    {
      id: "cron-1",
      kind: "run",
      title: "1202 | 定时 | 夜间巡检",
      machine_id: "box",
      session_id: "cron-1",
      enabled: true,
      direction_id: "lead-general",
      direction_name: "通用主管",
      is_general_master: true,
      source: "general_master",
      match_reason: "unprojectized routine; routed to general master 通用主管",
    },
  ],
  api_pools: [{ id: "pool", name: "分拣", kind: "api" }],
  node_pools: [{ id: "neon", name: "Neon", kind: "node" }],
  can_write: true,
};

const BASE_SESSIONS = {
  enabled: true,
  leaders: BASE_ROUTING.leaders,
  sessions: [
    {
      machine_id: "box",
      session_id: "s-1",
      title: "Core PR",
      cwd: "/home/dev/persona-core",
      state: "working",
      project_id: "proj_core",
      project_name: "Persona Core",
      direction_id: "lead-core",
      direction_name: "Persona Core",
      source: "project",
      match_reason: 'matched project "Persona Core" folder ~/persona-core',
      hidden_from_main: true,
    },
  ],
};

describe("SessionRoutingSettings", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("zh-Hans");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    apiMock.mockReset();
    apiMock.mockImplementation(async (path: string, init?: RequestInit) => {
      if (path.includes("/routing/masters") && init?.method === "POST") {
        return {
          ...BASE_ROUTING,
          master_status: "starting",
          projects: [
            ...BASE_ROUTING.projects,
            {
              id: "proj_infra",
              name: "Infra",
              folders: ["~/infra"],
              master_status: "starting",
              session_count: 0,
              routine_count: 0,
              enabled: true,
            },
          ],
        };
      }
      if (path.includes("/routing/sessions")) return BASE_SESSIONS;
      if (path.includes("/routing") && init?.method === "PUT") {
        const body = JSON.parse(String(init.body));
        return { ...BASE_ROUTING, config: body };
      }
      return BASE_ROUTING;
    });
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("creates a Project instantly with async background Master startup", async () => {
    await act(async () => root.render(<SessionRoutingSettings manager="assistant" />));
    const newBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("新建项目"));
    expect(newBtn).toBeTruthy();
    await act(async () => newBtn!.click());

    const form = host.querySelector('[data-testid="create-project-form"]');
    expect(form).not.toBeNull();
    const nameInput = form!.querySelector('input[type="text"]') as HTMLInputElement;
    const foldersArea = form!.querySelector("textarea") as HTMLTextAreaElement;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    const areaSetter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(nameInput, "Infra");
      nameInput.dispatchEvent(new Event("input", { bubbles: true }));
      areaSetter.call(foldersArea, "~/infra");
      foldersArea.dispatchEvent(new Event("input", { bubbles: true }));
    });

    const submitBtn = [...form!.querySelectorAll("button")].find((b) => b.textContent?.includes("立即创建项目"));
    expect(submitBtn).toBeTruthy();
    await act(async () => submitBtn!.click());

    expect(apiMock).toHaveBeenCalledWith(
      expect.stringContaining("/api/v1/assistant/routing/masters"),
      expect.objectContaining({ method: "POST" }),
    );
    expect(host.textContent).toContain("Infra");
    expect(host.textContent).toContain("主管后台启动中");
  });

  it("separates scheduled routines from Assistants and lets users assign them to Projects or General Master", async () => {
    await act(async () => root.render(<SessionRoutingSettings />));
    // Topology tab shows General Master card & genuine Assistants (no 定时 in Assistants).
    expect(host.querySelector('[data-testid="general-master-card"]')).not.toBeNull();
    expect(host.textContent).toContain("Ops Assistant");
    expect(host.textContent).not.toContain("1202 | 定时 | 夜间巡检");

    // Switch to Routine ownership tab and reassign routine to Persona Core.
    const routinesTab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find((b) => b.textContent?.includes("定时任务归属"));
    expect(routinesTab).toBeTruthy();
    await act(async () => routinesTab!.click());
    expect(host.textContent).toContain("1202 | 定时 | 夜间巡检");

    const select = host.querySelector('select[aria-label="1202 | 定时 | 夜间巡检"]') as HTMLSelectElement;
    expect(select).toBeTruthy();
    await act(async () => {
      select.value = "proj_core";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(apiMock).toHaveBeenCalledWith(
      "/api/v1/assistant/routing",
      expect.objectContaining({
        method: "PUT",
        body: expect.stringContaining('"cron-1":"proj_core"'),
      }),
    );
  });
});
