// Sessions feature module: plugs into Persona Core's shell via ModuleDescriptor with zero Core edits.
// Contributes /session-tree (multi-level nested routing over homogeneous Sessions), a top-level sidebar entry,
// and a chat.bar breadcrumb slot inside Assistant/Agent chats.
import type { ModuleDescriptor } from "../../core/module-host";

export const sessionTree: ModuleDescriptor = {
  id: "session-tree",
  title: () => "Sessions",
  description: () => "Homogeneous multi-level Sessions with recursive Multica boards, isolated worktrees, and monotonic policy gates.",
  routes: [{ base: "session-tree", title: () => "Sessions" }],
  navItems: [
    {
      key: "session-tree",
      path: "/session-tree",
      icon: "workflow",
      label: () => "Sessions",
      short: () => "Sessions",
      color: "blue",
      after: "top",
    },
  ],
  chatSlots: ["chat.bar"],
  load: () => import("./session-tree-code").then((m) => m.code),
};
