import type { ChatPageProps, ModuleCode, ModulePageProps } from "../../core/module-host";
import { SessionTreeChatBar } from "./ChatBar";
import { SessionTreeWorkspace } from "./SessionTreeWorkspace";

function SessionTreePage(props: ModulePageProps) {
  return <SessionTreeWorkspace {...props} />;
}

function SessionTreeChatBoard({ mid, sid, onOpenChat }: ChatPageProps & { onOpenChat: () => void }) {
  return <SessionTreeWorkspace path={[]} embeddedSession={{ mid, sid, onOpenChat }} />;
}

export const code: ModuleCode = {
  Page: SessionTreePage,
  chat: {
    "chat.bar": SessionTreeChatBar,
    "chat.board": SessionTreeChatBoard,
  },
};
