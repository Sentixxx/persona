// @vitest-environment jsdom
// The project page's Directions board: direction groups with Unfiled, the four Issue states and the Needs-you filter,
// folded execution sessions, quick Issue entry, and direction create / archive / restore / move calls.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ProjectDirectionsBoard } from "./ProjectDirectionsBoard";
import { normalizeBoard, type BoardIssue, type ProjectBoard, type ProjectStream } from "./project-board-api";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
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
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const PROJECT = "persona-web";
const BASE = `/api/v1/projects/${PROJECT}`;

const stream = (id: string, name: string, status: ProjectStream["status"] = "active"): ProjectStream => ({
  id,
  project_id: PROJECT,
  name,
  description: `${name} work`,
  status,
  sort_order: 0,
  created_at: "2026-12-10T09:00:00Z",
  updated_at: "2026-12-10T09:00:00Z",
});

const issue = (id: string, lane: BoardIssue["lane"], extra: Partial<BoardIssue> = {}): BoardIssue => ({
  id,
  title: `Issue ${id}`,
  lane,
  status: lane,
  summary: `Progress on ${id}`,
  agents: { count: 0, labels: [] },
  needs_you: lane === "needs_user",
  assignee_kind: "none",
  created_at: "2026-12-10T09:00:00Z",
  updated_at: "2026-12-11T09:00:00Z",
  ...extra,
});

const counts = (issues: BoardIssue[], doneExtra = 0) => {
  const c = { intake: 0, in_progress: 0, needs_user: 0, done: doneExtra, open: 0 };
  for (const i of issues) {
    c[i.lane]++;
    if (i.lane !== "done") c.open++;
  }
  return c;
};

const SIDEBAR = stream("st-sidebar", "Sidebar experience");
const PERMS = stream("st-perms", "Permissions");
const OLD = stream("st-old", "Old launch", "archived");

const sidebarIssues = [
  issue("i-run", "in_progress", {
    stream_id: "st-sidebar",
    agents: { count: 2, labels: ["Fix sidebar fold", "Review sidebar"], dormant_count: 1 },
    stage: "Reviewing",
    pr_url: "https://example.com/pr/1",
  }),
  issue("i-ask", "needs_user", { stream_id: "st-sidebar", summary: "Which layout should ship?" }),
  issue("i-done", "done", { stream_id: "st-sidebar" }),
];
const unfiledIssues = [issue("i-new", "intake", { summary: undefined })];

function makeBoard(opts: { archived?: boolean; doneHidden?: number } = {}): ProjectBoard {
  const all = [...sidebarIssues, ...unfiledIssues];
  return {
    project: { id: PROJECT, name: "Persona Web" },
    counts: counts(all, opts.doneHidden ?? 0),
    streams: [
      { stream: SIDEBAR, counts: counts(sidebarIssues, opts.doneHidden ?? 0), issues: sidebarIssues, done_hidden: opts.doneHidden },
      { stream: PERMS, counts: counts([]), issues: [] },
      ...(opts.archived ? [{ stream: OLD, counts: counts([]), issues: [] }] : []),
    ],
    unfiled: { stream: null, counts: counts(unfiledIssues), issues: unfiledIssues },
    generated_at: "2026-12-16T09:00:00Z",
  };
}

const INTAKE = {
  settings: {},
  effective: { enabled: true, interval_minutes: 5, cooldown_minutes: 120, max_issues_per_wake: 8 },
};

function installFetch(opts: { doneHidden?: number } = {}) {
  const fetchMock = vi.fn((input: string, init?: RequestInit) => {
    const url = new URL(input, "http://hub.example.com");
    const method = init?.method ?? "GET";
    if (url.pathname === `${BASE}/board`) {
      return jsonResponse(makeBoard({ archived: url.searchParams.get("include_archived") === "1", doneHidden: opts.doneHidden }));
    }
    if (url.pathname === "/api/v1/projects/intake-settings") {
      if (method === "PUT") {
        const body = JSON.parse(String(init!.body)) as { disabled?: boolean };
        return jsonResponse({ settings: body, effective: { ...INTAKE.effective, enabled: !body.disabled } });
      }
      return jsonResponse(INTAKE);
    }
    if (url.pathname === `${BASE}/workspace`) {
      return jsonResponse({
        issues: [
          {
            id: "i-run",
            runs: [
              { machine_id: "mac", session_id: "s-ended", title: "Earlier attempt", active: false, released_at: "2026-12-11T00:00:00Z" },
              { machine_id: "mac", session_id: "s-live", title: "Fix sidebar fold", active: true },
            ],
          },
        ],
      });
    }
    if (url.pathname === `${BASE}/issues` && method === "POST") return jsonResponse({ issue: { id: "i-created" }, dispatch: "" });
    if (url.pathname.startsWith(`${BASE}/issues/`) && method === "PUT") {
      const body = JSON.parse(String(init!.body)) as { stream_id: string };
      return jsonResponse({ issue_id: url.pathname.split("/")[6], stream_id: body.stream_id });
    }
    if (url.pathname === `${BASE}/streams` && method === "POST") {
      const body = JSON.parse(String(init!.body)) as { name: string };
      return jsonResponse({ stream: stream("st-created", body.name) });
    }
    if (url.pathname.endsWith("/archive") && method === "POST") return jsonResponse({ stream: { ...SIDEBAR, status: "archived" } });
    if (url.pathname.startsWith(`${BASE}/streams/`) && method === "PATCH") return jsonResponse({ stream: { ...OLD, status: "active" } });
    return jsonResponse({});
  });
  vi.stubGlobal("fetch", fetchMock);
  return fetchMock;
}

const calls = (fetchMock: ReturnType<typeof installFetch>, method: string, path: string) =>
  fetchMock.mock.calls.filter(([u, init]) => new URL(String(u), "http://hub.example.com").pathname === path && (init?.method ?? "GET") === method);

const bodyOf = (call: unknown[]) => JSON.parse(String((call[1] as RequestInit).body)) as unknown;

function setValue(el: HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement, value: string) {
  const proto = Object.getPrototypeOf(el) as object;
  Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? "change" : "input", { bubbles: true }));
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  history.replaceState(null, "", `/projects/${PROJECT}`);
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

async function renderBoard(canEdit = true) {
  act(() => root.render(<ProjectDirectionsBoard projectId={PROJECT} canEdit={canEdit} />));
  await flush();
}

describe("Project directions board", () => {
  it("groups Issues by direction with Unfiled, the four states, a progress line and Agent labels", async () => {
    installFetch();
    await renderBoard();

    const groups = [...host.querySelectorAll<HTMLElement>("[data-board-group]")].map((g) => g.dataset.boardGroup);
    expect(groups).toEqual(["unfiled", "st-sidebar", "st-perms"]);

    const unfiled = host.querySelector('[data-board-group="unfiled"]')!;
    expect(unfiled.textContent).toContain(t("projects.board_unfiled"));
    expect(unfiled.querySelector('[data-board-issue="i-new"]')?.getAttribute("data-lane")).toBe("intake");
    expect(unfiled.textContent).toContain(t("projects.board_lane_intake"));

    const sidebar = host.querySelector('[data-board-group="st-sidebar"]')!;
    expect(sidebar.textContent).toContain("Sidebar experience");
    const countLanes = [...sidebar.querySelectorAll<HTMLElement>("[data-board-count]")].map((c) => c.dataset.boardCount);
    expect(countLanes).toEqual(["needs_user", "in_progress", "done"]);

    const running = sidebar.querySelector('[data-board-issue="i-run"]')!;
    expect(running.textContent).toContain(t("projects.board_lane_in_progress"));
    expect(running.querySelector("[data-board-summary]")?.textContent).toBe("Progress on i-run");
    const agents = running.querySelector("[data-board-agents]")!;
    expect(agents.textContent).toContain(t("projects.board_agents", { count: 2 }));
    expect(agents.textContent).toContain("Fix sidebar fold, Review sidebar");
    expect(running.querySelector("a")?.getAttribute("href")).toBe("/todos?id=i-run");

    expect(sidebar.querySelector('[data-board-issue="i-done"]')?.textContent).toContain(t("projects.board_lane_done"));
    expect(host.querySelector('[data-board-group="st-perms"]')?.textContent).toContain(t("projects.board_group_empty"));
  });

  it("keeps execution sessions folded until asked, then reads them on demand", async () => {
    const fetchMock = installFetch();
    await renderBoard();

    expect(host.querySelector("[data-board-sessions]")).toBeNull();
    expect(calls(fetchMock, "GET", `${BASE}/workspace`)).toHaveLength(0);
    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="board-sessions-toggle-i-run"]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.textContent).toContain(t("projects.board_details_dormant", { count: 1 }));

    act(() => toggle.click());
    await flush();

    expect(calls(fetchMock, "GET", `${BASE}/workspace`)).toHaveLength(1);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const panel = host.querySelector('[data-board-sessions="i-run"]')!;
    const links = [...panel.querySelectorAll("a")];
    expect(links.map((a) => a.textContent)).toEqual(["Fix sidebar fold", "Earlier attempt"]);
    expect(links[0].getAttribute("href")).toBe("/s/mac/s-live");
    expect(panel.textContent).toContain(t("projects.board_session_ended"));
    expect(panel.textContent).toContain(t("projects.board_stage", { stage: "Reviewing" }));

    act(() => toggle.click());
    await flush();
    expect(host.querySelector("[data-board-sessions]")).toBeNull();
  });

  it("highlights Needs you with its count and filters the board to it with a Decide shortcut", async () => {
    installFetch();
    await renderBoard();

    const needs = host.querySelector<HTMLButtonElement>('[data-board-filter="needs_user"]')!;
    expect(needs.getAttribute("data-highlight")).toBe("true");
    expect(needs.textContent).toContain("1");
    expect(host.querySelector('[data-board-filter="in_progress"]')?.getAttribute("data-highlight")).toBeNull();
    expect(host.querySelector('[data-board-issue="i-ask"]')?.querySelector('[data-testid="board-decide-i-ask"]')).not.toBeNull();

    act(() => needs.click());
    await flush();
    expect(needs.getAttribute("aria-pressed")).toBe("true");
    const shown = [...host.querySelectorAll<HTMLElement>("[data-board-issue]")].map((el) => el.dataset.boardIssue);
    expect(shown).toEqual(["i-ask"]);
    expect([...host.querySelectorAll<HTMLElement>("[data-board-group]")].map((g) => g.dataset.boardGroup)).toEqual(["st-sidebar"]);

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-decide-i-ask"]')!.click());
    await flush();
    expect(location.pathname + location.search).toBe("/todos?id=i-ask");

    // Done filter, then pressing the selected chip again returns to everything.
    const done = host.querySelector<HTMLButtonElement>('[data-board-filter="done"]')!;
    act(() => done.click());
    await flush();
    expect([...host.querySelectorAll<HTMLElement>("[data-board-issue]")].map((el) => el.dataset.boardIssue)).toEqual(["i-done"]);
    act(() => done.click());
    await flush();
    expect(host.querySelectorAll("[data-board-issue]")).toHaveLength(4);
  });

  it("adds an Issue for the manager to file, or files it under the chosen direction", async () => {
    const fetchMock = installFetch();
    await renderBoard();

    const title = host.querySelector<HTMLInputElement>("[data-board-quick-add-title]")!;
    act(() => setValue(title, "Tidy the settings page"));
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-quick-add-submit"]')!.click());
    await flush();

    const posts = calls(fetchMock, "POST", `${BASE}/issues`);
    expect(posts).toHaveLength(1);
    expect(bodyOf(posts[0])).toEqual({ title: "Tidy the settings page", assignee_kind: "none" });
    expect(calls(fetchMock, "PUT", `${BASE}/issues/i-created/stream`)).toHaveLength(0);
    expect(title.value).toBe("");

    act(() => setValue(title, "Fold the sidebar on narrow screens"));
    act(() => setValue(host.querySelector<HTMLSelectElement>("[data-board-quick-add-direction]")!, "st-sidebar"));
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-quick-add-submit"]')!.click());
    await flush();

    expect(calls(fetchMock, "POST", `${BASE}/issues`)).toHaveLength(2);
    const filed = calls(fetchMock, "PUT", `${BASE}/issues/i-created/stream`);
    expect(filed).toHaveLength(1);
    expect(bodyOf(filed[0])).toEqual({ stream_id: "st-sidebar" });
  });

  it("moves an Issue to another direction or back to Unfiled", async () => {
    const fetchMock = installFetch();
    await renderBoard();

    const move = host.querySelector<HTMLSelectElement>('[data-board-move="i-new"]')!;
    expect(move.value).toBe("");
    act(() => setValue(move, "st-perms"));
    await flush();
    const put = calls(fetchMock, "PUT", `${BASE}/issues/i-new/stream`);
    expect(put).toHaveLength(1);
    expect(bodyOf(put[0])).toEqual({ stream_id: "st-perms" });

    act(() => setValue(host.querySelector<HTMLSelectElement>('[data-board-move="i-run"]')!, ""));
    await flush();
    expect(bodyOf(calls(fetchMock, "PUT", `${BASE}/issues/i-run/stream`)[0])).toEqual({ stream_id: "" });
  });

  it("creates, archives and restores directions", async () => {
    const fetchMock = installFetch();
    await renderBoard();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-new-direction"]')!.click());
    await flush();
    act(() => setValue(document.querySelector<HTMLInputElement>('[data-board-direction-field="name"]')!, "Onboarding"));
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="board-direction-save"]')!.click());
    await flush();
    const created = calls(fetchMock, "POST", `${BASE}/streams`);
    expect(created).toHaveLength(1);
    expect(bodyOf(created[0])).toEqual({ name: "Onboarding" });

    const archiveBtn = host.querySelector<HTMLButtonElement>(
      `[data-board-group="st-sidebar"] button[aria-label="${t("projects.board_archive_direction_named", { name: "Sidebar experience" })}"]`,
    )!;
    act(() => archiveBtn.click());
    await flush();
    expect(document.body.textContent).toContain(t("projects.board_archive_confirm_body"));
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="board-archive-confirm"]')!.click());
    await flush();
    expect(calls(fetchMock, "POST", `${BASE}/streams/st-sidebar/archive`)).toHaveLength(1);

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-toggle-archived"]')!.click());
    await flush();
    const boardCalls = calls(fetchMock, "GET", `${BASE}/board`);
    expect(new URL(String(boardCalls.at(-1)![0]), "http://hub.example.com").searchParams.get("include_archived")).toBe("1");
    const old = host.querySelector('[data-board-group="st-old"]')!;
    expect(old.textContent).toContain(t("projects.board_archived_tag"));
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-restore-st-old"]')!.click());
    await flush();
    const patch = calls(fetchMock, "PATCH", `${BASE}/streams/st-old`);
    expect(patch).toHaveLength(1);
    expect(bodyOf(patch[0])).toEqual({ status: "active" });
  });

  it("loads more delivered Issues and switches the manager's automatic pickup", async () => {
    const fetchMock = installFetch({ doneHidden: 7 });
    await renderBoard();

    act(() => host.querySelector<HTMLButtonElement>('[data-board-filter="needs_user"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="board-show-more-done"]')).toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-board-filter="all"]')!.click());
    await flush();

    const more = host.querySelector<HTMLButtonElement>('[data-testid="board-show-more-done"]')!;
    expect(more.textContent).toBe(t("projects.board_show_more_done", { count: 7 }));
    act(() => more.click());
    await flush();
    const last = calls(fetchMock, "GET", `${BASE}/board`).at(-1)!;
    expect(new URL(String(last[0]), "http://hub.example.com").searchParams.get("done_limit")).toBe("70");

    const toggle = host.querySelector<HTMLButtonElement>('[data-board-intake] [role="switch"]')!;
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    act(() => toggle.click());
    await flush();
    const put = calls(fetchMock, "PUT", "/api/v1/projects/intake-settings");
    expect(put).toHaveLength(1);
    expect(bodyOf(put[0])).toEqual({ disabled: true });
    expect(toggle.getAttribute("aria-checked")).toBe("false");
  });

  it("hides editing controls on a project that is not active", async () => {
    installFetch();
    await renderBoard(false);
    expect(host.querySelector("[data-board-quick-add]")).toBeNull();
    expect(host.querySelector('[data-testid="board-new-direction"]')).toBeNull();
    expect(host.querySelector("[data-board-move]")).toBeNull();
    expect(host.querySelectorAll("[data-board-issue]")).toHaveLength(4);
  });
});

describe("normalizeBoard", () => {
  it("fills in missing groups, counts and Agent labels", () => {
    const board = normalizeBoard({ unfiled: { stream: null, issues: [{ ...issue("x", "intake"), agents: undefined as never }] } as never });
    expect(board.streams).toEqual([]);
    expect(board.counts.open).toBe(0);
    expect(board.unfiled.issues[0].agents).toEqual({ count: 0, labels: [] });
  });
});
