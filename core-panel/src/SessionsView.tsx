import React, { useEffect, useState } from "react";
import {
  closeSession,
  resolvePool,
  startSession,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type SessionSummary,
} from "./api";
import type { Dict } from "./i18n";
import { IconPlay } from "./Icons";

interface Props {
  d: Dict;
  sessions: SessionSummary[];
  pools: ExecutionPoolView[];
  defaultAgentPool?: string;
  onReload: () => Promise<void>;
  onToast: (msg: string, isError?: boolean) => void;
}

export function SessionsView({ d, sessions, pools, defaultAgentPool, onReload, onToast }: Props) {
  const nodePools = pools.filter((p) => (p.kind || "node") === "node");
  const [poolId, setPoolId] = useState(defaultAgentPool || nodePools[0]?.id || "");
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
    let alive = true;
    resolvePool({ pool: poolId })
      .then((res) => {
        if (alive) setPreview(res);
      })
      .catch(() => {
        if (alive) setPreview(null);
      });
    return () => {
      alive = false;
    };
  }, [poolId]);

  const handleLaunch = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!poolId) return;
    setLaunching(true);
    try {
      const res = await resolvePool({ pool: poolId });
      if (!res.machine || res.verdict.level === "blocked") {
        throw new Error(res.verdict.reasons?.[0]?.text || "No ready machine in selected pool");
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
      onToast(`Started on ${res.machine}`);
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
      onToast("Session closed");
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    }
  };

  return (
    <div className="page-scroll" style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      {/* Pool-First Quick Launcher */}
      <form className="section-card" onSubmit={handleLaunch}>
        <div className="section-title">
          <span>{d.launchFromPool}</span>
          {preview && (
            <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
              <span className={`pill ${preview.verdict.level === "blocked" ? "red" : "green"}`}>
                {preview.machine || preview.verdict.level}
              </span>
              {preview.spec.model && <span className="pill mono">{preview.spec.model}</span>}
              {preview.launcher && <span className="pill mono">{preview.launcher}</span>}
            </div>
          )}
        </div>

        <div className="form-grid-3">
          <label className="field">
            <span className="field-label">{d.selectPool}</span>
            <select className="field-select" value={poolId} onChange={(e) => setPoolId(e.target.value)}>
              {nodePools.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name || p.id} ({p.ready_machines.length} {d.readyCount})
                </option>
              ))}
            </select>
          </label>
          <label className="field">
            <span className="field-label">{d.workingDir}</span>
            <input className="field-input mono" value={cwd} onChange={(e) => setCwd(e.target.value)} />
          </label>
          <label className="field">
            <span className="field-label">{d.promptLabel}</span>
            <input
              className="field-input"
              placeholder={d.promptPlaceholder}
              value={prompt}
              onChange={(e) => setPrompt(e.target.value)}
            />
          </label>
        </div>

        <div style={{ display: "flex", justifyContent: "flex-end" }}>
          <button
            type="submit"
            className="btn accent"
            disabled={launching || !poolId || !preview?.machine || preview.verdict.level === "blocked"}
          >
            <IconPlay size={13} />
            {launching ? d.launching : d.launchBtn}
          </button>
        </div>
      </form>

      {/* Active Sessions */}
      {sessions.length === 0 ? (
        <div className="empty-state">
          <strong style={{ fontSize: 15, color: "var(--ink)" }}>{d.noSessionsTitle}</strong>
          <p style={{ margin: 0, maxWidth: 440 }}>{d.noSessionsDesc}</p>
        </div>
      ) : (
        <div className="cards-grid">
          {sessions.map((s) => (
            <div key={`${s.machine_id}:${s.session_id}`} className="info-card">
              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                <div style={{ display: "flex", alignItems: "center", gap: 7, minWidth: 0 }}>
                  <span className={`dot ${s.state === "working" ? "green" : "amber"}`} />
                  <strong style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                    {s.title || s.name || s.session_id.slice(0, 10)}
                  </strong>
                </div>
                <span className={`pill ${s.state === "working" ? "green" : ""}`}>{s.state || "idle"}</span>
              </div>
              <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                <span className="pill mono">{s.machine_id}</span>
                {s.launcher && <span className="pill mono">{s.launcher}</span>}
                {s.model && <span className="pill mono">{s.model}</span>}
              </div>
              {s.cwd && (
                <div style={{ fontSize: 12, color: "var(--ink-3)", fontFamily: "var(--font-mono)", overflow: "hidden", textOverflow: "ellipsis" }}>
                  {s.cwd}
                </div>
              )}
              <div style={{ display: "flex", justifyContent: "flex-end", marginTop: "auto" }}>
                <button className="btn sm danger" onClick={() => handleClose(s)}>
                  {d.closeSession}
                </button>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
