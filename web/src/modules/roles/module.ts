// Roles feature module: plugs into Persona Core's shell via ModuleDescriptor.
// Contributes /roles (global roles and a scope switcher), the Roles sidebar item, and a roles section on each
// project's detail page (the Project Detail `project-detail:after-leader` slot).
import { moduleFeature, type ModuleDescriptor } from "../../core/module-host";
import { byLanguage, t, type CatalogModule } from "../../i18n";

export const rolesModule: ModuleDescriptor = {
  id: "roles",
  feature: moduleFeature("roles"),
  title: () => t("sidebar.nav_roles"),
  description: () => t("sidebar.nav_roles_hint"),
  routes: [{ base: "roles", title: () => t("app.title_roles") }],
  navItems: [
    {
      key: "roles",
      path: "/roles",
      icon: "users",
      label: () => t("sidebar.nav_roles"),
      short: () => t("sidebar.nav_roles_short"),
      color: "teal",
      after: "projects",
    },
  ],
  projectDetailSlots: ["project-detail:after-leader"],
  i18nNamespaces: ["roles"],
  locales: byLanguage(import.meta.glob<CatalogModule>("../../i18n/locales/*/_meta.json", { query: "?catalog=module-roles" })),
  load: () => import("./roles-code").then((m) => m.code),
};
