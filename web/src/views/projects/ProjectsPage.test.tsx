// @vitest-environment jsdom
// Component tests for the first-class Projects list, empty state, detail page, Unsorted view,
// and Move-to assignment API calls (PUT /api/v1/projects/assignments).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { chooseManager } from "../../lib/manager-choice";
import type { ProjectAssignment, ProjectRecord } from "../../lib/projects";
import { resolveSubjectDisplay } from "./MemberRow";
import { ProjectsPage } from "./ProjectsPage";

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

const SAMPLE_PROJECTS: ProjectRecord[] = [
  {
    id: "persona-web",
    name: "Persona Web",
    description: "Browser client and navigation polish",
    scope: "Belongs: web UI, sidebar, projects. Does not belong: mobile store release.",
    status: "active",
    master_direction_id: "dir-web",
    signals: {},
    revision: 3,
    created_at: "2026-11-20T09:00:00Z",
    updated_at: "2026-12-02T11:00:00Z",
  },
  {
    id: "infra-core",
    name: "Infra Core",
    description: "Hub and Postgres reliability",
    status: "active",
    signals: {},
    revision: 2,
    created_at: "2026-11-18T09:00:00Z",
    updated_at: "2026-12-01T11:00:00Z",
  },
  {
    id: "legacy-sync",
    name: "Legacy Sync",
    description: "Completed migration",
    status: "archived",
    signals: {},
    revision: 4,
    created_at: "2026-10-01T09:00:00Z",
    updated_at: "2026-11-10T11:00:00Z",
  },
];

const SAMPLE_MEMBERS: ProjectAssignment[] = [
  {
    subject_kind: "session",
    subject_id: '["macbook","sess-nav"]',
    project_id: "persona-web",
    state: "assigned",
    source: "rule",
    locked: false,
    confidence: 0.95,
    reason: "Matched repository nwverse/persona",
    updated_at: "2026-12-02T10:00:00Z",
  },
  {
    subject_kind: "todo",
    subject_id: "todo-101",
    project_id: "persona-web",
    state: "assigned",
    source: "user",
    locked: true,
    confidence: 1,
    updated_at: "2026-12-02T10:30:00Z",
  },
  {
    subject_kind: "inbox_item",
    subject_id: "inb-55",
    project_id: "persona-web",
    state: "assigned",
    source: "todo_link",
    locked: false,
    confidence: 1,
    updated_at: "2026-12-02T11:00:00Z",
  },
];

const SAMPLE_UNSORTED: ProjectAssignment[] = [
  {
    subject_kind: "todo",
    subject_id: "todo-unsorted",
    project_id: "persona-web",
    state: "suggested",
    source: "model",
    locked: false,
    confidence: 0.72,
    reason: "Mentions sidebar navigation",
    updated_at: "2026-12-02T12:00:00Z",
  },
];

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  localStorage.clear();
  history.replaceState(null, "", "/projects");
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

describe("Projects list page", () => {
  it("renders the empty state with a short explanation and New project button when there are no projects", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: [] });
        if (url.pathname === "/api/v1/projects/unsorted") return jsonResponse({ assignments: [] });
        return jsonResponse({});
      }),
    );

    act(() => root.render(<ProjectsPage onToggleSidebar={() => {}} />));
    await flush();

    expect(host.textContent).toContain(t("projects.empty_title"));
    expect(host.textContent).toContain(t("projects.empty_body"));
    const newButtons = [...host.querySelectorAll("button")].filter((b) => b.textContent?.includes(t("projects.new_button")));
    expect(newButtons.length).toBeGreaterThanOrEqual(2);
  });

  it("renders active projects with member counts, Unsorted entry, and Archived projects folded away", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
        if (url.pathname === "/api/v1/projects/unsorted") return jsonResponse({ assignments: SAMPLE_UNSORTED });
        if (url.pathname === "/api/v1/projects/persona-web/members") {
          const kind = url.searchParams.get("kind");
          return jsonResponse({ assignments: SAMPLE_MEMBERS.filter((m) => !kind || m.subject_kind === kind) });
        }
        if (url.pathname === "/api/v1/projects/infra-core/members") return jsonResponse({ assignments: [] });
        if (url.pathname === "/api/v1/projects/legacy-sync/members") return jsonResponse({ assignments: [] });
        return jsonResponse({});
      }),
    );

    act(() => root.render(<ProjectsPage onToggleSidebar={() => {}} />));
    await flush();

    const activeCard = host.querySelector('[data-project-card="persona-web"]');
    expect(activeCard).not.toBeNull();
    expect(activeCard?.textContent).toContain("Persona Web");
    expect(activeCard?.textContent).toContain("Browser client and navigation polish");
    expect(activeCard?.textContent).toContain(t("projects.count_sessions", { count: 1 }));
    expect(activeCard?.textContent).toContain(t("projects.count_todos", { count: 1 }));
    expect(activeCard?.textContent).toContain(t("projects.count_inbox", { count: 1 }));

    const unsorted = host.querySelector('[data-project-system="unsorted"]');
    expect(unsorted).not.toBeNull();
    expect(unsorted?.getAttribute("href")).toBe("/project/unsorted");
    expect(unsorted?.textContent).toContain("1");

    // Archived projects start folded away.
    const archiveToggle = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("projects.archived_title")));
    expect(archiveToggle?.getAttribute("aria-expanded")).toBe("false");
    act(() => archiveToggle?.click());
    await flush();
    expect(archiveToggle?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-project-archived="legacy-sync"]')?.textContent).toContain("Legacy Sync");
  });
});

describe("Project detail page and Move-to assignment API", () => {
  it("shows header metadata, Project Master link, member tabs, and files via Move to… menu", async () => {
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(SAMPLE_PROJECTS[0]);
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname === "/api/v1/projects/persona-web/members") {
        const kind = url.searchParams.get("kind");
        return jsonResponse({ assignments: SAMPLE_MEMBERS.filter((m) => !kind || m.subject_kind === kind) });
      }
      if (url.pathname === "/api/v1/projects/assignments" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { subject_kind: string; subject_id: string; project_id: string };
        return jsonResponse({
          subject_kind: body.subject_kind,
          subject_id: body.subject_id,
          project_id: body.project_id,
          state: body.project_id ? "assigned" : "held_out",
          source: "user",
          locked: true,
          confidence: 1,
          updated_at: "2026-12-03T00:00:00Z",
        });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
    await flush();

    // Header: name, status, scope, Project Master link.
    expect(host.textContent).toContain("Persona Web");
    expect(host.textContent).toContain("Belongs: web UI, sidebar, projects.");
    const masterLink = host.querySelector<HTMLAnchorElement>("[data-project-master-link]");
    expect(masterLink?.getAttribute("href")).toBe("/persona/dir-web");

    // Sessions tab active by default, linking to existing session view.
    const sessionRow = host.querySelector('[data-member-row=\'session:["macbook","sess-nav"]\']');
    expect(sessionRow).not.toBeNull();
    expect(sessionRow?.querySelector<HTMLAnchorElement>("a")?.getAttribute("href")).toBe("/s/macbook/sess-nav");

    // Open Move to… menu and move session to Infra Core.
    const moveBtn = sessionRow!.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!;
    act(() => moveBtn.click());
    await flush();
    const moveTarget = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) =>
      el.textContent?.includes("Infra Core"),
    );
    expect(moveTarget).toBeDefined();
    // Archived project is not offered as an active filing target.
    expect([...document.querySelectorAll('[role="menuitem"]')].some((el) => el.textContent?.includes("Legacy Sync"))).toBe(false);

    act(() => moveTarget!.click());
    await flush();

    const assignCall = fetchMock.mock.calls.find(
      ([u, init]) => String(u) === "/api/v1/projects/assignments" && init?.method === "PUT",
    );
    expect(assignCall).toBeDefined();
    expect(JSON.parse(String(assignCall![1]!.body))).toEqual({
      subject_kind: "session",
      subject_id: '["macbook","sess-nav"]',
      project_id: "infra-core",
    });
    // Row leaves the current project's Sessions tab after moving.
    expect(host.querySelector('[data-member-row=\'session:["macbook","sess-nav"]\']')).toBeNull();

    // Switch to To-dos tab and mark the to-do as "No project" (project_id: "", held_out, locked).
    const todosTab = host.querySelector<HTMLButtonElement>("#project-tab-todo")!;
    act(() => todosTab.click());
    await flush();
    const todoRow = host.querySelector('[data-member-row="todo:todo-101"]');
    expect(todoRow).not.toBeNull();
    expect(todoRow?.querySelector<HTMLAnchorElement>("a")?.getAttribute("href")).toBe("/todos?id=todo-101");

    const todoMoveBtn = todoRow!.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!;
    act(() => todoMoveBtn.click());
    await flush();
    const noProjectItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) =>
      el.textContent?.includes(t("projects.move_no_project")),
    );
    expect(noProjectItem).toBeDefined();
    act(() => noProjectItem!.click());
    await flush();

    const holdOutCall = fetchMock.mock.calls.filter(
      ([u, init]) => String(u) === "/api/v1/projects/assignments" && init?.method === "PUT",
    )[1];
    expect(JSON.parse(String(holdOutCall![1]!.body))).toEqual({
      subject_kind: "todo",
      subject_id: "todo-101",
      project_id: "",
    });
  });

  it("supports keyboard navigation and roving tabIndex on member tabs", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(SAMPLE_PROJECTS[0]);
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
        if (url.pathname === "/api/v1/projects/persona-web/members") {
          const kind = url.searchParams.get("kind");
          return jsonResponse({ assignments: SAMPLE_MEMBERS.filter((m) => !kind || m.subject_kind === kind) });
        }
        return jsonResponse({});
      }),
    );

    act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
    await flush();

    const sessionTab = host.querySelector<HTMLButtonElement>("#project-tab-session")!;
    const todoTab = host.querySelector<HTMLButtonElement>("#project-tab-todo")!;
    const inboxTab = host.querySelector<HTMLButtonElement>("#project-tab-inbox_item")!;

    expect(sessionTab.tabIndex).toBe(0);
    expect(todoTab.tabIndex).toBe(-1);
    expect(inboxTab.tabIndex).toBe(-1);

    act(() => {
      sessionTab.focus();
      sessionTab.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
    });
    await flush();
    expect(todoTab.getAttribute("aria-selected")).toBe("true");
    expect(todoTab.tabIndex).toBe(0);
    expect(sessionTab.tabIndex).toBe(-1);

    act(() => {
      todoTab.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
    });
    await flush();
    expect(inboxTab.getAttribute("aria-selected")).toBe("true");
    expect(inboxTab.tabIndex).toBe(0);

    act(() => {
      inboxTab.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true }));
    });
    await flush();
    expect(sessionTab.getAttribute("aria-selected")).toBe("true");
  });

  it("preserves status=merged and merged_into when editing a merged project", async () => {
    const mergedProject: ProjectRecord = {
      id: "old-web",
      name: "Old Web",
      description: "Legacy web project",
      scope: "Old web UI",
      status: "merged",
      merged_into: "persona-web",
      signals: {},
      revision: 5,
      created_at: "2026-10-01T09:00:00Z",
      updated_at: "2026-11-15T09:00:00Z",
    };

    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects/old-web" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as ProjectRecord;
        return jsonResponse({ ...body, revision: body.revision + 1 });
      }
      if (url.pathname === "/api/v1/projects/old-web") return jsonResponse(mergedProject);
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: [...SAMPLE_PROJECTS, mergedProject] });
      if (url.pathname === "/api/v1/projects/old-web/members") return jsonResponse({ assignments: [] });
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<ProjectsPage id="old-web" onToggleSidebar={() => {}} />));
    await flush();

    const editBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("projects.edit_button")));
    expect(editBtn).toBeDefined();
    act(() => editBtn!.click());
    await flush();

    const saveBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("projects.save_action")),
    );
    expect(saveBtn).toBeDefined();
    act(() => saveBtn!.click());
    await flush();

    const putCall = fetchMock.mock.calls.find(
      ([u, init]) => String(u) === "/api/v1/projects/old-web" && init?.method === "PUT",
    );
    expect(putCall).toBeDefined();
    const sent = JSON.parse(String(putCall![1]!.body)) as ProjectRecord;
    expect(sent.status).toBe("merged");
    expect(sent.merged_into).toBe("persona-web");
  });

  it("loads Unsorted items per kind with independent pagination and accurate per-tab empty copy", async () => {
    const fetchMock = vi.fn((input: string) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname === "/api/v1/projects/unsorted") {
        const kind = url.searchParams.get("kind");
        const cursor = url.searchParams.get("cursor");
        if (kind === "todo" && !cursor) {
          return jsonResponse({ assignments: SAMPLE_UNSORTED, next_cursor: "todo-page-2" });
        }
        if (kind === "todo" && cursor === "todo-page-2") {
          return jsonResponse({
            assignments: [
              {
                subject_kind: "todo",
                subject_id: "todo-unsorted-2",
                project_id: "",
                state: "unassigned",
                source: "model",
                locked: false,
                confidence: 0.3,
                updated_at: "2026-12-01T12:00:00Z",
              },
            ],
          });
        }
        return jsonResponse({ assignments: [] });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<ProjectsPage id="unsorted" onToggleSidebar={() => {}} />));
    await flush();

    // Sessions tab is empty and shows session-specific empty copy, not "All caught up".
    const sessionsTab = host.querySelector<HTMLButtonElement>("#unsorted-tab-session")!;
    act(() => sessionsTab.click());
    await flush();
    expect(host.textContent).toContain(t("projects.unsorted_empty_session_title"));

    // To-dos tab has page 1 + Load more button for page 2.
    const todosTab = host.querySelector<HTMLButtonElement>("#unsorted-tab-todo")!;
    expect(todosTab.textContent).toContain("1+");
    act(() => todosTab.click());
    await flush();
    expect(host.querySelector('[data-member-row="todo:todo-unsorted"]')).not.toBeNull();
    const loadMoreBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("projects.load_more")));
    expect(loadMoreBtn).toBeDefined();

    act(() => loadMoreBtn!.click());
    await flush();
    expect(host.querySelector('[data-member-row="todo:todo-unsorted-2"]')).not.toBeNull();
  });

  it("expands related sessions, groups older roots, and confirms a sorting preview", async () => {
    const session = (id: string, title: string): ProjectAssignment => ({
      subject_kind: "session",
      subject_id: JSON.stringify(["computer", id]),
      project_id: "",
      state: "unassigned",
      source: "",
      locked: false,
      confidence: 0,
      updated_at: "2026-12-01T12:00:00Z",
      title,
    });
    const current = { ...session("parent", "Current work"), children: [session("child", "Related work")] };
    const older = { ...session("older", "Finished work"), older: true };
    const moves = [{ subject_kind: "session", subject_id: current.subject_id, title: current.title, from: "", to: "persona-web" }];
    const requests: boolean[] = [];
    vi.stubGlobal("fetch", vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname === "/api/v1/projects/unsorted") {
        const sessions = url.searchParams.get("kind") === "session";
        return jsonResponse({ assignments: sessions ? (requests.includes(false) ? [older] : [current, older]) : [] });
      }
      if (url.pathname === "/api/v1/projects/sort-all") {
        requests.push(JSON.parse(String(init?.body)).dry_run);
        return jsonResponse({ scanned: 2, moved: 1, moves });
      }
      return jsonResponse({});
    }));
    act(() => root.render(<ProjectsPage id="unsorted" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.textContent).not.toContain("Related work");
    const expand = host.querySelector<HTMLButtonElement>('button[aria-expanded="false"][aria-label]')!;
    act(() => expand.click());
    expect(expand.getAttribute("aria-expanded")).toBe("true");
    expect(host.textContent).toContain("Related work");
    expect(host.querySelector("details")?.open).toBe(false);
    expect(host.querySelector("summary")?.textContent).toContain(t("projects.unsorted_older"));

    const sort = [...host.querySelectorAll("button")].find((button) => button.textContent === t("projects.sort_all"))!;
    act(() => sort.click());
    await flush();
    expect(requests).toEqual([true]);
    expect(document.body.textContent).toContain(t("projects.sort_all_counts", { scanned: 2, moved: 1 }));
    const applyMoves = [...document.body.querySelectorAll("button")].find((button) => button.textContent === t("projects.sort_all_confirm"))!;
    act(() => applyMoves.click());
    await flush();
    expect(requests).toEqual([true, false]);
    expect(host.textContent).not.toContain("Current work");
  });

  it.each(["confirm", "dismiss"] as const)("can %s a model suggestion in Unsorted", async (action) => {
    const suggested = { ...SAMPLE_UNSORTED[0], suggestion_actions: true };
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname === "/api/v1/projects/unsorted") {
        return jsonResponse({ assignments: url.searchParams.get("kind") === "todo" ? [suggested] : [] });
      }
      if (url.pathname === `/api/v1/projects/suggestions/todo/todo-unsorted/${action}` && init?.method === "POST") {
        return jsonResponse({
          ...suggested,
          suggestion_actions: undefined,
          state: action === "confirm" ? "assigned" : "unassigned",
          project_id: action === "confirm" ? suggested.project_id : "",
          locked: action === "confirm",
        });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);
    act(() => root.render(<ProjectsPage id="unsorted" onToggleSidebar={() => {}} />));
    await flush();
    if (action === "dismiss") {
      const menu = host.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!;
      act(() => menu.click());
      await flush();
    }
    const label = t(action === "confirm" ? "projects.accept_suggestion" : "projects.dismiss_suggestion");
    const button = [...document.querySelectorAll<HTMLElement>('button, [role="menuitem"]')]
      .find((element) => element.textContent?.trim() === label);
    expect(button).toBeDefined();
    act(() => button!.click());
    await flush();
    const sent = fetchMock.mock.calls.find(([url]) => String(url).endsWith(`/todo-unsorted/${action}`));
    expect(JSON.parse(String(sent?.[1]?.body))).toEqual({
      project_id: suggested.project_id,
      updated_at: suggested.updated_at,
    });
    const row = host.querySelector('[data-member-row="todo:todo-unsorted"]');
    if (action === "confirm") expect(row).toBeNull();
    else expect(row?.textContent).toContain(t("projects.state_unassigned"));
  });

  it("keeps Load more visible after filing the last loaded row while next_cursor remains", async () => {
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(SAMPLE_PROJECTS[0]);
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname === "/api/v1/projects/persona-web/members") {
        const kind = url.searchParams.get("kind");
        const cursor = url.searchParams.get("cursor");
        if (kind === "todo" && !cursor) {
          return jsonResponse({ assignments: [SAMPLE_MEMBERS[1]], next_cursor: "todo-next" });
        }
        if (kind === "todo" && cursor === "todo-next") {
          return jsonResponse({
            assignments: [
              {
                subject_kind: "todo",
                subject_id: "todo-page-2",
                project_id: "persona-web",
                state: "assigned",
                source: "user",
                locked: true,
                confidence: 1,
                updated_at: "2026-12-01T10:00:00Z",
              },
            ],
          });
        }
        return jsonResponse({ assignments: [] });
      }
      if (url.pathname === "/api/v1/projects/assignments" && init?.method === "PUT") {
        return jsonResponse({
          subject_kind: "todo",
          subject_id: "todo-101",
          project_id: "",
          state: "held_out",
          source: "user",
          locked: true,
          confidence: 1,
          updated_at: "2026-12-03T00:00:00Z",
        });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
    await flush();

    // Switch to To-dos tab and file the only loaded row out of the project.
    act(() => host.querySelector<HTMLButtonElement>("#project-tab-todo")!.click());
    await flush();
    const row = host.querySelector('[data-member-row="todo:todo-101"]')!;
    act(() => row.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!.click());
    await flush();
    const noProjectItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((el) =>
      el.textContent?.includes(t("projects.move_no_project")),
    )!;
    act(() => noProjectItem.click());
    await flush();

    // Even with 0 loaded rows left, Load more stays visible because next_cursor is present.
    expect(host.querySelector('[data-member-row="todo:todo-101"]')).toBeNull();
    const loadMoreBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("projects.load_more")));
    expect(loadMoreBtn).toBeDefined();

    act(() => loadMoreBtn!.click());
    await flush();
    expect(host.querySelector('[data-member-row="todo:todo-page-2"]')).not.toBeNull();
  });

  it("preserves non-default manager identity in member title lookup and links when two assistants share an Inbox ID", async () => {
    chooseManager("work-assistant");

    // Two assistants share the exact same Inbox ID ("inb-shared") and To-do ID ("todo-shared").
    const inboxDisplay = resolveSubjectDisplay(
      { subject_kind: "inbox_item", subject_id: "inb-shared" },
      {
        sessionsByMachine: {},
        sessionSummaries: [],
        machines: [],
        todos: [],
        inboxItems: [
          { id: "inb-shared", manager: "assistant", title: "Personal default inbox item" } as never,
          { id: "inb-shared", manager: "work-assistant", title: "Work assistant inbox item" } as never,
        ],
        manager: "work-assistant",
      },
    );
    expect(inboxDisplay.title).toBe("Work assistant inbox item");

    const todoDisplay = resolveSubjectDisplay(
      { subject_kind: "todo", subject_id: "todo-shared" },
      {
        sessionsByMachine: {},
        sessionSummaries: [],
        machines: [],
        todos: [
          { id: "todo-shared", manager: "assistant", title: "Personal default todo" } as never,
          { id: "todo-shared", manager: "work-assistant", title: "Work assistant todo" } as never,
        ],
        inboxItems: [],
        manager: "work-assistant",
      },
    );
    expect(todoDisplay.title).toBe("Work assistant todo");

    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(SAMPLE_PROJECTS[0]);
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
        if (url.pathname === "/api/v1/projects/persona-web/members") {
          const kind = url.searchParams.get("kind");
          if (kind === "inbox_item") {
            return jsonResponse({
              assignments: [
                {
                  subject_kind: "inbox_item",
                  subject_id: "inb-shared",
                  project_id: "persona-web",
                  state: "assigned",
                  source: "user",
                  locked: true,
                  confidence: 1,
                  updated_at: "2026-12-03T00:00:00Z",
                },
              ],
            });
          }
          if (kind === "todo") {
            return jsonResponse({
              assignments: [
                {
                  subject_kind: "todo",
                  subject_id: "todo-shared",
                  project_id: "persona-web",
                  state: "assigned",
                  source: "user",
                  locked: true,
                  confidence: 1,
                  updated_at: "2026-12-03T00:00:00Z",
                },
              ],
            });
          }
          return jsonResponse({ assignments: [] });
        }
        return jsonResponse({});
      }),
    );

    act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
    await flush();

    // Project Master link preserves the non-default manager.
    expect(host.querySelector<HTMLAnchorElement>("[data-project-master-link]")?.getAttribute("href")).toBe(
      "/persona/dir-web?manager=work-assistant",
    );

    // To-do member link preserves ?manager=work-assistant.
    act(() => host.querySelector<HTMLButtonElement>("#project-tab-todo")!.click());
    await flush();
    expect(
      host.querySelector<HTMLAnchorElement>('[data-member-row="todo:todo-shared"] a')?.getAttribute("href"),
    ).toBe("/todos?id=todo-shared&manager=work-assistant");

    // Inbox member link preserves ?manager=work-assistant.
    act(() => host.querySelector<HTMLButtonElement>("#project-tab-inbox_item")!.click());
    await flush();
    expect(
      host.querySelector<HTMLAnchorElement>('[data-member-row="inbox_item:inb-shared"] a')?.getAttribute("href"),
    ).toBe("/inbox/inb-shared?manager=work-assistant");
  });

  it("shows targeting Rules section on project page, prefills Add rule dialog, and shows scope hint link in Edit dialog", async () => {
    const projectRules = [
      {
        id: "rule-web",
        priority: 1,
        enabled: true,
        project_id: "persona-web",
        subject_kinds: ["session"],
        conditions: { folders: [{ machine_id: "macbook", pattern: "~/code/persona" }] },
        created_at: "2026-12-01T10:00:00Z",
        updated_at: "2026-12-01T10:00:00Z",
      },
      {
        id: "rule-infra",
        priority: 2,
        enabled: true,
        project_id: "infra-core",
        subject_kinds: ["session"],
        conditions: { repos: ["github.com/org/infra"] },
        created_at: "2026-12-01T10:05:00Z",
        updated_at: "2026-12-01T10:05:00Z",
      },
    ];
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(SAMPLE_PROJECTS[0]);
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
        if (url.pathname === "/api/v1/projects/persona-web/members") return jsonResponse({ assignments: [] });
        if (url.pathname === "/api/v1/project-rules") return jsonResponse({ revision: 2, rules: projectRules });
        if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: [] });
        return jsonResponse({});
      }),
    );

    act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
    await flush();

    // Only rules targeting persona-web appear in the Rules section.
    const rulesSection = host.querySelector("[data-project-rules-section]");
    expect(rulesSection?.querySelector('[data-project-rule-row="rule-web"]')).not.toBeNull();
    expect(rulesSection?.querySelector('[data-project-rule-row="rule-infra"]')).toBeNull();
    expect(
      rulesSection?.querySelector<HTMLAnchorElement>("[data-project-rules-manage-link]")?.getAttribute("href"),
    ).toBe("/projects/rules");

    // Clicking "Add rule for this project" opens RuleFormDialog with target prefilled to persona-web.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="project-add-rule"]')!.click());
    await flush();
    expect(document.querySelector<HTMLSelectElement>('[data-rule-field="project_id"]')?.value).toBe("persona-web");

    // Close RuleFormDialog, open Edit project dialog, and verify scope hint links to /projects/rules.
    const cancelBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("common.cancel")),
    )!;
    act(() => cancelBtn.click());
    await flush();

    const editBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("projects.edit_button")),
    )!;
    act(() => editBtn.click());
    await flush();

    const scopeLink = document.querySelector<HTMLAnchorElement>("[data-scope-rules-link]");
    expect(scopeLink?.getAttribute("href")).toBe("/projects/rules");
  });

  it("displays and edits default_pool and escalation_targets on the project page", async () => {
    const withRoutingFields: ProjectRecord = {
      ...SAMPLE_PROJECTS[0],
      default_pool: "neon",
      escalation_targets: ["main-conv"],
    };
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects/persona-web" && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as ProjectRecord;
        return jsonResponse({ ...body, revision: body.revision + 1 });
      }
      if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(withRoutingFields);
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: [withRoutingFields] });
      if (url.pathname === "/api/v1/projects/persona-web/members") return jsonResponse({ assignments: [] });
      if (url.pathname === "/api/v1/project-rules") return jsonResponse({ revision: 1, rules: [] });
      if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: [] });
      if (url.pathname === "/api/v1/assistant/routing") {
        return jsonResponse({
          node_pools: [
            { id: "neon", name: "Neon" },
            { id: "gpu", name: "GPU Pool" },
          ],
          assistants: [
            { id: "main-conv", name: "Main", is_main: true },
            { id: "asst-ops", name: "Ops Assistant" },
          ],
        });
      }
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);

    act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
    await flush();

    // Header shows pool and escalation metadata.
    const meta = host.querySelector("[data-project-routing-meta]");
    expect(meta?.textContent).toContain("neon");
    expect(meta?.textContent).toContain("main-conv");

    // Edit dialog loads node pools + assistants and saves updated pool & escalation targets.
    const editBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("projects.edit_button")),
    )!;
    act(() => editBtn.click());
    await flush();

    const poolSelect = document.querySelector<HTMLSelectElement>('[data-project-field="default_pool"]')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")?.set;
    act(() => {
      setter?.call(poolSelect, "gpu");
      poolSelect.dispatchEvent(new Event("change", { bubbles: true }));
      document.querySelector<HTMLButtonElement>('[data-project-escalation="asst-ops"]')!.click();
    });
    await flush();

    const saveBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("projects.save_action")),
    )!;
    act(() => saveBtn.click());
    await flush();

    const putCall = fetchMock.mock.calls.find(
      ([u, init]) => String(u) === "/api/v1/projects/persona-web" && init?.method === "PUT",
    );
    expect(putCall).toBeDefined();
    const sent = JSON.parse(String(putCall![1]!.body)) as ProjectRecord;
    expect(sent.default_pool).toBe("gpu");
    expect(sent.escalation_targets).toEqual(["main-conv", "asst-ops"]);
  });

  it("renders bound manager header states, calls POST /manager/open, and shows Machines link for needs_device", async () => {
    const states: Array<{ state: "running" | "hibernated" | "not_started"; label: string }> = [
      { state: "running", label: t("projects.manager_state_running") },
      { state: "hibernated", label: t("projects.manager_state_hibernated") },
      { state: "not_started", label: t("projects.manager_state_not_started") },
    ];

    for (const entry of states) {
      const projWithManager: ProjectRecord = {
        ...SAMPLE_PROJECTS[0],
        manager: {
          direction_id: "dir-web",
          name: "Web Lead",
          machine_id: "mac-1",
          session_id: "sess-lead",
          state: entry.state,
        },
      };
      const fetchMock = vi.fn((input: string, init?: RequestInit) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(projWithManager);
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: [projWithManager] });
        if (url.pathname === "/api/v1/projects/persona-web/members") return jsonResponse({ assignments: [] });
        if (url.pathname === "/api/v1/project-rules") return jsonResponse({ revision: 1, rules: [] });
        if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: [] });
        if (url.pathname === "/api/v1/projects/persona-web/manager/open" && init?.method === "POST") {
          return jsonResponse({ machine_id: "mac-1", session_id: "sess-opened", state: "running" });
        }
        return jsonResponse({});
      });
      vi.stubGlobal("fetch", fetchMock);
      history.replaceState(null, "", "/project/persona-web");

      act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
      await flush();

      const header = host.querySelector("[data-project-manager]");
      expect(header?.getAttribute("data-manager-state")).toBe(entry.state);
      expect(header?.textContent).toContain("Web Lead");
      expect(header?.textContent).toContain(entry.label);

      act(() => host.querySelector<HTMLButtonElement>('[data-testid="project-manager-open"]')!.click());
      await flush();

      expect(
        fetchMock.mock.calls.some(
          ([u, init]) => String(u) === "/api/v1/projects/persona-web/manager/open" && init?.method === "POST",
        ),
      ).toBe(true);
      expect(location.pathname).toBe("/persona/sess-opened");

      act(() => root.unmount());
      root = createRoot(host);
    }

    // needs_device state: shows choose-a-device message and link to /machines instead of Open button.
    const needsDeviceProject: ProjectRecord = {
      ...SAMPLE_PROJECTS[0],
      manager: {
        name: "Web Lead",
        state: "needs_device",
      },
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string) => {
        const url = new URL(input, "http://hub.example.com");
        if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(needsDeviceProject);
        if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: [needsDeviceProject] });
        if (url.pathname === "/api/v1/projects/persona-web/members") return jsonResponse({ assignments: [] });
        if (url.pathname === "/api/v1/project-rules") return jsonResponse({ revision: 1, rules: [] });
        if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: [] });
        return jsonResponse({});
      }),
    );

    act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
    await flush();

    const header = host.querySelector("[data-project-manager]");
    expect(header?.getAttribute("data-manager-state")).toBe("needs_device");
    expect(header?.textContent).toContain(t("projects.manager_needs_device_hint"));
    expect(host.querySelector('[data-testid="project-manager-open"]')).toBeNull();
    expect(
      host.querySelector<HTMLAnchorElement>("[data-project-manager-machines-link]")?.getAttribute("href"),
    ).toBe("/machines");
  });
});

describe("Leader settings", () => {
  it.each(["persona-web", "unsorted"])("uses the same settings editor for %s", async (id) => {
    const manager = { direction_id: "direction", session_id: "manager-session", machine_id: "computer", name: "Lead", state: "running" };
    const settings = { cwd: "~/source", launcher: "claude", model: "example-model", effort: "high", pool_id: "pool" };
    const path = `/api/v1/projects/${id}`;
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === path) {
        const manager_settings = init?.method === "PUT"
          ? JSON.parse(String(init.body)).manager_settings
          : settings;
        const leader = { manager, manager_settings };
        return jsonResponse(id === "unsorted" ? { assignments: [], ...leader } : { ...SAMPLE_PROJECTS[0], ...leader });
      }
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      return jsonResponse({ assignments: [] });
    });
    vi.stubGlobal("fetch", fetchMock);
    act(() => root.render(<ProjectsPage id={id} onToggleSidebar={() => {}} />));
    await flush();
    const section = host.querySelector("[data-project-manager]");
    expect(section?.textContent).toContain("~/source");
    expect(section?.textContent).toContain("example-model");
    expect(section?.querySelector("a")?.getAttribute("href")).toBe("/persona/manager-session?machine=computer");
    const edit = [...section!.querySelectorAll("button")].find((button) => button.textContent === t("projects.manager_edit"));
    act(() => edit?.click());
    await flush();
    const dialog = document.querySelector('[role="dialog"]');
    expect(dialog?.querySelector<HTMLInputElement>("input")?.value).toBe("~/source");
    // Pool, computer and directory only: launch fields saved before pools are shown, not edited.
    expect(dialog?.querySelectorAll("input")).toHaveLength(1);
    expect(dialog?.querySelector("[data-leader-legacy]")?.textContent).toContain("example-model");
    const save = [...dialog!.querySelectorAll("button")].find((button) => button.textContent === t("projects.save_action"));
    act(() => save?.click());
    await flush();
    expect(fetchMock.mock.calls).toContainEqual([
      path,
      expect.objectContaining({ method: "PUT", body: expect.any(String) }),
    ]);
    const [, init] = fetchMock.mock.calls.find(([url, init]) => url === path && init?.method === "PUT")!;
    expect(JSON.parse(String(init?.body)).manager_settings).toEqual({ cwd: "~/source", pool_id: "pool" });
  });
});


describe("project to-do dispatch", () => {
  it("shows linked sessions and asks the project manager to dispatch the selected to-do", async () => {
    const fetchMock = vi.fn((input: string, _init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects/persona-web") return jsonResponse(SAMPLE_PROJECTS[0]);
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: SAMPLE_PROJECTS });
      if (url.pathname.endsWith("/members")) return jsonResponse({ assignments: url.searchParams.get("kind") === "todo" ? [{
        ...SAMPLE_MEMBERS[1], title: "Ship navigation", sessions: [{ machine_id: "box", session_id: "worker", title: "Navigation worker", state: "active", live_state: "working" }],
      }] : [] });
      return jsonResponse({});
    });
    vi.stubGlobal("fetch", fetchMock);
    act(() => root.render(<ProjectsPage id="persona-web" onToggleSidebar={() => {}} />));
    await flush();
    act(() => host.querySelector<HTMLButtonElement>("#project-tab-todo")!.click());
    await flush();
    const row = host.querySelector('[data-member-row="todo:todo-101"]')!;
    expect(row.textContent).toContain("Navigation worker");
    expect(row.textContent).not.toContain("session-tree.state_");
    expect(row.querySelector('a[href="/s/box/worker"]')).not.toBeNull();
    const dispatch = [...row.querySelectorAll("button")].find(b => b.textContent === t("projects.dispatch_todo"))!;
    act(() => dispatch.click());
    await flush();
    const call = fetchMock.mock.calls.find(([url, init]) => String(url).endsWith("/projects/persona-web/messages") && init?.method === "POST");
    expect(call).toBeDefined();
    expect(JSON.parse(String(call![1]!.body)).text).toContain('todo_id="todo-101"');
  });
});
