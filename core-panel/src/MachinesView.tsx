import React from "react";
import type { ExecutionCatalog, ExecutionPoolView, MachineSummary } from "./api";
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
    { id: string; name: string; online: boolean; os?: string; arch?: string; runtimes: string[]; channels: string[] }
  >();

  for (const m of machines) {
    const r = readinessById.get(m.id);
    merged.set(m.id, {
      id: m.id,
      name: m.name || r?.name || m.id,
      online: Boolean(r ? r.online : m.online ?? m.reachable),
      os: m.os,
      arch: m.arch,
      runtimes: r?.runtimes ?? [],
      channels: r?.channels ?? [],
    });
  }
  for (const r of execCatalog?.machines ?? []) {
    if (!merged.has(r.machine)) {
      merged.set(r.machine, {
        id: r.machine,
        name: r.name || r.machine,
        online: r.online,
        runtimes: r.runtimes ?? [],
        channels: r.channels ?? [],
      });
    }
  }

  const list = Array.from(merged.values()).sort((a, b) => a.id.localeCompare(b.id));

  if (list.length === 0) {
    return (
      <div className="page-scroll">
        <div className="empty-state">
          <strong style={{ fontSize: 15, color: "var(--ink)" }}>{d.noMachinesTitle}</strong>
          <p style={{ margin: 0, maxWidth: 420 }}>{d.noMachinesDesc}</p>
          <code>personad hub pair --machine &lt;id&gt; --add</code>
        </div>
      </div>
    );
  }

  return (
    <div className="page-scroll">
      <div className="cards-grid">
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
                  <span className={`dot ${m.online ? "green" : "gray"}`} />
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

              {m.runtimes.length > 0 && (
                <div style={{ display: "flex", gap: 5, flexWrap: "wrap" }}>
                  {m.runtimes.map((rt) => (
                    <span key={rt} className="pill ai">
                      {rt}
                    </span>
                  ))}
                </div>
              )}

              <div style={{ borderTop: "1px solid var(--line)", paddingTop: 10 }}>
                <div className="field-label" style={{ marginBottom: 6 }}>
                  {d.servingPools}
                </div>
                {serving.length === 0 ? (
                  <span style={{ fontSize: 12, color: "var(--ink-3)" }}>{d.noPoolsOnMachine}</span>
                ) : (
                  <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                    {serving.map((p) => (
                      <button key={p.id} className="chip" style={{ padding: "3px 8px", fontSize: 12 }} onClick={() => onOpenPool(p.id)}>
                        <span>{p.name || p.id}</span>
                        {(p.max_concurrent_tasks ?? 0) > 0 && (
                          <span style={{ color: "var(--ink-3)", fontFamily: "var(--font-mono)", fontSize: 11 }}>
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
