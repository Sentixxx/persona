import type { ModuleCode, ModulePageProps } from "../../core/module-host";
import { ProjectsStudioWorkspace } from "./ProjectsStudioWorkspace";

function ProjectsPage(props: ModulePageProps) {
  return <ProjectsStudioWorkspace {...props} />;
}

export const code: ModuleCode = {
  Page: ProjectsPage,
};
