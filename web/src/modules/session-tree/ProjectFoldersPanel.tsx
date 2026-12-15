import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { openProjectManagerRoute } from "../../lib/project-managers";
import { navigate } from "../../lib/router";
import { onHubEvent } from "../../lib/store";
import { Button, cx, Dialog, IconButton, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { inputClass, Segmented, textareaClass } from "../../views/assistant/parts";
import { createProject, slugifyProjectName } from "../../lib/projects";
import {
  assignProjectIssue,
  commentProjectIssue,
  createProjectIssue,
  deleteProjectIssue,
  getProjectFolderWorkspace,
  listProjectFolders,
  moveProjectSession,
  promoteProjectSession,
  updateProjectIssue,
  type IssueAssignment,
  type IssueStatus,
  type ProjectFolderSummary,
  type ProjectIssue,
  type ProjectsListResponse,
  type ProjectSessionRow,
  type ProjectWorkspaceResponse,
} from "./projects-api";

const columns: IssueStatus[] = ["backlog", "in_progress", "needs_you", "in_review", "done"];
const statusLabel: Record<IssueStatus, string> = {
  backlog: "session-tree.project_backlog",
  in_progress: "session-tree.project_in_progress",
  needs_you: "session-tree.project_needs_you",
  in_review: "session-tree.project_in_review",
  done: "session-tree.project_done",
};

type Tab = "issues" | "sessions" | "master" | "config";
const tabs: Tab[] = ["issues", "sessions", "master", "config"];
const tabLabel: Record<Tab, string> = {
  issues: "session-tree.project_issues",
  sessions: "session-tree.project_sessions",
  master: "session-tree.project_master",
  config: "session-tree.project_config",
};

function isDormantRunState(state?: string): boolean {
  const s = (state ?? "").trim().toLowerCase();
  return s === "offline" || s === "done" || s === "completed" || s === "canceled" || s === "archived";
}

function isDormantProjectRun(run: { active: boolean; released_at?: string; state?: string }): boolean {
  return !run.active || Boolean(run.released_at) || isDormantRunState(run.state);
}

function assigneeLabel(issue: ProjectIssue): string {
  switch (issue.assignee_kind) {
    case "master": return t(tabLabel.master);
    case "role": return issue.assignee_role_name ? `@${issue.assignee_role_name}` : t("session-tree.project_role");
    case "pool": return issue.assignee_pool_name || t("session-tree.project_pool");
    case "agent": return issue.runs.find((run) => run.active)?.title || t("session-tree.project_agent");
    default: return "";
  }
}

interface ProjectFoldersPanelProps {
  onToggleSidebar?: () => void;
  onSwitchToSessionTree: () => void;
}

export function ProjectFoldersPanel({ onToggleSidebar, onSwitchToSessionTree }: ProjectFoldersPanelProps) {
  const [data, setData] = useState<ProjectsListResponse | ProjectWorkspaceResponse>();
  const [projectId, setProjectId] = useState<string>();
  const currentProject = useRef(projectId);
  const request = useRef(0);
  const [tab, setTab] = useState<Tab>("issues");
  const [layout, setLayout] = useState<"list" | "board">("list");
  const [selectedId, setSelectedId] = useState<string>();
  const [newProject, setNewProject] = useState(false);
  const [newIssue, setNewIssue] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [moving, setMoving] = useState<ProjectSessionRow>();
  const [rememberFolder, setRememberFolder] = useState(true);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [dormantLoaded, setDormantLoaded] = useState(false);
  const [dormantLoading, setDormantLoading] = useState(false);
  const [dormantSessionsOpen, setDormantSessionsOpen] = useState(false);
  const includeDormantRef = useRef(false);

  const workspace = data && "project" in data && data.project.id === projectId ? data : undefined;
  const root = data && "needs_you" in data ? data : undefined;
  const selected = workspace?.issues.find((issue) => issue.id === selectedId);
  const canWrite = data?.can_write === true;

  const load = useCallback(async (pid?: string, includeDormant = includeDormantRef.current) => {
    if (pid !== currentProject.current) return;
    const revision = ++request.current;
    setLoading(true);
    try {
      const next = pid
        ? await getProjectFolderWorkspace(pid, { includeDormant })
        : await listProjectFolders({ includeDormant: false });
      if (revision === request.current) {
        setData(next);
        if (pid && includeDormant) setDormantLoaded(true);
      }
    } catch (e) {
      if (revision === request.current) setError(e instanceof Error ? e.message : t("session-tree.project_failed"));
    } finally {
      if (revision === request.current) setLoading(false);
    }
  }, []);

  const ensureDormantLoaded = useCallback(async (pid: string) => {
    if (dormantLoaded) return;
    includeDormantRef.current = true;
    setDormantLoading(true);
    try {
      const next = await getProjectFolderWorkspace(pid, { includeDormant: true });
      if (currentProject.current === pid) {
        setData(next);
        setDormantLoaded(true);
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : t("session-tree.project_failed"));
    } finally {
      setDormantLoading(false);
    }
  }, [dormantLoaded]);

  useEffect(() => {
    void load();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const schedule = () => {
      if (timer) return;
      timer = setTimeout(() => {
        timer = undefined;
        void load(currentProject.current);
      }, 250);
    };
    const unsubscribe = [onHubEvent("todos", schedule), onHubEvent("session_tree", schedule)];
    return () => {
      request.current++;
      clearTimeout(timer);
      unsubscribe.forEach((off) => off());
    };
  }, [load]);

  const visit = (pid?: string, issueId?: string) => {
    currentProject.current = pid;
    includeDormantRef.current = false;
    setDormantLoaded(false);
    setDormantSessionsOpen(false);
    setProjectId(pid);
    setSelectedId(issueId);
    setTab("issues");
    setError("");
    setNewIssue(false);
    setMoving(undefined);
    void load(pid, false);
  };

  const mutate = async (action: () => Promise<void>) => {
    if (busy) return false;
    setBusy(true);
    setError("");
    try {
      await action();
      return true;
    } catch (e) {
      setError(e instanceof Error ? e.message : t("session-tree.project_failed"));
      return false;
    } finally {
      setBusy(false);
    }
  };

  const selectIssue = (id: string) => setSelectedId(id);
  const renderIssue = (issue: ProjectIssue) => (
    <Button key={issue.id} tone="secondary" className="w-full justify-start" onClick={() => selectIssue(issue.id)}>
      <span className="min-w-0 flex-1 truncate text-left">{issue.title}</span>
      {layout === "list" && <span className="text-xs text-ink-3">{t(statusLabel[issue.status])}</span>}
    </Button>
  );

  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <header className="flex shrink-0 items-center gap-2 border-b border-line bg-surface p-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label={t("session-tree.toggle_sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
        {projectId && <IconButton icon="chevronLeft" label={t("session-tree.go_back")} onClick={() => visit()} />}
        <Icon name="folder" size={16} className="shrink-0 text-accent" />
        <div className="min-w-0 flex-1 truncate text-sm font-semibold text-ink">
          {workspace ? folderName(workspace.project) : t("session-tree.project_projects")}
        </div>
        {projectId ? canWrite && workspace?.project.enabled && (
          <Button tone="primary" size="sm" icon="plus" onClick={() => setNewIssue(true)}>{t("session-tree.project_new_issue")}</Button>
        ) : <>
          <Button tone="secondary" size="sm" onClick={onSwitchToSessionTree}>{t("session-tree.title_sessions")}</Button>
          {canWrite && <Button tone="primary" size="sm" icon="plus" onClick={() => setNewProject(true)}>{t("session-tree.project_new_project")}</Button>}
        </>}
      </header>
      {error && (
        <div role="alert" className="flex items-center justify-between gap-2 border-b border-line px-4 py-2 text-sm text-orange">
          <span>{error}</span>
          <Button size="sm" tone="secondary" onClick={() => { setError(""); void load(projectId); }}>{t("session-tree.project_retry")}</Button>
        </div>
      )}
      {loading && <div role="status" className="px-4 pt-2"><Loading label={t("session-tree.project_loading")} /></div>}
      <main className="min-h-0 flex-1 overflow-auto p-4">
        {!projectId && root && (
          <div className="mx-auto max-w-4xl space-y-4">
            {root.needs_you.length > 0 && <section className="space-y-2" aria-label={t(statusLabel.needs_you)}>
              <h2 className="text-sm font-semibold text-ink">{t(statusLabel.needs_you)}</h2>
              {root.needs_you.map((issue) => (
                <Button key={issue.id} tone="secondary" className="w-full justify-start" onClick={() => visit(issue.project_id, issue.id)}>
                  {issue.title}
                </Button>
              ))}
            </section>}
            <Button tone="secondary" icon="todo" onClick={() => navigate({ name: "todos", view: "personal" })}>
              {t("todos.personal_title")}
            </Button>
            <div className="grid gap-3 sm:grid-cols-2">
              {root.projects.map((project) => (
                <Button key={project.id} tone="secondary" className="min-w-0 justify-start" onClick={() => visit(project.id)}>
                  <Icon name="folder" size={16} className="shrink-0 text-accent" />
                  <span className="min-w-0 flex-1 truncate text-left">{folderName(project)}</span>
                  <span className="text-xs text-ink-3">{t("session-tree.project_open_count", { count: project.issue_counts.open })}</span>
                </Button>
              ))}
            </div>
          </div>
        )}
        {workspace && (
          <div className="space-y-4">
            <Segmented value={tab} options={tabs.map((v) => ({ v, label: t(tabLabel[v]) }))}
              label={t("session-tree.project_project_views")} onChange={setTab} wrap />
            {tab === "issues" && <section className="space-y-3" aria-label={t("session-tree.project_issues")}>
              <Segmented value={layout} options={[
                { v: "list", label: t("session-tree.project_list") }, { v: "board", label: t("session-tree.project_board") },
              ]} label={t("session-tree.project_issue_layout")} onChange={setLayout} compact />
              {workspace.issues.length === 0 && <p className="text-sm text-ink-3">{t("session-tree.project_no_issues")}</p>}
              {layout === "list" ? <>
                <div className="space-y-2">{workspace.issues.filter((issue) => issue.status !== "done").map(renderIssue)}</div>
                {workspace.issues.some((issue) => issue.status === "done") && (
                  <details className="space-y-2">
                    <summary className="cursor-pointer text-sm text-ink-2">{t(statusLabel.done)}</summary>
                    {workspace.issues.filter((issue) => issue.status === "done").map(renderIssue)}
                  </details>
                )}
              </> : <div className="flex gap-3 overflow-x-auto pb-2">
                {columns.map((status) => (
                  <section key={status} className="w-48 shrink-0 space-y-2 rounded-control border border-line bg-surface p-2"
                    aria-label={t(statusLabel[status])}>
                    <h3 className="text-sm font-semibold text-ink">{t(statusLabel[status])}</h3>
                    {workspace.issues.filter((issue) => issue.status === status).map(renderIssue)}
                  </section>
                ))}
              </div>}
            </section>}
            {tab === "sessions" && (() => {
              const activeSessions = workspace.sessions.filter((row) => !isDormantRunState(row.state));
              const dormantSessions = workspace.sessions.filter((row) => isDormantRunState(row.state));
              const dormantSessionCount = workspace.project.dormant_session_count ?? dormantSessions.length;
              const renderSessionRow = (row: ProjectSessionRow, muted = false) => (
                <div key={sessionKey(row)} className={cx("flex flex-wrap items-center gap-2 rounded-control border border-line bg-surface p-2", muted && "opacity-75")}>
                  <Button tone="secondary" className="min-w-0 flex-1 justify-start" onClick={() => openSession(row)}>{row.title || t("session-tree.project_agent")}</Button>
                  {row.issue_id ? (
                    <Button tone="secondary" size="sm" onClick={() => {
                      if (workspace.issues.some((issue) => issue.id === row.issue_id)) selectIssue(row.issue_id!);
                    }}>{row.issue_title}</Button>
                  ) : canWrite && <>
                    <Button tone="secondary" size="sm" disabled={busy} onClick={() => setMoving(row)}>{t("session-tree.project_move")}</Button>
                    <Button tone="secondary" size="sm" disabled={busy} onClick={() => void mutate(async () => {
                      const { issue } = await promoteProjectSession(workspace.project.id, row.machine_id, row.session_id, { title: row.title });
                      if (currentProject.current === workspace.project.id) {
                        setTab("issues");
                        setSelectedId(issue.id);
                        await load(workspace.project.id);
                      }
                    })}>{t("session-tree.project_promote")}</Button>
                  </>}
                </div>
              );
              return (
                <section className="space-y-2" aria-label={t(tabLabel.sessions)}>
                  {activeSessions.length === 0 && dormantSessionCount === 0 && <p className="text-sm text-ink-3">{t("session-tree.project_no_sessions")}</p>}
                  {activeSessions.map((row) => renderSessionRow(row))}
                  {dormantSessionCount > 0 && (
                    <div className="pt-1">
                      <button
                        type="button"
                        data-testid="project-dormant-sessions-toggle"
                        aria-expanded={dormantSessionsOpen}
                        disabled={dormantLoading}
                        onClick={() => {
                          if (dormantSessionsOpen) {
                            setDormantSessionsOpen(false);
                          } else {
                            setDormantSessionsOpen(true);
                            void ensureDormantLoaded(workspace.project.id);
                          }
                        }}
                        className="inline-flex items-center gap-1 text-xs text-ink-3 hover:text-ink-2 disabled:opacity-60"
                      >
                        <Icon name={dormantSessionsOpen ? "chevron" : "chevronRight"} size={11} />
                        <span>
                          {dormantLoading
                            ? t("session-tree.loading_dormant_sessions")
                            : dormantSessionsOpen
                              ? t("session-tree.hide_dormant_sessions")
                              : t("session-tree.show_dormant_sessions", { count: dormantSessionCount })}
                        </span>
                      </button>
                      {dormantSessionsOpen && dormantSessions.length > 0 && (
                        <div className="mt-2 space-y-2">
                          {dormantSessions.map((row) => renderSessionRow(row, true))}
                        </div>
                      )}
                    </div>
                  )}
                </section>
              );
            })()}
            {tab === "master" && <section className="space-y-2">
              <div className="text-sm font-semibold text-ink">{workspace.project.master_name || t(tabLabel.master)}</div>
              <Button tone="secondary" disabled={busy || !workspace.project.enabled} onClick={() => void mutate(async () => {
                const route = await openProjectManagerRoute(workspace.project.is_general ? "unsorted" : workspace.project.id, undefined);
                if (route) navigate(route);
              })}>{t("session-tree.project_open_master")}</Button>
              {workspace.routines.length > 0 && <ul className="space-y-1 text-sm text-ink-2">
                {workspace.routines.map((routine) => <li key={routine.id}>{routine.title}</li>)}
              </ul>}
            </section>}
            {tab === "config" && <section className="space-y-3">
              {workspace.project.description && <p className="text-sm text-ink-2">{workspace.project.description}</p>}
              {(workspace.project.folders ?? []).length > 0 && (
                <ul className="space-y-1 text-sm text-ink-2">{workspace.project.folders?.map((folder) => <li key={folder}>{folder}</li>)}</ul>
              )}
              {workspace.roles.length > 0 && (
                <ul className="space-y-1 text-sm text-ink-2">{workspace.roles.map((role) => <li key={role.id}>@{role.name}</li>)}</ul>
              )}
              {!workspace.project.is_general && <Button tone="secondary" onClick={() => navigate({
                name: "module", module: "projects", base: "projects", path: [workspace.project.id],
              })}>{t("session-tree.project_open_settings")}</Button>}
            </section>}
          </div>
        )}
      </main>
      {newProject && <NewProjectDialog busy={busy} error={error} onClose={() => { if (!busy) setNewProject(false); }}
        onCreate={(name) => void mutate(async () => {
          const id = slugifyProjectName(name, new Set(root?.projects.map((project) => project.id)));
          const project = await createProject({ id, name });
          setNewProject(false);
          visit(project.id);
        })} />}
      {newIssue && workspace && <NewIssueDialog busy={busy} error={error} onClose={() => { if (!busy) setNewIssue(false); }}
        onCreate={(title, notes, doneWhen) => void mutate(async () => {
          const { issue } = await createProjectIssue(workspace.project.id, { title, notes, done_when: doneWhen });
          if (currentProject.current === workspace.project.id) {
            setNewIssue(false);
            setSelectedId(issue.id);
            await load(workspace.project.id);
          }
        })} />}
      {selected && workspace && <IssueDetail key={selected.id} issue={selected} workspace={workspace} busy={busy} writable={canWrite} error={error}
        dormantLoading={dormantLoading}
        onLoadDormant={() => ensureDormantLoaded(workspace.project.id)}
        onClose={() => { if (!busy) setSelectedId(undefined); }}
        onAssign={(assignment) => mutate(async () => {
          await assignProjectIssue(selected.project_id, selected.id, assignment);
          await load(selected.project_id);
        })}
        onComment={(body) => mutate(async () => {
          const response = await commentProjectIssue(selected.project_id, selected.id, body);
          if (response.delivered === "recorded") setError(t("session-tree.project_comment_recorded"));
          await load(selected.project_id);
        })}
        onToggleDone={() => void mutate(async () => {
          await updateProjectIssue(selected.project_id, selected.id, { done: !selected.done_at });
          await load(selected.project_id);
        })}
        onDelete={() => setConfirmDelete(true)}
      />}
      {confirmDelete && selected && <Dialog open title={t("session-tree.project_delete_issue")} onClose={() => { if (!busy) setConfirmDelete(false); }}
        footer={<>
          <Button tone="secondary" disabled={busy} onClick={() => setConfirmDelete(false)}>{t("session-tree.project_cancel")}</Button>
          <Button tone="danger" disabled={busy} onClick={() => void mutate(async () => {
            await deleteProjectIssue(selected.project_id, selected.id);
            setConfirmDelete(false);
            setSelectedId(undefined);
            await load(selected.project_id);
          })}>{t("session-tree.project_delete")}</Button>
        </>}>
        <p className="text-sm text-ink-2">{selected.title}</p>
      </Dialog>}
      {moving && workspace && <Dialog open title={t("session-tree.project_move")} onClose={() => { if (!busy) setMoving(undefined); }}>
        <div className="space-y-3">
          <label className="flex items-center gap-2 text-sm text-ink">
            <input type="checkbox" checked={rememberFolder} onChange={(e) => setRememberFolder(e.target.checked)} />
            {t("session-tree.project_remember_folder")}
          </label>
          {workspace.projects.filter((p) => p.id !== workspace.project.id && p.enabled).map((target) => (
            <Button key={target.id} tone="secondary" disabled={busy} className="w-full justify-start" onClick={() => void mutate(async () => {
              const result = await moveProjectSession(workspace.project.id, moving.machine_id, moving.session_id, {
                target_project_id: target.id, remember_folder: rememberFolder,
              });
              setMoving(undefined);
              if (result.rule_failed) setError(t("session-tree.project_folder_rule_failed"));
              await load(workspace.project.id);
            })}>{folderName(target)}</Button>
          ))}
        </div>
      </Dialog>}
    </div>
  );
}

function folderName(project: ProjectFolderSummary): string {
  return project.is_general ? t("session-tree.project_unfiled") : project.name;
}

function sessionKey(session: Pick<ProjectSessionRow, "machine_id" | "session_id">): string {
  return `${session.machine_id}/${session.session_id}`;
}

function openSession(session: Pick<ProjectSessionRow, "machine_id" | "session_id">) {
  navigate({ name: "session", mid: session.machine_id, sid: session.session_id });
}

function NewProjectDialog({ busy, error, onClose, onCreate }: {
  busy: boolean;
  error: string;
  onClose: () => void;
  onCreate: (name: string) => void;
}) {
  const [name, setName] = useState("");
  return (
    <Dialog open title={t("session-tree.project_new_project")} onClose={onClose}>
      <form className="space-y-3" onSubmit={(event) => {
        event.preventDefault();
        if (!busy && name.trim()) onCreate(name.trim());
      }}>
        <input autoFocus className={inputClass} value={name} onChange={(event) => setName(event.target.value)}
          aria-label={t("session-tree.project_name")} placeholder={t("session-tree.project_name")} />
        {error && <p role="alert" className="text-sm text-orange">{error}</p>}
        <Button tone="primary" type="submit" disabled={busy || !name.trim()}>{t("session-tree.project_create")}</Button>
      </form>
    </Dialog>
  );
}

function NewIssueDialog({ busy, error, onClose, onCreate }: {
  busy: boolean;
  error: string;
  onClose: () => void;
  onCreate: (title: string, notes: string, criteria: string[]) => void;
}) {
  const [title, setTitle] = useState("");
  const [notes, setNotes] = useState("");
  const [criteria, setCriteria] = useState("");
  return (
    <Dialog open title={t("session-tree.project_new_issue")} onClose={onClose}>
      <form className="space-y-3" onSubmit={(e) => {
        e.preventDefault();
        if (!busy && title.trim()) onCreate(title.trim(), notes.trim(), criteria.split("\n").map((line) => line.trim()).filter(Boolean));
      }}>
        <input autoFocus className={inputClass} value={title} onChange={(e) => setTitle(e.target.value)}
          aria-label={t("session-tree.project_title")} placeholder={t("session-tree.project_title")} />
        <textarea className={textareaClass} value={notes} onChange={(e) => setNotes(e.target.value)}
          aria-label={t("session-tree.project_notes")} placeholder={t("session-tree.project_notes")} />
        <textarea className={textareaClass} value={criteria} onChange={(e) => setCriteria(e.target.value)}
          aria-label={t("session-tree.project_criteria")} placeholder={t("session-tree.project_criteria_hint")} />
        {error && <p role="alert" className="text-sm text-orange">{error}</p>}
        <Button tone="primary" type="submit" disabled={busy || !title.trim()}>{t("session-tree.project_create")}</Button>
      </form>
    </Dialog>
  );
}

function IssueDetail({ issue, workspace, busy, writable, error, dormantLoading, onLoadDormant, onClose, onAssign, onComment, onToggleDone, onDelete }: {
  issue: ProjectIssue;
  workspace: ProjectWorkspaceResponse;
  busy: boolean;
  writable: boolean;
  error: string;
  dormantLoading: boolean;
  onLoadDormant: () => Promise<void>;
  onClose: () => void;
  onAssign: (assignment: IssueAssignment) => Promise<boolean>;
  onComment: (body: string) => Promise<boolean>;
  onToggleDone: () => void;
  onDelete: () => void;
}) {
  const [instruction, setInstruction] = useState("");
  const assignee = assigneeLabel(issue);
  const [comment, setComment] = useState("");
  const [dormantRunsOpen, setDormantRunsOpen] = useState(false);
  const activeRuns = issue.runs.filter((run) => !isDormantProjectRun(run));
  const dormantRuns = issue.runs.filter((run) => isDormantProjectRun(run));
  const dormantRunCount = issue.dormant_run_count ?? dormantRuns.length;
  const assign = (assignment: IssueAssignment) => {
    const text = instruction.trim();
    void onAssign(text ? { ...assignment, instruction: text } : assignment).then((ok) => { if (ok) setInstruction(""); });
  };
  return (
    <Dialog open title={issue.title} onClose={onClose}>
      <div className="space-y-4">
        {error && <p role="alert" className="text-sm text-orange">{error}</p>}
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-medium text-ink">{t(statusLabel[issue.status])}</span>
          {assignee && <span className="text-sm text-ink-3">{assignee}</span>}
          {writable && <Button tone="secondary" size="sm" disabled={busy} onClick={onToggleDone}>
            {t(issue.done_at ? "session-tree.project_reopen" : "session-tree.project_mark_done")}
          </Button>}
        </div>
        {issue.notes && <p className="whitespace-pre-wrap text-sm text-ink-2">{issue.notes}</p>}
        {issue.done_when && issue.done_when.length > 0 && (
          <section className="text-sm text-ink-2">
            <h3 className="font-medium">{t("session-tree.project_criteria")}</h3>
            <ul className="list-disc pl-4">{issue.done_when.map((criterion, index) => <li key={index}>{criterion}</li>)}</ul>
          </section>
        )}
        {issue.pr_url && /^https?:\/\//i.test(issue.pr_url) && (
          <a className="text-sm text-accent" href={issue.pr_url} target="_blank" rel="noreferrer">{t("session-tree.project_pull_request")}</a>
        )}
        {writable && issue.delivery_pending && (
          <Button tone="secondary" disabled={busy} onClick={() => assign({ assignee_kind: "none", retry: true })}>
            {t("session-tree.project_retry_assignment")}
          </Button>
        )}
        {writable && issue.status !== "done" && !issue.delivery_pending && (
          <details open={!issue.dispatched_at} className="space-y-2">
            <summary className="cursor-pointer text-sm font-medium text-ink">{t("session-tree.project_assign")}</summary>
            <input className={inputClass} value={instruction} onChange={(e) => setInstruction(e.target.value)}
              aria-label={t("session-tree.project_instruction")} placeholder={t("session-tree.project_instruction")} />
            <div className="flex flex-wrap gap-2">
              <Button tone="secondary" size="sm" disabled={busy} onClick={() => assign({ assignee_kind: "master" })}>{t(tabLabel.master)}</Button>
              {workspace.node_pools.map((pool) => (
                <Button key={pool.id} tone="secondary" size="sm" disabled={busy}
                  onClick={() => assign({ assignee_kind: "pool", pool_id: pool.id })}>{pool.name}</Button>
              ))}
              {workspace.roles.map((role) => (
                <Button key={role.id} tone="secondary" size="sm" disabled={busy}
                  onClick={() => assign({ assignee_kind: "role", role_id: role.id })}>@{role.name}</Button>
              ))}
              {!issue.runs.some((run) => run.active) && issue.dispatched_at && (
                <Button tone="secondary" size="sm" disabled={busy} onClick={() => assign({ assignee_kind: "none" })}>{t("session-tree.project_unassign")}</Button>
              )}
            </div>
            {workspace.sessions.some((row) => !row.issue_id) && <details className="space-y-2">
              <summary className="cursor-pointer text-sm text-ink-2">{t("session-tree.project_existing_agent")}</summary>
              <div className="flex flex-wrap gap-2">
                {workspace.sessions.filter((row) => !row.issue_id).map((row) => (
                  <Button key={sessionKey(row)} tone="secondary" size="sm" disabled={busy} onClick={() => assign({
                    assignee_kind: "agent", machine_id: row.machine_id, session_id: row.session_id,
                  })}>{row.title || t("session-tree.project_agent")}</Button>
                ))}
              </div>
            </details>}
          </details>
        )}
        {(activeRuns.length > 0 || dormantRunCount > 0) && <section className="space-y-2">
          <h3 className="text-sm font-medium text-ink">
            {t("session-tree.project_runs")}{activeRuns.length > 0 ? ` (${activeRuns.length})` : ""}
          </h3>
          <div className="flex flex-wrap gap-2">
            {activeRuns.map((run) => (
              <Button key={sessionKey(run)} tone="secondary" size="sm" onClick={() => openSession(run)}>{run.title || t("session-tree.project_agent")}</Button>
            ))}
          </div>
          {dormantRunCount > 0 && (
            <div className="pt-1">
              <button
                type="button"
                data-testid="issue-dormant-runs-toggle"
                aria-expanded={dormantRunsOpen}
                disabled={dormantLoading}
                onClick={() => {
                  if (dormantRunsOpen) {
                    setDormantRunsOpen(false);
                  } else {
                    setDormantRunsOpen(true);
                    void onLoadDormant();
                  }
                }}
                className="inline-flex items-center gap-1 text-xs text-ink-3 hover:text-ink-2 disabled:opacity-60"
              >
                <Icon name={dormantRunsOpen ? "chevron" : "chevronRight"} size={11} />
                <span>
                  {dormantLoading
                    ? t("session-tree.loading_dormant_sessions")
                    : dormantRunsOpen
                      ? t("session-tree.hide_dormant_sessions")
                      : t("session-tree.show_dormant_sessions", { count: dormantRunCount })}
                </span>
              </button>
              {dormantRunsOpen && dormantRuns.length > 0 && (
                <div className="mt-2 flex flex-wrap gap-2 opacity-75">
                  {dormantRuns.map((run) => (
                    <Button key={sessionKey(run)} tone="secondary" size="sm" onClick={() => openSession(run)}>{run.title || t("session-tree.project_agent")}</Button>
                  ))}
                </div>
              )}
            </div>
          )}
        </section>}
        {issue.comments.length > 0 && <section className="space-y-2">
          <h3 className="text-sm font-medium text-ink">{t("session-tree.project_comments")}</h3>
          {issue.comments.map((entry) => <p key={entry.id} className="whitespace-pre-wrap text-sm text-ink-2">{entry.body}</p>)}
        </section>}
        {writable && <form className="flex items-center gap-2" onSubmit={(e) => {
          e.preventDefault();
          const body = comment.trim();
          if (body && !busy) void onComment(body).then((ok) => { if (ok) setComment(""); });
        }}>
          <input className={cx(inputClass, "min-w-0 flex-1")} value={comment} onChange={(e) => setComment(e.target.value)}
            aria-label={t("session-tree.project_comment")} placeholder={t("session-tree.project_comment")} />
          <Button tone="primary" type="submit" disabled={busy || !comment.trim()}>{t("session-tree.project_send")}</Button>
        </form>}
        {writable && <Button tone="danger" size="sm" disabled={busy} onClick={onDelete}>{t("session-tree.project_delete_issue")}</Button>}
      </div>
    </Dialog>
  );
}
