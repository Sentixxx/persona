import { api } from "../../../lib/api";
import { currentHeaders } from "../../../lib/manager-choice";
import type { TodoDecisionGroupsResponse } from "../../../lib/todo-board-wire";
import type { TodoDecisionBatchItem, TodoDecisionBatchResponse } from "../../../lib/todos";

/** Submit explicit per-item options or custom replies for multiple pending decisions in one request (#15698). */
export async function submitTodoDecisionsBatch(
  items: readonly TodoDecisionBatchItem[],
): Promise<TodoDecisionBatchResponse> {
  return api<TodoDecisionBatchResponse>("/todos/decisions/batch", {
    method: "POST",
    headers: currentHeaders(),
    json: { items },
  });
}

/** Fetch server-computed same-cause decision groups; only call when todos_v2 === true (#16433). */
export async function fetchTodoDecisionGroups(signal?: AbortSignal): Promise<TodoDecisionGroupsResponse> {
  return api<TodoDecisionGroupsResponse>("/todos/decisions/groups", {
    headers: currentHeaders(),
    signal,
  });
}
