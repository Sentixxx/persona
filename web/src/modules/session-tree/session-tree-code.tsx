import type { ModuleCode, ModulePageProps } from "../../core/module-host";
import { SessionTreeChatBar } from "./ChatBar";
import { SessionTreeWorkspace } from "./SessionTreeWorkspace";

function SessionTreePage(props: ModulePageProps) {
  return <SessionTreeWorkspace {...props} />;
}

export const code: ModuleCode = {
  Page: SessionTreePage,
  chat: {
    "chat.bar": SessionTreeChatBar,
  },
};
