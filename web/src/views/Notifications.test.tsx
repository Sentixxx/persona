// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AssistantNotification, InteractionHistoryRecord } from "../lib/notifications-timeline";
import type { Todo } from "../lib/todos";
import type { Interaction, Machine, Session } from "../lib/types";

(globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;

const apiMock = vi.hoisted(() => vi.fn());
const fakeStore = vi.hoisted(() => ({
  interactions: [] as Interaction[],
  todos: [] as Todo[],
  machines: [{ id: "mac-1", name: "Studio Mac", online: true }] as Machine[],
  sessions: [] as Session[],
  assistant: {
    machine_id: "mac-1",
    main: "chat-main",
    conversations: [{ machine_id: "mac-1", session_id: "chat-main", title: "Main chat", cwd: "", status: "idle", assistant: true }] as Session[],
  },
}));

vi.mock("../lib/api", async (importOriginal) => {
  const real = await importOriginal<typeof import("../lib/api")>();
  return {
    ...real,
    api: (...args: unknown[]) => apiMock(...args),
  };
});

vi.mock("../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../lib/store")>();
  return {
    ...real,
    onHubEvent: () => () => {},
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) =>
      select({
        ...real.getState(),
        loaded: true,
        machines: fakeStore.machines,
        interactions: fakeStore.interactions,
        todos: fakeStore.todos,
        assistant: fakeStore.assistant as ReturnType<typeof real.getState>["assistant"],
      }),
  };
});

vi.mock("../lib/sessions", async (importOriginal) => {
  const real = await importOriginal<typeof import("../lib/sessions")>();
  return {
    ...real,
    useAgentSessions: () => fakeStore.sessions,
  };
});

const { ApiError } = await import("../lib/api");
const { Notifications } = await import("./Notifications");

async function flush() {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

describe("Notifications unified inbox timeline view", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    apiMock.mockReset();
    fakeStore.interactions = [];
    fakeStore.todos = [];
    fakeStore.sessions = [];
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
  });

  it("aggregates notify_user, needs_user, interactions, and routine pushes, filters unhandled/replied/all, and acks items", async () => {
    const notifications: AssistantNotification[] = [
      {
        id: "ntf_alert",
        kind: "notify_user",
        title: "Canary finished",
        body: "All regions healthy",
        at: "2026-12-01T12:00:00Z",
        machine_id: "mac-1",
        session_id: "sched-canary",
        task_title: "Canary Watch",
        ack: { state: "unhandled" },
      },
      {
        id: "run:r_done",
        kind: "routine_push",
        title: "Daily summary",
        at: "2026-12-01T08:00:00Z",
        machine_id: "mac-1",
        session_id: "sched-daily",
        run_status: "ok",
        ack: { state: "handled", at: "2026-12-01T08:10:00Z" },
      },
    ];
    const history: InteractionHistoryRecord[] = [
      {
        interaction: {
          id: "ix_replied",
          kind: "question",
          machine_id: "mac-1",
          session_id: "chat-main",
          questions: [{ header: "Target branch", question: "Merge to main?" }],
          created_at: "2026-12-01T09:00:00Z",
        },
        status: "resolved",
        resolved_at: "2026-12-01T09:05:00Z",
        resolution: { option: "Yes", answered_by: "user" },
      },
    ];
    fakeStore.interactions = [
      {
        id: "ix_live",
        kind: "permission",
        machine_id: "mac-1",
        session_id: "agent-1",
        tool_name: "Bash",
        tool_input: { command: "npm test" },
        created_at: "2026-12-01T13:00:00Z",
      },
    ];
    fakeStore.todos = [
      {
        id: "todo_need",
        title: "Approve schema rollout",
        effective_direction_name: "Storage",
        created_at: "2026-12-01T11:00:00Z",
        updated_at: "2026-12-01T11:30:00Z",
        supervision: { supervisor: "dir-storage", state: "needs_user", reviews: [{ at: "2026-12-01T11:30:00Z", verdict: "needs_user", reason: "Confirm window" }] },
        ask: { outcome: "decide", asked_at: "2026-12-01T11:30:00Z", verdict: "Confirm window", options: [{ label: "Now", leads_to: "" }, { label: "Tonight", leads_to: "" }] },
        view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      },
    ];

    apiMock.mockImplementation(async (path: string, opts?: { method?: string; json?: { state?: "handled" | "unhandled" } }) => {
      if (path.startsWith("/assistant/notifications?") || path === "/assistant/notifications") {
        return { notifications };
      }
      if (path.startsWith("/interactions/history")) {
        return { interactions: history };
      }
      if (path === "/assistant/notifications/ntf_alert/ack" && opts?.method === "POST") {
        return {
          notification: {
            ...notifications[0],
            ack:
              opts.json?.state === "unhandled"
                ? { state: "unhandled" }
                : { state: "handled", at: "2026-12-01T13:05:00Z" },
          },
        };
      }
      throw new Error(`unexpected api call: ${path}`);
    });

    await act(async () => {
      root.render(<Notifications onToggleSidebar={() => {}} />);
    });
    await flush();

    // Default filter is Unhandled: ix_live, ntf_alert, todo_need (3 items).
    const unhandledRows = [...host.querySelectorAll<HTMLElement>("[data-notification-row]")];
    expect(unhandledRows.map((el) => el.dataset.notificationRow)).toEqual([
      "ix:ix_live",
      "ntf:ntf_alert",
      "todo:todo_need",
    ]);

    // Verify direct link to scheduled-task conversation outside sidebar Recent.
    const alertRow = host.querySelector<HTMLElement>('[data-notification-row="ntf:ntf_alert"]')!;
    const alertLink = alertRow.querySelector<HTMLAnchorElement>("[data-notification-primary-link]")!;
    expect(alertLink.getAttribute("href")).toBe("/persona/sched-canary?machine=mac-1");

    // Mark ntf_alert handled -> moves immediately out of Unhandled into Replied.
    const ackBtn = alertRow.querySelector<HTMLButtonElement>("button")!;
    await act(async () => {
      ackBtn.click();
    });
    await flush();

    expect(apiMock).toHaveBeenCalledWith(
      "/assistant/notifications/ntf_alert/ack",
      expect.objectContaining({ method: "POST", json: { state: "handled" } }),
    );
    expect([...host.querySelectorAll<HTMLElement>("[data-notification-row]")].map((el) => el.dataset.notificationRow)).toEqual([
      "ix:ix_live",
      "todo:todo_need",
    ]);

    // Switch to Replied filter -> shows ntf_alert, ix_replied, run:r_done.
    const repliedTab = host.querySelector<HTMLButtonElement>('[data-filter-status="replied"]')!;
    await act(async () => {
      repliedTab.click();
    });
    expect([...host.querySelectorAll<HTMLElement>("[data-notification-row]")].map((el) => el.dataset.notificationRow)).toEqual([
      "ntf:ntf_alert",
      "ix:ix_replied",
      "ntf:run:r_done",
    ]);

    // Switch to All filter -> shows all 5 items in reverse chronological order.
    const allTab = host.querySelector<HTMLButtonElement>('[data-filter-status="all"]')!;
    await act(async () => {
      allTab.click();
    });
    expect([...host.querySelectorAll<HTMLElement>("[data-notification-row]")].map((el) => el.dataset.notificationRow)).toEqual([
      "ix:ix_live",
      "ntf:ntf_alert",
      "todo:todo_need",
      "ix:ix_replied",
      "ntf:run:r_done",
    ]);
  });

  it("falls back to /assistant/runs when connected to an older hub returning 404", async () => {
    apiMock.mockImplementation(async (path: string) => {
      if (path.startsWith("/assistant/notifications")) {
        throw new ApiError(404, "not found", {});
      }
      if (path === "/assistant/runs") {
        return {
          runs: [
            {
              id: "r_legacy",
              kind: "routine",
              ref_id: "job-legacy",
              title: "Legacy digest",
              due: "2026-12-01T08:00:00Z",
              at: "2026-12-01T08:00:02Z",
              status: "ok",
              machine_id: "mac-1",
              session_id: "sched-legacy",
            },
          ],
        };
      }
      if (path.startsWith("/interactions/history")) {
        return { interactions: [] };
      }
      throw new Error(`unexpected api call: ${path}`);
    });

    await act(async () => {
      root.render(<Notifications onToggleSidebar={() => {}} />);
    });
    await flush();

    const rows = [...host.querySelectorAll<HTMLElement>("[data-notification-row]")];
    expect(rows.map((el) => el.dataset.notificationRow)).toEqual(["ntf:run:r_legacy"]);
    expect(rows[0].querySelector<HTMLAnchorElement>("[data-notification-primary-link]")?.getAttribute("href")).toBe("/persona/sched-legacy?machine=mac-1");
  });
});
