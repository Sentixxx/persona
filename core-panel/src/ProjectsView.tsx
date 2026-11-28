import React, { useEffect, useMemo, useState } from "react";
import {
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
  IconChevron,
  IconDoc,
  IconFolder,
  IconGitPR,
  IconLayers,
  IconLink,
  IconPlay,
  IconPlus,
  IconServer,
  IconTerminal,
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

const ISSUE_STATUS_OPTIONS: Array<{ value: WorkIssueStatus; zh: string; en: string }> = [
  { value: "open", zh: "待处理", en: "Open" },
  { value: "in_progress", zh: "进行中", en: "In progress" },
  { value: "review", zh: "待评审", en: "In review" },
  { value: "done", zh: "已完成", en: "Done" },
  { value: "archived", zh: "已归档", en: "Archived" },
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
    .slice(0, 36);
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

function statusDotClass(status?: string): string {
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

export function ProjectsView({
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
  const [collapsedIssues, setCollapsedIssues] = useState<Record<string, boolean>>({});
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
    machines: string;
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
    attachSessionId?: string;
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

  const knownMachines = useMemo(() => {
    const set = new Set<string>();
    for (const m of machines) set.add(m.id);
    for (const z of zones) {
      for (const m of z.machines ?? []) set.add(m);
    }
    for (const p of projects) {
      for (const m of p.machines ?? []) set.add(m);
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

  const directProjectSessions = useMemo(
    () => projectSessions.filter((s) => !s.issue),
    [projectSessions],
  );

  const unassignedSessions = useMemo(
    () => sessions.filter((s) => !s.project),
    [sessions],
  );

  const resourcesByTarget = useMemo(() => {
    const map = new Map<string, WorkResource[]>();
    for (const r of resources) {
      const k = `${r.target_kind}:${r.target_ref}`;
      const list = map.get(k) ?? [];
      list.push(r);
      map.set(k, list);
    }
    return map;
  }, [resources]);

  const getResources = (kind: WorkTargetKind, ref: string) =>
    resourcesByTarget.get(`${kind}:${ref}`) ?? [];

  // Live resolve preview inside Session launch modal
  useEffect(() => {
    if (!sessionModal || !sessionModal.pool) {
      setSessionResolve(null);
      return;
    }
    let cancelled = false;
    setResolvingSession(true);
    resolvePool({
      pool: sessionModal.pool,
      project: sessionModal.project || undefined,
    })
      .then((res) => {
        if (cancelled) return;
        setSessionResolve(res);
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
  }, [sessionModal?.pool, sessionModal?.project]);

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
        machines: "",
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
      machines: (p.machines ?? []).join(", "),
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
    const extraMachines = projectModal.machines
      .split(/[,\s]+/)
      .map((s) => s.trim())
      .filter(Boolean);
    setBusy(true);
    try {
      await saveWorkProject({
        id,
        name,
        description: projectModal.description.trim() || undefined,
        repo: projectModal.repo.trim() || undefined,
        zone: projectModal.zone || undefined,
        machines: extraMachines.length ? extraMachines : undefined,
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
    if (
      !window.confirm(
        isZh
          ? `确定删除项目「${p.name}」吗？其下 Issue、会话关联和资源也将从树中移除。`
          : `Delete project "${p.name}" and its work tree entries?`,
      )
    ) {
      return;
    }
    setBusy(true);
    try {
      await deleteWorkProject(p.id);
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
    parent?: string;
    attachSessionId?: string;
  }) => {
    if (opts.issue) {
      setIssueModal({
        isNew: false,
        id: opts.issue.id,
        project: opts.issue.project,
        parent: opts.issue.parent ?? "",
        title: opts.issue.title,
        description: opts.issue.description ?? "",
        status: opts.issue.status || "open",
        pool: opts.issue.pool ?? "",
      });
      return;
    }
    setIssueModal({
      isNew: true,
      id: "",
      project: opts.project,
      parent: opts.parent ?? "",
      title: "",
      description: "",
      status: "open",
      pool: "",
      attachSessionId: opts.attachSessionId,
    });
  };

  const handleSaveIssue = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!issueModal) return;
    const title = issueModal.title.trim();
    if (!title) return;
    const id = (issueModal.id.trim() || slugify(title, "iss")).toLowerCase();
    setBusy(true);
    try {
      await saveWorkIssue({
        id,
        project: issueModal.project,
        parent: issueModal.parent || undefined,
        title,
        description: issueModal.description.trim() || undefined,
        status: issueModal.status,
        pool: issueModal.pool || undefined,
      });
      if (issueModal.attachSessionId) {
        const s = sessions.find((x) => x.id === issueModal.attachSessionId);
        if (s) {
          await saveWorkSession({ ...s, project: issueModal.project, issue: id });
        }
      }
      setIssueModal(null);
      await onReload();
      onToast(
        issueModal.attachSessionId
          ? isZh
            ? `已新建 Issue「${title}」并聚合该会话`
            : `Created issue "${title}" and aggregated session`
          : isZh
            ? `Issue「${title}」已保存`
            : `Issue "${title}" saved`,
      );
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleQuickIssueStatus = async (issue: WorkIssue, status: WorkIssueStatus) => {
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
          ? `删除 Issue「${issue.title}」？其下的会话不会被删除，会自动回到项目直属会话列表。`
          : `Delete issue "${issue.title}"? Its sessions will stay attached directly to the project.`,
      )
    ) {
      return;
    }
    setBusy(true);
    try {
      await deleteWorkIssue(issue.id);
      await onReload();
      onToast(isZh ? "Issue 已删除，会话已回到项目直属" : "Issue deleted; sessions kept under project");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleMoveSessionIssue = async (s: WorkSessionLink, nextIssueId: string) => {
    if (nextIssueId === "__new__" && selectedProject) {
      openIssueEditor({ project: selectedProject.id, attachSessionId: s.id });
      return;
    }
    setBusy(true);
    try {
      await saveWorkSession({
        ...s,
        issue: nextIssueId || undefined,
      });
      await onReload();
      onToast(
        nextIssueId
          ? isZh
            ? "会话已聚合到 Issue"
            : "Session aggregated into issue"
          : isZh
            ? "会话已移出 Issue，保留在项目直属"
            : "Session detached from issue to project root",
      );
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleAssignSessionProject = async (s: WorkSessionLink, projectId: string) => {
    if (!projectId) return;
    setBusy(true);
    try {
      await saveWorkSession({ ...s, project: projectId, issue: undefined });
      await onReload();
      onToast(isZh ? "会话已归入项目" : "Session assigned to project");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const openSessionLauncher = (project: WorkProject, issue?: WorkIssue) => {
    const defaultPool =
      issue?.pool ||
      project.default_pool ||
      pools.find((p) => p.kind === "node")?.id ||
      pools[0]?.id ||
      "";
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
    const title =
      sessionModal.title.trim() ||
      (sessionModal.issue
        ? `${sessionModal.issue} session`
        : `${sessionModal.project} session`);
    const id = slugify(`${title}-${Date.now().toString(36).slice(-4)}`, "sess");
    const machine = sessionResolve?.machine || Object.keys(selectedProject?.machine_dirs ?? {})[0] || "";
    const resolvedCwd = sessionModal.cwd.trim() || sessionResolve?.resolved_cwd || "";
    let liveSessionRef = "";
    let liveState = "planned";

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
      onToast(
        sessionModal.launchLive
          ? isZh
            ? "会话已启动并挂载到项目树"
            : "Session started and attached to tree"
          : isZh
            ? "会话已挂载到项目树"
            : "Session added to tree",
      );
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleDeleteSession = async (s: WorkSessionLink) => {
    if (
      !window.confirm(
        isZh
          ? `从项目树移除会话「${s.title || s.id}」？（不会销毁机器上的历史记录）`
          : `Remove session "${s.title || s.id}" from the work tree?`,
      )
    ) {
      return;
    }
    setBusy(true);
    try {
      await deleteWorkSession(s.id);
      await onReload();
      onToast(isZh ? "会话节点已移除" : "Session removed");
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
      onToast(isZh ? "资源实体已挂载" : "Resource attached");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const handleDeleteResource = async (r: WorkResource) => {
    setBusy(true);
    try {
      await deleteWorkResource(r.id);
      await onReload();
      onToast(isZh ? "已移除资源" : "Resource removed");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setBusy(false);
    }
  };

  const renderResourceList = (list: WorkResource[], compact = false) => {
    if (!list.length) return null;
    if (compact) {
      return (
        <div style={{ display: "flex", flexWrap: "wrap", gap: 6, marginTop: 4 }}>
          {list.map((r) => (
            <span key={r.id} className="tree-resource-chip">
              <ResourceIcon kind={r.kind} />
              {r.url ? (
                <a
                  href={r.url}
                  target="_blank"
                  rel="noreferrer"
                  style={{ color: "inherit", textDecoration: "none", fontWeight: 520 }}
                >
                  {r.title}
                </a>
              ) : (
                <span style={{ fontWeight: 520 }}>{r.title}</span>
              )}
              {r.status && <span className="pill">{r.status}</span>}
              <button
                type="button"
                className="btn quiet sm"
                style={{ height: 18, padding: "0 4px", fontSize: 11 }}
                title={d.remove}
                onClick={() => handleDeleteResource(r)}
              >
                ×
              </button>
            </span>
          ))}
        </div>
      );
    }
    return (
      <div className="tree-branch">
        {list.map((r) => (
          <div key={r.id} className="tree-resource-row">
            <div style={{ display: "flex", alignItems: "center", gap: 7, minWidth: 0, flexWrap: "wrap" }}>
              <ResourceIcon kind={r.kind} />
              <span className="pill">{r.kind.toUpperCase()}</span>
              {r.url ? (
                <a
                  href={r.url}
                  target="_blank"
                  rel="noreferrer"
                  style={{ color: "var(--ink)", fontWeight: 540, textDecoration: "underline", textUnderlineOffset: 2 }}
                >
                  {r.title}
                </a>
              ) : (
                <span style={{ fontWeight: 540 }}>{r.title}</span>
              )}
              {r.status && (
                <span className="pill">
                  <span className={`status-dot ${statusDotClass(r.status)}`} />
                  {r.status}
                </span>
              )}
              {r.summary && <span style={{ color: "var(--ink-3)", fontSize: 11.5 }}>{r.summary}</span>}
            </div>
            <button
              type="button"
              className="btn quiet sm"
              style={{ height: 22, padding: "0 6px" }}
              onClick={() => handleDeleteResource(r)}
            >
              ×
            </button>
          </div>
        ))}
      </div>
    );
  };

  const renderSessionNode = (s: WorkSessionLink, insideIssue: boolean) => {
    const sessResources = getResources("session", s.id);
    const brand = inferBrand([s.runtime, s.model, s.pool]);
    return (
      <div key={s.id} className="tree-node">
        <div className="tree-session-bar">
          <div style={{ display: "flex", alignItems: "center", gap: 9, minWidth: 0, flexWrap: "wrap" }}>
            <BrandMark brand={brand} size={15} tile tileSize={26} />
            <div style={{ minWidth: 0 }}>
              <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                <span style={{ fontSize: 13, fontWeight: 560 }}>{s.title || s.id}</span>
                {s.state && (
                  <span className="pill">
                    <span className={`status-dot ${statusDotClass(s.state)}`} />
                    {s.state}
                  </span>
                )}
                {s.pool && (
                  <button
                    type="button"
                    className="pill"
                    style={{ cursor: "pointer" }}
                    onClick={() => onOpenPool(s.pool!)}
                  >
                    <IconLayers size={11} />
                    {s.pool}
                  </button>
                )}
                {s.machine && <span className="pill mono">{s.machine}</span>}
                {s.model && <span className="pill mono">{s.model}</span>}
              </div>
              {s.cwd && (
                <div className="mono" style={{ fontSize: 11, color: "var(--ink-3)", marginTop: 2 }}>
                  {s.cwd}
                </div>
              )}
            </div>
          </div>

          <div className="tree-actions">
            {insideIssue ? (
              <button
                type="button"
                className="btn quiet sm"
                title={isZh ? "移出 Issue，保留为项目直属会话" : "Detach from issue back to project"}
                onClick={() => handleMoveSessionIssue(s, "")}
              >
                {isZh ? "移出 Issue" : "Detach"}
              </button>
            ) : (
              <select
                className="field-select"
                style={{ width: "auto", height: 26, fontSize: 11.5, padding: "0 22px 0 8px" }}
                value=""
                onChange={(e) => {
                  if (e.target.value) handleMoveSessionIssue(s, e.target.value);
                }}
              >
                <option value="">{isZh ? "聚合到 Issue ▾" : "Aggregate into Issue ▾"}</option>
                {projectIssues.map((iss) => (
                  <option key={iss.id} value={iss.id}>
                    {iss.title}
                  </option>
                ))}
                <option value="__new__">
                  {isZh ? "+ 新建 Issue 并聚合…" : "+ New issue & aggregate…"}
                </option>
              </select>
            )}
            <button
              type="button"
              className="btn quiet sm"
              onClick={() => openResourceCreator("session", s.id, s.title || s.id)}
            >
              + {isZh ? "产出" : "Artifact"}
            </button>
            <button
              type="button"
              className="btn quiet sm"
              title={d.remove}
              onClick={() => handleDeleteSession(s)}
            >
              ×
            </button>
          </div>
        </div>
        {renderResourceList(sessResources)}
      </div>
    );
  };

  const renderIssueNode = (issue: WorkIssue, depth = 0): React.ReactNode => {
    const childIssues = projectIssues.filter((i) => i.parent === issue.id);
    const issueSessions = projectSessions.filter((s) => s.issue === issue.id);
    const issueResources = getResources("issue", issue.id);
    const collapsed = Boolean(collapsedIssues[issue.id]);

    return (
      <div key={issue.id} className="tree-node">
        <div className="tree-issue-bar">
          <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0, flexWrap: "wrap" }}>
            <button
              type="button"
              className="btn quiet sm"
              style={{ width: 24, height: 24, padding: 0 }}
              onClick={() =>
                setCollapsedIssues((prev) => ({ ...prev, [issue.id]: !prev[issue.id] }))
              }
            >
              <IconChevron size={13} open={!collapsed} />
            </button>
            <span className={`status-dot ${statusDotClass(issue.status)}`} />
            <span style={{ fontSize: 13.5, fontWeight: 600 }}>{issue.title}</span>
            <span className="mono" style={{ fontSize: 11, color: "var(--ink-3)" }}>
              #{issue.id}
            </span>
            <select
              className="field-select"
              style={{ width: "auto", height: 24, fontSize: 11, padding: "0 20px 0 7px" }}
              value={issue.status}
              onChange={(e) => handleQuickIssueStatus(issue, e.target.value as WorkIssueStatus)}
            >
              {ISSUE_STATUS_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>
                  {isZh ? opt.zh : opt.en}
                </option>
              ))}
            </select>
            {issue.pool && (
              <button
                type="button"
                className="pill"
                style={{ cursor: "pointer" }}
                onClick={() => onOpenPool(issue.pool!)}
              >
                {issue.pool}
              </button>
            )}
            <span style={{ fontSize: 11.5, color: "var(--ink-3)" }}>
              {issueSessions.length} {isZh ? "会话" : "sessions"}
              {issueResources.length > 0 && ` · ${issueResources.length} ${isZh ? "资源" : "resources"}`}
            </span>
          </div>

          <div className="tree-actions">
            {selectedProject && (
              <button
                type="button"
                className="btn quiet sm"
                onClick={() => openSessionLauncher(selectedProject, issue)}
              >
                + {isZh ? "会话" : "Session"}
              </button>
            )}
            <button
              type="button"
              className="btn quiet sm"
              onClick={() => openResourceCreator("issue", issue.id, issue.title)}
            >
              + {isZh ? "资源" : "Resource"}
            </button>
            {depth < 2 && selectedProject && (
              <button
                type="button"
                className="btn quiet sm"
                onClick={() => openIssueEditor({ project: selectedProject.id, parent: issue.id })}
              >
                + {isZh ? "子 Issue" : "Sub-issue"}
              </button>
            )}
            {selectedProject && (
              <button
                type="button"
                className="btn quiet sm"
                onClick={() => openIssueEditor({ project: selectedProject.id, issue })}
              >
                {d.editProvider}
              </button>
            )}
            <button
              type="button"
              className="btn quiet sm"
              onClick={() => handleDeleteIssue(issue)}
            >
              ×
            </button>
          </div>
        </div>

        {!collapsed && (
          <div className="tree-branch">
            {issue.description && (
              <div style={{ fontSize: 12, color: "var(--ink-2)", padding: "2px 4px" }}>
                {issue.description}
              </div>
            )}
            {issueResources.length > 0 && renderResourceList(issueResources, true)}
            {issueSessions.map((s) => renderSessionNode(s, true))}
            {childIssues.map((child) => renderIssueNode(child, depth + 1))}
            {issueSessions.length === 0 && childIssues.length === 0 && issueResources.length === 0 && (
              <div style={{ fontSize: 12, color: "var(--ink-3)", padding: "4px 6px" }}>
                {isZh
                  ? "暂无聚合会话或产出，可直接从下方直属会话「聚合到 Issue」，或点击「+ 会话」。"
                  : "No sessions or artifacts yet — aggregate a project session below or click + Session."}
              </div>
            )}
          </div>
        )}
      </div>
    );
  };

  const rootIssues = useMemo(
    () =>
      projectIssues.filter(
        (i) => !i.parent || !projectIssues.some((p) => p.id === i.parent),
      ),
    [projectIssues],
  );

  const selectedZone = selectedProject?.zone
    ? zones.find((z) => z.id === selectedProject.zone) ?? null
    : null;

  return (
    <div className="pools-split">
      {/* Left Rail: Projects */}
      <aside className="pools-rail">
        <div className="rail-head">
          <div className="rail-head-top">
            <span style={{ fontSize: 12, fontWeight: 600, color: "var(--ink-2)" }}>
              {isZh ? "项目工作树" : "Projects"} ({projects.length})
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
            const pSessions = sessions.filter((s) => s.project === p.id).length;
            const dirCount = Object.keys(p.machine_dirs ?? {}).length;
            return (
              <button
                key={p.id}
                type="button"
                className={`pool-row${p.id === selectedProjectId ? " active" : ""}`}
                onClick={() => setSelectedProjectId(p.id)}
              >
                <span
                  className="brand-tile"
                  style={{ width: 28, height: 28, borderRadius: 7, background: "var(--field)" }}
                >
                  <IconFolder size={14} />
                </span>
                <div className="pool-row-body">
                  <div className="pool-row-name">{p.name}</div>
                  <div className="pool-row-sub">
                    {p.zone ? `${p.zone}` : isZh ? "全部域" : "Any zone"} · {dirCount}{" "}
                    {isZh ? "机目录" : "dirs"}
                  </div>
                </div>
                <div className="pool-row-right">
                  {pIssues}/{pSessions}
                </div>
              </button>
            );
          })}

          {projects.length === 0 && (
            <div style={{ padding: 14, fontSize: 12, color: "var(--ink-3)", textAlign: "center" }}>
              {isZh ? "还没有项目，点击上方「新建」创建。" : "No projects yet."}
            </div>
          )}

          {unassignedSessions.length > 0 && (
            <div style={{ marginTop: 14, paddingTop: 10, borderTop: "1px solid var(--line)" }}>
              <div style={{ fontSize: 11, fontWeight: 600, color: "var(--ink-3)", padding: "0 8px 6px" }}>
                {isZh ? "未归属会话" : "Unassigned sessions"} ({unassignedSessions.length})
              </div>
              {unassignedSessions.map((s) => (
                <div
                  key={s.id}
                  style={{
                    padding: "6px 8px",
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 6,
                    fontSize: 12,
                  }}
                >
                  <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                    {s.title || s.id}
                  </span>
                  {projects.length > 0 && (
                    <select
                      className="field-select"
                      style={{ width: "auto", height: 22, fontSize: 11, padding: "0 18px 0 6px" }}
                      value=""
                      onChange={(e) => handleAssignSessionProject(s, e.target.value)}
                    >
                      <option value="">{isZh ? "归入…" : "Assign…"}</option>
                      {projects.map((p) => (
                        <option key={p.id} value={p.id}>
                          {p.name}
                        </option>
                      ))}
                    </select>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>
      </aside>

      {/* Right Tree Canvas */}
      <div className="detail-scroll">
        {!selectedProject ? (
          <div className="content-wrap">
            <div className="empty-box">
              <IconFolder size={22} />
              <div style={{ fontWeight: 600, color: "var(--ink)" }}>
                {isZh ? "用项目组织拓扑落点、Issue、会话与产出树" : "Organize Projects, Issues, Sessions & Artifacts"}
              </div>
              <div style={{ fontSize: 12.5, maxWidth: 460 }}>
                {isZh
                  ? "每个项目自有网络域、多机工作目录映射和默认能力池；会话既可以直接从属项目，也可以聚合到 Issue 下，并把产出的 MR、文档、分支挂成一棵树。"
                  : "Projects own their topology placement, per-machine working directories, and default pool. Sessions can belong directly to a project or aggregate under an issue, with MR/doc/branch artifacts attached at any level."}
              </div>
              <button type="button" className="btn primary" onClick={() => openProjectEditor()}>
                <IconPlus size={14} />
                <span>{isZh ? "新建第一个项目" : "Create first project"}</span>
              </button>
            </div>
          </div>
        ) : (
          <div className="content-wrap" style={{ gap: 16 }}>
            {/* Project Root Header */}
            <div
              style={{
                paddingBottom: 16,
                borderBottom: "1px solid var(--line)",
                display: "flex",
                flexDirection: "column",
                gap: 10,
              }}
            >
              <div style={{ display: "flex", alignItems: "flex-start", justifyContent: "space-between", gap: 12, flexWrap: "wrap" }}>
                <div style={{ display: "flex", alignItems: "center", gap: 11 }}>
                  <span
                    className="brand-tile"
                    style={{ width: 38, height: 38, borderRadius: 10, background: "var(--field)" }}
                  >
                    <IconFolder size={18} />
                  </span>
                  <div>
                    <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                      <h2 style={{ margin: 0, fontSize: 18, fontWeight: 650, letterSpacing: "-0.02em" }}>
                        {selectedProject.name}
                      </h2>
                      <span className="pill mono">{selectedProject.id}</span>
                      {selectedProject.repo && (
                        <span className="pill mono">{selectedProject.repo}</span>
                      )}
                    </div>
                    {selectedProject.description && (
                      <div style={{ fontSize: 12.5, color: "var(--ink-2)", marginTop: 2 }}>
                        {selectedProject.description}
                      </div>
                    )}
                  </div>
                </div>

                <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                  <button
                    type="button"
                    className="btn sm primary"
                    onClick={() => openSessionLauncher(selectedProject)}
                  >
                    <IconPlay size={12} />
                    <span>{isZh ? "发起会话" : "New session"}</span>
                  </button>
                  <button
                    type="button"
                    className="btn sm"
                    onClick={() => openIssueEditor({ project: selectedProject.id })}
                  >
                    <IconPlus size={12} />
                    <span>{isZh ? "新建 Issue" : "New issue"}</span>
                  </button>
                  <button
                    type="button"
                    className="btn sm"
                    onClick={() =>
                      openResourceCreator("project", selectedProject.id, selectedProject.name)
                    }
                  >
                    + {isZh ? "挂资源" : "Resource"}
                  </button>
                  <button
                    type="button"
                    className="btn sm"
                    onClick={() => openProjectEditor(selectedProject)}
                  >
                    {isZh ? "项目配置" : "Settings"}
                  </button>
                  <button
                    type="button"
                    className="btn quiet sm danger"
                    disabled={busy}
                    onClick={() => handleDeleteProject(selectedProject)}
                  >
                    {d.delete}
                  </button>
                </div>
              </div>

              {/* Project Placement & Multi-Machine Directory Strip */}
              <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                <button
                  type="button"
                  className="pill"
                  style={{ cursor: "pointer" }}
                  onClick={onOpenTopology}
                >
                  <IconServer size={11} />
                  {selectedZone
                    ? `${isZh ? "网络域" : "Zone"}: ${selectedZone.name || selectedZone.id}`
                    : selectedProject.zone
                      ? `${isZh ? "网络域" : "Zone"}: ${selectedProject.zone}`
                      : isZh
                        ? "未限网络域"
                        : "Any zone"}
                </button>
                {selectedProject.default_pool && (
                  <button
                    type="button"
                    className="pill"
                    style={{ cursor: "pointer" }}
                    onClick={() => onOpenPool(selectedProject.default_pool!)}
                  >
                    <IconLayers size={11} />
                    {isZh ? "默认池" : "Pool"}: {selectedProject.default_pool}
                  </button>
                )}
                {Object.entries(selectedProject.machine_dirs ?? {}).map(([m, dir]) => (
                  <span key={m} className="pill mono">
                    {m}:{dir}
                  </span>
                ))}
              </div>

              {/* Project-level Direct Resources */}
              {renderResourceList(getResources("project", selectedProject.id), true)}
            </div>

            {/* Tree Branch 1: Issues (with nested child Issues, aggregated Sessions & Resources) */}
            <div>
              <div className="tree-section-label">
                <span>
                  {isZh ? "Issue 聚合树" : "Issues"} ({projectIssues.length})
                </span>
                <button
                  type="button"
                  className="btn quiet sm"
                  onClick={() => openIssueEditor({ project: selectedProject.id })}
                >
                  + {isZh ? "新建 Issue" : "Add issue"}
                </button>
              </div>
              {rootIssues.length > 0 ? (
                <div className="tree-branch">{rootIssues.map((i) => renderIssueNode(i, 0))}</div>
              ) : (
                <div style={{ fontSize: 12.5, color: "var(--ink-3)", padding: "8px 12px" }}>
                  {isZh
                    ? "当前项目暂无 Issue；你可以直接发起项目直属会话，后续随时聚合成 Issue。"
                    : "No issues yet — start direct project sessions below and aggregate them into issues anytime."}
                </div>
              )}
            </div>

            {/* Tree Branch 2: Direct Project Sessions (not bound to any Issue) */}
            <div>
              <div className="tree-section-label">
                <span>
                  {isZh
                    ? "项目直属会话（未归入 Issue，可一键聚合）"
                    : "Direct project sessions (standalone, aggregate anytime)"}{" "}
                  ({directProjectSessions.length})
                </span>
                <button
                  type="button"
                  className="btn quiet sm"
                  onClick={() => openSessionLauncher(selectedProject)}
                >
                  <IconTerminal size={12} />
                  <span>+ {isZh ? "直属会话" : "Direct session"}</span>
                </button>
              </div>
              {directProjectSessions.length > 0 ? (
                <div className="tree-branch">
                  {directProjectSessions.map((s) => renderSessionNode(s, false))}
                </div>
              ) : (
                <div style={{ fontSize: 12.5, color: "var(--ink-3)", padding: "8px 12px" }}>
                  {isZh
                    ? "暂无未归属 Issue 的直属会话。"
                    : "No standalone project sessions."}
                </div>
              )}
            </div>
          </div>
        )}
      </div>

      {/* Modal 1: Project Config (with Topology Zone + Per-Machine Directory Mapping) */}
      {projectModal && (
        <div className="modal-backdrop" onClick={() => setProjectModal(null)}>
          <form className="modal-card" style={{ maxWidth: 540 }} onClick={(e) => e.stopPropagation()} onSubmit={handleSaveProject}>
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
                placeholder="org/repo or https://github.com/org/repo"
              />
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">{isZh ? "绑定网络域" : "Topology zone"}</label>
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
                      {p.name || p.id} ({p.id})
                    </option>
                  ))}
                </select>
              </div>
            </div>

            {/* Per-machine Directory Mapping */}
            <div className="field">
              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
                <label className="field-label">
                  {isZh ? "多机目录映射（不同机器可指向不同路径）" : "Per-machine directories"}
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
                      list="worktree-known-machines"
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
                <datalist id="worktree-known-machines">
                  {knownMachines.map((m) => (
                    <option key={m} value={m} />
                  ))}
                </datalist>
              </div>
            </div>

            <div className="field">
              <label className="field-label">{d.description}</label>
              <input
                className="field-input"
                value={projectModal.description}
                onChange={(e) => setProjectModal({ ...projectModal, description: e.target.value })}
                placeholder={isZh ? "项目简介或备注" : "Optional project summary"}
              />
            </div>

            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn" onClick={() => setProjectModal(null)}>
                {d.cancel}
              </button>
              <button type="submit" className="btn primary" disabled={busy}>
                {d.save}
              </button>
            </div>
          </form>
        </div>
      )}

      {/* Modal 2: Create / Edit Issue */}
      {issueModal && (
        <div className="modal-backdrop" onClick={() => setIssueModal(null)}>
          <form className="modal-card" onClick={(e) => e.stopPropagation()} onSubmit={handleSaveIssue}>
            <div style={{ fontWeight: 620, fontSize: 15 }}>
              {issueModal.attachSessionId
                ? isZh
                  ? "新建 Issue 并聚合会话"
                  : "Create issue & aggregate session"
                : issueModal.isNew
                  ? isZh
                    ? "新建 Issue"
                    : "New issue"
                  : isZh
                    ? `编辑 Issue · #${issueModal.id}`
                    : `Edit issue · #${issueModal.id}`}
            </div>

            <div className="field">
              <label className="field-label">{isZh ? "标题" : "Title"}</label>
              <input
                className="field-input"
                value={issueModal.title}
                onChange={(e) => setIssueModal({ ...issueModal, title: e.target.value })}
                placeholder={isZh ? "例如：执行池多机路由重构" : "e.g. Execution pool routing"}
                required
                autoFocus
              />
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">{isZh ? "状态" : "Status"}</label>
                <select
                  className="field-select"
                  value={issueModal.status}
                  onChange={(e) =>
                    setIssueModal({ ...issueModal, status: e.target.value as WorkIssueStatus })
                  }
                >
                  {ISSUE_STATUS_OPTIONS.map((opt) => (
                    <option key={opt.value} value={opt.value}>
                      {isZh ? opt.zh : opt.en}
                    </option>
                  ))}
                </select>
              </div>
              <div className="field">
                <label className="field-label">{isZh ? "父 Issue（可选）" : "Parent issue"}</label>
                <select
                  className="field-select"
                  value={issueModal.parent}
                  onChange={(e) => setIssueModal({ ...issueModal, parent: e.target.value })}
                >
                  <option value="">{isZh ? "顶层 Issue" : "Top-level"}</option>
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
              <label className="field-label">{isZh ? "专属能力池覆盖（可选）" : "Pool override (optional)"}</label>
              <select
                className="field-select"
                value={issueModal.pool}
                onChange={(e) => setIssueModal({ ...issueModal, pool: e.target.value })}
              >
                <option value="">{isZh ? "继承项目默认能力池" : "Inherit project default"}</option>
                {pools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name || p.id} ({p.id})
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
                placeholder={isZh ? "目标或验收说明" : "Goal or acceptance notes"}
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

      {/* Modal 3: Launch / Track Session in Tree */}
      {sessionModal && (
        <div className="modal-backdrop" onClick={() => setSessionModal(null)}>
          <form className="modal-card" onClick={(e) => e.stopPropagation()} onSubmit={handleCreateSession}>
            <div style={{ fontWeight: 620, fontSize: 15 }}>
              {isZh ? "发起 / 挂载会话" : "New session in tree"}
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">{isZh ? "归属位置" : "Attach to"}</label>
                <select
                  className="field-select"
                  value={sessionModal.issue}
                  onChange={(e) => setSessionModal({ ...sessionModal, issue: e.target.value })}
                >
                  <option value="">{isZh ? "项目直属（不绑定 Issue）" : "Direct under project"}</option>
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
              <label className="field-label">{isZh ? "会话标题" : "Session title"}</label>
              <input
                className="field-input"
                value={sessionModal.title}
                onChange={(e) => setSessionModal({ ...sessionModal, title: e.target.value })}
                placeholder={isZh ? "例如：排查 CI 失败 / 实现路由树" : "e.g. Implement routing tree"}
                autoFocus
              />
            </div>

            {/* Live Topology & Per-Machine Directory Resolve Preview */}
            <div className={`resolve-strip${sessionResolve?.verdict?.level === "blocked" ? " blocked" : ""}`} style={{ marginTop: 0 }}>
              <div style={{ fontSize: 11.5, fontWeight: 600, color: "var(--ink-2)" }}>
                {resolvingSession
                  ? isZh
                    ? "正在根据项目拓扑与目录映射计算落点…"
                    : "Resolving machine & directory…"
                  : isZh
                    ? "自动调度与目录落点预览"
                    : "Resolved placement & directory"}
              </div>
              {sessionResolve ? (
                <div style={{ fontSize: 12, display: "flex", flexDirection: "column", gap: 4 }}>
                  <div>
                    <span style={{ color: "var(--ink-3)" }}>{isZh ? "命中机器：" : "Machine: "}</span>
                    <span className="mono">{sessionResolve.machine || (isZh ? "当前无在线匹配机" : "none online")}</span>
                    {sessionResolve.spec?.model && (
                      <>
                        {" · "}
                        <span className="mono">{sessionResolve.spec.model}</span>
                      </>
                    )}
                  </div>
                  {sessionResolve.resolved_cwd && (
                    <div>
                      <span style={{ color: "var(--ink-3)" }}>{isZh ? "命中目录：" : "Directory: "}</span>
                      <span className="mono">{sessionResolve.resolved_cwd}</span>
                    </div>
                  )}
                </div>
              ) : (
                <div style={{ fontSize: 12, color: "var(--ink-3)" }}>
                  {isZh ? "选择能力池后将自动预览命中机器与本机目录。" : "Pick a pool to preview target machine & directory."}
                </div>
              )}
            </div>

            <div className="field">
              <label className="field-label">{isZh ? "工作目录覆盖（留空则自动用机器映射目录）" : "Directory override (optional)"}</label>
              <input
                className="field-input mono"
                value={sessionModal.cwd}
                onChange={(e) => setSessionModal({ ...sessionModal, cwd: e.target.value })}
                placeholder={sessionResolve?.resolved_cwd || "/path/to/repo"}
              />
            </div>

            {sessionResolve?.machine && (
              <label style={{ display: "flex", alignItems: "center", gap: 8, fontSize: 12.5, cursor: "pointer" }}>
                <input
                  type="checkbox"
                  checked={sessionModal.launchLive}
                  onChange={(e) => setSessionModal({ ...sessionModal, launchLive: e.target.checked })}
                />
                <span>
                  {isZh
                    ? `立即在 ${sessionResolve.machine} 拉起在线 Agent 会话`
                    : `Start live agent session on ${sessionResolve.machine}`}
                </span>
              </label>
            )}

            {sessionModal.launchLive && (
              <div className="field">
                <label className="field-label">{d.promptLabel}</label>
                <input
                  className="field-input"
                  value={sessionModal.prompt}
                  onChange={(e) => setSessionModal({ ...sessionModal, prompt: e.target.value })}
                  placeholder={d.promptPlaceholder}
                />
              </div>
            )}

            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn" onClick={() => setSessionModal(null)}>
                {d.cancel}
              </button>
              <button type="submit" className="btn primary" disabled={busy}>
                {sessionModal.launchLive ? d.launchBtn : isZh ? "挂载会话" : "Add session"}
              </button>
            </div>
          </form>
        </div>
      )}

      {/* Modal 4: Attach Polymorphic Resource Entity (to Project, Issue, or Session) */}
      {resourceModal && (
        <div className="modal-backdrop" onClick={() => setResourceModal(null)}>
          <form className="modal-card" onClick={(e) => e.stopPropagation()} onSubmit={handleSaveResource}>
            <div style={{ fontWeight: 620, fontSize: 15 }}>
              {isZh ? "挂载资源实体" : "Attach resource"} ·{" "}
              <span style={{ color: "var(--ink-2)", fontWeight: 500 }}>{resourceModal.targetLabel}</span>
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label className="field-label">{isZh ? "资源类型" : "Kind"}</label>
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
                <label className="field-label">{isZh ? "状态标签（可选）" : "Status (optional)"}</label>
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
                placeholder={isZh ? "例如：PR #17648 / 架构设计文档" : "e.g. PR #17648 / RFC Doc"}
                required
                autoFocus
              />
            </div>

            <div className="field">
              <label className="field-label">URL / Ref</label>
              <input
                className="field-input mono"
                value={resourceModal.url}
                onChange={(e) => setResourceModal({ ...resourceModal, url: e.target.value })}
                placeholder="https://github.com/..."
              />
            </div>

            <div className="field">
              <label className="field-label">{isZh ? "摘要（可选）" : "Summary (optional)"}</label>
              <input
                className="field-input"
                value={resourceModal.summary}
                onChange={(e) => setResourceModal({ ...resourceModal, summary: e.target.value })}
                placeholder={isZh ? "简短说明这份产出的内容" : "Short note about this artifact"}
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
