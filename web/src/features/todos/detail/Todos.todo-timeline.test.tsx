// @vitest-environment jsdom
import { act } from "react";
import { describe, expect, it, vi } from "vitest";
import type { Todo } from "../../../lib/todos";
import { ApiError } from "../../../lib/api";
import { MANAGER_HEADER } from "../../../lib/manager-choice";
import { loadPages } from "../../../lib/lazy-page";
import { api, flush, HOUR, iso, render, sampleTodos, t } from "../testdata/render-todos-v2";

const timelineRounds = [
  {
    id: "start",
    kind: "start",
    at: "2026-12-01T08:00:00Z",
    entries: [
      {
        id: "run-start",
        type: "run_started",
        at: "2026-12-01T08:00:00Z",
        actor: { kind: "run" },
        line: { key: "run_started", args: { run: "Release helper" } },
      },
      {
        id: "busy-review",
        type: "report",
        at: "2026-12-01T08:05:00Z",
        actor: { kind: "persona" },
        text: "The service is busy. Waiting before trying again.",
      },
    ],
  },
];

describe("TodosView full timeline integration", () => {
  it("loads the full timeline inside the selected to-do detail and carries its manager header", async () => {
    const todos: Todo[] = [
      ...sampleTodos,
      {
        id: "timeline_task",
        title: "Prepare the release",
        manager: "assistant-b",
        created_at: iso(2 * HOUR),
        updated_at: iso(HOUR),
      },
    ];
    api.mockImplementation(async (path: string) => {
      if (path === "/todos/timeline_task/timeline") return { rounds: timelineRounds };
      return {};
    });

    await loadPages();
    await render({ todos, todosV2: true, selectedId: "timeline_task" });
    await vi.waitFor(() => expect(document.body.querySelector("[data-testid=todo-timeline]")).toBeTruthy());
    const call = api.mock.calls.find(([path]) => path === "/todos/timeline_task/timeline");
    expect(call?.[1]).toMatchObject({ query: { limit: "100" }, headers: { [MANAGER_HEADER]: "assistant-b" } });
    expect(document.body.textContent).toContain(t("todo-timeline.run_started", { run: "Release helper" }));
    expect(document.body.textContent).toContain("The service is busy. Waiting before trying again.");
  });

  it("silently omits the section when an older manager answers 404", async () => {
    const todos: Todo[] = [
      ...sampleTodos,
      { id: "old_hub_task", title: "Use the old hub", created_at: iso(HOUR), updated_at: iso(HOUR) },
    ];
    api.mockImplementation(async (path: string) => {
      if (path === "/todos/old_hub_task/timeline") throw new ApiError(404, "404 page not found", {});
      return {};
    });

    await loadPages();
    await render({ todos, todosV2: true, selectedId: "old_hub_task" });
    await flush();
    expect(document.body.querySelector("[data-testid=todo-timeline]")).toBeNull();
    expect(document.body.textContent).not.toContain("Activity");
  });

  it("aborts the previous request while switching between open to-dos", async () => {
    const todos: Todo[] = [
      ...sampleTodos,
      { id: "timeline_a", title: "First to-do", created_at: iso(HOUR), updated_at: iso(HOUR) },
      { id: "timeline_b", title: "Second to-do", created_at: iso(HOUR), updated_at: iso(HOUR) },
    ];
    let resolveFirst!: (value: unknown) => void;
    const firstRead = new Promise((resolve) => { resolveFirst = resolve; });
    api.mockImplementation(async (path: string, init?: unknown) => {
      if (path === "/todos/timeline_a/timeline") {
        const signal = (init as { signal?: AbortSignal }).signal!;
        return firstRead.finally(() => {
          expect(signal.aborted).toBe(true);
        });
      }
      if (path === "/todos/timeline_b/timeline") return { rounds: timelineRounds };
      return {};
    });

    await loadPages();
    await render({ todos, todosV2: true, selectedId: "timeline_a" });
    await render({ todos, todosV2: true, selectedId: "timeline_b" });
    await vi.waitFor(() => expect(document.body.querySelector("[data-testid=todo-timeline]")?.textContent).toContain(t("todo-timeline.run_started", { run: "Release helper" })));
    await act(async () => resolveFirst({ rounds: timelineRounds }));
    await flush();
    expect(document.body.querySelector("[data-testid=todo-timeline]")?.textContent).not.toContain("First to-do");
    expect(api.mock.calls.filter(([path]) => path === "/todos/timeline_a/timeline")).toHaveLength(1);
    expect(api.mock.calls.filter(([path]) => path === "/todos/timeline_b/timeline")).toHaveLength(1);
  });
});
