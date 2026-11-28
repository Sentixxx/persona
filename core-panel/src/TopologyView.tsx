import React, { useMemo, useState } from "react";
import {
  isNativeChannel,
  nativeRuntimeOf,
  resolvePool,
  saveTopology,
  type ExecutionCatalog,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type ExecutionTopologyView,
  type MachineSummary,
  type ProjectRoute,
  type TopologyZone,
} from "./api";
import { BrandMark, inferBrand } from "./BrandMark";
import type { Dict } from "./i18n";
import { IconLayers, IconPlay, IconPlus, IconServer } from "./Icons";

interface Props {
  d: Dict;
  machines: MachineSummary[];
  execCatalog: ExecutionCatalog | null;
  pools: ExecutionPoolView[];
  topology: ExecutionTopologyView | null;
  onReload: () => Promise<void>;
  onOpenPool: (poolId: string) => void;
  onToast: (msg: string, isError?: boolean) => void;
}

interface MachineNodeInfo {
  id: string;
  name: string;
  online: boolean;
  os?: string;
  arch?: string;
  runtimes: string[];
  nativeLogins: string[];
  gateways: string[];
}

export function TopologyView({
  d,
  machines,
  execCatalog,
  pools,
  topology,
  onReload,
  onOpenPool,
  onToast,
}: Props) {
  const zones = topology?.zones ?? [];
  const projectRoutes = topology?.project_routes ?? [];
  const nodePools = pools.filter((p) => (p.kind || "node") === "node");

  const [saving, setSaving] = useState(false);
  const [zoneModal, setZoneModal] = useState<(TopologyZone & { isNew?: boolean; machinesText?: string }) | null>(null);
  const [projModal, setProjModal] = useState<(ProjectRoute & { isNew?: boolean; machinesText?: string }) | null>(null);

  // Project x Pool Joint Simulator
  const [simProject, setSimProject] = useState(projectRoutes[0]?.id || "");
  const [simPool, setSimPool] = useState(nodePools[0]?.id || "");
  const [simBusy, setSimBusy] = useState(false);
  const [simRes, setSimRes] = useState<ExecutionPoolResolveResult | null>(null);

  const allMachines = useMemo(() => {
    const readinessById = new Map((execCatalog?.machines ?? []).map((m) => [m.machine, m]));
    const map = new Map<string, MachineNodeInfo>();

    for (const m of machines) {
      const r = readinessById.get(m.id);
      const chans = r?.channels ?? [];
      map.set(m.id, {
        id: m.id,
        name: m.name || r?.name || m.id,
        online: Boolean(r ? r.online : m.online ?? m.reachable),
        os: m.os,
        arch: m.arch,
        runtimes: r?.runtimes ?? [],
        nativeLogins: chans.filter(isNativeChannel).map(nativeRuntimeOf),
        gateways: chans.filter((c) => !isNativeChannel(c) && !c.startsWith("shell:")),
      });
    }
    for (const r of execCatalog?.machines ?? []) {
      if (!map.has(r.machine)) {
        const chans = r.channels ?? [];
        map.set(r.machine, {
          id: r.machine,
          name: r.name || r.machine,
          online: r.online,
          runtimes: r.runtimes ?? [],
          nativeLogins: chans.filter(isNativeChannel).map(nativeRuntimeOf),
          gateways: chans.filter((c) => !isNativeChannel(c) && !c.startsWith("shell:")),
        });
      }
    }
    return map;
  }, [machines, execCatalog]);

  const assignedMachineIds = useMemo(() => {
    const set = new Set<string>();
    for (const z of zones) {
      for (const m of z.machines ?? []) set.add(m);
    }
    return set;
  }, [zones]);

  const unassignedMachines = useMemo(
    () => Array.from(allMachines.values()).filter((m) => !assignedMachineIds.has(m.id)),
    [allMachines, assignedMachineIds],
  );

  const persist = async (nextZones: TopologyZone[], nextRoutes: ProjectRoute[], msg = "拓扑已保存") => {
    setSaving(true);
    try {
      await saveTopology({ zones: nextZones, project_routes: nextRoutes }, topology?.revision);
      await onReload();
      onToast(msg);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e), true);
    } finally {
      setSaving(false);
    }
  };

  const handleSaveZone = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!zoneModal) return;
    const id = zoneModal.id.trim().toLowerCase().replace(/[^a-z0-9_-]/g, "");
    if (!id) {
      onToast("请填写网络域 ID（小写字母/数字/-/_）", true);
      return;
    }
    const extraMachines = (zoneModal.machinesText || "")
      .split(/[,\n]/)
      .map((s) => s.trim())
      .filter(Boolean);
    const mergedMachines = Array.from(new Set([...(zoneModal.machines ?? []), ...extraMachines]));
    const nextZone: TopologyZone = {
      id,
      name: zoneModal.name?.trim() || id,
      description: zoneModal.description?.trim() || undefined,
      machines: mergedMachines,
    };
    const nextZones = zoneModal.isNew
      ? [...zones.filter((z) => z.id !== id), nextZone]
      : zones.map((z) => (z.id === id ? nextZone : z));
    setZoneModal(null);
    await persist(nextZones, projectRoutes);
  };

  const handleDeleteZone = async (id: string) => {
    const nextZones = zones.filter((z) => z.id !== id);
    const nextRoutes = projectRoutes.map((r) => (r.zone === id ? { ...r, zone: "" } : r));
    await persist(nextZones, nextRoutes, "已删除网络域");
  };

  const handleSaveProject = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!projModal) return;
    const id = projModal.id.trim().toLowerCase().replace(/[^a-z0-9_-]/g, "");
    if (!id) {
      onToast("请填写项目规则 ID（小写字母/数字/-/_）", true);
      return;
    }
    const extraMachines = (projModal.machinesText || "")
      .split(/[,\n]/)
      .map((s) => s.trim())
      .filter(Boolean);
    const mergedMachines = Array.from(new Set([...(projModal.machines ?? []), ...extraMachines]));
    const nextRoute: ProjectRoute = {
      id,
      name: projModal.name?.trim() || id,
      match: projModal.match?.trim() || id,
      zone: projModal.zone || undefined,
      machines: mergedMachines.length > 0 ? mergedMachines : undefined,
      default_pool: projModal.default_pool || undefined,
    };
    const nextRoutes = projModal.isNew
      ? [...projectRoutes.filter((r) => r.id !== id), nextRoute]
      : projectRoutes.map((r) => (r.id === id ? nextRoute : r));
    setProjModal(null);
    await persist(zones, nextRoutes, "项目落点规则已保存");
  };

  const handleDeleteProject = async (id: string) => {
    await persist(
      zones,
      projectRoutes.filter((r) => r.id !== id),
      "已删除项目规则",
    );
  };

  const runSimulation = async () => {
    const pool = simPool || nodePools[0]?.id;
    if (!pool) return;
    setSimBusy(true);
    try {
      const res = await resolvePool({ pool, project: simProject || undefined });
      setSimRes(res);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e), true);
    } finally {
      setSimBusy(false);
    }
  };

  const renderMachineCard = (machineId: string) => {
    const info = allMachines.get(machineId);
    const online = info?.online ?? false;
    const rts = info?.runtimes ?? [];
    const nativeSet = new Set(info?.nativeLogins ?? []);
    const gateways = info?.gateways ?? [];

    return (
      <div key={machineId} className="topo-machine">
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 6 }}>
          <div style={{ display: "flex", alignItems: "center", gap: 7, minWidth: 0 }}>
            <span className={`status-dot ${online ? "green" : "ring"}`} />
            <strong style={{ fontSize: 13, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
              {info?.name || machineId}
            </strong>
          </div>
          <span className="pill mono">{machineId}</span>
        </div>

        {/* L1: Runtimes inside this machine */}
        {rts.length > 0 ? (
          <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
            {rts.map((rt) => (
              <div key={rt} className="topo-rt-row">
                <span style={{ display: "inline-flex", alignItems: "center", gap: 6, fontWeight: 540 }}>
                  <BrandMark brand={inferBrand([rt])} size={13} />
                  <span>{rt}</span>
                </span>
                <span className={`pill ${nativeSet.has(rt) ? "green" : ""}`} style={{ height: 18, fontSize: 10.5 }}>
                  {nativeSet.has(rt) ? "本机已登录" : gateways.length > 0 ? "网关可用" : "已安装"}
                </span>
              </div>
            ))}
          </div>
        ) : (
          <div style={{ fontSize: 11.5, color: "var(--ink-3)" }}>
            {info ? "暂未检测到机内 CLI Runtime" : "规划中的节点（待配对上线）"}
          </div>
        )}
      </div>
    );
  };

  return (
    <div className="page-scroll">
      <div className="content-wrap">
        {/* 1. Visual Device Topology Tree: Hub -> Zones -> Machines -> L1 Runtimes */}
        <section>
          <div className="section-header">
            <div>
              <div className="section-heading">网络设备拓扑（Hub → 网络域 → 机器 → 机内 Runtime）</div>
              <div className="section-desc">
                机器按网络域 / 信任边界分组；每台机器下层直接呈现已安装的 CLI Runtime 与本机登录态
              </div>
            </div>
            <button
              className="btn primary sm"
              onClick={() => setZoneModal({ isNew: true, id: "", name: "", description: "", machines: [], machinesText: "" })}
            >
              <IconPlus size={12} />
              新建网络域
            </button>
          </div>

          <div className="topo-root" style={{ marginTop: 14 }}>
            <div className="topo-hub-node">
              <IconLayers size={14} />
              <span>Persona Core Hub</span>
              <span className="pill green">{zones.length} 个网络域</span>
              <span className="pill">{allMachines.size} 台在线/已知机器</span>
            </div>

            <div className="topo-zones">
              {zones.map((z) => {
                const members = z.machines ?? [];
                return (
                  <div key={z.id} className="topo-zone-card">
                    <div className="topo-zone-head">
                      <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                        <IconServer size={14} />
                        <strong style={{ fontSize: 13.5 }}>{z.name || z.id}</strong>
                        <span className="pill mono">{z.id}</span>
                        {z.description && (
                          <span style={{ fontSize: 12, color: "var(--ink-3)" }}>{z.description}</span>
                        )}
                      </div>
                      <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                        <button
                          className="btn sm"
                          disabled={saving}
                          onClick={() => setZoneModal({ ...z, isNew: false, machinesText: "" })}
                        >
                          编辑
                        </button>
                        <button
                          className="btn danger sm"
                          disabled={saving}
                          onClick={() => handleDeleteZone(z.id)}
                        >
                          删除
                        </button>
                      </div>
                    </div>

                    {members.length === 0 ? (
                      <div style={{ fontSize: 12, color: "var(--ink-3)" }}>暂无分配机器，点击「编辑」添加机器节点。</div>
                    ) : (
                      <div className="topo-machines">{members.map(renderMachineCard)}</div>
                    )}
                  </div>
                );
              })}

              {unassignedMachines.length > 0 && (
                <div className="topo-zone-card" style={{ borderStyle: "dashed" }}>
                  <div className="topo-zone-head">
                    <span style={{ fontSize: 12.5, fontWeight: 560, color: "var(--ink-2)" }}>
                      未分组机器（{unassignedMachines.length}）
                    </span>
                  </div>
                  <div className="topo-machines">{unassignedMachines.map((m) => renderMachineCard(m.id))}</div>
                </div>
              )}

              {zones.length === 0 && unassignedMachines.length === 0 && (
                <div className="empty-box">
                  <strong style={{ fontSize: 14, color: "var(--ink)" }}>{d.noMachinesTitle}</strong>
                  <p style={{ margin: 0, maxWidth: 440, fontSize: 12.5 }}>
                    可以先点击上方「新建网络域」规划好公司内网 / 个人 Mac 等分组，再把机器配对接入。
                  </p>
                  <code>personad hub pair --machine &lt;id&gt; --add</code>
                </div>
              )}
            </div>
          </div>
        </section>

        {/* 2. Project Placement Rules (Project -> Fixed Zone/Machines) */}
        <section>
          <div className="section-header">
            <div>
              <div className="section-heading">项目固定落点规则（Project Placement）</div>
              <div className="section-desc">
                指定某个项目只允许落在某网络域或某几台机器上；调度时与能力池自动取交集，无需为多项目复制能力池
              </div>
            </div>
            <button
              className="btn primary sm"
              onClick={() =>
                setProjModal({
                  isNew: true,
                  id: "",
                  name: "",
                  match: "",
                  zone: zones[0]?.id || "",
                  machines: [],
                  default_pool: nodePools[0]?.id || "",
                  machinesText: "",
                })
              }
            >
              <IconPlus size={12} />
              添加项目规则
            </button>
          </div>

          {projectRoutes.length === 0 ? (
            <div className="empty-box" style={{ marginTop: 12 }}>
              <span style={{ fontSize: 12.5 }}>暂无项目固定落点规则；所有项目默认可在全部在线机器上调度。</span>
            </div>
          ) : (
            <div className="flat-list">
              {projectRoutes.map((r) => {
                const zObj = zones.find((z) => z.id === r.zone);
                const pObj = pools.find((p) => p.id === r.default_pool);
                return (
                  <div key={r.id} className="flat-row">
                    <div className="flat-row-left" style={{ flex: 1 }}>
                      <div style={{ display: "flex", flexDirection: "column", gap: 4, minWidth: 0 }}>
                        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                          <span className="flat-row-title">{r.name || r.id}</span>
                          <span className="pill mono">{r.match || r.id}</span>
                          {r.zone && <span className="pill blue">网络域：{zObj?.name || r.zone}</span>}
                          {(r.machines ?? []).map((m) => (
                            <span key={m} className="pill mono">
                              {m}
                            </span>
                          ))}
                          {pObj && (
                            <button
                              type="button"
                              className="quick-pick"
                              onClick={() => onOpenPool(pObj.id)}
                            >
                              <BrandMark brand={inferBrand([pObj.spec?.model, pObj.spec?.runtime, pObj.name])} size={11} />
                              <span>默认池：{pObj.name || pObj.id}</span>
                            </button>
                          )}
                        </div>
                      </div>
                    </div>
                    <div style={{ display: "flex", gap: 6, flexShrink: 0 }}>
                      <button
                        className="btn sm"
                        disabled={saving}
                        onClick={() => setProjModal({ ...r, isNew: false, machinesText: "" })}
                      >
                        编辑
                      </button>
                      <button
                        className="btn danger sm"
                        disabled={saving}
                        onClick={() => handleDeleteProject(r.id)}
                      >
                        删除
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </section>

        {/* 3. Joint Simulator: Project x Pool */}
        <section>
          <div className="section-header">
            <div>
              <div className="section-heading">联合调度模拟（项目落点 ∩ 能力池）</div>
              <div className="section-desc">验证某个项目使用某个能力池时，最终会落到哪台机器、机内哪个 Runtime</div>
            </div>
          </div>

          <div className="sim-bar" style={{ marginTop: 12 }}>
            <select
              className="field-select"
              style={{ width: 200 }}
              value={simProject}
              onChange={(e) => setSimProject(e.target.value)}
            >
              <option value="">不限项目（全部拓扑）</option>
              {projectRoutes.map((r) => (
                <option key={r.id} value={r.id}>
                  项目：{r.name || r.id}
                </option>
              ))}
            </select>
            <span style={{ color: "var(--ink-3)" }}>×</span>
            <select
              className="field-select"
              style={{ width: 220 }}
              value={simPool}
              onChange={(e) => setSimPool(e.target.value)}
            >
              {nodePools.map((p) => (
                <option key={p.id} value={p.id}>
                  能力池：{p.name || p.id}
                </option>
              ))}
            </select>
            <button className="btn primary" onClick={runSimulation} disabled={simBusy || !simPool}>
              <IconPlay size={12} />
              {simBusy ? "模拟中…" : "模拟调度"}
            </button>
          </div>

          {simRes && (
            <div className={`resolve-strip${simRes.verdict.level === "blocked" ? " blocked" : ""}`}>
              <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                <span className={`pill ${simRes.verdict.level === "blocked" ? "red" : "green"}`}>
                  {simRes.verdict.level === "blocked" ? "无可用落点" : "命中落点"}
                </span>
                {simRes.matched_project && <span className="pill blue">匹配规则：{simRes.matched_project}</span>}
                {simRes.allowed_machines && simRes.allowed_machines.length > 0 && (
                  <span className="pill mono">限定机器：{simRes.allowed_machines.join(", ")}</span>
                )}
              </div>
              <div style={{ display: "flex", gap: 16, flexWrap: "wrap", fontSize: 12.5, color: "var(--ink-2)" }}>
                {simRes.machine && (
                  <span>
                    最终机器：<strong style={{ color: "var(--ink)" }}>{simRes.machine}</strong>
                  </span>
                )}
                {simRes.spec.runtime && (
                  <span>
                    机内 Runtime：<strong style={{ color: "var(--ink)" }}>{simRes.spec.runtime}</strong>
                  </span>
                )}
                {simRes.spec.channel && (
                  <span>
                    凭据来源：
                    <strong style={{ color: "var(--ink)" }}>
                      {isNativeChannel(simRes.spec.channel)
                        ? `本机登录态 (${nativeRuntimeOf(simRes.spec.channel)})`
                        : simRes.spec.channel}
                    </strong>
                  </span>
                )}
                {simRes.spec.model && (
                  <span>
                    模型：<code style={{ fontFamily: "var(--font-mono)" }}>{simRes.spec.model}</code>
                  </span>
                )}
              </div>
              {simRes.verdict.reasons && simRes.verdict.reasons.length > 0 && (
                <div style={{ fontSize: 12, color: "var(--red)" }}>
                  {simRes.verdict.reasons.map((r, i) => (
                    <div key={i}>{r.text}</div>
                  ))}
                </div>
              )}
            </div>
          )}
        </section>
      </div>

      {/* Zone Modal */}
      {zoneModal && (
        <div className="modal-backdrop" onClick={() => setZoneModal(null)}>
          <form className="modal-card" onSubmit={handleSaveZone} onClick={(e) => e.stopPropagation()}>
            <div style={{ fontSize: 15.5, fontWeight: 640 }}>
              {zoneModal.isNew ? "新建网络域 / 机器分组" : `编辑网络域 · ${zoneModal.id}`}
            </div>
            <div className="form-grid-2">
              <label className="field">
                <span className="field-label">分组 ID</span>
                <input
                  className="field-input mono"
                  disabled={!zoneModal.isNew}
                  placeholder="corp-lan"
                  value={zoneModal.id}
                  onChange={(e) =>
                    setZoneModal({ ...zoneModal, id: e.target.value.toLowerCase().replace(/[^a-z0-9_-]/g, "") })
                  }
                />
              </label>
              <label className="field">
                <span className="field-label">显示名称</span>
                <input
                  className="field-input"
                  placeholder="公司内网开发机"
                  value={zoneModal.name || ""}
                  onChange={(e) => setZoneModal({ ...zoneModal, name: e.target.value })}
                />
              </label>
            </div>
            <label className="field">
              <span className="field-label">说明（可选）</span>
              <input
                className="field-input"
                placeholder="例如：仅限访问内网代码库与内网反代"
                value={zoneModal.description || ""}
                onChange={(e) => setZoneModal({ ...zoneModal, description: e.target.value })}
              />
            </label>
            {allMachines.size > 0 && (
              <div className="field">
                <span className="field-label">选择已连接机器</span>
                <div className="quick-picks">
                  {Array.from(allMachines.values()).map((m) => {
                    const selected = (zoneModal.machines ?? []).includes(m.id);
                    return (
                      <button
                        key={m.id}
                        type="button"
                        className={`quick-pick${selected ? " active" : ""}`}
                        onClick={() => {
                          const cur = zoneModal.machines ?? [];
                          setZoneModal({
                            ...zoneModal,
                            machines: selected ? cur.filter((x) => x !== m.id) : [...cur, m.id],
                          });
                        }}
                      >
                        <span className={`status-dot ${m.online ? "green" : "ring"}`} />
                        <span>{m.name}</span>
                      </button>
                    );
                  })}
                </div>
              </div>
            )}
            <label className="field">
              <span className="field-label">成员机器 ID（逗号分隔，可预填待上线机器）</span>
              <input
                className="field-input mono"
                placeholder="devbox-1, devbox-2"
                value={(zoneModal.machines ?? []).join(", ")}
                onChange={(e) =>
                  setZoneModal({
                    ...zoneModal,
                    machines: e.target.value
                      .split(",")
                      .map((s) => s.trim())
                      .filter(Boolean),
                  })
                }
              />
            </label>
            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn quiet" onClick={() => setZoneModal(null)}>
                取消
              </button>
              <button type="submit" className="btn primary" disabled={saving}>
                保存
              </button>
            </div>
          </form>
        </div>
      )}

      {/* Project Placement Modal */}
      {projModal && (
        <div className="modal-backdrop" onClick={() => setProjModal(null)}>
          <form className="modal-card" onSubmit={handleSaveProject} onClick={(e) => e.stopPropagation()}>
            <div style={{ fontSize: 15.5, fontWeight: 640 }}>
              {projModal.isNew ? "添加项目固定落点规则" : `编辑项目规则 · ${projModal.id}`}
            </div>
            <div className="form-grid-2">
              <label className="field">
                <span className="field-label">规则 ID</span>
                <input
                  className="field-input mono"
                  disabled={!projModal.isNew}
                  placeholder="persona"
                  value={projModal.id}
                  onChange={(e) =>
                    setProjModal({ ...projModal, id: e.target.value.toLowerCase().replace(/[^a-z0-9_-]/g, "") })
                  }
                />
              </label>
              <label className="field">
                <span className="field-label">项目名称</span>
                <input
                  className="field-input"
                  placeholder="Persona Core"
                  value={projModal.name || ""}
                  onChange={(e) => setProjModal({ ...projModal, name: e.target.value })}
                />
              </label>
            </div>
            <label className="field">
              <span className="field-label">路径 / 仓库匹配关键词</span>
              <input
                className="field-input mono"
                placeholder="persona（自动匹配包含该关键词的工作目录或项目名）"
                value={projModal.match || ""}
                onChange={(e) => setProjModal({ ...projModal, match: e.target.value })}
              />
            </label>
            <div className="form-grid-2">
              <label className="field">
                <span className="field-label">固定网络域</span>
                <select
                  className="field-select"
                  value={projModal.zone || ""}
                  onChange={(e) => setProjModal({ ...projModal, zone: e.target.value })}
                >
                  <option value="">不限网络域</option>
                  {zones.map((z) => (
                    <option key={z.id} value={z.id}>
                      {z.name || z.id}
                    </option>
                  ))}
                </select>
              </label>
              <label className="field">
                <span className="field-label">默认能力池（可选）</span>
                <select
                  className="field-select"
                  value={projModal.default_pool || ""}
                  onChange={(e) => setProjModal({ ...projModal, default_pool: e.target.value })}
                >
                  <option value="">跟随全局默认</option>
                  {nodePools.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name || p.id}
                    </option>
                  ))}
                </select>
              </label>
            </div>
            <label className="field">
              <span className="field-label">额外固定机器 ID（逗号分隔，可选）</span>
              <input
                className="field-input mono"
                placeholder="devbox-1, devbox-2"
                value={(projModal.machines ?? []).join(", ")}
                onChange={(e) =>
                  setProjModal({
                    ...projModal,
                    machines: e.target.value
                      .split(",")
                      .map((s) => s.trim())
                      .filter(Boolean),
                  })
                }
              />
            </label>
            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn quiet" onClick={() => setProjModal(null)}>
                取消
              </button>
              <button type="submit" className="btn primary" disabled={saving}>
                保存
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  );
}
