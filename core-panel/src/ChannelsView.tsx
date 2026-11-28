import React, { useState } from "react";
import {
  deleteManagedChannel,
  saveManagedChannel,
  type ChannelEdge,
  type ChannelModel,
  type ExecutionCatalog,
  type ExecutionTopologyView,
  type ManagedChannelCatalogView,
  type ManagedChannelConfig,
} from "./api";
import { BrandMark, inferBrand, type BrandId } from "./BrandMark";
import type { Dict } from "./i18n";
import { IconPlus } from "./Icons";

interface Props {
  d: Dict;
  execCatalog: ExecutionCatalog | null;
  managedView: ManagedChannelCatalogView | null;
  topology: ExecutionTopologyView | null;
  onReload: () => Promise<void>;
  onToast: (msg: string, isError?: boolean) => void;
}

const NATIVE_TOOLS: Array<{ runtime: string; brand: BrandId; label: string; channel: string; hint: string }> = [
  { runtime: "claude", brand: "claude", label: "Claude Code", channel: "native:claude", hint: "claude login · Anthropic 原生订阅态" },
  { runtime: "codex", brand: "codex", label: "Codex", channel: "native:codex", hint: "codex login · OpenAI 原生订阅态" },
  { runtime: "agy", brand: "agy", label: "Antigravity", channel: "native:agy", hint: "agy · Gemini ACP 原生登录态" },
  { runtime: "grok", brand: "grok", label: "Grok", channel: "native:grok", hint: "xAI 原生登录态" },
];

const PROTOCOL_RUNTIMES: Array<{ protocol: string; runtime: string; brand: BrandId; label: string }> = [
  { protocol: "anthropic_messages", runtime: "claude", brand: "claude", label: "Claude Code" },
  { protocol: "openai_responses", runtime: "codex", brand: "codex", label: "Codex" },
  { protocol: "gemini_native", runtime: "agy", brand: "agy", label: "Antigravity" },
];

interface ModelRowDraft {
  canonical: string;
  protocols: string[]; // empty = all gateway protocols
}

interface EditorForm {
  isNew: boolean;
  name: string;
  display_name: string;
  base_url: string;
  api_key: string;
  has_key: boolean;
  endpoints: string[];
  models: ModelRowDraft[];
  newModelInput: string;
  share: "all" | "selected";
  scopeMachines: string[];
}

function defaultProtocolsForModel(name: string): string[] {
  const s = name.toLowerCase();
  if (/claude|sonnet|opus|haiku/.test(s)) return ["anthropic_messages"];
  if (/gpt-|codex|^o[134]/.test(s)) return ["openai_responses"];
  if (/gemini/.test(s)) return ["gemini_native"];
  return ["anthropic_messages", "openai_responses"];
}

function emptyForm(): EditorForm {
  return {
    isNew: true,
    name: "",
    display_name: "",
    base_url: "",
    api_key: "",
    has_key: false,
    endpoints: ["anthropic_messages", "openai_responses", "gemini_native"],
    models: [
      { canonical: "claude-sonnet-4-6", protocols: ["anthropic_messages"] },
      { canonical: "gpt-5.4", protocols: ["openai_responses"] },
      { canonical: "gemini-2.5-pro", protocols: ["gemini_native"] },
    ],
    newModelInput: "",
    share: "all",
    scopeMachines: [],
  };
}

function configToForm(c: ManagedChannelConfig): EditorForm {
  const eps = c.endpoints && c.endpoints.length > 0 ? [...c.endpoints] : ["anthropic_messages"];
  const models: ModelRowDraft[] = (c.models ?? []).map((m) => ({
    canonical: m.canonical,
    protocols: m.edges && m.edges.length > 0 ? m.edges.map((e) => e.protocol) : [...eps],
  }));
  return {
    isNew: false,
    name: c.name,
    display_name: c.display_name || "",
    base_url: c.base_url || "",
    api_key: "",
    has_key: Boolean(c.has_key),
    endpoints: eps,
    models,
    newModelInput: "",
    share: c.share === "selected" ? "selected" : "all",
    scopeMachines: c.scope_machines ? [...c.scope_machines] : [],
  };
}

export function ChannelsView({ d, execCatalog, managedView, topology, onReload, onToast }: Props) {
  const [editing, setEditing] = useState<EditorForm | null>(null);
  const [saving, setSaving] = useState(false);

  const machines = execCatalog?.machines ?? [];
  const providers = managedView?.channels ?? [];
  const zones = topology?.zones ?? [];

  const handleAddModel = () => {
    if (!editing) return;
    const name = editing.newModelInput.trim();
    if (!name || editing.models.some((m) => m.canonical === name)) return;
    setEditing({
      ...editing,
      models: [...editing.models, { canonical: name, protocols: defaultProtocolsForModel(name) }],
      newModelInput: "",
    });
  };

  const toggleModelProtocol = (idx: number, proto: string) => {
    if (!editing) return;
    const next = editing.models.map((m, i) => {
      if (i !== idx) return m;
      const has = m.protocols.includes(proto);
      const nextP = has ? m.protocols.filter((x) => x !== proto) : [...m.protocols, proto];
      return { ...m, protocols: nextP.length > 0 ? nextP : [proto] };
    });
    setEditing({ ...editing, models: next });
  };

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
      // Collect union of protocols across models + selected endpoints.
      const epSet = new Set(editing.endpoints);
      for (const m of editing.models) {
        for (const p of m.protocols) epSet.add(p);
      }
      const endpoints = Array.from(epSet);
      if (endpoints.length === 0) endpoints.push("anthropic_messages");

      const models: ChannelModel[] = editing.models.map((m) => ({
        canonical: m.canonical,
        efforts: ["low", "medium", "high"],
        edges: m.protocols.map<ChannelEdge>((protocol) => ({
          protocol,
          tier: "native",
        })),
      }));

      const bindings = endpoints.map((ep) => {
        const match = PROTOCOL_RUNTIMES.find((p) => p.protocol === ep);
        const rt = match?.runtime || "claude";
        const defaultModel = models.find((m) => m.edges?.some((e) => e.protocol === ep))?.canonical;
        return {
          runtime: rt,
          alias: `${slug}-${rt}`,
          model: defaultModel || models[0]?.canonical || undefined,
        };
      });

      const payload: ManagedChannelConfig = {
        name: slug,
        display_name: editing.display_name.trim() || slug,
        base_url: editing.base_url.trim(),
        ...(editing.api_key.trim() ? { api_key: editing.api_key.trim() } : {}),
        endpoints,
        models,
        bindings,
        share: editing.share,
        ...(editing.share === "selected" ? { scope_machines: editing.scopeMachines } : {}),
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
      <div className="content-wrap">
        {/* 1. Native Local CLI Logins */}
        <section>
          <div className="section-header">
            <div>
              <div className="section-heading">{d.nativeSection}</div>
              <div className="section-desc">{d.nativeSectionDesc}</div>
            </div>
          </div>
          <div className="flat-list">
            {NATIVE_TOOLS.map((tool) => {
              const readyMachines = machines.filter(
                (m) => m.online && (m.channels?.includes(tool.channel) || m.runtimes?.includes(tool.runtime)),
              );
              return (
                <div key={tool.runtime} className="flat-row">
                  <div className="flat-row-left">
                    <BrandMark brand={tool.brand} size={18} tile tileSize={34} />
                    <div style={{ minWidth: 0 }}>
                      <div className="flat-row-title">{tool.label}</div>
                      <div className="flat-row-sub">{tool.hint}</div>
                    </div>
                  </div>
                  <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                    <span className={`status-dot ${readyMachines.length > 0 ? "green" : "ring"}`} />
                    <span style={{ fontSize: 12, color: "var(--ink-2)" }}>
                      {readyMachines.length} {d.readyCount}
                    </span>
                  </div>
                </div>
              );
            })}
          </div>
        </section>

        {/* 2. Managed API Gateways / Providers */}
        <section>
          <div className="section-header">
            <div>
              <div className="section-heading">
                {d.gatewaySection} ({providers.length})
              </div>
              <div className="section-desc">
                支持按模型限定允许使用的 CLI Runtime（如 Claude 模型仅走 Claude Code、GPT 模型仅走 Codex）
              </div>
            </div>
            <button className="btn primary sm" onClick={() => setEditing(emptyForm())}>
              <IconPlus size={12} />
              {d.addProvider}
            </button>
          </div>

          {providers.length === 0 ? (
            <div className="empty-box" style={{ marginTop: 14 }}>
              <strong style={{ fontSize: 14, color: "var(--ink)" }}>{d.noProvidersYet}</strong>
              <p style={{ margin: 0, maxWidth: 420, fontSize: 12.5 }}>{d.noProvidersDesc}</p>
              <button className="btn primary sm" onClick={() => setEditing(emptyForm())}>
                <IconPlus size={12} />
                {d.addProvider}
              </button>
            </div>
          ) : (
            <div className="flat-list">
              {providers.map((ch) => {
                const firstModelBrand = inferBrand([ch.models?.[0]?.canonical, ch.display_name, ch.name]);
                return (
                  <div key={ch.name} className="flat-row" style={{ alignItems: "flex-start" }}>
                    <div className="flat-row-left" style={{ flex: 1, alignItems: "flex-start" }}>
                      <BrandMark brand={firstModelBrand} size={18} tile tileSize={34} />
                      <div style={{ display: "flex", flexDirection: "column", gap: 6, minWidth: 0 }}>
                        <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                          <span className="flat-row-title">{ch.display_name || ch.name}</span>
                          <span className="pill mono">{ch.name}</span>
                          <span className={`pill ${ch.has_key ? "green" : "amber"}`}>
                            {ch.has_key ? "Key 已保存" : "无 Key"}
                          </span>
                          {ch.share === "selected" && (
                            <span className="pill blue">
                              限定 {ch.scope_machines?.length ?? 0} 台机器
                            </span>
                          )}
                        </div>
                        <div className="flat-row-sub" style={{ fontFamily: "var(--font-mono)" }}>
                          {ch.base_url}
                        </div>
                        {(ch.models ?? []).length > 0 && (
                          <div className="quick-picks">
                            {(ch.models ?? []).map((m) => {
                              const allowedProtos = m.edges?.map((e) => e.protocol) ?? ch.endpoints ?? [];
                              const allowedBrands = PROTOCOL_RUNTIMES.filter((p) =>
                                allowedProtos.includes(p.protocol),
                              );
                              return (
                                <span key={m.canonical} className="pill mono" style={{ gap: 5 }}>
                                  <span>{m.canonical}</span>
                                  {allowedBrands.length > 0 && (
                                    <span style={{ display: "inline-flex", alignItems: "center", gap: 3, opacity: 0.85 }}>
                                      →
                                      {allowedBrands.map((b) => (
                                        <BrandMark key={b.runtime} brand={b.brand} size={11} />
                                      ))}
                                    </span>
                                  )}
                                </span>
                              );
                            })}
                          </div>
                        )}
                      </div>
                    </div>
                    <div style={{ display: "flex", alignItems: "center", gap: 6, flexShrink: 0 }}>
                      <button className="btn sm" disabled={saving} onClick={() => setEditing(configToForm(ch))}>
                        {d.editProvider}
                      </button>
                      <button className="btn danger sm" disabled={saving} onClick={() => handleDelete(ch.name)}>
                        {d.delete}
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </section>
      </div>

      {/* Add/Edit Provider Modal (with Per-Model Runtime Restrictions & Zone Scope) */}
      {editing && (
        <div className="modal-backdrop" onClick={() => setEditing(null)}>
          <form className="modal-card" style={{ maxWidth: 560 }} onSubmit={handleSave} onClick={(e) => e.stopPropagation()}>
            <div style={{ fontSize: 15.5, fontWeight: 640 }}>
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

            <div className="form-grid-2">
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
            </div>

            {/* Scope: All machines vs Selected topology zone/machines */}
            <div className="field">
              <span className="field-label">可用机器范围</span>
              <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                <div className="segmented">
                  <button
                    type="button"
                    className={editing.share === "all" ? "active" : ""}
                    onClick={() => setEditing({ ...editing, share: "all" })}
                  >
                    全部机器可用
                  </button>
                  <button
                    type="button"
                    className={editing.share === "selected" ? "active" : ""}
                    onClick={() => setEditing({ ...editing, share: "selected" })}
                  >
                    仅限指定网络域 / 机器
                  </button>
                </div>
                {editing.share === "selected" && zones.length > 0 && (
                  <div className="quick-picks">
                    {zones.map((z) => (
                      <button
                        key={z.id}
                        type="button"
                        className="quick-pick"
                        onClick={() =>
                          setEditing({
                            ...editing,
                            scopeMachines: Array.from(new Set([...editing.scopeMachines, ...(z.machines ?? [])])),
                          })
                        }
                      >
                        + 填入「{z.name || z.id}」
                      </button>
                    ))}
                  </div>
                )}
              </div>
              {editing.share === "selected" && (
                <input
                  className="field-input mono"
                  placeholder="输入允许访问此网关的机器 ID（逗号分隔）"
                  value={editing.scopeMachines.join(", ")}
                  onChange={(e) =>
                    setEditing({
                      ...editing,
                      scopeMachines: e.target.value
                        .split(",")
                        .map((s) => s.trim())
                        .filter(Boolean),
                    })
                  }
                />
              )}
            </div>

            {/* Per-Model Allowed Runtimes (writes ChannelModel.edges directly!) */}
            <div className="field">
              <span className="field-label">模型清单与允许的 CLI Runtime（点选图标控制）</span>
              <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                {editing.models.map((m, idx) => (
                  <div key={m.canonical} className="model-edge-row">
                    <span style={{ display: "inline-flex", alignItems: "center", gap: 6, fontFamily: "var(--font-mono)", fontSize: 12 }}>
                      <BrandMark brand={inferBrand([m.canonical])} size={14} />
                      <span>{m.canonical}</span>
                    </span>
                    <div style={{ display: "flex", alignItems: "center", gap: 4 }}>
                      {PROTOCOL_RUNTIMES.map((pr) => {
                        const on = m.protocols.includes(pr.protocol);
                        return (
                          <button
                            key={pr.protocol}
                            type="button"
                            className={`quick-pick${on ? " active" : ""}`}
                            style={{ height: 24, padding: "0 7px", fontSize: 11 }}
                            onClick={() => toggleModelProtocol(idx, pr.protocol)}
                            title={pr.label}
                          >
                            <BrandMark brand={pr.brand} size={11} />
                            <span>{pr.runtime}</span>
                          </button>
                        );
                      })}
                      <button
                        type="button"
                        className="icon-mini-btn danger"
                        onClick={() =>
                          setEditing({ ...editing, models: editing.models.filter((_, i) => i !== idx) })
                        }
                      >
                        ×
                      </button>
                    </div>
                  </div>
                ))}

                <div style={{ display: "flex", gap: 6 }}>
                  <input
                    className="field-input mono"
                    style={{ height: 30 }}
                    placeholder="添加模型 ID（如 grok-4 / claude-opus-4-6）"
                    value={editing.newModelInput}
                    onChange={(e) => setEditing({ ...editing, newModelInput: e.target.value })}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        handleAddModel();
                      }
                    }}
                  />
                  <button type="button" className="btn sm" onClick={handleAddModel}>
                    + 添加
                  </button>
                </div>
              </div>
            </div>

            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <button type="button" className="btn quiet" onClick={() => setEditing(null)}>
                {d.cancel}
              </button>
              <button type="submit" className="btn primary" disabled={saving}>
                {saving ? d.saving : d.save}
              </button>
            </div>
          </form>
        </div>
      )}
    </div>
  );
}
