// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
  })) as typeof window.matchMedia;
});
vi.mock("../../lib/managers", () => ({
  useRoster: () => ({ default: "assistant", managers: [{ id: "assistant", name: "Personal" }] }),
  managerOrder: (r: { managers: unknown[] }) => r.managers,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => <div data-settings-group="skills">Skills</div> }));
vi.mock("./StandingAuthorizations", () => ({ StandingAuthorizations: () => <div data-settings-group="standing-authorizations">Standing</div> }));
vi.mock("./OutboundMessages", () => ({ OutboundMessages: () => <div data-settings-group="outbound-messages">Outbound</div> }));
vi.mock("./TaskTrust", () => ({ TaskTrust: () => <div data-settings-group="task-trust">Trust</div> }));
vi.mock("./ContextDirFilterSettings", () => ({ ContextDirFilterSettings: () => <div data-settings-group="context-dir-filter">Filter</div> }));
vi.mock("./TriageSettings", () => ({ TriageSettings: () => <div data-settings-group="triage">Triage</div> }));
vi.mock("../../lib/store", () => ({ useStore: (sel: (s: { machines: unknown[]; features: string[] }) => unknown) => sel({ machines: [], features: [] }), refreshAssistant: vi.fn() }));

import { initI18n, t } from "../../i18n";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { AssistantSettings } from "./AssistantSettings";

const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };

describe("AssistantSettings domain pages", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("zh-Hans");
    resetManagerChoice();
    setRosterDefault("assistant");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://hub.example.com").pathname;
      if (path === "/api/v1/assistant") {
        return Promise.resolve(json({
          manager: "assistant",
          notes: "Original note",
          default_permission_mode: "default",
          readonly_mode: "sandbox",
          start_requested_tasks: true,
          main_tasks_quiet: true,
          main_background_folded: true,
          memory_dreaming: false,
          memory_extension_standing_bytes: 4096,
          claude_interactive: false,
          cwd: "~/.persona/assistant",
          timezone: "Asia/Shanghai",
        }));
      }
      if (path === "/api/v1/assistant/memory") return Promise.resolve(json({ files: [] }));
      return Promise.resolve(json({}));
    }));
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  });

  it("renders the 4 domain pages, switches via Segmented control, and omits redundant modules", async () => {
    await act(async () => root.render(<AssistantSettings bare />));
    await flush();

    // Default page is memory.
    expect(host.querySelector('[data-persona-page="memory"]')).not.toBeNull();
    const tabs = [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] button')];
    expect(tabs.map((b) => b.textContent)).toEqual([
      t("settings-assistantsettings.page_memory"),
      t("settings-assistantsettings.page_supervision"),
      t("settings-assistantsettings.page_security"),
      t("settings-assistantsettings.page_runtime"),
    ]);

    // Redundant modules (model pools, session routing summary, project folder redirect) are gone.
    expect(host.querySelector('[data-settings-group="assistant-model-pools"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="session-routing"]')).toBeNull();
    expect(host.textContent).not.toContain("前往会话树");

    // Memory page content is visible; other pages are not yet mounted.
    expect(host.querySelector('[data-persona-panel="memory"]')).not.toBeNull();
    expect(host.querySelector('[data-persona-panel="supervision"]')).toBeNull();
    expect(host.querySelector('[data-persona-panel="security"]')).toBeNull();
    expect(host.querySelector('[data-persona-panel="runtime"]')).toBeNull();

    // Switch to supervision, security, runtime in turn.
    await act(async () => { tabs[1]!.click(); });
    await flush();
    expect(host.querySelector('[data-persona-page="supervision"]')).not.toBeNull();
    expect(host.querySelector('[data-persona-panel="supervision"]')?.hasAttribute("hidden")).toBe(false);
    expect(host.querySelector('[data-persona-panel="memory"]')?.hasAttribute("hidden")).toBe(true);
    expect(host.querySelector('[data-settings-group="triage"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="context-dir-filter"]')).not.toBeNull();

    await act(async () => { tabs[2]!.click(); });
    await flush();
    expect(host.querySelector('[data-persona-page="security"]')).not.toBeNull();
    expect(host.querySelector(`select[aria-label="${t("settings-assistantsettings.default_permissions")}"]`)).not.toBeNull();

    await act(async () => { tabs[3]!.click(); });
    await flush();
    expect(host.querySelector('[data-persona-page="runtime"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="runs-on"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="claude-interactive"]')).not.toBeNull();
  });

  it("calls onPage when controlled by URL routing", async () => {
    const onPage = vi.fn();
    await act(async () => root.render(<AssistantSettings bare requested="security" onPage={onPage} />));
    await flush();

    expect(host.querySelector('[data-persona-page="security"]')).not.toBeNull();
    const runtimeBtn = [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] button')].find(
      (b) => b.textContent === t("settings-assistantsettings.page_runtime"),
    )!;
    await act(async () => { runtimeBtn.click(); });
    expect(onPage).toHaveBeenCalledWith("runtime");
  });
});
