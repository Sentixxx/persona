import { expect, test } from "./fixtures/mock-hub";
import { expectNoHorizontalOverflow } from "./fixtures/assertions";

for (const theme of ["light", "dark"] as const) {
  test(`project to-do links and dispatch (${theme})`, async ({ openApp }, testInfo) => {
    const page = await openApp({ theme });
    const project = { id: "sample", name: "Sample project", status: "active", signals: {}, revision: 1, created_at: "2026-12-01T00:00:00Z", updated_at: "2026-12-01T00:00:00Z" };
    const todo = { id: "todo-sample", title: "Prepare the launch checklist", project_id: "sample", project_name: project.name, created_at: project.created_at, sessions: [{ machine_id: "box", session_id: "worker", title: "Checklist worker", state: "active", live_state: "working" }] };
    await page.route("**/api/v1/projects**", route => {
      const url = new URL(route.request().url());
      const data = url.pathname.endsWith("/members") ? { assignments: url.searchParams.get("kind") === "todo" ? [{ subject_kind: "todo", subject_id: todo.id, title: todo.title, project_id: project.id, state: "assigned", source: "explicit_binding", locked: false, confidence: 1, updated_at: project.updated_at, sessions: todo.sessions }] : [] } : url.pathname.endsWith("/projects") ? { projects: [project] } : project;
      return route.fulfill({ json: data });
    });
    await page.route("**/api/v1/todos**", route => route.fulfill({ json: { todos: [todo] } }));
    await page.goto("/project/sample");
    await page.locator("#project-tab-todo").click();
    const row = page.locator('[data-member-row="todo:todo-sample"]');
    await expect(row).toContainText(todo.title);
    await expect(row.getByRole("link", { name: /Checklist worker/ })).toHaveAttribute("href", "/s/box/worker");
    await expectNoHorizontalOverflow(page);
    await page.screenshot({ path: testInfo.outputPath(`project-${theme}.png`) });
    await page.setViewportSize({ width: 390, height: 844 });
    await expectNoHorizontalOverflow(page);
    expect((await row.getByRole("link", { name: todo.title }).boundingBox())!.width).toBeGreaterThan(120);
    await page.screenshot({ path: testInfo.outputPath(`project-mobile-${theme}.png`) });
    await page.setViewportSize({ width: 1440, height: 900 });
    const request = page.waitForRequest(req => req.method() === "POST" && req.url().endsWith("/projects/sample/messages"));
    await row.getByRole("button", { name: "Dispatch", exact: true }).click();
    expect((await request).postDataJSON().text).toContain('todo_id="todo-sample"');
    await page.goto("/todos?id=todo-sample");
    await expect(page.getByTestId("todo-detail-project")).toHaveText(project.name);
    await expect(page.getByRole("button", { name: "Checklist worker" })).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath(`todo-${theme}.png`) });
    const view = {
      node: { machine_id: "box", session_id: "worker", root_machine_id: "box", root_session_id: "worker", depth: 0, kind: "session", title: "Checklist worker", todo_id: todo.id, state: "active", workspace: { mode: "shared_ro" }, policy: { max_depth: 4, max_active_children: 4, max_tree_active: 8, allow_write: false } },
      projection: { own_status: "idle", status: "idle", bucket: "idle", sort_rank: 0, project_id: project.id, project_name: project.name },
      rollup: { total: 1, active: 1 }, children: [],
    };
    await page.route("**/api/v1/sessions/tree**", route => route.fulfill({ json: new URL(route.request().url()).searchParams.has("session_id") ? view : { trees: [view] } }));
    await page.goto("/session-tree/box/worker");
    await expect(page.getByRole("button", { name: project.name, exact: true })).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath(`session-tree-${theme}.png`) });

  });
}
