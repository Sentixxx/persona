import React from "react";
import type { ExecutionCatalog } from "./api";
import type { Dict } from "./i18n";

interface Props {
  d: Dict;
  execCatalog: ExecutionCatalog | null;
}

export function ChannelsView({ d, execCatalog }: Props) {
  const runtimes = execCatalog?.runtimes ?? [];
  const channels = execCatalog?.channels ?? [];

  return (
    <div className="page-scroll" style={{ display: "flex", flexDirection: "column", gap: 20 }}>
      <div>
        <div className="field-label" style={{ marginBottom: 10 }}>
          {d.channelsSection} ({channels.length})
        </div>
        <div className="cards-grid">
          {channels.map((ch) => (
            <div key={ch.name} className="info-card">
              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                <strong>{ch.display_name || ch.name}</strong>
                <span className={`pill ${ch.kind === "managed" ? "accent" : ""}`}>{ch.kind}</span>
              </div>
              <div style={{ display: "flex", gap: 5, flexWrap: "wrap" }}>
                <span className="pill mono">{ch.name}</span>
                {(ch.runtimes ?? []).map((rt) => (
                  <span key={rt} className="pill ai">
                    {rt}
                  </span>
                ))}
                <span className="pill">
                  {(ch.models ?? []).length} {d.modelsCount}
                </span>
              </div>
              {(ch.models ?? []).length > 0 && (
                <div style={{ display: "flex", gap: 5, flexWrap: "wrap", paddingTop: 4 }}>
                  {(ch.models ?? []).slice(0, 8).map((m) => (
                    <span key={m.canonical} className="pill mono" style={{ background: "var(--inset)" }}>
                      {m.canonical}
                    </span>
                  ))}
                </div>
              )}
            </div>
          ))}
        </div>
      </div>

      <div>
        <div className="field-label" style={{ marginBottom: 10 }}>
          {d.runtimesSection} ({runtimes.length})
        </div>
        <div className="cards-grid">
          {runtimes.map((rt) => (
            <div key={rt.runtime} className="info-card">
              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
                <strong>{rt.runtime}</strong>
                {rt.managed && <span className="pill green">managed</span>}
              </div>
              <div style={{ display: "flex", gap: 5, flexWrap: "wrap" }}>
                {(rt.protocols ?? []).map((p) => (
                  <span key={p} className="pill mono">
                    {p}
                  </span>
                ))}
                {rt.effort_via && <span className="pill">effort: {rt.effort_via}</span>}
              </div>
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}
