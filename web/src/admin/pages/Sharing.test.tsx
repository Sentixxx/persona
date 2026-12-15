// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { setCsrf, setTransport } from "../api";
import { share } from "../store";
import type { AdminMachine, AdminOwnerOverviewResponse, AdminSessionsResponse } from "../types";
import { Sharing } from "./Sharing";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;

interface RecordedCall {
  method: string;
  path: string;
  body: Record<string, unknown>;
  csrf?: string;
}

const flush = async () => {
  for (let i = 0; i < 14; i++) await act(async () => { await Promise.resolve(); });
};

const dialog = () => [...document.body.querySelectorAll('[role="dialog"]')].at(-1) ?? null;
const findButton = (rootEl: ParentNode, label: string) =>
  [...rootEl.querySelectorAll("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);

const SAMPLE_MACHINES: AdminMachine[] = [
  { id: "workstation", name: "Workstation", kind: "local", online: true, state: "active" },
  { id: "laptop", name: "Laptop", kind: "link", online: false, state: "active" },
];

const SAMPLE_OVERVIEW: AdminOwnerOverviewResponse = {
  subjects: [
    {
      owner_subject: "sub-1",
      label: "我",
      revision: 1,
      devices: [
        { credential_id: "dev-1", name: "iPhone", kind: "phone", role: "full", status: "active", binding_revision: 1, last_seen: new Date().toISOString() },
        { credential_id: "dev-2", name: "Old Browser", kind: "other", role: "full", status: "revoked", binding_revision: 2, revoked_at: new Date().toISOString() },
      ],
      sessions: [
        { machine_id: "workstation", machine_name: "Workstation", session_id: "sess-owned", title: "Release notes review", updated_at: new Date().toISOString(), owner_revision: 1, attributed_at: new Date().toISOString() },
      ],
      shares: [
        {
          share_id: "sh-1",
          machine_id: "workstation",
          machine_name: "Workstation",
          session_id: "sess-owned",
          session_title: "Release notes review",
          status: "active",
          publication_status: "frozen",
          selection_count: 5,
          include_future: false,
          show_tools: false,
          created_at: new Date().toISOString(),
          expires_at: new Date(Date.now() + 48 * 3600 * 1000).toISOString(),
        },
      ],
    },
  ],
};

const SAMPLE_SESSIONS: AdminSessionsResponse = {
  machine: { id: "workstation", name: "Workstation", online: true },
  total: 2,
  sessions: [
    {
      machine_id: "workstation",
      machine_name: "Workstation",
      session_id: "sess-legacy",
      title: "Legacy refactor notes",
      agent: "claude",
      status: "idle",
      updated_at: new Date().toISOString(),
      owner_subject: null,
      owner_revision: 0,
    },
    {
      machine_id: "workstation",
      machine_name: "Workstation",
      session_id: "sess-owned",
      title: "Release notes review",
      agent: "codex",
      status: "idle",
      updated_at: new Date(Date.now() - 60_000).toISOString(),
      owner_subject: "sub-1",
      owner_label: "我",
      owner_revision: 1,
    },
  ],
};

beforeEach(() => {
  setCsrf("csrf-tok");
  share({ mesh: null });
  history.replaceState(null, "", "/admin/sharing");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  setCsrf("");
  share({ mesh: null });
});

describe("Sharing Admin page", () => {
  it("lists owners with devices, sessions, and tokenless shares, and supports creating with an audit reason", async () => {
    const calls: RecordedCall[] = [];
    let overview: AdminOwnerOverviewResponse = structuredClone(SAMPLE_OVERVIEW);

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(overview), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
        const created = { owner_subject: "sub-2", label: String(body.label), revision: 1 };
        overview = {
          subjects: [...overview.subjects, { ...created, devices: [], sessions: [], shares: [] }],
        };
        return new Response(JSON.stringify(created), { status: 201 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Sharing />));
    await flush();

    // Renders owner name, bound devices (active & revoked), attributed sessions (computer + title), and share link status without any URL/token.
    expect(host.textContent).toContain("我");
    expect(host.textContent).toContain("iPhone");
    expect(host.textContent).toContain("Old Browser");
    expect(host.textContent).toContain("Workstation");
    expect(host.textContent).toContain("Release notes review");
    expect(host.textContent).not.toContain("/share/");
    expect(host.textContent).not.toContain("sub-1");

    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    // Create new owner subject sends automatic audit reason.
    const createBtn = findButton(host, "新建所有者")!;
    await act(async () => createBtn.click());
    await flush();
    const createDlg = dialog()!;
    const createInput = createDlg.querySelector<HTMLInputElement>("input")!;
    await act(async () => {
      setValue.call(createInput, "协作者");
      createInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => findButton(createDlg, "创建")!.click());
    await flush();

    const postCall = calls.find((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects");
    expect(postCall?.csrf).toBe("csrf-tok");
    expect(postCall?.body).toMatchObject({ label: "协作者" });
    expect(String(postCall?.body.reason).length).toBeGreaterThan(0);
    expect(host.textContent).toContain("协作者");
  });

  it("browses session ownership without offering to claim on behalf of an owner", async () => {
    const calls: RecordedCall[] = [];
    const sessionsResp: AdminSessionsResponse = structuredClone(SAMPLE_SESSIONS);
    sessionsResp.sessions.push({
      ...sessionsResp.sessions[0], session_id: "sess-pending", title: "Delegated report",
      claim_candidate_subject: "sub-2", claim_candidate_label: "协作者", claim_recorded_at: new Date().toISOString(),
    });
    sessionsResp.total++;

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = init?.body ? JSON.parse(String(init.body)) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/owner-subjects/overview") return new Response(JSON.stringify(SAMPLE_OVERVIEW), { status: 200 });
      if (url === "/api/v1/admin/machines") return new Response(JSON.stringify({ machines: SAMPLE_MACHINES, tls: false, restart: { required: false, reasons: [] } }), { status: 200 });
      if (url.startsWith("/api/v1/admin/sessions?machine_id=workstation")) return new Response(JSON.stringify(sessionsResp), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    history.replaceState(null, "", "/admin/sharing?tab=claim");
    await act(async () => root.render(<Sharing />));
    await flush();

    // Lists sessions by computer with title and owner status.
    expect(host.textContent).toContain("Legacy refactor notes");
    expect(host.textContent).toContain("Release notes review");
    expect(host.textContent).toContain("未归属");
    expect(host.textContent).toContain("待协作者本人确认");
    expect(host.textContent).toContain("候选记录时间");
    expect(host.textContent).not.toContain("归属：协作者");
    expect(host.textContent).toContain("我");

    expect(findButton(host, "查看并认领")).toBeFalsy();
    expect(calls.every((call) => call.method === "GET")).toBe(true);
  });

  it("refuses mutations on a member hub and points administrators to the primary hub", async () => {
    share({
      mesh: {
        role: "member",
        center: { hub_id: "center-1", name: "书房 NAS", online: true },
        term: 1,
        hubs: [],
      },
    });
    setTransport(async () => new Response(JSON.stringify({ code: "member_hub", error: "Managed by center" }), { status: 409 }));

    await act(async () => root.render(<Sharing />));
    await flush();

    expect(host.textContent).toContain("书房 NAS");
    expect(findButton(host, "新建所有者")).toBeUndefined();
    expect(findButton(host, "查看并认领")).toBeUndefined();
  });
});
