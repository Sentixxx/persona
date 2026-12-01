// Sessions feature module: plugs into Persona Core's shell via ModuleDescriptor with zero Core edits.
// Contributes /session-tree (multi-level nested routing over homogeneous Sessions), a top-level sidebar entry,
// and a chat.bar breadcrumb slot inside Assistant/Agent chats.
import { byLanguage, t, type CatalogModule } from "../../i18n";
import type { ModuleDescriptor } from "../../core/module-host";

export const sessionTree: ModuleDescriptor = {
  id: "session-tree",
  title: () => t("sidebar.module_session_tree"),
  description: () => t("sidebar.module_session_tree_hint"),
  routes: [{ base: "session-tree", title: () => t("sidebar.module_session_tree") }],
  navItems: [
    {
      key: "session-tree",
      path: "/session-tree",
      icon: "workflow",
      label: () => t("sidebar.module_session_tree"),
      short: () => t("sidebar.module_session_tree"),
      color: "blue",
      after: "top",
    },
  ],
  chatSlots: ["chat.bar"],
  i18nNamespaces: ["session-tree"],
  locales: byLanguage(import.meta.glob<CatalogModule>("../../i18n/locales/*/_meta.json", { query: "?catalog=module-session-tree" })),
  load: () => import("./session-tree-code").then((m) => m.code),
};
