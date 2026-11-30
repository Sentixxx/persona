// Core Projects feature module: cross-machine directory groups (primary + secondary dirs)
// with orthogonal linkage to homogeneous Sessions.
import { currentLanguage } from "../../i18n";
import type { ModuleDescriptor } from "../../core/module-host";

const zh = () => currentLanguage() !== "en";

export const projectsModule: ModuleDescriptor = {
  id: "projects",
  title: () => (zh() ? "项目" : "Projects"),
  description: () =>
    zh()
      ? "管理跨机器主/副目录工作区组，并与项目级和独立会话灵活联动。"
      : "Manage cross-machine primary/secondary directory groups linked orthogonally to Sessions.",
  routes: [{ base: "projects", title: () => (zh() ? "项目" : "Projects") }],
  navItems: [
    {
      key: "projects",
      path: "/projects",
      icon: "folder",
      label: () => (zh() ? "项目" : "Projects"),
      short: () => (zh() ? "项目" : "Projects"),
      color: "blue",
      after: "top",
    },
  ],
  load: () => import("./projects-code").then((m) => m.code),
};
