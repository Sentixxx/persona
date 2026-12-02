// Which agents' messages continue a group and which start one after another agent's (lib/message-groups.ts). ChatView
// provides the marks for its lines; PeerMessage and SourceMessage read their own by message id. The default is no
// marks, so a message drawn anywhere else (an earlier stretch, a panel) keeps its header.
import { createContext, useContext } from "react";
import type { MessageGroup } from "../../lib/message-groups";
import { t } from "../../i18n";

export const MessageGroupContext = createContext<ReadonlyMap<string, MessageGroup>>(new Map());

export function useMessageGroup(id: string): MessageGroup | undefined {
  return useContext(MessageGroupContext).get(id);
}

/** The subtle line where one agent's run of messages follows another's. */
export function GroupSeparator() {
  return <hr data-group-separator aria-label={t("chat-messages.group_separator")} className="mx-0 my-0.5 h-0 w-full border-0 border-t border-line" />;
}
