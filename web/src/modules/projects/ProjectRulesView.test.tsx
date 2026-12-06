// @vitest-environment jsdom
// Component tests for the Projects Rules tab: ordered list & summary text, drag/button reorder with revision
// and stale revision handling, create/edit dialog payloads + inline validation, delete confirmation,
// conflict warnings, and the interactive Test panel.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { chooseManager } from "../../lib/manager-choice";
import type { ProjectRecord, ProjectRule, ProjectRuleset, ProjectRuleWarning } from "../../lib/projects";
import { ProjectsPage } from "./ProjectsPage";
import { ProjectRulesView } from "./ProjectRulesView";
import { isRulesRoute } from "./ProjectsTabs";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const jsonResponse = (body: unknown, status = 200) =>
  Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement, value: string) {
  const proto =
    el instanceof HTMLTextAreaElement
      ? HTMLTextAreaElement.prototype
      : el instanceof HTMLSelectElement
        ? HTMLSelectElement.prototype
        : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const SAMPLE_PROJECTS: ProjectRecord[] = [
  {
    id: "persona-web",
    name: "Persona Web",
    status: "active",
    signals: {},
    revision: 2,
    created_at: "2026-11-20T09:00:00Z",
    updated_at: "2026-12-02T11:00:00Z",
  },
  {
    id: "infra-core",
    name: "Infra Core",
    status: "active",
    signals: {},
    revision: 1,
    created_at: "2026-11-20T09:00:00Z",
    updated_at: "2026-12-02T11:00:00Z",
  },
  {
    id: "legacy-sync",
    name: "Legacy Sync",
    status: "archived",
    signals: {},
    revision: 4,
    created_at: "2026-10-01T09:00:00Z",
    updated_at: "2026-11-10T11:00:00Z",
  },
];

const SAMPLE_RULES: ProjectRule[] = [
  {
    id: "rule-1",
    priority: 1,
    enabled: true,
    project_id: "persona-web",
    subject_kinds: ["session", "todo"],
    conditions: {
      folders: [{ machine_id: "macbook", pattern: "~/code/persona" }],
      repos: ["github.com/nwverse/persona"],
    },
    note: "Primary Persona repo rule",
    created_at: "2026-12-01T10:00:00Z",
    updated_at: "2026-12-01T10:00:00Z",
  },
  {
    id: "rule-2",
    priority: 2,
    enabled: true,
    project_id: "infra-core",
    subject_kinds: ["session"],
    conditions: {
      folders: [{ machine_id: "macbook", pattern: "~/code/persona/server" }],
    },
    created_at: "2026-12-01T10:05:00Z",
    updated_at: "2026-12-01T10:05:00Z",
  },
  {
    id: "rule-3",
    priority: 3,
    enabled: false,
    project_id: "legacy-sync",
    subject_kinds: ["inbox_item"],
    conditions: {
      channels: ["github:org/legacy"],
      channel_refs: [{ kind: "mail", id: "legacy@example.com" }],
    },
    created_at: "2026-12-01T10:10:00Z",
    updated_at: "2026-12-01T10:10:00Z",
  },
];

const SAMPLE_WARNINGS: ProjectRuleWarning[] = [
  {
    rule_id: "rule-2",
    reason: "shadowed",
    shadowed_by: "rule-1",
    message: "An earlier rule matches every item this rule could match.",
  },
  {
    rule_id: "rule-3",
    reason: "inactive_target",
    message: "The target Project is inactive.",
  },
];

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  history.replaceState(null, "", "/projects/rules");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  chooseManager(null);
  host.remove();
  vi.unstubAllGlobals();
});

describe("Projects top tabs and routing", () => {
  it("distinguishes /projects/rules from a project slug /project/rules", () => {
    history.replaceState(null, "", "/projects/rules");
    expect(isRulesRoute("rules")).toBe(true);
    history.replaceState(null, "", "/project/rules");
    expect(isRulesRoute("rules")).toBe(false);
    history.replaceState(null, "", "/projects/rules");
    expect(isRulesRoute("persona-web")).toBe(false);
  });

  it("renders Projects and Rules top tabs with linkable routes", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/project-rules") return jsonResponse({ revision: 1, rules: SAMPLE_RULES });
        if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: SAMPLE_WARNINGS });
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
        return jsonResponse({});
      }),
    );

    act(() => root.render(<ProjectsPage id="rules" onToggleSidebar={() => {}} />));
    await flush();

    const projectsTab = host.querySelector<HTMLAnchorElement>('[data-projects-tab="projects"]');
    const rulesTab = host.querySelector<HTMLAnchorElement>('[data-projects-tab="rules"]');
    expect(projectsTab?.getAttribute("href")).toBe("/projects");
    expect(rulesTab?.getAttribute("href")).toBe("/projects/rules");
    expect(rulesTab?.getAttribute("aria-current")).toBe("page");
  });
});

describe("ProjectRulesView", () => {
  it("renders ordered rules with readable condition summary text, note, kinds, and conflict warnings", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/project-rules") return jsonResponse({ revision: 4, rules: SAMPLE_RULES });
        if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: SAMPLE_WARNINGS });
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
        return jsonResponse({});
      }),
    );

    act(() => root.render(<ProjectRulesView onToggleSidebar={() => {}} />));
    await flush();

    const rows = [...host.querySelectorAll<HTMLLIElement>("[data-rule-row]")];
    expect(rows.map((r) => r.getAttribute("data-rule-row"))).toEqual(["rule-1", "rule-2", "rule-3"]);

    expect(rows[0].querySelector("[data-rule-number]")?.textContent).toBe("#1");
    expect(rows[0].querySelector("[data-rule-summary]")?.textContent).toBe(
      [
        t("projects.rule_summary_folder_machine", { machine: "macbook", pattern: "~/code/persona" }),
        t("projects.rule_summary_repo", { repos: "github.com/nwverse/persona" }),
      ].join(t("projects.rule_summary_sep")),
    );
    expect(rows[0].textContent).toContain("Primary Persona repo rule");
    expect(rows[0].textContent).toContain("Persona Web");

    // Conflict warnings shown inline on rule-2 (shadowed by #1) and rule-3 (inactive target).
    const shadowed = rows[1].querySelector('[data-rule-warning="shadowed"]');
    expect(shadowed?.textContent).toContain(t("projects.rules_warning_shadowed", { number: 1 }));
    const inactive = rows[2].querySelector('[data-rule-warning="inactive_target"]');
    expect(inactive?.textContent).toContain(t("projects.rules_warning_inactive_target"));
  });

  it("reorders rules via up/down buttons sending full ordered id list + revision and handles stale 409 revision", async () => {
    let failConflict = false;
    const latestFromServer: ProjectRuleset = {
      revision: 9,
      rules: [SAMPLE_RULES[2], SAMPLE_RULES[0], SAMPLE_RULES[1]],
    };
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/project-rules" && (!init?.method || init.method === "GET")) {
        return jsonResponse(failConflict ? latestFromServer : { revision: 4, rules: SAMPLE_RULES });
      }
      if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: [] });
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname === "/api/v1/project-rules/order" && init?.method === "PUT") {
        if (failConflict) {
          return jsonResponse({ error: "Rules were changed", code: "project.conflict" }, 409);
        }
        const body = JSON.parse(String(init.body)) as { revision: number; ids: string[] };
        const byId = new Map(SAMPLE_RULES.map((r) => [r.id, r]));
        return jsonResponse({
          revision: body.revision + 1,
          rules: body.ids.map((id, i) => ({ ...byId.get(id)!, priority: i + 1 })),
        });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<ProjectRulesView onToggleSidebar={() => {}} />));
    await flush();

    // Move rule #2 up to #1.
    const moveUp2 = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("projects.rules_move_up", { number: 2 })}"]`)!;
    act(() => moveUp2.click());
    await flush();

    const orderCalls = fetchMock.mock.calls.filter(
      ([u, init]) => String(u) === "/api/v1/project-rules/order" && init?.method === "PUT",
    );
    expect(orderCalls).toHaveLength(1);
    expect(JSON.parse(String(orderCalls[0][1]!.body))).toEqual({
      revision: 4,
      ids: ["rule-2", "rule-1", "rule-3"],
    });
    expect([...host.querySelectorAll("[data-rule-row]")].map((r) => r.getAttribute("data-rule-row"))).toEqual([
      "rule-2",
      "rule-1",
      "rule-3",
    ]);

    // Trigger a stale revision 409 when moving rule #3 up -> reverts order and shows reload banner.
    failConflict = true;
    const moveUp3 = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("projects.rules_move_up", { number: 3 })}"]`)!;
    act(() => moveUp3.click());
    await flush();

    const secondOrder = fetchMock.mock.calls.filter(
      ([u, init]) => String(u) === "/api/v1/project-rules/order" && init?.method === "PUT",
    )[1];
    expect(JSON.parse(String(secondOrder[1]!.body))).toEqual({
      revision: 5,
      ids: ["rule-2", "rule-3", "rule-1"],
    });
    // Reverted back to pre-conflict order (never silently overwritten).
    expect([...host.querySelectorAll("[data-rule-row]")].map((r) => r.getAttribute("data-rule-row"))).toEqual([
      "rule-2",
      "rule-1",
      "rule-3",
    ]);
    const banner = host.querySelector("[data-rules-stale-banner]");
    expect(banner?.textContent).toContain(t("projects.rules_stale_revision"));

    // While stale, mutating controls (toggle, edit, delete, reorder, create) are disabled to prevent silent overwrite.
    expect(host.querySelector<HTMLButtonElement>('[data-testid="rules-new-button"]')?.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>(`button[aria-label="${t("projects.rules_edit_aria", { number: 1 })}"]`)?.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>(`button[aria-label="${t("projects.rules_toggle_enabled", { number: 1 })}"]`)?.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>(`button[aria-label="${t("projects.rules_delete_aria", { number: 1 })}"]`)?.disabled).toBe(true);

    // Clicking Reload fetches the latest server order and clears the banner.
    const reloadBtn = host.querySelector<HTMLButtonElement>('[data-testid="rules-reload-button"]')!;
    act(() => reloadBtn.click());
    await flush();

    expect(host.querySelector("[data-rules-stale-banner]")).toBeNull();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="rules-new-button"]')?.disabled).toBe(false);
    expect([...host.querySelectorAll("[data-rule-row]")].map((r) => r.getAttribute("data-rule-row"))).toEqual([
      "rule-3",
      "rule-1",
      "rule-2",
    ]);
  });

  it("creates and edits rules with expected payloads and shows inline server validation errors", async () => {
    let rejectNextCreate = true;
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/project-rules" && (!init?.method || init.method === "GET")) {
        return jsonResponse({ revision: 4, rules: SAMPLE_RULES });
      }
      if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: [] });
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname === "/api/v1/project-rules" && init?.method === "POST") {
        if (rejectNextCreate) {
          rejectNextCreate = false;
          return jsonResponse({ error: "Check details", code: "project.invalid_folder_pattern" }, 400);
        }
        return jsonResponse({ revision: 5, rules: SAMPLE_RULES }, 201);
      }
      if (url.pathname === "/api/v1/project-rules/rule-3" && init?.method === "PUT") {
        return jsonResponse({ revision: 6, rules: SAMPLE_RULES });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<ProjectRulesView onToggleSidebar={() => {}} />));
    await flush();

    // Open New rule dialog.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="rules-new-button"]')!.click());
    await flush();

    // Select Infra Core target, uncheck inbox_item, add folder + repo + keyword chips + channel + note.
    act(() => {
      setInputValue(document.querySelector<HTMLSelectElement>('[data-rule-field="project_id"]')!, "infra-core");
      document.querySelector<HTMLButtonElement>('[data-rule-kind="inbox_item"]')!.click();
      document.querySelector<HTMLButtonElement>('[data-testid="rule-add-folder"]')!.click();
      document.querySelector<HTMLButtonElement>('[data-testid="rule-add-repo"]')!.click();
      document.querySelector<HTMLButtonElement>('[data-testid="rule-add-channel"]')!.click();
    });
    await flush();

    act(() => {
      const folderInput = document.querySelector<HTMLInputElement>('[data-rule-folder-row="0"] input')!;
      setInputValue(folderInput, "~/code/infra");
      const repoInput = document.querySelector<HTMLInputElement>('[data-rule-repo-row="0"] input')!;
      setInputValue(repoInput, "github.com/org/infra");
      const kwInput = document.querySelector<HTMLInputElement>("[data-rule-keyword-input]")!;
      setInputValue(kwInput, "postgres");
    });
    await flush();
    act(() => {
      document.querySelector<HTMLButtonElement>('[data-testid="rule-add-keyword"]')!.click();
      const chInput = document.querySelector<HTMLInputElement>('[data-rule-channel-row="0"] input')!;
      setInputValue(chInput, "github:org/infra");
      setInputValue(document.querySelector<HTMLTextAreaElement>('[data-rule-field="note"]')!, "Infra rule note");
    });
    await flush();

    // First submit returns 400 -> inline validation message shown in dialog.
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="rule-form-save"]')!.click());
    await flush();
    expect(document.querySelector("[data-rule-form-error]")?.textContent).toBe(
      t("projects.rule_err_invalid_folder"),
    );

    // Second submit succeeds with the exact expected payload.
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="rule-form-save"]')!.click());
    await flush();

    const postCall = fetchMock.mock.calls.find(
      ([u, init]) => String(u) === "/api/v1/project-rules" && init?.method === "POST",
    );
    expect(JSON.parse(String(postCall![1]!.body))).toEqual({
      enabled: true,
      project_id: "infra-core",
      subject_kinds: ["session", "todo"],
      conditions: {
        folders: [{ machine_id: "*", pattern: "~/code/infra" }],
        repos: ["github.com/org/infra"],
        keywords: ["postgres"],
        channels: ["github:org/infra"],
      },
      note: "Infra rule note",
    });

    // Edit rule #3 and verify existing channel_refs are preserved in PUT payload.
    const editBtn3 = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("projects.rules_edit_aria", { number: 3 })}"]`)!;
    act(() => editBtn3.click());
    await flush();
    act(() => {
      setInputValue(document.querySelector<HTMLTextAreaElement>('[data-rule-field="note"]')!, "Updated note");
    });
    await flush();
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="rule-form-save"]')!.click());
    await flush();

    const putCall = fetchMock.mock.calls.find(
      ([u, init]) => String(u) === "/api/v1/project-rules/rule-3" && init?.method === "PUT",
    );
    expect(JSON.parse(String(putCall![1]!.body))).toEqual({
      enabled: false,
      project_id: "legacy-sync",
      subject_kinds: ["inbox_item"],
      conditions: {
        channels: ["github:org/legacy"],
        channel_refs: [{ kind: "mail", id: "legacy@example.com" }],
      },
      note: "Updated note",
    });
  });

  it("deletes a rule after confirmation and runs the Test panel showing per-rule results and target project", async () => {
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/project-rules" && (!init?.method || init.method === "GET")) {
        return jsonResponse({ revision: 4, rules: SAMPLE_RULES });
      }
      if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: [] });
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname === "/api/v1/project-rules/rule-2" && init?.method === "DELETE") {
        return jsonResponse({ revision: 5, rules: SAMPLE_RULES.filter((r) => r.id !== "rule-2") });
      }
      if (url.pathname === "/api/v1/project-rules/test" && init?.method === "POST") {
        return jsonResponse({
          locked: false,
          matched_rule: SAMPLE_RULES[0],
          effective_project: { project_id: "persona-web", path: "own" },
          evaluated: [
            {
              rule_id: "rule-1",
              matched: true,
              reason: "matched",
              message: "This rule matched.",
              conditions: ["folders", "repos"],
            },
          ],
        });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<ProjectRulesView onToggleSidebar={() => {}} />));
    await flush();

    // Open Test panel, switch to Paste attributes, enter attributes, and run test.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="rules-test-toggle"]')!.click());
    await flush();
    const attrsRadio = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) =>
      b.textContent?.includes(t("projects.test_mode_attrs")),
    )!;
    act(() => attrsRadio.click());
    await flush();

    act(() => {
      setInputValue(host.querySelector<HTMLInputElement>('[data-test-attr="folder"]')!, "~/code/persona");
      setInputValue(host.querySelector<HTMLInputElement>('[data-test-attr="repos"]')!, "github.com/nwverse/persona");
    });
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="rule-test-run"]')!.click());
    await flush();

    const testCall = fetchMock.mock.calls.find(
      ([u, init]) => String(u) === "/api/v1/project-rules/test" && init?.method === "POST",
    );
    expect(JSON.parse(String(testCall![1]!.body))).toEqual({
      attributes: {
        kind: "session",
        folder: "~/code/persona",
        repos: ["github.com/nwverse/persona"],
      },
    });
    const resultBox = host.querySelector("[data-rule-test-result]");
    expect(resultBox?.textContent).toContain("Persona Web");
    expect(resultBox?.textContent).toContain("This rule matched.");
    expect(resultBox?.querySelector('[data-test-eval="rule-1"]')?.textContent).toContain(
      t("projects.test_eval_matched"),
    );

    // Delete rule #2 with confirmation dialog.
    const deleteBtn2 = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("projects.rules_delete_aria", { number: 2 })}"]`)!;
    act(() => deleteBtn2.click());
    await flush();
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="rule-delete-confirm"]')!.click());
    await flush();

    expect(
      fetchMock.mock.calls.some(([u, init]) => String(u) === "/api/v1/project-rules/rule-2" && init?.method === "DELETE"),
    ).toBe(true);
    expect(host.querySelector('[data-rule-row="rule-2"]')).toBeNull();
  });
});
