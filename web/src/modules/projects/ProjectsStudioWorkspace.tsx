import { useCallback, useEffect, useMemo, useState } from "react";
import type { ModulePageProps } from "../../core/module-host";
import { errorText } from "../../lib/api";
import {
  createProjectSessionRoot,
  deleteCoreProject,
  describeSessionWorkLocation,
  listAllProjectLinkableSessions,
  listCoreProjects,
  projectMachineDirs,
  projectMachines,
  saveCoreProject,
  setSessionProjectLink,
  type CoreProject,
  type ProjectDirectory,
  type ProjectLinkedSessionTree,
} from "../../lib/core-projects";
import {
  executionPools,
  executionTopology,
  resolveExecutionPool,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type ExecutionTopologyView,
} from "../../lib/execution-pools";
import { ago } from "../../lib/format";
import { navigate } from "../../lib/router";
import { refresh, useStore } from "../../lib/store";
import { useWorkspaceCatalog } from "../../lib/workspace-catalog";
import { Button, cx, Dialog, IconButton, Loading, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const inputCls =
  "h-9 w-full rounded-control bg-field px-3 text-[13px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

interface ProjectDraft {
  isNew: boolean;
  id: string;
  name: string;
  description: string;
  repo: string;
  directories: ProjectDirectory[];
  default_pool: string;
  zone: string;
  instructions: string;
  revision?: number;
}

type DetailTab = "config" | "sessions";
type NewSessionDirMode = "none" | "primary" | "secondary" | "custom";

function slugifyProjectId(input: string, existing: Set<string>): string {
  const base =
    input
      .trim()
      .toLowerCase()
      .replace(/[^a-z0-9_-]+/g, "-")
      .replace(/^[-_]+|[-_]+$/g, "")
      .slice(0, 48) || "project";
  const root = /^[a-z0-9]/.test(base) ? base : `p-${base}`;
  if (!existing.has(root)) return root;
  for (let i = 2; i < 99; i++) {
    const next = `${root.slice(0, 44)}-${i}`;
    if (!existing.has(next)) return next;
  }
  return `${root.slice(0, 40)}-${Date.now().toString(36).slice(-4)}`;
}

function projectToDraft(p: CoreProject): ProjectDraft {
  return {
    isNew: false,
    id: p.id,
    name: p.name || p.id,
    description: p.description || "",
    repo: p.repo || "",
    directories: (p.directories ?? []).map((d) => ({ ...d })),
    default_pool: p.default_pool || "",
    zone: p.zone || "",
    instructions: p.instructions || "",
    revision: p.revision,
  };
}

function emptyProjectDraft(defaultMachineId: string): ProjectDraft {
  return {
    isNew: true,
    id: "",
    name: "",
    description: "",
    repo: "",
    directories: defaultMachineId
      ? [{ machine_id: defaultMachineId, path: "", role: "primary", label: "主目录" }]
      : [],
    default_pool: "",
    zone: "",
    instructions: "",
  };
}

const STATE_BADGE: Record<string, { label: string; cls: string }> = {
  active: { label: "进行中", cls: "bg-blue-500/12 text-blue-600 dark:text-blue-400" },
  waiting: { label: "等待中", cls: "bg-amber-500/12 text-amber-600 dark:text-amber-400" },
  in_review: { label: "待审查", cls: "bg-purple-500/12 text-purple-600 dark:text-purple-400" },
  needs_you: { label: "待介入", cls: "bg-rose-500/12 text-rose-600 dark:text-rose-400" },
  completed: { label: "已完成", cls: "bg-emerald-500/12 text-emerald-600 dark:text-emerald-400" },
  failed: { label: "失败", cls: "bg-red-500/12 text-red-600 dark:text-red-400" },
  canceled: { label: "已取消", cls: "bg-field text-ink-3" },
};

const KIND_LABEL: Record<string, string> = {
  project: "项目级聚合",
  issue: "问题任务",
  session: "独立会话",
};

export function ProjectsStudioWorkspace({ path, onToggleSidebar }: ModulePageProps) {
  const machines = useStore((s) => s.machines);
  const { workspaces } = useWorkspaceCatalog(true);

  const [projects, setProjects] = useState<CoreProject[]>([]);
  const [pools, setPools] = useState<ExecutionPoolView[]>([]);
  const [topology, setTopology] = useState<ExecutionTopologyView | null>(null);
  const [allTrees, setAllTrees] = useState<ProjectLinkedSessionTree[]>([]);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);

  const [query, setQuery] = useState("");
  const [selectedId, setSelectedId] = useState<string | null>(path[0] || null);
  const [detailTab, setDetailTab] = useState<DetailTab>("config");
  const [draft, setDraft] = useState<ProjectDraft | null>(null);
  const [dirty, setDirty] = useState(false);
  const [busy, setBusy] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);

  // Add-machine directory state
  const [addMachineId, setAddMachineId] = useState("");

  // Resolve test state
  const [resolveBusy, setResolveBusy] = useState(false);
  const [resolveRes, setResolveRes] = useState<ExecutionPoolResolveResult | null>(null);

  // New project-linked session dialog
  const [newSessOpen, setNewSessOpen] = useState(false);
  const [newSessTitle, setNewSessTitle] = useState("");
  const [newSessKind, setNewSessKind] = useState<"project" | "issue" | "session">("project");
  const [newSessMachine, setNewSessMachine] = useState("");
  const [newSessDirMode, setNewSessDirMode] = useState<NewSessionDirMode>("none");
  const [newSessSecondaryIdx, setNewSessSecondaryIdx] = useState(0);
  const [newSessCustomPath, setNewSessCustomPath] = useState("");
  const [newSessAllowWrite, setNewSessAllowWrite] = useState(false);
  const [newSessBusy, setNewSessBusy] = useState(false);

  // Link existing unbound session picker
  const [linkSessionKey, setLinkSessionKey] = useState("");

  const defaultMachineId = useMemo(
    () => machines.find((m) => m.online)?.id || machines[0]?.id || "local",
    [machines],
  );

  const loadAll = useCallback(async (quiet = false) => {
    if (quiet) setRefreshing(true);
    else setLoading(true);
    try {
      const [projRes, poolRes, topoRes, treesRes] = await Promise.all([
        listCoreProjects().catch(() => ({ projects: [] })),
        executionPools().catch(() => ({ revision: 0, pools: [], rollbacks: [] })),
        executionTopology().catch(() => null),
        listAllProjectLinkableSessions().catch(() => ({ trees: [] })),
      ]);
      setProjects(projRes.projects ?? []);
      setPools(poolRes.pools ?? []);
      setTopology(topoRes);
      setAllTrees(treesRes.trees ?? []);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setLoading(false);
      setRefreshing(false);
    }
  }, []);

  useEffect(() => {
    void loadAll(false);
  }, [loadAll]);

  // Sync route /projects/<id> or initial selection
  useEffect(() => {
    const routeId = path[0] || null;
    if (routeId && projects.some((p) => p.id === routeId)) {
      const target = projects.find((p) => p.id === routeId)!;
      if (selectedId !== target.id || !draft) {
        setSelectedId(target.id);
        setDraft(projectToDraft(target));
        setDirty(false);
        setResolveRes(null);
      }
      return;
    }
    if (!draft && projects.length > 0) {
      const first = projects[0]!;
      setSelectedId(first.id);
      setDraft(projectToDraft(first));
      setDirty(false);
    }
  }, [path, projects, selectedId, draft]);

  const selectedProject = useMemo(
    () => (selectedId ? projects.find((p) => p.id === selectedId) : undefined),
    [projects, selectedId],
  );

  const sessionCountByProject = useMemo(() => {
    const map = new Map<string, number>();
    for (const t of allTrees) {
      const pid = t.node.project_id;
      if (pid) map.set(pid, (map.get(pid) ?? 0) + 1);
    }
    return map;
  }, [allTrees]);

  const boundSessions = useMemo(
    () => (selectedProject ? allTrees.filter((t) => t.node.project_id === selectedProject.id) : []),
    [allTrees, selectedProject],
  );

  const unboundSessions = useMemo(
    () => allTrees.filter((t) => !t.node.project_id),
    [allTrees],
  );

  const filteredProjects = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return projects;
    return projects.filter(
      (p) =>
        p.name.toLowerCase().includes(q) ||
        p.id.toLowerCase().includes(q) ||
        (p.repo && p.repo.toLowerCase().includes(q)) ||
        p.directories.some((d) => d.path.toLowerCase().includes(q)),
    );
  }, [projects, query]);

  const selectProject = (p: CoreProject) => {
    setSelectedId(p.id);
    setDraft(projectToDraft(p));
    setDirty(false);
    setConfirmDelete(false);
    setResolveRes(null);
    navigate(`/projects/${encodeURIComponent(p.id)}`);
  };

  const startNewProject = () => {
    setSelectedId(null);
    setDraft(emptyProjectDraft(defaultMachineId));
    setDetailTab("config");
    setDirty(true);
    setConfirmDelete(false);
    setResolveRes(null);
    navigate("/projects");
  };

  const patchDraft = (patch: Partial<ProjectDraft>) => {
    setDraft((prev) => (prev ? { ...prev, ...patch } : prev));
    setDirty(true);
  };

  // Group draft directories by machine_id while preserving indices for editing.
  const dirsByMachine = useMemo(() => {
    if (!draft) return [] as Array<{ machineId: string; rows: Array<{ index: number; dir: ProjectDirectory }> }>;
    const order: string[] = [];
    const map = new Map<string, Array<{ index: number; dir: ProjectDirectory }>>();
    draft.directories.forEach((dir, index) => {
      const mid = dir.machine_id || defaultMachineId;
      if (!map.has(mid)) {
        order.push(mid);
        map.set(mid, []);
      }
      map.get(mid)!.push({ index, dir });
    });
    return order.map((machineId) => ({ machineId, rows: map.get(machineId)! }));
  }, [draft, defaultMachineId]);

  const addDirectoryRow = (machineId: string, presetPath = "", role?: "primary" | "secondary", label = "") => {
    if (!draft) return;
    const mid = machineId.trim() || defaultMachineId;
    const hasPrimary = draft.directories.some((d) => d.machine_id === mid && d.role === "primary");
    const nextRole = role ?? (hasPrimary ? "secondary" : "primary");
    const nextDirs: ProjectDirectory[] = draft.directories.map((d) =>
      nextRole === "primary" && d.machine_id === mid && d.role === "primary"
        ? { ...d, role: "secondary" }
        : d,
    );
    nextDirs.push({
      machine_id: mid,
      path: presetPath,
      role: nextRole,
      label: label || (nextRole === "primary" ? "主目录" : ""),
      read_only: false,
    });
    patchDraft({ directories: nextDirs });
  };

  const updateDirRow = (index: number, patch: Partial<ProjectDirectory>) => {
    if (!draft) return;
    const target = draft.directories[index];
    if (!target) return;
    const next = draft.directories.map((d, i) => {
      if (i === index) return { ...d, ...patch };
      // Keep invariant: at most 1 primary directory per machine.
      if (patch.role === "primary" && d.machine_id === (patch.machine_id ?? target.machine_id) && d.role === "primary") {
        return { ...d, role: "secondary" as const };
      }
      return d;
    });
    patchDraft({ directories: next });
  };

  const removeDirRow = (index: number) => {
    if (!draft) return;
    patchDraft({ directories: draft.directories.filter((_, i) => i !== index) });
  };

  const handleSave = async () => {
    if (!draft) return;
    if (!draft.name.trim() && !draft.id.trim()) {
      toast("请填写项目名称", "error");
      return;
    }
    const cleanedDirs = draft.directories
      .map((d) => ({
        ...d,
        machine_id: d.machine_id.trim(),
        path: d.path.trim(),
        label: d.label?.trim() || undefined,
      }))
      .filter((d) => d.machine_id && d.path);

    const existingIds = new Set(projects.map((p) => p.id));
    const id = draft.isNew ? slugifyProjectId(draft.id || draft.name, existingIds) : draft.id;

    setBusy(true);
    try {
      const res = await saveCoreProject(id, {
        name: draft.name.trim() || id,
        description: draft.description.trim() || undefined,
        repo: draft.repo.trim() || undefined,
        directories: cleanedDirs,
        default_pool: draft.default_pool || undefined,
        zone: draft.zone || undefined,
        instructions: draft.instructions.trim() || undefined,
        revision: draft.isNew ? 0 : draft.revision,
      });
      toast(`已保存项目「${res.project.name}」`, "ok");
      setSelectedId(res.project.id);
      setDraft(projectToDraft(res.project));
      setDirty(false);
      navigate(`/projects/${encodeURIComponent(res.project.id)}`, true);
      await loadAll(true);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const handleDelete = async () => {
    if (!selectedProject) return;
    setBusy(true);
    try {
      await deleteCoreProject(selectedProject.id);
      toast(`已删除项目「${selectedProject.name}」（关联会话已保留并解除绑定）`, "ok");
      setSelectedId(null);
      setDraft(null);
      setDirty(false);
      setConfirmDelete(false);
      navigate("/projects", true);
      await loadAll(true);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const handleTestPlacement = async () => {
    if (!draft) return;
    const poolId = draft.default_pool || pools.find((p) => (p.kind || "node") === "node")?.id;
    if (!poolId) {
      toast("请先在「能力池」创建一个 Agent 执行池", "error");
      return;
    }
    setResolveBusy(true);
    try {
      const machineDirs = projectMachineDirs({ directories: draft.directories });
      const allowed = projectMachines({ directories: draft.directories });
      const res = await resolveExecutionPool({
        pool: poolId,
        project: draft.id || draft.name || undefined,
        machine_dirs: Object.keys(machineDirs).length > 0 ? machineDirs : undefined,
        allowed_machines: allowed.length > 0 ? allowed : undefined,
      });
      setResolveRes(res);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setResolveBusy(false);
    }
  };

  const openNewSessionDialog = () => {
    if (!selectedProject) return;
    const projMachines = projectMachines(selectedProject);
    const preferredMachine = projMachines[0] || defaultMachineId;
    setNewSessTitle("");
    setNewSessKind("project");
    setNewSessMachine(preferredMachine);
    setNewSessDirMode("none");
    setNewSessSecondaryIdx(0);
    setNewSessCustomPath("");
    setNewSessAllowWrite(false);
    setNewSessOpen(true);
  };

  const handleCreateProjectSession = async () => {
    if (!selectedProject) return;
    const mid = newSessMachine.trim() || defaultMachineId;
    const onMachine = selectedProject.directories.filter((d) => d.machine_id === mid);
    const primary = onMachine.find((d) => d.role === "primary");
    const secondaries = onMachine.filter((d) => d.role === "secondary");

    let wsPath = "";
    let baseCwd = "";
    if (newSessDirMode === "primary" && primary) {
      wsPath = primary.path;
      baseCwd = primary.path;
    } else if (newSessDirMode === "secondary" && secondaries[newSessSecondaryIdx]) {
      wsPath = secondaries[newSessSecondaryIdx]!.path;
      baseCwd = wsPath;
    } else if (newSessDirMode === "custom") {
      wsPath = newSessCustomPath.trim();
      baseCwd = wsPath;
    }

    const allowWrite = newSessAllowWrite && newSessDirMode !== "none";
    const sid = `proj-${selectedProject.id}-${Date.now().toString(36)}`;
    setNewSessBusy(true);
    try {
      const res = await createProjectSessionRoot({
        machine_id: mid,
        session_id: sid,
        kind: newSessKind,
        title: newSessTitle.trim() || `${selectedProject.name} · ${KIND_LABEL[newSessKind]}`,
        project_id: selectedProject.id,
        workspace: {
          mode: allowWrite ? "isolated_worktree" : "shared_ro",
          path: wsPath || undefined,
          base_cwd: allowWrite ? baseCwd || undefined : undefined,
        },
        policy: {
          allow_write: allowWrite,
          max_depth: 3,
          max_active_children: 4,
          max_tree_active: 12,
        },
      });
      toast("已创建项目关联会话", "ok");
      setNewSessOpen(false);
      await loadAll(true);
      navigate(`/session-tree/${encodeURIComponent(`${res.node.machine_id}~${res.node.session_id}`)}`);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setNewSessBusy(false);
    }
  };

  const handleLinkExisting = async () => {
    if (!selectedProject || !linkSessionKey) return;
    const target = unboundSessions.find((t) => `${t.node.machine_id}~${t.node.session_id}` === linkSessionKey);
    if (!target) return;
    setBusy(true);
    try {
      await setSessionProjectLink(target.node, selectedProject.id);
      toast(`已将「${target.node.title || target.node.session_id}」关联到本项目`, "ok");
      setLinkSessionKey("");
      await loadAll(true);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const handleUnlinkSession = async (tree: ProjectLinkedSessionTree) => {
    setBusy(true);
    try {
      await setSessionProjectLink(tree.node, "");
      toast("已解除该项目与会话的关联", "ok");
      await loadAll(true);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const machineName = (id: string) => machines.find((m) => m.id === id)?.name || id;
  const nodePools = useMemo(() => pools.filter((p) => (p.kind || "node") === "node"), [pools]);

  const dialogMachineDirs = useMemo(() => {
    if (!selectedProject) return { primary: undefined as ProjectDirectory | undefined, secondaries: [] as ProjectDirectory[] };
    const mid = newSessMachine || defaultMachineId;
    const onMachine = selectedProject.directories.filter((d) => d.machine_id === mid);
    return {
      primary: onMachine.find((d) => d.role === "primary"),
      secondaries: onMachine.filter((d) => d.role === "secondary"),
    };
  }, [selectedProject, newSessMachine, defaultMachineId]);

  return (
    <div className="flex h-full min-h-0 flex-1 flex-col bg-canvas">
      {/* Header */}
      <header className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-hairline bg-surface px-4 py-2.5 lg:px-5">
        <div className="flex min-w-0 items-center gap-2.5">
          {onToggleSidebar && (
            <IconButton icon="sidebar" size={16} label="切换侧栏" onClick={onToggleSidebar} className="lg:hidden" />
          )}
          <h1 className="text-[15px] font-semibold text-ink">项目</h1>
          <span className="text-[12px] text-ink-3">{projects.length} 个项目</span>
        </div>
        <div className="flex items-center gap-2">
          <Button size="sm" tone="secondary" icon="workflow" onClick={() => navigate("/session-tree")}>
            全部会话
          </Button>
          <Button
            size="sm"
            tone="secondary"
            icon="retry"
            busy={refreshing}
            onClick={() => void Promise.all([loadAll(true), Promise.resolve(refresh()).catch(() => undefined)])}
          >
            刷新
          </Button>
        </div>
      </header>

      {loading ? (
        <div className="flex flex-1 items-center justify-center">
          <Loading />
        </div>
      ) : (
        <div className="flex min-h-0 flex-1 flex-col lg:flex-row">
          {/* Left Project List */}
          <aside className="flex w-full shrink-0 flex-col border-b border-hairline bg-surface/35 lg:w-[276px] lg:border-r lg:border-b-0">
            <div className="flex items-center justify-between gap-2 px-4 pt-3.5 pb-2">
              <span className="text-[12.5px] font-medium text-ink-2">项目目录组</span>
              <Button size="sm" tone="primary" icon="plus" onClick={startNewProject}>
                新建项目
              </Button>
            </div>
            <div className="border-b border-hairline px-3 pb-2.5">
              <input
                className={cx(inputCls, "h-8 text-[12px]")}
                placeholder="搜索项目名、仓库或路径…"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
              />
            </div>

            <div className="flex-1 space-y-1 overflow-y-auto p-2.5">
              {filteredProjects.length === 0 ? (
                <div className="rounded-card border border-dashed border-hairline px-3.5 py-6 text-center text-[12.5px] text-ink-3">
                  {projects.length === 0 ? "还没有配置项目" : "无匹配项目"}
                </div>
              ) : (
                filteredProjects.map((p) => {
                  const active = selectedId === p.id && !draft?.isNew;
                  const mCount = projectMachines(p).length;
                  const sCount = sessionCountByProject.get(p.id) ?? 0;
                  return (
                    <button
                      key={p.id}
                      type="button"
                      onClick={() => selectProject(p)}
                      className={cx(
                        "flex w-full items-center gap-2.5 rounded-card px-2.5 py-2 text-left transition-colors",
                        active
                          ? "bg-surface shadow-xs ring-1 ring-inset ring-[var(--hairline)]"
                          : "hover:bg-hover/70",
                      )}
                    >
                      <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-control bg-field text-ink-2">
                        <Icon name="folder" size={15} />
                      </span>
                      <div className="min-w-0 flex-1">
                        <div className="truncate text-[13px] font-medium text-ink">{p.name}</div>
                        <div className="truncate text-[11.5px] text-ink-3">
                          {mCount} 台机器 · {p.directories.length} 个目录
                        </div>
                      </div>
                      {sCount > 0 && <Pill>{sCount}</Pill>}
                    </button>
                  );
                })
              )}
            </div>
          </aside>

          {/* Right Project Detail */}
          <section className="min-h-0 flex-1 overflow-y-auto px-5 py-5 lg:px-8">
            {!draft ? (
              <div className="mx-auto flex max-w-2xl flex-col items-center justify-center rounded-card border border-dashed border-hairline bg-surface/40 px-6 py-14 text-center">
                <Icon name="folder" size={26} className="text-ink-3" />
                <h3 className="mt-3 text-[15px] font-semibold text-ink">创建你的第一个项目</h3>
                <p className="mt-1.5 max-w-md text-[12.5px] leading-relaxed text-ink-3">
                  项目是一组跨机器目录绑定（每台机器 1 个主目录 + 多个副目录），同时与项目级和独立会话松耦合联动——归属项目的会话可以自由运行在项目目录、隔离工作树或无目录规划中。
                </p>
                <Button className="mt-5" tone="primary" icon="plus" onClick={startNewProject}>
                  新建项目
                </Button>
              </div>
            ) : (
              <div className="mx-auto max-w-3xl space-y-5">
                {/* Detail Header */}
                <div className="flex flex-wrap items-start justify-between gap-3 border-b border-hairline pb-4">
                  <div className="flex min-w-0 flex-1 items-center gap-3">
                    <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-card bg-field text-ink-2 shadow-inset-field">
                      <Icon name="folder" size={18} />
                    </span>
                    <div className="min-w-0 flex-1">
                      <input
                        className="w-full bg-transparent text-[17px] font-semibold text-ink outline-none placeholder:text-ink-3"
                        placeholder="输入项目名称，例如 Persona Core"
                        value={draft.name}
                        onChange={(e) => patchDraft({ name: e.target.value })}
                      />
                      <div className="mt-1 flex flex-wrap items-center gap-2 text-[12px] text-ink-3">
                        {draft.isNew ? (
                          <input
                            className="w-44 rounded-control bg-field px-2 py-0.5 font-mono text-[11.5px] text-ink outline-none placeholder:text-ink-3"
                            placeholder="自动生成 ID (slug)"
                            value={draft.id}
                            onChange={(e) => patchDraft({ id: e.target.value })}
                            spellCheck={false}
                          />
                        ) : (
                          <span className="font-mono">{draft.id}</span>
                        )}
                        {dirty && (
                          <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[11px] font-medium text-amber-600 dark:text-amber-400">
                            有未保存更改
                          </span>
                        )}
                      </div>
                    </div>
                  </div>

                  <div className="flex shrink-0 flex-wrap items-center gap-2">
                    {!draft.isNew && (
                      <Button size="sm" tone="secondary" icon="play" busy={resolveBusy} onClick={() => void handleTestPlacement()}>
                        测试调度
                      </Button>
                    )}
                    {!draft.isNew &&
                      (confirmDelete ? (
                        <>
                          <Button size="sm" tone="quiet" disabled={busy} onClick={() => setConfirmDelete(false)}>
                            取消
                          </Button>
                          <Button size="sm" tone="danger" busy={busy} onClick={() => void handleDelete()}>
                            确认删除
                          </Button>
                        </>
                      ) : (
                        <Button size="sm" tone="quiet" disabled={busy} onClick={() => setConfirmDelete(true)}>
                          <span className="text-red-500">删除</span>
                        </Button>
                      ))}
                    <Button size="sm" tone="primary" busy={busy} onClick={() => void handleSave()}>
                      保存项目
                    </Button>
                  </div>
                </div>

                {/* Sub-tabs: Directories & Config | Linked Sessions */}
                {!draft.isNew && (
                  <div className="flex items-center justify-between gap-2">
                    <div className="inline-flex rounded-control bg-field p-0.5">
                      <button
                        type="button"
                        onClick={() => setDetailTab("config")}
                        className={cx(
                          "rounded-control px-3 py-1 text-[12.5px] font-medium transition-colors",
                          detailTab === "config" ? "bg-surface text-ink shadow-xs" : "text-ink-3 hover:text-ink",
                        )}
                      >
                        目录组与配置 ({draft.directories.length})
                      </button>
                      <button
                        type="button"
                        onClick={() => setDetailTab("sessions")}
                        className={cx(
                          "rounded-control px-3 py-1 text-[12.5px] font-medium transition-colors",
                          detailTab === "sessions" ? "bg-surface text-ink shadow-xs" : "text-ink-3 hover:text-ink",
                        )}
                      >
                        关联会话 ({boundSessions.length})
                      </button>
                    </div>
                    <Button size="sm" tone="secondary" icon="plus" onClick={openNewSessionDialog}>
                      发起项目会话
                    </Button>
                  </div>
                )}

                {/* Resolve placement diagnostic banner */}
                {resolveRes && (
                  <div className="rounded-card border border-hairline bg-surface p-3.5 text-[12.5px]">
                    <div className="flex items-center justify-between">
                      <span className="font-medium text-ink">
                        调度命中：<span className="font-mono">{resolveRes.machine || "无在线机器"}</span> · 工作目录：
                        <span className="font-mono">{resolveRes.resolved_cwd || "未映射主目录"}</span>
                      </span>
                      <button type="button" className="text-[11.5px] text-ink-3 hover:text-ink" onClick={() => setResolveRes(null)}>
                        收起
                      </button>
                    </div>
                    {resolveRes.reason && <p className="mt-1 text-[12px] text-ink-3">{resolveRes.reason}</p>}
                  </div>
                )}

                {detailTab === "sessions" && !draft.isNew && selectedProject ? (
                  <div className="space-y-4">
                    <div className="rounded-card border border-hairline bg-surface/50 px-4 py-3 text-[12px] text-ink-2">
                      逻辑归属与运行目录解耦：归属「{selectedProject.name}」的会话可自由运行在<strong>无目录纯规划</strong>、<strong>项目主目录</strong>、<strong>副目录</strong>或<strong>任意自定义路径</strong>，子会话自动继承本项目归属。
                    </div>

                    {/* Link existing unbound session */}
                    {unboundSessions.length > 0 && (
                      <div className="flex flex-wrap items-center gap-2 rounded-card border border-hairline bg-surface/60 px-3.5 py-2.5">
                        <span className="text-[12px] text-ink-2">关联已有会话：</span>
                        <select
                          className={cx(inputCls, "h-8 max-w-xs flex-1 text-[12px]")}
                          value={linkSessionKey}
                          onChange={(e) => setLinkSessionKey(e.target.value)}
                        >
                          <option value="">选择未归属项目的根会话…</option>
                          {unboundSessions.map((t) => {
                            const k = `${t.node.machine_id}~${t.node.session_id}`;
                            return (
                              <option key={k} value={k}>
                                {t.node.title || t.node.session_id} ({machineName(t.node.machine_id)})
                              </option>
                            );
                          })}
                        </select>
                        <Button size="sm" tone="secondary" disabled={!linkSessionKey || busy} onClick={() => void handleLinkExisting()}>
                          关联
                        </Button>
                      </div>
                    )}

                    {/* Bound sessions list */}
                    {boundSessions.length === 0 ? (
                      <div className="rounded-card border border-dashed border-hairline bg-surface/35 px-6 py-10 text-center">
                        <Icon name="workflow" size={22} className="mx-auto text-ink-3" />
                        <p className="mt-2 text-[13px] font-medium text-ink">该项目暂无关联会话</p>
                        <p className="mt-1 text-[12px] text-ink-3">
                          点击上方「发起项目会话」创建一个项目级聚合根或普通会话，或将已有会话关联进来。
                        </p>
                        <Button className="mt-4" size="sm" tone="primary" icon="plus" onClick={openNewSessionDialog}>
                          发起项目会话
                        </Button>
                      </div>
                    ) : (
                      <div className="space-y-2.5">
                        {boundSessions.map((tree) => {
                          const n = tree.node;
                          const loc = describeSessionWorkLocation(n, selectedProject);
                          const st = STATE_BADGE[n.state] ?? { label: n.state, cls: "bg-field text-ink-2" };
                          const seg = `${n.machine_id}~${n.session_id}`;
                          return (
                            <div
                              key={seg}
                              className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-hairline bg-surface/70 p-3.5"
                            >
                              <button
                                type="button"
                                onClick={() => navigate(`/session-tree/${encodeURIComponent(seg)}`)}
                                className="min-w-0 flex-1 text-left"
                              >
                                <div className="flex flex-wrap items-center gap-2">
                                  <span className="truncate text-[13.5px] font-semibold text-ink hover:underline">
                                    {n.title || n.session_id}
                                  </span>
                                  <span className={cx("rounded-full px-2 py-0.5 text-[11px] font-medium", st.cls)}>
                                    {st.label}
                                  </span>
                                  <Pill>{KIND_LABEL[n.kind] || n.kind}</Pill>
                                  {tree.rollup.total > 1 && <Pill>{tree.rollup.total} 节点</Pill>}
                                </div>
                                <div className="mt-1.5 flex flex-wrap items-center gap-2 text-[11.5px] text-ink-3">
                                  <span>机器：{machineName(n.machine_id)}</span>
                                  <span>·</span>
                                  <span
                                    className={cx(
                                      "rounded px-1.5 py-0.5 text-[11px] font-medium",
                                      loc.kind === "primary"
                                        ? "bg-emerald-500/12 text-emerald-700 dark:text-emerald-300"
                                        : loc.kind === "secondary"
                                          ? "bg-blue-500/12 text-blue-700 dark:text-blue-300"
                                          : loc.kind === "none"
                                            ? "bg-field text-ink-2"
                                            : "bg-amber-500/12 text-amber-700 dark:text-amber-300",
                                    )}
                                  >
                                    {loc.label}
                                  </span>
                                  {loc.path && <span className="truncate font-mono text-[11px]">{loc.path}</span>}
                                  {n.updated_at && <span>· {ago(n.updated_at)}</span>}
                                </div>
                              </button>

                              <div className="flex shrink-0 items-center gap-1.5">
                                <Button size="sm" tone="secondary" onClick={() => navigate(`/session-tree/${encodeURIComponent(seg)}`)}>
                                  进入看板 →
                                </Button>
                                <Button size="sm" tone="quiet" disabled={busy} onClick={() => void handleUnlinkSession(tree)}>
                                  解绑
                                </Button>
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>
                ) : (
                  <div className="space-y-6">
                    {/* Basic Metadata */}
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <label className="space-y-1">
                        <span className="text-[12px] font-medium text-ink-2">仓库标识（可选）</span>
                        <input
                          className={cx(inputCls, "font-mono")}
                          placeholder="owner/repo"
                          value={draft.repo}
                          onChange={(e) => patchDraft({ repo: e.target.value })}
                          spellCheck={false}
                        />
                      </label>
                      <label className="space-y-1">
                        <span className="text-[12px] font-medium text-ink-2">一句话说明</span>
                        <input
                          className={inputCls}
                          placeholder="例如：Persona Core 后端与原生前端主仓"
                          value={draft.description}
                          onChange={(e) => patchDraft({ description: e.target.value })}
                        />
                      </label>
                      <label className="space-y-1">
                        <span className="text-[12px] font-medium text-ink-2">默认能力池（可选）</span>
                        <select
                          className={inputCls}
                          value={draft.default_pool}
                          onChange={(e) => patchDraft({ default_pool: e.target.value })}
                        >
                          <option value="">不限定（继承全局默认）</option>
                          {nodePools.map((p) => (
                            <option key={p.id} value={p.id}>
                              {p.name || p.id}
                            </option>
                          ))}
                        </select>
                      </label>
                      <label className="space-y-1">
                        <span className="text-[12px] font-medium text-ink-2">限定网络域（可选）</span>
                        <select
                          className={inputCls}
                          value={draft.zone}
                          onChange={(e) => patchDraft({ zone: e.target.value })}
                        >
                          <option value="">按目录所在机器自动匹配</option>
                          {(topology?.zones ?? []).map((z) => (
                            <option key={z.id} value={z.id}>
                              {z.name || z.id}
                            </option>
                          ))}
                        </select>
                      </label>
                    </div>

                    {/* Multi-machine Primary + Secondary Directory Groups */}
                    <div className="space-y-3 border-t border-hairline pt-5">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div>
                          <h2 className="text-[13.5px] font-semibold text-ink">机器目录组（1 主目录 + 多个副目录）</h2>
                          <p className="mt-0.5 text-[12px] text-ink-3">
                            每台机器可配置 1 个主目录和任意个副目录（如公共库、文档仓、只读参考目录）；多台机器可映射同一项目的不同检出路径。
                          </p>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <select
                            className={cx(inputCls, "h-8 w-36 text-[12px]")}
                            value={addMachineId || defaultMachineId}
                            onChange={(e) => setAddMachineId(e.target.value)}
                          >
                            {machines.map((m) => (
                              <option key={m.id} value={m.id}>
                                {m.name || m.id}
                              </option>
                            ))}
                            {machines.length === 0 && <option value="local">local</option>}
                          </select>
                          <Button
                            size="sm"
                            tone="secondary"
                            icon="plus"
                            onClick={() => addDirectoryRow(addMachineId || defaultMachineId)}
                          >
                            添加目录
                          </Button>
                        </div>
                      </div>

                      {dirsByMachine.length === 0 ? (
                        <div className="rounded-card border border-dashed border-hairline bg-surface/40 px-4 py-6 text-center text-[12.5px] text-ink-3">
                          暂未绑定目录；点击右上角「添加目录」绑定本机或远端机器的主/副目录。
                        </div>
                      ) : (
                        <div className="space-y-3">
                          {dirsByMachine.map(({ machineId, rows }) => {
                            const machineWorkspaces = workspaces.filter(
                              (w) =>
                                w.machine_id === machineId &&
                                w.cwd &&
                                !rows.some((r) => r.dir.path.trim() === w.cwd.trim()),
                            );
                            return (
                              <div key={machineId} className="space-y-2.5 rounded-card border border-hairline bg-surface/65 p-3.5">
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                  <div className="flex items-center gap-2">
                                    <Icon name="machine" size={14} className="text-ink-2" />
                                    <span className="text-[13px] font-semibold text-ink">{machineName(machineId)}</span>
                                    <span className="font-mono text-[11px] text-ink-3">{machineId}</span>
                                  </div>
                                  <Button
                                    size="sm"
                                    tone="quiet"
                                    icon="plus"
                                    onClick={() => addDirectoryRow(machineId, "", "secondary")}
                                  >
                                    加副目录
                                  </Button>
                                </div>

                                <div className="space-y-2">
                                  {rows.map(({ index, dir }) => (
                                    <div key={index} className="flex flex-wrap items-center gap-2 rounded-control bg-field/50 p-2">
                                      <button
                                        type="button"
                                        title="点击切换主目录 / 副目录（每台机器最多 1 个主目录）"
                                        onClick={() =>
                                          updateDirRow(index, {
                                            role: dir.role === "primary" ? "secondary" : "primary",
                                          })
                                        }
                                        className={cx(
                                          "shrink-0 rounded-control px-2 py-1 text-[11.5px] font-medium transition-colors",
                                          dir.role === "primary"
                                            ? "bg-ink text-canvas"
                                            : "bg-surface text-ink-2 ring-1 ring-inset ring-[var(--hairline)]",
                                        )}
                                      >
                                        {dir.role === "primary" ? "主目录" : "副目录"}
                                      </button>

                                      <input
                                        className={cx(inputCls, "h-8 min-w-[200px] flex-1 font-mono text-[12px]")}
                                        placeholder="/path/to/repo"
                                        value={dir.path}
                                        onChange={(e) => updateDirRow(index, { path: e.target.value })}
                                        spellCheck={false}
                                      />

                                      <input
                                        className={cx(inputCls, "h-8 w-28 text-[12px]")}
                                        placeholder="标签（可选）"
                                        value={dir.label || ""}
                                        onChange={(e) => updateDirRow(index, { label: e.target.value })}
                                      />

                                      {dir.role === "secondary" && (
                                        <label className="inline-flex cursor-pointer items-center gap-1 text-[11.5px] text-ink-2">
                                          <input
                                            type="checkbox"
                                            checked={Boolean(dir.read_only)}
                                            onChange={(e) => updateDirRow(index, { read_only: e.target.checked })}
                                          />
                                          只读
                                        </label>
                                      )}

                                      <button
                                        type="button"
                                        className="px-1.5 text-[11.5px] text-red-500 hover:underline"
                                        onClick={() => removeDirRow(index)}
                                      >
                                        移除
                                      </button>
                                    </div>
                                  ))}
                                </div>

                                {/* Quick-pick from live discovered host workspaces */}
                                {machineWorkspaces.length > 0 && (
                                  <div className="flex flex-wrap items-center gap-1.5 pt-1">
                                    <span className="text-[11px] text-ink-3">快速填入该机已有目录：</span>
                                    {machineWorkspaces.slice(0, 6).map((w) => (
                                      <button
                                        key={`${w.machine_id}:${w.cwd}`}
                                        type="button"
                                        onClick={() => addDirectoryRow(machineId, w.cwd, undefined, w.title || "")}
                                        className="rounded-control border border-dashed border-hairline px-2 py-0.5 font-mono text-[11px] text-ink-3 hover:border-ink hover:text-ink"
                                      >
                                        + {w.cwd}
                                      </button>
                                    ))}
                                  </div>
                                )}
                              </div>
                            );
                          })}
                        </div>
                      )}
                    </div>

                    {/* Project Instructions */}
                    <div className="space-y-1.5 border-t border-hairline pt-5">
                      <span className="text-[13px] font-medium text-ink">项目级上下文说明（Instructions，可选）</span>
                      <p className="text-[11.5px] text-ink-3">
                        参考 Remi 项目指令：记录本项目的仓库约定、构建命令与边界说明，供后续智能体与项目会话自动引用。
                      </p>
                      <textarea
                        rows={4}
                        className="w-full rounded-control bg-field p-3 text-[12.5px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
                        placeholder="例如：主仓负责 Go 后端与 Web Core，副目录 sdk 仅只读参考；所有改动禁止 auto_commit。"
                        value={draft.instructions}
                        onChange={(e) => patchDraft({ instructions: e.target.value })}
                      />
                    </div>
                  </div>
                )}
              </div>
            )}
          </section>
        </div>
      )}

      {/* Create Project-Linked Session Dialog */}
      {newSessOpen && selectedProject && (
        <Dialog
          open
          onClose={() => setNewSessOpen(false)}
          width={560}
          title={`为「${selectedProject.name}」发起会话`}
          footer={
            <>
              <Button tone="quiet" onClick={() => setNewSessOpen(false)}>
                取消
              </Button>
              <Button tone="primary" busy={newSessBusy} onClick={() => void handleCreateProjectSession()}>
                创建并进入
              </Button>
            </>
          }
        >
          <div className="space-y-4 text-[13px]">
            <label className="block space-y-1">
              <span className="text-[12px] font-medium text-ink-2">会话标题</span>
              <input
                className={inputCls}
                placeholder={`例如：${selectedProject.name} P2 架构规划`}
                value={newSessTitle}
                onChange={(e) => setNewSessTitle(e.target.value)}
                autoFocus
              />
            </label>

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="space-y-1">
                <span className="text-[12px] font-medium text-ink-2">会话形态</span>
                <select
                  className={inputCls}
                  value={newSessKind}
                  onChange={(e) => setNewSessKind(e.target.value as "project" | "issue" | "session")}
                >
                  <option value="project">项目级聚合根 (project)</option>
                  <option value="issue">问题任务 (issue)</option>
                  <option value="session">独立会话 (session)</option>
                </select>
              </label>

              <label className="space-y-1">
                <span className="text-[12px] font-medium text-ink-2">运行机器</span>
                <select
                  className={inputCls}
                  value={newSessMachine}
                  onChange={(e) => {
                    setNewSessMachine(e.target.value);
                    setNewSessSecondaryIdx(0);
                  }}
                >
                  {machines.map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.name || m.id}
                    </option>
                  ))}
                  {machines.length === 0 && <option value="local">local</option>}
                </select>
              </label>
            </div>

            {/* Orthogonal Working Directory Selector */}
            <div className="space-y-2 rounded-card border border-hairline bg-surface/60 p-3.5">
              <div>
                <span className="text-[12.5px] font-medium text-ink">运行工作目录（与项目归属解耦，自由选择）</span>
                <p className="mt-0.5 text-[11.5px] text-ink-3">
                  属于本项目的会话不一定工作在项目目录内，例如规划/协调会话可直接无目录运行。
                </p>
              </div>
              <div className="flex flex-wrap gap-1.5">
                {([
                  { id: "none", label: "无目录（规划/讨论）", disabled: false },
                  { id: "primary", label: "项目主目录", disabled: !dialogMachineDirs.primary },
                  { id: "secondary", label: "项目副目录", disabled: dialogMachineDirs.secondaries.length === 0 },
                  { id: "custom", label: "自定义路径", disabled: false },
                ] as const).map((opt) => (
                  <button
                    key={opt.id}
                    type="button"
                    disabled={opt.disabled}
                    onClick={() => setNewSessDirMode(opt.id)}
                    className={cx(
                      "rounded-control border px-2.5 py-1 text-[12px] transition-colors disabled:opacity-40",
                      newSessDirMode === opt.id
                        ? "border-ink bg-surface text-ink"
                        : "border-hairline bg-field/50 text-ink-2",
                    )}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>

              {newSessDirMode === "primary" && dialogMachineDirs.primary && (
                <div className="rounded-control bg-field px-3 py-1.5 font-mono text-[12px] text-ink">
                  {dialogMachineDirs.primary.path}
                </div>
              )}

              {newSessDirMode === "secondary" && dialogMachineDirs.secondaries.length > 0 && (
                <select
                  className={cx(inputCls, "font-mono text-[12px]")}
                  value={newSessSecondaryIdx}
                  onChange={(e) => setNewSessSecondaryIdx(Number(e.target.value))}
                >
                  {dialogMachineDirs.secondaries.map((d, i) => (
                    <option key={`${d.path}-${i}`} value={i}>
                      {d.label ? `${d.label} · ` : ""}{d.path}{d.read_only ? " (只读)" : ""}
                    </option>
                  ))}
                </select>
              )}

              {newSessDirMode === "custom" && (
                <input
                  className={cx(inputCls, "font-mono")}
                  placeholder="/path/to/any/directory"
                  value={newSessCustomPath}
                  onChange={(e) => setNewSessCustomPath(e.target.value)}
                  spellCheck={false}
                />
              )}

              {newSessDirMode !== "none" && (
                <label className="inline-flex cursor-pointer items-center gap-2 pt-1 text-[12px] text-ink-2">
                  <input
                    type="checkbox"
                    checked={newSessAllowWrite}
                    onChange={(e) => setNewSessAllowWrite(e.target.checked)}
                  />
                  允许写代码（强制使用隔离 git worktree，禁止 auto_commit）
                </label>
              )}
            </div>
          </div>
        </Dialog>
      )}
    </div>
  );
}
