// "Ask on the side…" (#19005; docs/web/web.md "Side sessions"): a side chat of an Agent session, the way the Claude app's
// side chat works. The hub's node forks the session (or starts one of the same agent in its folder with a record of its
// conversation), sends the question there and folds the new session under this one as a side; the chat shows it in its
// Side sessions panel (lib/side-panel.ts). The session itself is left alone, a turn it is running included.
import { api, sessionPath } from "./api";
import { hubHas } from "./store";
import type { Session } from "./types";

/** The hub takes `side` on POST …/fork (server/internal/proto/features_session_side.go). */
export const SIDE_CHAT_FEATURE = "session_side";

/** Whether the chat of `s` offers "Ask on the side…": an Agent session (no Assistant chat, no subagent), listed and not
 *  archived or still starting, on a hub that has the feature. The node may still refuse (an older node: 409
 *  side_unsupported), which the dialog says. */
export function canAskOnTheSide(s: Session | undefined, features: string[]): boolean {
  if (!s || !hubHas(features, SIDE_CHAT_FEATURE)) return false;
  return !s.assistant && !s.is_subagent && !s.archived && !s.starting && !s.session_id.includes("@");
}

/** The longest question the node takes, in characters (node/fork_side.go sideTextCap). */
export const SIDE_TEXT_MAX = 32000;

export interface SideChatResult {
  session_id: string;
  /** The side was made but its question did not go in (node/fork_side.go sideResult). */
  send_error?: string;
}

/** Opens a side chat of `s` with `text` as its question; `lang` is the interface language the note's title is in. */
export function askOnTheSide(s: Session, text: string, lang: string): Promise<SideChatResult> {
  const id = typeof crypto !== "undefined" && "randomUUID" in crypto ? crypto.randomUUID() : `side-${Date.now()}`;
  return api<SideChatResult>(`${sessionPath(s.machine_id, s.session_id)}/fork`, {
    method: "POST",
    json: { side: true, text: text.trim(), lang, client_msg_id: id },
  });
}

/** The row whose Side sessions panel the new side shows in: the one this session folds under, else itself. */
export function sideParentOf(s: Session): string {
  return s.folded_under || s.session_id;
}
