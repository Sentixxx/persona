// The side panel's Inbox chat (views/inbox/chat-panel.ts): the item's conversation as LarkThread draws it under the
// panel's header, its requests naming the item's manager. Its own chunk, loaded when a chat item opens it.
import { t } from "../../i18n";
import { ItemManager } from "../../lib/manager-choice";
import { PanelHeader } from "../../ui/PanelHeader";
import { useInboxChat } from "./chat-panel";
import { LarkThread } from "./LarkThread";

export function InboxChatPanel({ chatKey, onClose }: { chatKey: string; onClose: () => void }) {
  const shown = useInboxChat(chatKey);
  return (
    <div className="flex h-full min-h-0 flex-col">
      <PanelHeader icon="chat" title={shown?.chat.title || t("sidepanel.inbox_chat")} onClose={onClose} />
      {shown ? (
        <ItemManager.Provider value={shown.chat.manager}>
          <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
            <LarkThread chat={shown.chat} pinsOpen={shown.pins} onPinsOpen={shown.onPins} />
          </div>
        </ItemManager.Provider>
      ) : null}
    </div>
  );
}
