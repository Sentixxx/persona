// Shared navigation tabs and display helpers for the lazy Projects chunk (Projects | Rules).
import type React from "react";
import { t } from "../../i18n";
import { BASE, stripBase } from "../../lib/base";
import { machineWithHub } from "../../lib/mesh";
import type { ProjectRule, ProjectRuleWarning, ProjectSubjectKind } from "../../lib/projects";
import { href, navigate, onLinkClick } from "../../lib/router";
import type { Machine } from "../../lib/types";
import { cx } from "../../ui/atoms";

export interface RulesRouteState {
  editRuleId?: string;
  addForProjectId?: string;
}

export const PROJECTS_ROUTE = { name: "module" as const, module: "projects", base: "projects", path: [] as string[] };
export const projectRoute = (id?: string) => ({
  name: "module" as const,
  module: "projects",
  base: "projects",
  path: id ? [id] : ([] as string[]),
});
export const RULES_PATH = "/projects/rules";

export function rulesHref(): string {
  return `${BASE}${RULES_PATH}`;
}

export function navigateToRules(state?: RulesRouteState) {
  navigate(RULES_PATH, false, state ? { ...state } : null);
}

export function onRulesLinkClick(e: React.MouseEvent, state?: RulesRouteState) {
  if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
  e.preventDefault();
  navigateToRules(state);
}

/** True when the Projects route refers to the global Rules tab (`/projects/rules`), not a project slug `/project/rules`. */
export function isRulesRoute(id?: string): boolean {
  if (id !== "rules") return false;
  if (typeof location === "undefined") return true;
  return !stripBase(location.pathname).startsWith("/project/");
}

export function subjectKindLabel(kind: ProjectSubjectKind | string): string {
  switch (kind) {
    case "session":
      return t("projects.tab_sessions");
    case "todo":
      return t("projects.tab_todos");
    case "inbox_item":
      return t("projects.tab_inbox");
    default:
      return kind;
  }
}

export function conditionNameLabel(name: string): string {
  switch (name) {
    case "folders":
      return t("projects.cond_name_folders");
    case "repos":
      return t("projects.cond_name_repos");
    case "keywords":
      return t("projects.cond_name_keywords");
    case "channels":
      return t("projects.cond_name_channels");
    default:
      return name;
  }
}

/** Formats a conflict warning with the shadowing rule's 1-based list number when known. */
export function formatRuleWarning(warning: ProjectRuleWarning, rules: readonly ProjectRule[]): string {
  if (warning.reason === "shadowed" && warning.shadowed_by) {
    const idx = rules.findIndex((r) => r.id === warning.shadowed_by);
    if (idx >= 0) return t("projects.rules_warning_shadowed", { number: idx + 1 });
  }
  if (warning.reason === "inactive_target") {
    return t("projects.rules_warning_inactive_target");
  }
  return warning.message || warning.reason;
}

export function resolveMachineLabel(machineId: string, machines: readonly Machine[]): string {
  return machineWithHub(machineId, machines as Machine[]) || machineId;
}

/** Top-level Projects / Rules navigation bar shared by ProjectsListView and ProjectRulesView. */
export function ProjectsTopTabs({ active }: { active: "projects" | "rules" }) {
  return (
    <nav aria-label={t("projects.nav_tabs_aria")} className="shrink-0 border-b border-line bg-page">
      <div className="mx-auto flex max-w-[820px] gap-1 px-4 sm:px-6">
        <a
          href={href(PROJECTS_ROUTE)}
          onClick={(e) => onLinkClick(e, PROJECTS_ROUTE)}
          aria-current={active === "projects" ? "page" : undefined}
          data-projects-tab="projects"
          className={cx(
            "touch-hit relative inline-flex h-10 items-center whitespace-nowrap px-3 text-[13px] font-medium transition-colors",
            active === "projects" ? "text-ink" : "text-ink-3 hover:text-ink-2",
          )}
        >
          <span>{t("projects.tab_projects")}</span>
          {active === "projects" && (
            <span aria-hidden className="absolute right-2 bottom-0 left-2 h-[2px] rounded-full bg-accent" />
          )}
        </a>
        <a
          href={rulesHref()}
          onClick={(e) => onRulesLinkClick(e)}
          aria-current={active === "rules" ? "page" : undefined}
          data-projects-tab="rules"
          className={cx(
            "touch-hit relative inline-flex h-10 items-center whitespace-nowrap px-3 text-[13px] font-medium transition-colors",
            active === "rules" ? "text-ink" : "text-ink-3 hover:text-ink-2",
          )}
        >
          <span>{t("projects.tab_rules")}</span>
          {active === "rules" && (
            <span aria-hidden className="absolute right-2 bottom-0 left-2 h-[2px] rounded-full bg-accent" />
          )}
        </a>
      </div>
    </nav>
  );
}
