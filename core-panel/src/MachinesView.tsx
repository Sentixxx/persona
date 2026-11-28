import React from "react";
import { isNativeChannel, nativeRuntimeOf, type ExecutionCatalog, type ExecutionPoolView, type MachineSummary } from "./api";
import type { Dict } from "./i18n";

interface Props {
  d: Dict;
  machines: MachineSummary[];
  execCatalog: ExecutionCatalog | null;
  pools: ExecutionPoolView[];
  onOpenPool: (poolId: string) => void;
}

export function MachinesView({ d, machines, execCatalog, pools, onOpenPool }: Props) {
  const readinessById = new Map((execCatalog?.machines ?? []).map((m) => [m.machine, m]));
  const merged = new Map<
    string,
    { id: string; name: string; online: boolean; os?: string; arch?: string; runtimes: string[]; nativeLogins: string[] }
  >();

  for (const m of machines) {
    const r = readinessById.get(m.id);
    const nativeLogins = (r?.channels ?? []).filter(isNativeChannel).map(nativeRuntimeOf);
    merged.set(m.id, {
      id: m.id,
      name: m.name || r?.name || m.id,
      online: Boolean(r ? r.online : m.online ?? m.reachable),
      os: m.os,
      arch: m.arch,
      runtimes: r?.runtimes ?? [],
      nativeLogins,
    });
  }
  for (const r of execCatalog?.machines ?? []) {
    if (!merged.has(r.machine)) {
      merged.set(r.machine, {
        id: r.machine,
        name: r.name || r.machine,
        online: r.online,
        runtimes: r.runtimes ?? [],
        nativeLogins: (r.channels ?? []).filter(isNativeChannel).map(nativeRuntimeOf),
      });
    }
  }

  const list = Array.from(merged.values()).sort((a, b) => a.id.localeCompare(b.id));

  if (list.length === 0) {
    return (
      <div className="page-scroll">
        <div className="empty-state" style={{ maxWidth: 600, margin: "24px auto" }}>
          <strong style={{ fontSize: 15, color: "var(--ink)" }}>{d.noMachinesTitle}</strong>
          <p style={{ margin: 0, maxWidth: 420 }}>{d.noMachinesDesc}</p>
          <code>personad hub pair --machine &lt;id&gt; --add</code>
        </div>
      </div>
    );
  }

  return (
    <div className="page-scroll">
      <div className="cards-grid" style={{ maxWidth: 980, margin: "0 auto" }}>
        {list.map((m) => {
          const serving = pools.filter(
            (p) =>
              (p.kind || "node") === "node" &&
              (p.ready_machines.includes(m.id) || (p.member_mode === "explicit" && p.machines?.includes(m.id))),
          );
          return (
            <div key={m.id} className="info-card">
              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0 }}>
                  <span className={`status-dot ${m.online ? "green" : "ring"}`} />
                  <strong style={{ fontSize: 14, overflow: "hidden", textOverflow: "ellipsis" }}>{m.name}</strong>
                </div>
                <span className={`pill ${m.online ? "green" : ""}`}>{m.online ? d.online : d.offline}</span>
              </div>

              <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                <span className="pill mono">{m.id}</span>
                {m.os && (
                  <span className="pill">
                    {m.os}
                    {m.arch ? `/${m.arch}` : ""}
                  </span>
                )}
              </div>

              {m.nativeLogins.length > 0 && (
                <div>
                  <div className="field-label" style={{ marginBottom: 6 }}>
                    {d.localLogins}
                  </div>
                  <div style={{ display: "flex", gap: 5, flexWrap: "wrap" }}>
                    {m.nativeLogins.map((rt) => (
                      <span key={rt} className="pill green">
                        {rt}
                      </span>
                    ))}
                  </div>
                </div>
              )}

              <div style={{ borderTop: "1px solid var(--line)", paddingTop: 10 }}>
                <div className="field-label" style={{ marginBottom: 6 }}>
                  {d.servingPools}
                </div>
                {serving.length === 0 ? (
                  <span style={{ fontSize: 12, color: "var(--ink-3)" }}>{d.noPoolsOnMachine}</span>
                ) : (
                  <div className="pill-picker">
                    {serving.map((p) => (
                      <button key={p.id} className="pick-pill" style={{ height: 26 }} onClick={() => onOpenPool(p.id)}>
                        <span>{p.name || p.id}</span>
                        {(p.max_concurrent_tasks ?? 0) > 0 && (
                          <span style={{ opacity: 0.65, fontFamily: "var(--font-mono)", fontSize: 11 }}>
                            {p.active_tasks}/{p.max_concurrent_tasks}
                          </span>
                        )}
                      </button>
                    ))}
                  </div>
                )}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}
