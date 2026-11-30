import type { ModuleCode, ModulePageProps } from "../../core/module-host";
import { SessionTreeChatBar } from "./ChatBar";
import { SessionTreeWorkspace } from "./SessionTreeWorkspace";

function SessionTreePage({ onToggleSidebar }: ModulePageProps) {
  return <SessionTreeWorkspace defaultMode="hub" onToggleSidebar={onToggleSidebar} />;
}

export const code: ModuleCode = {
  Page: SessionTreePage,
  chat: {
    "chat.bar": SessionTreeChatBar,
  },
};
