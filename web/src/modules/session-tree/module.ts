// Sessions feature module: plugs into Persona Core's shell via ModuleDescriptor with zero Core edits.
// Contributes /session-tree (multi-level nested routing over homogeneous Sessions), a top-level sidebar entry,
// and a chat.bar breadcrumb slot inside Assistant/Agent chats.
import { currentLanguage } from "../../i18n";
import type { ModuleDescriptor } from "../../core/module-host";

const zh = () => currentLanguage() !== "en";

export const sessionTree: ModuleDescriptor = {
  id: "session-tree",
  title: () => (zh() ? "会话" : "Sessions"),
  description: () =>
    zh()
      ? "同构多级会话与递归 Multica 看板，支持隔离工作树与单调能力门禁。"
      : "Homogeneous multi-level Sessions with recursive Multica boards, isolated worktrees, and monotonic policy gates.",
  routes: [{ base: "session-tree", title: () => (zh() ? "会话" : "Sessions") }],
  navItems: [
    {
      key: "session-tree",
      path: "/session-tree",
      icon: "workflow",
      label: () => (zh() ? "会话" : "Sessions"),
      short: () => (zh() ? "会话" : "Sessions"),
      color: "blue",
      after: "top",
    },
  ],
  chatSlots: ["chat.bar"],
  load: () => import("./session-tree-code").then((m) => m.code),
};
