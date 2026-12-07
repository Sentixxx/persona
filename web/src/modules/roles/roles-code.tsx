import type { ModuleCode, ModulePageProps, ProjectDetailSlotProps } from "../../core/module-host";
import { RolesPage } from "./RolesPage";
import { ScopeRolesPanel } from "./ScopeRolesPanel";

function RolesModulePage({ onToggleSidebar }: ModulePageProps) {
  return <RolesPage onToggleSidebar={onToggleSidebar ?? (() => {})} />;
}

function ProjectRoles({ projectId, projectName, projectNodeKey }: ProjectDetailSlotProps) {
  return <ScopeRolesPanel key={projectId} scopeKind="project" scopeID={projectId} rootAnchor={projectNodeKey ? projectName : undefined} />;
}

export const code: ModuleCode = {
  Page: RolesModulePage,
  projectDetail: { "project-detail:after-leader": ProjectRoles },
};
