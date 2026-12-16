// Project detail page (/project/:id) and Unsorted system page (/project/unsorted).
// Shows project metadata (name, status, scope, bound manager header), targeting rules, the Directions board
// (ProjectDirectionsBoard, the default tab), tabbed members (Sessions / To-dos / Inbox), and per-row "Move to…" filing via PUT /api/v1/projects/assignments.
import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { ProjectDetailSlots } from "../../core/ProjectDetailSlots";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { reloadInbox, useInbox } from "../../lib/inbox";
import { otherManager, sameManager, useShownManager } from "../../lib/manager-choice";
import type { SessionTreeListResponse, SessionTreeView } from "../../lib/session-tree-wire";
import {
  archiveProject,
  assignProject,
  extractOpenedManager,
  formatRuleSummary,
  getProject,
  listProjectMembers,
  listProjectRuleConflicts,
  listProjectRules,
  listProjects,
  listUnsortedAssignments,
  resolveProjectSuggestion,
  openProjectManager,
  projectManagerRoute,
  rulesForProject,
  updateProject,
  updateUnsortedLeaderSettings,
  type LeaderSettings,
  type ProjectAssignment,
  type ProjectManager,
  type UnsortedLeader,
  type ProjectRecord,
  type ProjectRule,
  type ProjectRuleWarning,
  type ProjectSubjectKind,
} from "../../lib/projects";
import { href, navigate, onLinkClick } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { Button, cx, Dialog, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ListError } from "../../ui/ListError";
import { conversationTitle } from "../../views/assistant/conversations";
import { Empty, Tag } from "../../views/assistant/parts";
import { Pill } from "../../views/settings/SettingsParts";
import { projectRoute } from "./ProjectsTabs";
import { MemberRow, type ResolvedSubject } from "./MemberRow";
import { ProjectDirectionsBoard } from "./ProjectDirectionsBoard";
import { ProjectSessionsPanel } from "./ProjectSessionsPanel";
import type { WorkspaceViewMode } from "../session-tree/SessionWorkspaceView";
import { UnsortedRows, SortAllProjectsButton } from "./UnsortedRows";
import { LeaderSettingsDialog, ProjectFormDialog } from "./ProjectFormDialog";
import { statusLabel, statusTone } from "./ProjectsListView";
import {
  formatRuleWarning,
  onRulesLinkClick,
  resolveMachineLabel,
  rulesHref,
  subjectKindLabel,
} from "./ProjectsTabs";
import { RuleFormDialog } from "./RuleFormDialog";

type MemberTab = ProjectSubjectKind;
type DetailTab = "directions" | MemberTab | "settings";
type UnsortedTab = "all" | ProjectSubjectKind;

const MEMBER_TABS: readonly MemberTab[] = ["session", "todo", "inbox_item"];
const DETAIL_TABS: readonly DetailTab[] = ["directions", "session", "todo", "inbox_item", "settings"];

function detailTabLabel(tab: DetailTab): string {
  if (tab === "directions") return t("projects.tab_directions");
  return tab === "settings" ? t("projects.tab_settings") : tabLabel(tab);
}
const UNSORTED_TABS: readonly UnsortedTab[] = ["all", "session", "todo", "inbox_item"];

interface TabPageState {
  items: ProjectAssignment[];
  nextCursor?: string;
  loaded: boolean;
  loadingMore: boolean;
}

const EMPTY_TAB: TabPageState = { items: [], loaded: false, loadingMore: false };

export interface ProjectDetailSnapshot {
  project: ProjectRecord;
  projects: ProjectRecord[];
  membersByKind: Record<MemberTab, ProjectAssignment[]>;
  resolvedMap?: Record<string, ResolvedSubject>;
  rules?: ProjectRule[];
  warnings?: ProjectRuleWarning[];
  machines?: Machine[];
}

function managerStateTone(state: string): "green" | "orange" | undefined {
  switch (state) {
    case "running":
      return "green";
    case "offline":
    case "needs_device":
      return "orange";
    default:
      return undefined;
  }
}

function managerStateDot(state: string): string {
  switch (managerStateTone(state)) {
    case "green":
      return "bg-green";
    case "orange":
      return "bg-orange";
    default:
      return "bg-ink-3/50";
  }
}

function managerStateLabel(state: string): string {
  switch (state) {
    case "running":
      return t("projects.manager_state_running");
    case "hibernated":
      return t("projects.manager_state_hibernated");
    case "not_started":
      return t("projects.manager_state_not_started");
    case "offline":
      return t("projects.manager_state_offline");
    case "needs_device":
      return t("projects.manager_state_needs_device");
    default:
      return state;
  }
}

export interface UnsortedSnapshot extends UnsortedLeader {
  projects: ProjectRecord[];
  assignments: ProjectAssignment[];
  resolvedMap?: Record<string, ResolvedSubject>;
}

function assignmentKey(a: Pick<ProjectAssignment, "subject_kind" | "subject_id">): string {
  return `${a.subject_kind}:${a.subject_id}`;
}

function tabLabel(kind: UnsortedTab): string {
  switch (kind) {
    case "all":
      return t("projects.tab_all");
    case "session":
      return t("projects.tab_sessions");
    case "todo":
      return t("projects.tab_todos");
    case "inbox_item":
      return t("projects.tab_inbox");
  }
}

function emptyMemberCopy(kind: MemberTab): { title: string; body: string } {
  switch (kind) {
    case "session":
      return { title: t("projects.empty_session_title"), body: t("projects.empty_session_body") };
    case "todo":
      return { title: t("projects.empty_todo_title"), body: t("projects.empty_todo_body") };
    case "inbox_item":
      return { title: t("projects.empty_inbox_item_title"), body: t("projects.empty_inbox_item_body") };
  }
}

function emptyUnsortedCopy(kind: UnsortedTab): { title: string; body: string } {
  switch (kind) {
    case "all":
      return { title: t("projects.unsorted_empty_title"), body: t("projects.unsorted_empty_body") };
    case "session":
      return { title: t("projects.unsorted_empty_session_title"), body: t("projects.unsorted_empty_kind_body") };
    case "todo":
      return { title: t("projects.unsorted_empty_todo_title"), body: t("projects.unsorted_empty_kind_body") };
    case "inbox_item":
      return { title: t("projects.unsorted_empty_inbox_item_title"), body: t("projects.unsorted_empty_kind_body") };
  }
}

function handleTabListKeyDown<T extends string>(
  e: KeyboardEvent<HTMLButtonElement>,
  order: readonly T[],
  current: T,
  onChange: (next: T) => void,
  idPrefix: string,
) {
  const idx = order.indexOf(current);
  if (idx < 0) return;
  let nextIdx = -1;
  if (e.key === "ArrowRight") nextIdx = (idx + 1) % order.length;
  else if (e.key === "ArrowLeft") nextIdx = (idx - 1 + order.length) % order.length;
  else if (e.key === "Home") nextIdx = 0;
  else if (e.key === "End") nextIdx = order.length - 1;
  if (nextIdx < 0) return;
  e.preventDefault();
  const next = order[nextIdx];
  onChange(next);
  document.getElementById(`${idPrefix}${next}`)?.focus();
}

export function ProjectDetailView({
  projectId,
  onToggleSidebar,
  initialData,
}: {
  projectId: string;
  onToggleSidebar: () => void;
  initialData?: ProjectDetailSnapshot;
}) {
  const [project, setProject] = useState<ProjectRecord | null>(() => initialData?.project ?? null);
  const [projects, setProjects] = useState<ProjectRecord[]>(() => initialData?.projects ?? []);
  const [allRules, setAllRules] = useState<ProjectRule[]>(() => initialData?.rules ?? []);
  const [ruleWarnings, setRuleWarnings] = useState<ProjectRuleWarning[]>(() => initialData?.warnings ?? []);
  // The directions board is the project's main view; a snapshot (screenshots) has no board to show.
  const [activeTab, setActiveTab] = useState<DetailTab>(initialData ? "session" : "directions");
  const [sessionsView, setSessionsView] = useState<WorkspaceViewMode>("tree");
  const [openingLeader, setOpeningLeader] = useState(false);
  const [tabs, setTabs] = useState<Record<MemberTab, TabPageState>>(() =>
    initialData
      ? {
          session: { items: initialData.membersByKind.session, loaded: true, loadingMore: false },
          todo: { items: initialData.membersByKind.todo, loaded: true, loadingMore: false },
          inbox_item: { items: initialData.membersByKind.inbox_item, loaded: true, loadingMore: false },
        }
      : { session: EMPTY_TAB, todo: EMPTY_TAB, inbox_item: EMPTY_TAB },
  );
  const [treeViews, setTreeViews] = useState<SessionTreeView[]>([]);
  const [dormantTreesLoaded, setDormantTreesLoaded] = useState(false);
  const [dormantTreesLoading, setDormantTreesLoading] = useState(false);
  const [dormantTreeCount, setDormantTreeCount] = useState(0);
  const [error, setError] = useState("");
  const [movingKey, setMovingKey] = useState<string | null>(null);
  const [editing, setEditing] = useState(false);
  const [addingRule, setAddingRule] = useState(false);
  const [confirmArchive, setConfirmArchive] = useState(false);
  const [archiving, setArchiving] = useState(false);
  const seq = useRef(0);

  const inboxLoaded = useInbox((s) => s.loaded);
  const conversations = useStore((s) => s.assistant?.conversations ?? []);
  const storeMachines = useStore((s) => s.machines);
  const machines = initialData?.machines ?? storeMachines;
  const manager = useShownManager();
  const ownerManager = otherManager(manager);

  useEffect(() => {
    if (!initialData && activeTab === "inbox_item" && !inboxLoaded) {
      void reloadInbox();
    }
  }, [activeTab, inboxLoaded, initialData]);

  const load = useCallback(async () => {
    if (initialData) return;
    const mine = ++seq.current;
    setError("");
    try {
      const [detail, all, sessionsPage, todosPage, inboxPage, ruleset, conflicts, treeRes] = await Promise.all([
        getProject(projectId),
        listProjects().catch(() => [] as ProjectRecord[]),
        listProjectMembers(projectId, { kind: "session", limit: 50 }),
        listProjectMembers(projectId, { kind: "todo", limit: 50 }),
        listProjectMembers(projectId, { kind: "inbox_item", limit: 50 }),
        listProjectRules().catch(() => ({ revision: 0, rules: [] as ProjectRule[] })),
        listProjectRuleConflicts().catch(() => [] as ProjectRuleWarning[]),
        api<SessionTreeListResponse>("/sessions/tree?scope=live&include_dormant=0&limit=200").catch(() => ({ trees: [] as SessionTreeView[], counts: undefined })),
      ]);
      if (mine !== seq.current) return;
      setProject(detail);
      setProjects(all);
      setAllRules(ruleset.rules);
      setRuleWarnings(conflicts);
      setTreeViews(treeRes.trees ?? []);
      setDormantTreesLoaded(false);
      setDormantTreeCount(treeRes.counts?.history ?? 0);
      setTabs({
        session: { items: sessionsPage.assignments, nextCursor: sessionsPage.next_cursor, loaded: true, loadingMore: false },
        todo: { items: todosPage.assignments, nextCursor: todosPage.next_cursor, loaded: true, loadingMore: false },
        inbox_item: { items: inboxPage.assignments, nextCursor: inboxPage.next_cursor, loaded: true, loadingMore: false },
      });
    } catch (err) {
      if (mine !== seq.current) return;
      setError(errorText(err));
    }
  }, [projectId, initialData]);

  useEffect(() => {
    void load();
  }, [load]);

  const loadDormantTrees = useCallback(async () => {
    if (dormantTreesLoaded || dormantTreesLoading || initialData) return;
    setDormantTreesLoading(true);
    try {
      const res = await api<SessionTreeListResponse>("/sessions/tree?scope=all&include_dormant=1&limit=200");
      setTreeViews(res.trees ?? []);
      setDormantTreesLoaded(true);
      setDormantTreeCount(res.counts?.history ?? 0);
    } catch {
      // Keep already-loaded live trees on transient failure.
    } finally {
      setDormantTreesLoading(false);
    }
  }, [dormantTreesLoaded, dormantTreesLoading, initialData]);

  const loadMore = async (kind: MemberTab) => {
    const state = tabs[kind];
    if (!state.nextCursor || state.loadingMore || initialData) return;
    setTabs((prev) => ({ ...prev, [kind]: { ...prev[kind], loadingMore: true } }));
    try {
      const page = await listProjectMembers(projectId, { kind, cursor: state.nextCursor, limit: 50 });
      setTabs((prev) => ({
        ...prev,
        [kind]: {
          items: [...prev[kind].items, ...page.assignments],
          nextCursor: page.next_cursor,
          loaded: true,
          loadingMore: false,
        },
      }));
    } catch (err) {
      toast(errorText(err), "error");
      setTabs((prev) => ({ ...prev, [kind]: { ...prev[kind], loadingMore: false } }));
    }
  };

  const handleMove = async (assignment: ProjectAssignment, targetProjectId: string) => {
    const key = assignmentKey(assignment);
    setMovingKey(key);
    try {
      await assignProject({
        subject_kind: assignment.subject_kind,
        subject_id: assignment.subject_id,
        project_id: targetProjectId,
      });
      setTabs((prev) => ({
        ...prev,
        [assignment.subject_kind]: {
          ...prev[assignment.subject_kind],
          items: prev[assignment.subject_kind].items.filter((x) => assignmentKey(x) !== key),
        },
      }));
      const target = projects.find((p) => p.id === targetProjectId);
      toast(
        targetProjectId
          ? t("projects.moved_to_toast", { name: target?.name ?? targetProjectId })
          : t("projects.held_out_toast"),
        "ok",
      );
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setMovingKey(null);
    }
  };

  const handleSuggestion = async (assignment: ProjectAssignment, action: "confirm" | "dismiss") => {
    const key = assignmentKey(assignment);
    setMovingKey(key);
    try {
      const updated = await resolveProjectSuggestion(assignment, action);
      setTabs((prev) => ({
        ...prev,
        [assignment.subject_kind]: {
          ...prev[assignment.subject_kind],
          items:
            action === "confirm" && updated.project_id === projectId
              ? prev[assignment.subject_kind].items.map((x) => (assignmentKey(x) === key ? updated : x))
              : prev[assignment.subject_kind].items.filter((x) => assignmentKey(x) !== key),
        },
      }));
      const target = projects.find((p) => p.id === updated.project_id);
      toast(
        action === "confirm"
          ? t("projects.moved_to_toast", { name: target?.name ?? updated.project_id })
          : t("projects.suggestion_dismissed"),
        "ok",
      );
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setMovingKey(null);
    }
  };

  const handleArchive = async () => {
    if (!project || archiving) return;
    setArchiving(true);
    try {
      const updated = await archiveProject(project.id, project.revision);
      setProject(updated);
      setProjects((prev) => prev.map((p) => (p.id === updated.id ? updated : p)));
      setConfirmArchive(false);
      toast(t("projects.archived_toast", { name: updated.name }), "ok");
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setArchiving(false);
    }
  };

  const targetingRules = useMemo(
    () => (project ? rulesForProject(allRules, project) : []),
    [allRules, project],
  );
  const warningsByRule = useMemo(() => {
    const map = new Map<string, ProjectRuleWarning[]>();
    for (const w of ruleWarnings) {
      const list = map.get(w.rule_id);
      if (list) list.push(w);
      else map.set(w.rule_id, [w]);
    }
    return map;
  }, [ruleWarnings]);
  const machineName = useCallback((id: string) => resolveMachineLabel(id, machines), [machines]);

  const masterConversation = useMemo(
    () =>
      project?.master_direction_id
        ? conversations.find((c) => c.session_id === project.master_direction_id && sameManager(c.manager, manager))
        : undefined,
    [conversations, manager, project?.master_direction_id],
  );
  const masterRoute = project?.master_direction_id
    ? { name: "persona" as const, sid: project.master_direction_id, ...(ownerManager ? { manager: ownerManager } : {}) }
    : null;
  const boundManager = project?.manager;
  const currentMemberTab = activeTab === "settings" || activeTab === "directions" ? tabs.session : tabs[activeTab];
  const backRoute = projectRoute();

  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <header className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-line px-3 sm:px-5">
        <div className="flex min-w-0 items-center gap-1.5">
          <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
          <a
            href={href(backRoute)}
            onClick={(e) => onLinkClick(e, backRoute)}
            className="touch-hit inline-flex h-8 items-center gap-1 whitespace-nowrap rounded-control px-2 text-[13px] text-ink-2 transition-colors hover:bg-hover hover:text-ink"
          >
            <Icon name="chevronLeft" size={14} />
            <span>{t("projects.title")}</span>
          </a>
          {project && (
            <>
              <span aria-hidden className="text-ink-3">/</span>
              <h1 className="min-w-0 truncate text-[14px] font-semibold text-ink">{project.name}</h1>
            </>
          )}
        </div>

        {project && (
          <div className="flex shrink-0 items-center gap-1.5">
            <Button size="sm" tone="quiet" icon="pencil" className="whitespace-nowrap" onClick={() => setEditing(true)}>
              {t("projects.edit_button")}
            </Button>
            {project.status !== "archived" && project.status !== "merged" && (
              <Button size="sm" tone="quiet" icon="archive" className="whitespace-nowrap" onClick={() => setConfirmArchive(true)}>
                {t("projects.archive_button")}
              </Button>
            )}
          </div>
        )}
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div
          className={cx(
            "mx-auto space-y-6 px-4 py-6 sm:px-6 sm:py-8",
            activeTab === "session" && sessionsView === "board" ? "max-w-[1320px]" : "max-w-[960px]",
          )}
        >
          {error && !project ? (
            <ListError text={t("projects.detail_load_failed", { error })} onRetry={() => void load()} />
          ) : !project ? (
            <div className="py-12">
              <Loading />
            </div>
          ) : (
            <>
              <section className="rounded-card bg-surface px-4 py-4 shadow-card sm:px-5 sm:py-5">
                <div className="flex flex-wrap items-start justify-between gap-x-4 gap-y-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <h2 className="min-w-0 break-words text-[20px] leading-tight font-semibold tracking-[-0.015em] text-ink">
                        {project.name}
                      </h2>
                      <Pill tone={statusTone(project.status)}>{statusLabel(project.status)}</Pill>
                    </div>
                    {project.description && (
                      <p className="mt-1.5 max-w-[62ch] text-[13px] leading-relaxed break-words text-ink-2">
                        {project.description}
                      </p>
                    )}
                  </div>
                  {boundManager && project.status === "active" && (
                    <div className="flex shrink-0 flex-wrap items-center gap-2" data-project-manager data-manager-state={boundManager.state}>
                      <span className="inline-flex h-7 max-w-[260px] items-center gap-1.5 rounded-control px-2.5 text-[12px] shadow-hairline">
                        <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", managerStateDot(boundManager.state))} />
                        <span data-project-manager-name className="truncate font-medium text-ink">
                          {boundManager.name || project.name}
                        </span>
                        <span className="shrink-0 whitespace-nowrap text-ink-3">· {managerStateLabel(boundManager.state)}</span>
                      </span>
                      {boundManager.state === "needs_device" ? (
                        <>
                          <span className="text-[12px] text-orange">{t("projects.manager_needs_device_hint")}</span>
                          <a
                            href={href({ name: "machines" })}
                            onClick={(event) => onLinkClick(event, { name: "machines" })}
                            data-project-manager-machines-link
                            className="touch-hit inline-flex items-center gap-1.5 text-[12.5px] font-medium text-accent-ink hover:underline"
                          >
                            <Icon name="machine" size={13} />
                            {t("projects.manager_choose_device")}
                          </a>
                        </>
                      ) : (
                        <Button
                          size="sm"
                          tone="secondary"
                          icon="arrowUpRight"
                          busy={openingLeader}
                          testId="project-manager-open"
                          onClick={async () => {
                            if (openingLeader) return;
                            setOpeningLeader(true);
                            try {
                              const opened = extractOpenedManager(await openProjectManager(project.id), boundManager);
                              setProject((cur) => (cur ? { ...cur, manager: opened } : cur));
                              const destination = projectManagerRoute(opened, ownerManager);
                              if (destination) navigate(destination);
                            } catch (err) {
                              toast(errorText(err), "error");
                            } finally {
                              setOpeningLeader(false);
                            }
                          }}
                        >
                          {t("projects.manager_open")}
                        </Button>
                      )}
                    </div>
                  )}
                </div>

                {!boundManager && masterRoute && (
                  <div className="mt-3 flex flex-wrap items-center gap-2 border-t border-line pt-3">
                    <span className="text-[12px] text-ink-3">{t("projects.master_label")}</span>
                    <a
                      href={href(masterRoute)}
                      onClick={(e) => onLinkClick(e, masterRoute)}
                      data-project-master-link
                      className="touch-hit inline-flex items-center gap-1.5 rounded-full bg-accent-tint px-2.5 py-1 text-[12.5px] font-medium text-accent-ink transition-colors hover:bg-hover-2"
                    >
                      <Icon name="spark" size={12} />
                      <span>{masterConversation ? conversationTitle(masterConversation) : t("projects.master_open")}</span>
                      <Icon name="arrowUpRight" size={12} />
                    </a>
                  </div>
                )}
              </section>

              <ProjectDetailSlots
                slot="project-detail:after-leader"
                projectId={project.id}
                projectName={project.name}
                projectNodeKey={project.node_key}
                manager={ownerManager}
              />

              <section aria-label={t("projects.members_section")} className="space-y-3">
                <div
                  role="tablist"
                  aria-label={t("projects.members_section")}
                  className="flex gap-0.5 overflow-x-auto border-b border-line"
                >
                  {DETAIL_TABS.map((tab) => {
                    const selected = activeTab === tab;
                    const isMember = tab !== "settings" && tab !== "directions";
                    const count = isMember ? tabs[tab].items.length : tab === "settings" ? targetingRules.length : 0;
                    const suffix = isMember && tabs[tab].nextCursor ? "+" : "";
                    const loaded = isMember ? tabs[tab].loaded : true;
                    return (
                      <button
                        key={tab}
                        type="button"
                        role="tab"
                        id={`project-tab-${tab}`}
                        tabIndex={selected ? 0 : -1}
                        aria-selected={selected}
                        aria-controls={`project-panel-${tab}`}
                        onClick={() => setActiveTab(tab)}
                        onKeyDown={(e) => handleTabListKeyDown(e, DETAIL_TABS, tab, setActiveTab, "project-tab-")}
                        className={cx(
                          "touch-hit relative inline-flex h-10 items-center gap-1.5 whitespace-nowrap px-3 text-[13px] font-medium transition-colors focus-visible:outline-2 focus-visible:-outline-offset-4 focus-visible:outline-accent",
                          selected ? "text-ink" : "text-ink-3 hover:text-ink-2",
                        )}
                      >
                        <span>{detailTabLabel(tab)}</span>
                        {(isMember || count > 0) && (
                          <span className={cx("text-[11.5px] font-normal tabular-nums", selected ? "text-ink-2" : "text-ink-3")}>
                            {loaded ? `${count}${suffix}` : "–"}
                          </span>
                        )}
                        {selected && <span aria-hidden className="absolute right-3 bottom-0 left-3 h-[2px] rounded-full bg-ink" />}
                      </button>
                    );
                  })}
                </div>

                {activeTab === "directions" ? (
                  <div role="tabpanel" id="project-panel-directions" aria-labelledby="project-tab-directions">
                    <ProjectDirectionsBoard projectId={project.id} canEdit={project.status === "active"} />
                  </div>
                ) : activeTab === "settings" ? (
                  <div
                    role="tabpanel"
                    id="project-panel-settings"
                    aria-labelledby="project-tab-settings"
                    className="space-y-4"
                  >
                    {(project.scope || project.default_pool || (project.escalation_targets?.length ?? 0) > 0) && (
                      <section className="rounded-card bg-surface p-4 shadow-card sm:p-5">
                        {project.scope && (
                          <div className="rounded-control bg-inset px-3.5 py-2.5 shadow-hairline">
                            <div className="text-[11.5px] font-medium text-ink-3">{t("projects.scope_label")}</div>
                            <p className="mt-1 whitespace-pre-wrap text-[13px] leading-relaxed text-ink">{project.scope}</p>
                          </div>
                        )}
                        {(project.default_pool || (project.escalation_targets?.length ?? 0) > 0) && (
                          <div className={cx("flex flex-wrap items-center gap-1.5", project.scope && "mt-3")} data-project-routing-meta>
                            {project.default_pool && (
                              <Pill>{t("projects.detail_pool_label", { pool: project.default_pool })}</Pill>
                            )}
                            {(project.escalation_targets?.length ?? 0) > 0 && (
                              <Pill>
                                {t("projects.detail_escalation_label", {
                                  targets: project.escalation_targets!.join(", "),
                                })}
                              </Pill>
                            )}
                          </div>
                        )}
                      </section>
                    )}

                    {boundManager && (
                      <LeaderSection
                        id={project.id}
                        manager={boundManager}
                        name={project.name}
                        settings={project.manager_settings}
                        machines={machines}
                        canOpen={project.status === "active"}
                        canEdit={project.status !== "archived" && project.status !== "merged"}
                        onOpened={(opened) => setProject((current) => (current ? { ...current, manager: opened } : current))}
                        onSave={async (settings) => {
                          const updated = await updateProject(project.id, { ...project, manager_settings: settings });
                          setProject(updated);
                          setProjects((prev) => prev.map((p) => (p.id === updated.id ? updated : p)));
                        }}
                      />
                    )}

                    <section aria-label={t("projects.rules_section")} data-project-rules-section>
                      <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2 px-1">
                        <h2 className="text-[12px] font-medium tracking-[0.01em] text-ink-3">{t("projects.rules_section")}</h2>
                        <div className="flex flex-wrap items-center gap-2">
                          <a
                            href={rulesHref()}
                            onClick={(e) => onRulesLinkClick(e)}
                            data-project-rules-manage-link
                            className="touch-hit inline-flex h-7 items-center gap-1 whitespace-nowrap rounded-control px-2 text-[12px] font-medium text-accent-ink transition-colors hover:bg-hover"
                          >
                            <span>{t("projects.rules_manage_link")}</span>
                            <Icon name="arrowUpRight" size={12} />
                          </a>
                          <Button
                            size="sm"
                            tone="secondary"
                            icon="plus"
                            testId="project-add-rule"
                            className="whitespace-nowrap"
                            onClick={() => setAddingRule(true)}
                          >
                            {t("projects.rules_add_for_project")}
                          </Button>
                        </div>
                      </div>

                      <div className="overflow-hidden rounded-card bg-surface shadow-card">
                        {targetingRules.length === 0 ? (
                          <div className="flex flex-wrap items-center justify-between gap-2 px-4 py-3 text-[12.5px] text-ink-3">
                            <span>{t("projects.rules_project_empty")}</span>
                          </div>
                        ) : (
                          <ul className="divide-y divide-line">
                            {targetingRules.map(({ rule, position }) => {
                              const rowWarnings = warningsByRule.get(rule.id) ?? [];
                              return (
                                <li
                                  key={rule.id}
                                  data-project-rule-row={rule.id}
                                  className="flex flex-wrap items-start gap-2.5 px-4 py-3 sm:items-center"
                                >
                                  <span className="inline-flex h-5 min-w-6 shrink-0 items-center justify-center rounded-chip px-1.5 font-mono text-[11px] font-medium tabular-nums text-ink-2 shadow-hairline">
                                    #{position}
                                  </span>
                                  <div className={cx("min-w-0 flex-1 space-y-1", !rule.enabled && "opacity-60")}>
                                    <div className="flex flex-wrap items-center gap-1.5">
                                      <Pill tone={rule.enabled ? "green" : undefined}>
                                        {t(rule.enabled ? "projects.rules_enabled_badge" : "projects.rules_disabled_badge")}
                                      </Pill>
                                      {rule.subject_kinds.map((kind) => (
                                        <Tag key={kind} tone="neutral">
                                          {subjectKindLabel(kind)}
                                        </Tag>
                                      ))}
                                    </div>
                                    <p className="break-words text-[13px] leading-snug text-ink">
                                      {formatRuleSummary(rule.conditions, machineName)}
                                    </p>
                                    {rule.note && (
                                      <p className="break-words text-[12px] text-ink-3">{rule.note}</p>
                                    )}
                                    {rowWarnings.length > 0 && (
                                      <div className="flex flex-wrap gap-1.5">
                                        {rowWarnings.map((w, wi) => (
                                          <span
                                            key={`${w.reason}-${wi}`}
                                            className="inline-flex items-center gap-1 rounded-control bg-orange-tint px-2 py-0.5 text-[11.5px] font-medium text-orange"
                                          >
                                            <Icon name="warning" size={12} className="shrink-0" />
                                            <span>{formatRuleWarning(w, allRules)}</span>
                                          </span>
                                        ))}
                                      </div>
                                    )}
                                  </div>
                                  <a
                                    href={rulesHref()}
                                    onClick={(e) => onRulesLinkClick(e, { editRuleId: rule.id })}
                                    data-project-rule-edit-link={rule.id}
                                    className="touch-hit ml-auto inline-flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-control px-2 text-[12px] font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink"
                                  >
                                    <Icon name="pencil" size={12} />
                                    <span>{t("projects.edit_button")}</span>
                                  </a>
                                </li>
                              );
                            })}
                          </ul>
                        )}
                      </div>
                    </section>
                  </div>
                ) : (
                <div
                  role="tabpanel"
                  id={`project-panel-${activeTab}`}
                  aria-labelledby={`project-tab-${activeTab}`}
                  className="overflow-hidden rounded-card bg-surface shadow-card"
                >
                  {!currentMemberTab.loaded ? (
                    <div className="py-10">
                      <Loading />
                    </div>
                  ) : currentMemberTab.items.length === 0 && !currentMemberTab.nextCursor ? (
                    <Empty
                      icon={activeTab === "session" ? "agent" : activeTab === "todo" ? "todo" : "inbox"}
                      title={emptyMemberCopy(activeTab).title}
                      action={
                        project.status === "active" ? (
                          <Button
                            size="sm"
                            tone="secondary"
                            className="whitespace-nowrap"
                            onClick={() => navigate(projectRoute("unsorted"))}
                          >
                            {t("projects.review_unsorted")}
                          </Button>
                        ) : undefined
                      }
                    >
                      {emptyMemberCopy(activeTab).body}
                    </Empty>
                  ) : activeTab === "session" ? (
                    <ProjectSessionsPanel
                      project={project}
                      projects={projects}
                      assignments={currentMemberTab.items}
                      treeViews={treeViews}
                      hasMore={Boolean(currentMemberTab.nextCursor)}
                      loadingMore={currentMemberTab.loadingMore}
                      movingKey={movingKey}
                      resolvedMap={initialData?.resolvedMap}
                      onMove={(row, targetId) => void handleMove(row, targetId)}
                      onSuggestion={(row, action) => void handleSuggestion(row, action)}
                      onLoadMore={() => void loadMore("session")}
                      onRefresh={() => void load()}
                      dormantCount={dormantTreeCount}
                      dormantLoaded={dormantTreesLoaded}
                      dormantLoading={dormantTreesLoading}
                      onLoadDormant={() => void loadDormantTrees()}
                      viewMode={sessionsView}
                      onViewModeChange={setSessionsView}
                    />
                  ) : (
                    <>
                      {currentMemberTab.items.length > 0 && (
                        <div className="divide-y divide-line">
                          {currentMemberTab.items.map((a) => {
                            const key = assignmentKey(a);
                            return (
                              <MemberRow
                                key={key}
                                assignment={a}
                                projects={projects}
                                currentProjectId={project.id}
                                busy={movingKey === key}
                                onMove={(row, targetId) => void handleMove(row, targetId)}
                                onSuggestion={(row, action) => void handleSuggestion(row, action)}
                                resolvedOverride={initialData?.resolvedMap?.[key]}
                              />
                            );
                          })}
                        </div>
                      )}
                      {currentMemberTab.nextCursor && (
                        <div className={cx("px-4 py-3 text-center", currentMemberTab.items.length > 0 && "border-t border-line")}>
                          <Button
                            size="sm"
                            tone="quiet"
                            busy={currentMemberTab.loadingMore}
                            onClick={() => void loadMore(activeTab)}
                          >
                            {t("projects.load_more")}
                          </Button>
                        </div>
                      )}
                    </>
                  )}
                </div>
                )}
              </section>
            </>
          )}
        </div>
      </div>

      <ProjectFormDialog
        open={editing}
        onClose={() => setEditing(false)}
        existing={project}
        onSaved={(updated) => {
          setProject(updated);
          setProjects((prev) => prev.map((p) => (p.id === updated.id ? updated : p)));
        }}
      />

      {project && (
        <RuleFormDialog
          open={addingRule}
          onClose={() => setAddingRule(false)}
          projects={projects.length > 0 ? projects : [project]}
          defaultProjectId={project.id}
          machinesOverride={initialData?.machines}
          onSaved={(saved) => {
            setAllRules(saved.rules);
            if (!initialData) {
              void listProjectRuleConflicts()
                .then(setRuleWarnings)
                .catch(() => {});
            }
          }}
        />
      )}

      <Dialog
        open={confirmArchive}
        onClose={() => !archiving && setConfirmArchive(false)}
        title={t("projects.archive_confirm_title", { name: project?.name ?? "" })}
        width={420}
        footer={
          <>
            <Button tone="quiet" onClick={() => setConfirmArchive(false)} disabled={archiving}>
              {t("common.cancel")}
            </Button>
            <Button tone="primary" busy={archiving} onClick={() => void handleArchive()}>
              {t("projects.archive_confirm_action")}
            </Button>
          </>
        }
      >
        <p className="text-[13px] leading-relaxed text-ink-2">
          {t("projects.archive_confirm_body", { name: project?.name ?? "" })}
        </p>
      </Dialog>
    </div>
  );
}

function LeaderSection({
  id,
  manager,
  name,
  settings,
  machines,
  canOpen = true,
  canEdit = true,
  onOpened,
  onSave,
}: {
  id: string;
  manager: ProjectManager;
  name: string;
  settings?: LeaderSettings;
  machines: Machine[];
  canOpen?: boolean;
  canEdit?: boolean;
  onOpened: (manager: ProjectManager) => void;
  onSave: (settings: LeaderSettings) => Promise<void>;
}) {
  const [editing, setEditing] = useState(false);
  const [opening, setOpening] = useState(false);
  const shownManager = useShownManager();
  const ownerManager = otherManager(shownManager);
  const leaderMachines = machines.filter((machine) => sameManager(machine.manager, shownManager));
  const route = manager.session_id ? projectManagerRoute(manager, ownerManager) : null;
  const machinesRoute = { name: "machines" as const };
  const leaderName = manager.name || name;
  const open = async () => {
    if (opening) return;
    setOpening(true);
    try {
      const opened = extractOpenedManager(await openProjectManager(id), manager);
      onOpened(opened);
      const destination = projectManagerRoute(opened, ownerManager);
      if (destination) navigate(destination);
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setOpening(false);
    }
  };

  const legacy = settings ? [settings.launcher, settings.model, settings.effort].filter(Boolean).join(" · ") : "";
  const fields = settings && [
    [t("projects.manager_pool"), settings.pool_id || t("projects.manager_default_pool")],
    [t("projects.manager_machine"), settings.machine_id
      ? resolveMachineLabel(settings.machine_id, leaderMachines)
      : manager.machine_id
        ? resolveMachineLabel(manager.machine_id, leaderMachines)
        : t("projects.manager_default_machine")],
    [t("projects.manager_cwd"), settings.cwd || t(id === "unsorted" ? "projects.manager_default_home" : "projects.manager_default_cwd")],
    ...(legacy ? [[t("projects.manager_legacy"), legacy]] : []),
  ];
  return (
    <section aria-label={t("projects.manager_section")} data-project-manager data-manager-state={manager.state}
      className="space-y-3 rounded-card bg-surface p-4 shadow-card sm:p-5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0 space-y-1">
          <h2 className="text-[12px] font-medium text-ink-3">{t("projects.manager_section")}</h2>
          <div className="flex flex-wrap items-center gap-2">
            <span data-project-manager-name className="break-words font-medium text-ink">
              {route ? <a href={href(route)} onClick={(event) => onLinkClick(event, route)} className="text-accent-ink hover:underline">{leaderName}</a> : leaderName}
            </span>
            <Pill tone={managerStateTone(manager.state)}>{managerStateLabel(manager.state)}</Pill>
          </div>
          {manager.state === "needs_device" && <p className="text-[12px] text-orange">{t("projects.manager_needs_device_hint")}</p>}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {settings && canEdit && <Button tone="quiet" size="sm" onClick={() => setEditing(true)}>{t("projects.manager_edit")}</Button>}
          {canOpen && (manager.state === "needs_device" ? (
            <a href={href(machinesRoute)} onClick={(event) => onLinkClick(event, machinesRoute)} data-project-manager-machines-link
              className="touch-hit inline-flex items-center gap-1.5 text-accent-ink">
              <Icon name="machine" size={13} />
              {t("projects.manager_choose_device")}
            </a>
          ) : (
            <Button size="sm" tone="secondary" icon="arrowUpRight" busy={opening} testId="project-manager-open" onClick={() => void open()}>
              {t("projects.manager_open")}
            </Button>
          ))}
        </div>
      </div>
      {fields && (
        <dl className="grid grid-cols-2 gap-x-4 gap-y-2 border-t border-line pt-3 text-[12.5px]">
          {fields.map(([label, value]) => (
            <div key={label} className="min-w-0">
              <dt className="text-ink-3">{label}</dt>
              <dd className="break-words text-ink">{value}</dd>
            </div>
          ))}
        </dl>
      )}
      {editing && settings && <LeaderSettingsDialog settings={settings} machines={leaderMachines} onClose={() => setEditing(false)} onSave={onSave} />}
    </section>
  );
}

function initialUnsortedTabs(initialData?: UnsortedSnapshot): Record<MemberTab, TabPageState> {
  if (!initialData) {
    return { session: EMPTY_TAB, todo: EMPTY_TAB, inbox_item: EMPTY_TAB };
  }
  const byKind: Record<MemberTab, ProjectAssignment[]> = { session: [], todo: [], inbox_item: [] };
  for (const a of initialData.assignments) {
    byKind[a.subject_kind].push(a);
  }
  return {
    session: { items: byKind.session, loaded: true, loadingMore: false },
    todo: { items: byKind.todo, loaded: true, loadingMore: false },
    inbox_item: { items: byKind.inbox_item, loaded: true, loadingMore: false },
  };
}

export function UnsortedView({
  onToggleSidebar,
  initialData,
}: {
  onToggleSidebar: () => void;
  initialData?: UnsortedSnapshot;
}) {
  const [projects, setProjects] = useState<ProjectRecord[]>(() => initialData?.projects ?? []);
  const [leader, setLeader] = useState<UnsortedLeader>(() => initialData ?? {});
  const machines = useStore((state) => state.machines);
  const [tabs, setTabs] = useState<Record<MemberTab, TabPageState>>(() => initialUnsortedTabs(initialData));
  const [loaded, setLoaded] = useState(() => Boolean(initialData));
  const [activeTab, setActiveTab] = useState<UnsortedTab>("all");
  const [error, setError] = useState("");
  const [movingKey, setMovingKey] = useState<string | null>(null);
  const seq = useRef(0);

  const inboxLoaded = useInbox((s) => s.loaded);
  useEffect(() => {
    if (!initialData && !inboxLoaded) void reloadInbox();
  }, [inboxLoaded, initialData]);

  const load = useCallback(async () => {
    if (initialData) return;
    const mine = ++seq.current;
    setError("");
    try {
      const [all, sessionsPage, todosPage, inboxPage] = await Promise.all([
        listProjects().catch(() => [] as ProjectRecord[]),
        listUnsortedAssignments({ kind: "session", limit: 50 }),
        listUnsortedAssignments({ kind: "todo", limit: 50 }),
        listUnsortedAssignments({ kind: "inbox_item", limit: 50 }),
      ]);
      if (mine !== seq.current) return;
      setProjects(all);
      setLeader({ manager: sessionsPage.manager, manager_settings: sessionsPage.manager_settings });
      setTabs({
        session: { items: sessionsPage.assignments, nextCursor: sessionsPage.next_cursor, loaded: true, loadingMore: false },
        todo: { items: todosPage.assignments, nextCursor: todosPage.next_cursor, loaded: true, loadingMore: false },
        inbox_item: { items: inboxPage.assignments, nextCursor: inboxPage.next_cursor, loaded: true, loadingMore: false },
      });
      setLoaded(true);
    } catch (err) {
      if (mine !== seq.current) return;
      setError(errorText(err));
    }
  }, [initialData]);

  useEffect(() => {
    void load();
  }, [load]);

  const loadMoreKind = async (kind: MemberTab) => {
    const state = tabs[kind];
    if (!state.nextCursor || state.loadingMore || initialData) return;
    setTabs((prev) => ({ ...prev, [kind]: { ...prev[kind], loadingMore: true } }));
    try {
      const page = await listUnsortedAssignments({ kind, cursor: state.nextCursor, limit: 50 });
      setTabs((prev) => ({
        ...prev,
        [kind]: {
          items: [...prev[kind].items, ...page.assignments],
          nextCursor: page.next_cursor,
          loaded: true,
          loadingMore: false,
        },
      }));
    } catch (err) {
      toast(errorText(err), "error");
      setTabs((prev) => ({ ...prev, [kind]: { ...prev[kind], loadingMore: false } }));
    }
  };

  const loadMoreActive = async () => {
    if (activeTab === "all") {
      const pending = MEMBER_TABS.filter((k) => Boolean(tabs[k].nextCursor) && !tabs[k].loadingMore);
      await Promise.all(pending.map((k) => loadMoreKind(k)));
      return;
    }
    await loadMoreKind(activeTab);
  };

  const handleMove = async (assignment: ProjectAssignment, targetProjectId: string) => {
    const key = assignmentKey(assignment);
    setMovingKey(key);
    try {
      await assignProject({
        subject_kind: assignment.subject_kind,
        subject_id: assignment.subject_id,
        project_id: targetProjectId,
      });
      setTabs((prev) => ({
        ...prev,
        [assignment.subject_kind]: {
          ...prev[assignment.subject_kind],
          items: prev[assignment.subject_kind].items.filter((x) => assignmentKey(x) !== key),
        },
      }));
      void load();
      const target = projects.find((p) => p.id === targetProjectId);
      toast(
        targetProjectId
          ? t("projects.moved_to_toast", { name: target?.name ?? targetProjectId })
          : t("projects.held_out_toast"),
        "ok",
      );
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setMovingKey(null);
    }
  };

  // A resolved suggestion stays in Unsorted only while it is still unassigned; the row keeps
  // its tree fields (title, related items, age group), which the action's response omits.
  const replaceSuggestion = (
    rows: readonly ProjectAssignment[],
    key: string,
    saved: ProjectAssignment,
  ): ProjectAssignment[] =>
    rows.flatMap((row) => {
      if (assignmentKey(row) === key) {
        return saved.state === "unassigned"
          ? [{ ...row, ...saved, suggestion_actions: saved.suggestion_actions, children: row.children }]
          : [];
      }
      return row.children?.length ? [{ ...row, children: replaceSuggestion(row.children, key, saved) }] : [row];
    });

  const handleSuggestion = async (assignment: ProjectAssignment, action: "confirm" | "dismiss") => {
    const key = assignmentKey(assignment);
    setMovingKey(key);
    try {
      const saved = await resolveProjectSuggestion(assignment, action);
      setTabs((prev) => ({
        ...prev,
        [assignment.subject_kind]: {
          ...prev[assignment.subject_kind],
          items: replaceSuggestion(prev[assignment.subject_kind].items, key, saved),
        },
      }));
      if (action === "dismiss") {
        toast(t("projects.suggestion_dismissed"), "ok");
      } else {
        const name = projects.find((p) => p.id === saved.project_id)?.name ?? saved.project_id;
        toast(t("projects.moved_to_toast", { name }), "ok");
      }
    } catch (err) {
      toast(errorText(err), "error");
      void load();
    } finally {
      setMovingKey(null);
    }
  };

  const allItems = useMemo(
    () =>
      [...tabs.session.items, ...tabs.todo.items, ...tabs.inbox_item.items].sort((a, b) =>
        b.updated_at.localeCompare(a.updated_at),
      ),
    [tabs],
  );

  const visible = activeTab === "all" ? allItems : tabs[activeTab].items;
  const activeHasMore =
    activeTab === "all"
      ? MEMBER_TABS.some((k) => Boolean(tabs[k].nextCursor))
      : Boolean(tabs[activeTab].nextCursor);
  const activeLoadingMore =
    activeTab === "all"
      ? MEMBER_TABS.some((k) => tabs[k].loadingMore)
      : tabs[activeTab].loadingMore;

  const tabBadge = (kind: UnsortedTab): string => {
    if (!loaded) return "–";
    if (kind === "all") {
      const more = MEMBER_TABS.some((k) => Boolean(tabs[k].nextCursor));
      return `${allItems.length}${more ? "+" : ""}`;
    }
    return `${tabs[kind].items.length}${tabs[kind].nextCursor ? "+" : ""}`;
  };

  const backRoute = projectRoute();
  const emptyCopy = emptyUnsortedCopy(activeTab);

  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <header className="flex h-14 shrink-0 items-center gap-1.5 border-b border-line px-3 sm:px-5">
        <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        <a
          href={href(backRoute)}
          onClick={(e) => onLinkClick(e, backRoute)}
          className="touch-hit inline-flex h-8 items-center gap-1 whitespace-nowrap rounded-control px-2 text-[13px] text-ink-2 transition-colors hover:bg-hover hover:text-ink"
        >
          <Icon name="chevronLeft" size={14} />
          <span>{t("projects.title")}</span>
        </a>
        <span aria-hidden className="text-ink-3">/</span>
        <h1 className="min-w-0 truncate text-[14px] font-semibold text-ink">{t("projects.unsorted_title")}</h1>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div className="mx-auto max-w-[820px] space-y-5 px-4 py-6 sm:px-6">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-[13px] leading-relaxed text-ink-2">{t("projects.unsorted_page_hint")}</p>
            <SortAllProjectsButton projects={projects} onSorted={() => void load()} />
          </div>
          {leader.manager && (
            <LeaderSection
              id="unsorted"
              manager={leader.manager}
              name={t("projects.unsorted_title")}
              settings={leader.manager_settings}
              machines={machines}
              onOpened={(manager) => setLeader((previous) => ({ ...previous, manager }))}
              onSave={async (settings) => setLeader(await updateUnsortedLeaderSettings(settings))}
            />
          )}

          {error && !loaded ? (
            <ListError text={t("projects.unsorted_load_failed", { error })} onRetry={() => void load()} />
          ) : !loaded ? (
            <div className="py-12">
              <Loading />
            </div>
          ) : (
            <section aria-label={t("projects.unsorted_title")} className="space-y-3">
              <div role="tablist" aria-label={t("projects.unsorted_title")} className="flex gap-0.5 overflow-x-auto border-b border-line">
                {UNSORTED_TABS.map((kind) => {
                  const selected = activeTab === kind;
                  return (
                    <button
                      key={kind}
                      type="button"
                      role="tab"
                      id={`unsorted-tab-${kind}`}
                      tabIndex={selected ? 0 : -1}
                      aria-selected={selected}
                      aria-controls={`unsorted-panel-${kind}`}
                      onClick={() => setActiveTab(kind)}
                      onKeyDown={(e) => handleTabListKeyDown(e, UNSORTED_TABS, kind, setActiveTab, "unsorted-tab-")}
                      className={cx(
                        "touch-hit relative inline-flex h-10 items-center gap-1.5 whitespace-nowrap px-3 text-[13px] font-medium transition-colors focus-visible:outline-2 focus-visible:-outline-offset-4 focus-visible:outline-accent",
                        selected ? "text-ink" : "text-ink-3 hover:text-ink-2",
                      )}
                    >
                      <span>{tabLabel(kind)}</span>
                      <span className={cx("text-[11.5px] font-normal tabular-nums", selected ? "text-ink-2" : "text-ink-3")}>
                        {tabBadge(kind)}
                      </span>
                      {selected && <span aria-hidden className="absolute right-3 bottom-0 left-3 h-[2px] rounded-full bg-ink" />}
                    </button>
                  );
                })}
              </div>

              <div
                role="tabpanel"
                id={`unsorted-panel-${activeTab}`}
                aria-labelledby={`unsorted-tab-${activeTab}`}
                className="overflow-hidden rounded-card bg-surface shadow-card"
              >
                {visible.length === 0 && !activeHasMore ? (
                  <Empty icon="check" title={emptyCopy.title}>
                    {emptyCopy.body}
                  </Empty>
                ) : (
                  <>
                    <UnsortedRows
                      items={visible}
                      projects={projects}
                      movingKey={movingKey}
                      onMove={(row, targetId) => void handleMove(row, targetId)}
                      onSuggestion={(row, action) => void handleSuggestion(row, action)}
                      resolvedMap={initialData?.resolvedMap}
                    />
                    {activeHasMore && (
                      <div className={cx("px-4 py-3 text-center", visible.length > 0 && "border-t border-line")}>
                        <Button size="sm" tone="quiet" busy={activeLoadingMore} onClick={() => void loadMoreActive()}>
                          {t("projects.load_more")}
                        </Button>
                      </div>
                    )}
                  </>
                )}
              </div>
            </section>
          )}
        </div>
      </div>
    </div>
  );
}
