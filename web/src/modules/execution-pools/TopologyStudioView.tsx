import { useMemo, useState } from "react";
import { api, enc, errorText } from "../../lib/api";
import type { ExecutionCatalog } from "../../lib/execution";
import {
  resolveExecutionPool,
  saveExecutionTopology,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type ExecutionTopologyView,
  type TopologyZone,
} from "../../lib/execution-pools";
import { navigate } from "../../lib/router";
import { refresh } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { Button, cx, Dialog, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ProviderMark } from "../../ui/model-panel/ProviderMark";
import { CLI_TOOLS, isNativeChannel, nativeRuntimeOf, unusedSlug } from "./helpers";

const inputCls =
  "h-9 w-full rounded-control bg-field px-3 text-[13px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

interface MachineNodeInfo {
  id: string;
  name: string;
  online: boolean;
  os?: string;
  arch?: string;
  herdrVersion?: string;
  runtimes: string[];
  nativeLogins: string[];
  gateways: string[];
}

interface ZoneDraft {
  isNew: boolean;
  id: string;
  name: string;
  description: string;
  machines: string[];
}

interface Props {
  machines: readonly Machine[];
  execCatalog: ExecutionCatalog | null;
  pools: readonly ExecutionPoolView[];
  topology: ExecutionTopologyView | null;
  onReload: () => Promise<void>;
  onOpenPool: (poolId: string) => void;
  onCreatePoolForLocal: (cliTool: string, machineId: string) => void;
}

export function TopologyStudioView({
  machines,
  execCatalog,
  pools,
  topology,
  onReload,
  onOpenPool,
  onCreatePoolForLocal,
}: Props) {
  const zones = useMemo(() => topology?.zones ?? [], [topology]);
  const nodePools = useMemo(() => pools.filter((p) => (p.kind || "node") === "node"), [pools]);

  const [zoneDraft, setZoneDraft] = useState<ZoneDraft | null>(null);
  const [saving, setSaving] = useState(false);
  const [renamingId, setRenamingId] = useState<string | null>(null);
  const [renameValue, setRenameValue] = useState("");
  const [renameBusy, setRenameBusy] = useState(false);

  const handleRenameMachine = async (machineId: string) => {
    setRenameBusy(true);
    try {
      const r = await api<{ name: string }>(`/machines/${enc(machineId)}/name`, {
        method: "PUT",
        json: { name: renameValue.trim() },
      });
      toast(`已将机器重命名为「${r.name}」`, "ok");
      setRenamingId(null);
      await Promise.all([refresh().catch(() => {}), onReload()]);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setRenameBusy(false);
    }
  };

  // Simulator state
  const [simZoneId, setSimZoneId] = useState("");
  const [simPoolId, setSimPoolId] = useState("");
  const [simBusy, setSimBusy] = useState(false);
  const [simResult, setSimResult] = useState<ExecutionPoolResolveResult | null>(null);

  const machineMap = useMemo(() => {
    const readiness = new Map((execCatalog?.machines ?? []).map((m) => [m.machine, m]));
    const out = new Map<string, MachineNodeInfo>();

    for (const m of machines) {
      const r = readiness.get(m.id);
      const chans = r?.channels ?? [];
      out.set(m.id, {
        id: m.id,
        name: m.name || r?.name || m.id,
        online: Boolean(r ? r.online : m.online),
        os: m.os,
        arch: m.arch,
        herdrVersion: m.herdr_version,
        runtimes: r?.runtimes ?? [],
        nativeLogins: chans.filter(isNativeChannel).map(nativeRuntimeOf),
        gateways: chans.filter((c) => !isNativeChannel(c) && !c.startsWith("shell:")),
      });
    }
    for (const r of execCatalog?.machines ?? []) {
      if (!out.has(r.machine)) {
        const chans = r.channels ?? [];
        out.set(r.machine, {
          id: r.machine,
          name: r.name || r.machine,
          online: r.online,
          runtimes: r.runtimes ?? [],
          nativeLogins: chans.filter(isNativeChannel).map(nativeRuntimeOf),
          gateways: chans.filter((c) => !isNativeChannel(c) && !c.startsWith("shell:")),
        });
      }
    }
    return out;
  }, [machines, execCatalog]);

  const allMachines = useMemo(() => Array.from(machineMap.values()), [machineMap]);

  const assignedIds = useMemo(() => {
    const set = new Set<string>();
    for (const z of zones) {
      for (const id of z.machines ?? []) set.add(id);
    }
    return set;
  }, [zones]);

  const unassignedMachines = useMemo(
    () => allMachines.filter((m) => !assignedIds.has(m.id)),
    [allMachines, assignedIds],
  );

  const persistZones = async (nextZones: TopologyZone[], successMsg: string) => {
    setSaving(true);
    try {
      await saveExecutionTopology(
        { zones: nextZones, project_routes: topology?.project_routes ?? [] },
        topology?.revision,
      );
      toast(successMsg, "ok");
      await onReload();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setSaving(false);
    }
  };

  const handleSaveZone = async () => {
    if (!zoneDraft) return;
    if (!zoneDraft.name.trim() && !zoneDraft.id.trim()) {
      toast("请填写网络域名称", "error");
      return;
    }
    const existingIds = new Set(zones.map((z) => z.id));
    const id = zoneDraft.isNew
      ? unusedSlug(zoneDraft.id || zoneDraft.name, "zone", existingIds)
      : zoneDraft.id;
    const nextZone: TopologyZone = {
      id,
      name: zoneDraft.name.trim() || id,
      description: zoneDraft.description.trim() || undefined,
      machines: Array.from(new Set(zoneDraft.machines)),
    };
    const nextZones = zoneDraft.isNew
      ? [...zones, nextZone]
      : zones.map((z) => (z.id === id ? nextZone : z));
    setZoneDraft(null);
    await persistZones(nextZones, `已保存网络域「${nextZone.name}」`);
  };

  const handleDeleteZone = async (zone: TopologyZone) => {
    await persistZones(
      zones.filter((z) => z.id !== zone.id),
      `已删除网络域「${zone.name || zone.id}」`,
    );
  };

  const handleSimulate = async () => {
    const targetPool = simPoolId || nodePools[0]?.id;
    if (!targetPool) {
      toast("请先创建一个 Agent 执行池后再模拟路由", "error");
      return;
    }
    const zone = zones.find((z) => z.id === simZoneId);
    setSimBusy(true);
    try {
      const res = await resolveExecutionPool({
        pool: targetPool,
        allowed_machines: zone?.machines && zone.machines.length > 0 ? zone.machines : undefined,
      });
      setSimResult(res);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setSimBusy(false);
    }
  };

  const renderMachineRow = (m: MachineNodeInfo) => {
    const nativeList = Array.from(new Set([...m.nativeLogins, ...m.runtimes]));
    return (
      <div
        key={m.id}
        className="flex flex-col gap-2.5 rounded-control border border-hairline/80 bg-field/40 px-3.5 py-2.5"
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-1 items-center gap-2.5">
            <span className={cx("h-2 w-2 shrink-0 rounded-full", m.online ? "bg-emerald-500" : "bg-ink-3/40")} />
            {renamingId === m.id ? (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  void handleRenameMachine(m.id);
                }}
                className="flex flex-wrap items-center gap-1.5"
              >
                <input
                  autoFocus
                  maxLength={40}
                  value={renameValue}
                  onChange={(e) => setRenameValue(e.target.value)}
                  placeholder={m.id}
                  className="h-7 w-44 rounded-control bg-surface px-2 text-[12.5px] text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)]"
                />
                <Button size="sm" tone="primary" type="submit" busy={renameBusy}>
                  保存
                </Button>
                <Button size="sm" tone="quiet" onClick={() => setRenamingId(null)}>
                  取消
                </Button>
              </form>
            ) : (
              <div className="flex min-w-0 flex-wrap items-center gap-2">
                <span className="truncate text-[13px] font-medium text-ink">{m.name}</span>
                <span className="font-mono text-[11px] text-ink-3">{m.id}</span>
                {m.os && (
                  <span className="text-[11px] text-ink-3">
                    {m.os}
                    {m.arch ? `/${m.arch}` : ""}
                  </span>
                )}
                {m.herdrVersion && <Pill>herdr {m.herdrVersion}</Pill>}
              </div>
            )}
          </div>

          <div className="flex shrink-0 items-center gap-1">
            {renamingId !== m.id && (
              <Button
                size="sm"
                tone="quiet"
                icon="write"
                onClick={() => {
                  setRenamingId(m.id);
                  setRenameValue(m.name !== m.id ? m.name : "");
                }}
              >
                重命名
              </Button>
            )}
            <Button size="sm" tone="quiet" onClick={() => navigate({ name: "machine", mid: m.id })}>
              机器详情 →
            </Button>
          </div>
        </div>

        {/* Machine-owned native CLI logins */}
        <div className="flex flex-wrap items-center gap-1.5 pl-4">
          <span className="text-[11.5px] text-ink-3">本机登录态：</span>
          {nativeList.length > 0 ? (
            nativeList.map((rt) => {
              const label = CLI_TOOLS.find((t) => t.id === rt)?.label || rt;
              const isNativeLoggedIn = m.nativeLogins.includes(rt);
              return (
                <button
                  key={rt}
                  type="button"
                  title={`基于 ${m.name} 的 ${label} 本机登录态新建能力池`}
                  onClick={() => onCreatePoolForLocal(rt, m.id)}
                  className="inline-flex items-center gap-1.5 rounded-control border border-hairline bg-surface px-2 py-0.5 text-[11.5px] text-ink transition-colors hover:border-ink"
                >
                  <ProviderMark engine={rt} size={11} />
                  <span>{label}</span>
                  {isNativeLoggedIn && <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />}
                  <span className="text-[10.5px] text-ink-3">+ 建池</span>
                </button>
              );
            })
          ) : (
            <span className="text-[11.5px] text-ink-3">
              {m.online ? "暂未检测到本机 CLI 登录态" : "机器离线"}
            </span>
          )}
        </div>

        {/* Reachable gateways on this machine */}
        {m.gateways.length > 0 && (
          <div className="flex flex-wrap items-center gap-1.5 pl-4">
            <span className="text-[11.5px] text-ink-3">可用网关：</span>
            {m.gateways.map((gw) => (
              <span key={gw} className="rounded bg-surface/80 px-1.5 py-0.5 font-mono text-[10.5px] text-ink-2 ring-1 ring-inset ring-[var(--hairline)]">
                {gw}
              </span>
            ))}
          </div>
        )}
      </div>
    );
  };

  return (
    <div className="min-h-0 flex-1 overflow-y-auto px-5 py-5 lg:px-8">
      <div className="mx-auto max-w-4xl space-y-6">
        {/* Top Action Banner */}
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-card border border-hairline bg-surface/65 p-4">
          <div>
            <h2 className="text-[14px] font-semibold text-ink">
              设备拓扑与机器管理（{allMachines.filter((m) => m.online).length}/{allMachines.length} 台在线）
            </h2>
            <p className="mt-0.5 text-[12px] text-ink-3">
              按网络域 / 环境对机器分组，查看每台机器已就绪的 CLI 运行时与 API 网关；新增或配对机器请点击右侧进入机器管理。
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button size="sm" tone="secondary" icon="machine" onClick={() => navigate({ name: "machines" })}>
              添加 / 管理机器 →
            </Button>
            <Button
              size="sm"
              tone="primary"
              icon="plus"
              onClick={() =>
                setZoneDraft({ isNew: true, id: "", name: "", description: "", machines: [] })
              }
            >
              新建网络域
            </Button>
          </div>
        </div>

        {/* Network Zones */}
        <section className="space-y-3">
          <h3 className="text-[13px] font-semibold text-ink">网络域分组（{zones.length}）</h3>
          {zones.length === 0 ? (
            <div className="rounded-card border border-dashed border-hairline bg-surface/35 px-5 py-7 text-center text-[12.5px] text-ink-3">
              暂未划分网络域（如「本机研发域」「办公内网域」「云端构建域」），能力池默认跨全部在线机器自动调度。
            </div>
          ) : (
            <div className="space-y-3">
              {zones.map((z) => {
                const members = (z.machines ?? []).map(
                  (id) =>
                    machineMap.get(id) ?? {
                      id,
                      name: id,
                      online: false,
                      runtimes: [],
                      nativeLogins: [],
                      gateways: [],
                    },
                );
                return (
                  <div key={z.id} className="rounded-card border border-hairline bg-surface/65 p-4">
                    <div className="flex flex-wrap items-start justify-between gap-2">
                      <div>
                        <div className="flex items-center gap-2">
                          <Icon name="hub" size={14} className="text-ink-2" />
                          <span className="text-[14px] font-semibold text-ink">{z.name || z.id}</span>
                          <span className="font-mono text-[11.5px] text-ink-3">{z.id}</span>
                          <Pill>{members.length} 台机器</Pill>
                        </div>
                        {z.description && <p className="mt-1 text-[12px] text-ink-3">{z.description}</p>}
                      </div>
                      <div className="flex items-center gap-1.5">
                        <Button
                          size="sm"
                          tone="secondary"
                          onClick={() =>
                            setZoneDraft({
                              isNew: false,
                              id: z.id,
                              name: z.name || z.id,
                              description: z.description || "",
                              machines: [...(z.machines ?? [])],
                            })
                          }
                        >
                          编辑
                        </Button>
                        <Button size="sm" tone="quiet" disabled={saving} onClick={() => void handleDeleteZone(z)}>
                          <span className="text-red-500">删除</span>
                        </Button>
                      </div>
                    </div>
                    <div className="mt-3 space-y-2">
                      {members.length > 0 ? (
                        members.map(renderMachineRow)
                      ) : (
                        <div className="text-[12px] text-ink-3">该网络域暂未分配机器</div>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </section>

        {/* Unassigned Machines */}
        <section className="space-y-3">
          <div className="flex items-center justify-between">
            <h3 className="text-[13px] font-semibold text-ink">未分组机器（{unassignedMachines.length}）</h3>
          </div>
          {unassignedMachines.length === 0 ? (
            <div className="rounded-card border border-hairline bg-surface/35 px-4 py-5 text-center text-[12.5px] text-ink-3">
              {allMachines.length === 0
                ? "当前还没有在线机器，点击上方「添加 / 管理机器」接入本机或远端节点。"
                : "所有机器均已分配到网络域中。"}
            </div>
          ) : (
            <div className="space-y-2">{unassignedMachines.map(renderMachineRow)}</div>
          )}
        </section>

        {/* Zone x Pool Routing Simulator */}
        <section className="rounded-card border border-hairline bg-surface/60 p-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h3 className="text-[13px] font-semibold text-ink">域 × 能力池 调度模拟</h3>
              <p className="mt-0.5 text-[11.5px] text-ink-3">
                实时调用后端 `/api/v1/execution/pools/resolve` 验证指定网络域与能力池会落到哪台机器和模型。
              </p>
            </div>
          </div>

          <div className="mt-3 flex flex-wrap items-center gap-2">
            <select
              className={cx(inputCls, "w-48")}
              value={simZoneId}
              onChange={(e) => setSimZoneId(e.target.value)}
            >
              <option value="">全部机器（不限网络域）</option>
              {zones.map((z) => (
                <option key={z.id} value={z.id}>
                  {z.name || z.id}
                </option>
              ))}
            </select>

            <select
              className={cx(inputCls, "w-56")}
              value={simPoolId || nodePools[0]?.id || ""}
              onChange={(e) => setSimPoolId(e.target.value)}
            >
              {nodePools.length === 0 ? (
                <option value="">暂无 Agent 执行池</option>
              ) : (
                nodePools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name || p.id}
                  </option>
                ))
              )}
            </select>

            <Button size="sm" tone="primary" icon="play" busy={simBusy} disabled={nodePools.length === 0} onClick={() => void handleSimulate()}>
              模拟分配
            </Button>
          </div>

          {simResult && (
            <div className="mt-3 rounded-control border border-hairline bg-field/50 p-3 text-[12px]">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-medium text-ink">
                  命中机器：<span className="font-mono">{simResult.machine || "无可用机器"}</span> · 通道/模型：
                  <span className="font-mono">
                    {simResult.spec?.channel || "自动"} / {simResult.spec?.model || "默认"}
                  </span>
                </span>
                <button
                  type="button"
                  className="text-[11.5px] text-ink-2 underline hover:text-ink"
                  onClick={() => onOpenPool(simResult.pool_id)}
                >
                  打开能力池 →
                </button>
              </div>
              {simResult.reason && <p className="mt-1 text-ink-3">{simResult.reason}</p>}
            </div>
          )}
        </section>
      </div>

      {/* Add / Edit Zone Dialog */}
      {zoneDraft && (
        <Dialog
          open
          onClose={() => setZoneDraft(null)}
          width={520}
          title={zoneDraft.isNew ? "新建网络域" : `编辑网络域：${zoneDraft.name || zoneDraft.id}`}
          footer={
            <>
              <Button tone="quiet" onClick={() => setZoneDraft(null)}>
                取消
              </Button>
              <Button tone="primary" busy={saving} onClick={() => void handleSaveZone()}>
                保存网络域
              </Button>
            </>
          }
        >
          <div className="space-y-3 text-[13px]">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="space-y-1">
                <span className="text-[12px] font-medium text-ink-2">名称 *</span>
                <input
                  className={inputCls}
                  placeholder="例如：本机开发域"
                  value={zoneDraft.name}
                  onChange={(e) => setZoneDraft({ ...zoneDraft, name: e.target.value })}
                />
              </label>
              <label className="space-y-1">
                <span className="text-[12px] font-medium text-ink-2">标识 (slug)</span>
                <input
                  className={cx(inputCls, "font-mono")}
                  placeholder="自动生成"
                  value={zoneDraft.id}
                  disabled={!zoneDraft.isNew}
                  onChange={(e) => setZoneDraft({ ...zoneDraft, id: e.target.value })}
                  spellCheck={false}
                />
              </label>
            </div>
            <label className="block space-y-1">
              <span className="text-[12px] font-medium text-ink-2">说明</span>
              <input
                className={inputCls}
                placeholder="例如：可访问公司内网仓库与代理的机器"
                value={zoneDraft.description}
                onChange={(e) => setZoneDraft({ ...zoneDraft, description: e.target.value })}
              />
            </label>
            <div className="space-y-1.5">
              <span className="text-[12px] font-medium text-ink-2">包含的机器</span>
              <div className="flex flex-wrap gap-1.5">
                {allMachines.map((m) => {
                  const picked = zoneDraft.machines.includes(m.id);
                  return (
                    <button
                      key={m.id}
                      type="button"
                      onClick={() =>
                        setZoneDraft({
                          ...zoneDraft,
                          machines: picked
                            ? zoneDraft.machines.filter((x) => x !== m.id)
                            : [...zoneDraft.machines, m.id],
                        })
                      }
                      className={cx(
                        "inline-flex items-center gap-1.5 rounded-control border px-2.5 py-1 text-[12px]",
                        picked ? "border-ink bg-surface text-ink" : "border-hairline bg-field/50 text-ink-3",
                      )}
                    >
                      <span className={cx("h-1.5 w-1.5 rounded-full", m.online ? "bg-emerald-500" : "bg-ink-3/50")} />
                      {m.name}
                    </button>
                  );
                })}
                {allMachines.length === 0 && <span className="text-[12px] text-ink-3">暂无可选机器</span>}
              </div>
            </div>
          </div>
        </Dialog>
      )}
    </div>
  );
}
