import React, { useEffect, useState } from "react";
import {
  closeSession,
  isNativeChannel,
  nativeRuntimeOf,
  resolvePool,
  startSession,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type ExecutionTopologyView,
  type SessionSummary,
} from "./api";
import { BrandMark, inferBrand } from "./BrandMark";
import type { Dict } from "./i18n";
import { IconPlay } from "./Icons";

interface Props {
  d: Dict;
  sessions: SessionSummary[];
  pools: ExecutionPoolView[];
  topology: ExecutionTopologyView | null;
  defaultAgentPool?: string;
  onReload: () => Promise<void>;
  onToast: (msg: string, isError?: boolean) => void;
}

export function SessionsView({ d, sessions, pools, topology, defaultAgentPool, onReload, onToast }: Props) {
  const nodePools = pools.filter((p) => (p.kind || "node") === "node");
  const zones = topology?.zones ?? [];
  const [poolId, setPoolId] = useState(defaultAgentPool || nodePools[0]?.id || "");
  const [zoneId, setZoneId] = useState("");
  const [preview, setPreview] = useState<ExecutionPoolResolveResult | null>(null);
  const [cwd, setCwd] = useState("~");
  const [prompt, setPrompt] = useState("");
  const [launching, setLaunching] = useState(false);

  useEffect(() => {
    if (!poolId && nodePools.length > 0) {
      setPoolId(defaultAgentPool || nodePools[0].id);
    }
  }, [nodePools, defaultAgentPool, poolId]);

  useEffect(() => {
    if (!poolId) {
      setPreview(null);
      return;
    }
    const zObj = zones.find((z) => z.id === zoneId);
    let alive = true;
    resolvePool({
      pool: poolId,
      allowed_machines: zObj && zObj.machines && zObj.machines.length > 0 ? zObj.machines : undefined,
    })
      .then((res) => {
        if (alive) setPreview(res);
      })
      .catch(() => {
        if (alive) setPreview(null);
      });
    return () => {
      alive = false;
    };
  }, [poolId, zoneId, zones]);

  const handleLaunch = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!poolId) return;
    const zObj = zones.find((z) => z.id === zoneId);
    setLaunching(true);
    try {
      const res = await resolvePool({
        pool: poolId,
        allowed_machines: zObj && zObj.machines && zObj.machines.length > 0 ? zObj.machines : undefined,
      });
      if (!res.machine || res.verdict.level === "blocked") {
        throw new Error(res.verdict.reasons?.[0]?.text || "当前能力池暂无可用在线机器");
      }
      await startSession({
        machine_id: res.machine,
        cwd: cwd.trim() || "~",
        prompt: prompt.trim() || undefined,
        launcher: res.launcher || undefined,
        model: res.spec.model || undefined,
        effort: res.spec.effort || undefined,
        speed: res.speed || undefined,
        permission_mode: res.permission_mode || undefined,
      });
      setPrompt("");
      await onReload();
      onToast(`已在 ${res.machine} 启动会话`);
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setLaunching(false);
    }
  };

  const handleClose = async (s: SessionSummary) => {
    try {
      await closeSession(s.machine_id, s.session_id);
      await onReload();
      onToast("已关闭会话");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    }
  };

  return (
    <div className="page-scroll">
      <div className="content-wrap">
        <form onSubmit={handleLaunch} style={{ display: "flex", flexDirection: "column", gap: 14 }}>
          <div className="section-header">
            <div className="section-heading">{d.launchFromPool}</div>
            {preview && (
              <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                <span className={`pill ${preview.verdict.level === "blocked" ? "red" : "green"}`}>
                  {preview.machine || "暂无在线机器"}
                </span>
                {preview.spec.channel && (
                  <span className="pill">
                    {isNativeChannel(preview.spec.channel)
                      ? `${d.badgeLocal} (${nativeRuntimeOf(preview.spec.channel)})`
                      : preview.spec.channel}
                  </span>
                )}
                {preview.spec.model && (
                  <span className="pill mono">
                    <BrandMark brand={inferBrand([preview.spec.model, preview.spec.runtime])} size={11} />
                    {preview.spec.model}
                  </span>
                )}
              </div>
            )}
          </div>

          <div className="form-grid-2">
            <label className="field">
              <span className="field-label">{d.selectPool}</span>
              <select className="field-select" value={poolId} onChange={(e) => setPoolId(e.target.value)}>
                {nodePools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name || p.id}（{p.ready_machines.length} {d.readyCount}）
                  </option>
                ))}
              </select>
            </label>
            <label className="field">
              <span className="field-label">限定网络域（可选）</span>
              <select className="field-select" value={zoneId} onChange={(e) => setZoneId(e.target.value)}>
                <option value="">不限网络域</option>
                {zones.map((z) => (
                  <option key={z.id} value={z.id}>
                    {z.name || z.id}
                  </option>
                ))}
              </select>
            </label>
          </div>

          <label className="field">
            <span className="field-label">{d.workingDir}</span>
            <input className="field-input mono" value={cwd} onChange={(e) => setCwd(e.target.value)} />
          </label>

          <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <input
              className="field-input"
              placeholder={d.promptPlaceholder}
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
            />
            <button
              type="submit"
              className="btn primary"
              disabled={launching || !poolId || !preview?.machine || preview.verdict.level === "blocked"}
            >
              <IconPlay size={12} />
              {launching ? d.launching : d.launchBtn}
            </button>
          </div>
        </form>

        <section>
          <div className="section-header">
            <div className="section-heading">
              {d.sessionsTitle} ({sessions.length})
            </div>
          </div>

          {sessions.length === 0 ? (
            <div className="empty-box" style={{ marginTop: 14 }}>
              <strong style={{ fontSize: 14, color: "var(--ink)" }}>{d.noSessionsTitle}</strong>
              <p style={{ margin: 0, maxWidth: 420, fontSize: 12.5 }}>{d.noSessionsDesc}</p>
            </div>
          ) : (
            <div className="flat-list">
              {sessions.map((s) => (
                <div key={`${s.machine_id}:${s.session_id}`} className="flat-row">
                  <div className="flat-row-left" style={{ flex: 1 }}>
                    <BrandMark brand={inferBrand([s.model, s.agent, s.launcher])} size={18} tile tileSize={32} />
                    <div style={{ minWidth: 0 }}>
                      <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                        <span className="flat-row-title">{s.title || s.name || s.session_id.slice(0, 10)}</span>
                        <span className="pill mono">{s.machine_id}</span>
                        {s.model && <span className="pill mono">{s.model}</span>}
                      </div>
                      {s.cwd && (
                        <div className="flat-row-sub" style={{ fontFamily: "var(--font-mono)" }}>
                          {s.cwd}
                        </div>
                      )}
                    </div>
                  </div>
                  <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                    <span className={`pill ${s.state === "working" ? "green" : ""}`}>{s.state || "idle"}</span>
                    <button className="btn danger sm" onClick={() => handleClose(s)}>
                      {d.closeSession}
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </section>
      </div>
    </div>
  );
}
