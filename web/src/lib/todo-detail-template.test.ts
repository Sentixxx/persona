import { describe, expect, it } from "vitest";
import type { Todo } from "./todos";
import type { Session } from "./types";
import {
  classifyTodoDetailTemplate,
  firstSafePrUrl,
  resolveWorkGoalActions,
  safeDetailHttpUrl,
} from "./todo-detail-template";

const baseTodo = (patch: Partial<Todo> = {}): Todo => ({
  id: "t1",
  title: "Sample item",
  created_at: "2026-11-24T10:00:00Z",
  updated_at: "2026-11-24T10:00:00Z",
  ...patch,
});

const makeSession = (patch: Partial<Session> & { machine_id: string; session_id: string }): Session => ({
  agent: "claude",
  title: "Agent",
  cwd: "/repo",
  status: "active",
  state: "working",
  updated_at: "2026-11-24T11:00:00Z",
  ...patch,
});

describe("classifyTodoDetailTemplate", () => {
  it.each(["personal", "quick", "concern"] as const)("keeps explicit %s items personal even with execution signals", (item_type) => {
    const todo = baseTodo({ item_type, origin: "conv-1", plan_id: "plan-1", audience: "autonomous" });
    expect(classifyTodoDetailTemplate(todo)).toBe("personal");
  });

  it.each(["task", "goal"] as const)("uses the work template for an explicit %s without execution signals", (item_type) => {
    expect(classifyTodoDetailTemplate(baseTodo({ item_type, audience: "human" }))).toBe("work_goal");
  });

  it("uses structural signals for an unfamiliar item type", () => {
    expect(classifyTodoDetailTemplate(baseTodo({ item_type: "future" as Todo["item_type"] }))).toBe("personal");
    expect(classifyTodoDetailTemplate(baseTodo({ item_type: "future" as Todo["item_type"], origin: "conv-1" }))).toBe("work_goal");
  });

  it("keeps a legacy personal item personal when it has a PR or other personal planning fields", () => {
    const todo = baseTodo({ audience: "human", due_date: "2026-12-01", pr_url: "https://github.com/org/repo/pull/1",
      origin: "conv-1", direction_id: "dir-1", part_of: "goal-1" });
    expect(classifyTodoDetailTemplate(baseTodo())).toBe("personal");
    expect(classifyTodoDetailTemplate(todo)).toBe("personal");
  });

  it("retains the shared legacy Agent-task fallback", () => {
    expect(classifyTodoDetailTemplate(baseTodo({ origin: "conv-1" }))).toBe("work_goal");
    expect(classifyTodoDetailTemplate(baseTodo({ audience: "autonomous" }))).toBe("work_goal");
    expect(classifyTodoDetailTemplate(baseTodo({ supervision: { supervisor: "main", state: "needs_user" } }))).toBe("work_goal");
  });
});

describe("safeDetailHttpUrl & firstSafePrUrl", () => {
  it("accepts http(s) URLs and rejects unsafe schemes, credentials, and backslash confusion", () => {
    expect(safeDetailHttpUrl("https://github.com/org/repo/pull/42")).toBe("https://github.com/org/repo/pull/42");
    expect(safeDetailHttpUrl("http://example.com/pr/1")).toBe("http://example.com/pr/1");
    expect(safeDetailHttpUrl("javascript:alert(1)")).toBeUndefined();
    expect(safeDetailHttpUrl("data:text/html,hi")).toBeUndefined();
    expect(safeDetailHttpUrl("ftp://example.com/file")).toBeUndefined();
    expect(safeDetailHttpUrl("not a url")).toBeUndefined();
    expect(safeDetailHttpUrl("https://user:pass@example.com/org/repo/pull/42")).toBeUndefined();
    expect(safeDetailHttpUrl("https://evil.example\\@example.com/org/repo/pull/42")).toBeUndefined();
    expect(safeDetailHttpUrl("https:/org/repo/pull/42")).toBeUndefined();
    expect(safeDetailHttpUrl("https://example.com/a b")).toBeUndefined();
  });

  it("extracts the first safe PR URL across pr_status, pr_url, other_prs, and prs", () => {
    expect(
      firstSafePrUrl(
        baseTodo({
          pr_url: "javascript:alert(1)",
          other_prs: [
            {
              url: "https://github.com/org/repo/pull/9",
              state: "open",
              draft: false,
              review: "pending",
              checks: "pending",
              conflicts: false,
              checked_at: "2026-11-24T11:00:00Z",
            },
          ],
        }),
      ),
    ).toBe("https://github.com/org/repo/pull/9");
  });
});

describe("resolveWorkGoalActions", () => {
  it("opens unread before seen, breaking ties in link order and ignoring dismissed links", () => {
    const agents = ["dismissed", "seen", "first", "recent"].map((session_id) => ({
      session_id, machine_id: "m1", linked_at: "2026-11-24T10:00:00Z",
      dismissed_at: session_id === "dismissed" ? "2026-11-24T10:02:00Z" : undefined,
    }));
    const sessions = agents.map((agent, index) => makeSession({
      ...agent, state: index === 0 ? "needs_you" : index === 1 ? "idle" : "unread",
      updated_at: `2026-11-24T10:0${index}:00Z`,
    }));
    expect(resolveWorkGoalActions(baseTodo({ agents }), sessions).activeAgent?.sessionId).toBe("first");
    expect(resolveWorkGoalActions(baseTodo({ agents }), sessions.slice(0, 2)).activeAgent?.sessionId).toBe("seen");
    expect(resolveWorkGoalActions(baseTodo({ agents, done_at: "2026-11-24T11:00:00Z" }), sessions).activeAgent).toBeUndefined();
  });

  it("keeps hand_over as primary when there is no active agent", () => {
    const res = resolveWorkGoalActions(baseTodo(), []);
    expect(res).toEqual({
      primaryAction: "hand_over",
      handOverTone: "accent",
      handOverMode: "hand_over",
    });
  });

  it("ignores released, failed-start, and offline agents", () => {
    const todo = baseTodo({
      agents: [
        { machine_id: "m1", session_id: "s-released", linked_at: "2026-11-24T10:00:00Z", released_at: "2026-11-24T10:30:00Z" },
        { machine_id: "m1", session_id: "s-failed", linked_at: "2026-11-24T10:00:00Z", start_error: "boom" },
        { machine_id: "m1", session_id: "s-offline", linked_at: "2026-11-24T10:00:00Z" },
      ],
    });
    const sessions: Session[] = [
      makeSession({ machine_id: "m1", session_id: "s-released", state: "working" }),
      makeSession({ machine_id: "m1", session_id: "s-offline", state: "offline" }),
    ];
    expect(resolveWorkGoalActions(todo, sessions).primaryAction).toBe("hand_over");
  });

  it("prioritizes needs_you over working over idle and demotes Hand to Agent to Add Agent", () => {
    const todo = baseTodo({
      pr_url: "https://github.com/org/repo/pull/77",
      agents: [
        { machine_id: "m1", session_id: "s-idle", linked_at: "2026-11-24T10:00:00Z" },
        { machine_id: "m1", session_id: "s-work", linked_at: "2026-11-24T10:10:00Z" },
        { machine_id: "m2", session_id: "s-ask", linked_at: "2026-11-24T10:20:00Z" },
      ],
    });
    const sessions: Session[] = [
      makeSession({ machine_id: "m1", session_id: "s-idle", state: "idle", title: "Idle worker" }),
      makeSession({ machine_id: "m1", session_id: "s-work", state: "working", title: "Working worker" }),
      makeSession({ machine_id: "m2", session_id: "s-ask", state: "needs_you", title: "Needs you worker" }),
    ];
    const res = resolveWorkGoalActions(todo, sessions);
    expect(res).toEqual({
      primaryAction: "open_agent",
      activeAgent: {
        machineId: "m2",
        sessionId: "s-ask",
        title: "Needs you worker",
        state: "needs_you",
      },
      prUrl: "https://github.com/org/repo/pull/77",
      handOverTone: "secondary",
      handOverMode: "add_agent",
    });
  });

  it("falls back to working agent when none needs_you", () => {
    const todo = baseTodo({
      agents: [
        { machine_id: "m1", session_id: "s-idle", linked_at: "2026-11-24T10:00:00Z" },
        { machine_id: "m1", session_id: "s-work", linked_at: "2026-11-24T10:10:00Z" },
      ],
    });
    const sessions: Session[] = [
      makeSession({ machine_id: "m1", session_id: "s-idle", state: "idle" }),
      makeSession({ machine_id: "m1", session_id: "s-work", state: "working", title: "Active coder" }),
    ];
    const res = resolveWorkGoalActions(todo, sessions);
    expect(res.primaryAction).toBe("open_agent");
    expect(res.activeAgent?.sessionId).toBe("s-work");
    expect(res.handOverMode).toBe("add_agent");
    expect(res.handOverTone).toBe("secondary");
  });
});
