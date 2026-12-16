// @vitest-environment jsdom
// The project page's Issue board: project → Issue with the four unified states and the Needs-you filter, folded
// execution sessions, quick Issue entry for the manager's intake, and the intake switch. There are no directions.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ProjectIssueBoard } from "./ProjectIssueBoard";
import { normalizeBoard, type BoardIssue, type ProjectBoard } from "./project-board-api";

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

const ISSUES = [
  issue("i-run", "in_progress", {
    agents: { count: 2, labels: ["Fix sidebar fold", "Review sidebar"], dormant_count: 1 },
    stage: "Reviewing",
    pr_url: "https://example.com/pr/1",
  }),
  issue("i-ask", "needs_user", { summary: "Which layout should ship?" }),
  issue("i-new", "intake", { summary: undefined }),
  issue("i-done", "done"),
];

function makeBoard(opts: { doneHidden?: number } = {}): ProjectBoard {
  return {
    project: { id: PROJECT, name: "Persona Web" },
    counts: counts(ISSUES, opts.doneHidden ?? 0),
    issues: ISSUES,
    done_hidden: opts.doneHidden,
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
      return jsonResponse(makeBoard({ doneHidden: opts.doneHidden }));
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
  act(() => root.render(<ProjectIssueBoard projectId={PROJECT} canEdit={canEdit} />));
  await flush();
}

describe("Project Issue board", () => {
  it("lists the project's Issues directly with the four states, a progress line and Agent labels", async () => {
    installFetch();
    await renderBoard();

    expect(host.querySelector("[data-board-group]")).toBeNull();
    const shown = [...host.querySelectorAll<HTMLElement>("[data-board-issue]")].map((el) => el.dataset.boardIssue);
    expect(shown).toEqual(["i-run", "i-ask", "i-new", "i-done"]);
    expect(host.querySelector('[data-board-issue="i-new"]')?.getAttribute("data-lane")).toBe("intake");
    expect(host.querySelector('[data-board-issue="i-new"]')?.textContent).toContain(t("projects.board_lane_intake"));

    const running = host.querySelector('[data-board-issue="i-run"]')!;
    expect(running.textContent).toContain(t("projects.board_lane_in_progress"));
    expect(running.querySelector("[data-board-summary]")?.textContent).toBe("Progress on i-run");
    const agents = running.querySelector("[data-board-agents]")!;
    expect(agents.textContent).toContain(t("projects.board_agents", { count: 2 }));
    expect(agents.textContent).toContain("Fix sidebar fold, Review sidebar");
    expect(running.querySelector("a")?.getAttribute("href")).toBe("/todos?id=i-run");

    expect(host.querySelector('[data-board-issue="i-done"]')?.textContent).toContain(t("projects.board_lane_done"));
    expect(host.querySelector('[data-board-filter="all"]')?.textContent).toContain("4");
    expect(host.querySelector("[data-board-move]")).toBeNull();
    expect(host.querySelector('[data-testid="board-new-direction"]')).toBeNull();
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

  it("adds an unassigned Issue for the project's manager to pick up", async () => {
    const fetchMock = installFetch();
    await renderBoard();

    expect(host.querySelector("[data-board-quick-add-direction]")).toBeNull();
    const title = host.querySelector<HTMLInputElement>("[data-board-quick-add-title]")!;
    act(() => setValue(title, "Tidy the settings page"));
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-quick-add-submit"]')!.click());
    await flush();

    const posts = calls(fetchMock, "POST", `${BASE}/issues`);
    expect(posts).toHaveLength(1);
    expect(bodyOf(posts[0])).toEqual({ title: "Tidy the settings page", assignee_kind: "none" });
    expect(title.value).toBe("");
    expect(calls(fetchMock, "GET", `${BASE}/board`).length).toBeGreaterThan(1);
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
    expect(host.querySelectorAll("[data-board-issue]")).toHaveLength(4);
  });
});

describe("normalizeBoard", () => {
  it("fills in missing Issues, counts and Agent labels", () => {
    expect(normalizeBoard({}).issues).toEqual([]);
    const board = normalizeBoard({ issues: [{ ...issue("x", "intake"), agents: undefined as never }] });
    expect(board.counts.open).toBe(0);
    expect(board.done_hidden).toBe(0);
    expect(board.issues[0].agents).toEqual({ count: 0, labels: [] });
  });
});
