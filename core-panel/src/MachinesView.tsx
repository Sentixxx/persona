import React from "react";
import { isNativeChannel, nativeRuntimeOf, type ExecutionCatalog, type ExecutionPoolView, type MachineSummary } from "./api";
import { BrandMark, inferBrand } from "./BrandMark";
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
    { id: string; name: string; online: boolean; os?: string; arch?: string; nativeLogins: string[] }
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
      nativeLogins,
    });
  }
  for (const r of execCatalog?.machines ?? []) {
    if (!merged.has(r.machine)) {
      merged.set(r.machine, {
        id: r.machine,
        name: r.name || r.machine,
        online: r.online,
        nativeLogins: (r.channels ?? []).filter(isNativeChannel).map(nativeRuntimeOf),
      });
    }
  }

  const list = Array.from(merged.values()).sort((a, b) => a.id.localeCompare(b.id));

  if (list.length === 0) {
    return (
      <div className="page-scroll">
        <div className="content-wrap">
          <div className="empty-box">
            <strong style={{ fontSize: 14.5, color: "var(--ink)" }}>{d.noMachinesTitle}</strong>
            <p style={{ margin: 0, maxWidth: 420, fontSize: 12.5 }}>{d.noMachinesDesc}</p>
            <code>personad hub pair --machine &lt;id&gt; --add</code>
          </div>
        </div>
      </div>
    );
  }

  return (
    <div className="page-scroll">
      <div className="content-wrap">
        <div className="flat-list">
          {list.map((m) => {
            const serving = pools.filter(
              (p) =>
                (p.kind || "node") === "node" &&
                (p.ready_machines.includes(m.id) || (p.member_mode === "explicit" && p.machines?.includes(m.id))),
            );
            return (
              <div key={m.id} className="flat-row" style={{ alignItems: "flex-start" }}>
                <div className="flat-row-left" style={{ flex: 1 }}>
                  <span className={`status-dot ${m.online ? "green" : "ring"}`} style={{ marginTop: 6 }} />
                  <div style={{ display: "flex", flexDirection: "column", gap: 6, minWidth: 0 }}>
                    <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                      <span className="flat-row-title">{m.name}</span>
                      <span className="pill mono">{m.id}</span>
                      {m.os && (
                        <span className="pill">
                          {m.os}
                          {m.arch ? `/${m.arch}` : ""}
                        </span>
                      )}
                      {m.nativeLogins.map((rt) => (
                        <span key={rt} className="pill green">
                          <BrandMark brand={inferBrand([rt])} size={11} />
                          {rt}
                        </span>
                      ))}
                    </div>
                    {serving.length > 0 && (
                      <div className="quick-picks">
                        {serving.map((p) => (
                          <button key={p.id} className="quick-pick" onClick={() => onOpenPool(p.id)}>
                            <BrandMark brand={inferBrand([p.spec?.model, p.spec?.runtime, p.name])} size={12} />
                            <span>{p.name || p.id}</span>
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                </div>
                <span className={`pill ${m.online ? "green" : ""}`}>{m.online ? d.online : d.offline}</span>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
