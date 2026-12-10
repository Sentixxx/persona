// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { filePersonalTodoInProject } from "../../lib/projects";
import { assignProjectIssue, getProjectFolderWorkspace, listProjectFolders } from "./projects-api";

afterEach(() => vi.unstubAllGlobals());

it("uses the hub's prefix once for workspace reads and Issue writes", async () => {
  const fetchMock = vi.fn(async (_url: string, _request?: RequestInit) => new Response("{}", { headers: { "Content-Type": "application/json" } }));
  vi.stubGlobal("fetch", fetchMock);
  await listProjectFolders();
  await getProjectFolderWorkspace("launch");
  await assignProjectIssue("launch", "todo_1", { assignee_kind: "master" });
  await filePersonalTodoInProject("launch", "todo_2");
  expect(fetchMock.mock.calls.map(([url, request]) => [url, (request as RequestInit)?.body])).toEqual([
    ["/api/v1/projects/workspaces/list", undefined],
    ["/api/v1/projects/launch/workspace", undefined],
    ["/api/v1/projects/launch/issues/todo_1/assign", '{"assignee_kind":"master"}'],
    ["/api/v1/projects/launch/issues", '{"todo_id":"todo_2"}'],
  ]);
});
