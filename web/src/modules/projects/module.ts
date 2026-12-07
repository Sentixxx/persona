// Projects feature module: plugs into Persona Core's shell via ModuleDescriptor.
// Contributes /projects (and /project/:id alias) and the Projects primary sidebar item.
import { moduleFeature, type ModuleDescriptor } from "../../core/module-host";
import { byLanguage, currentLanguage, t, type CatalogModule } from "../../i18n";

const zh = () => currentLanguage() !== "en";

export const projectsModule: ModuleDescriptor = {
  id: "projects",
  feature: moduleFeature("projects"),
  title: () => t("sidebar.nav_projects"),
  description: () =>
    zh()
      ? "管理项目、成员归属、待整理项及自动分拣规则。" // i18n-ignore
      : "Manage projects, member assignments, unsorted items, and automatic routing rules.",
  routes: [
    {
      base: "projects",
      aliases: [["project"]],
      title: () => t("app.title_projects"),
    },
  ],
  navItems: [
    {
      key: "projects",
      path: "/projects",
      icon: "folder",
      label: () => t("sidebar.nav_projects"),
      short: () => t("sidebar.nav_projects_short"),
      color: "purple",
      after: "todos",
    },
  ],
  i18nNamespaces: ["projects"],
  locales: byLanguage(import.meta.glob<CatalogModule>("../../i18n/locales/*/_meta.json", { query: "?catalog=module-projects" })),
  load: () => import("./projects-code").then((m) => m.code),
};
