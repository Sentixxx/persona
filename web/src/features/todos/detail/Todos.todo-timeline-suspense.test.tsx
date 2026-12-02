// @vitest-environment jsdom
// The timeline is a lazy chunk drawn inside the already-open to-do detail: while its chunk is still loading the
// detail must keep rendering and the suspension must stop at the local boundary, never bubble to the route-level
// page fallback in App.tsx.
import { act } from "react";
import { Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo } from "../../../lib/todos";
import { HOUR, iso, sampleTodos } from "../testdata/render-todos-v2";

// The mocked module's export is the component the detail wraps in React.lazy itself; it suspends on the gate until
// the test resolves it, so the outer lazy import resolves immediately and only the component render is pending.
const gate = vi.hoisted(() => ({
  release: undefined as undefined | (() => void),
}));

vi.mock("../../../views/todos/TodoTimelineLazy", () => {
  let suspended = false;
  let thrown: Promise<void> | undefined;
  const SuspendingTimeline = () => {
    if (!suspended) {
      thrown ??= new Promise<void>((resolve) => {
        gate.release = () => {
          suspended = true;
          resolve();
        };
      });
      throw thrown;
    }
    return <div data-testid="todo-timeline" />;
  };
  return { TodoTimeline: SuspendingTimeline };
});

const api = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  api: (path: string, init?: unknown) => api(path, init),
}));

const { getState, reset } = await import("../../../lib/store");
const { TodosView } = await import("../../../views/Todos");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  }));
  reset();
  api.mockReset();
  api.mockResolvedValue({});
  gate.release = undefined;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  localStorage.clear();
  reset();
  vi.unstubAllGlobals();
});

describe("TodoDetail timeline suspense boundary", () => {
  it("keeps the detail rendered while the timeline chunk is pending and never reaches the outer route fallback", async () => {
    const todos: Todo[] = [
      ...sampleTodos,
      { id: "timeline_task", title: "Prepare the release", created_at: iso(2 * HOUR), updated_at: iso(HOUR) },
    ];
    Object.assign(getState(), {
      todos,
      todosLoaded: true,
      sharedBlockers: [],
      sessions: {},
      interactions: [],
      answered: {},
      features: ["todo_view"],
      assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    });
    localStorage.setItem("persona.todos.grouping", "status");

    await act(async () => root.render(
      <Suspense fallback={<div data-testid="outer-route-fallback" />}>
        <TodosView selectedId="timeline_task" />
      </Suspense>,
    ));
    await flush();

    expect(document.querySelector("[data-testid=outer-route-fallback]")).toBeNull();
    expect(document.querySelector("[data-testid=todo-detail-title]")).toBeTruthy();
    expect(document.querySelector("[data-testid=todo-timeline]")).toBeNull();
    expect(gate.release).toBeTruthy();

    await act(async () => gate.release!());
    await flush();

    expect(document.querySelector("[data-testid=outer-route-fallback]")).toBeNull();
    expect(document.querySelector("[data-testid=todo-timeline]")).toBeTruthy();
  });
});
