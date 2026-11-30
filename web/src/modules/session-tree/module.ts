// Session Tree feature module: plugs into Persona Core's shell via ModuleDescriptor with zero Core edits.
// Contributes /session-tree, a sidebar navigation entry after To-dos, and a chat.bar slot in Assistant/Agent chats.
import type { ModuleDescriptor } from "../../core/module-host";

export const sessionTree: ModuleDescriptor = {
  id: "session-tree",
  title: () => "Session Tree",
  description: () => "Arbitrary-depth hierarchical Session workspace with isolated worktrees and monotonic policy gates.",
  routes: [{ base: "session-tree", title: () => "Session Tree" }],
  navItems: [
    {
      key: "session-tree",
      path: "/session-tree",
      icon: "workflow",
      label: () => "Session Tree",
      short: () => "Tree",
      color: "blue",
      after: "todos",
    },
  ],
  chatSlots: ["chat.bar"],
  load: () => import("./session-tree-code").then((m) => m.code),
};
