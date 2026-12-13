// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NewAgentLaunchPatch } from "../../../core/module-host";
import type { Todo } from "../../../lib/todos";
import type { Machine, Session } from "../../../lib/types";

const launchAgentMock = vi.fn();
const machineLaunchersMock = vi.fn(async (..._args: unknown[]) => ({
  launchers: [{ name: "claude", engine: "claude", available: true }],
  default: { provider: "claude", model: "claude-opus-4" },
}));

let slotState: { patch: NewAgentLaunchPatch; slot: ReactNode; hasSlot: boolean } = { patch: {}, slot: null, hasSlot: false };

vi.mock("../../../core/NewAgentSlots", () => ({
  useNewAgentSlots: () => slotState,
}));

vi.mock("../../../lib/new-agent", async (orig) => ({
  ...(await orig<typeof import("../../../lib/new-agent")>()),
  launchAgent: (...args: unknown[]) => launchAgentMock(...args),
}));

vi.mock("../../../lib/launcher-models", async (orig) => ({
  ...(await orig<typeof import("../../../lib/launcher-models")>()),
  machineLaunchers: (...args: unknown[]) => machineLaunchersMock(...args),
}));

let sessions: Session[] = [];
vi.mock("../../../lib/sessions", () => ({
  useFullAgentSessions: () => ({ sessions }),
}));

const { initI18n, t } = await import("../../../i18n");
const { HandoverDialog } = await import("./HandoverDialog");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("HandoverDialog execution pool alignment", () => {
  let host: HTMLDivElement;
  let root: Root;

  const todo: Todo = {
    id: "td-99",
    title: "Align handover dialog",
    notes: "Use execution pools",
    created_at: "2026-12-10T00:00:00Z",
    updated_at: "2026-12-10T00:00:00Z",
  } as Todo;

  const machines: Machine[] = [
    { id: "local", name: "local", online: true } as Machine,
  ];

  const flush = async () => {
    for (let i = 0; i < 4; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(async () => {
    await initI18n("en");
    sessions = [];
    launchAgentMock.mockReset();
    machineLaunchersMock.mockClear();
    slotState = { patch: {}, slot: null, hasSlot: false };
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    document.body.innerHTML = "";
  });

  it("names the workspace and computer, keeps linked agents first and moves focus among eligible rows", async () => {
    sessions = [
      { machine_id: "local", session_id: "new", title: "Review layout", updated_at: "2026-12-03T10:00:00Z" },
      { machine_id: "local", session_id: "linked", title: "Review tests", space_name: "Release", updated_at: "2026-12-01T10:00:00Z" },
      { machine_id: "offline", session_id: "other" },
      { machine_id: "local", session_id: "read-only", capabilities: { send: false } },
    ] as Session[];
    const linked = { ...todo, agents: [{ machine_id: "local", session_id: "linked", linked_at: todo.created_at }] };
    await act(async () => root.render(<HandoverDialog open todo={linked} machines={[{ ...machines[0], name: "Studio" }]} initialMachine="local" onClose={vi.fn()} />));
    const tab = [...document.querySelectorAll("button")].find((button) => button.textContent === t("todos.tab_existing"));
    act(() => tab!.click());
    const rows = [...document.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("Review tests");
    expect(rows[0].querySelector('[title="Release · Studio"]')).not.toBeNull();
    rows[0].focus();
    for (const target of [rows[1], rows[0]]) {
      act(() => { document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })); });
      expect(document.activeElement).toBe(target);
      expect(target.getAttribute("aria-checked")).toBe("true");
    }
  });

  it("renders the pool slot, hides manual launcher when a pool is selected, and forwards pool patch to launchAgent", async () => {
    slotState = {
      patch: {
        pool: "pool-coding",
        stickyMachine: "local",
        launcher: "",
        model: "claude-opus-5",
        effort: "high",
        displayLauncher: "Coding Pool",
        displayEngine: "claude",
        displayModel: "claude-opus-5",
      },
      slot: <div data-testid="mock-pool-slot">Execution Pool Picker</div>,
      hasSlot: true,
    };

    await act(async () => {
      root.render(
        <HandoverDialog
          open={true}
          todo={todo}
          machines={machines}
          initialMachine="local"
          onClose={vi.fn()}
        />,
      );
    });
    await flush();

    expect(document.body.querySelector('[data-testid="mock-pool-slot"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="todo-handoff-launcher"]')).toBeNull();

    const submit = Array.from(document.body.querySelectorAll("button")).find((b) =>
      b.textContent?.includes(t("todos.launch_and_hand")),
    );
    expect(submit).toBeTruthy();

    await act(async () => {
      submit!.click();
    });
    await flush();

    expect(launchAgentMock).toHaveBeenCalledTimes(1);
    expect(launchAgentMock).toHaveBeenCalledWith(
      expect.objectContaining({
        machineId: "local",
        todoId: "td-99",
        pool: "pool-coding",
        stickyMachine: "local",
        launcher: "",
        model: "claude-opus-5",
        effort: "high",
        displayLauncher: "Coding Pool",
      }),
    );
  });

  it("hides legacy launcher picker whenever execution pools slot is active", async () => {
    slotState = {
      patch: {},
      slot: <div data-testid="mock-pool-slot">Default pool</div>,
      hasSlot: true,
    };

    await act(async () => {
      root.render(
        <HandoverDialog
          open={true}
          todo={todo}
          machines={machines}
          initialMachine="local"
          onClose={vi.fn()}
        />,
      );
    });
    await flush();

    expect(document.body.querySelector('[data-testid="mock-pool-slot"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="todo-handoff-launcher"]')).toBeNull();
    expect(machineLaunchersMock).not.toHaveBeenCalled();
  });

  it("keeps manual launcher fallback only when no pool slot is registered (core-only)", async () => {
    slotState = {
      patch: {},
      slot: null,
      hasSlot: false,
    };

    await act(async () => {
      root.render(
        <HandoverDialog
          open={true}
          todo={todo}
          machines={machines}
          initialMachine="local"
          onClose={vi.fn()}
        />,
      );
    });
    await flush();

    expect(document.body.querySelector('[data-testid="todo-handoff-launcher"]')).not.toBeNull();
  });
});
