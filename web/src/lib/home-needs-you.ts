import { decisionDismissed, reviewState } from "./supervision";
import { byTime } from "./times";
import { isCancelled, openAsk, type Todo } from "./todos";

/** Open cross-direction to-do decisions waiting on the owner (`needs_user` / decide / cannot), longest waiting first. */
export function homeNeedsYouDecisions(todos: readonly Todo[]): Todo[] {
  const since = (t: Todo) => openAsk(t)?.asked_at || t.supervision?.reviews?.at(-1)?.at || t.updated_at || t.created_at;
  return todos
    .filter((t) => {
      if (t.done_at || isCancelled(t) || decisionDismissed(t)) return false;
      const a = openAsk(t);
      if (a?.for_briefing) return false;
      const ok = reviewState(t) === "needs_user" || a?.outcome === "decide" || a?.outcome === "cannot";
      const v = t.view;
      return v ? v.section === "needs_you" && v.reason !== "agent_asks" && (ok || v.reason === "owner_decides") : ok;
    })
    .sort((a, b) => byTime(since(a), since(b)) || a.id.localeCompare(b.id));
}
