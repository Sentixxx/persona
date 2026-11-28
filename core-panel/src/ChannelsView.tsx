import React, { useState } from "react";
import {
  deleteManagedChannel,
  saveManagedChannel,
  type ExecutionCatalog,
  type ManagedChannelCatalogView,
  type ManagedChannelConfig,
} from "./api";
import type { Dict } from "./i18n";
import { IconLaptop, IconPlus } from "./Icons";

interface Props {
  d: Dict;
  execCatalog: ExecutionCatalog | null;
  managedView: ManagedChannelCatalogView | null;
  onReload: () => Promise<void>;
  onToast: (msg: string, isError?: boolean) => void;
}

const NATIVE_TOOLS = [
  { runtime: "claude", label: "Claude Code", mark: "C", channel: "native:claude", hint: "claude login / OAuth 订阅态" },
  { runtime: "codex", label: "Codex", mark: "X", channel: "native:codex", hint: "codex login 原生订阅态" },
  { runtime: "agy", label: "Antigravity", mark: "A", channel: "native:agy", hint: "agy 原生登录态" },
];

const PROTOCOL_OPTIONS = [
  { id: "anthropic_messages", label: "Anthropic Messages", runtime: "claude" },
  { id: "openai_responses", label: "OpenAI Responses", runtime: "codex" },
  { id: "gemini_native", label: "Gemini Native", runtime: "agy" },
];

interface EditorForm {
  isNew: boolean;
  name: string;
  display_name: string;
  base_url: string;
  api_key: string;
  has_key: boolean;
  endpoints: string[];
  modelsText: string;
}

function emptyForm(): EditorForm {
  return {
    isNew: true,
    name: "",
    display_name: "",
    base_url: "",
    api_key: "",
    has_key: false,
    endpoints: ["anthropic_messages", "openai_responses"],
    modelsText: "claude-sonnet-4-6\ngpt-5.4",
  };
}

function configToForm(c: ManagedChannelConfig): EditorForm {
  return {
    isNew: false,
    name: c.name,
    display_name: c.display_name || "",
    base_url: c.base_url || "",
    api_key: "",
    has_key: Boolean(c.has_key),
    endpoints: c.endpoints && c.endpoints.length > 0 ? [...c.endpoints] : ["anthropic_messages"],
    modelsText: (c.models ?? []).map((m) => m.canonical).join("\n"),
  };
}

export function ChannelsView({ d, execCatalog, managedView, onReload, onToast }: Props) {
  const [editing, setEditing] = useState<EditorForm | null>(null);
  const [saving, setSaving] = useState(false);

  const machines = execCatalog?.machines ?? [];
  const providers = managedView?.channels ?? [];

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editing) return;
    const slug = editing.name.trim().toLowerCase().replace(/[^a-z0-9_-]/g, "");
    if (!slug || !editing.base_url.trim()) {
      onToast("请填写提供商标识与网关地址", true);
      return;
    }
    setSaving(true);
    try {
      const models = editing.modelsText
        .split(/[\n,]/)
        .map((s) => s.trim())
        .filter(Boolean)
        .map((canonical) => ({ canonical, efforts: ["low", "medium", "high"] }));

      const bindings = editing.endpoints.map((ep) => {
        const match = PROTOCOL_OPTIONS.find((p) => p.id === ep);
        const rt = match?.runtime || "claude";
        return {
          runtime: rt,
          alias: `${slug}-${rt}`,
          model: models[0]?.canonical || undefined,
        };
      });

      const payload: ManagedChannelConfig = {
        name: slug,
        display_name: editing.display_name.trim() || slug,
        base_url: editing.base_url.trim(),
        ...(editing.api_key.trim() ? { api_key: editing.api_key.trim() } : {}),
        endpoints: editing.endpoints.length > 0 ? editing.endpoints : ["anthropic_messages"],
        models,
        bindings,
      };
      await saveManagedChannel(payload, managedView?.revision);
      setEditing(null);
      await onReload();
      onToast(d.saved);
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async (name: string) => {
    if (!managedView) return;
    setSaving(true);
    try {
      await deleteManagedChannel(name, managedView.revision);
      await onReload();
      onToast(d.delete);
    } catch (err) {
      onToast(err instanceof Error ? err.message : String(err), true);
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="page-scroll">
      <div style={{ maxWidth: 980, margin: "0 auto", display: "flex", flexDirection: "column", gap: 26 }}>
        {/* 1. Native Local CLI Logins */}
        <section style={{ display: "flex", flexDirection: "column", gap: 12 }}>
          <div>
            <div style={{ fontSize: 14, fontWeight: 620 }}>{d.nativeSection}</div>
            <div style={{ fontSize: 12, color: "var(--ink-3)", marginTop: 2 }}>{d.nativeSectionDesc}</div>
          </div>
          <div className="cards-grid">
            {NATIVE_TOOLS.map((tool) => {
              const readyMachines = machines.filter(
                (m) => m.online && (m.channels?.includes(tool.channel) || m.runtimes?.includes(tool.runtime)),
              );
              return (
                <div key={tool.runtime} className="info-card">
                  <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
                    <span className={`cli-badge ${tool.runtime}`}>{tool.mark}</span>
                    <div style={{ minWidth: 0 }}>
                      <div style={{ fontWeight: 620, fontSize: 13.5 }}>{tool.label}</div>
                      <div style={{ fontSize: 11.5, color: "var(--ink-3)" }}>{tool.hint}</div>
                    </div>
                    <span
                      className={`pill ${readyMachines.length > 0 ? "green" : ""}`}
                      style={{ marginLeft: "auto" }}
                    >
                      <IconLaptop size={11} />
                      {readyMachines.length} {d.readyCount}
                    </span>
                  </div>
                </div>
              );
            })}
          </div>
        </section>

        {/* 2. Managed API Gateways / Providers */}
        <section style={{ display: "flex", flexDirection: "column", gap: 12 }}>
          <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12 }}>
            <div style={{ fontSize: 14, fontWeight: 620 }}>
              {d.gatewaySection} ({providers.length})
            </div>
            <button className="btn primary sm" onClick={() => setEditing(emptyForm())}>
              <IconPlus size={13} />
              {d.addProvider}
            </button>
          </div>

          {providers.length === 0 ? (
            <div className="empty-state">
              <strong style={{ fontSize: 14.5, color: "var(--ink)" }}>{d.noProvidersYet}</strong>
              <p style={{ margin: 0, maxWidth: 420 }}>{d.noProvidersDesc}</p>
              <button className="btn primary" onClick={() => setEditing(emptyForm())}>
                <IconPlus size={14} />
                {d.addProvider}
              </button>
            </div>
          ) : (
            <div className="cards-grid">
              {providers.map((ch) => (
                <div key={ch.name} className="info-card">
                  <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8 }}>
                    <div style={{ minWidth: 0 }}>
                      <div style={{ fontWeight: 620, fontSize: 14 }}>{ch.display_name || ch.name}</div>
                      <div
                        style={{
                          fontFamily: "var(--font-mono)",
                          fontSize: 11.5,
                          color: "var(--ink-3)",
                          overflow: "hidden",
                          textOverflow: "ellipsis",
                          whiteSpace: "nowrap",
                        }}
                      >
                        {ch.base_url}
                      </div>
                    </div>
                    <span className={`pill ${ch.has_key ? "green" : "amber"}`}>
                      {ch.has_key ? "Key 已保存" : "无 Key"}
                    </span>
                  </div>

                  <div style={{ display: "flex", gap: 5, flexWrap: "wrap" }}>
                    <span className="pill mono">{ch.name}</span>
                    {(ch.models ?? []).slice(0, 6).map((m) => (
                      <span key={m.canonical} className="pill mono">
                        {m.canonical}
                      </span>
                    ))}
                  </div>

                  <div style={{ display: "flex", justifyContent: "flex-end", gap: 6, marginTop: "auto" }}>
                    <button className="btn sm danger" disabled={saving} onClick={() => handleDelete(ch.name)}>
                      {d.delete}
                    </button>
                    <button className="btn sm" disabled={saving} onClick={() => setEditing(configToForm(ch))}>
                      {d.editProvider}
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </section>
      </div>

      {/* Add/Edit Provider Modal */}
      {editing && (
        <div className="modal-backdrop" onClick={() => setEditing(null)}>
          <form className="modal-card" onSubmit={handleSave} onClick={(e) => e.stopPropagation()}>
            <div style={{ fontSize: 16, fontWeight: 640 }}>
              {editing.isNew ? d.addProvider : `${d.editProvider} · ${editing.name}`}
            </div>

            <div className="form-grid-2">
              <label className="field">
                <span className="field-label">{d.providerId}</span>
                <input
                  className="field-input mono"
                  disabled={!editing.isNew}
                  placeholder="my-gateway"
                  value={editing.name}
                  onChange={(e) =>
                    setEditing({ ...editing, name: e.target.value.toLowerCase().replace(/[^a-z0-9_-]/g, "") })
                  }
                />
              </label>
              <label className="field">
                <span className="field-label">{d.providerName}</span>
                <input
                  className="field-input"
                  placeholder="反代网关 / Anthropic"
                  value={editing.display_name}
                  onChange={(e) => setEditing({ ...editing, display_name: e.target.value })}
                />
              </label>
            </div>

            <label className="field">
              <span className="field-label">{d.baseUrl}</span>
              <input
                className="field-input mono"
                placeholder="https://api.example.com"
                value={editing.base_url}
                onChange={(e) => setEditing({ ...editing, base_url: e.target.value })}
              />
            </label>

            <label className="field">
              <span className="field-label">{d.apiKey}</span>
              <input
                type="password"
                className="field-input mono"
                placeholder={editing.has_key ? d.apiKeySaved : "sk-..."}
                value={editing.api_key}
                onChange={(e) => setEditing({ ...editing, api_key: e.target.value })}
              />
            </label>

            <div className="field">
              <span className="field-label">{d.protocols}</span>
              <div className="pill-picker">
                {PROTOCOL_OPTIONS.map((p) => {
                  const active = editing.endpoints.includes(p.id);
                  return (
                    <button
                      key={p.id}
                      type="button"
                      className={`pick-pill${active ? " active" : ""}`}
                      onClick={() => {
                        const next = active
                          ? editing.endpoints.filter((x) => x !== p.id)
                          : [...editing.endpoints, p.id];
                        setEditing({ ...editing, endpoints: next });
                      }}
                    >
                      {p.label}
                    </button>
                  );
                })}
              </div>
            </div>

            <label className="field">
              <span className="field-label">{d.modelsList}</span>
              <textarea
                className="field-textarea mono"
                value={editing.modelsText}
                onChange={(e) => setEditing({ ...editing, modelsText: e.target.value })}
              />
            </label>

            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn quiet" onClick={() => setEditing(null)}>
                {d.cancel}
              </button>
              <button type="submit" className="btn accent" disabled={saving}>
                {saving ? d.saving : d.save}
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  );
}
