import { useEffect, useMemo, useState } from "react";
import { errorText } from "../../lib/api";
import {
  executionTopology,
  resolveExecutionPool,
  type ExecutionPoolResolveResult,
  type ExecutionTopologyView,
} from "../../lib/execution-pools";
import { navigate } from "../../lib/router";
import {
  resolveNodeDisplayTitle,
  resolveRootOption,
  type SessionLabelLookupContext,
} from "../../lib/session-tree-labels";
import { refreshTodos, useStore } from "../../lib/store";
import { byTime } from "../../lib/times";
import { createTodo } from "../../lib/todos";
import { useWorkspaceCatalog } from "../../lib/workspace-catalog";
import { Button, cx, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import {
  isTerminalState,
  nodeKey,
  nodeMachineDirs,
  nodeMachines,
  type ExecutionPoolSummary,
  type SessionDirectory,
  type SessionTreeConfigRequest,
  type SessionTreeNode,
  type SessionTreeNodeKind,
  type SessionTreeReparentRequest,
  type SessionTreeView,
} from "./contracts";

const inputCls =
  "h-9 w-full rounded-control bg-field px-3 text-[13px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

interface Props {
  node: SessionTreeNode;
  allTrees: readonly SessionTreeView[];
  pools: readonly ExecutionPoolSummary[];
  directActive: number;
  treeActive: number;
  onSaveConfig: (req: SessionTreeConfigRequest) => Promise<void>;
  onReparent: (req: SessionTreeReparentRequest) => Promise<void>;
  onCancelSubtree: () => Promise<void>;
}

export function SessionConfigTab({
  node,
  allTrees,
  pools,
  directActive,
  treeActive,
  onSaveConfig,
  onReparent,
  onCancelSubtree,
}: Props) {
  const machines = useStore((s) => s.machines);
  const sessions = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const lookupCtx = useMemo<SessionLabelLookupContext>(
    () => ({ sessions, sessionSummaries, machines }),
    [sessions, sessionSummaries, machines],
  );
  const todos = useStore((s) => s.todos);
  const { workspaces } = useWorkspaceCatalog(true);

  const [topology, setTopology] = useState<ExecutionTopologyView | null>(null);
  const [todoPick, setTodoPick] = useState("");
  const [todoBusy, setTodoBusy] = useState(false);
  const [title, setTitle] = useState(node.title || "");
  const [kind, setKind] = useState<SessionTreeNodeKind>(node.kind || "session");
  const [description, setDescription] = useState(node.description || "");
  const [repo, setRepo] = useState(node.repo || "");
  const [directories, setDirectories] = useState<SessionDirectory[]>(() =>
    (node.directories ?? []).map((d) => ({ ...d })),
  );
  const [defaultPool, setDefaultPool] = useState(node.default_pool || "");
  const [zone, setZone] = useState(node.zone || "");
  const [instructions, setInstructions] = useState(node.instructions || "");
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);

  const [addMachineId, setAddMachineId] = useState("");
  const [resolveBusy, setResolveBusy] = useState(false);
  const [resolveRes, setResolveRes] = useState<ExecutionPoolResolveResult | null>(null);

  const [reparentTarget, setReparentTarget] = useState("");
  const [reparentBusy, setReparentBusy] = useState(false);

  const defaultMachineId = useMemo(
    () => machines.find((m) => m.online)?.id || machines[0]?.id || node.machine_id || "local",
    [machines, node.machine_id],
  );

  useEffect(() => {
    setTitle(node.title || "");
    setKind(node.kind || "session");
    setDescription(node.description || "");
    setRepo(node.repo || "");
    setDirectories((node.directories ?? []).map((d) => ({ ...d })));
    setDefaultPool(node.default_pool || "");
    setZone(node.zone || "");
    setInstructions(node.instructions || "");
    setDirty(false);
    setResolveRes(null);
    setReparentTarget("");
    setTodoPick("");
  }, [
    node.machine_id,
    node.session_id,
    node.updated_at,
  ]);

  const boundTodo = useMemo(
    () => (node.todo_id ? todos.find((td) => td.id === node.todo_id) ?? null : null),
    [todos, node.todo_id],
  );
  const openTodos = useMemo(() => todos.filter((td) => !td.done_at), [todos]);

  const handleBindTodo = async (todoId: string) => {
    setTodoBusy(true);
    try {
      await onSaveConfig({
        machine_id: node.machine_id,
        session_id: node.session_id,
        todo_id: todoId,
      });
      await refreshTodos();
      setTodoPick("");
      toast(todoId ? "已绑定待办（状态与督办已联动）" : "已解除待办绑定");
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setTodoBusy(false);
    }
  };

  const handleCreateAndBindTodo = async () => {
    setTodoBusy(true);
    try {
      const created = await createTodo(resolveNodeDisplayTitle(node, lookupCtx), node.description || undefined, undefined, {
        plan: { item_type: "task" },
      });
      await onSaveConfig({
        machine_id: node.machine_id,
        session_id: node.session_id,
        todo_id: created.id,
      });
      await refreshTodos();
      toast(`已创建并绑定待办「${created.title}」`);
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setTodoBusy(false);
    }
  };

  useEffect(() => {
    void executionTopology()
      .then(setTopology)
      .catch(() => null);
  }, []);

  const machineName = (id: string) => machines.find((m) => m.id === id)?.name || id;
  const nodePools = useMemo(() => pools.filter((p) => (p.kind || "node") === "node"), [pools]);

  const dirsByMachine = useMemo(() => {
    const order: string[] = [];
    const map = new Map<string, Array<{ index: number; dir: SessionDirectory }>>();
    directories.forEach((dir, index) => {
      const mid = dir.machine_id || defaultMachineId;
      if (!map.has(mid)) {
        order.push(mid);
        map.set(mid, []);
      }
      map.get(mid)!.push({ index, dir });
    });
    return order.map((machineId) => ({ machineId, rows: map.get(machineId)! }));
  }, [directories, defaultMachineId]);

  const addDirectoryRow = (machineId: string, presetPath = "", role?: "primary" | "secondary", label = "") => {
    const mid = machineId.trim() || defaultMachineId;
    const hasPrimary = directories.some((d) => d.machine_id === mid && d.role === "primary");
    const nextRole = role ?? (hasPrimary ? "secondary" : "primary");
    const nextDirs: SessionDirectory[] = directories.map((d) =>
      nextRole === "primary" && d.machine_id === mid && d.role === "primary" ? { ...d, role: "secondary" } : d,
    );
    nextDirs.push({
      machine_id: mid,
      path: presetPath,
      role: nextRole,
      label: label || (nextRole === "primary" ? "主目录" : ""),
      read_only: false,
    });
    setDirectories(nextDirs);
    setDirty(true);
  };

  const updateDirRow = (index: number, patch: Partial<SessionDirectory>) => {
    const target = directories[index];
    if (!target) return;
    setDirectories(
      directories.map((d, i) => {
        if (i === index) return { ...d, ...patch };
        if (patch.role === "primary" && d.machine_id === (patch.machine_id ?? target.machine_id) && d.role === "primary") {
          return { ...d, role: "secondary" as const };
        }
        return d;
      }),
    );
    setDirty(true);
  };

  const removeDirRow = (index: number) => {
    setDirectories(directories.filter((_, i) => i !== index));
    setDirty(true);
  };

  const handleSave = async () => {
    const cleanedDirs = directories
      .map((d) => ({
        ...d,
        machine_id: d.machine_id.trim(),
        path: d.path.trim(),
        label: d.label?.trim() || undefined,
      }))
      .filter((d) => d.machine_id && d.path);

    setSaving(true);
    try {
      await onSaveConfig({
        machine_id: node.machine_id,
        session_id: node.session_id,
        title: title.trim() || node.session_id,
        kind,
        description: description.trim(),
        repo: repo.trim(),
        directories: cleanedDirs,
        default_pool: defaultPool,
        zone,
        instructions: instructions.trim(),
      });
      setDirty(false);
    } finally {
      setSaving(false);
    }
  };

  const handleTestPlacement = async () => {
    const poolId = defaultPool || nodePools[0]?.id;
    if (!poolId) {
      toast("请先在「能力池」创建一个 Agent 执行池", "error");
      return;
    }
    setResolveBusy(true);
    try {
      const mDirs = nodeMachineDirs({ directories });
      const allowed = nodeMachines({ directories });
      const res = await resolveExecutionPool({
        pool: poolId,
        project: title.trim() || node.session_id,
        machine_dirs: Object.keys(mDirs).length > 0 ? mDirs : undefined,
        allowed_machines: allowed.length > 0 ? allowed : undefined,
      });
      setResolveRes(res);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setResolveBusy(false);
    }
  };

  // Candidate parents for reparenting (exclude self and current parent), preserving projections for readable labels.
  const candidateParents = useMemo(() => {
    const selfKey = nodeKey(node);
    const curParentKey = node.parent_machine_id && node.parent_session_id ? `${node.parent_machine_id}/${node.parent_session_id}` : "";
    const out: { tv: SessionTreeView; resolved: ReturnType<typeof resolveRootOption>; isProject: boolean; sortTime: string }[] = [];
    const seen = new Set<string>();
    const walk = (tv: SessionTreeView) => {
      const k = nodeKey(tv.node);
      if (k !== selfKey && k !== curParentKey && !seen.has(k)) {
        seen.add(k);
        out.push({
          tv,
          resolved: resolveRootOption(tv, lookupCtx),
          isProject: tv.node.kind === "project" || (tv.node.directories?.length ?? 0) > 0,
          sortTime: tv.projection?.sort_at || tv.node.updated_at || tv.node.created_at || "",
        });
      }
      for (const child of tv.children ?? []) {
        walk(child);
      }
    };
    for (const tree of allTrees) {
      walk(tree);
    }
    return out.sort((a, b) => {
      if (a.isProject !== b.isProject) return a.isProject ? -1 : 1;
      if (a.resolved.hasReadableTitle !== b.resolved.hasReadableTitle) {
        return a.resolved.hasReadableTitle ? -1 : 1;
      }
      const timeCmp = byTime(b.sortTime, a.sortTime);
      if (timeCmp !== 0) return timeCmp;
      return a.resolved.title.localeCompare(b.resolved.title);
    });
  }, [allTrees, node, lookupCtx]);

  const handleAttachParent = async () => {
    if (!reparentTarget) return;
    const [npm, nps] = reparentTarget.split("::");
    if (!npm || !nps) return;
    setReparentBusy(true);
    try {
      await onReparent({
        machine_id: node.machine_id,
        session_id: node.session_id,
        new_parent_machine_id: npm,
        new_parent_session_id: nps,
      });
      setReparentTarget("");
    } finally {
      setReparentBusy(false);
    }
  };

  const handleDetachToRoot = async () => {
    setReparentBusy(true);
    try {
      await onReparent({
        machine_id: node.machine_id,
        session_id: node.session_id,
      });
    } finally {
      setReparentBusy(false);
    }
  };

  return (
    <main className="min-h-0 flex-1 overflow-y-auto p-4 sm:p-6">
      <div className="mx-auto max-w-3xl space-y-6">
        {/* Top Save Bar */}
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line pb-3">
          <div>
            <div className="flex items-center gap-2">
              <h2 className="text-[15px] font-semibold text-ink">会话目录组与配置</h2>
              {directories.length > 0 && <Pill>项目形态 · {directories.length} 目录</Pill>}
              {dirty && (
                <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[11px] font-medium text-amber-600 dark:text-amber-400">
                  有未保存更改
                </span>
              )}
            </div>
            <p className="mt-0.5 text-xs text-ink-3">
              给任意会话配置主/副目录组即可作为项目使用；子会话派生时自动带出这里的目录快捷选项，但运行路径始终自由。
            </p>
          </div>
          <div className="flex items-center gap-2">
            <Button size="sm" tone="secondary" icon="play" busy={resolveBusy} onClick={() => void handleTestPlacement()}>
              测试调度
            </Button>
            <Button size="sm" tone="primary" busy={saving} onClick={() => void handleSave()}>
              保存配置
            </Button>
          </div>
        </div>

        {resolveRes && (
          <div className="rounded-card border border-line bg-surface p-3.5 text-xs">
            <div className="flex items-center justify-between">
              <span className="font-medium text-ink">
                调度命中：<span className="font-mono">{resolveRes.machine || "无在线机器"}</span> · 工作目录：
                <span className="font-mono">{resolveRes.resolved_cwd || "未映射主目录"}</span>
              </span>
              <button type="button" className="text-ink-3 hover:text-ink" onClick={() => setResolveRes(null)}>
                收起
              </button>
            </div>
            {resolveRes.reason && <p className="mt-1 text-ink-3">{resolveRes.reason}</p>}
          </div>
        )}

        {/* Basic Info */}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <label className="space-y-1">
            <span className="text-xs font-medium text-ink-2">会话名称</span>
            <input
              className={inputCls}
              value={title}
              onChange={(e) => {
                setTitle(e.target.value);
                setDirty(true);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="text-xs font-medium text-ink-2">语义标签（可选）</span>
            <select
              className={inputCls}
              value={kind}
              onChange={(e) => {
                setKind(e.target.value as SessionTreeNodeKind);
                setDirty(true);
              }}
            >
              <option value="session">普通会话</option>
              <option value="project">项目聚合 (Project)</option>
              <option value="issue">议题任务 (Issue)</option>
            </select>
          </label>
          <label className="space-y-1">
            <span className="text-xs font-medium text-ink-2">仓库标识（可选）</span>
            <input
              className={cx(inputCls, "font-mono")}
              placeholder="owner/repo"
              value={repo}
              onChange={(e) => {
                setRepo(e.target.value);
                setDirty(true);
              }}
              spellCheck={false}
            />
          </label>
          <label className="space-y-1">
            <span className="text-xs font-medium text-ink-2">一句话说明</span>
            <input
              className={inputCls}
              placeholder="说明这个会话/项目的范围与目标"
              value={description}
              onChange={(e) => {
                setDescription(e.target.value);
                setDirty(true);
              }}
            />
          </label>
          <label className="space-y-1">
            <span className="text-xs font-medium text-ink-2">默认能力池（可选）</span>
            <select
              className={inputCls}
              value={defaultPool}
              onChange={(e) => {
                setDefaultPool(e.target.value);
                setDirty(true);
              }}
            >
              <option value="">不限定（继承上级或全局默认）</option>
              {nodePools.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name ? `${p.name} (${p.id})` : p.id}
                </option>
              ))}
            </select>
          </label>
          <label className="space-y-1">
            <span className="text-xs font-medium text-ink-2">限定网络域（可选）</span>
            <select
              className={inputCls}
              value={zone}
              onChange={(e) => {
                setZone(e.target.value);
                setDirty(true);
              }}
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

        {/* Multi-Machine Primary + Secondary Directory Groups */}
        <section className="space-y-3 border-t border-line pt-5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 className="text-[13.5px] font-semibold text-ink">机器目录组（1 主目录 + 多个副目录）</h3>
              <p className="mt-0.5 text-xs text-ink-3">
                每台机器最多 1 个主目录 + 任意个副目录；多台机器可配置各自的检出目录组。
              </p>
            </div>
            <div className="flex items-center gap-1.5">
              <select
                className={cx(inputCls, "h-8 w-36 text-xs")}
                value={addMachineId || defaultMachineId}
                onChange={(e) => setAddMachineId(e.target.value)}
              >
                {machines.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.name || m.id}
                  </option>
                ))}
                {machines.length === 0 && <option value={node.machine_id}>{node.machine_id}</option>}
              </select>
              <Button size="sm" tone="secondary" icon="plus" onClick={() => addDirectoryRow(addMachineId || defaultMachineId)}>
                添加目录
              </Button>
            </div>
          </div>

          {dirsByMachine.length === 0 ? (
            <div className="rounded-card border border-dashed border-line bg-surface/40 px-4 py-6 text-center text-xs text-ink-3">
              当前为普通会话（未绑定目录组）；点击「添加目录」即可原地升级为项目工作区组。
            </div>
          ) : (
            <div className="space-y-3">
              {dirsByMachine.map(({ machineId, rows }) => {
                const machineWorkspaces = workspaces.filter(
                  (w) => w.machine_id === machineId && w.cwd && !rows.some((r) => r.dir.path.trim() === w.cwd.trim()),
                );
                return (
                  <div key={machineId} className="space-y-2.5 rounded-card border border-line bg-surface p-3.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex items-center gap-2">
                        <Icon name="machine" size={14} className="text-ink-2" />
                        <span className="text-xs font-semibold text-ink">{machineName(machineId)}</span>
                        <span className="font-mono text-[11px] text-ink-3">{machineId}</span>
                      </div>
                      <Button size="sm" tone="quiet" icon="plus" onClick={() => addDirectoryRow(machineId, "", "secondary")}>
                        加副目录
                      </Button>
                    </div>

                    <div className="space-y-2">
                      {rows.map(({ index, dir }) => (
                        <div key={index} className="flex flex-wrap items-center gap-2 rounded-control bg-field p-2">
                          <button
                            type="button"
                            title="点击切换主目录 / 副目录（每台机器最多 1 个主目录）"
                            onClick={() => updateDirRow(index, { role: dir.role === "primary" ? "secondary" : "primary" })}
                            className={cx(
                              "shrink-0 rounded-control px-2 py-1 text-[11px] font-medium transition-colors",
                              dir.role === "primary"
                                ? "bg-ink text-canvas"
                                : "bg-surface text-ink-2 ring-1 ring-inset ring-[var(--hairline)]",
                            )}
                          >
                            {dir.role === "primary" ? "主目录" : "副目录"}
                          </button>

                          <input
                            className={cx(inputCls, "h-8 min-w-[200px] flex-1 font-mono text-xs")}
                            placeholder="/path/to/repo"
                            value={dir.path}
                            onChange={(e) => updateDirRow(index, { path: e.target.value })}
                            spellCheck={false}
                          />

                          <input
                            className={cx(inputCls, "h-8 w-28 text-xs")}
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
                            className="px-1.5 text-[11.5px] text-red hover:underline"
                            onClick={() => removeDirRow(index)}
                          >
                            移除
                          </button>
                        </div>
                      ))}
                    </div>

                    {machineWorkspaces.length > 0 && (
                      <div className="flex flex-wrap items-center gap-1.5 pt-1">
                        <span className="text-[11px] text-ink-3">快速填入该机已有目录：</span>
                        {machineWorkspaces.slice(0, 6).map((w) => (
                          <button
                            key={`${w.machine_id}:${w.cwd}`}
                            type="button"
                            onClick={() => addDirectoryRow(machineId, w.cwd, undefined, w.title || "")}
                            className="rounded-control border border-dashed border-line px-2 py-0.5 font-mono text-[11px] text-ink-3 hover:border-accent hover:text-ink"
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
        </section>

        {/* Instructions */}
        <section className="space-y-1.5 border-t border-line pt-5">
          <span className="text-[13px] font-medium text-ink">上下文说明（Instructions，可选）</span>
          <p className="text-xs text-ink-3">记录本会话/项目的仓库约定、构建命令与协作约束，供子会话与后续智能体引用。</p>
          <textarea
            rows={4}
            className="w-full rounded-control bg-field p-3 text-xs text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
            placeholder="例如：主仓负责 Go 后端与 Web Core，副目录 docs 仅只读参考；禁止 auto_commit。"
            value={instructions}
            onChange={(e) => {
              setInstructions(e.target.value);
              setDirty(true);
            }}
          />
        </section>

        {/* Bidirectional Todo / Supervision Binding */}
        <section className="space-y-2.5 border-t border-line pt-5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 className="text-[13px] font-semibold text-ink">绑定待办（Todo / 督办）</h3>
              <p className="mt-0.5 text-xs text-ink-3">
                将当前会话/Issue 与待办双向绑定：待办承载督办验收、截止时间与决策队列，完成/重开状态两边自动同步。
              </p>
            </div>
          </div>
          {node.todo_id ? (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-line bg-surface px-3.5 py-2.5 text-xs">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2">
                  <Icon name="todo" size={14} className="shrink-0 text-accent" />
                  <span className="truncate font-semibold text-ink">{boundTodo?.title || node.todo_id}</span>
                  <Pill tone={boundTodo?.done_at ? "green" : "accent"}>{boundTodo?.done_at ? "已完成" : "督办进行中"}</Pill>
                </div>
                <div className="mt-0.5 font-mono text-[11px] text-ink-3">todo_id: {node.todo_id}</div>
              </div>
              <div className="flex shrink-0 items-center gap-2">
                <Button size="sm" tone="secondary" onClick={() => navigate({ name: "todos", id: node.todo_id })}>
                  打开待办详情
                </Button>
                <Button size="sm" tone="secondary" busy={todoBusy} onClick={() => void handleBindTodo("")}>
                  解除绑定
                </Button>
              </div>
            </div>
          ) : (
            <div className="flex flex-wrap items-center gap-2">
              {openTodos.length > 0 && (
                <>
                  <select
                    className={cx(inputCls, "h-8 max-w-md flex-1 text-xs")}
                    value={todoPick}
                    onChange={(e) => setTodoPick(e.target.value)}
                  >
                    <option value="">选择已有进行中待办…</option>
                    {openTodos.map((td) => (
                      <option key={td.id} value={td.id}>
                        {td.title}
                      </option>
                    ))}
                  </select>
                  <Button size="sm" tone="secondary" disabled={!todoPick} busy={todoBusy} onClick={() => void handleBindTodo(todoPick)}>
                    绑定选中待办
                  </Button>
                </>
              )}
              <Button size="sm" tone="primary" icon="todo" busy={todoBusy} onClick={() => void handleCreateAndBindTodo()}>
                新建并绑定待办
              </Button>
            </div>
          )}
        </section>

        {/* Reparent (Move under another Session / Detach to Root) */}
        <section className="space-y-2.5 border-t border-line pt-5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 className="text-[13px] font-semibold text-ink">层级归属（移入 / 拆出）</h3>
              <p className="mt-0.5 text-xs text-ink-3">
                随时把独立会话挂进某个项目会话底下，或把当前子会话拆出成为顶层会话（整棵子树自动跟随）。
              </p>
            </div>
            {node.depth > 0 && (
              <Button size="sm" tone="secondary" busy={reparentBusy} onClick={() => void handleDetachToRoot()}>
                拆出为顶层会话
              </Button>
            )}
          </div>
          {candidateParents.length > 0 && (
            <div className="flex flex-wrap items-center gap-2">
              <select
                className={cx(inputCls, "h-8 max-w-md flex-1 text-xs")}
                value={reparentTarget}
                onChange={(e) => setReparentTarget(e.target.value)}
              >
                <option value="">选择目标父会话…</option>
                {candidateParents.map(({ tv, resolved }) => (
                  <option key={nodeKey(tv.node)} value={`${tv.node.machine_id}::${tv.node.session_id}`}>
                    {resolved.optionLabel}
                  </option>
                ))}
              </select>
              <Button size="sm" tone="secondary" disabled={!reparentTarget} busy={reparentBusy} onClick={() => void handleAttachParent()}>
                移入该会话下
              </Button>
            </div>
          )}
        </section>

        {/* Runtime Workspace & Policy Gates */}
        <section className="grid gap-3 border-t border-line pt-5 text-xs md:grid-cols-2">
          <div className="rounded-card border border-line bg-surface p-3.5">
            <div className="font-semibold text-ink">本节点实际运行工作区（与目录组解耦）</div>
            <div className="mt-2 space-y-1 text-ink-2">
              <div>
                主机：<span className="font-mono text-ink">{node.machine_id}</span>
              </div>
              <div className="truncate" title={node.workspace.path}>
                运行路径：<span className="font-mono text-ink">{node.workspace.path || "无目录（纯规划/讨论）"}</span>
              </div>
              <div>
                模式：
                <span className="font-mono text-ink">
                  {node.workspace.mode === "isolated_worktree" ? `隔离工作树 (${node.workspace.branch || "worktree"})` : "只读共享 (shared_ro)"}
                </span>
              </div>
              <div>
                自动提交：<span className="text-green">已禁用（保留改动待审查）</span>
              </div>
            </div>
          </div>

          <div className="rounded-card border border-line bg-surface p-3.5">
            <div className="flex items-center justify-between">
              <div className="font-semibold text-ink">策略门禁（单调收紧）</div>
              {!isTerminalState(node.state) && (
                <Button size="sm" tone="danger" onClick={() => void onCancelSubtree()}>
                  取消子树
                </Button>
              )}
            </div>
            <div className="mt-2 space-y-1 text-ink-2">
              <div>
                层级：<span className="font-mono text-ink">{node.depth} / {node.policy.max_depth}</span>
              </div>
              <div>
                并发活跃：<span className="font-mono text-ink">直属 {directActive}/{node.policy.max_active_children} · 整树 {treeActive}/{node.policy.max_tree_active}</span>
              </div>
              <div>
                能力边界：<span className="text-ink">{node.policy.allow_write ? "可写" : "只读"} · {node.policy.allow_outbound ? "允许外发" : "禁止外发"}</span>
              </div>
            </div>
          </div>
        </section>
      </div>
    </main>
  );
}
