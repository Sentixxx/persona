import React, { useEffect, useMemo, useState } from "react";
import {
  deletePool,
  isNativeChannel,
  nativeRuntimeOf,
  resolvePool,
  rollbackPools,
  savePool,
  savePoolSlots,
  type ExecutionCatalog,
  type ExecutionPoolCandidate,
  type ExecutionPoolCatalogView,
  type ExecutionPoolConfig,
  type ExecutionPoolDefaultSlots,
  type ExecutionPoolMemberMode,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type MachineSummary,
} from "./api";
import { BrandMark, inferBrand, type BrandId } from "./BrandMark";
import type { Dict } from "./i18n";
import { IconBolt, IconChevron, IconGlobe, IconLaptop, IconPlay, IconPlus } from "./Icons";

type AccessMode = "local" | "gateway" | "api";

interface Props {
  d: Dict;
  poolCatalog: ExecutionPoolCatalogView | null;
  execCatalog: ExecutionCatalog | null;
  machines: MachineSummary[];
  initialPoolId?: string | null;
  onReload: () => Promise<void>;
  onToast: (msg: string, isError?: boolean) => void;
  onOpenProviders: () => void;
}

interface DraftState {
  isNew: boolean;
  id: string;
  name: string;
  description: string;
  mode: AccessMode;
  member_mode: ExecutionPoolMemberMode;
  machines: string[];
  cliTool: string;
  provider: string;
  model: string;
  effort: string;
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

const CLI_TOOLS: Array<{ id: string; label: string; brand: BrandId }> = [
  { id: "claude", label: "Claude Code", brand: "claude" },
  { id: "codex", label: "Codex", brand: "codex" },
  { id: "agy", label: "Antigravity", brand: "agy" },
  { id: "grok", label: "Grok", brand: "grok" },
];

function detectAccessMode(p: ExecutionPoolView): AccessMode {
  if (p.kind === "api") return "api";
  const ch = p.spec?.channel || p.candidates?.[0]?.spec?.channel || "";
  if (isNativeChannel(ch)) return "local";
  if (!ch && p.launcher && ["claude", "codex", "agy", "grok"].includes(p.launcher)) return "local";
  return "gateway";
}

function poolBrand(p: ExecutionPoolView): BrandId | null {
  return inferBrand([p.spec?.model, p.spec?.runtime, p.launcher, p.spec?.channel, p.name, p.id]);
}

function poolToDraft(p: ExecutionPoolView): DraftState {
  const cands =
    p.candidates && p.candidates.length > 0
      ? p.candidates
      : [{ spec: p.spec, launcher: p.launcher, speed: p.speed, permission_mode: p.permission_mode }];
  const c0 = cands[0] || {};
  const mode = detectAccessMode(p);
  const rawChannel = c0.spec?.channel || p.spec?.channel || "";
  const cliTool =
    nativeRuntimeOf(rawChannel) ||
    c0.spec?.runtime ||
    p.spec?.runtime ||
    (mode === "local" ? c0.launcher || p.launcher || "claude" : "claude");

  return {
    isNew: false,
    id: p.id,
    name: p.name || p.id,
    description: p.description || "",
    mode,
    member_mode: (p.member_mode || "auto_matching") as ExecutionPoolMemberMode,
    machines: p.machines ? [...p.machines] : [],
    cliTool,
    provider: isNativeChannel(rawChannel) ? "" : rawChannel,
    model: c0.spec?.model || p.spec?.model || "",
    effort: c0.spec?.effort || p.spec?.effort || "",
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
  const managed = (execCatalog?.channels ?? []).filter((c) => c.kind === "managed");
  return {
    isNew: true,
    id: "",
    name: "",
    description: "",
    mode: "local",
    member_mode: "auto_matching",
    machines: [],
    cliTool: "claude",
    provider: managed[0]?.name || "",
    model: "claude-sonnet-4-6",
    effort: "high",
    launcher: "",
    speed: "",
    permission_mode: "",
    fallbacks: [],
    aliasesText: "",
    max_concurrent_tasks: 0,
    materialized: false,
  };
}

export function PoolsView({
  d,
  poolCatalog,
  execCatalog,
  machines,
  initialPoolId,
  onReload,
  onToast,
  onOpenProviders,
}: Props) {
  const pools = poolCatalog?.pools ?? [];
  const slots = poolCatalog?.default_slots ?? {};
  const rollbacks = poolCatalog?.rollbacks ?? [];

  const [filter, setFilter] = useState<"all" | AccessMode>("all");
  const [selectedId, setSelectedId] = useState<string | null>(initialPoolId ?? null);
  const [draft, setDraft] = useState<DraftState | null>(null);
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [advOpen, setAdvOpen] = useState(false);
  const [resolving, setResolving] = useState(false);
  const [preferredMachine, setPreferredMachine] = useState("");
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
    () => pools.filter((p) => filter === "all" || detectAccessMode(p) === filter),
    [pools, filter],
  );

  const nodePools = useMemo(() => pools.filter((p) => (p.kind || "node") === "node"), [pools]);

  const managedProviders = useMemo(
    () => (execCatalog?.channels ?? []).filter((c) => c.kind === "managed"),
    [execCatalog],
  );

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

  const activeProviderObj = useMemo(
    () => managedProviders.find((c) => c.name === draft?.provider),
    [managedProviders, draft?.provider],
  );

  const modelSuggestions = useMemo(() => {
    if (draft?.mode === "local") {
      if (draft.cliTool === "claude") return ["claude-opus-4-6", "claude-sonnet-4-6", "claude-haiku-4-5"];
      if (draft.cliTool === "codex") return ["gpt-5.4", "gpt-5.3-codex", "o4-mini"];
      if (draft.cliTool === "agy") return ["gemini-2.5-pro", "gemini-2.5-flash"];
      if (draft.cliTool === "grok") return ["grok-4", "grok-3"];
      return [];
    }
    if (activeProviderObj?.models && activeProviderObj.models.length > 0) {
      return activeProviderObj.models.map((m) => m.canonical);
    }
    const seen = new Set<string>();
    const list: string[] = [];
    for (const ch of managedProviders) {
      for (const m of ch.models ?? []) {
        if (!seen.has(m.canonical)) {
          seen.add(m.canonical);
          list.push(m.canonical);
        }
      }
    }
    return list;
  }, [draft?.mode, draft?.cliTool, activeProviderObj, managedProviders]);

  const updateDraft = (patch: Partial<DraftState>) => {
    setDraft((prev) => (prev ? { ...prev, ...patch } : prev));
    setDirty(true);
  };

  const handleModeSwitch = (nextMode: AccessMode) => {
    if (!draft || draft.mode === nextMode) return;
    if (nextMode === "local") {
      updateDraft({ mode: "local", cliTool: draft.cliTool || "claude", launcher: "" });
    } else if (nextMode === "gateway") {
      const prov = draft.provider || managedProviders[0]?.name || "";
      const provObj = managedProviders.find((c) => c.name === prov);
      updateDraft({
        mode: "gateway",
        provider: prov,
        cliTool: provObj?.runtimes?.[0] || draft.cliTool || "claude",
        model: draft.model || provObj?.models?.[0]?.canonical || "",
        launcher: "",
      });
    } else {
      const prov = draft.provider || managedProviders[0]?.name || "";
      const provObj = managedProviders.find((c) => c.name === prov);
      updateDraft({
        mode: "api",
        provider: prov,
        model: draft.model || provObj?.models?.[0]?.canonical || "",
        launcher: "",
      });
    }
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
      onToast("请填写能力池 ID（小写字母、数字、- 或 _）", true);
      return;
    }
    setSaving(true);
    try {
      const isApi = draft.mode === "api";
      const channel =
        draft.mode === "local" ? `native:${draft.cliTool || "claude"}` : draft.provider.trim();
      const runtime = isApi ? undefined : draft.cliTool.trim() || undefined;
      const launcher =
        draft.mode === "local"
          ? draft.launcher.trim() || draft.cliTool || "claude"
          : draft.launcher.trim() || undefined;

      const c0: ExecutionPoolCandidate = {
        spec: {
          runtime,
          channel: channel || undefined,
          model: draft.model.trim() || undefined,
          effort: draft.effort.trim() || undefined,
        },
        launcher,
        speed: draft.speed.trim() || undefined,
        permission_mode: draft.permission_mode.trim() || undefined,
      };
      const allCands = [
        c0,
        ...draft.fallbacks.filter((c) => c.launcher || c.spec?.channel || c.spec?.model || c.spec?.runtime),
      ];
      const aliases = draft.aliasesText
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);

      const payload: ExecutionPoolConfig = {
        id,
        name: draft.name.trim() || id,
        description: draft.description.trim() || undefined,
        kind: isApi ? "api" : "node",
        member_mode: isApi ? undefined : draft.member_mode,
        machines: !isApi && draft.member_mode === "explicit" ? draft.machines : undefined,
        spec: c0.spec,
        launcher: c0.launcher,
        speed: c0.speed,
        permission_mode: c0.permission_mode,
        candidates: allCands.length > 1 ? allCands : undefined,
        aliases: aliases.length > 0 ? aliases : undefined,
        max_concurrent_tasks: isApi ? 0 : Math.max(0, Number(draft.max_concurrent_tasks) || 0),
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
      onToast(`已恢复到版本 #${rev}`);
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
        sticky_machine: preferredMachine || undefined,
      });
      setResolveRes(res);
    } catch (e) {
      onToast(e instanceof Error ? e.message : String(e), true);
    } finally {
      setResolving(false);
    }
  };

  const currentView = pools.find((p) => p.id === draft?.id);
  const draftBrand = draft
    ? inferBrand([draft.model, draft.mode !== "api" ? draft.cliTool : "", draft.provider, draft.name, draft.id])
    : null;

  const modeHint =
    draft?.mode === "local"
      ? d.modeLocalDesc
      : draft?.mode === "gateway"
        ? d.modeGatewayDesc
        : d.modeApiDesc;

  const effortChoices = [
    { id: "", label: d.effortAuto },
    { id: "low", label: d.effortLow },
    { id: "medium", label: d.effortMedium },
    { id: "high", label: d.effortHigh },
    { id: "max", label: d.effortMax },
  ];

  const slotBrand = (poolId?: string) => {
    const p = pools.find((x) => x.id === poolId);
    return p ? poolBrand(p) : null;
  };

  return (
    <div className="page-body">
      {/* Whisper-quiet Default Scenes Strip */}
      <div className="scenes-bar">
        <div className="scene-slot">
          <span>{d.slotChat}</span>
          <BrandMark brand={slotBrand(slots.chat)} size={13} />
          <select
            className="inline-select"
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

        <span style={{ color: "var(--line-strong)" }}>·</span>

        <div className="scene-slot">
          <span>{d.slotBg}</span>
          <BrandMark brand={slotBrand(slots.background)} size={13} />
          <select
            className="inline-select"
            value={slots.background || ""}
            onChange={(e) => handleSlotChange("background", e.target.value)}
          >
            <option value="">{d.slotUnset}</option>
            {pools.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name || p.id}
              </option>
            ))}
          </select>
        </div>

        <span style={{ color: "var(--line-strong)" }}>·</span>

        <div className="scene-slot">
          <span>{d.slotAgent}</span>
          <BrandMark brand={slotBrand(slots.agent)} size={13} />
          <select
            className="inline-select"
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

      {/* Flat Two-Column Master-Detail */}
      <div className="pools-split">
        <aside className="pools-rail">
          <div className="rail-head">
            <div className="rail-head-top">
              <span style={{ fontSize: 12, fontWeight: 560, color: "var(--ink-2)" }}>
                {pools.length} {d.poolsCount}
              </span>
              <button className="btn primary sm" onClick={handleCreateNew}>
                <IconPlus size={12} />
                <span>{d.newPool}</span>
              </button>
            </div>
            <div className="filter-tabs">
              {(
                [
                  ["all", d.all],
                  ["local", d.filterLocal],
                  ["gateway", d.filterGateway],
                  ["api", d.filterApi],
                ] as const
              ).map(([k, label]) => (
                <button
                  key={k}
                  className={`filter-tab${filter === k ? " active" : ""}`}
                  onClick={() => setFilter(k)}
                >
                  {label}
                </button>
              ))}
            </div>
          </div>

          <div className="rail-list">
            {filteredPools.map((p) => {
              const mode = detectAccessMode(p);
              const isSaturated = mode !== "api" && (p.max_concurrent_tasks ?? 0) > 0 && p.available_slots === 0;
              const dotCls =
                mode === "api" ? "violet" : isSaturated ? "amber" : p.ready_machines.length > 0 ? "green" : "ring";
              const active = !draft?.isNew && selectedId === p.id;
              const modeWord = mode === "local" ? d.filterLocal : mode === "api" ? d.filterApi : p.spec?.channel || d.filterGateway;
              return (
                <button key={p.id} className={`pool-row${active ? " active" : ""}`} onClick={() => handleSelectPool(p)}>
                  <BrandMark brand={poolBrand(p)} size={16} tile tileSize={30} />
                  <div className="pool-row-body">
                    <div className="pool-row-name">{p.name || p.id}</div>
                    <div className="pool-row-sub">
                      {modeWord} · {p.spec?.model || p.launcher || p.id}
                    </div>
                  </div>
                  <div className="pool-row-right">
                    {mode !== "api" && (p.max_concurrent_tasks ?? 0) > 0 && (
                      <span>
                        {p.active_tasks}/{p.max_concurrent_tasks}
                      </span>
                    )}
                    <span className={`status-dot ${dotCls}`} />
                  </div>
                </button>
              );
            })}
          </div>
        </aside>

        {/* Right Flat Detail Sheet */}
        <section className="detail-scroll">
          <div className="detail-inner">
            {!draft ? (
              <div className="empty-box" style={{ marginTop: 32 }}>
                <strong style={{ fontSize: 14.5, color: "var(--ink)" }}>{d.newPool}</strong>
                <button className="btn primary" onClick={handleCreateNew}>
                  <IconPlus size={14} />
                  {d.newPool}
                </button>
              </div>
            ) : (
              <>
                {/* Hero Header */}
                <div className="detail-hero">
                  <div className="detail-hero-left">
                    <BrandMark brand={draftBrand} size={22} tile tileSize={42} />
                    <div style={{ display: "flex", flexDirection: "column", gap: 3, minWidth: 0 }}>
                      <input
                        className="detail-title-input"
                        value={draft.name}
                        placeholder={draft.isNew ? d.createNewTitle : draft.id}
                        onChange={(e) => updateDraft({ name: e.target.value })}
                      />
                      <div style={{ display: "flex", alignItems: "center", gap: 7, flexWrap: "wrap" }}>
                        {!draft.isNew ? (
                          <span style={{ fontFamily: "var(--font-mono)", fontSize: 11.5, color: "var(--ink-3)" }}>
                            {draft.id}
                          </span>
                        ) : (
                          <input
                            className="field-input mono"
                            style={{ width: 196, height: 26, fontSize: 12 }}
                            placeholder="pool-id（如 claude-local）"
                            value={draft.id}
                            onChange={(e) =>
                              updateDraft({ id: e.target.value.toLowerCase().replace(/[^a-z0-9_-]/g, "") })
                            }
                          />
                        )}
                        <span className={`pill ${draft.materialized ? "" : "amber"}`}>
                          {draft.materialized ? d.badgeSaved : d.badgeLegacy}
                        </span>
                        {dirty && <span className="pill amber">{d.unsaved}</span>}
                      </div>
                    </div>
                  </div>

                  <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                    {!draft.isNew && (
                      <button className="btn sm" onClick={handleTestResolve} disabled={resolving}>
                        <IconPlay size={12} />
                        {resolving ? d.testing : d.testDispatch}
                      </button>
                    )}
                    {draft.isNew && pools.length > 0 && (
                      <button className="btn quiet sm" onClick={() => handleSelectPool(pools[0])}>
                        {d.cancel}
                      </button>
                    )}
                    {!draft.isNew && draft.materialized && (
                      <button className="btn danger sm" onClick={handleDelete} disabled={saving}>
                        {draft.legacy_ref ? d.revertLegacy : d.delete}
                      </button>
                    )}
                    <button
                      className="btn primary sm"
                      onClick={handleSave}
                      disabled={saving || (!dirty && !draft.isNew && draft.materialized)}
                    >
                      {saving ? d.saving : draft.isNew ? d.createBtn : d.save}
                    </button>
                  </div>
                </div>

                {/* Inline Test Dispatch Result */}
                {resolveRes && (
                  <div className={`resolve-strip${resolveRes.verdict.level === "blocked" ? " blocked" : ""}`}>
                    <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 10, flexWrap: "wrap" }}>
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
                          {resolveRes.verdict.level === "allowed"
                            ? "可用"
                            : resolveRes.verdict.level === "notice"
                              ? "可用（有提示）"
                              : "暂无就绪节点"}
                        </span>
                        {resolveRes.saturated && <span className="pill red">已达并发上限</span>}
                      </div>
                      {allMachines.length > 0 && (
                        <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                          <select
                            className="inline-select"
                            value={preferredMachine}
                            onChange={(e) => setPreferredMachine(e.target.value)}
                          >
                            <option value="">{d.preferredMachine}</option>
                            {allMachines.map((m) => (
                              <option key={m.id} value={m.id}>
                                {m.name}
                              </option>
                            ))}
                          </select>
                          <button className="btn sm" onClick={handleTestResolve} disabled={resolving}>
                            {d.testDispatch}
                          </button>
                        </div>
                      )}
                    </div>
                    <div style={{ display: "flex", gap: 18, flexWrap: "wrap", fontSize: 12, color: "var(--ink-2)" }}>
                      {resolveRes.machine && (
                        <span>
                          {d.targetMachine}：<strong style={{ color: "var(--ink)" }}>{resolveRes.machine}</strong>
                        </span>
                      )}
                      {resolveRes.spec.model && (
                        <span>
                          {d.targetModel}：<code style={{ fontFamily: "var(--font-mono)" }}>{resolveRes.spec.model}</code>
                        </span>
                      )}
                      {resolveRes.spec.channel && (
                        <span>
                          {d.targetWay}：
                          <strong style={{ color: "var(--ink)" }}>
                            {isNativeChannel(resolveRes.spec.channel)
                              ? `${d.badgeLocal} (${nativeRuntimeOf(resolveRes.spec.channel)})`
                              : resolveRes.spec.channel}
                          </strong>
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

                {/* Row 1: Access Mode */}
                <div className="prop-row">
                  <div className="prop-label">
                    <div className="prop-label-title">{d.modeSection}</div>
                    <div className="prop-label-desc">{modeHint}</div>
                  </div>
                  <div className="prop-control">
                    <div className="segmented" style={{ alignSelf: "flex-start" }}>
                      <button
                        type="button"
                        className={draft.mode === "local" ? "active" : ""}
                        onClick={() => handleModeSwitch("local")}
                      >
                        <IconLaptop size={13} />
                        {d.modeLocalTitle}
                      </button>
                      <button
                        type="button"
                        className={draft.mode === "gateway" ? "active" : ""}
                        onClick={() => handleModeSwitch("gateway")}
                      >
                        <IconGlobe size={13} />
                        {d.modeGatewayTitle}
                      </button>
                      <button
                        type="button"
                        className={draft.mode === "api" ? "active" : ""}
                        onClick={() => handleModeSwitch("api")}
                      >
                        <IconBolt size={13} />
                        {d.modeApiTitle}
                      </button>
                    </div>
                  </div>
                </div>

                {/* Row 2: CLI Tool (with official brand SVGs) */}
                {draft.mode !== "api" && (
                  <div className="prop-row">
                    <div className="prop-label">
                      <div className="prop-label-title">{d.cliTool}</div>
                      <div className="prop-label-desc">
                        {draft.mode === "local" ? "直接使用机器上的原生登录态" : "驱动网关所用的本地 CLI"}
                      </div>
                    </div>
                    <div className="prop-control">
                      <div className="brand-chip-row">
                        {CLI_TOOLS.map((tool) => {
                          const active = draft.cliTool === tool.id;
                          return (
                            <button
                              key={tool.id}
                              type="button"
                              className={`brand-chip${active ? " active" : ""}`}
                              onClick={() => updateDraft({ cliTool: tool.id, launcher: "" })}
                            >
                              <BrandMark brand={tool.brand} size={16} />
                              <span>{tool.label}</span>
                            </button>
                          );
                        })}
                      </div>
                    </div>
                  </div>
                )}

                {/* Row 3: Provider / Gateway */}
                {draft.mode !== "local" && (
                  <div className="prop-row">
                    <div className="prop-label">
                      <div className="prop-label-title">{d.providerLabel}</div>
                      <div className="prop-label-desc">统一管理的反代网关或官方 API</div>
                    </div>
                    <div className="prop-control">
                      <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
                        <select
                          className="field-select"
                          value={draft.provider}
                          onChange={(e) => {
                            const name = e.target.value;
                            const prov = managedProviders.find((c) => c.name === name);
                            const nextModel = prov?.models?.some((m) => m.canonical === draft.model)
                              ? draft.model
                              : prov?.models?.[0]?.canonical || draft.model;
                            updateDraft({ provider: name, model: nextModel, launcher: "" });
                          }}
                        >
                          <option value="">{d.autoOption}</option>
                          {managedProviders.map((ch) => (
                            <option key={ch.name} value={ch.name}>
                              {ch.display_name || ch.name}
                            </option>
                          ))}
                          {draft.provider && !managedProviders.some((c) => c.name === draft.provider) && (
                            <option value={draft.provider}>{draft.provider}</option>
                          )}
                        </select>
                        <button type="button" className="btn sm" onClick={onOpenProviders}>
                          + {d.addProvider}
                        </button>
                      </div>
                    </div>
                  </div>
                )}

                {/* Row 4: Model + Quick-pick Brand Chips */}
                <div className="prop-row">
                  <div className="prop-label">
                    <div className="prop-label-title">{d.modelLabel}</div>
                    <div className="prop-label-desc">点选常用模型或直接输入模型 ID</div>
                  </div>
                  <div className="prop-control">
                    <input
                      className="field-input mono"
                      value={draft.model}
                      placeholder={d.modelPlaceholder}
                      onChange={(e) => updateDraft({ model: e.target.value })}
                    />
                    {modelSuggestions.length > 0 && (
                      <div className="quick-picks">
                        {modelSuggestions.map((m) => {
                          const active = draft.model === m;
                          return (
                            <button
                              key={m}
                              type="button"
                              className={`quick-pick${active ? " active" : ""}`}
                              onClick={() => updateDraft({ model: m })}
                            >
                              <BrandMark brand={inferBrand([m])} size={12} />
                              <span>{m}</span>
                            </button>
                          );
                        })}
                      </div>
                    )}
                  </div>
                </div>

                {/* Row 5: Thinking Effort */}
                <div className="prop-row">
                  <div className="prop-label">
                    <div className="prop-label-title">{d.effortLabel}</div>
                  </div>
                  <div className="prop-control">
                    <div className="segmented" style={{ alignSelf: "flex-start" }}>
                      {effortChoices.map((ef) => (
                        <button
                          key={ef.id || "auto"}
                          type="button"
                          className={draft.effort === ef.id ? "active" : ""}
                          onClick={() => updateDraft({ effort: ef.id })}
                        >
                          {ef.label}
                        </button>
                      ))}
                    </div>
                  </div>
                </div>

                {/* Row 6: Machines & Concurrency (Node modes only) */}
                {draft.mode !== "api" && (
                  <>
                    <div className="prop-row">
                      <div className="prop-label">
                        <div className="prop-label-title">{d.machinesScope}</div>
                        <div className="prop-label-desc">
                          {allMachines.length === 0
                            ? d.noMachinesHint
                            : `${currentView?.ready_machines.length ?? 0} / ${allMachines.length} ${d.readyCount}`}
                        </div>
                      </div>
                      <div className="prop-control">
                        <div className="segmented" style={{ alignSelf: "flex-start" }}>
                          <button
                            type="button"
                            className={draft.member_mode === "auto_matching" ? "active" : ""}
                            onClick={() => updateDraft({ member_mode: "auto_matching" })}
                          >
                            {d.autoMatching}
                          </button>
                          <button
                            type="button"
                            className={draft.member_mode === "explicit" ? "active" : ""}
                            onClick={() => updateDraft({ member_mode: "explicit" })}
                          >
                            {d.explicitMachines}
                          </button>
                        </div>
                        {draft.member_mode === "explicit" && allMachines.length > 0 && (
                          <div className="quick-picks">
                            {allMachines.map((m) => {
                              const selected = draft.machines.includes(m.id);
                              return (
                                <button
                                  key={m.id}
                                  type="button"
                                  className={`quick-pick${selected ? " active" : ""}`}
                                  onClick={() => {
                                    const next = selected
                                      ? draft.machines.filter((x) => x !== m.id)
                                      : [...draft.machines, m.id];
                                    updateDraft({ machines: next });
                                  }}
                                >
                                  <span className={`status-dot ${m.online ? "green" : "ring"}`} />
                                  <span>{m.name}</span>
                                </button>
                              );
                            })}
                          </div>
                        )}
                      </div>
                    </div>

                    <div className="prop-row">
                      <div className="prop-label">
                        <div className="prop-label-title">{d.concurrency}</div>
                        <div className="prop-label-desc">{d.concurrencyHint}</div>
                      </div>
                      <div className="prop-control">
                        <div className="segmented" style={{ alignSelf: "flex-start" }}>
                          {[0, 1, 2, 4, 8].map((n) => (
                            <button
                              key={n}
                              type="button"
                              className={draft.max_concurrent_tasks === n ? "active" : ""}
                              onClick={() => updateDraft({ max_concurrent_tasks: n })}
                            >
                              {n === 0 ? d.unlimited : String(n)}
                            </button>
                          ))}
                        </div>
                      </div>
                    </div>
                  </>
                )}

                {/* Collapsible Advanced Drawer */}
                <div>
                  <button type="button" className="drawer-btn" onClick={() => setAdvOpen((o) => !o)}>
                    <span>{d.advancedDrawer}</span>
                    <IconChevron open={advOpen} />
                  </button>

                  {advOpen && (
                    <div style={{ display: "flex", flexDirection: "column", gap: 14, paddingBottom: 16 }}>
                      <div className="form-grid-2">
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

                      {draft.mode !== "api" && (
                        <div className="form-grid-2">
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

                      {draft.mode !== "api" && (
                        <label className="field">
                          <span className="field-label">{d.launcherOverride}</span>
                          <input
                            className="field-input mono"
                            value={draft.launcher}
                            placeholder={d.autoOption}
                            onChange={(e) => updateDraft({ launcher: e.target.value })}
                          />
                        </label>
                      )}

                      <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
                          <span className="field-label">{d.fallbackCandidates}</span>
                          <button
                            type="button"
                            className="btn sm"
                            onClick={() =>
                              updateDraft({
                                fallbacks: [
                                  ...draft.fallbacks,
                                  {
                                    spec: {
                                      channel: draft.mode === "local" ? `native:${draft.cliTool}` : draft.provider,
                                      model: "",
                                    },
                                  },
                                ],
                              })
                            }
                          >
                            <IconPlus size={12} />
                            {d.addCandidate}
                          </button>
                        </div>
                        {draft.fallbacks.map((fb, idx) => (
                          <div
                            key={idx}
                            style={{ display: "grid", gridTemplateColumns: "1fr 1fr auto", gap: 8, alignItems: "center" }}
                          >
                            <input
                              className="field-input mono"
                              placeholder="提供商或 native:claude"
                              value={fb.spec?.channel || ""}
                              onChange={(e) => {
                                const next = [...draft.fallbacks];
                                next[idx] = { ...fb, spec: { ...(fb.spec || {}), channel: e.target.value } };
                                updateDraft({ fallbacks: next });
                              }}
                            />
                            <input
                              className="field-input mono"
                              placeholder="模型 ID"
                              value={fb.spec?.model || ""}
                              onChange={(e) => {
                                const next = [...draft.fallbacks];
                                next[idx] = { ...fb, spec: { ...(fb.spec || {}), model: e.target.value } };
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
                        ))}
                      </div>

                      <div style={{ borderTop: "1px solid var(--line)", paddingTop: 12 }}>
                        <div className="field-label" style={{ marginBottom: 8 }}>
                          {d.rollbackTitle}
                        </div>
                        {rollbacks.length === 0 ? (
                          <div style={{ fontSize: 12, color: "var(--ink-3)" }}>{d.noRollbacks}</div>
                        ) : (
                          <div className="flat-list">
                            {rollbacks.slice(0, 5).map((rb) => (
                              <div key={rb.revision} className="flat-row" style={{ padding: "8px 4px" }}>
                                <span style={{ fontSize: 12 }}>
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
          </div>
        </section>
      </div>
    </div>
  );
}
