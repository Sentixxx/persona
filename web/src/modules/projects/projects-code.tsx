import type { ModuleCode, ModulePageProps } from "../../core/module-host";
import { ProjectsPage } from "./ProjectsPage";

function ProjectsModulePage({ path, onToggleSidebar }: ModulePageProps) {
  return <ProjectsPage id={path[0]} onToggleSidebar={onToggleSidebar ?? (() => {})} />;
}

export const code: ModuleCode = {
  Page: ProjectsModulePage,
};
