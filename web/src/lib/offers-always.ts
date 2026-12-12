import type { Interaction } from "./types";

export type AlwaysCard = Pick<
  Interaction,
  "agent" | "tool_name" | "tool_title" | "tool_name_title" | "always_label" | "always_keys" | "always_honored" | "sender_options"
>;

/** Whether a permission card offers "Always allow": as the manager says when it does (always_honored, #3590: its own
 *  cards keep nothing), else Claude's, and another agent's (Codex, an agent runtime) only when it says what always
 *  allows. Cards with manager-prepared sender choices never offer Always allow. */
export function offersAlways(ix: AlwaysCard): boolean {
  if (ix.sender_options?.length) return false;
  if (ix.always_honored !== undefined) return ix.always_honored;
  return !ix.agent || ix.agent === "claude" || !!ix.always_label;
}
