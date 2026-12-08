// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { SessionRoutingSettings, SessionRoutingSummaryRow } from "./SessionRoutingSettings";
import { TAB_INFO } from "./nav";
import { searchSettings } from "./search";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const apiMock = vi.fn();
const navigateMock = vi.fn();

vi.mock("../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (...args: unknown[]) => apiMock(...args),
  };
});

vi.mock("../../lib/router", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/router")>();
  return {
    ...actual,
    navigate: (...args: unknown[]) => navigateMock(...args),
  };
});

const BASE_ROUTING = {
  config: {
    enabled: true,
    hide_routed_from_main: true,
    auto_triage: true,
    kb_project_fallback: false,
    triage_pool_id: "pool",
    naming_pool_id: "",
    triage_prompt: "Escalate prod deploys",
    general_master_id: "lead-general",
    general_escalations: ["main-conv"],
    projects: [],
    task_assignments: {},
    master_escalations: {},
    rules: [],
  },
  projects: [
    {
      id: "proj_core",
      project_id: "persona-core",
      node_key: "node-core",
      name: "Persona Core",
      description: "Core server and web UI",
      master_id: "lead-core",
      master_name: "Core Lead",
      master_machine_id: "box",
      master_status: "ready" as const,
      manager: {
        direction_id: "lead-core",
        name: "Core Lead",
        machine_id: "box",
        session_id: "sess-core",
        state: "running",
      },
      effective_escalations: ["main-conv", "asst-ops"],
      session_count: 3,
      routine_count: 1,
      enabled: true,
    },
    {
      id: "mobile-app",
      project_id: "mobile-app",
      node_key: "node-mobile",
      name: "Mobile App",
      master_status: "unassigned" as const,
      manager: {
        name: "Mobile Lead",
        state: "needs_device",
      },
      session_count: 0,
      routine_count: 0,
      enabled: true,
    },
  ],
  general_master: {
    id: "lead-general",
    name: "通用主管",
    machine_id: "box",
    status: "ready" as const,
    escalation_targets: ["main-conv"],
    session_count: 1,
    routine_count: 1,
  },
  leaders: [
    { id: "lead-core", name: "Core Lead", project_id: "persona-core", project_name: "Persona Core", machine_id: "box" },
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
      kind: "run" as const,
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
      project_id: "persona-core",
      project_name: "Persona Core",
      direction_id: "lead-core",
      direction_name: "Core Lead",
      source: "project",
      match_reason: 'matched project "Persona Core" rule #1',
      hidden_from_main: true,
    },
  ],
};

describe("SessionRoutingSettings (slimmed Routing & triage studio)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("zh-Hans");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    apiMock.mockReset();
    navigateMock.mockReset();
    apiMock.mockImplementation(async (path: string, init?: RequestInit) => {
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

  it("shows compact project rows linking to project pages with bound manager state and a Manage projects link, with no project CRUD UI", async () => {
    await act(async () => root.render(<SessionRoutingSettings manager="assistant" />));

    // Renamed studio title.
    expect(host.querySelector("h1")?.textContent).toBe(t("settings-routing.title"));

    // No project create / edit / delete controls in the studio.
    expect(host.querySelector('[data-testid="create-project-form"]')).toBeNull();
    expect(
      [...host.querySelectorAll("button")].some((b) => b.textContent?.includes("新建项目")),
    ).toBe(false);

    // One 'Manage projects' link pointing to /projects.
    const manageLinks = host.querySelectorAll<HTMLAnchorElement>('[data-testid="manage-projects-link"]');
    expect(manageLinks).toHaveLength(1);
    expect(manageLinks[0].getAttribute("href")).toBe("/projects");

    // Each project renders as a compact row linking to its tree project page with bound manager state.
    const coreRow = host.querySelector<HTMLAnchorElement>('[data-testid="routing-project-row-persona-core"]');
    expect(coreRow).not.toBeNull();
    expect(coreRow?.getAttribute("href")).toBe("/projects/persona-core");
    expect(coreRow?.textContent).toContain("Persona Core");
    expect(coreRow?.textContent).toContain(t("settings-routing.manager_state_running"));

    const mobileRow = host.querySelector<HTMLAnchorElement>('[data-testid="routing-project-row-mobile-app"]');
    expect(mobileRow?.getAttribute("href")).toBe("/projects/mobile-app");
    expect(mobileRow?.textContent).toContain(t("settings-routing.manager_state_needs_device"));

    // General / Unsorted manager card and Assistants summary remain.
    expect(host.querySelector('[data-testid="general-master-card"]')).not.toBeNull();
    expect(host.textContent).toContain("Ops Assistant");
    expect(host.textContent).not.toContain("1202 | 定时 | 夜间巡检");
  });

  it("keeps Routine ownership, Model triage (linking to Projects Rules), and Live session tracking", async () => {
    await act(async () => root.render(<SessionRoutingSettings />));

    // Routine ownership tab: assign routine to Persona Core (uses project_id).
    const routinesTab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find((b) =>
      b.textContent?.includes(t("settings-routing.tab_routines")),
    )!;
    await act(async () => routinesTab.click());
    expect(host.textContent).toContain("1202 | 定时 | 夜间巡检");

    const select = host.querySelector<HTMLSelectElement>('select[aria-label="1202 | 定时 | 夜间巡检"]')!;
    await act(async () => {
      select.value = "persona-core";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(apiMock).toHaveBeenCalledWith(
      "/assistant/routing",
      expect.objectContaining({
        method: "PUT",
        body: expect.stringContaining('"cron-1":"persona-core"'),
      }),
    );

    // Model triage tab: shows triage switches and links to /projects/rules instead of standalone folder rule CRUD.
    const triageTab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find((b) =>
      b.textContent?.includes(t("settings-routing.tab_triage")),
    )!;
    await act(async () => triageTab.click());
    expect(host.textContent).toContain(t("settings-routing.triage_title"));
    const rulesLink = host.querySelector<HTMLAnchorElement>('[data-testid="routing-rules-link"]');
    expect(rulesLink?.getAttribute("href")).toBe("/projects/rules");

    // Live session tracking tab: lists live sessions with match reasons and no folder-pinning button.
    const sessionsTab = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find((b) =>
      b.textContent?.includes(t("settings-routing.tab_sessions")),
    )!;
    await act(async () => sessionsTab.click());
    expect(host.textContent).toContain("Core PR");
    expect(host.textContent).toContain('matched project "Persona Core" rule #1');
  });

  it.each([
    { section: "Routing & triage", label: "settings-routing.auto_triage", key: "auto_triage" },
    { section: "Assistant profile", label: "settings-routing.enabled", key: "enabled" },
  ])("saves the $section toggle without sending the loaded projects or folder rules", async ({ label, key }) => {
    apiMock.mockImplementation(async (path: string, init?: RequestInit) => {
      if (path.includes("/routing/sessions")) return BASE_SESSIONS;
      const config = {
        ...BASE_ROUTING.config,
        projects: BASE_ROUTING.projects,
        rules: [{ id: "old-rule" }],
        project_tree_revision: "old-tree",
        ruleset_revision: 7,
      };
      return { ...BASE_ROUTING, config: init?.method === "PUT" ? { ...config, [key]: false } : config };
    });
    await act(async () => root.render(key === "enabled"
      ? <SessionRoutingSummaryRow />
      : <SessionRoutingSettings section="routing-triage" />));
    const toggle = host.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t(label)}"]`)!;
    await act(async () => toggle.click());
    const write = apiMock.mock.calls.find(([, init]) => init?.method === "PUT");
    expect(JSON.parse(String(write?.[1].body))).toEqual({
      enabled: true,
      hide_routed_from_main: true,
      auto_triage: true,
      kb_project_fallback: false,
      triage_pool_id: "pool",
      naming_pool_id: "",
      triage_prompt: "Escalate prod deploys",
      general_master_id: "lead-general",
      general_escalations: ["main-conv"],
      task_assignments: {},
      master_escalations: {},
      [key]: false,
    });
  });

  it("uses Routing & triage naming in Settings nav and search, and selects matching sub-tab from search anchor", async () => {
    expect(TAB_INFO.routing.label).toBe(t("settings-nav.tab_routing"));
    expect(searchSettings("路由与分拣").tabs).toContain("routing");
    expect(searchSettings("模型分拣").groups).toContainEqual(
      expect.objectContaining({ tab: "routing", anchor: "routing-triage" }),
    );

    await act(async () => root.render(<SessionRoutingSettings section="routing-triage" />));
    expect(host.textContent).toContain(t("settings-routing.triage_title"));
  });
});
