import React, { useEffect, useMemo, useState } from "react";
import {
  deletePool,
  resolvePool,
  rollbackPools,
  savePool,
  savePoolSlots,
  type ExecutionCatalog,
  type ExecutionPoolCandidate,
  type ExecutionPoolCatalogView,
  type ExecutionPoolConfig,
  type ExecutionPoolDefaultSlots,
  type ExecutionPoolKind,
  type ExecutionPoolMemberMode,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type MachineSummary,
} from "./api";
import type { Dict } from "./i18n";
import { IconChevron, IconPlay, IconPlus } from "./Icons";

interface Props {
  d: Dict;
  poolCatalog: ExecutionPoolCatalogView | null;
  execCatalog: ExecutionCatalog | null;
  machines: MachineSummary[];
  initialPoolId?: string | null;
  onReload: () => Promise<void>;
  onToast: (msg: string, isError?: boolean) => void;
}

interface DraftState {
  isNew: boolean;
  id: string;
  name: string;
  description: string;
  kind: ExecutionPoolKind;
  member_mode: ExecutionPoolMemberMode;
  machines: string[];
  channel: string;
  model: string;
  effort: string;
  runtime: string;
  launcher: string;
  speed: string;
  permission_mode: string;
  fallbacks: ExecutionPoolCandidate[];
  aliasesText: string;
  max_concurrent_tasks: number;
  materialized: boolean;
  source?: string;
  legacy_ref?: string;
}

function poolToDraft(p: ExecutionPoolView): DraftState {
  const cands = p.candidates && p.candidates.length > 0
    ? p.candidates
    : [{ spec: p.spec, launcher: p.launcher, speed: p.speed, permission_mode: p.permission_mode }];
  const c0 = cands[0] || {};
  return {
    isNew: false,
    id: p.id,
    name: p.name || p.id,
    description: p.description || "",
    kind: (p.kind || "node") as ExecutionPoolKind,
    member_mode: (p.member_mode || "auto_matching") as ExecutionPoolMemberMode,
    machines: p.machines ? [...p.machines] : [],
    channel: c0.spec?.channel || p.spec?.channel || "",
    model: c0.spec?.model || p.spec?.model || "",
    effort: c0.spec?.effort || p.spec?.effort || "",
    runtime: c0.spec?.runtime || p.spec?.runtime || "",
    launcher: c0.launcher || p.launcher || "",
    speed: c0.speed || p.speed || "",
    permission_mode: c0.permission_mode || p.permission_mode || "",
    fallbacks: cands.slice(1).map((c) => ({
      spec: { ...(c.spec || {}) },
      launcher: c.launcher || "",
      speed: c.speed || "",
      permission_mode: c.permission_mode || "",
    })),
    aliasesText: (p.aliases || []).join(", "),
    max_concurrent_tasks: p.max_concurrent_tasks || 0,
    materialized: p.materialized,
    source: p.source,
    legacy_ref: p.legacy_ref,
  };
}

function emptyDraft(execCatalog: ExecutionCatalog | null): DraftState {
  const firstCh = execCatalog?.channels?.[0];
  const firstModel = firstCh?.models?.[0]?.canonical || "";
  return {
    isNew: true,
    id: "",
    name: "",
    description: "",
    kind: "node",
    member_mode: "auto_matching",
    machines: [],
    channel: firstCh?.name || "",
    model: firstModel,
    effort: "",
    runtime: firstCh?.runtimes?.[0] || "",
    launcher: "",
    speed: "",
    permission_mode: "",
    fallbacks: [],
    aliasesText: "",
    max_concurrent_tasks: 0,
    materialized: false,
  };
}

export function PoolsView({ d, poolCatalog, execCatalog, machines, initialPoolId, onReload, onToast }: Props) {
  const pools = poolCatalog?.pools ?? [];
  const slots = poolCatalog?.default_slots ?? {};
  const rollbacks = poolCatalog?.rollbacks ?? [];

  const [filter, setFilter] = useState<"all" | "node" | "api">("all");
  const [selectedId, setSelectedId] = useState<string | null>(initialPoolId ?? null);
  const [draft, setDraft] = useState<DraftState | null>(null);
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [advOpen, setAdvOpen] = useState(false);
  const [resolving, setResolving] = useState(false);
  const [sticky, setSticky] = useState("");
  const [resolveRes, setResolveRes] = useState<ExecutionPoolResolveResult | null>(null);

  useEffect(() => {
    if (initialPoolId && pools.some((p) => p.id === initialPoolId)) {
      setSelectedId(initialPoolId);
    }
  }, [initialPoolId, pools]);

  useEffect(() => {
    if (draft?.isNew) return;
    if (pools.length === 0) {
      setSelectedId(null);
      setDraft(null);
      return;
    }
    const target = pools.find((p) => p.id === selectedId) ?? pools[0];
    if (target && (!draft || draft.id !== target.id || !dirty)) {
      setSelectedId(target.id);
      setDraft(poolToDraft(target));
      setDirty(false);
    }
  }, [pools, selectedId]);

  const filteredPools = useMemo(
    () => pools.filter((p) => filter === "all" || (p.kind || "node") === filter),
    [pools, filter],
  );

  const nodePools = useMemo(() => pools.filter((p) => (p.kind || "node") === "node"), [pools]);

  const allMachines = useMemo(() => {
    const map = new Map<string, { id: string; name: string; online: boolean }>();
    for (const m of machines) {
      map.set(m.id, { id: m.id, name: m.name || m.id, online: Boolean(m.online ?? m.reachable) });
    }
    for (const m of execCatalog?.machines ?? []) {
      const prev = map.get(m.machine);
      map.set(m.machine, {
        id: m.machine,
        name: prev?.name || m.name || m.machine,
        online: m.online,
      });
    }
    return Array.from(map.values()).sort((a, b) => a.id.localeCompare(b.id));
  }, [machines, execCatalog]);

  const channelOptions = execCatalog?.channels ?? [];
  const runtimeOptions = execCatalog?.runtimes ?? [];

  const activeChannelObj = useMemo(
    () => channelOptions.find((c) => c.name === draft?.channel),
    [channelOptions, draft?.channel],
  );

  const modelSuggestions = useMemo(() => {
    if (activeChannelObj?.models && activeChannelObj.models.length > 0) {
      return activeChannelObj.models;
    }
    const seen = new Set<string>();
    const list: Array<{ canonical: string; name?: string; efforts?: string[] }> = [];
    for (const ch of channelOptions) {
      for (const m of ch.models ?? []) {
        if (!seen.has(m.canonical)) {
          seen.add(m.canonical);
          list.push(m);
        }
      }
    }
    return list;
  }, [activeChannelObj, channelOptions]);

  const effortOptions = useMemo(() => {
    const m = modelSuggestions.find((x) => x.canonical === draft?.model);
    if (m?.efforts && m.efforts.length > 0) return m.efforts;
    const rt = runtimeOptions.find((r) => r.runtime === draft?.runtime);
    if (rt?.efforts && rt.efforts.length > 0) return rt.efforts;
    return ["low", "medium", "high", "max"];
  }, [modelSuggestions, runtimeOptions, draft?.model, draft?.runtime]);

  const updateDraft = (patch: Partial<DraftState>) => {
    setDraft((prev) => (prev ? { ...prev, ...patch } : prev));
    setDirty(true);
  };

  const handleSelectPool = (p: ExecutionPoolView) => {
    setSelectedId(p.id);
    setDraft(poolToDraft(p));
    setDirty(false);
    setResolveRes(null);
  };

  const handleCreateNew = () => {
    setSelectedId(null);
    setDraft(emptyDraft(execCatalog));
    setDirty(true);
    setResolveRes(null);
    setAdvOpen(false);
  };

  const handleSlotChange = async (key: keyof ExecutionPoolDefaultSlots, value: string) => {
    try {
      await savePoolSlots({
        chat: key === "chat" ? value : slots.chat || "",
        background: key === "background" ? value : slots.background || "",
        agent: key === "agent" ? value : slots.agent || "",
      });
      await onReload();
      onToast(d.slotSaved);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e), true);
    }
  };

  const handleSave = async () => {
    if (!draft) return;
    const id = draft.id.trim().toLowerCase();
    if (!id) {
      onToast("Pool ID is required (lowercase letters, digits, - or _)", true);
      return;
    }
    setSaving(true);
    try {
      const c0: ExecutionPoolCandidate = {
        spec: {
          runtime: draft.kind === "node" ? draft.runtime.trim() || undefined : undefined,
          channel: draft.channel.trim() || undefined,
          model: draft.model.trim() || undefined,
          effort: draft.effort.trim() || undefined,
        },
        launcher: draft.launcher.trim() || undefined,
        speed: draft.speed.trim() || undefined,
        permission_mode: draft.permission_mode.trim() || undefined,
      };
      const allCands = [c0, ...draft.fallbacks.filter((c) => c.launcher || c.spec?.channel || c.spec?.model || c.spec?.runtime)];
      const aliases = draft.aliasesText
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);

      const payload: ExecutionPoolConfig = {
        id,
        name: draft.name.trim() || id,
        description: draft.description.trim() || undefined,
        kind: draft.kind,
        member_mode: draft.kind === "node" ? draft.member_mode : undefined,
        machines: draft.kind === "node" && draft.member_mode === "explicit" ? draft.machines : undefined,
        spec: c0.spec,
        launcher: c0.launcher,
        speed: c0.speed,
        permission_mode: c0.permission_mode,
        candidates: allCands.length > 1 ? allCands : undefined,
        aliases: aliases.length > 0 ? aliases : undefined,
        max_concurrent_tasks: draft.kind === "node" ? Math.max(0, Number(draft.max_concurrent_tasks) || 0) : 0,
      };

      await savePool(payload, poolCatalog?.revision);
      setDirty(false);
      setSelectedId(id);
      await onReload();
      onToast(d.saved);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e), true);
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async () => {
    if (!draft || draft.isNew || !draft.materialized || poolCatalog === null) return;
    setSaving(true);
    try {
      await deletePool(draft.id, poolCatalog.revision);
      setDirty(false);
      setResolveRes(null);
      await onReload();
      onToast(draft.legacy_ref ? d.revertLegacy : d.delete);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e), true);
    } finally {
      setSaving(false);
    }
  };

  const handleRollback = async (rev: number) => {
    setSaving(true);
    try {
      await rollbackPools(rev);
      setDirty(false);
      await onReload();
      onToast(`Restored revision #${rev}`);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e), true);
    } finally {
      setSaving(false);
    }
  };

  const handleTestResolve = async () => {
    if (!draft || draft.isNew) return;
    setResolving(true);
    try {
      const res = await resolvePool({
        pool: draft.id,
        sticky_machine: sticky || undefined,
      });
      setResolveRes(res);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e), true);
    } finally {
      setResolving(false);
    }
  };

  const currentView = pools.find((p) => p.id === draft?.id);

  return (
    <div className="page-body">
      {/* Top 3 Default Pool Slots */}
      <div className="slots-strip">
        <div className="slot-card">
          <div className="slot-meta">
            <div className="slot-label">{d.slotChat}</div>
            <div className="slot-hint">{d.slotChatHint}</div>
          </div>
          <select
            className="slot-select"
            value={slots.chat || ""}
            onChange={(e) => handleSlotChange("chat", e.target.value)}
          >
            <option value="">{d.slotUnset}</option>
            {nodePools.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name || p.id}
              </option>
            ))}
          </select>
        </div>

        <div className="slot-card">
          <div className="slot-meta">
            <div className="slot-label">{d.slotBg}</div>
            <div className="slot-hint">{d.slotBgHint}</div>
          </div>
          <select
            className="slot-select"
            value={slots.background || ""}
            onChange={(e) => handleSlotChange("background", e.target.value)}
          >
            <option value="">{d.slotUnset}</option>
            {pools.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name || p.id} ({p.kind === "api" ? "API" : "Node"})
              </option>
            ))}
          </select>
        </div>

        <div className="slot-card">
          <div className="slot-meta">
            <div className="slot-label">{d.slotAgent}</div>
            <div className="slot-hint">{d.slotAgentHint}</div>
          </div>
          <select
            className="slot-select"
            value={slots.agent || ""}
            onChange={(e) => handleSlotChange("agent", e.target.value)}
          >
            <option value="">{d.slotUnset}</option>
            {nodePools.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name || p.id}
              </option>
            ))}
          </select>
        </div>
      </div>

      {/* Main Two-Column Pool Workbench */}
      <div className="pools-split">
        <aside className="pools-rail">
          <div className="rail-head">
            <div className="segmented">
              <button className={filter === "all" ? "active" : ""} onClick={() => setFilter("all")}>
                {d.all}
              </button>
              <button className={filter === "node" ? "active" : ""} onClick={() => setFilter("node")}>
                {d.nodeKind}
              </button>
              <button className={filter === "api" ? "active" : ""} onClick={() => setFilter("api")}>
                {d.apiKind}
              </button>
            </div>
            <button className="btn primary sm" onClick={handleCreateNew}>
              <IconPlus size={13} />
              <span>{d.newPool}</span>
            </button>
          </div>

          <div className="rail-list">
            {filteredPools.map((p) => {
              const isNode = (p.kind || "node") === "node";
              const isSaturated = isNode && (p.max_concurrent_tasks ?? 0) > 0 && p.available_slots === 0;
              const dotCls = !isNode ? "ai" : isSaturated ? "amber" : p.ready_machines.length > 0 ? "green" : "gray";
              const active = !draft?.isNew && selectedId === p.id;
              return (
                <button key={p.id} className={`pool-row${active ? " active" : ""}`} onClick={() => handleSelectPool(p)}>
                  <div className="pool-row-top">
                    <span className={`dot ${dotCls}`} />
                    <span className="pool-row-name">{p.name || p.id}</span>
                    {!p.materialized && (
                      <span className="pill" style={{ marginLeft: "auto", fontSize: 10 }}>
                        {p.source === "legacy_purpose" ? "API" : "Legacy"}
                      </span>
                    )}
                    {isNode && (p.max_concurrent_tasks ?? 0) > 0 && (
                      <span className="pill mono" style={{ marginLeft: p.materialized ? "auto" : 4 }}>
                        {p.active_tasks}/{p.max_concurrent_tasks}
                      </span>
                    )}
                  </div>
                  <div className="pool-row-sub">
                    <code>{p.spec?.model || p.launcher || p.id}</code>
                    <span>
                      {isNode ? `${p.ready_machines.length} ${d.readyCount}` : p.spec?.channel || "API"}
                    </span>
                  </div>
                </button>
              );
            })}
          </div>
        </aside>

        {/* Right Inline Editor */}
        <section className="pool-editor">
          {!draft ? (
            <div className="empty-state" style={{ marginTop: 40 }}>
              <strong>{d.poolsCount}</strong>
              <button className="btn primary" onClick={handleCreateNew}>
                <IconPlus size={14} />
                {d.newPool}
              </button>
            </div>
          ) : (
            <>
              <div className="editor-header">
                <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                  <input
                    className="editor-title-input"
                    value={draft.name}
                    placeholder={draft.isNew ? d.createNewTitle : draft.id}
                    onChange={(e) => updateDraft({ name: e.target.value })}
                  />
                  <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                    {!draft.isNew ? (
                      <span className="pill mono">{draft.id}</span>
                    ) : (
                      <input
                        className="field-input mono"
                        style={{ width: 200, height: 26, fontSize: 12 }}
                        placeholder="pool-id (e.g. coding-fast)"
                        value={draft.id}
                        onChange={(e) => updateDraft({ id: e.target.value.toLowerCase().replace(/[^a-z0-9_-]/g, "") })}
                      />
                    )}
                    <span className={`pill ${draft.materialized ? "green" : "amber"}`}>
                      {draft.materialized
                        ? d.explicitBadge
                        : draft.source === "legacy_purpose"
                          ? d.legacyPurposeBadge
                          : d.legacyTierBadge}
                    </span>
                    {currentView && draft.kind === "node" && (
                      <span className="pill">
                        {currentView.ready_machines.length} {d.readyCount}
                      </span>
                    )}
                  </div>
                </div>

                <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                  {!draft.isNew && (
                    <button className="btn" onClick={handleTestResolve} disabled={resolving}>
                      <IconPlay size={13} />
                      {resolving ? d.testing : d.testResolve}
                    </button>
                  )}
                  {draft.isNew && pools.length > 0 && (
                    <button className="btn quiet" onClick={() => handleSelectPool(pools[0])}>
                      {d.cancel}
                    </button>
                  )}
                  {!draft.isNew && draft.materialized && (
                    <button className="btn danger" onClick={handleDelete} disabled={saving}>
                      {draft.legacy_ref ? d.revertLegacy : d.delete}
                    </button>
                  )}
                  <button className="btn accent" onClick={handleSave} disabled={saving || (!dirty && !draft.isNew && draft.materialized)}>
                    {saving ? d.saving : draft.isNew ? d.createBtn : d.save}
                  </button>
                </div>
              </div>

              {/* Test Resolve Result Banner */}
              {resolveRes && (
                <div className={`resolve-banner ${resolveRes.verdict.level === "blocked" ? "blocked" : "ok"}`}>
                  <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 10 }}>
                    <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                      <strong style={{ fontSize: 12.5 }}>{d.resolveResult}</strong>
                      <span
                        className={`pill ${
                          resolveRes.verdict.level === "allowed"
                            ? "green"
                            : resolveRes.verdict.level === "notice"
                              ? "amber"
                              : "red"
                        }`}
                      >
                        {resolveRes.verdict.level}
                      </span>
                      <span className="pill mono">{resolveRes.reason}</span>
                      {resolveRes.saturated && <span className="pill red">saturated</span>}
                    </div>
                    <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                      <select
                        className="slot-select"
                        style={{ width: 140 }}
                        value={sticky}
                        onChange={(e) => setSticky(e.target.value)}
                      >
                        <option value="">{d.stickyMachine}</option>
                        {allMachines.map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.name}
                          </option>
                        ))}
                      </select>
                      <button className="btn sm" onClick={handleTestResolve} disabled={resolving}>
                        {d.testResolve}
                      </button>
                    </div>
                  </div>
                  <div style={{ display: "flex", gap: 16, flexWrap: "wrap", fontSize: 12.5, color: "var(--ink-2)" }}>
                    {resolveRes.machine && (
                      <span>
                        {d.machine}: <strong style={{ color: "var(--ink)" }}>{resolveRes.machine}</strong>
                      </span>
                    )}
                    {resolveRes.launcher && (
                      <span>
                        Launcher: <code style={{ fontFamily: "var(--font-mono)" }}>{resolveRes.launcher}</code>
                      </span>
                    )}
                    {resolveRes.spec.model && (
                      <span>
                        Model: <code style={{ fontFamily: "var(--font-mono)" }}>{resolveRes.spec.model}</code>
                      </span>
                    )}
                    {resolveRes.spec.effort && (
                      <span>
                        Effort: <strong>{resolveRes.spec.effort}</strong>
                      </span>
                    )}
                  </div>
                  {resolveRes.verdict.reasons && resolveRes.verdict.reasons.length > 0 && (
                    <div style={{ fontSize: 12, color: "var(--red)" }}>
                      {resolveRes.verdict.reasons.map((r, i) => (
                        <div key={i}>{r.text}</div>
                      ))}
                    </div>
                  )}
                </div>
              )}

              {/* Primary Card: Kind + Model & Channel */}
              <div className="section-card">
                <div className="section-title">
                  <span>{d.modelAndChannel}</span>
                  <div className="segmented">
                    <button
                      className={draft.kind === "node" ? "active" : ""}
                      onClick={() => updateDraft({ kind: "node" })}
                    >
                      {d.nodeKind}
                    </button>
                    <button
                      className={draft.kind === "api" ? "active" : ""}
                      onClick={() => updateDraft({ kind: "api" })}
                    >
                      {d.apiKind}
                    </button>
                  </div>
                </div>

                <div className="form-grid-3">
                  <label className="field">
                    <span className="field-label">{d.channel}</span>
                    <select
                      className="field-select"
                      value={draft.channel}
                      onChange={(e) => {
                        const chName = e.target.value;
                        const ch = channelOptions.find((c) => c.name === chName);
                        const nextModel = ch?.models?.some((m) => m.canonical === draft.model)
                          ? draft.model
                          : ch?.models?.[0]?.canonical || draft.model;
                        const nextRuntime =
                          draft.kind === "node" && ch?.runtimes?.length && !ch.runtimes.includes(draft.runtime)
                            ? ch.runtimes[0]
                            : draft.runtime;
                        updateDraft({ channel: chName, model: nextModel, runtime: nextRuntime });
                      }}
                    >
                      <option value="">{d.autoOption}</option>
                      {channelOptions.map((ch) => (
                        <option key={ch.name} value={ch.name}>
                          {ch.display_name || ch.name} ({ch.kind})
                        </option>
                      ))}
                      {draft.channel && !channelOptions.some((c) => c.name === draft.channel) && (
                        <option value={draft.channel}>{draft.channel}</option>
                      )}
                    </select>
                  </label>

                  <label className="field">
                    <span className="field-label">{d.model}</span>
                    <input
                      className="field-input mono"
                      list="core-pool-models"
                      value={draft.model}
                      placeholder="e.g. claude-opus-4-6"
                      onChange={(e) => updateDraft({ model: e.target.value })}
                    />
                    <datalist id="core-pool-models">
                      {modelSuggestions.map((m) => (
                        <option key={m.canonical} value={m.canonical}>
                          {m.name || m.canonical}
                        </option>
                      ))}
                    </datalist>
                  </label>

                  <label className="field">
                    <span className="field-label">{d.effort}</span>
                    <select
                      className="field-select"
                      value={draft.effort}
                      onChange={(e) => updateDraft({ effort: e.target.value })}
                    >
                      <option value="">{d.autoOption}</option>
                      {effortOptions.map((ef) => (
                        <option key={ef} value={ef}>
                          {ef}
                        </option>
                      ))}
                    </select>
                  </label>
                </div>

                {draft.kind === "node" && (
                  <div className="form-grid" style={{ paddingTop: 2 }}>
                    <label className="field">
                      <span className="field-label">{d.runtime}</span>
                      <select
                        className="field-select"
                        value={draft.runtime}
                        onChange={(e) => updateDraft({ runtime: e.target.value })}
                      >
                        <option value="">{d.runtimeAuto}</option>
                        {runtimeOptions.map((r) => (
                          <option key={r.runtime} value={r.runtime}>
                            {r.runtime}
                          </option>
                        ))}
                        {draft.runtime && !runtimeOptions.some((r) => r.runtime === draft.runtime) && (
                          <option value={draft.runtime}>{draft.runtime}</option>
                        )}
                      </select>
                    </label>

                    <label className="field">
                      <span className="field-label">{d.launcher}</span>
                      <input
                        className="field-input mono"
                        value={draft.launcher}
                        placeholder={d.autoOption}
                        onChange={(e) => updateDraft({ launcher: e.target.value })}
                      />
                    </label>
                  </div>
                )}
              </div>

              {/* Machines & Concurrency (Node pools only) */}
              {draft.kind === "node" && (
                <div className="section-card">
                  <div className="section-title">
                    <span>{d.machinesScope}</span>
                    <div className="segmented">
                      <button
                        className={draft.member_mode === "auto_matching" ? "active" : ""}
                        onClick={() => updateDraft({ member_mode: "auto_matching" })}
                      >
                        {d.autoMatching}
                      </button>
                      <button
                        className={draft.member_mode === "explicit" ? "active" : ""}
                        onClick={() => updateDraft({ member_mode: "explicit" })}
                      >
                        {d.explicitMachines}
                      </button>
                    </div>
                  </div>

                  {draft.member_mode === "explicit" ? (
                    allMachines.length === 0 ? (
                      <div style={{ fontSize: 12.5, color: "var(--ink-3)" }}>{d.noMachinesHint}</div>
                    ) : (
                      <div className="chip-grid">
                        {allMachines.map((m) => {
                          const selected = draft.machines.includes(m.id);
                          return (
                            <button
                              key={m.id}
                              type="button"
                              className={`chip${selected ? " selected" : ""}`}
                              onClick={() => {
                                const next = selected
                                  ? draft.machines.filter((x) => x !== m.id)
                                  : [...draft.machines, m.id];
                                updateDraft({ machines: next });
                              }}
                            >
                              <span className={`dot ${m.online ? "green" : "gray"}`} />
                              <span>{m.name}</span>
                            </button>
                          );
                        })}
                      </div>
                    )
                  ) : (
                    <div style={{ fontSize: 12.5, color: "var(--ink-3)" }}>
                      {allMachines.length === 0
                        ? d.noMachinesHint
                        : `${currentView?.ready_machines.length ?? 0} / ${allMachines.length} ${d.readyCount}`}
                    </div>
                  )}

                  <div
                    style={{
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: 12,
                      paddingTop: 12,
                      borderTop: "1px solid var(--line)",
                      flexWrap: "wrap",
                    }}
                  >
                    <div>
                      <div style={{ fontSize: 12.5, fontWeight: 600 }}>{d.concurrency}</div>
                      <div style={{ fontSize: 11.5, color: "var(--ink-3)" }}>{d.concurrencyHint}</div>
                    </div>
                    <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                      {[0, 1, 2, 4, 8].map((n) => (
                        <button
                          key={n}
                          type="button"
                          className={`btn sm${draft.max_concurrent_tasks === n ? " primary" : ""}`}
                          onClick={() => updateDraft({ max_concurrent_tasks: n })}
                        >
                          {n === 0 ? d.unlimited : n}
                        </button>
                      ))}
                      <input
                        type="number"
                        min={0}
                        max={1000}
                        className="field-input mono"
                        style={{ width: 72, height: 26, textAlign: "center" }}
                        value={draft.max_concurrent_tasks}
                        onChange={(e) => updateDraft({ max_concurrent_tasks: Math.max(0, Number(e.target.value) || 0) })}
                      />
                    </div>
                  </div>
                </div>
              )}

              {/* Collapsible Advanced Drawer */}
              <div className="section-card">
                <button type="button" className="drawer-toggle" onClick={() => setAdvOpen((o) => !o)}>
                  <span>{d.advancedDrawer}</span>
                  <IconChevron open={advOpen} />
                </button>

                {advOpen && (
                  <div style={{ display: "flex", flexDirection: "column", gap: 14, paddingTop: 4 }}>
                    <div className="form-grid">
                      <label className="field">
                        <span className="field-label">{d.description}</span>
                        <input
                          className="field-input"
                          value={draft.description}
                          onChange={(e) => updateDraft({ description: e.target.value })}
                        />
                      </label>
                      <label className="field">
                        <span className="field-label">{d.aliases}</span>
                        <input
                          className="field-input mono"
                          value={draft.aliasesText}
                          placeholder="strong, fast"
                          onChange={(e) => updateDraft({ aliasesText: e.target.value })}
                        />
                      </label>
                    </div>

                    {draft.kind === "node" && (
                      <div className="form-grid">
                        <label className="field">
                          <span className="field-label">{d.speed}</span>
                          <select
                            className="field-select"
                            value={draft.speed}
                            onChange={(e) => updateDraft({ speed: e.target.value })}
                          >
                            <option value="">{d.autoOption}</option>
                            <option value="standard">standard</option>
                            <option value="fast">fast</option>
                            <option value="ultrafast">ultrafast</option>
                          </select>
                        </label>
                        <label className="field">
                          <span className="field-label">{d.permission}</span>
                          <input
                            className="field-input mono"
                            value={draft.permission_mode}
                            placeholder="default / acceptEdits / bypassPermissions"
                            onChange={(e) => updateDraft({ permission_mode: e.target.value })}
                          />
                        </label>
                      </div>
                    )}

                    {/* Fallback Candidates */}
                    <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
                        <span className="field-label">{d.fallbackCandidates}</span>
                        <button
                          type="button"
                          className="btn sm"
                          onClick={() =>
                            updateDraft({
                              fallbacks: [...draft.fallbacks, { spec: { channel: draft.channel, model: "" } }],
                            })
                          }
                        >
                          <IconPlus size={12} />
                          {d.addCandidate}
                        </button>
                      </div>
                      {draft.fallbacks.map((fb, idx) => (
                        <div key={idx} className="form-grid-3" style={{ alignItems: "end" }}>
                          <input
                            className="field-input mono"
                            placeholder="channel"
                            value={fb.spec?.channel || ""}
                            onChange={(e) => {
                              const next = [...draft.fallbacks];
                              next[idx] = { ...fb, spec: { ...(fb.spec || {}), channel: e.target.value } };
                              updateDraft({ fallbacks: next });
                            }}
                          />
                          <input
                            className="field-input mono"
                            placeholder="model"
                            value={fb.spec?.model || ""}
                            onChange={(e) => {
                              const next = [...draft.fallbacks];
                              next[idx] = { ...fb, spec: { ...(fb.spec || {}), model: e.target.value } };
                              updateDraft({ fallbacks: next });
                            }}
                          />
                          <div style={{ display: "flex", gap: 6 }}>
                            <input
                              className="field-input mono"
                              placeholder="runtime / launcher"
                              value={fb.launcher || fb.spec?.runtime || ""}
                              onChange={(e) => {
                                const next = [...draft.fallbacks];
                                next[idx] = { ...fb, launcher: e.target.value };
                                updateDraft({ fallbacks: next });
                              }}
                            />
                            <button
                              type="button"
                              className="btn sm danger"
                              onClick={() => updateDraft({ fallbacks: draft.fallbacks.filter((_, i) => i !== idx) })}
                            >
                              {d.remove}
                            </button>
                          </div>
                        </div>
                      ))}
                    </div>

                    {/* Rollback History */}
                    <div style={{ borderTop: "1px solid var(--line)", paddingTop: 12 }}>
                      <div className="field-label" style={{ marginBottom: 8 }}>
                        {d.rollbackTitle}
                      </div>
                      {rollbacks.length === 0 ? (
                        <div style={{ fontSize: 12, color: "var(--ink-3)" }}>{d.noRollbacks}</div>
                      ) : (
                        <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                          {rollbacks.slice(0, 5).map((rb) => (
                            <div
                              key={rb.revision}
                              style={{
                                display: "flex",
                                alignItems: "center",
                                justifyContent: "space-between",
                                fontSize: 12,
                                padding: "6px 10px",
                                borderRadius: 8,
                                background: "var(--inset)",
                              }}
                            >
                              <span>
                                <strong>#{rb.revision}</strong> · {rb.action} {rb.pool || ""} ·{" "}
                                <span style={{ color: "var(--ink-3)" }}>{new Date(rb.at).toLocaleString()}</span>
                              </span>
                              <button
                                type="button"
                                className="btn sm"
                                disabled={saving}
                                onClick={() => handleRollback(rb.revision)}
                              >
                                {d.rollbackBtn}
                              </button>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  </div>
                )}
              </div>
            </>
          )}
        </section>
      </div>
    </div>
  );
}
