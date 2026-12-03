// @vitest-environment jsdom
// Pure helpers and manager API client tests for Projects (docs/assistant/projects.md).
import { afterEach, describe, expect, it, vi } from "vitest";
import { chooseManager, MANAGER_HEADER } from "./manager-choice";
import {
  archiveProject,
  assignProject,
  countProjectMembers,
  createProject,
  getProject,
  getProjectAssignment,
  isValidProjectId,
  listProjectMembers,
  listProjects,
  listUnsortedAssignments,
  parseSessionSubjectId,
  partitionProjects,
  slugifyProjectName,
  subjectRoute,
  tallyAssignments,
  updateProject,
  type ProjectAssignment,
  type ProjectRecord,
} from "./projects";

const jsonResponse = (body: unknown, status = 200) =>
  Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));

afterEach(() => {
  chooseManager(null);
  vi.unstubAllGlobals();
});

describe("project ID validation and slug derivation", () => {
  it("accepts valid slugs and rejects reserved or malformed IDs", () => {
    expect(isValidProjectId("persona")).toBe(true);
    expect(isValidProjectId("mobile-app_2")).toBe(true);
    expect(isValidProjectId("a")).toBe(true);
    expect(isValidProjectId("")).toBe(false);
    expect(isValidProjectId("-leading")).toBe(false);
    expect(isValidProjectId("trailing-")).toBe(false);
    expect(isValidProjectId("Upper")).toBe(false);
    expect(isValidProjectId("has space")).toBe(false);
    for (const reserved of ["general", "assignments", "unsorted"]) {
      expect(isValidProjectId(reserved)).toBe(false);
    }
  });

  it("derives valid slugs from ASCII and non-ASCII names and avoids collisions", () => {
    expect(slugifyProjectName("Mobile App 2026")).toBe("mobile-app-2026");
    expect(slugifyProjectName("Mobile App", new Set(["mobile-app"]))).toBe("mobile-app-2");
    const nonAscii = slugifyProjectName("前端重构");
    expect(isValidProjectId(nonAscii)).toBe(true);
    expect(nonAscii.startsWith("project-")).toBe(true);
    // Reserved display names never yield a reserved slug.
    const fromReserved = slugifyProjectName("Unsorted");
    expect(isValidProjectId(fromReserved)).toBe(true);
    expect(fromReserved).not.toBe("unsorted");
  });
});

describe("subject parsing, routing, and tallies", () => {
  it("parses canonical session subject tuples and resolves existing routes", () => {
    expect(parseSessionSubjectId('["macbook","sess-1"]')).toEqual({ mid: "macbook", sid: "sess-1" });
    expect(parseSessionSubjectId("not-json")).toBeNull();
    expect(parseSessionSubjectId('["only-one"]')).toBeNull();

    expect(subjectRoute("session", '["macbook","sess-1"]')).toEqual({ name: "session", mid: "macbook", sid: "sess-1" });
    expect(subjectRoute("todo", "todo-42")).toEqual({ name: "todos", id: "todo-42" });
    expect(subjectRoute("inbox_item", "inb-9")).toEqual({ name: "inbox", id: "inb-9" });
    expect(subjectRoute("todo", "todo-42", "work-assistant")).toEqual({ name: "todos", id: "todo-42", manager: "work-assistant" });
    expect(subjectRoute("inbox_item", "inb-9", "work-assistant")).toEqual({ name: "inbox", id: "inb-9", manager: "work-assistant" });
    expect(subjectRoute("inbox_item", "inb-9", "assistant")).toEqual({ name: "inbox", id: "inb-9" });
    expect(subjectRoute("session", "broken")).toBeNull();
  });

  it("tallies assignments by kind and partitions active vs archived projects", () => {
    const rows: ProjectAssignment[] = [
      { subject_kind: "session", subject_id: '["m","s1"]', project_id: "p1", state: "assigned", source: "user", locked: true, confidence: 1, updated_at: "2026-12-01T00:00:00Z" },
      { subject_kind: "session", subject_id: '["m","s2"]', project_id: "p1", state: "assigned", source: "rule", locked: false, confidence: 0.9, updated_at: "2026-12-01T00:00:00Z" },
      { subject_kind: "todo", subject_id: "t1", project_id: "p1", state: "assigned", source: "user", locked: true, confidence: 1, updated_at: "2026-12-01T00:00:00Z" },
      { subject_kind: "inbox_item", subject_id: "i1", project_id: "p1", state: "assigned", source: "todo_link", locked: false, confidence: 1, updated_at: "2026-12-01T00:00:00Z" },
    ];
    expect(tallyAssignments(rows)).toEqual({ session: 2, todo: 1, inbox_item: 1, total: 4 });
    expect(tallyAssignments(rows, true)).toEqual({ session: 2, todo: 1, inbox_item: 1, total: 4, hasMore: true });

    const mk = (id: string, status: string): ProjectRecord => ({
      id,
      name: id,
      status,
      signals: {},
      revision: 1,
      created_at: "2026-12-01T00:00:00Z",
      updated_at: "2026-12-01T00:00:00Z",
    });
    const parts = partitionProjects([mk("a", "active"), mk("b", "paused"), mk("c", "archived"), mk("d", "merged")]);
    expect(parts.active.map((p) => p.id)).toEqual(["a", "b"]);
    expect(parts.archived.map((p) => p.id)).toEqual(["c", "d"]);
  });
});

describe("projects manager API helpers", () => {
  it("calls each project endpoint with the expected method, path, and JSON body", async () => {
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects" && (!init?.method || init.method === "GET")) {
        return jsonResponse({ projects: [] });
      }
      if (url.pathname === "/api/v1/projects" && init?.method === "POST") {
        return jsonResponse({ id: "alpha", name: "Alpha", status: "active", signals: {}, revision: 1, created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-01T00:00:00Z" }, 201);
      }
      if (url.pathname === "/api/v1/projects/alpha/members") {
        return jsonResponse({ assignments: [], next_cursor: "c1" });
      }
      if (url.pathname === "/api/v1/projects/unsorted") {
        return jsonResponse({ assignments: [] });
      }
      if (url.pathname === "/api/v1/projects/assignments") {
        return jsonResponse({ subject_kind: "todo", subject_id: "t1", project_id: "", state: "held_out", source: "user", locked: true, confidence: 1, updated_at: "2026-12-01T00:00:00Z" });
      }
      return jsonResponse({ id: "alpha", name: "Alpha", status: "archived", signals: {}, revision: 2, created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-01T00:00:00Z" });
    });
    vi.stubGlobal("fetch", fetchMock);

    await listProjects();
    await createProject({ id: "alpha", name: "Alpha", description: "Desc", scope: "Scope" });
    await getProject("alpha");
    await updateProject("alpha", { id: "alpha", name: "Alpha", status: "active", signals: {}, revision: 1, created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-01T00:00:00Z" });
    await archiveProject("alpha", 1);
    const page = await listProjectMembers("alpha", { kind: "todo", cursor: "prev", limit: 25 });
    expect(page.next_cursor).toBe("c1");
    await listUnsortedAssignments({ kind: "session" });
    await getProjectAssignment("todo", "t1");
    await assignProject({ subject_kind: "todo", subject_id: "t1", project_id: "" });

    const calls = fetchMock.mock.calls.map(([u, i]) => [u, i?.method ?? "GET", i?.body ? JSON.parse(String(i.body)) : undefined]);
    expect(calls[0]?.[0]).toBe("/api/v1/projects");
    expect(calls[1]).toEqual([
      "/api/v1/projects",
      "POST",
      { id: "alpha", name: "Alpha", description: "Desc", scope: "Scope", status: "active", signals: {} },
    ]);
    expect(calls[2]?.[0]).toBe("/api/v1/projects/alpha");
    expect(calls[3]?.[1]).toBe("PUT");
    expect(calls[4]).toEqual(["/api/v1/projects/alpha/archive", "POST", { revision: 1 }]);
    expect(calls[5]?.[0]).toBe("/api/v1/projects/alpha/members?kind=todo&cursor=prev&limit=25");
    expect(calls[6]?.[0]).toBe("/api/v1/projects/unsorted?kind=session");
    expect(calls[7]?.[0]).toBe("/api/v1/projects/assignments?subject_kind=todo&subject_id=t1");
    expect(calls[8]).toEqual([
      "/api/v1/projects/assignments",
      "PUT",
      { subject_kind: "todo", subject_id: "t1", project_id: "" },
    ]);
  });

  it("scopes reads and writes to the selected non-default assistant and preserves explicit header overrides", async () => {
    chooseManager("work-assistant");
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      void init;
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/projects") return jsonResponse({ projects: [] });
      if (url.pathname === "/api/v1/projects/unsorted") return jsonResponse({ assignments: [] });
      if (url.pathname === "/api/v1/projects/assignments") {
        return jsonResponse({
          subject_kind: "todo",
          subject_id: "t1",
          project_id: "alpha",
          state: "assigned",
          source: "user",
          locked: true,
          confidence: 1,
          updated_at: "2026-12-03T00:00:00Z",
        });
      }
      return jsonResponse({
        id: "alpha",
        name: "Alpha",
        status: "archived",
        signals: {},
        revision: 2,
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-03T00:00:00Z",
      });
    });
    vi.stubGlobal("fetch", fetchMock);

    await listProjects();
    await listUnsortedAssignments({ kind: "session" });
    await assignProject({ subject_kind: "todo", subject_id: "t1", project_id: "alpha" });
    await archiveProject("alpha", 1);
    await listProjects({ headers: { [MANAGER_HEADER]: "explicit-assistant" } });

    const managerHeaders = fetchMock.mock.calls.map(([, init]) => new Headers(init?.headers).get(MANAGER_HEADER));
    expect(managerHeaders).toEqual([
      "work-assistant",
      "work-assistant",
      "work-assistant",
      "work-assistant",
      "explicit-assistant",
    ]);
  });

  it("counts project members per kind so large inbox counts do not mask sessions or to-dos", async () => {
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      void init;
      const url = new URL(input, "http://hub.example.com");
      const kind = url.searchParams.get("kind");
      if (kind === "inbox_item") {
        return jsonResponse({
          assignments: Array.from({ length: 100 }, (_, i) => ({
            subject_kind: "inbox_item",
            subject_id: `inb-${i}`,
            project_id: "alpha",
            state: "assigned",
            source: "rule",
            locked: false,
            confidence: 1,
            updated_at: "2026-12-03T00:00:00Z",
          })),
          next_cursor: "more-inbox",
        });
      }
      if (kind === "session") {
        return jsonResponse({
          assignments: [
            { subject_kind: "session", subject_id: '["m","s1"]', project_id: "alpha", state: "assigned", source: "rule", locked: false, confidence: 1, updated_at: "2026-12-03T00:00:00Z" },
            { subject_kind: "session", subject_id: '["m","s2"]', project_id: "alpha", state: "assigned", source: "rule", locked: false, confidence: 1, updated_at: "2026-12-03T00:00:00Z" },
          ],
        });
      }
      return jsonResponse({
        assignments: [
          { subject_kind: "todo", subject_id: "t1", project_id: "alpha", state: "assigned", source: "user", locked: true, confidence: 1, updated_at: "2026-12-03T00:00:00Z" },
        ],
      });
    });
    vi.stubGlobal("fetch", fetchMock);

    const counts = await countProjectMembers("alpha", 100);
    expect(counts).toEqual({
      session: 2,
      todo: 1,
      inbox_item: 100,
      total: 103,
      hasMore: true,
      sessionHasMore: false,
      todoHasMore: false,
      inboxHasMore: true,
    });
  });
});
