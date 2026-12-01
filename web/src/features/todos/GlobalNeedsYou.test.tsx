// @vitest-environment jsdom
import { act } from "react";
import { describe, expect, it, vi } from "vitest";
import { conversationID, todoID } from "../../lib/ids-wire";
import { todoAskID, type TodoBoardProjection } from "../../lib/todo-board-wire";
import type { Todo } from "../../lib/todos";
import { DecisionQueuePanel, type DecisionQueueItem } from "./dialogs/DecisionQueuePanel";
import { flush, host, HOUR, iso, render, root, t, view } from "./testdata/render-todos-v2";

function makeTodo(id: string, title: string, extra: Partial<Todo> = {}): Todo {
  return {
    id,
    title,
    created_at: iso(4 * HOUR),
    updated_at: iso(HOUR),
    ...extra,
  };
}

describe("Global Needs you across To-dos views", () => {
  it("surfaces cross-direction needs_user tasks in By-direction grouping with direction tags, direct jump, and interactive header pill", async () => {
    const dirA = "dir-release";
    const dirB = "dir-infra";
    const ask = { outcome: "decide" as const, asked_at: iso(HOUR), verdict: "Approve 50% traffic rollout" };

    const needsA: Todo = makeTodo("todo_a", "Approve 50% rollout", {
      direction_id: dirA,
      effective_direction_id: dirA,
      effective_direction_name: "Release Pipeline",
      origin: dirA,
      supervision: { supervisor: dirA, state: "needs_user", reviews: [{ at: iso(HOUR), verdict: "needs_user", reason: "Approve 50% traffic rollout" }] },
      ask,
      view: view("needs_you", "owner_decides", "needs_you", 0),
    });
    const needsB: Todo = makeTodo("todo_b", "Confirm schema change", {
      direction_id: dirB,
      effective_direction_id: dirB,
      effective_direction_name: "Core Infra",
      origin: dirB,
      supervision: { supervisor: dirB, state: "needs_user", reviews: [{ at: iso(2 * HOUR), verdict: "needs_user", reason: "Card-less review waiting for owner" }] },
      view: view("needs_you", "owner_decides", "needs_you", 1),
    });
    const workingB: Todo = makeTodo("todo_c", "Run integration checks", {
      direction_id: dirB,
      effective_direction_id: dirB,
      effective_direction_name: "Core Infra",
      origin: dirB,
      view: view("working", "agent_running", "working", 0),
    });

    const board: TodoBoardProjection = {
      status_groups: [
        { key: "needs_you", total_count: 2, visible_count: 2, entries: [{ todo_id: todoID("todo_a") }, { todo_id: todoID("todo_b") }] },
        { key: "in_progress", total_count: 1, visible_count: 1, entries: [{ todo_id: todoID("todo_c") }] },
      ],
      direction_groups: [
        { direction_id: conversationID(dirA), label: "Release Pipeline", todo_ids: [todoID("todo_a")], counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 } },
        { direction_id: conversationID(dirB), label: "Core Infra", todo_ids: [todoID("todo_b"), todoID("todo_c")], counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 0, total: 2 } },
      ],
      sidebar_tree: [],
      counts: { needs_you: 2, open_total: 3, in_progress: 1, pending_review: 0, waiting: 0, can_wait: 0, todo: 0, someday: 0, done: 0, cancelled: 0 },
      pending_decisions: [],
    };

    await render({
      todos: [needsA, needsB, workingB],
      todoBoard: board,
      todosV2: true,
      grouping: "direction",
      leaders: [dirA, dirB],
      conversations: [
        { machine_id: "m1", session_id: dirA, title: "Release Pipeline" },
        { machine_id: "m1", session_id: dirB, title: "Core Infra" },
      ],
    });

    const globalSection = host.querySelector<HTMLElement>('[data-testid="todos-global-needs-you"]')!;
    expect(globalSection).not.toBeNull();
    const jumps = [...globalSection.querySelectorAll<HTMLButtonElement>("[data-needs-you-jump]")];
    expect(jumps.map((el) => el.dataset.needsYouJump)).toEqual(["todo_a", "todo_b"]);
    expect([...globalSection.querySelectorAll("[data-needs-you-direction]")].map((el) => el.textContent)).toEqual([
      "Release Pipeline",
      "Core Infra",
    ]);
    expect(globalSection.textContent).toContain("Card-less review waiting for owner");

    // Clicking a cross-direction item opens its detail directly.
    await act(async () => jumps[1]!.click());
    await flush();
    expect(location.search).toContain("id=todo_b");

    // Clicking the header attention pill switches to Status grouping at Needs you.
    const headerBtn = host.querySelector<HTMLButtonElement>('[data-testid="todos-header-attention"]')!;
    expect(headerBtn.tagName).toBe("BUTTON");
    expect(headerBtn.dataset.count).toBe("2");
    await act(async () => headerBtn.click());
    await flush();
    expect(host.querySelector('[data-testid="todo-section"][data-section="waiting"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="todos-global-needs-you"]')).toBeNull();
  });

  it("displays direction labels on cross-direction items in DecisionQueuePanel", async () => {
    const askedAt = iso(HOUR);
    const items: DecisionQueueItem[] = [
      {
        todo_id: todoID("todo_q1"),
        title: "Ship canary",
        directionLabel: "Release Pipeline",
        asked_at: askedAt,
        ask_id: todoAskID(`todo:decision@${askedAt}`),
        ask: {
          outcome: "decide",
          asked_at: askedAt,
          verdict: "Approve rollout",
          question: "Proceed?",
          options: [{ label: "Yes", leads_to: "" }, { label: "No", leads_to: "" }],
        },
      },
    ];
    act(() => root.render(
      <DecisionQueuePanel
        open
        items={items}
        onClose={() => {}}
        onFetchGroups={vi.fn(async () => ({ groups: [], total_pending: 0 }))}
      />,
    ));
    await flush();
    const badge = document.querySelector('[data-testid="decision-queue-direction"]');
    expect(badge?.textContent).toBe("Release Pipeline");
    expect(t("todos.global_needs_you_view_all")).toBeTruthy();
  });
});
