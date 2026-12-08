// @vitest-environment jsdom
// Component tests for the roles panel: the reporting tree, the add / edit dialog, Open, and the locked root.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { RoleRecord, RoleSpec } from "./api";
import { layoutRoles, reportsToChoices, slugifyRoleName } from "./hierarchy";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const api = vi.hoisted(() => ({
  listRoles: vi.fn(),
  createRole: vi.fn(),
  updateRole: vi.fn(),
  deleteRole: vi.fn(),
  openRole: vi.fn(),
}));
vi.mock("./api", () => ({ ...api, roleErrorText: (e: unknown) => (e instanceof Error ? e.message : String(e)) }));
vi.mock("../../lib/projects", () => ({ listProjectRoutingOptions: async () => ({ nodePools: [], assistants: [] }) }));
const navigate = vi.hoisted(() => vi.fn());
vi.mock("../../lib/router", async (orig) => ({ ...(await orig<typeof import("../../lib/router")>()), navigate }));

import { ScopeRolesPanel } from "./ScopeRolesPanel";

function role(slug: string, patch: Partial<RoleSpec> = {}, extra: Partial<RoleRecord> = {}): RoleRecord {
  const scope = "web";
  return {
    id: `role:${scope}:${slug}`,
    spec: {
      scope_kind: "project", scope_id: scope, slug, name: slug, residency: "on_demand", status: "active",
      capabilities: { can_spawn: false, can_delegate: false, allow_write: false, allow_outbound: false, max_active_children: 0 },
      ...patch,
    },
    revision: 1, created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-01T00:00:00Z",
    ...extra,
  };
}

const PM = role("project-manager", { name: "Project manager", archetype: "lead", residency: "resident", locked_root: true, reports_to: "project:web" }, { runtime_state: "running" });
const REVIEWER = role("reviewer", { name: "Reviewer", archetype: "reviewer", reports_to: PM.id }, { runtime_state: "hibernated" });
const LOOSE = role("scribe", { name: "Scribe" });
const ARCHIVED = role("old", { name: "Old", status: "archived", reports_to: PM.id });

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

let host: HTMLDivElement;
let root: Root;

async function mount(records: RoleRecord[], manager?: string) {
  api.listRoles.mockResolvedValue(records);
  await act(async () => { root.render(<ScopeRolesPanel scopeKind="project" scopeID="web" rootAnchor="Web" manager={manager} />); });
  await flush();
}

const q = (sel: string) => host.querySelector<HTMLElement>(sel);
const click = async (el: Element | null) => { await act(async () => { (el as HTMLElement).click(); }); await flush(); };
const dialog = () => document.body.querySelector<HTMLElement>("[data-role-form]");
function type(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(() => {
  Object.values(api).forEach((f) => f.mockReset());
  navigate.mockReset();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("layoutRoles", () => {
  it("nests subordinates under the role they report to and leaves out archived roles", () => {
    const { tree, unattached } = layoutRoles([LOOSE, REVIEWER, ARCHIVED, PM]);
    expect(tree.map((r) => [r.record.spec.slug, r.depth])).toEqual([["project-manager", 0], ["reviewer", 1]]);
    expect(unattached.map((r) => r.spec.slug)).toEqual(["scribe"]);
  });

  it("never loops on a reporting cycle", () => {
    const a = role("a", { reports_to: "role:web:b" });
    const b = role("b", { reports_to: "role:web:a" });
    const { tree, unattached } = layoutRoles([a, b]);
    expect(tree).toHaveLength(0);
    expect(unattached.map((r) => r.spec.slug)).toEqual(["a", "b"]);
  });

  it("offers neither the role itself nor its subordinates as a reporting target", () => {
    expect(reportsToChoices([PM, REVIEWER, LOOSE], PM).map((r) => r.spec.slug)).toEqual(["scribe"]);
    expect(reportsToChoices([PM, REVIEWER, LOOSE], REVIEWER).map((r) => r.spec.slug)).toEqual(["project-manager", "scribe"]);
  });

  it("derives a valid slug from a name", () => {
    expect(slugifyRoleName("Code Reviewer")).toBe("code-reviewer");
    expect(slugifyRoleName("评审")).toBe("role");
    expect(slugifyRoleName("Reviewer", new Set(["reviewer"]))).toBe("reviewer-2");
  });
});

describe("ScopeRolesPanel", () => {
  it("draws the hierarchy with each role's pills and indentation", async () => {
    await mount([LOOSE, REVIEWER, PM]);
    expect(api.listRoles).toHaveBeenCalledWith("web", "project", undefined);
    const rows = [...host.querySelectorAll<HTMLElement>("[data-role-row]")];
    expect(rows.map((r) => [r.dataset.roleRow, r.dataset.roleDepth, r.dataset.roleState])).toEqual([
      ["project-manager", "0", "running"],
      ["reviewer", "1", "hibernated"],
      ["scribe", "0", "not_started"],
    ]);
    expect(q("[data-role-row='reviewer'] [data-role-reports-to]")?.textContent).toContain("Project manager");
    expect(q("[data-roles-unattached] [data-role-row='scribe']")).not.toBeNull();
  });

  it("shows an empty state with no roles", async () => {
    await mount([]);
    expect(q("[data-role-row]")).toBeNull();
    expect(q("[data-role-add]") ?? q("[data-testid='role-add']")).not.toBeNull();
  });

  it("opens a role's conversation and navigates to it", async () => {
    await mount([PM, REVIEWER]);
    api.openRole.mockResolvedValue(role("reviewer", {}, { bound_session_id: "s-9", bound_machine_id: "m-1", runtime_state: "running" }));
    await click(q("[data-testid='role-open-reviewer']"));
    expect(api.openRole).toHaveBeenCalledWith("web", "reviewer", undefined);
    expect(navigate).toHaveBeenCalledWith(expect.objectContaining({ name: "persona", sid: "s-9", mid: "m-1" }));
  });

  it("forwards the manager on role calls and keeps it on the Open link", async () => {
    await mount([PM, REVIEWER], "m2");
    expect(api.listRoles).toHaveBeenCalledWith("web", "project", "m2");
    api.openRole.mockResolvedValue(role("reviewer", {}, { bound_session_id: "s-9", bound_machine_id: "m-1", runtime_state: "running" }));
    await click(q("[data-testid='role-open-reviewer']"));
    expect(api.openRole).toHaveBeenCalledWith("web", "reviewer", "m2");
    expect(navigate).toHaveBeenCalledWith(expect.objectContaining({ name: "persona", sid: "s-9", mid: "m-1", manager: "m2" }));
  });

  it("creates a role from the dialog, reporting to the root by default", async () => {
    await mount([PM]);
    api.createRole.mockResolvedValue(role("qa"));
    await click(q("[data-testid='role-add']"));
    const form = dialog()!;
    expect(form).not.toBeNull();
    await act(async () => { type(form.querySelector<HTMLInputElement>("[data-role-field='name']")!, "QA"); });
    expect(form.querySelector<HTMLInputElement>("[data-role-field='slug']")!.value).toBe("qa");
    await act(async () => { type(form.querySelector<HTMLTextAreaElement>("[data-role-field='charter']")!, "Test everything"); });
    await click(form.querySelector("[data-role-cap='allow_write']"));
    await click(document.body.querySelector("[data-testid='role-form-submit']"));
    expect(api.createRole).toHaveBeenCalledTimes(1);
    const sent = api.createRole.mock.calls[0]![0] as RoleSpec;
    expect(sent).toMatchObject({
      scope_kind: "project", scope_id: "web", slug: "qa", name: "QA", charter: "Test everything",
      residency: "on_demand", reports_to: PM.id, workspace_mode: "shared_ro",
      capabilities: { allow_write: true, can_spawn: false },
    });
    expect(dialog()).toBeNull();
  });

  it("edits a role in place, keeping its slug and the fields the form does not show", async () => {
    const reviewer = role("reviewer", { name: "Reviewer", reports_to: PM.id, rulebook_slugs: ["house-style"] });
    await mount([PM, reviewer]);
    api.updateRole.mockResolvedValue(reviewer);
    await click(q("[data-testid='role-edit-reviewer']"));
    const form = dialog()!;
    expect(form.querySelector("[data-role-field='slug']")).toBeNull();
    await act(async () => { type(form.querySelector<HTMLInputElement>("[data-role-field='name']")!, "Lead reviewer"); });
    await click(document.body.querySelector("[data-testid='role-form-submit']"));
    expect(api.updateRole).toHaveBeenCalledWith("web", "reviewer", expect.objectContaining({
      slug: "reviewer", name: "Lead reviewer", reports_to: PM.id, rulebook_slugs: ["house-style"],
    }), undefined, 1);
  });

  it("keeps the form open and shows the error when the hub rejects a stale revision", async () => {
    const reviewer = role("reviewer", { name: "Reviewer", reports_to: PM.id });
    await mount([PM, reviewer]);
    api.updateRole.mockRejectedValue(new Error("role was changed by someone else; reload and retry"));
    await click(q("[data-testid='role-edit-reviewer']"));
    await act(async () => { type(dialog()!.querySelector<HTMLInputElement>("[data-role-field='name']")!, "Draft name"); });
    await click(document.body.querySelector("[data-testid='role-form-submit']"));
    expect(api.updateRole).toHaveBeenCalledWith("web", "reviewer", expect.anything(), undefined, 1);
    expect(dialog()).not.toBeNull();
    expect(dialog()!.querySelector("[role='alert']")?.textContent).toContain("changed by someone else");
    expect(dialog()!.querySelector<HTMLInputElement>("[data-role-field='name']")!.value).toBe("Draft name");
  });

  it("forwards the manager when editing and archiving", async () => {
    const reviewer = role("reviewer", { name: "Reviewer", reports_to: PM.id });
    await mount([PM, reviewer], "m2");
    api.updateRole.mockResolvedValue(reviewer);
    await click(q("[data-testid='role-edit-reviewer']"));
    await click(document.body.querySelector("[data-testid='role-form-submit']"));
    expect(api.updateRole).toHaveBeenCalledWith("web", "reviewer", expect.anything(), "m2", 1);
    api.deleteRole.mockResolvedValue(reviewer);
    await click(q("[data-testid='role-archive-reviewer']"));
    await click(document.body.querySelector("[data-testid='role-archive-confirm']"));
    expect(api.deleteRole).toHaveBeenCalledWith("web", "reviewer", "m2");
  });

  it("will not archive the locked root, and archives other roles after confirming", async () => {
    await mount([PM, REVIEWER]);
    const rootButton = q("[data-testid='role-archive-project-manager']") as HTMLButtonElement;
    expect(rootButton.disabled).toBe(true);
    await click(rootButton);
    expect(document.body.querySelector("[data-testid='role-archive-confirm']")).toBeNull();
    expect(api.deleteRole).not.toHaveBeenCalled();

    api.deleteRole.mockResolvedValue({ ...REVIEWER, spec: { ...REVIEWER.spec, status: "archived" } });
    await click(q("[data-testid='role-archive-reviewer']"));
    await click(document.body.querySelector("[data-testid='role-archive-confirm']"));
    expect(api.deleteRole).toHaveBeenCalledWith("web", "reviewer", undefined);
  });
});
