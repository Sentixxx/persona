import React, { useEffect, useMemo, useState } from "react";
import {
  aggregateWorkSessions,
  deleteWorkIssue,
  deleteWorkProject,
  deleteWorkResource,
  deleteWorkSession,
  resolvePool,
  saveWorkIssue,
  saveWorkProject,
  saveWorkResource,
  saveWorkSession,
  startSession,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type ExecutionTopologyView,
  type MachineSummary,
  type WorkIssue,
  type WorkIssueStatus,
  type WorkProject,
  type WorkResource,
  type WorkResourceKind,
  type WorkSessionLink,
  type WorkTargetKind,
  type WorkTreeView,
} from "./api";
import { BrandMark, inferBrand } from "./BrandMark";
import type { Dict } from "./i18n";
import {
  IconBranch,
  IconDoc,
  IconFolder,
  IconGitPR,
  IconLayers,
  IconLink,
  IconPlay,
  IconPlus,
  IconServer,
} from "./Icons";

interface Props {
  d: Dict;
  workTree: WorkTreeView | null;
  topology: ExecutionTopologyView | null;
  pools: ExecutionPoolView[];
  machines: MachineSummary[];
  onReload: () => Promise<void>;
  onOpenPool: (poolId: string) => void;
  onOpenTopology: () => void;
  onToast: (msg: string, isError?: boolean) => void;
}

type ViewTab = "board" | "list" | "inbox" | "artifacts";

const KANBAN_LANES: Array<{ id: WorkIssueStatus; zh: string; en: string; dot: string }> = [
  { id: "open", zh: "待处理", en: "Backlog", dot: "" },
  { id: "in_progress", zh: "进行中", en: "In Progress", dot: "green" },
  { id: "review", zh: "待验收", en: "In Review", dot: "amber" },
  { id: "done", zh: "已完成", en: "Done", dot: "green" },
];

const RESOURCE_KINDS: Array<{ value: WorkResourceKind; zh: string; en: string }> = [
  { value: "mr", zh: "MR / PR", en: "MR / PR" },
  { value: "doc", zh: "文档", en: "Doc" },
  { value: "branch", zh: "分支", en: "Branch" },
  { value: "link", zh: "链接", en: "Link" },
  { value: "note", zh: "备注", en: "Note" },
];

function slugify(text: string, prefix: string): string {
  const base = text
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 32);
  if (base) return base;
  return `${prefix}-${Math.random().toString(36).slice(2, 7)}`;
}

function ResourceIcon({ kind }: { kind: WorkResourceKind }) {
  switch (kind) {
    case "mr":
      return <IconGitPR size={13} />;
    case "branch":
      return <IconBranch size={13} />;
    case "doc":
      return <IconDoc size={13} />;
    case "link":
      return <IconLink size={13} />;
    default:
      return <IconDoc size={13} />;
  }
}

function statusDot(status?: string): string {
  switch (status) {
    case "in_progress":
    case "running":
    case "active":
    case "idle":
    case "merged":
    case "done":
      return "green";
    case "review":
    case "open":
    case "busy":
      return "amber";
    default:
      return "";
  }
}

export function WorkboardView({
  d,
  workTree,
  topology,
  pools,
  machines,
  onReload,
  onOpenPool,
  onOpenTopology,
  onToast,
}: Props) {
  const isZh = d.navPools === "能力池";
  const projects = workTree?.projects ?? [];
  const issues = workTree?.issues ?? [];
  const sessions = workTree?.sessions ?? [];
  const resources = workTree?.resources ?? [];
  const zones = topology?.zones ?? [];

  const [selectedProjectId, setSelectedProjectId] = useState<string>("");
  const [tab, setTab] = useState<ViewTab>("board");
  const [inspector, setInspector] = useState<{ kind: "issue" | "session"; id: string } | null>(null);
  const [dragIssueId, setDragIssueId] = useState<string | null>(null);
  const [dragOverLane, setDragOverLane] = useState<WorkIssueStatus | null>(null);
  const [selectedInboxIds, setSelectedInboxIds] = useState<string[]>([]);
  const [artifactFilter, setArtifactFilter] = useState<WorkResourceKind | "all">("all");
  const [busy, setBusy] = useState(false);

  // Modals
  const [projectModal, setProjectModal] = useState<{
    isNew: boolean;
    id: string;
    name: string;
    description: string;
    repo: string;
    zone: string;
    default_pool: string;
    dirRows: Array<{ machine: string; dir: string }>;
  } | null>(null);

  const [issueModal, setIssueModal] = useState<{
    isNew: boolean;
    id: string;
    project: string;
    parent: string;
    title: string;
    description: string;
    status: WorkIssueStatus;
    pool: string;
    aggregateSessionIds?: string[];
  } | null>(null);

  const [sessionModal, setSessionModal] = useState<{
    project: string;
    issue: string;
    title: string;
    pool: string;
    cwd: string;
    prompt: string;
    launchLive: boolean;
  } | null>(null);
  const [sessionResolve, setSessionResolve] = useState<ExecutionPoolResolveResult | null>(null);
  const [resolvingSession, setResolvingSession] = useState(false);

  const [resourceModal, setResourceModal] = useState<{
    target_kind: WorkTargetKind;
    target_ref: string;
    targetLabel: string;
    kind: WorkResourceKind;
    title: string;
    url: string;
    status: string;
    summary: string;
  } | null>(null);

  useEffect(() => {
    if (!projects.length) {
      setSelectedProjectId("");
      return;
    }
    if (!selectedProjectId || !projects.some((p) => p.id === selectedProjectId)) {
      setSelectedProjectId(projects[0].id);
    }
  }, [projects, selectedProjectId]);

  useEffect(() => {
    setSelectedInboxIds([]);
    setInspector(null);
  }, [selectedProjectId]);

  const knownMachines = useMemo(() => {
    const set = new Set<string>();
    for (const m of machines) set.add(m.id);
    for (const z of zones) {
      for (const m of z.machines ?? []) set.add(m);
    }
    for (const p of projects) {
      for (const m of Object.keys(p.machine_dirs ?? {})) set.add(m);
    }
    return Array.from(set).sort();
  }, [machines, zones, projects]);

  const selectedProject = useMemo(
    () => projects.find((p) => p.id === selectedProjectId) ?? null,
    [projects, selectedProjectId],
  );

  const projectIssues = useMemo(
    () => (selectedProject ? issues.filter((i) => i.project === selectedProject.id) : []),
    [issues, selectedProject],
  );

  const projectSessions = useMemo(
    () => (selectedProject ? sessions.filter((s) => s.project === selectedProject.id) : []),
    [sessions, selectedProject],
  );

  const inboxSessions = useMemo(
    () => projectSessions.filter((s) => !s.issue),
    [projectSessions],
  );

  const projectAllowedMachines = useMemo(() => {
    if (!selectedProject) return undefined;
    const set = new Set<string>();
    if (selectedProject.zone) {
      const z = zones.find((x) => x.id === selectedProject.zone);
      for (const m of z?.machines ?? []) set.add(m);
    }
    for (const m of selectedProject.machines ?? []) set.add(m);
    for (const m of Object.keys(selectedProject.machine_dirs ?? {})) set.add(m);
    return set.size > 0 ? Array.from(set) : undefined;
  }, [selectedProject, zones]);

  // Roll up all resources for the selected project (project + its issues + its sessions)
  const projectArtifacts = useMemo(() => {
    if (!selectedProject) return [];
    const issueMap = new Map(projectIssues.map((i) => [i.id, i]));
    const sessMap = new Map(projectSessions.map((s) => [s.id, s]));
    return resources
      .filter((r) => {
        if (r.target_kind === "project") return r.target_ref === selectedProject.id;
        if (r.target_kind === "issue") return issueMap.has(r.target_ref);
        if (r.target_kind === "session") return sessMap.has(r.target_ref);
        return false;
      })
      .map((r) => {
        let sourceLabel = selectedProject.name;
        if (r.target_kind === "issue") {
          sourceLabel = `Issue · ${issueMap.get(r.target_ref)?.title ?? r.target_ref}`;
        } else if (r.target_kind === "session") {
          const s = sessMap.get(r.target_ref);
          sourceLabel = `${isZh ? "会话" : "Session"} · ${s?.title || r.target_ref}`;
        }
        return { resource: r, sourceLabel };
      });
  }, [selectedProject, projectIssues, projectSessions, resources, isZh]);

  const issueMetrics = (issueId: string) => {
    const sess = projectSessions.filter((s) => s.issue === issueId);
    const sessIds = new Set(sess.map((s) => s.id));
    const rolledResources = resources.filter(
      (r) =>
        (r.target_kind === "issue" && r.target_ref === issueId) ||
        (r.target_kind === "session" && sessIds.has(r.target_ref)),
    );
    const brands = Array.from(
      new Set(sess.map((s) => inferBrand([s.runtime, s.model, s.pool])).filter(Boolean)),
    );
    return { sess, rolledResources, brands };
  };

  // Live resolve preview inside Session launch modal (passes allowed_machines + machine_dirs to Core!)
  useEffect(() => {
    if (!sessionModal || !sessionModal.pool) {
      setSessionResolve(null);
      return;
    }
    let cancelled = false;
    setResolvingSession(true);
    resolvePool({
      pool: sessionModal.pool,
      allowed_machines: projectAllowedMachines,
      machine_dirs: selectedProject?.machine_dirs,
    })
      .then((res) => {
        if (!cancelled) setSessionResolve(res);
      })
      .catch(() => {
        if (!cancelled) setSessionResolve(null);
      })
      .finally(() => {
        if (!cancelled) setResolvingSession(false);
      });
    return () => {
      cancelled = true;
    };
  }, [sessionModal?.pool, projectAllowedMachines, selectedProject?.machine_dirs]);

  const openProjectEditor = (p?: WorkProject) => {
    if (!p) {
      setProjectModal({
        isNew: true,
        id: "",
        name: "",
        description: "",
        repo: "",
        zone: zones[0]?.id ?? "",
        default_pool: pools.find((x) => x.kind === "node")?.id ?? pools[0]?.id ?? "",
        dirRows: knownMachines[0] ? [{ machine: knownMachines[0], dir: "" }] : [],
      });
      return;
    }
    const dirRows = Object.entries(p.machine_dirs ?? {}).map(([machine, dir]) => ({ machine, dir }));
    setProjectModal({
      isNew: false,
      id: p.id,
      name: p.name,
      description: p.description ?? "",
      repo: p.repo ?? "",
      zone: p.zone ?? "",
      default_pool: p.default_pool ?? "",
      dirRows: dirRows.length ? dirRows : [{ machine: knownMachines[0] ?? "", dir: "" }],
    });
  };

  const handleSaveProject = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!projectModal) return;
    const name = projectModal.name.trim();
    const id = (projectModal.id.trim() || slugify(name, "proj")).toLowerCase();
    if (!id || !name) return;
    const machineDirs: Record<string, string> = {};
    for (const row of projectModal.dirRows) {
      const m = row.machine.trim();
      const dir = row.dir.trim();
      if (m && dir) machineDirs[m] = dir;
    }
    setBusy(true);
    try {
      await saveWorkProject({
        id,
        name,
        description: projectModal.description.trim() || undefined,
        repo: projectModal.repo.trim() || undefined,
        zone: projectModal.zone || undefined,
        machine_dirs: Object.keys(machineDirs).length ? machineDirs : undefined,
        default_pool: projectModal.default_pool || undefined,
      });
      setProjectModal(null);
      setSelectedProjectId(id);
      await onReload();
      onToast(isZh ? `项目 ${name} 已保存` : `Project ${name} saved`);
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleDeleteProject = async (p: WorkProject) => {
    if (!window.confirm(isZh ? `删除项目「${p.name}」及其看板数据？` : `Delete project "${p.name}"?`)) return;
    setBusy(true);
    try {
      await deleteWorkProject(p.id);
      setProjectModal(null);
      await onReload();
      onToast(isZh ? "项目已删除" : "Project deleted");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const openIssueEditor = (opts: {
    project: string;
    issue?: WorkIssue;
    status?: WorkIssueStatus;
    aggregateSessionIds?: string[];
  }) => {
    if (opts.issue) {
      setIssueModal({
        isNew: false,
        id: opts.issue.id,
        project: opts.issue.project,
        parent: opts.issue.parent ?? "",
        title: opts.issue.title,
        description: opts.issue.description ?? "",
        status: opts.issue.status,
        pool: opts.issue.pool ?? "",
      });
      return;
    }
    setIssueModal({
      isNew: true,
      id: "",
      project: opts.project,
      parent: "",
      title: "",
      description: "",
      status: opts.status ?? "open",
      pool: "",
      aggregateSessionIds: opts.aggregateSessionIds,
    });
  };

  const handleSaveIssue = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!issueModal) return;
    const title = issueModal.title.trim();
    if (!title) return;
    setBusy(true);
    try {
      if (issueModal.aggregateSessionIds && issueModal.aggregateSessionIds.length > 0) {
        const res = await aggregateWorkSessions({
          project: issueModal.project,
          session_ids: issueModal.aggregateSessionIds,
          new_issue_id: issueModal.id.trim() || undefined,
          new_issue_title: title,
          status: issueModal.status,
        });
        setSelectedInboxIds([]);
        setIssueModal(null);
        setTab("board");
        setInspector({ kind: "issue", id: res.issue.id });
        await onReload();
        onToast(
          isZh
            ? `已聚合成 Issue「${title}」（${res.sessions.length} 个会话）`
            : `Aggregated ${res.sessions.length} sessions into "${title}"`,
        );
        return;
      }
      const id = (issueModal.id.trim() || slugify(title, "iss")).toLowerCase();
      await saveWorkIssue({
        id,
        project: issueModal.project,
        parent: issueModal.parent || undefined,
        title,
        description: issueModal.description.trim() || undefined,
        status: issueModal.status,
        pool: issueModal.pool || undefined,
      });
      setIssueModal(null);
      setInspector({ kind: "issue", id });
      await onReload();
      onToast(isZh ? `Issue「${title}」已保存` : `Issue "${title}" saved`);
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleMoveIssueLane = async (issue: WorkIssue, status: WorkIssueStatus) => {
    if (issue.status === status) return;
    try {
      await saveWorkIssue({ ...issue, status });
      await onReload();
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    }
  };

  const handleDeleteIssue = async (issue: WorkIssue) => {
    if (
      !window.confirm(
        isZh
          ? `删除 Issue「${issue.title}」？旗下会话不会删除，会自动退回「散会话」收件箱。`
          : `Delete issue "${issue.title}"? Its sessions return safely to Direct Sessions.`,
      )
    ) {
      return;
    }
    setBusy(true);
    try {
      await deleteWorkIssue(issue.id);
      setInspector(null);
      await onReload();
      onToast(isZh ? "Issue 已删除，会话已保留在散会话" : "Issue deleted; sessions kept");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleAggregateIntoExisting = async (issueId: string) => {
    if (!selectedProject || !issueId || selectedInboxIds.length === 0) return;
    setBusy(true);
    try {
      const res = await aggregateWorkSessions({
        project: selectedProject.id,
        session_ids: selectedInboxIds,
        issue_id: issueId,
      });
      setSelectedInboxIds([]);
      setTab("board");
      setInspector({ kind: "issue", id: res.issue.id });
      await onReload();
      onToast(
        isZh
          ? `已将 ${res.sessions.length} 个会话归入 Issue`
          : `Added ${res.sessions.length} sessions to issue`,
      );
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleMoveSession = async (s: WorkSessionLink, issueId: string) => {
    setBusy(true);
    try {
      await saveWorkSession({ ...s, issue: issueId || undefined });
      await onReload();
      onToast(
        issueId
          ? isZh
            ? "会话已归入 Issue"
            : "Session moved to issue"
          : isZh
            ? "已移出 Issue，保留在散会话"
            : "Session detached to direct inbox",
      );
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const openSessionLauncher = (project: WorkProject, issue?: WorkIssue) => {
    const defaultPool =
      issue?.pool || project.default_pool || pools.find((p) => p.kind === "node")?.id || pools[0]?.id || "";
    const firstDir = Object.values(project.machine_dirs ?? {})[0] ?? "";
    setSessionModal({
      project: project.id,
      issue: issue?.id ?? "",
      title: "",
      pool: defaultPool,
      cwd: firstDir,
      prompt: "",
      launchLive: false,
    });
  };

  const handleCreateSession = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!sessionModal) return;
    const title = sessionModal.title.trim() || `${sessionModal.issue || sessionModal.project} session`;
    const id = slugify(`${title}-${Date.now().toString(36).slice(-4)}`, "sess");
    const machine = sessionResolve?.machine || Object.keys(selectedProject?.machine_dirs ?? {})[0] || "";
    const resolvedCwd = sessionModal.cwd.trim() || sessionResolve?.resolved_cwd || "";
    let liveSessionRef = "";
    let liveState = "idle";

    setBusy(true);
    try {
      if (sessionModal.launchLive && sessionResolve?.machine) {
        const res = await startSession({
          machine_id: sessionResolve.machine,
          cwd: resolvedCwd || ".",
          prompt: sessionModal.prompt.trim() || undefined,
          launcher: sessionResolve.launcher || undefined,
          model: sessionResolve.spec?.model || undefined,
          effort: sessionResolve.spec?.effort || undefined,
          speed: sessionResolve.speed || undefined,
          permission_mode: sessionResolve.permission_mode || undefined,
        });
        liveSessionRef = String(res.session_id ?? res.id ?? "");
        liveState = "running";
      }
      await saveWorkSession({
        id,
        project: sessionModal.project,
        issue: sessionModal.issue || undefined,
        title,
        machine: machine || undefined,
        session_ref: liveSessionRef || undefined,
        pool: sessionModal.pool || undefined,
        runtime: sessionResolve?.spec?.runtime || undefined,
        model: sessionResolve?.spec?.model || undefined,
        cwd: resolvedCwd || undefined,
        state: liveState,
      });
      setSessionModal(null);
      await onReload();
      onToast(isZh ? "会话已创建" : "Session created");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const openResourceCreator = (target_kind: WorkTargetKind, target_ref: string, targetLabel: string) => {
    setResourceModal({
      target_kind,
      target_ref,
      targetLabel,
      kind: target_kind === "session" ? "mr" : "doc",
      title: "",
      url: "",
      status: target_kind === "session" ? "open" : "",
      summary: "",
    });
  };

  const handleSaveResource = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!resourceModal) return;
    const title = resourceModal.title.trim();
    if (!title) return;
    const id = slugify(`${resourceModal.kind}-${title}-${Date.now().toString(36).slice(-3)}`, "res");
    setBusy(true);
    try {
      await saveWorkResource({
        id,
        target_kind: resourceModal.target_kind,
        target_ref: resourceModal.target_ref,
        kind: resourceModal.kind,
        title,
        url: resourceModal.url.trim() || undefined,
        status: resourceModal.status.trim() || undefined,
        summary: resourceModal.summary.trim() || undefined,
      });
      setResourceModal(null);
      await onReload();
      onToast(isZh ? "产出资源已挂载" : "Artifact attached");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const inspectedIssue =
    inspector?.kind === "issue" ? projectIssues.find((i) => i.id === inspector.id) ?? null : null;
  const inspectedSession =
    inspector?.kind === "session" ? projectSessions.find((s) => s.id === inspector.id) ?? null : null;

  const selectedZone = selectedProject?.zone
    ? zones.find((z) => z.id === selectedProject.zone) ?? null
    : null;

  return (
    <div className="wb-shell">
      {/* Left Rail: Projects */}
      <aside className="wb-rail">
        <div className="rail-head">
          <div className="rail-head-top">
            <span style={{ fontSize: 12, fontWeight: 600, color: "var(--ink-2)" }}>
              {isZh ? "项目" : "Projects"} ({projects.length})
            </span>
            <button type="button" className="btn sm primary" onClick={() => openProjectEditor()}>
              <IconPlus size={12} />
              <span>{isZh ? "新建" : "New"}</span>
            </button>
          </div>
        </div>
        <div className="rail-list">
          {projects.map((p) => {
            const pIssues = issues.filter((i) => i.project === p.id).length;
            const pLoose = sessions.filter((s) => s.project === p.id && !s.issue).length;
            return (
              <button
                key={p.id}
                type="button"
                className={`pool-row${p.id === selectedProjectId ? " active" : ""}`}
                onClick={() => setSelectedProjectId(p.id)}
              >
                <span
                  className="brand-tile"
                  style={{ width: 26, height: 26, borderRadius: 7, background: "var(--field)" }}
                >
                  <IconFolder size={13} />
                </span>
                <div className="pool-row-body">
                  <div className="pool-row-name">{p.name}</div>
                  <div className="pool-row-sub">
                    {p.zone || (isZh ? "全部域" : "Any zone")} · {Object.keys(p.machine_dirs ?? {}).length}{" "}
                    {isZh ? "目录" : "dirs"}
                  </div>
                </div>
                <div className="pool-row-right">
                  {pIssues}
                  {pLoose > 0 && <span title={isZh ? "散会话" : "Direct sessions"}>+{pLoose}</span>}
                </div>
              </button>
            );
          })}
        </div>
      </aside>

      {/* Main Linear Kanban Area */}
      <div className="wb-main">
        {!selectedProject ? (
          <div className="wb-canvas">
            <div className="empty-box" style={{ maxWidth: 460, margin: "48px auto" }}>
              <IconFolder size={22} />
              <div style={{ fontWeight: 600, color: "var(--ink)" }}>
                {isZh ? "Workboard 项目看板扩展" : "Workboard Extension"}
              </div>
              <div style={{ fontSize: 12.5 }}>
                {isZh
                  ? "创建项目并配置网络域与多机目录，用看板推进 Issue，随时把散会话聚合成 Issue，统一汇总 MR 与文档。"
                  : "Create a project with topology zone & per-machine directories, manage issues on a Kanban board, and aggregate standalone sessions."}
              </div>
              <button type="button" className="btn primary" onClick={() => openProjectEditor()}>
                <IconPlus size={14} />
                <span>{isZh ? "新建项目" : "New project"}</span>
              </button>
            </div>
          </div>
        ) : (
          <>
            {/* Linear-style Compact Top Toolbar */}
            <div className="wb-toolbar">
              <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                <span style={{ fontSize: 15, fontWeight: 650, letterSpacing: "-0.02em" }}>
                  {selectedProject.name}
                </span>
                <button
                  type="button"
                  className="pill"
                  style={{ cursor: "pointer" }}
                  onClick={() => openProjectEditor(selectedProject)}
                  title={isZh ? "编辑项目网络域、多机目录与默认池" : "Edit project placement & directories"}
                >
                  <IconServer size={11} />
                  {selectedZone?.name || selectedProject.zone || (isZh ? "未限域" : "Any zone")}
                  {" · "}
                  {Object.keys(selectedProject.machine_dirs ?? {}).length} {isZh ? "机目录" : "dirs"}
                  {selectedProject.default_pool ? ` · ${selectedProject.default_pool}` : ""}
                </button>
              </div>

              <div className="seg" style={{ width: "auto" }}>
                <button
                  type="button"
                  className={`seg-btn${tab === "board" ? " active" : ""}`}
                  style={{ padding: "0 12px" }}
                  onClick={() => setTab("board")}
                >
                  {isZh ? "看板" : "Board"}
                </button>
                <button
                  type="button"
                  className={`seg-btn${tab === "list" ? " active" : ""}`}
                  style={{ padding: "0 12px" }}
                  onClick={() => setTab("list")}
                >
                  {isZh ? "列表" : "List"}
                </button>
                <button
                  type="button"
                  className={`seg-btn${tab === "inbox" ? " active" : ""}`}
                  style={{ padding: "0 12px" }}
                  onClick={() => setTab("inbox")}
                >
                  {isZh ? "散会话" : "Inbox"}
                  {inboxSessions.length > 0 && ` (${inboxSessions.length})`}
                </button>
                <button
                  type="button"
                  className={`seg-btn${tab === "artifacts" ? " active" : ""}`}
                  style={{ padding: "0 12px" }}
                  onClick={() => setTab("artifacts")}
                >
                  {isZh ? "全部产出" : "Artifacts"} ({projectArtifacts.length})
                </button>
              </div>

              <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                <button
                  type="button"
                  className="btn sm"
                  onClick={() => openSessionLauncher(selectedProject)}
                >
                  <IconPlay size={12} />
                  <span>{isZh ? "发起会话" : "Session"}</span>
                </button>
                <button
                  type="button"
                  className="btn sm primary"
                  onClick={() => openIssueEditor({ project: selectedProject.id })}
                >
                  <IconPlus size={12} />
                  <span>{isZh ? "新建 Issue" : "Issue"}</span>
                </button>
              </div>
            </div>

            {/* Body: Canvas + Optional Right Inspector Drawer */}
            <div className="wb-body">
              <div className="wb-canvas">
                {/* TAB 1: KANBAN BOARD */}
                {tab === "board" && (
                  <>
                    <div className="kanban-grid">
                      {KANBAN_LANES.map((lane) => {
                        const laneIssues = projectIssues.filter((i) => i.status === lane.id);
                        return (
                          <div
                            key={lane.id}
                            className={`kanban-col${dragOverLane === lane.id ? " drag-over" : ""}`}
                            onDragOver={(e) => {
                              e.preventDefault();
                              if (dragOverLane !== lane.id) setDragOverLane(lane.id);
                            }}
                            onDragLeave={() => setDragOverLane(null)}
                            onDrop={(e) => {
                              e.preventDefault();
                              setDragOverLane(null);
                              const droppedId = e.dataTransfer.getData("text/plain") || dragIssueId;
                              setDragIssueId(null);
                              const target = projectIssues.find((i) => i.id === droppedId);
                              if (target) handleMoveIssueLane(target, lane.id);
                            }}
                          >
                            <div className="kanban-col-head">
                              <div className="kanban-col-title">
                                <span className={`status-dot ${lane.dot}`} />
                                <span>{isZh ? lane.zh : lane.en}</span>
                                <span className="kanban-col-count">{laneIssues.length}</span>
                              </div>
                              <button
                                type="button"
                                className="btn quiet sm"
                                style={{ width: 24, height: 24, padding: 0 }}
                                title={isZh ? "在此列新建 Issue" : "New issue in column"}
                                onClick={() =>
                                  openIssueEditor({ project: selectedProject.id, status: lane.id })
                                }
                              >
                                <IconPlus size={12} />
                              </button>
                            </div>

                            {laneIssues.map((iss) => {
                              const { sess, rolledResources, brands } = issueMetrics(iss.id);
                              const prCount = rolledResources.filter((r) => r.kind === "mr").length;
                              const docCount = rolledResources.length - prCount;
                              const isSel = inspector?.kind === "issue" && inspector.id === iss.id;
                              return (
                                <button
                                  key={iss.id}
                                  type="button"
                                  draggable
                                  onDragStart={(e) => {
                                    setDragIssueId(iss.id);
                                    e.dataTransfer.setData("text/plain", iss.id);
                                  }}
                                  onDragEnd={() => {
                                    setDragIssueId(null);
                                    setDragOverLane(null);
                                  }}
                                  className={`kanban-card${isSel ? " selected" : ""}`}
                                  onClick={() => setInspector({ kind: "issue", id: iss.id })}
                                >
                                  <div className="kanban-card-title">{iss.title}</div>
                                  <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                                    <span className="mono" style={{ fontSize: 11, color: "var(--ink-3)" }}>
                                      #{iss.id}
                                    </span>
                                    {iss.parent && (
                                      <span className="pill mono" style={{ height: 18, fontSize: 10 }}>
                                        ↳ #{iss.parent}
                                      </span>
                                    )}
                                    {iss.pool && (
                                      <span className="pill" style={{ height: 18, fontSize: 10 }}>
                                        {iss.pool}
                                      </span>
                                    )}
                                  </div>
                                  <div className="kanban-card-meta">
                                    <div style={{ display: "flex", alignItems: "center", gap: 5 }}>
                                      {brands.slice(0, 3).map((b) => (
                                        <BrandMark key={b} brand={b} size={13} />
                                      ))}
                                      <span>
                                        {sess.length} {isZh ? "会话" : "sess"}
                                      </span>
                                    </div>
                                    <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                                      {prCount > 0 && (
                                        <span style={{ display: "inline-flex", alignItems: "center", gap: 3 }}>
                                          <IconGitPR size={11} />
                                          {prCount}
                                        </span>
                                      )}
                                      {docCount > 0 && (
                                        <span style={{ display: "inline-flex", alignItems: "center", gap: 3 }}>
                                          <IconDoc size={11} />
                                          {docCount}
                                        </span>
                                      )}
                                    </div>
                                  </div>
                                </button>
                              );
                            })}

                            {laneIssues.length === 0 && (
                              <div
                                style={{
                                  fontSize: 11.5,
                                  color: "var(--ink-3)",
                                  textAlign: "center",
                                  padding: "24px 8px",
                                }}
                              >
                                {isZh ? "拖入卡片至此列" : "Drop cards here"}
                              </div>
                            )}
                          </div>
                        );
                      })}
                    </div>

                    {inboxSessions.length > 0 && (
                      <div className="kanban-inbox-strip">
                        <span>
                          {isZh
                            ? `当前项目有 ${inboxSessions.length} 个未归入 Issue 的直属会话，可多选一键聚合成看板卡片。`
                            : `${inboxSessions.length} standalone project session(s) not yet aggregated into an Issue.`}
                        </span>
                        <button type="button" className="btn sm" onClick={() => setTab("inbox")}>
                          {isZh ? "去散会话聚合 →" : "Open Inbox →"}
                        </button>
                      </div>
                    )}
                  </>
                )}

                {/* TAB 2: LINEAR FLAT LIST */}
                {tab === "list" && (
                  <div style={{ maxWidth: 860 }}>
                    {KANBAN_LANES.map((lane) => {
                      const laneIssues = projectIssues.filter((i) => i.status === lane.id);
                      if (laneIssues.length === 0) return null;
                      return (
                        <div key={lane.id} className="linear-group">
                          <div className="linear-group-head">
                            <span style={{ display: "flex", alignItems: "center", gap: 7 }}>
                              <span className={`status-dot ${lane.dot}`} />
                              {isZh ? lane.zh : lane.en} · {laneIssues.length}
                            </span>
                            <button
                              type="button"
                              className="btn quiet sm"
                              onClick={() =>
                                openIssueEditor({ project: selectedProject.id, status: lane.id })
                              }
                            >
                              +
                            </button>
                          </div>
                          {laneIssues.map((iss) => {
                            const { sess, rolledResources, brands } = issueMetrics(iss.id);
                            const isSel = inspector?.kind === "issue" && inspector.id === iss.id;
                            return (
                              <div
                                key={iss.id}
                                className={`linear-row${isSel ? " selected" : ""}`}
                                onClick={() => setInspector({ kind: "issue", id: iss.id })}
                              >
                                <span className="mono" style={{ fontSize: 11.5, color: "var(--ink-3)", width: 108 }}>
                                  #{iss.id}
                                </span>
                                <span style={{ fontSize: 13.5, fontWeight: 540, flex: 1, minWidth: 0 }}>
                                  {iss.title}
                                </span>
                                <div style={{ display: "flex", alignItems: "center", gap: 8, flexShrink: 0 }}>
                                  {brands.slice(0, 2).map((b) => (
                                    <BrandMark key={b} brand={b} size={13} />
                                  ))}
                                  <span style={{ fontSize: 11.5, color: "var(--ink-3)" }}>
                                    {sess.length} {isZh ? "会话" : "sess"} · {rolledResources.length}{" "}
                                    {isZh ? "产出" : "res"}
                                  </span>
                                </div>
                              </div>
                            );
                          })}
                        </div>
                      );
                    })}
                    {projectIssues.length === 0 && (
                      <div className="empty-box">
                        <div style={{ fontSize: 13 }}>
                          {isZh ? "暂无 Issue，点击右上角「新建 Issue」或从散会话聚合。" : "No issues yet."}
                        </div>
                      </div>
                    )}
                  </div>
                )}

                {/* TAB 3: DIRECT SESSIONS INBOX (MULTI-SELECT AGGREGATION!) */}
                {tab === "inbox" && (
                  <div style={{ maxWidth: 860 }}>
                    <div className="section-header" style={{ marginBottom: 8 }}>
                      <div>
                        <div className="section-heading">
                          {isZh ? "项目直属会话收件箱" : "Direct Project Sessions"}
                        </div>
                        <div className="section-desc">
                          {isZh
                            ? "未关联 Issue 的独立会话；勾选一条或多条即可一键聚合成看板 Issue，也可以一直保持直属。"
                            : "Standalone sessions directly under this project. Select one or more to aggregate into a Kanban Issue."}
                        </div>
                      </div>
                      <button
                        type="button"
                        className="btn sm"
                        onClick={() => openSessionLauncher(selectedProject)}
                      >
                        <IconPlus size={12} />
                        <span>{isZh ? "新建直属会话" : "New session"}</span>
                      </button>
                    </div>

                    {inboxSessions.map((s) => {
                      const checked = selectedInboxIds.includes(s.id);
                      const isSel = inspector?.kind === "session" && inspector.id === s.id;
                      const resCount = resources.filter(
                        (r) => r.target_kind === "session" && r.target_ref === s.id,
                      ).length;
                      return (
                        <div
                          key={s.id}
                          className={`linear-row${isSel ? " selected" : ""}`}
                          onClick={() => setInspector({ kind: "session", id: s.id })}
                        >
                          <input
                            type="checkbox"
                            checked={checked}
                            onClick={(e) => e.stopPropagation()}
                            onChange={(e) => {
                              setSelectedInboxIds((prev) =>
                                e.target.checked
                                  ? [...prev, s.id]
                                  : prev.filter((x) => x !== s.id),
                              );
                            }}
                          />
                          <BrandMark brand={inferBrand([s.runtime, s.model, s.pool])} size={15} tile tileSize={26} />
                          <div style={{ flex: 1, minWidth: 0 }}>
                            <div style={{ fontSize: 13, fontWeight: 560 }}>{s.title || s.id}</div>
                            <div className="mono" style={{ fontSize: 11, color: "var(--ink-3)" }}>
                              {[s.machine, s.model, s.cwd].filter(Boolean).join(" · ")}
                            </div>
                          </div>
                          {resCount > 0 && (
                            <span className="pill">
                              {resCount} {isZh ? "产出" : "artifacts"}
                            </span>
                          )}
                          {s.state && (
                            <span className="pill">
                              <span className={`status-dot ${statusDot(s.state)}`} />
                              {s.state}
                            </span>
                          )}
                        </div>
                      );
                    })}

                    {inboxSessions.length === 0 && (
                      <div className="empty-box" style={{ marginTop: 14 }}>
                        <div style={{ fontSize: 13 }}>
                          {isZh ? "所有会话均已归入看板 Issue，收件箱已清空。" : "Inbox zero — all sessions are organized."}
                        </div>
                      </div>
                    )}

                    {/* Multi-select Floating Action Bar */}
                    {selectedInboxIds.length > 0 && (
                      <div className="bulk-float-bar">
                        <span style={{ fontSize: 12.5, fontWeight: 600 }}>
                          {isZh
                            ? `已选 ${selectedInboxIds.length} 个会话`
                            : `${selectedInboxIds.length} selected`}
                        </span>
                        <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                          <button
                            type="button"
                            className="btn sm"
                            style={{ background: "var(--page)", color: "var(--ink)" }}
                            onClick={() =>
                              openIssueEditor({
                                project: selectedProject.id,
                                status: "in_progress",
                                aggregateSessionIds: selectedInboxIds,
                              })
                            }
                          >
                            + {isZh ? "聚合成新 Issue" : "New Issue"}
                          </button>
                          {projectIssues.length > 0 && (
                            <select
                              className="field-select"
                              style={{ width: "auto", height: 28, fontSize: 12 }}
                              value=""
                              onChange={(e) => handleAggregateIntoExisting(e.target.value)}
                            >
                              <option value="">{isZh ? "归入已有 Issue ▾" : "Add to Issue ▾"}</option>
                              {projectIssues.map((iss) => (
                                <option key={iss.id} value={iss.id}>
                                  {iss.title}
                                </option>
                              ))}
                            </select>
                          )}
                          <button
                            type="button"
                            className="btn quiet sm"
                            style={{ color: "var(--accent-fg)" }}
                            onClick={() => setSelectedInboxIds([])}
                          >
                            {d.cancel}
                          </button>
                        </div>
                      </div>
                    )}
                  </div>
                )}

                {/* TAB 4: PROJECT-WIDE ARTIFACTS ROLLUP */}
                {tab === "artifacts" && (
                  <div style={{ maxWidth: 860 }}>
                    <div className="section-header" style={{ marginBottom: 10 }}>
                      <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                        <button
                          type="button"
                          className={`quick-pick${artifactFilter === "all" ? " active" : ""}`}
                          onClick={() => setArtifactFilter("all")}
                        >
                          {d.all} ({projectArtifacts.length})
                        </button>
                        {RESOURCE_KINDS.map((k) => {
                          const cnt = projectArtifacts.filter((a) => a.resource.kind === k.value).length;
                          return (
                            <button
                              key={k.value}
                              type="button"
                              className={`quick-pick${artifactFilter === k.value ? " active" : ""}`}
                              onClick={() => setArtifactFilter(k.value)}
                            >
                              {isZh ? k.zh : k.en} ({cnt})
                            </button>
                          );
                        })}
                      </div>
                      <button
                        type="button"
                        className="btn sm"
                        onClick={() =>
                          openResourceCreator("project", selectedProject.id, selectedProject.name)
                        }
                      >
                        + {isZh ? "挂项目资源" : "Add resource"}
                      </button>
                    </div>

                    {projectArtifacts
                      .filter((a) => artifactFilter === "all" || a.resource.kind === artifactFilter)
                      .map(({ resource: r, sourceLabel }) => (
                        <div key={r.id} className="flat-row">
                          <div className="flat-row-left" style={{ flexWrap: "wrap" }}>
                            <ResourceIcon kind={r.kind} />
                            <span className="pill">{r.kind.toUpperCase()}</span>
                            {r.url ? (
                              <a
                                href={r.url}
                                target="_blank"
                                rel="noreferrer"
                                className="flat-row-title"
                                style={{ textDecoration: "underline", textUnderlineOffset: 2 }}
                              >
                                {r.title}
                              </a>
                            ) : (
                              <span className="flat-row-title">{r.title}</span>
                            )}
                            {r.status && (
                              <span className="pill">
                                <span className={`status-dot ${statusDot(r.status)}`} />
                                {r.status}
                              </span>
                            )}
                            <span className="pill" style={{ color: "var(--ink-3)" }}>
                              {sourceLabel}
                            </span>
                          </div>
                          <button
                            type="button"
                            className="btn quiet sm"
                            onClick={async () => {
                              await deleteWorkResource(r.id);
                              await onReload();
                            }}
                          >
                            ×
                          </button>
                        </div>
                      ))}

                    {projectArtifacts.length === 0 && (
                      <div className="empty-box" style={{ marginTop: 14 }}>
                        <div style={{ fontSize: 13 }}>
                          {isZh ? "暂无挂载的 MR、文档或分支产出。" : "No artifacts attached yet."}
                        </div>
                      </div>
                    )}
                  </div>
                )}
              </div>

              {/* RIGHT INSPECTOR DRAWER (Zero Inline Tree Clutter!) */}
              {inspectedIssue && (() => {
                const { sess, rolledResources } = issueMetrics(inspectedIssue.id);
                return (
                  <aside className="wb-inspector">
                    <div className="wb-inspector-head">
                      <div style={{ minWidth: 0 }}>
                        <div className="mono" style={{ fontSize: 11, color: "var(--ink-3)" }}>
                          #{inspectedIssue.id}
                          {inspectedIssue.parent ? ` · ↳ #${inspectedIssue.parent}` : ""}
                        </div>
                        <div style={{ fontSize: 15.5, fontWeight: 630, marginTop: 2 }}>
                          {inspectedIssue.title}
                        </div>
                      </div>
                      <button
                        type="button"
                        className="btn quiet sm"
                        onClick={() => setInspector(null)}
                      >
                        ×
                      </button>
                    </div>

                    {inspectedIssue.description && (
                      <div style={{ fontSize: 12.5, color: "var(--ink-2)", lineHeight: 1.5 }}>
                        {inspectedIssue.description}
                      </div>
                    )}

                    {/* Issue Properties */}
                    <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                      <select
                        className="field-select"
                        style={{ width: "auto", height: 28, fontSize: 12 }}
                        value={inspectedIssue.status}
                        onChange={(e) =>
                          handleMoveIssueLane(inspectedIssue, e.target.value as WorkIssueStatus)
                        }
                      >
                        {KANBAN_LANES.map((l) => (
                          <option key={l.id} value={l.id}>
                            {isZh ? l.zh : l.en}
                          </option>
                        ))}
                      </select>
                      {inspectedIssue.pool && (
                        <button
                          type="button"
                          className="pill"
                          style={{ cursor: "pointer" }}
                          onClick={() => onOpenPool(inspectedIssue.pool!)}
                        >
                          <IconLayers size={11} />
                          {inspectedIssue.pool}
                        </button>
                      )}
                      <button
                        type="button"
                        className="btn quiet sm"
                        onClick={() =>
                          openIssueEditor({ project: selectedProject.id, issue: inspectedIssue })
                        }
                      >
                        {d.editProvider}
                      </button>
                      <button
                        type="button"
                        className="btn quiet sm danger"
                        style={{ marginLeft: "auto" }}
                        onClick={() => handleDeleteIssue(inspectedIssue)}
                      >
                        {d.delete}
                      </button>
                    </div>

                    {/* Aggregated Sessions inside this Issue */}
                    <div className="wb-inspector-section">
                      <div className="wb-inspector-section-head">
                        <span>
                          {isZh ? "聚合的会话" : "Aggregated Sessions"} ({sess.length})
                        </span>
                        <button
                          type="button"
                          className="btn quiet sm"
                          onClick={() => openSessionLauncher(selectedProject, inspectedIssue)}
                        >
                          + {isZh ? "发起会话" : "Add"}
                        </button>
                      </div>
                      {sess.map((s) => (
                        <div key={s.id} className="wb-mini-row">
                          <div
                            style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0, cursor: "pointer" }}
                            onClick={() => setInspector({ kind: "session", id: s.id })}
                          >
                            <BrandMark brand={inferBrand([s.runtime, s.model, s.pool])} size={14} />
                            <div style={{ minWidth: 0 }}>
                              <div style={{ fontWeight: 540, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                                {s.title || s.id}
                              </div>
                              <div className="mono" style={{ fontSize: 10.5, color: "var(--ink-3)" }}>
                                {[s.machine, s.model].filter(Boolean).join(" · ")}
                              </div>
                            </div>
                          </div>
                          <button
                            type="button"
                            className="btn quiet sm"
                            title={isZh ? "移出 Issue，保留在散会话" : "Detach back to inbox"}
                            onClick={() => handleMoveSession(s, "")}
                          >
                            {isZh ? "移出" : "Detach"}
                          </button>
                        </div>
                      ))}
                      {sess.length === 0 && (
                        <div style={{ fontSize: 12, color: "var(--ink-3)" }}>
                          {isZh ? "暂无会话；可在「散会话」中勾选归入，或点右上角发起。" : "No sessions yet."}
                        </div>
                      )}
                    </div>

                    {/* Rolled-up Artifacts (Issue + all child Sessions!) */}
                    <div className="wb-inspector-section">
                      <div className="wb-inspector-section-head">
                        <span>
                          {isZh ? "汇总产出（Issue + 旗下会话）" : "Rolled-up Artifacts"} ({rolledResources.length})
                        </span>
                        <button
                          type="button"
                          className="btn quiet sm"
                          onClick={() =>
                            openResourceCreator("issue", inspectedIssue.id, inspectedIssue.title)
                          }
                        >
                          + {isZh ? "挂产出" : "Attach"}
                        </button>
                      </div>
                      {rolledResources.map((r) => (
                        <div key={r.id} className="wb-mini-row">
                          <div style={{ display: "flex", alignItems: "center", gap: 7, minWidth: 0, flexWrap: "wrap" }}>
                            <ResourceIcon kind={r.kind} />
                            {r.url ? (
                              <a
                                href={r.url}
                                target="_blank"
                                rel="noreferrer"
                                style={{ fontWeight: 540, color: "var(--ink)", textDecoration: "underline" }}
                              >
                                {r.title}
                              </a>
                            ) : (
                              <span style={{ fontWeight: 540 }}>{r.title}</span>
                            )}
                            {r.status && <span className="pill">{r.status}</span>}
                            {r.target_kind === "session" && (
                              <span style={{ fontSize: 10.5, color: "var(--ink-3)" }}>
                                {isZh ? "来自会话" : "from session"}
                              </span>
                            )}
                          </div>
                          <button
                            type="button"
                            className="btn quiet sm"
                            onClick={async () => {
                              await deleteWorkResource(r.id);
                              await onReload();
                            }}
                          >
                            ×
                          </button>
                        </div>
                      ))}
                      {rolledResources.length === 0 && (
                        <div style={{ fontSize: 12, color: "var(--ink-3)" }}>
                          {isZh ? "暂无挂载的 MR、分支或文档。" : "No artifacts yet."}
                        </div>
                      )}
                    </div>
                  </aside>
                );
              })()}

              {inspectedSession && (() => {
                const sessResources = resources.filter(
                  (r) => r.target_kind === "session" && r.target_ref === inspectedSession.id,
                );
                return (
                  <aside className="wb-inspector">
                    <div className="wb-inspector-head">
                      <div style={{ display: "flex", alignItems: "center", gap: 9, minWidth: 0 }}>
                        <BrandMark
                          brand={inferBrand([inspectedSession.runtime, inspectedSession.model, inspectedSession.pool])}
                          size={16}
                          tile
                          tileSize={30}
                        />
                        <div style={{ minWidth: 0 }}>
                          <div style={{ fontSize: 14.5, fontWeight: 620 }}>
                            {inspectedSession.title || inspectedSession.id}
                          </div>
                          <div className="mono" style={{ fontSize: 11, color: "var(--ink-3)" }}>
                            {[inspectedSession.machine, inspectedSession.model].filter(Boolean).join(" · ")}
                          </div>
                        </div>
                      </div>
                      <button
                        type="button"
                        className="btn quiet sm"
                        onClick={() => setInspector(null)}
                      >
                        ×
                      </button>
                    </div>

                    {inspectedSession.cwd && (
                      <div className="mono" style={{ fontSize: 11.5, color: "var(--ink-2)" }}>
                        {inspectedSession.cwd}
                      </div>
                    )}

                    <div className="field">
                      <label className="field-label">{isZh ? "所属 Issue" : "Assigned Issue"}</label>
                      <select
                        className="field-select"
                        value={inspectedSession.issue ?? ""}
                        onChange={(e) => handleMoveSession(inspectedSession, e.target.value)}
                      >
                        <option value="">{isZh ? "项目直属（不绑定 Issue）" : "Direct under project"}</option>
                        {projectIssues.map((iss) => (
                          <option key={iss.id} value={iss.id}>
                            {iss.title}
                          </option>
                        ))}
                      </select>
                    </div>

                    <div className="wb-inspector-section">
                      <div className="wb-inspector-section-head">
                        <span>
                          {isZh ? "本会话产出" : "Session Artifacts"} ({sessResources.length})
                        </span>
                        <button
                          type="button"
                          className="btn quiet sm"
                          onClick={() =>
                            openResourceCreator(
                              "session",
                              inspectedSession.id,
                              inspectedSession.title || inspectedSession.id,
                            )
                          }
                        >
                          + {isZh ? "挂产出" : "Attach"}
                        </button>
                      </div>
                      {sessResources.map((r) => (
                        <div key={r.id} className="wb-mini-row">
                          <div style={{ display: "flex", alignItems: "center", gap: 7, minWidth: 0 }}>
                            <ResourceIcon kind={r.kind} />
                            {r.url ? (
                              <a
                                href={r.url}
                                target="_blank"
                                rel="noreferrer"
                                style={{ fontWeight: 540, color: "var(--ink)", textDecoration: "underline" }}
                              >
                                {r.title}
                              </a>
                            ) : (
                              <span style={{ fontWeight: 540 }}>{r.title}</span>
                            )}
                            {r.status && <span className="pill">{r.status}</span>}
                          </div>
                          <button
                            type="button"
                            className="btn quiet sm"
                            onClick={async () => {
                              await deleteWorkResource(r.id);
                              await onReload();
                            }}
                          >
                            ×
                          </button>
                        </div>
                      ))}
                    </div>

                    <div style={{ marginTop: "auto", paddingTop: 12 }}>
                      <button
                        type="button"
                        className="btn quiet sm danger"
                        onClick={async () => {
                          if (!window.confirm(isZh ? "从看板移除此会话记录？" : "Remove session?")) return;
                          await deleteWorkSession(inspectedSession.id);
                          setInspector(null);
                          await onReload();
                        }}
                      >
                        {isZh ? "移出看板" : "Remove from board"}
                      </button>
                    </div>
                  </aside>
                );
              })()}
            </div>
          </>
        )}
      </div>

      {/* Modal 1: Project Config (Topology Zone + Per-Machine Directory Mapping) */}
      {projectModal && (
        <div className="modal-backdrop" onClick={() => setProjectModal(null)}>
          <form
            className="modal-card"
            style={{ maxWidth: 540 }}
            onClick={(e) => e.stopPropagation()}
            onSubmit={handleSaveProject}
          >
            <div style={{ fontWeight: 620, fontSize: 15 }}>
              {projectModal.isNew
                ? isZh
                  ? "新建项目"
                  : "New project"
                : isZh
                  ? `项目配置 · ${projectModal.name}`
                  : `Project settings · ${projectModal.name}`}
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">{isZh ? "项目名称" : "Name"}</label>
                <input
                  className="field-input"
                  value={projectModal.name}
                  onChange={(e) => setProjectModal({ ...projectModal, name: e.target.value })}
                  placeholder="Persona Core"
                  required
                  autoFocus
                />
              </div>
              <div className="field">
                <label className="field-label">{isZh ? "项目标识 (ID)" : "Slug ID"}</label>
                <input
                  className="field-input mono"
                  disabled={!projectModal.isNew}
                  value={projectModal.id}
                  onChange={(e) => setProjectModal({ ...projectModal, id: e.target.value })}
                  placeholder={slugify(projectModal.name || "persona", "proj")}
                />
              </div>
            </div>

            <div className="field">
              <label className="field-label">{isZh ? "代码仓库（可选）" : "Git repo (optional)"}</label>
              <input
                className="field-input mono"
                value={projectModal.repo}
                onChange={(e) => setProjectModal({ ...projectModal, repo: e.target.value })}
                placeholder="org/repo"
              />
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">
                  {isZh ? "绑定网络域" : "Topology zone"}{" "}
                  <button
                    type="button"
                    className="btn quiet sm"
                    style={{ height: 18, fontSize: 11 }}
                    onClick={() => {
                      setProjectModal(null);
                      onOpenTopology();
                    }}
                  >
                    {isZh ? "查看拓扑" : "Topology"}
                  </button>
                </label>
                <select
                  className="field-select"
                  value={projectModal.zone}
                  onChange={(e) => setProjectModal({ ...projectModal, zone: e.target.value })}
                >
                  <option value="">{isZh ? "不限网络域" : "Any zone"}</option>
                  {zones.map((z) => (
                    <option key={z.id} value={z.id}>
                      {z.name || z.id} ({(z.machines ?? []).length})
                    </option>
                  ))}
                </select>
              </div>
              <div className="field">
                <label className="field-label">{isZh ? "默认能力池" : "Default pool"}</label>
                <select
                  className="field-select"
                  value={projectModal.default_pool}
                  onChange={(e) => setProjectModal({ ...projectModal, default_pool: e.target.value })}
                >
                  <option value="">{isZh ? "跟随全局默认" : "Global default"}</option>
                  {pools.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name || p.id}
                    </option>
                  ))}
                </select>
              </div>
            </div>

            <div className="field">
              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
                <label className="field-label">
                  {isZh ? "多机目录映射（同项目在不同机器上的路径）" : "Per-machine directories"}
                </label>
                <button
                  type="button"
                  className="btn quiet sm"
                  onClick={() =>
                    setProjectModal({
                      ...projectModal,
                      dirRows: [...projectModal.dirRows, { machine: "", dir: "" }],
                    })
                  }
                >
                  + {isZh ? "添加机器目录" : "Add row"}
                </button>
              </div>
              <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                {projectModal.dirRows.map((row, idx) => (
                  <div key={idx} style={{ display: "grid", gridTemplateColumns: "150px 1fr auto", gap: 6 }}>
                    <input
                      className="field-input mono"
                      list="wb-known-machines"
                      placeholder="machine-id"
                      value={row.machine}
                      onChange={(e) => {
                        const next = [...projectModal.dirRows];
                        next[idx] = { ...next[idx], machine: e.target.value };
                        setProjectModal({ ...projectModal, dirRows: next });
                      }}
                    />
                    <input
                      className="field-input mono"
                      placeholder="/path/to/repo"
                      value={row.dir}
                      onChange={(e) => {
                        const next = [...projectModal.dirRows];
                        next[idx] = { ...next[idx], dir: e.target.value };
                        setProjectModal({ ...projectModal, dirRows: next });
                      }}
                    />
                    <button
                      type="button"
                      className="btn quiet sm"
                      onClick={() => {
                        const next = projectModal.dirRows.filter((_, i) => i !== idx);
                        setProjectModal({ ...projectModal, dirRows: next });
                      }}
                    >
                      ×
                    </button>
                  </div>
                ))}
                <datalist id="wb-known-machines">
                  {knownMachines.map((m) => (
                    <option key={m} value={m} />
                  ))}
                </datalist>
              </div>
            </div>

            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8 }}>
              {!projectModal.isNew && selectedProject ? (
                <button
                  type="button"
                  className="btn quiet sm danger"
                  onClick={() => handleDeleteProject(selectedProject)}
                >
                  {d.delete}
                </button>
              ) : (
                <span />
              )}
              <div style={{ display: "flex", gap: 8 }}>
                <button type="button" className="btn" onClick={() => setProjectModal(null)}>
                  {d.cancel}
                </button>
                <button type="submit" className="btn primary" disabled={busy}>
                  {d.save}
                </button>
              </div>
            </div>
          </form>
        </div>
      )}

      {/* Modal 2: Create / Edit Issue (or Batch-Aggregate Selected Sessions!) */}
      {issueModal && (
        <div className="modal-backdrop" onClick={() => setIssueModal(null)}>
          <form className="modal-card" onClick={(e) => e.stopPropagation()} onSubmit={handleSaveIssue}>
            <div style={{ fontWeight: 620, fontSize: 15 }}>
              {issueModal.aggregateSessionIds?.length
                ? isZh
                  ? `将 ${issueModal.aggregateSessionIds.length} 个会话聚合成新 Issue`
                  : `Aggregate ${issueModal.aggregateSessionIds.length} sessions into Issue`
                : issueModal.isNew
                  ? isZh
                    ? "新建 Issue"
                    : "New Issue"
                  : isZh
                    ? `编辑 Issue · #${issueModal.id}`
                    : `Edit Issue · #${issueModal.id}`}
            </div>

            <div className="field">
              <label className="field-label">{isZh ? "标题" : "Title"}</label>
              <input
                className="field-input"
                value={issueModal.title}
                onChange={(e) => setIssueModal({ ...issueModal, title: e.target.value })}
                placeholder={isZh ? "例如：执行池多机调度重构" : "e.g. Execution pool routing"}
                required
                autoFocus
              />
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">{isZh ? "看板列" : "Column"}</label>
                <select
                  className="field-select"
                  value={issueModal.status}
                  onChange={(e) =>
                    setIssueModal({ ...issueModal, status: e.target.value as WorkIssueStatus })
                  }
                >
                  {KANBAN_LANES.map((l) => (
                    <option key={l.id} value={l.id}>
                      {isZh ? l.zh : l.en}
                    </option>
                  ))}
                </select>
              </div>
              <div className="field">
                <label className="field-label">{isZh ? "父 Issue（可选）" : "Parent Issue"}</label>
                <select
                  className="field-select"
                  value={issueModal.parent}
                  onChange={(e) => setIssueModal({ ...issueModal, parent: e.target.value })}
                >
                  <option value="">{isZh ? "无" : "None"}</option>
                  {projectIssues
                    .filter((i) => i.id !== issueModal.id)
                    .map((i) => (
                      <option key={i.id} value={i.id}>
                        {i.title}
                      </option>
                    ))}
                </select>
              </div>
            </div>

            <div className="field">
              <label className="field-label">{isZh ? "能力池覆盖（可选）" : "Pool override"}</label>
              <select
                className="field-select"
                value={issueModal.pool}
                onChange={(e) => setIssueModal({ ...issueModal, pool: e.target.value })}
              >
                <option value="">{isZh ? "继承项目默认池" : "Inherit project default"}</option>
                {pools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name || p.id}
                  </option>
                ))}
              </select>
            </div>

            <div className="field">
              <label className="field-label">{d.description}</label>
              <input
                className="field-input"
                value={issueModal.description}
                onChange={(e) => setIssueModal({ ...issueModal, description: e.target.value })}
                placeholder={isZh ? "验收目标或补充说明" : "Optional description"}
              />
            </div>

            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn" onClick={() => setIssueModal(null)}>
                {d.cancel}
              </button>
              <button type="submit" className="btn primary" disabled={busy}>
                {d.save}
              </button>
            </div>
          </form>
        </div>
      )}

      {/* Modal 3: Launch / Track Session */}
      {sessionModal && (
        <div className="modal-backdrop" onClick={() => setSessionModal(null)}>
          <form className="modal-card" onClick={(e) => e.stopPropagation()} onSubmit={handleCreateSession}>
            <div style={{ fontWeight: 620, fontSize: 15 }}>
              {isZh ? "发起会话" : "New session"}
            </div>
            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">{isZh ? "归属" : "Attach to"}</label>
                <select
                  className="field-select"
                  value={sessionModal.issue}
                  onChange={(e) => setSessionModal({ ...sessionModal, issue: e.target.value })}
                >
                  <option value="">{isZh ? "散会话（不绑定 Issue）" : "Direct under project"}</option>
                  {projectIssues.map((i) => (
                    <option key={i.id} value={i.id}>
                      Issue: {i.title}
                    </option>
                  ))}
                </select>
              </div>
              <div className="field">
                <label className="field-label">{d.selectPool}</label>
                <select
                  className="field-select"
                  value={sessionModal.pool}
                  onChange={(e) => setSessionModal({ ...sessionModal, pool: e.target.value })}
                >
                  {pools.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name || p.id}
                    </option>
                  ))}
                </select>
              </div>
            </div>

            <div className="field">
              <label className="field-label">{isZh ? "会话标题" : "Title"}</label>
              <input
                className="field-input"
                value={sessionModal.title}
                onChange={(e) => setSessionModal({ ...sessionModal, title: e.target.value })}
                placeholder={isZh ? "例如：修复单测 / 设计接口" : "e.g. Fix flaky test"}
                autoFocus
              />
            </div>

            <div className="resolve-strip" style={{ marginTop: 0 }}>
              <div style={{ fontSize: 11.5, fontWeight: 600, color: "var(--ink-2)" }}>
                {resolvingSession
                  ? isZh
                    ? "正在按项目网络域与多机目录解析落点…"
                    : "Resolving machine & directory…"
                  : isZh
                    ? "Core 调度与目录解析预览"
                    : "Core routing & directory preview"}
              </div>
              {sessionResolve ? (
                <div style={{ fontSize: 12 }}>
                  <span className="mono">{sessionResolve.machine || (isZh ? "暂无在线机" : "none online")}</span>
                  {sessionResolve.resolved_cwd && (
                    <span className="mono" style={{ color: "var(--ink-2)" }}>
                      {" → "}
                      {sessionResolve.resolved_cwd}
                    </span>
                  )}
                </div>
              ) : (
                <div style={{ fontSize: 12, color: "var(--ink-3)" }}>
                  {isZh ? "选择能力池即可实时预览落点。" : "Select a pool to preview routing."}
                </div>
              )}
            </div>

            <div className="field">
              <label className="field-label">{isZh ? "工作目录覆盖（可选）" : "Directory override"}</label>
              <input
                className="field-input mono"
                value={sessionModal.cwd}
                onChange={(e) => setSessionModal({ ...sessionModal, cwd: e.target.value })}
                placeholder={sessionResolve?.resolved_cwd || "/path/to/repo"}
              />
            </div>

            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn" onClick={() => setSessionModal(null)}>
                {d.cancel}
              </button>
              <button type="submit" className="btn primary" disabled={busy}>
                {isZh ? "创建会话" : "Create"}
              </button>
            </div>
          </form>
        </div>
      )}

      {/* Modal 4: Attach Resource Artifact */}
      {resourceModal && (
        <div className="modal-backdrop" onClick={() => setResourceModal(null)}>
          <form className="modal-card" onClick={(e) => e.stopPropagation()} onSubmit={handleSaveResource}>
            <div style={{ fontWeight: 620, fontSize: 15 }}>
              {isZh ? "挂载产出资源" : "Attach artifact"} ·{" "}
              <span style={{ color: "var(--ink-2)", fontWeight: 500 }}>{resourceModal.targetLabel}</span>
            </div>
            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">{isZh ? "类型" : "Kind"}</label>
                <select
                  className="field-select"
                  value={resourceModal.kind}
                  onChange={(e) =>
                    setResourceModal({ ...resourceModal, kind: e.target.value as WorkResourceKind })
                  }
                >
                  {RESOURCE_KINDS.map((k) => (
                    <option key={k.value} value={k.value}>
                      {isZh ? k.zh : k.en}
                    </option>
                  ))}
                </select>
              </div>
              <div className="field">
                <label className="field-label">{isZh ? "状态（可选）" : "Status"}</label>
                <input
                  className="field-input"
                  value={resourceModal.status}
                  onChange={(e) => setResourceModal({ ...resourceModal, status: e.target.value })}
                  placeholder="open / merged / draft"
                />
              </div>
            </div>
            <div className="field">
              <label className="field-label">{isZh ? "标题" : "Title"}</label>
              <input
                className="field-input"
                value={resourceModal.title}
                onChange={(e) => setResourceModal({ ...resourceModal, title: e.target.value })}
                placeholder={isZh ? "例如：PR #17648 / 架构文档" : "e.g. PR #17648 / RFC"}
                required
                autoFocus
              />
            </div>
            <div className="field">
              <label className="field-label">URL</label>
              <input
                className="field-input mono"
                value={resourceModal.url}
                onChange={(e) => setResourceModal({ ...resourceModal, url: e.target.value })}
                placeholder="https://github.com/..."
              />
            </div>
            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn" onClick={() => setResourceModal(null)}>
                {d.cancel}
              </button>
              <button type="submit" className="btn primary" disabled={busy}>
                {isZh ? "挂载" : "Attach"}
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  );
}
