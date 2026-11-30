// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { assistantEntries } from "../../lib/assistant-entries";
import type { PlanTask, TaskPlan } from "../../lib/feed";
import { loadPages } from "../../lib/lazy-page";
import { getState } from "../../lib/store";
import { resolveWorkGoalActions } from "../../lib/todo-detail-template";
import { activeSubtaskStatus, makeSessionLookup, todoStatus, type Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { boardRowStatus } from "../../features/todos/board-row-status";

const startPlan = vi.fn(async (..._args: unknown[]) => {});
const openTask = vi.fn((_id: string) => {});
const toast = vi.fn((..._args: unknown[]) => {});

vi.mock("../../lib/feed", async (orig) => ({
  ...(await orig<typeof import("../../lib/feed")>()),
  startPlan: (...args: unknown[]) => startPlan(...args),
}));
vi.mock("../../lib/handoff", async (orig) => ({
  ...(await orig<typeof import("../../lib/handoff")>()),
  openTask: (id: string) => openTask(id),
}));
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (...args: unknown[]) => toast(...args),
}));

const { PlanCard } = await import("./Tasks");
beforeAll(() => loadPages(), 60_000);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  startPlan.mockReset();
  openTask.mockReset();
  toast.mockReset();
  Object.assign(getState(), { machines: [{ id: "box", name: "Box" }], features: [] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("plan start overlap notice", () => {
  it("shows localized overlap message with clickable task link and no internal agent instructions", async () => {
    const serverMessage = "This work is already covered by “Fix parser edge cases”.";
    startPlan.mockRejectedValueOnce(new ApiError(409, serverMessage, {
      code: "plan_overlap",
      error: serverMessage,
      retryable: false,
      todo_id: "todo_existing_1",
      todo_title: "Fix parser edge cases",
      todo_url: "https://hub.example.com/todos/todo_existing_1",
    }));

    const task: PlanTask = { title: "Parser follow-up", prompt: "Fix parser", machine: "box", cwd: "/code/app" };
    const plan: TaskPlan = { id: "plan-overlap-1", state: "open", conversation: "conv-1", tasks: [task] };
    await act(async () => { root.render(<PlanCard plan={plan} />); });
    await flush();

    const startBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("assistant-tasks.plan_start"));
    expect(startBtn).toBeTruthy();
    await act(async () => { startBtn!.click(); });
    await flush();

    expect(toast).toHaveBeenCalledTimes(1);
    const [toastText, toastTone, toastAction] = toast.mock.calls[0] as [string, string, { label: string; run: () => void }];
    expect(toastText).toBe(serverMessage);
    expect(toastText).not.toContain("todo_");
    expect(toastText).not.toContain("agent_send");
    expect(toastTone).toBe("error");
    expect(toastAction?.label).toBe(t("assistant-tasks.open_task"));
    toastAction.run();
    expect(openTask).toHaveBeenCalledWith("todo_existing_1");

    const inlineNotice = host.querySelector("[data-plan-overlap]");
    expect(inlineNotice?.textContent).toContain(serverMessage);
    const openLink = host.querySelector<HTMLButtonElement>("[data-plan-overlap-open]");
    expect(openLink?.textContent).toBe(t("assistant-tasks.open_task"));
    await act(async () => { openLink!.click(); });
    expect(openTask).toHaveBeenCalledTimes(2);
    expect(openTask).toHaveBeenLastCalledWith("todo_existing_1");
  });
});

describe("parent to-do with running subtasks", () => {
  const runningSession: Session = {
    machine_id: "box",
    session_id: "run-1",
    title: "Worker",
    status: "working",
    state: "working",
    updated_at: "2026-11-30T12:00:00Z",
  } as Session;

  const parent: Todo = {
    id: "todo_parent",
    title: "Parent umbrella goal",
    origin: "main-chat",
    created_at: "2026-11-30T10:00:00Z",
    updated_at: "2026-11-30T10:00:00Z",
    agents: [],
  };

  const runningChild: Todo = {
    id: "todo_child",
    title: "Running subtask",
    part_of: parent.id,
    origin: "main-chat",
    created_at: "2026-11-30T10:05:00Z",
    updated_at: "2026-11-30T12:00:00Z",
    agents: [{ machine_id: "box", session_id: "run-1", title: "Worker", linked_at: "2026-11-30T10:05:00Z" }],
  };

  it("rolls up working state from child_summary, view.steps, and open part_of children", () => {
    const lookup = makeSessionLookup([runningSession]);
    expect(todoStatus({ ...parent, child_summary: { total: 1, open: 1, needs_you: 0, working: 1, done: 0 } }, lookup)).toBe("working");
    expect(todoStatus({
      ...parent,
      view: { phase: "working", section: "working", reason: "agent_running", rank: 0, steps: { done: 0, total: 1 } },
    }, lookup)).toBe("working");
    expect(boardRowStatus({ ...parent, child_summary: { total: 1, open: 1, needs_you: 0, working: 1, done: 0 } }, "todo")).toBe("working");
    expect(activeSubtaskStatus(parent.id, [parent, runningChild], lookup)).toBe("working");

    const entries = assistantEntries({
      conversation: "main-chat",
      main: "main-chat",
      todos: [parent, runningChild],
      sessions: [runningSession],
      interactions: [],
      plans: {},
      feed: [],
    });
    const parentEntry = entries.running.find((item) => item.kind === "task" && item.todo.id === parent.id);
    expect(parentEntry && parentEntry.kind === "task" ? parentEntry.status : undefined).toBe("working");
  });

  it("promotes opening the active child agent and demotes hand-over on parent work-goal detail", () => {
    const lookup = makeSessionLookup([runningSession]);
    const actions = resolveWorkGoalActions(parent, lookup, [runningChild]);
    expect(actions.primaryAction).toBe("open_agent");
    expect(actions.activeAgent?.sessionId).toBe("run-1");
    expect(actions.handOverTone).toBe("secondary");
    expect(actions.handOverMode).toBe("add_agent");

    const summaryOnlyActions = resolveWorkGoalActions(
      { ...parent, child_summary: { total: 1, open: 1, needs_you: 0, working: 1, done: 0 } },
      lookup,
      [],
    );
    expect(summaryOnlyActions.handOverTone).toBe("secondary");
    expect(summaryOnlyActions.handOverMode).toBe("add_agent");
  });
});
