import { useCallback, useEffect, useMemo, useState } from "react";
import { currentLanguage } from "../../i18n";
import { navigate } from "../../lib/router";
import { Button, cx, IconButton } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import {
  assignProjectIssue,
  commentProjectIssue,
  createProjectFolder,
  createProjectIssue,
  deleteAgentRole,
  deleteProjectIssue,
  getProjectFolderWorkspace,
  listProjectFolders,
  moveProjectSession,
  promoteProjectSession,
  saveAgentRole,
  updateProjectIssue,
  type AgentRoleRecord,
  type IssueAssigneeKind,
  type IssueStatus,
  type NodePoolSummary,
  type ProjectFolderSummary,
  type ProjectIssue,
  type ProjectSessionRow,
  type ProjectWorkspaceResponse,
  type RoleScope,
  type RoleWorkspaceMode,
} from "./projects-api";

type ProjectSubTab = "issues" | "master" | "sessions" | "config";
type IssuesLayout = "list" | "board";

const ISSUE_STATUSES: IssueStatus[] = ["needs_you", "in_review", "in_progress", "backlog", "done"];

function statusText(st: IssueStatus, isZh: boolean): string {
  switch (st) {
    case "needs_you":
      return isZh ? "需要你" : "Needs You";
    case "in_review":
      return isZh ? "待验收" : "In Review";
    case "in_progress":
      return isZh ? "进行中" : "In Progress";
    case "backlog":
      return isZh ? "待分配" : "Backlog";
    case "done":
      return isZh ? "已完成" : "Done";
  }
}

function statusDot(st: IssueStatus): string {
  switch (st) {
    case "needs_you":
      return "bg-orange";
    case "in_review":
      return "bg-accent";
    case "in_progress":
      return "bg-green";
    case "done":
      return "bg-ink-3";
    default:
      return "bg-ink-3";
  }
}

function assigneeText(issue: ProjectIssue, isZh: boolean): string {
  if (issue.assignee_kind === "master") return "Project Master";
  if (issue.assignee_kind === "role") return `@${issue.assignee_role_name || issue.assignee_role_id || "Role"}`;
  if (issue.assignee_kind === "pool") return issue.assignee_pool_name || issue.assignee_pool_id || (isZh ? "执行池" : "Pool");
  return isZh ? "未指派" : "Unassigned";
}

export interface ProjectFoldersPanelProps {
  onToggleSidebar?: () => void;
  onSwitchToSessionTree: () => void;
}

export function ProjectFoldersPanel({ onToggleSidebar, onSwitchToSessionTree }: ProjectFoldersPanelProps) {
  const isZh = currentLanguage() !== "en";

  const [projects, setProjects] = useState<ProjectFolderSummary[]>([]);
  const [nodePools, setNodePools] = useState<NodePoolSummary[]>([]);
  const [canWrite, setCanWrite] = useState(true);

  const [activeProjectId, setActiveProjectId] = useState<string | null>(null);
  const [workspace, setWorkspace] = useState<ProjectWorkspaceResponse | null>(null);
  const [subTab, setSubTab] = useState<ProjectSubTab>("issues");
  const [issuesLayout, setIssuesLayout] = useState<IssuesLayout>("list");
  const [selectedIssueId, setSelectedIssueId] = useState<string | null>(null);

  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  // Quick create project folder
  const [creatingProj, setCreatingProj] = useState(false);
  const [projName, setProjName] = useState("");
  const [projFolders, setProjFolders] = useState("");
  const [projPool, setProjPool] = useState("");

  // Quick create Issue
  const [creatingIssue, setCreatingIssue] = useState(false);
  const [issueTitle, setIssueTitle] = useState("");
  const [issueNotes, setIssueNotes] = useState("");
  const [issueCriteria, setIssueCriteria] = useState("");
  const [issueAssigneeKind, setIssueAssigneeKind] = useState<IssueAssigneeKind>("none");
  const [issueRoleId, setIssueRoleId] = useState("");
  const [issuePoolId, setIssuePoolId] = useState("");

  // Issue comment
  const [commentText, setCommentText] = useState("");

  // Session move
  const [movingKey, setMovingKey] = useState<string | null>(null);
  const [moveTargetId, setMoveTargetId] = useState("");
  const [moveRemember, setMoveRemember] = useState(true);

  // Role extension quick creator
  const [creatingRole, setCreatingRole] = useState(false);
  const [roleName, setRoleName] = useState("");
  const [roleScope, setRoleScope] = useState<RoleScope>("project");
  const [roleAgentsMD, setRoleAgentsMD] = useState("");
  const [roleSkills, setRoleSkills] = useState("");
  const [roleMCPs, setRoleMCPs] = useState("");
  const [rolePool, setRolePool] = useState("");
  const [roleWsMode, setRoleWsMode] = useState<RoleWorkspaceMode>("isolated_worktree");

  const loadRoot = useCallback(async () => {
    const res = await listProjectFolders();
    setProjects(res.projects ?? []);
    setNodePools(res.node_pools ?? []);
    setCanWrite(res.can_write !== false);
  }, []);

  const loadProject = useCallback(async (pid: string) => {
    const ws = await getProjectFolderWorkspace(pid);
    setWorkspace(ws);
    if (ws.projects?.length) setProjects(ws.projects);
    if (ws.node_pools?.length) setNodePools(ws.node_pools);
    setCanWrite(ws.can_write !== false);
  }, []);

  const refresh = useCallback(
    async (pid = activeProjectId) => {
      setError(null);
      try {
        if (pid) {
          await loadProject(pid);
        } else {
          await loadRoot();
        }
      } catch (e) {
        setError(e instanceof Error ? e.message : String(e));
      }
    },
    [activeProjectId, loadProject, loadRoot],
  );

  useEffect(() => {
    void refresh(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const drillIntoProject = async (pid: string) => {
    setActiveProjectId(pid);
    setSubTab("issues");
    setSelectedIssueId(null);
    setCreatingIssue(false);
    setCreatingRole(false);
    await refresh(pid);
  };

  const goRoot = async () => {
    setActiveProjectId(null);
    setWorkspace(null);
    setSelectedIssueId(null);
    setCreatingIssue(false);
    await refresh(null);
  };

  const visibleRoles: AgentRoleRecord[] = workspace?.roles ?? [];
  const selectedIssue = useMemo(
    () => (workspace?.issues ?? []).find((i) => i.id === selectedIssueId) ?? null,
    [selectedIssueId, workspace],
  );

  const handleCreateProject = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!projName.trim() || busy) return;
    setBusy(true);
    setError(null);
    try {
      await createProjectFolder({
        name: projName.trim(),
        folders: projFolders
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
        pool_id: projPool || undefined,
        start_now: true,
      });
      setProjName("");
      setProjFolders("");
      setProjPool("");
      setCreatingProj(false);
      await loadRoot();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handleCreateIssue = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!activeProjectId || !issueTitle.trim() || busy) return;
    setBusy(true);
    setError(null);
    try {
      const res = await createProjectIssue(activeProjectId, {
        title: issueTitle.trim(),
        notes: issueNotes.trim() || undefined,
        done_when: issueCriteria
          .split("\n")
          .map((s) => s.trim())
          .filter(Boolean),
        assignee_kind: issueAssigneeKind,
        role_id: issueAssigneeKind === "role" ? issueRoleId || visibleRoles[0]?.id : undefined,
        pool_id: issueAssigneeKind === "pool" ? issuePoolId || workspace?.project.default_pool_id : undefined,
      });
      setIssueTitle("");
      setIssueNotes("");
      setIssueCriteria("");
      setIssueAssigneeKind("none");
      setCreatingIssue(false);
      await loadProject(activeProjectId);
      if (res.issue?.id) setSelectedIssueId(res.issue.id);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handleAssign = async (issue: ProjectIssue, kind: IssueAssigneeKind, opts?: { roleId?: string; poolId?: string }) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await assignProjectIssue(issue.project_id, issue.id, {
        assignee_kind: kind,
        role_id: kind === "role" ? opts?.roleId : undefined,
        pool_id: kind === "pool" ? opts?.poolId : undefined,
      });
      await loadProject(issue.project_id);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handleStatusChange = async (issue: ProjectIssue, status: IssueStatus) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await updateProjectIssue(issue.project_id, issue.id, { status });
      await loadProject(issue.project_id);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handleDeleteIssue = async (issue: ProjectIssue) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await deleteProjectIssue(issue.project_id, issue.id);
      setSelectedIssueId(null);
      await loadProject(issue.project_id);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handleComment = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!selectedIssue || !commentText.trim() || busy) return;
    setBusy(true);
    setError(null);
    try {
      await commentProjectIssue(selectedIssue.project_id, selectedIssue.id, commentText.trim());
      setCommentText("");
      await loadProject(selectedIssue.project_id);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handleMoveSession = async (row: ProjectSessionRow) => {
    if (!activeProjectId || !moveTargetId || busy) return;
    setBusy(true);
    setError(null);
    try {
      await moveProjectSession(activeProjectId, row.machine_id, row.session_id, {
        target_project_id: moveTargetId,
        remember_folder: moveRemember,
      });
      setMovingKey(null);
      await loadProject(activeProjectId);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handlePromoteSession = async (row: ProjectSessionRow) => {
    if (!activeProjectId || busy) return;
    setBusy(true);
    setError(null);
    try {
      const res = await promoteProjectSession(activeProjectId, row.machine_id, row.session_id, {
        title: row.title || row.session_id,
      });
      await loadProject(activeProjectId);
      setSubTab("issues");
      if (res.issue?.id) setSelectedIssueId(res.issue.id);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handleCreateRole = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!roleName.trim() || busy) return;
    setBusy(true);
    setError(null);
    try {
      const effScope: RoleScope = activeProjectId && activeProjectId !== "general" ? roleScope : "global";
      await saveAgentRole({
        name: roleName.trim(),
        scope: effScope,
        project_id: effScope === "project" ? activeProjectId ?? undefined : undefined,
        agents_md: roleAgentsMD.trim() || undefined,
        skills: roleSkills
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
        mcp_servers: roleMCPs
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
        pool_id: rolePool || undefined,
        workspace_mode: roleWsMode,
      });
      setRoleName("");
      setRoleAgentsMD("");
      setRoleSkills("");
      setRoleMCPs("");
      setRolePool("");
      setCreatingRole(false);
      if (activeProjectId) await loadProject(activeProjectId);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const handleDeleteRole = async (role: AgentRoleRecord) => {
    if (role.builtin || busy) return;
    setBusy(true);
    setError(null);
    try {
      await deleteAgentRole(role.id);
      if (activeProjectId) await loadProject(activeProjectId);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };

  const currentProject = workspace?.project ?? null;

  return (
    <div className="flex h-full flex-col bg-page">
      {/* Native Persona h-12 Breadcrumb Top Bar */}
      <header className="flex h-12 shrink-0 items-center gap-2 border-b border-line bg-surface px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label="Sidebar" onClick={onToggleSidebar} className="lg:hidden" />}
        {activeProjectId && <IconButton icon="chevronLeft" label="Back" onClick={() => void goRoot()} />}
        <Icon name={activeProjectId ? "folder" : "workflow"} size={16} className="shrink-0 text-accent" />

        <nav className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto text-sm">
          <button
            type="button"
            onClick={() => void goRoot()}
            className={cx(
              "shrink-0 rounded-control px-1.5 py-0.5 transition-colors hover:bg-field",
              !activeProjectId ? "font-semibold text-ink" : "text-ink-3 hover:text-ink",
            )}
          >
            {isZh ? "项目文件夹" : "Projects"}
          </button>
          {currentProject && (
            <>
              <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
              <span className="max-w-[200px] truncate font-semibold text-ink">
                {currentProject.is_general ? (isZh ? "未分拣 / 通用" : "General / Unfiled") : currentProject.name}
              </span>
              {currentProject.folders?.[0] && (
                <span className="ml-1 hidden truncate font-mono text-[11px] text-ink-3 md:inline">
                  {currentProject.folders[0]}
                </span>
              )}
            </>
          )}
        </nav>

        <div className="flex shrink-0 items-center gap-1.5">
          {!activeProjectId ? (
            <>
              <div className="flex items-center rounded-control border border-line bg-field p-0.5">
                <span className="rounded-control bg-surface px-2 py-0.5 text-xs font-medium text-ink">
                  {isZh ? "项目" : "Projects"}
                </span>
                <button
                  type="button"
                  onClick={onSwitchToSessionTree}
                  className="rounded-control px-2 py-0.5 text-xs text-ink-3 transition-colors hover:text-ink"
                >
                  {isZh ? "会话树" : "Sessions"}
                </button>
              </div>
              {canWrite && (
                <Button tone="primary" size="sm" onClick={() => setCreatingProj((v) => !v)}>
                  + {isZh ? "新建项目" : "New Project"}
                </Button>
              )}
            </>
          ) : (
            <>
              <div className="flex items-center rounded-control border border-line bg-field p-0.5">
                {(["issues", "master", "sessions", "config"] as ProjectSubTab[]).map((tab) => (
                  <button
                    key={tab}
                    type="button"
                    onClick={() => setSubTab(tab)}
                    className={cx(
                      "rounded-control px-2 py-0.5 text-xs transition-colors",
                      subTab === tab ? "bg-surface font-medium text-ink" : "text-ink-3 hover:text-ink",
                    )}
                  >
                    {tab === "issues"
                      ? `Issues (${workspace?.issues.length ?? 0})`
                      : tab === "master"
                        ? "Master"
                        : tab === "sessions"
                          ? isZh
                            ? `分拣会话 (${workspace?.sessions.length ?? 0})`
                            : `Sessions (${workspace?.sessions.length ?? 0})`
                          : isZh
                            ? `角色与配置 (${visibleRoles.length})`
                            : `Roles & Config`}
                  </button>
                ))}
              </div>
              {canWrite && (
                <Button
                  tone="primary"
                  size="sm"
                  onClick={() => {
                    setSubTab("issues");
                    setCreatingIssue(true);
                  }}
                >
                  + {isZh ? "新建 Issue" : "New Issue"}
                </Button>
              )}
            </>
          )}
        </div>
      </header>

      {error && (
        <div className="border-b border-line bg-surface px-4 py-2 text-xs text-red">
          {error}
        </div>
      )}

      {/* ROOT VIEW: Project Folders List */}
      {!activeProjectId && (
        <div className="flex-1 overflow-y-auto p-3 sm:p-4 space-y-3">
          {creatingProj && (
            <form onSubmit={handleCreateProject} className="rounded-card border border-line bg-surface p-3 space-y-2 text-xs">
              <div className="font-medium text-ink">{isZh ? "新建顶级项目文件夹" : "New Project Folder"}</div>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                <input
                  type="text"
                  value={projName}
                  onChange={(e) => setProjName(e.target.value)}
                  placeholder={isZh ? "项目名称" : "Project name"}
                  className="rounded-control bg-field px-2.5 py-1.5 text-ink outline-none focus:ring-2 focus:ring-accent"
                  required
                />
                <input
                  type="text"
                  value={projFolders}
                  onChange={(e) => setProjFolders(e.target.value)}
                  placeholder={isZh ? "目录映射（逗号分隔）" : "Folder paths (comma-separated)"}
                  className="rounded-control bg-field px-2.5 py-1.5 font-mono text-ink outline-none focus:ring-2 focus:ring-accent"
                />
                <select
                  value={projPool}
                  onChange={(e) => setProjPool(e.target.value)}
                  className="rounded-control bg-field px-2.5 py-1.5 text-ink"
                >
                  <option value="">{isZh ? "默认执行池（可选）" : "Default pool (optional)"}</option>
                  {nodePools.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name}
                    </option>
                  ))}
                </select>
              </div>
              <div className="flex justify-end gap-1.5">
                <Button tone="secondary" size="sm" onClick={() => setCreatingProj(false)}>
                  {isZh ? "取消" : "Cancel"}
                </Button>
                <Button tone="primary" size="sm" type="submit" disabled={busy}>
                  {isZh ? "创建" : "Create"}
                </Button>
              </div>
            </form>
          )}

          <div className="overflow-hidden rounded-card border border-line bg-surface">
            <div className="flex items-center border-b border-line bg-page px-3.5 py-2 text-[11px] font-medium text-ink-3">
              <span className="flex-1">{isZh ? "项目文件夹" : "Project Folder"}</span>
              <span className="hidden w-44 shrink-0 sm:block">{isZh ? "映射目录 / 默认池" : "Folders / Pool"}</span>
              <span className="hidden w-28 shrink-0 md:block">Master</span>
              <span className="w-32 shrink-0">Issues</span>
              <span className="w-16 shrink-0 text-right">{isZh ? "会话" : "Sessions"}</span>
            </div>
            <div className="divide-y divide-line">
              {projects.map((p) => (
                <button
                  key={p.id}
                  type="button"
                  onClick={() => void drillIntoProject(p.id)}
                  className="flex w-full items-center gap-3 px-3.5 py-2.5 text-left transition-colors hover:bg-hover"
                >
                  <Icon name={p.is_general ? "inbox" : "folder"} size={16} className={p.is_general ? "text-ink-3" : "text-accent"} />
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1 text-sm font-medium text-ink">
                      <span className="truncate">{p.is_general ? (isZh ? "未分拣 / 通用" : "General / Unfiled") : p.name}</span>
                      <Icon name="chevronRight" size={12} className="shrink-0 text-ink-3" />
                    </div>
                    {p.description && <div className="truncate text-xs text-ink-3">{p.description}</div>}
                  </div>
                  <div className="hidden w-44 shrink-0 sm:block">
                    <div className="truncate font-mono text-[11px] text-ink-2">{p.folders?.[0] || "—"}</div>
                    {p.default_pool_id && <div className="truncate text-[11px] text-ink-3">{p.default_pool_id}</div>}
                  </div>
                  <div className="hidden w-28 shrink-0 md:block">
                    <span className="rounded-control bg-field px-1.5 py-0.5 text-[11px] text-ink-2">
                      {p.master_status}
                    </span>
                  </div>
                  <div className="flex w-32 shrink-0 items-center gap-1 text-[11px]">
                    {p.issue_counts.needs_you + p.issue_counts.in_review > 0 && (
                      <span className="rounded-control bg-accent/10 px-1.5 py-0.5 font-medium text-accent">
                        {p.issue_counts.needs_you + p.issue_counts.in_review} {isZh ? "待处理" : "attention"}
                      </span>
                    )}
                    <span className="text-ink-3">{p.issue_counts.open} {isZh ? "开放" : "open"}</span>
                  </div>
                  <div className="w-16 shrink-0 text-right font-mono text-[11px] tabular-nums text-ink-3">
                    {p.session_count}
                  </div>
                </button>
              ))}
            </div>
          </div>
        </div>
      )}

      {/* DRILLED PROJECT VIEW */}
      {activeProjectId && currentProject && (
        <div className="flex min-h-0 flex-1 overflow-hidden">
          <div className="flex min-w-0 flex-1 flex-col overflow-y-auto p-3 sm:p-4 space-y-3">
            {/* Inline New Issue Bar */}
            {creatingIssue && subTab === "issues" && (
              <form onSubmit={handleCreateIssue} className="rounded-card border border-line bg-surface p-3 space-y-2 text-xs">
                <div className="flex items-center justify-between">
                  <span className="font-medium text-ink">{isZh ? "新建 Issue" : "New Issue"}</span>
                  <button type="button" onClick={() => setCreatingIssue(false)} className="text-ink-3 hover:text-ink">
                    ✕
                  </button>
                </div>
                <input
                  type="text"
                  value={issueTitle}
                  onChange={(e) => setIssueTitle(e.target.value)}
                  placeholder={isZh ? "Issue 标题" : "Issue title"}
                  className="w-full rounded-control bg-field px-2.5 py-1.5 text-sm text-ink outline-none focus:ring-2 focus:ring-accent"
                  autoFocus
                  required
                />
                <textarea
                  value={issueNotes}
                  onChange={(e) => setIssueNotes(e.target.value)}
                  placeholder={isZh ? "描述与约束（可选）" : "Notes (optional)"}
                  rows={2}
                  className="w-full rounded-control bg-field px-2.5 py-1.5 text-ink outline-none focus:ring-2 focus:ring-accent"
                />
                <textarea
                  value={issueCriteria}
                  onChange={(e) => setIssueCriteria(e.target.value)}
                  placeholder={isZh ? "验收标准（每行一条，可选）" : "Acceptance criteria (one per line)"}
                  rows={2}
                  className="w-full rounded-control bg-field px-2.5 py-1.5 text-ink outline-none focus:ring-2 focus:ring-accent"
                />
                <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                  <div className="flex flex-wrap items-center gap-1.5">
                    {(["none", "master", "role", "pool"] as IssueAssigneeKind[]).map((k) => (
                      <button
                        key={k}
                        type="button"
                        onClick={() => setIssueAssigneeKind(k)}
                        className={cx(
                          "rounded-control border px-2 py-0.5 text-xs",
                          issueAssigneeKind === k ? "border-accent bg-accent/10 font-medium text-accent" : "border-line text-ink-2",
                        )}
                      >
                        {k === "none"
                          ? isZh
                            ? "未指派"
                            : "Backlog"
                          : k === "master"
                            ? "Project Master"
                            : k === "role"
                              ? isZh
                                ? "智能体角色"
                                : "Agent Role"
                              : isZh
                                ? "执行池"
                                : "Pool"}
                      </button>
                    ))}
                    {issueAssigneeKind === "role" && (
                      <select
                        value={issueRoleId || visibleRoles[0]?.id || ""}
                        onChange={(e) => setIssueRoleId(e.target.value)}
                        className="rounded-control border border-line bg-field px-2 py-0.5 text-ink"
                      >
                        {visibleRoles.map((r) => (
                          <option key={r.id} value={r.id}>
                            @{r.name} ({r.scope === "project" ? (isZh ? "本项目" : "Project") : isZh ? "通用" : "Global"})
                          </option>
                        ))}
                      </select>
                    )}
                    {issueAssigneeKind === "pool" && (
                      <select
                        value={issuePoolId}
                        onChange={(e) => setIssuePoolId(e.target.value)}
                        className="rounded-control border border-line bg-field px-2 py-0.5 text-ink"
                      >
                        <option value="">{isZh ? "项目默认池" : "Project default pool"}</option>
                        {nodePools.map((p) => (
                          <option key={p.id} value={p.id}>
                            {p.name}
                          </option>
                        ))}
                      </select>
                    )}
                  </div>
                  <Button tone="primary" size="sm" type="submit" disabled={busy}>
                    {issueAssigneeKind === "none" ? (isZh ? "创建" : "Create") : isZh ? "创建并派发" : "Create & Assign"}
                  </Button>
                </div>
              </form>
            )}

            {/* SUB-TAB 1: ISSUES */}
            {subTab === "issues" && (
              <>
                <div className="flex items-center justify-between text-xs text-ink-3">
                  <span>{isZh ? "仅包含人主动创建或显式转正的 Issue" : "Owner-initiated and promoted Issues only"}</span>
                  <div className="flex items-center rounded-control border border-line bg-field p-0.5">
                    <button
                      type="button"
                      onClick={() => setIssuesLayout("list")}
                      className={cx("rounded-control px-2 py-0.5", issuesLayout === "list" ? "bg-surface text-ink" : "text-ink-3")}
                    >
                      {isZh ? "列表" : "List"}
                    </button>
                    <button
                      type="button"
                      onClick={() => setIssuesLayout("board")}
                      className={cx("rounded-control px-2 py-0.5", issuesLayout === "board" ? "bg-surface text-ink" : "text-ink-3")}
                    >
                      {isZh ? "看板" : "Board"}
                    </button>
                  </div>
                </div>

                {(workspace?.issues ?? []).length === 0 ? (
                  <div className="rounded-card border border-dashed border-line bg-surface py-12 text-center text-xs text-ink-3">
                    {isZh ? "当前项目还没有 Issue，点击右上角「+ 新建 Issue」开始分配任务。" : "No issues yet. Click + New Issue to create one."}
                  </div>
                ) : issuesLayout === "list" ? (
                  <div className="divide-y divide-line overflow-hidden rounded-card border border-line bg-surface">
                    {(workspace?.issues ?? []).map((issue) => (
                      <button
                        key={issue.id}
                        type="button"
                        onClick={() => setSelectedIssueId(issue.id)}
                        className={cx(
                          "flex w-full items-center justify-between gap-3 px-3.5 py-2.5 text-left transition-colors",
                          selectedIssueId === issue.id ? "bg-field" : "hover:bg-hover",
                        )}
                      >
                        <div className="flex min-w-0 items-center gap-2.5">
                          <span className={cx("h-2 w-2 shrink-0 rounded-full", statusDot(issue.status))} />
                          <span className="truncate text-sm font-medium text-ink">{issue.title}</span>
                        </div>
                        <div className="flex shrink-0 items-center gap-2 text-xs">
                          <span className="rounded-control bg-field px-2 py-0.5 text-ink-2">{assigneeText(issue, isZh)}</span>
                          <span className="w-14 text-right text-ink-3">{statusText(issue.status, isZh)}</span>
                        </div>
                      </button>
                    ))}
                  </div>
                ) : (
                  <div className="grid grid-cols-1 gap-2.5 md:grid-cols-3 xl:grid-cols-5">
                    {ISSUE_STATUSES.map((st) => {
                      const col = (workspace?.issues ?? []).filter((i) => i.status === st);
                      return (
                        <div key={st} className="rounded-card border border-line bg-surface p-2 space-y-2">
                          <div className="flex items-center justify-between px-1 text-xs font-medium text-ink-2">
                            <span>{statusText(st, isZh)}</span>
                            <span className="text-ink-3">{col.length}</span>
                          </div>
                          {col.map((issue) => (
                            <button
                              key={issue.id}
                              type="button"
                              onClick={() => setSelectedIssueId(issue.id)}
                              className="w-full rounded-control border border-line bg-page p-2 text-left text-xs hover:border-accent"
                            >
                              <div className="line-clamp-2 font-medium text-ink">{issue.title}</div>
                              <div className="mt-1.5 text-[11px] text-ink-3">{assigneeText(issue, isZh)}</div>
                            </button>
                          ))}
                        </div>
                      );
                    })}
                  </div>
                )}
              </>
            )}

            {/* SUB-TAB 2: MASTER */}
            {subTab === "master" && (
              <div className="max-w-2xl rounded-card border border-line bg-surface p-4 space-y-3">
                <div className="flex items-center justify-between">
                  <div>
                    <div className="text-sm font-semibold text-ink">
                      {currentProject.master_name || (isZh ? "未绑定 Project Master" : "No Project Master")}
                    </div>
                    <div className="text-xs text-ink-3">{currentProject.master_status}</div>
                  </div>
                  {currentProject.master_id && (
                    <Button tone="primary" size="sm" onClick={() => navigate({ name: "persona", sid: currentProject.master_id })}>
                      {isZh ? "打开 Master 对话" : "Open Master Chat"}
                    </Button>
                  )}
                </div>
              </div>
            )}

            {/* SUB-TAB 3: ROUTED SESSIONS */}
            {subTab === "sessions" && (
              <div className="divide-y divide-line overflow-hidden rounded-card border border-line bg-surface">
                {(workspace?.sessions ?? []).length === 0 ? (
                  <div className="py-10 text-center text-xs text-ink-3">
                    {isZh ? "当前文件夹没有活跃的分拣会话" : "No routed sessions in this folder"}
                  </div>
                ) : (
                  (workspace?.sessions ?? []).map((row) => {
                    const key = `${row.machine_id}/${row.session_id}`;
                    const isMoving = movingKey === key;
                    return (
                      <div key={key} className="space-y-2 px-3.5 py-2.5">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="min-w-0 flex-1">
                            <button
                              type="button"
                              onClick={() => navigate({ name: "session", mid: row.machine_id, sid: row.session_id })}
                              className="truncate text-sm font-medium text-ink hover:underline"
                            >
                              {row.title || row.session_id}
                            </button>
                            <div className="flex flex-wrap items-center gap-2 text-[11px] text-ink-3">
                              <span>{row.machine_id}</span>
                              {row.cwd && <span className="truncate font-mono">{row.cwd}</span>}
                              <span className="rounded-control bg-field px-1.5 py-0.5">{row.source}</span>
                            </div>
                          </div>
                          {canWrite && (
                            <div className="flex items-center gap-1.5 text-xs">
                              {!row.issue_id && (
                                <Button tone="secondary" size="sm" disabled={busy} onClick={() => void handlePromoteSession(row)}>
                                  {isZh ? "转为 Issue" : "Promote to Issue"}
                                </Button>
                              )}
                              <Button
                                tone="secondary"
                                size="sm"
                                onClick={() => {
                                  setMovingKey(isMoving ? null : key);
                                  setMoveTargetId(projects.find((p) => p.id !== activeProjectId)?.id ?? "general");
                                }}
                              >
                                {isZh ? "移入项目" : "Move"}
                              </Button>
                            </div>
                          )}
                        </div>
                        {isMoving && (
                          <div className="flex flex-wrap items-center gap-2 rounded-control bg-field p-2 text-xs">
                            <select
                              value={moveTargetId}
                              onChange={(e) => setMoveTargetId(e.target.value)}
                              className="rounded-control border border-line bg-surface px-2 py-1 text-ink"
                            >
                              {projects
                                .filter((p) => p.id !== activeProjectId)
                                .map((p) => (
                                  <option key={p.id} value={p.id}>
                                    {p.is_general ? (isZh ? "未分拣 / 通用" : "General / Unfiled") : p.name}
                                  </option>
                                ))}
                            </select>
                            {row.cwd && moveTargetId !== "general" && (
                              <label className="flex items-center gap-1 text-ink-2">
                                <input type="checkbox" checked={moveRemember} onChange={(e) => setMoveRemember(e.target.checked)} />
                                <span>{isZh ? "记住目录映射" : "Remember folder mapping"}</span>
                              </label>
                            )}
                            <Button tone="primary" size="sm" disabled={busy} onClick={() => void handleMoveSession(row)}>
                              {isZh ? "确认" : "Confirm"}
                            </Button>
                          </div>
                        )}
                      </div>
                    );
                  })
                )}
              </div>
            )}

            {/* SUB-TAB 4: ROLES EXTENSION & PROJECT MAPPINGS */}
            {subTab === "config" && (
              <div className="max-w-3xl space-y-4">
                <div className="rounded-card border border-line bg-surface p-4 space-y-3">
                  <div className="flex items-center justify-between">
                    <div>
                      <div className="text-sm font-semibold text-ink">
                        {isZh ? "智能体角色（Role 扩展）" : "Agent Roles (Extension)"}
                      </div>
                      <div className="text-xs text-ink-3">
                        {isZh
                          ? "注入额外 AGENTS.md + Skills + MCP；项目内 Role 仅本项目可见并可覆盖同名通用 Role。"
                          : "Injects extra AGENTS.md + Skills + MCP at session launch. Project roles stay scoped and override global roles by name."}
                      </div>
                    </div>
                    {canWrite && (
                      <Button tone="primary" size="sm" onClick={() => setCreatingRole((v) => !v)}>
                        + {isZh ? "新建角色" : "New Role"}
                      </Button>
                    )}
                  </div>

                  {creatingRole && (
                    <form onSubmit={handleCreateRole} className="rounded-control border border-line bg-page p-3 space-y-2 text-xs">
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                        <input
                          type="text"
                          value={roleName}
                          onChange={(e) => setRoleName(e.target.value)}
                          placeholder={isZh ? "角色名（如 Go Maintainer）" : "Role name"}
                          className="rounded-control bg-surface border border-line px-2.5 py-1.5 text-ink"
                          required
                        />
                        <select
                          value={activeProjectId === "general" ? "global" : roleScope}
                          disabled={activeProjectId === "general"}
                          onChange={(e) => setRoleScope(e.target.value as RoleScope)}
                          className="rounded-control bg-surface border border-line px-2.5 py-1.5 text-ink"
                        >
                          <option value="project">{isZh ? "本项目专属（Project）" : "Project-scoped"}</option>
                          <option value="global">{isZh ? "全局通用（Global）" : "Global"}</option>
                        </select>
                        <select
                          value={roleWsMode}
                          onChange={(e) => setRoleWsMode(e.target.value as RoleWorkspaceMode)}
                          className="rounded-control bg-surface border border-line px-2.5 py-1.5 text-ink"
                        >
                          <option value="isolated_worktree">{isZh ? "隔离 worktree（可写）" : "Isolated worktree (write)"}</option>
                          <option value="shared_ro">{isZh ? "只读共享（shared_ro）" : "Read-only (shared_ro)"}</option>
                        </select>
                      </div>
                      <textarea
                        value={roleAgentsMD}
                        onChange={(e) => setRoleAgentsMD(e.target.value)}
                        placeholder={isZh ? "额外 AGENTS.md 片段（职责、红线、代码规范）" : "Extra AGENTS.md instructions"}
                        rows={3}
                        className="w-full rounded-control bg-surface border border-line px-2.5 py-1.5 font-mono text-ink"
                      />
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                        <input
                          type="text"
                          value={roleSkills}
                          onChange={(e) => setRoleSkills(e.target.value)}
                          placeholder={isZh ? "Skills（逗号分隔）" : "Skills (comma-separated)"}
                          className="rounded-control bg-surface border border-line px-2.5 py-1.5 text-ink"
                        />
                        <input
                          type="text"
                          value={roleMCPs}
                          onChange={(e) => setRoleMCPs(e.target.value)}
                          placeholder={isZh ? "MCP Servers（逗号分隔）" : "MCP servers (comma-separated)"}
                          className="rounded-control bg-surface border border-line px-2.5 py-1.5 text-ink"
                        />
                        <select
                          value={rolePool}
                          onChange={(e) => setRolePool(e.target.value)}
                          className="rounded-control bg-surface border border-line px-2.5 py-1.5 text-ink"
                        >
                          <option value="">{isZh ? "继承项目默认池" : "Inherit project pool"}</option>
                          {nodePools.map((p) => (
                            <option key={p.id} value={p.id}>
                              {p.name}
                            </option>
                          ))}
                        </select>
                      </div>
                      <div className="flex justify-end gap-1.5">
                        <Button tone="secondary" size="sm" onClick={() => setCreatingRole(false)}>
                          {isZh ? "取消" : "Cancel"}
                        </Button>
                        <Button tone="primary" size="sm" type="submit" disabled={busy}>
                          {isZh ? "保存角色" : "Save Role"}
                        </Button>
                      </div>
                    </form>
                  )}

                  <div className="divide-y divide-line overflow-hidden rounded-control border border-line">
                    {visibleRoles.map((r) => (
                      <div key={r.id} className="flex items-start justify-between gap-3 px-3 py-2.5 text-xs">
                        <div className="min-w-0 space-y-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-semibold text-ink">@{r.name}</span>
                            <span
                              className={cx(
                                "rounded-control px-1.5 py-0.5 text-[10.5px]",
                                r.scope === "project" ? "bg-accent/10 text-accent font-medium" : "bg-field text-ink-3",
                              )}
                            >
                              {r.scope === "project" ? (isZh ? "本项目" : "project") : isZh ? "通用" : "global"}
                            </span>
                            <span className="rounded-control bg-field px-1.5 py-0.5 text-[10.5px] text-ink-3">
                              {r.workspace_mode === "shared_ro" ? "read-only" : "worktree"}
                            </span>
                          </div>
                          {r.agents_md && <div className="line-clamp-2 text-ink-2">{r.agents_md}</div>}
                          <div className="flex flex-wrap gap-2 text-[11px] text-ink-3">
                            {r.skills && r.skills.length > 0 && <span>Skills: {r.skills.join(", ")}</span>}
                            {r.mcp_servers && r.mcp_servers.length > 0 && <span>MCP: {r.mcp_servers.join(", ")}</span>}
                          </div>
                        </div>
                        {!r.builtin && canWrite && (
                          <button
                            type="button"
                            onClick={() => void handleDeleteRole(r)}
                            className="shrink-0 text-red hover:underline"
                          >
                            {isZh ? "删除" : "Delete"}
                          </button>
                        )}
                      </div>
                    ))}
                  </div>
                </div>

                <div className="rounded-card border border-line bg-surface p-4 text-xs space-y-2">
                  <div className="flex items-center justify-between">
                    <span className="font-semibold text-ink">{isZh ? "目录映射与默认配置" : "Folder Mappings"}</span>
                    <button
                      type="button"
                      onClick={() => navigate({ name: "settings" })}
                      className="text-accent hover:underline"
                    >
                      {isZh ? "打开完整路由设置 →" : "Open Routing Settings →"}
                    </button>
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    {(currentProject.folders ?? []).map((f) => (
                      <span key={f} className="rounded-control bg-field px-2 py-0.5 font-mono text-ink-2">
                        {f}
                      </span>
                    ))}
                  </div>
                </div>
              </div>
            )}
          </div>

          {/* Compact Split Detail Drawer for selected Issue */}
          {selectedIssue && (
            <aside className="flex w-92 shrink-0 flex-col border-l border-line bg-surface">
              <div className="flex h-10 items-center justify-between border-b border-line px-3.5 text-xs text-ink-3">
                <span className="font-mono">{selectedIssue.id}</span>
                <div className="flex items-center gap-2">
                  {canWrite && (
                    <button type="button" onClick={() => void handleDeleteIssue(selectedIssue)} className="text-red hover:underline">
                      {isZh ? "删除" : "Delete"}
                    </button>
                  )}
                  <button type="button" onClick={() => setSelectedIssueId(null)} className="hover:text-ink">
                    ✕
                  </button>
                </div>
              </div>
              <div className="flex-1 space-y-3.5 overflow-y-auto p-3.5 text-xs">
                <div>
                  <div className="text-sm font-semibold text-ink">{selectedIssue.title}</div>
                  {selectedIssue.notes && <p className="mt-1 whitespace-pre-wrap text-ink-2">{selectedIssue.notes}</p>}
                </div>

                <div className="rounded-control border border-line bg-page p-2.5 space-y-2">
                  <div className="flex items-center justify-between">
                    <span className="text-ink-3">{isZh ? "状态" : "Status"}</span>
                    <select
                      value={selectedIssue.status}
                      disabled={!canWrite || busy}
                      onChange={(e) => void handleStatusChange(selectedIssue, e.target.value as IssueStatus)}
                      className="rounded-control border border-line bg-surface px-2 py-0.5 text-ink"
                    >
                      {ISSUE_STATUSES.map((st) => (
                        <option key={st} value={st}>
                          {statusText(st, isZh)}
                        </option>
                      ))}
                    </select>
                  </div>
                  <div className="text-ink-3">{isZh ? "指派负责人" : "Assignee"}</div>
                  <div className="flex flex-wrap gap-1">
                    <button
                      type="button"
                      disabled={!canWrite || busy}
                      onClick={() => void handleAssign(selectedIssue, "none")}
                      className={cx(
                        "rounded-control border px-2 py-0.5",
                        selectedIssue.assignee_kind === "none" ? "border-accent bg-accent/10 text-accent font-medium" : "border-line text-ink-2",
                      )}
                    >
                      {isZh ? "未指派" : "Unassigned"}
                    </button>
                    <button
                      type="button"
                      disabled={!canWrite || busy}
                      onClick={() => void handleAssign(selectedIssue, "master")}
                      className={cx(
                        "rounded-control border px-2 py-0.5",
                        selectedIssue.assignee_kind === "master" ? "border-accent bg-accent/10 text-accent font-medium" : "border-line text-ink-2",
                      )}
                    >
                      Project Master
                    </button>
                    {visibleRoles.map((r) => (
                      <button
                        key={r.id}
                        type="button"
                        disabled={!canWrite || busy}
                        onClick={() => void handleAssign(selectedIssue, "role", { roleId: r.id })}
                        className={cx(
                          "rounded-control border px-2 py-0.5",
                          selectedIssue.assignee_kind === "role" && selectedIssue.assignee_role_id === r.id
                            ? "border-accent bg-accent/10 text-accent font-medium"
                            : "border-line text-ink-2",
                        )}
                      >
                        @{r.name}
                      </button>
                    ))}
                  </div>
                </div>

                {selectedIssue.done_when && selectedIssue.done_when.length > 0 && (
                  <div className="space-y-1">
                    <div className="font-medium text-ink-3">{isZh ? "验收标准" : "Acceptance Criteria"}</div>
                    <ul className="list-disc space-y-0.5 pl-4 text-ink-2">
                      {selectedIssue.done_when.map((c, idx) => (
                        <li key={idx}>{c}</li>
                      ))}
                    </ul>
                  </div>
                )}

                {selectedIssue.runs.length > 0 && (
                  <div className="space-y-1">
                    <div className="font-medium text-ink-3">{isZh ? "关联执行" : "Runs"}</div>
                    {selectedIssue.runs.map((run) => (
                      <button
                        key={`${run.machine_id}/${run.session_id}`}
                        type="button"
                        onClick={() => navigate({ name: "session", mid: run.machine_id, sid: run.session_id })}
                        className="flex w-full items-center justify-between rounded-control border border-line bg-page px-2.5 py-1.5 text-left hover:border-accent"
                      >
                        <span className="truncate font-medium text-ink">{run.title || run.session_id}</span>
                        <span className="text-ink-3">{run.state || (run.active ? "active" : "done")}</span>
                      </button>
                    ))}
                  </div>
                )}

                {selectedIssue.comments.length > 0 && (
                  <div className="space-y-1">
                    <div className="font-medium text-ink-3">{isZh ? "动态" : "Activity"}</div>
                    {selectedIssue.comments.map((c) => (
                      <div key={c.id} className="rounded-control border border-line bg-page px-2.5 py-1.5">
                        <span className="font-medium text-ink-2">{c.author}: </span>
                        <span className="text-ink">{c.body}</span>
                      </div>
                    ))}
                  </div>
                )}
              </div>

              {canWrite && (
                <form onSubmit={handleComment} className="flex gap-1.5 border-t border-line p-2.5">
                  <input
                    type="text"
                    value={commentText}
                    onChange={(e) => setCommentText(e.target.value)}
                    placeholder={isZh ? "发指令或回复…" : "Reply or steer…"}
                    className="min-w-0 flex-1 rounded-control bg-field px-2.5 py-1.5 text-xs text-ink outline-none focus:ring-2 focus:ring-accent"
                  />
                  <Button tone="primary" size="sm" type="submit" disabled={busy || !commentText.trim()}>
                    {isZh ? "发送" : "Send"}
                  </Button>
                </form>
              )}
            </aside>
          )}
        </div>
      )}
    </div>
  );
}
