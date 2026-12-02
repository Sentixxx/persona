// @vitest-environment jsdom
import { expect, it } from "vitest";
import { todoID } from "../../../lib/ids-wire";
import type { Todo } from "../../../lib/todos";
import { boardAttention } from "../board-consumer";
import { host, HOUR, iso, render, sampleTodos, t, testBoard, view } from "../testdata/render-todos-v2";

it("shows an unread completion beside a real decision using the hub's count", async () => {
  const completed: Todo = {
    id: "completed_unseen",
    title: "Prepare the weekly summary",
    audience: "autonomous",
    created_at: iso(3 * HOUR),
    updated_at: iso(HOUR),
    done_at: iso(HOUR),
    done_by: "review",
    supervision: { supervisor: "main", state: "accepted" },
    view: { ...view("needs_you", "finished_unseen", "needs_you", 1), line: { key: "finished" } },
  };
  const decision = sampleTodos.find((todo) => todo.id === "task_supervised")!;
  const todos = [decision, completed];
  const todoBoard = testBoard([]);
  todoBoard.status_groups = [{
    key: "needs_you",
    total_count: 2,
    visible_count: 2,
    entries: todos.map((todo) => ({ todo_id: todoID(todo.id) })),
  }];
  todoBoard.counts = { ...todoBoard.counts, needs_you: 2, open_total: 2 };
  await render({ todos, todoBoard, todosV2: true });

  expect(boardAttention(todoBoard, new Map(todos.map((todo) => [todo.id, todo]))))
    .toEqual(new Map([[decision.id, "owner_decides"]]));
  const completedRow = host.querySelector(`[data-todo="${completed.id}"]`)!;
  const cue = completedRow.querySelector('[data-testid="todo-slim-cue"]')!;
  expect(cue.textContent).toBe(t("todos.completed_unread"));
  expect(cue.classList.contains("text-ink-3")).toBe(true);
  expect(completedRow.textContent).not.toContain(t("todos.owner_why_owner_decides"));
  const open = completedRow.querySelector('[data-testid="todo-row-open"]')!;
  expect(document.getElementById(open.getAttribute("aria-describedby")!)).toBe(cue);

  const decisionCue = host.querySelector(`[data-todo="${decision.id}"] [data-testid="todo-slim-cue"]`)!;
  expect(decisionCue.textContent).toBe(t("todos.owner_why_owner_decides"));
  expect(decisionCue.classList.contains("text-attention")).toBe(true);
  expect(host.querySelector('[data-testid="todos-header-attention"]')?.getAttribute("data-count")).toBe("2");
});
