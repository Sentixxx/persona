// Dual-template classification & action resolution for Web TodoDetail under todos_v2 (#14777, #14851).
// Pure logic module: decides whether a to-do uses the lightweight "personal" template or the
// action-driven "work_goal" template and resolves the primary CTA when an active Agent is running.
// All right-pane sections remain expanded by default under todos_v2 (#14851).

import { safeWebURL } from "./format";
import { isAgentTask } from "./todo-list-filter";
import { makeSessionLookup, todoAgentState, type SessionLookup, type Todo, type TodoAgent } from "./todos";
import type { AgentState, Session } from "./types";

export type TodoDetailTemplate = "personal" | "work_goal";

/** Extended to-do shape supporting an optional PR array. */
export type TodoDetailInput = Todo & {
  prs?: readonly (string | { url?: string | null })[];
};

export interface ActiveAgentTarget {
  machineId: string;
  sessionId: string;
  title?: string;
  state: AgentState;
}

export interface WorkGoalActions {
  primaryAction: "open_agent" | "hand_over";
  activeAgent?: ActiveAgentTarget;
  prUrl?: string;
  handOverTone: "accent" | "secondary";
  handOverMode: "hand_over" | "add_agent";
}

/** Returns a validated credential-free http(s) URL string, or undefined for missing or unsafe URLs. */
export function safeDetailHttpUrl(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  const trimmed = raw.trim();
  if (!trimmed || /\s/.test(trimmed)) return undefined;
  return safeWebURL(trimmed);
}

/** Extracts the first safe http(s) PR URL associated with a to-do, if any. */
export function firstSafePrUrl(todo: TodoDetailInput): string | undefined {
  const candidates: unknown[] = [todo.pr_status?.url, todo.pr_url];
  if (Array.isArray(todo.other_prs)) {
    for (const pr of todo.other_prs) candidates.push(pr?.url);
  }
  if (Array.isArray(todo.prs)) {
    for (const pr of todo.prs) {
      candidates.push(typeof pr === "string" ? pr : pr?.url);
    }
  }
  for (const raw of candidates) {
    const safe = safeDetailHttpUrl(raw);
    if (safe) return safe;
  }
  return undefined;
}

/** The detail and its type switcher share the server's classification and the old-hub fallback. */
export function classifyTodoDetailTemplate(todo: Todo): TodoDetailTemplate {
  return isAgentTask(todo) ? "work_goal" : "personal";
}

export function linkedAgentStatus(agent: TodoAgent, session: Session | undefined, lookup: SessionLookup | undefined, done: boolean) {
  const current = todoAgentState(agent, session, lookup);
  const state: AgentState = current !== "offline" ? current : session?.starting ? "working" : session ? "offline" : "unknown";
  const running = state === "working" || state === "needs_you";
  const active = !agent.released_at && !agent.dismissed_at && Boolean(agent.start_error || running || (!done && state !== "offline"));
  return { state, active };
}

function agentPriorityRank(state: AgentState, session: Session): number {
  if (state === "needs_you") return 0;
  if (state === "working" || session.starting) return 1;
  if (state === "unread") return 2;
  return 3;
}

function bestActiveAgent(
  agents: readonly NonNullable<Todo["agents"]>[number][] | undefined,
  lookup: SessionLookup | undefined,
  done = false,
): ActiveAgentTarget | undefined {
  let best: { target: ActiveAgentTarget; rank: number } | undefined;

  for (const agent of agents ?? []) {
    const session = lookup?.(agent.machine_id, agent.session_id);
    if (!session || agent.start_error) continue;
    const { state, active } = linkedAgentStatus(agent, session, lookup, done);
    if (!active) continue;

    const rank = agentPriorityRank(state, session);
    if (!best || rank < best.rank) {
      best = {
        rank,
        target: {
          machineId: agent.machine_id,
          sessionId: agent.session_id,
          title: session.title || agent.title,
          state,
        },
      };
    }
  }
  return best?.target;
}

/**
 * Resolves the primary and secondary actions for a work-goal detail view.
 * - Prefers an active, unreleased linked Agent session (`needs_you` > `working` > `unread` > live session),
 *   falling back to active agents on open `part_of` subtasks so a parent goal does not invite duplicate dispatches.
 * - When an active Agent exists, promotes `"open_agent"` to the primary CTA and demotes Hand-to-Agent
 *   to secondary `"add_agent"` to prevent accidental duplicate dispatches.
 * - Extracts the first safe `http(s)` PR link for a parallel quick-open action.
 */
export function resolveWorkGoalActions(
  todo: TodoDetailInput,
  sessions?: readonly Session[] | SessionLookup,
  childTodos?: readonly Todo[],
): WorkGoalActions {
  const prUrl = firstSafePrUrl(todo);
  const lookup: SessionLookup | undefined =
    typeof sessions === "function"
      ? sessions
      : Array.isArray(sessions)
        ? makeSessionLookup([...sessions])
        : undefined;

  const direct = bestActiveAgent(todo.agents, lookup, Boolean(todo.done_at));
  const childAgents = !direct && childTodos?.length
    ? childTodos.flatMap((child) => (child.done_at || child.cancelled_at ? [] : child.agents ?? []))
    : undefined;
  const activeAgent = direct ?? bestActiveAgent(childAgents, lookup);

  if (activeAgent) {
    return {
      primaryAction: "open_agent",
      activeAgent,
      ...(prUrl ? { prUrl } : {}),
      handOverTone: "secondary",
      handOverMode: "add_agent",
    };
  }

  const hasActiveSubtasks =
    (todo.child_summary?.working ?? 0) > 0 ||
    ((todo.view?.steps?.total ?? 0) > 0 && (todo.view?.phase === "working" || todo.view?.phase === "waiting"));
  if (hasActiveSubtasks) {
    return {
      primaryAction: "hand_over",
      ...(prUrl ? { prUrl } : {}),
      handOverTone: "secondary",
      handOverMode: "add_agent",
    };
  }

  return {
    primaryAction: "hand_over",
    ...(prUrl ? { prUrl } : {}),
    handOverTone: "accent",
    handOverMode: "hand_over",
  };
}
