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
  type ExecutionPoolKind,
  type ExecutionPoolMemberMode,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
  type ExecutionTopologyView,
  type MachineSummary,
} from "./api";
import { BrandMark, inferBrand, type BrandId } from "./BrandMark";
import type { Dict } from "./i18n";
import { IconBolt, IconChevron, IconGlobe, IconLaptop, IconPlay, IconPlus } from "./Icons";

type RouteSource = "local" | "gateway" | "auto";
type PoolCategory = "hybrid" | "local" | "gateway" | "api";

interface RouteDraft {
  source: RouteSource;
  cliTool: string; // "" = auto / unspecified runtime
  provider: string; // managed gateway name
  model: string;
  effort: string;
  launcher: string;
  speed: string;
  permission_mode: string;
}

interface DraftState {
  isNew: boolean;
  id: string;
  name: string;
  description: string;
  kind: ExecutionPoolKind;
  member_mode: ExecutionPoolMemberMode;
  machines: string[];
  routes: RouteDraft[];
  aliasesText: string;
  max_concurrent_tasks: number;
  materialized: boolean;
  source?: string;
  legacy_ref?: string;
}

interface Props {
  d: Dict;
  poolCatalog: ExecutionPoolCatalogView | null;
  execCatalog: ExecutionCatalog | null;
  topology: ExecutionTopologyView | null;
  machines: MachineSummary[];
  initialPoolId?: string | null;
  onReload: () => Promise<void>;
  onToast: (msg: string, isError?: boolean) => void;
  onOpenProviders: () => void;
  onOpenTopology: () => void;
}

const CLI_TOOLS: Array<{ id: string; label: string; brand: BrandId }> = [
  { id: "claude", label: "Claude Code", brand: "claude" },
  { id: "codex", label: "Codex", brand: "codex" },
  { id: "agy", label: "Antigravity", brand: "agy" },
  { id: "grok", label: "Grok", brand: "grok" },
];

function candidatesOf(p: ExecutionPoolView): ExecutionPoolCandidate[] {
  if (p.candidates && p.candidates.length > 0) return p.candidates;
  return [{ spec: p.spec, launcher: p.launcher, speed: p.speed, permission_mode: p.permission_mode }];
}

function routeSourceOf(c: ExecutionPoolCandidate, kind: ExecutionPoolKind): RouteSource {
  if (kind === "api") return "gateway";
  const ch = c.spec?.channel || "";
  if (isNativeChannel(ch)) return "local";
  if (ch) return "gateway";
  if (c.launcher && ["claude", "codex", "agy", "grok"].includes(c.launcher)) return "local";
  return "auto";
}

function classifyPool(p: ExecutionPoolView): PoolCategory {
  if (p.kind === "api") return "api";
  const cands = candidatesOf(p);
  if (cands.length > 1) {
    const sources = new Set(cands.map((c) => routeSourceOf(c, "node")));
    const brands = new Set(
      cands.map((c) => inferBrand([c.spec?.model, c.spec?.runtime, c.launcher, c.spec?.channel])).filter(Boolean),
    );
    if (sources.size > 1 || brands.size > 1) return "hybrid";
  }
  const s0 = routeSourceOf(cands[0] || {}, "node");
  return s0 === "local" ? "local" : "gateway";
}

function poolBrands(p: ExecutionPoolView): BrandId[] {
  const seen: BrandId[] = [];
  for (const c of candidatesOf(p)) {
    const b = inferBrand([c.spec?.model, c.spec?.runtime, c.launcher, c.spec?.channel]);
    if (b && !seen.includes(b)) seen.push(b);
  }
  if (seen.length === 0) {
    const fallback = inferBrand([p.name, p.id]);
    if (fallback) seen.push(fallback);
  }
  return seen;
}

function candidateToRoute(c: ExecutionPoolCandidate, kind: ExecutionPoolKind): RouteDraft {
  const source = routeSourceOf(c, kind);
  const rawCh = c.spec?.channel || "";
  const cliTool =
    kind === "api"
      ? ""
      : nativeRuntimeOf(rawCh) || c.spec?.runtime || (source === "local" ? c.launcher || "claude" : "");
  return {
    source,
    cliTool,
    provider: isNativeChannel(rawCh) ? "" : rawCh,
    model: c.spec?.model || "",
    effort: c.spec?.effort || "",
    launcher: c.launcher || "",
    speed: c.speed || "",
    permission_mode: c.permission_mode || "",
  };
}

function poolToDraft(p: ExecutionPoolView): DraftState {
  const kind: ExecutionPoolKind = p.kind === "api" ? "api" : "node";
  return {
    isNew: false,
    id: p.id,
    name: p.name || p.id,
    description: p.description || "",
    kind,
    member_mode: (p.member_mode || "auto_matching") as ExecutionPoolMemberMode,
    machines: p.machines ? [...p.machines] : [],
    routes: candidatesOf(p).map((c) => candidateToRoute(c, kind)),
    aliasesText: (p.aliases || []).join(", "),
    max_concurrent_tasks: p.max_concurrent_tasks || 0,
    materialized: p.materialized,
    source: p.source,
    legacy_ref: p.legacy_ref,
  };
}

function emptyDraft(): DraftState {
  return {
    isNew: true,
    id: "",
    name: "",
    description: "",
    kind: "node",
    member_mode: "auto_matching",
    machines: [],
    routes: [
      {
        source: "local",
        cliTool: "claude",
        provider: "",
        model: "claude-sonnet-4-6",
        effort: "high",
        launcher: "",
        speed: "",
        permission_mode: "",
      },
    ],
    aliasesText: "",
    max_concurrent_tasks: 0,
    materialized: false,
  };
}

export function PoolsView({
  d,
  poolCatalog,
  execCatalog,
  topology,
  machines,
  initialPoolId,
  onReload,
  onToast,
  onOpenProviders,
  onOpenTopology,
}: Props) {
  const pools = poolCatalog?.pools ?? [];
  const slots = poolCatalog?.default_slots ?? {};
  const rollbacks = poolCatalog?.rollbacks ?? [];
  const zones = topology?.zones ?? [];

  const [filter, setFilter] = useState<"all" | PoolCategory>("all");
  const [selectedId, setSelectedId] = useState<string | null>(initialPoolId ?? null);
  const [draft, setDraft] = useState<DraftState | null>(null);
  const [dirty, setDirty] = useState(false);
  const [saving, setSaving] = useState(false);
  const [advOpen, setAdvOpen] = useState(false);
  const [resolving, setResolving] = useState(false);
  const [testZone, setTestZone] = useState("");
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
    () => pools.filter((p) => filter === "all" || classifyPool(p) === filter),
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

  const suggestionsForRoute = (r: RouteDraft, kind: ExecutionPoolKind): string[] => {
    if (kind === "node" && r.source === "local") {
      if (r.cliTool === "claude") return ["claude-opus-4-6", "claude-sonnet-4-6", "claude-haiku-4-5"];
      if (r.cliTool === "codex") return ["gpt-5.4", "gpt-5.3-codex", "o4-mini"];
      if (r.cliTool === "agy") return ["gemini-2.5-pro", "gemini-2.5-flash"];
      if (r.cliTool === "grok") return ["grok-4", "grok-3"];
    }
    const prov = managedProviders.find((c) => c.name === r.provider);
    if (prov?.models && prov.models.length > 0) {
      return prov.models.map((m) => m.canonical);
    }
    const seen = new Set<string>();
    const out: string[] = [];
    for (const ch of managedProviders) {
      for (const m of ch.models ?? []) {
        if (!seen.has(m.canonical)) {
          seen.add(m.canonical);
          out.push(m.canonical);
        }
      }
    }
    if (out.length === 0) return ["claude-sonnet-4-6", "gpt-5.4", "gemini-2.5-pro", "grok-4"];
    return out;
  };

  const updateDraft = (patch: Partial<DraftState>) => {
    setDraft((prev) => (prev ? { ...prev, ...patch } : prev));
    setDirty(true);
  };

  const updateRoute = (idx: number, patch: Partial<RouteDraft>) => {
    if (!draft) return;
    const next = draft.routes.map((r, i) => (i === idx ? { ...r, ...patch } : r));
    updateDraft({ routes: next });
  };

  const handleRouteSourceSwitch = (idx: number, nextSource: RouteSource) => {
    if (!draft) return;
    const r = draft.routes[idx];
    if (r.source === nextSource) return;
    if (nextSource === "local") {
      updateRoute(idx, {
        source: "local",
        cliTool: r.cliTool || "claude",
        provider: "",
        launcher: "",
      });
    } else if (nextSource === "gateway") {
      const prov = r.provider || managedProviders[0]?.name || "";
      const provObj = managedProviders.find((c) => c.name === prov);
      updateRoute(idx, {
        source: "gateway",
        provider: prov,
        model: r.model || provObj?.models?.[0]?.canonical || "",
        launcher: "",
      });
    } else {
      // Auto: unspecified runtime & channel (late-bound per machine)
      updateRoute(idx, {
        source: "auto",
        provider: "",
        cliTool: "",
        launcher: "",
      });
    }
  };

  const handleKindSwitch = (nextKind: ExecutionPoolKind) => {
    if (!draft || draft.kind === nextKind) return;
    const defaultProv = managedProviders[0]?.name || "";
    const nextRoutes = draft.routes.map((r) =>
      nextKind === "api"
        ? { ...r, source: "gateway" as RouteSource, cliTool: "", provider: r.provider || defaultProv, launcher: "" }
        : r,
    );
    updateDraft({ kind: nextKind, routes: nextRoutes });
  };

  const handleAddRoute = () => {
    if (!draft || draft.routes.length >= 6) return;
    const defaultProv = managedProviders[0]?.name || "";
    const firstIsLocal = draft.routes[0]?.source === "local";
    const newRoute: RouteDraft =
      draft.kind === "api"
        ? {
            source: "gateway",
            cliTool: "",
            provider: defaultProv,
            model: managedProviders[0]?.models?.[0]?.canonical || "",
            effort: "low",
            launcher: "",
            speed: "",
            permission_mode: "",
          }
        : firstIsLocal && defaultProv
          ? {
              source: "gateway",
              cliTool: "", // default to auto/unspecified runtime for gateway fallback!
              provider: defaultProv,
              model: managedProviders[0]?.models?.[0]?.canonical || "",
              effort: draft.routes[0]?.effort || "high",
              launcher: "",
              speed: "",
              permission_mode: "",
            }
          : {
              source: "local",
              cliTool: draft.routes[0]?.cliTool === "claude" ? "codex" : "claude",
              provider: "",
              model: draft.routes[0]?.cliTool === "claude" ? "gpt-5.4" : "claude-sonnet-4-6",
              effort: draft.routes[0]?.effort || "high",
              launcher: "",
              speed: "",
              permission_mode: "",
            };
    updateDraft({ routes: [...draft.routes, newRoute] });
  };

  const moveRoute = (idx: number, dir: -1 | 1) => {
    if (!draft) return;
    const target = idx + dir;
    if (target < 0 || target >= draft.routes.length) return;
    const next = [...draft.routes];
    [next[idx], next[target]] = [next[target], next[idx]];
    updateDraft({ routes: next });
  };

  const removeRoute = (idx: number) => {
    if (!draft || draft.routes.length <= 1) return;
    updateDraft({ routes: draft.routes.filter((_, i) => i !== idx) });
  };

  const handleSelectPool = (p: ExecutionPoolView) => {
    setSelectedId(p.id);
    setDraft(poolToDraft(p));
    setDirty(false);
    setResolveRes(null);
  };

  const handleCreateNew = () => {
    setSelectedId(null);
    setDraft(emptyDraft());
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
      const isApi = draft.kind === "api";
      const candidates: ExecutionPoolCandidate[] = draft.routes.map((r) => {
        const channel = isApi
          ? r.provider.trim()
          : r.source === "local"
            ? r.cliTool
              ? `native:${r.cliTool}`
              : ""
            : r.source === "gateway"
              ? r.provider.trim()
              : "";
        const runtime = isApi ? undefined : r.cliTool.trim() || undefined;
        const launcher =
          !isApi && r.source === "local" && r.cliTool
            ? r.launcher.trim() || r.cliTool
            : r.launcher.trim() || undefined;
        return {
          spec: {
            runtime,
            channel: channel || undefined,
            model: r.model.trim() || undefined,
            effort: r.effort.trim() || undefined,
          },
          launcher,
          speed: r.speed.trim() || undefined,
          permission_mode: r.permission_mode.trim() || undefined,
        };
      });

      const aliases = draft.aliasesText
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);

      const c0 = candidates[0];
      const payload: ExecutionPoolConfig = {
        id,
        name: draft.name.trim() || id,
        description: draft.description.trim() || undefined,
        kind: draft.kind,
        member_mode: isApi ? undefined : draft.member_mode,
        machines: !isApi && draft.member_mode === "explicit" ? draft.machines : undefined,
        spec: c0.spec,
        launcher: c0.launcher,
        speed: c0.speed,
        permission_mode: c0.permission_mode,
        candidates: candidates.length > 1 ? candidates : undefined,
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
    const zObj = zones.find((z) => z.id === testZone);
    setResolving(true);
    try {
      const res = await resolvePool({
        pool: draft.id,
        allowed_machines: zObj && zObj.machines && zObj.machines.length > 0 ? zObj.machines : undefined,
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
  const draftBrands = useMemo(() => {
    if (!draft) return [] as BrandId[];
    const seen: BrandId[] = [];
    for (const r of draft.routes) {
      const b = inferBrand([r.model, r.cliTool, r.provider]);
      if (b && !seen.includes(b)) seen.push(b);
    }
    return seen;
  }, [draft]);

  const draftIsHybrid = useMemo(() => {
    if (!draft || draft.kind === "api" || draft.routes.length < 2) return false;
    const sources = new Set(draft.routes.map((r) => r.source));
    return sources.size > 1 || draftBrands.length > 1;
  }, [draft, draftBrands]);

  const effortChoices = [
    { id: "", label: d.effortAuto },
    { id: "low", label: d.effortLow },
    { id: "medium", label: d.effortMedium },
    { id: "high", label: d.effortHigh },
    { id: "max", label: d.effortMax },
  ];

  const slotBrand = (poolId?: string) => {
    const p = pools.find((x) => x.id === poolId);
    return p ? poolBrands(p)[0] ?? null : null;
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
                  ["hybrid", "混合"],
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
              const cat = classifyPool(p);
              const brands = poolBrands(p);
              const cands = candidatesOf(p);
              const isSaturated = cat !== "api" && (p.max_concurrent_tasks ?? 0) > 0 && p.available_slots === 0;
              const dotCls =
                cat === "api" ? "violet" : isSaturated ? "amber" : p.ready_machines.length > 0 ? "green" : "ring";
              const active = !draft?.isNew && selectedId === p.id;
              const noRt = cat !== "api" && !cands[0]?.spec?.runtime && !cands[0]?.launcher;
              const sub =
                cat === "hybrid"
                  ? `混合 · ${cands.length} 套方案`
                  : noRt
                    ? `不限引擎 · ${p.spec?.model || p.spec?.channel || "自动"}`
                    : `${cat === "local" ? d.filterLocal : cat === "api" ? d.filterApi : p.spec?.channel || d.filterGateway} · ${p.spec?.model || p.launcher || p.id}`;

              return (
                <button key={p.id} className={`pool-row${active ? " active" : ""}`} onClick={() => handleSelectPool(p)}>
                  {brands.length >= 2 ? (
                    <span className="brand-stack">
                      <span className="brand-stack-a">
                        <BrandMark brand={brands[0]} size={13} />
                      </span>
                      <span className="brand-stack-b">
                        <BrandMark brand={brands[1]} size={13} />
                      </span>
                    </span>
                  ) : (
                    <BrandMark brand={brands[0] ?? null} size={16} tile tileSize={30} />
                  )}
                  <div className="pool-row-body">
                    <div className="pool-row-name">{p.name || p.id}</div>
                    <div className="pool-row-sub">{sub}</div>
                  </div>
                  <div className="pool-row-right">
                    {cat !== "api" && (p.max_concurrent_tasks ?? 0) > 0 && (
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
                    {draftBrands.length >= 2 ? (
                      <span className="brand-stack" style={{ width: 42, height: 42, borderRadius: 11 }}>
                        <span className="brand-stack-a" style={{ top: 6, left: 6 }}>
                          <BrandMark brand={draftBrands[0]} size={17} />
                        </span>
                        <span className="brand-stack-b" style={{ bottom: 6, right: 6 }}>
                          <BrandMark brand={draftBrands[1]} size={17} />
                        </span>
                      </span>
                    ) : (
                      <BrandMark brand={draftBrands[0] ?? null} size={22} tile tileSize={42} />
                    )}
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
                            placeholder="pool-id（如 coding-hybrid）"
                            value={draft.id}
                            onChange={(e) =>
                              updateDraft({ id: e.target.value.toLowerCase().replace(/[^a-z0-9_-]/g, "") })
                            }
                          />
                        )}
                        {draftIsHybrid && <span className="pill blue">混合池 · {draft.routes.length} 方案</span>}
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
                        {resolveRes.of > 1 && (
                          <span className="pill mono">
                            命中方案 #{resolveRes.candidate + 1}/{resolveRes.of}
                          </span>
                        )}
                        {resolveRes.saturated && <span className="pill red">已达并发上限</span>}
                      </div>
                      <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
                        {zones.length > 0 && (
                          <select
                            className="inline-select"
                            value={testZone}
                            onChange={(e) => setTestZone(e.target.value)}
                          >
                            <option value="">限定网络域（不限）</option>
                            {zones.map((z) => (
                              <option key={z.id} value={z.id}>
                                网络域：{z.name || z.id}
                              </option>
                            ))}
                          </select>
                        )}
                        {allMachines.length > 0 && (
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
                        )}
                        <button className="btn sm" onClick={handleTestResolve} disabled={resolving}>
                          {d.testDispatch}
                        </button>
                      </div>
                    </div>
                    <div style={{ display: "flex", gap: 18, flexWrap: "wrap", fontSize: 12, color: "var(--ink-2)" }}>
                      {resolveRes.machine && (
                        <span>
                          {d.targetMachine}：<strong style={{ color: "var(--ink)" }}>{resolveRes.machine}</strong>
                        </span>
                      )}
                      {resolveRes.spec.runtime && (
                        <span>
                          CLI 工具：<strong style={{ color: "var(--ink)" }}>{resolveRes.spec.runtime}</strong>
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

                {/* Row 1: Pool Kind (Agent Node Pool vs Stateless Direct API Pool) */}
                <div className="prop-row">
                  <div className="prop-label">
                    <div className="prop-label-title">池子形态</div>
                    <div className="prop-label-desc">
                      {draft.kind === "node"
                        ? "在机器上跑 Agent，可自由混排本机登录态与 API 网关"
                        : "不占机器会话，直接调提供商模型 API"}
                    </div>
                  </div>
                  <div className="prop-control">
                    <div className="segmented" style={{ alignSelf: "flex-start" }}>
                      <button
                        type="button"
                        className={draft.kind === "node" ? "active" : ""}
                        onClick={() => handleKindSwitch("node")}
                      >
                        <IconLaptop size={13} />
                        Agent 执行池
                      </button>
                      <button
                        type="button"
                        className={draft.kind === "api" ? "active" : ""}
                        onClick={() => handleKindSwitch("api")}
                      >
                        <IconBolt size={13} />
                        纯 API 池
                      </button>
                    </div>
                  </div>
                </div>

                {/* Row 2: Priority Supply Routes (Single or Hybrid Multi-Route!) */}
                <div className="prop-row">
                  <div className="prop-label">
                    <div className="prop-label-title">供给方案</div>
                    <div className="prop-label-desc">
                      {draft.routes.length > 1
                        ? "按优先级依次尝试；前一项不可用或额度耗尽时自动顺延"
                        : "支持混合编排多个来源，也支持不指定 CLI 工具按机器自动匹配"}
                    </div>
                  </div>
                  <div className="prop-control">
                    <div className="routes-list">
                      {draft.routes.map((r, idx) => {
                        const rBrand = inferBrand([r.model, r.cliTool, r.provider]);
                        const suggestions = suggestionsForRoute(r, draft.kind);
                        return (
                          <div key={idx} className="route-card">
                            {draft.routes.length > 1 && (
                              <div className="route-card-head">
                                <span className="route-index">
                                  <span className="route-num">{idx + 1}</span>
                                  <BrandMark brand={rBrand} size={14} />
                                  <span>{idx === 0 ? "主方案" : `备选方案 ${idx}`}</span>
                                  {draft.kind === "node" && !r.cliTool && (
                                    <span className="pill">不限 CLI</span>
                                  )}
                                </span>
                                <div className="route-actions">
                                  <button
                                    type="button"
                                    className="icon-mini-btn"
                                    disabled={idx === 0}
                                    onClick={() => moveRoute(idx, -1)}
                                    title="上移"
                                  >
                                    ↑
                                  </button>
                                  <button
                                    type="button"
                                    className="icon-mini-btn"
                                    disabled={idx === draft.routes.length - 1}
                                    onClick={() => moveRoute(idx, 1)}
                                    title="下移"
                                  >
                                    ↓
                                  </button>
                                  <button
                                    type="button"
                                    className="icon-mini-btn danger"
                                    onClick={() => removeRoute(idx)}
                                    title="移除"
                                  >
                                    ×
                                  </button>
                                </div>
                              </div>
                            )}

                            {/* Source selector (Node pools only) */}
                            {draft.kind === "node" && (
                              <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, flexWrap: "wrap" }}>
                                <div className="segmented">
                                  <button
                                    type="button"
                                    className={r.source === "local" ? "active" : ""}
                                    onClick={() => handleRouteSourceSwitch(idx, "local")}
                                  >
                                    <IconLaptop size={12} />
                                    本机登录态
                                  </button>
                                  <button
                                    type="button"
                                    className={r.source === "gateway" ? "active" : ""}
                                    onClick={() => handleRouteSourceSwitch(idx, "gateway")}
                                  >
                                    <IconGlobe size={12} />
                                    API 网关
                                  </button>
                                  <button
                                    type="button"
                                    className={r.source === "auto" ? "active" : ""}
                                    onClick={() => handleRouteSourceSwitch(idx, "auto")}
                                  >
                                    自动匹配
                                  </button>
                                </div>
                              </div>
                            )}

                            {/* Provider picker (Gateway or API pool) */}
                            {(draft.kind === "api" || r.source === "gateway") && (
                              <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
                                <select
                                  className="field-select"
                                  value={r.provider}
                                  onChange={(e) => {
                                    const name = e.target.value;
                                    const prov = managedProviders.find((c) => c.name === name);
                                    const nextModel = prov?.models?.some((m) => m.canonical === r.model)
                                      ? r.model
                                      : prov?.models?.[0]?.canonical || r.model;
                                    updateRoute(idx, { provider: name, model: nextModel, launcher: "" });
                                  }}
                                >
                                  <option value="">自动选择可用提供商</option>
                                  {managedProviders.map((ch) => (
                                    <option key={ch.name} value={ch.name}>
                                      {ch.display_name || ch.name}
                                    </option>
                                  ))}
                                  {r.provider && !managedProviders.some((c) => c.name === r.provider) && (
                                    <option value={r.provider}>{r.provider}</option>
                                  )}
                                </select>
                                <button type="button" className="btn sm" onClick={onOpenProviders}>
                                  + 提供商
                                </button>
                              </div>
                            )}

                            {/* CLI Tool picker (Node pools — supports "Auto / Unspecified runtime"!) */}
                            {draft.kind === "node" && (
                              <div className="brand-chip-row">
                                {r.source !== "local" && (
                                  <button
                                    type="button"
                                    className={`brand-chip${r.cliTool === "" ? " active" : ""}`}
                                    style={{ height: 32, padding: "0 11px" }}
                                    onClick={() => updateRoute(idx, { cliTool: "", launcher: "" })}
                                  >
                                    <span>不指定（自动）</span>
                                  </button>
                                )}
                                {CLI_TOOLS.map((tool) => {
                                  const active = r.cliTool === tool.id;
                                  return (
                                    <button
                                      key={tool.id}
                                      type="button"
                                      className={`brand-chip${active ? " active" : ""}`}
                                      style={{ height: 32, padding: "0 10px 0 8px" }}
                                      onClick={() => updateRoute(idx, { cliTool: tool.id, launcher: "" })}
                                    >
                                      <BrandMark brand={tool.brand} size={15} />
                                      <span>{tool.label}</span>
                                    </button>
                                  );
                                })}
                              </div>
                            )}

                            {/* Model + Quick-Pick Chips */}
                            <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                              <input
                                className="field-input mono"
                                value={r.model}
                                placeholder={d.modelPlaceholder}
                                onChange={(e) => updateRoute(idx, { model: e.target.value })}
                              />
                              {suggestions.length > 0 && (
                                <div className="quick-picks">
                                  {suggestions.map((m) => (
                                    <button
                                      key={m}
                                      type="button"
                                      className={`quick-pick${r.model === m ? " active" : ""}`}
                                      onClick={() => updateRoute(idx, { model: m })}
                                    >
                                      <BrandMark brand={inferBrand([m])} size={12} />
                                      <span>{m}</span>
                                    </button>
                                  ))}
                                </div>
                              )}
                            </div>

                            {/* Effort Segmented */}
                            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, flexWrap: "wrap" }}>
                              <span style={{ fontSize: 11.5, color: "var(--ink-3)" }}>{d.effortLabel}</span>
                              <div className="segmented">
                                {effortChoices.map((ef) => (
                                  <button
                                    key={ef.id || "auto"}
                                    type="button"
                                    style={{ height: 24, padding: "0 9px", fontSize: 11.5 }}
                                    className={r.effort === ef.id ? "active" : ""}
                                    onClick={() => updateRoute(idx, { effort: ef.id })}
                                  >
                                    {ef.label}
                                  </button>
                                ))}
                              </div>
                            </div>
                          </div>
                        );
                      })}
                    </div>

                    {draft.routes.length < 6 && (
                      <button
                        type="button"
                        className="btn sm"
                        style={{ alignSelf: "flex-start" }}
                        onClick={handleAddRoute}
                      >
                        <IconPlus size={12} />
                        添加混合 / 兜底方案
                      </button>
                    )}
                  </div>
                </div>

                {/* Row 3 & 4: Read-only Topology Coverage Preview + Concurrency (Node pools only) */}
                {draft.kind === "node" && (
                  <>
                    <div className="prop-row">
                      <div className="prop-label">
                        <div className="prop-label-title">拓扑就绪节点</div>
                        <div className="prop-label-desc">
                          实时反映当前设备拓扑中满足本池供给的机器；网络域与机器管理请前往「设备拓扑」
                        </div>
                      </div>
                      <div className="prop-control">
                        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, flexWrap: "wrap" }}>
                          <div className="quick-picks">
                            {currentView && currentView.ready_machines.length > 0 ? (
                              currentView.ready_machines.map((mid) => (
                                <span key={mid} className="pill green mono">
                                  <span className="status-dot green" />
                                  {mid}
                                </span>
                              ))
                            ) : (
                              <span style={{ fontSize: 12, color: "var(--ink-3)" }}>
                                {allMachines.length === 0
                                  ? "暂未接入在线机器（机器接入后自动匹配）"
                                  : `0 / ${allMachines.length} 台就绪`}
                              </span>
                            )}
                            {draft.member_mode === "explicit" && draft.machines.length > 0 && (
                              <span className="pill blue">池级限定 {draft.machines.length} 台</span>
                            )}
                          </div>
                          <button type="button" className="btn sm" onClick={onOpenTopology}>
                            查看设备拓扑 →
                          </button>
                        </div>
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
                    <span>高级选项（备注、别名、池级机器限定、权限与历史回滚）</span>
                    <IconChevron open={advOpen} />
                  </button>

                  {advOpen && (
                    <div style={{ display: "flex", flexDirection: "column", gap: 14, paddingBottom: 16 }}>
                      {draft.kind === "node" && (
                        <div className="field">
                          <span className="field-label">池级机器范围（通常保持自动，由设备拓扑与项目规则控制）</span>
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
                            <div className="quick-picks" style={{ marginTop: 4 }}>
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
                      )}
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

                      {draft.kind === "node" && draft.routes[0] && (
                        <div className="form-grid-2">
                          <label className="field">
                            <span className="field-label">{d.speed}</span>
                            <select
                              className="field-select"
                              value={draft.routes[0].speed}
                              onChange={(e) => updateRoute(0, { speed: e.target.value })}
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
                              value={draft.routes[0].permission_mode}
                              placeholder="default / acceptEdits / bypassPermissions"
                              onChange={(e) => updateRoute(0, { permission_mode: e.target.value })}
                            />
                          </label>
                        </div>
                      )}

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
