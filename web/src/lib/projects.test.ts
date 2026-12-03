// @vitest-environment jsdom
// Pure helpers and manager API client tests for Projects (docs/assistant/projects.md).
import { afterEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { ApiError } from "./api";
import { chooseManager, MANAGER_HEADER } from "./manager-choice";
import {
  archiveProject,
  assignProject,
  countProjectMembers,
  createProject,
  createProjectRule,
  deleteProjectRule,
  extractOpenedManager,
  formatRuleSummary,
  getProject,
  getProjectAssignment,
  isStaleRevisionError,
  isValidProjectId,
  listProjectMembers,
  listProjectRuleConflicts,
  listProjectRules,
  listProjects,
  listUnsortedAssignments,
  moveRuleInList,
  openProjectManager,
  parseSessionSubjectId,
  partitionProjects,
  projectManagerRoute,
  reorderProjectRules,
  rulesForProject,
  ruleValidationMessage,
  slugifyProjectName,
  subjectRoute,
  tallyAssignments,
  testProjectRules,
  updateProject,
  updateProjectRule,
  type ProjectAssignment,
  type ProjectRecord,
  type ProjectRule,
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

describe("project rules and bound manager helpers", () => {
  it("formats readable rule summaries, reorders lists, and filters rules for a project with global positions", () => {
    expect(
      formatRuleSummary(
        {
          folders: [{ machine_id: "mbp", pattern: "~/code/persona" }],
          repos: ["github.com/nwverse/persona"],
        },
        (id) => (id === "mbp" ? "MacBook Pro" : id),
      ),
    ).toBe(
      [
        t("projects.rule_summary_folder_machine", { machine: "MacBook Pro", pattern: "~/code/persona" }),
        t("projects.rule_summary_repo", { repos: "github.com/nwverse/persona" }),
      ].join(t("projects.rule_summary_sep")),
    );

    expect(
      formatRuleSummary({
        folders: [{ machine_id: "*", pattern: "~/work/*" }],
        keywords: ["deploy", "release"],
        channels: ["github:org/repo"],
        channel_refs: [{ kind: "mail", id: "ops@example.com" }],
      }),
    ).toBe(
      [
        t("projects.rule_summary_folder_any", { pattern: "~/work/*" }),
        t("projects.rule_summary_keywords", { keywords: ["deploy", "release"].join(t("projects.rule_summary_or")) }),
        t("projects.rule_summary_channel", {
          channels: ["github:org/repo", "mail:ops@example.com"].join(t("projects.rule_summary_or")),
        }),
      ].join(t("projects.rule_summary_sep")),
    );

    const mkRule = (id: string, project_id: string, priority: number): ProjectRule => ({
      id,
      project_id,
      priority,
      enabled: true,
      subject_kinds: ["session"],
      conditions: { keywords: [id] },
      created_at: "2026-12-01T00:00:00Z",
      updated_at: "2026-12-01T00:00:00Z",
    });
    const list = [mkRule("r1", "p1", 1), mkRule("r2", "p2", 2), mkRule("r3", "p1", 3)];
    expect(moveRuleInList(list, 2, 0).map((r) => r.id)).toEqual(["r3", "r1", "r2"]);
    expect(moveRuleInList(list, -1, 0).map((r) => r.id)).toEqual(["r1", "r2", "r3"]);
    expect(rulesForProject(list, { id: "p1" }).map((x) => [x.rule.id, x.position])).toEqual([
      ["r1", 1],
      ["r3", 3],
    ]);
  });

  it("maps manager open responses to routes and maps server rule validation / conflict errors", () => {
    const flat = extractOpenedManager({ machine_id: "mac-1", session_id: "sess-1", state: "running" });
    expect(projectManagerRoute(flat)).toEqual({ name: "persona", mid: "mac-1", sid: "sess-1" });

    const nested = extractOpenedManager({
      manager: { direction_id: "dir-9", name: "Web Manager", state: "running" },
    });
    expect(projectManagerRoute(nested, "work-assistant")).toEqual({
      name: "persona",
      sid: "dir-9",
      manager: "work-assistant",
    });

    const stale = new ApiError(409, "conflict", { code: "project.conflict" });
    expect(isStaleRevisionError(stale)).toBe(true);
    expect(isStaleRevisionError(new ApiError(400, "bad", { code: "project.invalid_rule" }))).toBe(false);

    expect(
      ruleValidationMessage(new ApiError(400, "Check details", { code: "project.invalid_folder_pattern" })),
    ).toBe(t("projects.rule_err_invalid_folder"));
    expect(
      ruleValidationMessage(new ApiError(400, "Check details", { code: "project.rule_conditions_required" })),
    ).toBe(t("projects.rule_err_conditions_required"));
    expect(
      ruleValidationMessage(new ApiError(400, "Custom message", { user_message: "Server specific reason" })),
    ).toBe("Server specific reason");
  });

  it("calls all project-rules and manager/open API endpoints with manager header scoping", async () => {
    chooseManager("work-assistant");
    const fetchMock = vi.fn((input: string, init?: RequestInit) => {
      void init;
      const url = new URL(input, "http://hub.example.com");
      if (url.pathname === "/api/v1/project-rules/conflicts") return jsonResponse({ warnings: [] });
      if (url.pathname === "/api/v1/project-rules/test") {
        return jsonResponse({ locked: false, matched_rule: null, evaluated: [], effective_project: null });
      }
      if (url.pathname === "/api/v1/projects/alpha/manager/open") {
        return jsonResponse({ machine_id: "m1", session_id: "s1", state: "running" });
      }
      return jsonResponse({ revision: 2, rules: [] });
    });
    vi.stubGlobal("fetch", fetchMock);

    await listProjectRules();
    await createProjectRule({ project_id: "alpha", subject_kinds: ["session"], conditions: { repos: ["github.com/a/b"] } });
    await updateProjectRule("rule-1", {
      enabled: false,
      project_id: "alpha",
      subject_kinds: ["session"],
      conditions: { repos: ["github.com/a/b"] },
    });
    await deleteProjectRule("rule-1");
    await reorderProjectRules({ revision: 2, ids: ["rule-2", "rule-1"] });
    await testProjectRules({ attributes: { kind: "session", folder: "~/code/alpha" } });
    await listProjectRuleConflicts();
    await openProjectManager("alpha");

    const calls = fetchMock.mock.calls.map(([u, i]) => [
      u,
      i?.method ?? "GET",
      new Headers(i?.headers).get(MANAGER_HEADER),
      i?.body ? JSON.parse(String(i.body)) : undefined,
    ]);
    expect(calls).toEqual([
      ["/api/v1/project-rules", "GET", "work-assistant", undefined],
      [
        "/api/v1/project-rules",
        "POST",
        "work-assistant",
        { project_id: "alpha", subject_kinds: ["session"], conditions: { repos: ["github.com/a/b"] } },
      ],
      [
        "/api/v1/project-rules/rule-1",
        "PUT",
        "work-assistant",
        { enabled: false, project_id: "alpha", subject_kinds: ["session"], conditions: { repos: ["github.com/a/b"] } },
      ],
      ["/api/v1/project-rules/rule-1", "DELETE", "work-assistant", undefined],
      ["/api/v1/project-rules/order", "PUT", "work-assistant", { revision: 2, ids: ["rule-2", "rule-1"] }],
      [
        "/api/v1/project-rules/test",
        "POST",
        "work-assistant",
        { attributes: { kind: "session", folder: "~/code/alpha" } },
      ],
      ["/api/v1/project-rules/conflicts", "GET", "work-assistant", undefined],
      ["/api/v1/projects/alpha/manager/open", "POST", "work-assistant", undefined],
    ]);
  });
});
