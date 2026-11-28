// Settings › Models › Execution Pools: clean two-column Remi-style pool manager.
// Left rail lists pools with minimal status; right pane edits the selected pool inline using live catalog pickers
// (engine -> channel -> model -> effort) and computer checkboxes, keeping advanced options collapsed by default.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { isRevisionConflict, runtimeLabel, type ExecutionCatalog } from "../../lib/execution";
import {
  deleteExecutionPool, executionPools, resolveExecutionPool, rollbackExecutionPools, saveExecutionPool,
  type ExecutionPoolCatalogView, type ExecutionPoolConfig, type ExecutionPoolKind, type ExecutionPoolMemberMode,
  type ExecutionPoolResolveResult, type ExecutionPoolView,
} from "../../lib/execution-pools";
import { ago } from "../../lib/format";
import { useStore } from "../../lib/store";
import { Button, Loading, toast } from "../../ui/atoms";
import { useExecutionCatalog } from "../execution/hooks";
import { SettingsHint } from "./SettingsParts";

const POOL_ID_RE = /^[a-z0-9][a-z0-9_-]{0,31}$/;
const inputCls = "h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

interface PoolDraft {
  id: string;
  isNew: boolean;
  name: string;
  kind: ExecutionPoolKind;
  memberMode: ExecutionPoolMemberMode;
  machines: string[];
  runtime: string;
  channel: string;
  model: string;
  effort: string;
  launcher: string;
  aliases: string;
  maxConcurrent: number;
  materialized: boolean;
  legacyRef: string;
}

function slugifyPoolID(name: string): string {
  const s = name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^[^a-z0-9]+/, "")
    .replace(/-+$/, "")
    .slice(0, 32);
  return s || "pool";
}

function draftFromPool(p: ExecutionPoolView): PoolDraft {
  return {
    id: p.id,
    isNew: false,
    name: p.name || p.id,
    kind: p.kind || "node",
    memberMode: p.member_mode || "auto_matching",
    machines: p.machines ?? [],
    runtime: p.spec?.runtime || "",
    channel: p.spec?.channel || "",
    model: p.spec?.model || "",
    effort: p.spec?.effort || "",
    launcher: p.launcher || "",
    aliases: (p.aliases ?? []).join(", "),
    maxConcurrent: p.max_concurrent_tasks ?? 0,
    materialized: p.materialized,
    legacyRef: p.legacy_ref || "",
  };
}

function emptyDraft(catalog: ExecutionCatalog | null): PoolDraft {
  const firstAlias = catalog?.aliases?.[0];
  return {
    id: "",
    isNew: true,
    name: "",
    kind: "node",
    memberMode: "auto_matching",
    machines: [],
    runtime: firstAlias?.spec.runtime || "claude",
    channel: firstAlias?.spec.channel || "",
    model: firstAlias?.spec.model || "",
    effort: firstAlias?.spec.effort || "",
    launcher: firstAlias?.launcher || "",
    aliases: "",
    maxConcurrent: 0,
    materialized: false,
    legacyRef: "",
  };
}

function poolSubtitle(p: ExecutionPoolView): string {
  const model = p.spec?.model || (p.spec?.runtime ? runtimeLabel(p.spec.runtime) : p.launcher || "-");
  if ((p.kind || "node") === "api") return `API · ${model}`;
  const count = p.ready_machines.length;
  const hostText = p.member_mode === "explicit"
    ? t("execution.pool_short_machines", { ready: count, total: p.machines?.length ?? 0 })
    : count > 0
      ? t("execution.pool_short_ready", { count })
      : t("execution.pool_short_auto");
  return `${model} · ${hostText}`;
}

export function ExecutionPoolsCard() {
  const machines = useStore((s) => s.machines);
  const { catalog } = useExecutionCatalog(undefined, true);
  const [view, setView] = useState<ExecutionPoolCatalogView | null>(null);
  const [error, setError] = useState("");
  const [missing, setMissing] = useState(false);
  const [selectedID, setSelectedID] = useState<string | null>(null);
  const [draft, setDraft] = useState<PoolDraft | null>(null);
  const [dirty, setDirty] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [resolveResult, setResolveResult] = useState<ExecutionPoolResolveResult | null>(null);
  const [resolving, setResolving] = useState(false);
  const [busy, setBusy] = useState(false);
  const [round, setRound] = useState(0);

  const reload = () => setRound((n) => n + 1);

  useEffect(() => {
    let live = true;
    executionPools()
      .then((v) => {
        if (!live) return;
        const normalized: ExecutionPoolCatalogView = {
          revision: v.revision ?? 0,
          pools: v.pools ?? [],
          rollbacks: v.rollbacks ?? [],
        };
        setView(normalized);
        setError("");
        setSelectedID((cur) => {
          if (cur === "__new__") return cur;
          if (cur && normalized.pools.some((p) => p.id === cur)) return cur;
          return normalized.pools[0]?.id ?? null;
        });
      })
      .catch((e) => {
        if (!live) return;
        if (e instanceof ApiError && e.status === 404) setMissing(true);
        else setError(errorText(e));
      });
    return () => {
      live = false;
    };
  }, [round]);

  const selectedPool = useMemo(
    () => (selectedID && selectedID !== "__new__" ? view?.pools.find((p) => p.id === selectedID) ?? null : null),
    [selectedID, view],
  );

  useEffect(() => {
    setResolveResult(null);
    if (selectedID === "__new__") {
      setDraft(emptyDraft(catalog));
      setDirty(true);
      setShowAdvanced(false);
    } else if (selectedPool) {
      setDraft(draftFromPool(selectedPool));
      setDirty(false);
      setShowAdvanced(false);
    } else {
      setDraft(null);
      setDirty(false);
    }
  }, [selectedID, selectedPool, catalog]);

  // Options derived cleanly from /api/v1/execution/catalog so users pick rather than type raw IDs.
  const runtimeOptions = useMemo(() => {
    const set = new Set<string>();
    for (const r of catalog?.runtimes ?? []) set.add(r.runtime);
    if (draft?.runtime) set.add(draft.runtime);
    return Array.from(set);
  }, [catalog, draft?.runtime]);

  const channelOptions = useMemo(() => {
    const out: { value: string; label: string }[] = [];
    const seen = new Set<string>();
    for (const c of catalog?.channels ?? []) {
      if (draft?.kind === "node" && draft.runtime && (c.runtimes?.length ?? 0) > 0 && !c.runtimes!.includes(draft.runtime)) {
        continue;
      }
      if (!seen.has(c.name)) {
        seen.add(c.name);
        out.push({ value: c.name, label: c.display_name || c.name });
      }
    }
    if (draft?.channel && !seen.has(draft.channel)) {
      out.push({ value: draft.channel, label: draft.channel });
    }
    return out;
  }, [catalog, draft?.kind, draft?.runtime, draft?.channel]);

  const modelOptions = useMemo(() => {
    const ch = catalog?.channels.find((c) => c.name === draft?.channel);
    const out: { id: string; name: string; efforts: string[] }[] = [];
    const seen = new Set<string>();
    for (const m of ch?.models ?? []) {
      if (!seen.has(m.canonical)) {
        seen.add(m.canonical);
        out.push({ id: m.canonical, name: m.name || m.canonical, efforts: m.efforts ?? [] });
      }
    }
    if (draft?.model && !seen.has(draft.model)) {
      out.push({ id: draft.model, name: draft.model, efforts: [] });
    }
    return out;
  }, [catalog, draft?.channel, draft?.model]);

  const effortOptions = useMemo(() => {
    const modelMeta = modelOptions.find((m) => m.id === draft?.model);
    if (modelMeta && modelMeta.efforts.length > 0) return modelMeta.efforts;
    const rtMeta = catalog?.runtimes.find((r) => r.runtime === draft?.runtime);
    if (rtMeta && (rtMeta.efforts?.length ?? 0) > 0) return rtMeta.efforts!;
    return ["low", "medium", "high"];
  }, [modelOptions, catalog, draft?.model, draft?.runtime]);

  if (missing) return null;

  const patch = (next: Partial<PoolDraft>) => {
    setDraft((cur) => (cur ? { ...cur, ...next } : cur));
    setDirty(true);
  };

  const failed = (e: unknown) => {
    if (isRevisionConflict(e)) {
      toast(t("execution.pool_conflict"), "error");
      reload();
    } else {
      toast(errorText(e), "error");
    }
  };

  const handleSave = async () => {
    if (!draft) return;
    const targetID = draft.isNew ? (draft.id.trim() || slugifyPoolID(draft.name)) : draft.id;
    if (!POOL_ID_RE.test(targetID)) {
      toast(t("execution.pool_err_id"), "error");
      return;
    }
    if (draft.kind === "node" && draft.memberMode === "explicit" && draft.machines.length === 0) {
      toast(t("execution.pool_err_machines"), "error");
      return;
    }
    if (!draft.launcher.trim() && !draft.runtime.trim() && !draft.channel.trim() && !draft.model.trim()) {
      toast(t("execution.pool_err_target"), "error");
      return;
    }
    const payload: ExecutionPoolConfig = {
      id: targetID,
      name: draft.name.trim() || targetID,
      kind: draft.kind,
      member_mode: draft.kind === "node" ? draft.memberMode : undefined,
      machines: draft.kind === "node" && draft.memberMode === "explicit" ? draft.machines : undefined,
      spec: {
        runtime: draft.kind === "node" ? (draft.runtime.trim() || undefined) : undefined,
        channel: draft.channel.trim() || undefined,
        model: draft.model.trim() || undefined,
        effort: draft.effort.trim() || undefined,
      },
      launcher: draft.launcher.trim() || undefined,
      aliases: draft.aliases.split(",").map((s) => s.trim()).filter(Boolean),
      max_concurrent_tasks: Math.max(0, draft.maxConcurrent || 0),
    };
    setBusy(true);
    try {
      await saveExecutionPool(payload, view?.revision);
      toast(t("execution.pool_saved", { pool: payload.name || targetID }), "ok");
      setSelectedID(targetID);
      setDirty(false);
      reload();
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  };

  const handleDelete = async (id: string) => {
    if (!view) return;
    setBusy(true);
    try {
      await deleteExecutionPool(id, view.revision);
      toast(t("execution.pool_deleted", { pool: id }), "ok");
      reload();
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  };

  const handleRollback = async (rev?: number) => {
    setBusy(true);
    try {
      await rollbackExecutionPools(rev);
      toast(t("execution.pool_rolled_back"), "ok");
      reload();
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  };

  const handleTestResolve = async () => {
    if (!selectedPool) return;
    setResolving(true);
    try {
      const res = await resolveExecutionPool({ pool: selectedPool.id });
      setResolveResult(res);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setResolving(false);
    }
  };

  const toggleMachine = (mid: string) => {
    if (!draft) return;
    const has = draft.machines.includes(mid);
    patch({ machines: has ? draft.machines.filter((x) => x !== mid) : [...draft.machines, mid] });
  };

  return (
    <div className="flex flex-col gap-3">
      {error && <SettingsHint alert>{error}</SettingsHint>}
      {!view && !error && <Loading />}

      {view && (
        <div className="grid grid-cols-1 overflow-hidden rounded-card border border-line bg-surface md:grid-cols-[240px_minmax(0,1fr)]">
          {/* Left rail: minimal pool list */}
          <div className="flex flex-col border-b border-line bg-inset/40 md:border-b-0 md:border-r">
            <div className="flex items-center justify-between border-b border-line/70 px-3.5 py-2.5">
              <span className="text-submeta font-medium text-ink-2">{t("execution.pools_title")}</span>
              <Button
                tone="accent"
                size="sm"
                icon="plus"
                disabled={busy}
                onClick={() => setSelectedID("__new__")}
              >
                {t("execution.pool_add")}
              </Button>
            </div>

            <div className="flex flex-col p-1.5">
              {view.pools.length === 0 && (
                <div className="px-2.5 py-4 text-submeta text-ink-3">{t("execution.pools_empty")}</div>
              )}
              {view.pools.map((p) => {
                const active = selectedID === p.id;
                const ready = (p.kind || "node") === "api" || p.ready_machines.length > 0;
                return (
                  <button
                    key={p.id}
                    type="button"
                    data-pool={p.id}
                    onClick={() => setSelectedID(p.id)}
                    className={`flex flex-col gap-0.5 rounded-control px-2.5 py-2 text-left transition-colors ${
                      active ? "bg-surface shadow-sm ring-1 ring-line" : "hover:bg-surface/60"
                    }`}
                  >
                    <div className="flex items-center gap-2">
                      <span className={`h-2 w-2 shrink-0 rounded-full ${ready ? "bg-emerald-500" : "bg-ink-3/40"}`} />
                      <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{p.name || p.id}</span>
                      {!p.materialized && (
                        <span className="shrink-0 text-[11px] text-ink-3">{t("execution.pool_legacy_badge")}</span>
                      )}
                    </div>
                    <div className="truncate pl-4 text-submeta text-ink-3">{poolSubtitle(p)}</div>
                  </button>
                );
              })}
            </div>
          </div>

          {/* Right pane: clean inline pool editor */}
          <div className="flex flex-col p-5">
            {!draft ? (
              <div className="flex flex-1 flex-col items-center justify-center gap-3 py-12 text-center">
                <div className="text-meta text-ink-2">{t("execution.pools_empty")}</div>
                <Button tone="accent" size="sm" icon="plus" onClick={() => setSelectedID("__new__")}>
                  {t("execution.pool_add")}
                </Button>
              </div>
            ) : (
              <div className="flex flex-col gap-5">
                {/* Header */}
                <div className="flex flex-wrap items-center gap-2 border-b border-line/70 pb-3.5">
                  <div className="min-w-0 flex-1">
                    <div className="text-[15px] font-semibold text-ink">
                      {draft.isNew ? t("execution.pool_new_title") : (draft.name || draft.id)}
                    </div>
                    <div className="text-submeta text-ink-3">
                      {draft.isNew
                        ? t("execution.pool_new_hint")
                        : !draft.materialized
                          ? t("execution.pool_legacy_hint")
                          : `${draft.id} · ${draft.maxConcurrent > 0 ? t("execution.pool_slots_capped", { active: selectedPool?.active_tasks ?? 0, max: draft.maxConcurrent }) : t("execution.pool_slots_unlimited", { active: selectedPool?.active_tasks ?? 0 })}`}
                    </div>
                  </div>
                  <div className="flex items-center gap-1.5">
                    {!draft.isNew && draft.materialized && (
                      <Button tone="quiet" size="sm" disabled={busy} onClick={() => handleDelete(draft.id)}>
                        {draft.legacyRef ? t("execution.pool_revert") : t("execution.channel_delete")}
                      </Button>
                    )}
                    <Button
                      tone="accent"
                      size="sm"
                      disabled={busy || (!dirty && draft.materialized)}
                      onClick={handleSave}
                    >
                      {draft.isNew || draft.materialized ? t("execution.channel_save") : t("execution.pool_save_custom")}
                    </Button>
                  </div>
                </div>

                {/* 1. Identity */}
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <label className="flex flex-col gap-1 text-submeta text-ink-2">
                    <span>{t("execution.channel_display_name")}</span>
                    <input
                      className={inputCls}
                      value={draft.name}
                      onChange={(e) => patch({ name: e.target.value })}
                      placeholder={t("execution.pool_name_placeholder")}
                    />
                  </label>
                  <label className="flex flex-col gap-1 text-submeta text-ink-2">
                    <span>{t("execution.pool_kind")}</span>
                    <select
                      className={inputCls}
                      value={draft.kind}
                      onChange={(e) => patch({ kind: e.target.value as ExecutionPoolKind })}
                    >
                      <option value="node">{t("execution.pool_kind_node")}</option>
                      <option value="api">{t("execution.pool_kind_api")}</option>
                    </select>
                  </label>
                </div>

                {/* 2. Model selection (dropdowns backed by live catalog) */}
                <div className="flex flex-col gap-2.5">
                  <div className="text-submeta font-medium text-ink-2">{t("execution.pool_section_model")}</div>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    {draft.kind === "node" && (
                      <label className="flex flex-col gap-1 text-submeta text-ink-3">
                        <span>{t("execution.runtime")}</span>
                        <select
                          className={inputCls}
                          value={draft.runtime}
                          onChange={(e) => patch({ runtime: e.target.value, launcher: "" })}
                        >
                          <option value="">{t("execution.automatic")}</option>
                          {runtimeOptions.map((r) => (
                            <option key={r} value={r}>{runtimeLabel(r)}</option>
                          ))}
                        </select>
                      </label>
                    )}
                    <label className="flex flex-col gap-1 text-submeta text-ink-3">
                      <span>{t("execution.channel")}</span>
                      <select
                        className={inputCls}
                        value={draft.channel}
                        onChange={(e) => patch({ channel: e.target.value, launcher: "" })}
                      >
                        <option value="">{t("execution.automatic")}</option>
                        {channelOptions.map((c) => (
                          <option key={c.value} value={c.value}>{c.label}</option>
                        ))}
                      </select>
                    </label>
                    <label className="flex flex-col gap-1 text-submeta text-ink-3">
                      <span>{t("execution.model")}</span>
                      {modelOptions.length > 0 ? (
                        <select
                          className={inputCls}
                          value={draft.model}
                          onChange={(e) => patch({ model: e.target.value })}
                        >
                          <option value="">{t("execution.model_default")}</option>
                          {modelOptions.map((m) => (
                            <option key={m.id} value={m.id}>{m.name}</option>
                          ))}
                        </select>
                      ) : (
                        <input
                          className={inputCls}
                          value={draft.model}
                          onChange={(e) => patch({ model: e.target.value })}
                          placeholder={t("execution.model_default")}
                        />
                      )}
                    </label>
                    <label className="flex flex-col gap-1 text-submeta text-ink-3">
                      <span>{t("execution.effort")}</span>
                      <select
                        className={inputCls}
                        value={draft.effort}
                        onChange={(e) => patch({ effort: e.target.value })}
                      >
                        <option value="">{t("execution.automatic")}</option>
                        {effortOptions.map((ef) => (
                          <option key={ef} value={ef}>{ef}</option>
                        ))}
                      </select>
                    </label>
                  </div>
                </div>

                {/* 3. Machines & concurrency */}
                {draft.kind === "node" && (
                  <div className="flex flex-col gap-2.5">
                    <div className="flex items-center justify-between">
                      <span className="text-submeta font-medium text-ink-2">{t("execution.pool_section_machines")}</span>
                      <div className="inline-flex rounded-control bg-inset p-0.5 text-submeta">
                        <button
                          type="button"
                          onClick={() => patch({ memberMode: "auto_matching" })}
                          className={`rounded-[6px] px-2.5 py-1 transition-colors ${
                            draft.memberMode === "auto_matching" ? "bg-surface font-medium text-ink shadow-xs" : "text-ink-3 hover:text-ink"
                          }`}
                        >
                          {t("execution.pool_members_auto_short")}
                        </button>
                        <button
                          type="button"
                          onClick={() => patch({ memberMode: "explicit" })}
                          className={`rounded-[6px] px-2.5 py-1 transition-colors ${
                            draft.memberMode === "explicit" ? "bg-surface font-medium text-ink shadow-xs" : "text-ink-3 hover:text-ink"
                          }`}
                        >
                          {t("execution.pool_members_explicit_label")}
                        </button>
                      </div>
                    </div>

                    {draft.memberMode === "explicit" ? (
                      <div className="flex flex-col divide-y divide-line/50 rounded-control border border-line/70 bg-inset/30">
                        {machines.length === 0 && (
                          <div className="px-3 py-2.5 text-submeta text-ink-3">{t("execution.pool_no_machines_connected")}</div>
                        )}
                        {machines.map((m) => {
                          const checked = draft.machines.includes(m.id);
                          return (
                            <label key={m.id} className="flex cursor-pointer items-center gap-2.5 px-3 py-2 text-meta text-ink hover:bg-surface/60">
                              <input type="checkbox" checked={checked} onChange={() => toggleMachine(m.id)} />
                              <span className={`h-2 w-2 rounded-full ${m.online ? "bg-emerald-500" : "bg-ink-3/40"}`} />
                              <span className="flex-1 truncate">{m.name || m.id}</span>
                              <span className="font-mono text-submeta text-ink-3">{m.id}</span>
                            </label>
                          );
                        })}
                      </div>
                    ) : (
                      <div className="rounded-control bg-inset/50 px-3 py-2 text-submeta text-ink-3">
                        {(selectedPool?.ready_machines.length ?? 0) > 0
                          ? t("execution.pool_auto_ready_list", {
                              machines: selectedPool!.ready_machines.map((id) => machines.find((m) => m.id === id)?.name || id).join(", "),
                            })
                          : t("execution.pool_auto_empty_hint")}
                      </div>
                    )}

                    <label className="flex items-center justify-between gap-3 pt-1 text-submeta text-ink-2">
                      <span>{t("execution.pool_max_concurrent")}</span>
                      <input
                        className="h-8 w-24 rounded-control bg-field px-2.5 text-right text-meta text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)]"
                        type="number"
                        min={0}
                        max={1000}
                        value={draft.maxConcurrent}
                        onChange={(e) => patch({ maxConcurrent: Math.max(0, Number.parseInt(e.target.value, 10) || 0) })}
                      />
                    </label>
                  </div>
                )}

                {/* Collapsible advanced: ID, aliases, test resolve, rollback */}
                <div className="border-t border-line/60 pt-3">
                  <button
                    type="button"
                    onClick={() => setShowAdvanced((v) => !v)}
                    className="text-submeta text-ink-3 hover:text-ink"
                  >
                    {showAdvanced ? `▾ ${t("execution.pool_advanced_hide")}` : `▸ ${t("execution.pool_advanced_show")}`}
                  </button>
                  {showAdvanced && (
                    <div className="mt-3 flex flex-col gap-3">
                      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                        <label className="flex flex-col gap-1 text-submeta text-ink-3">
                          <span>ID</span>
                          <input
                            className={inputCls}
                            disabled={!draft.isNew}
                            value={draft.id}
                            onChange={(e) => patch({ id: e.target.value })}
                            placeholder={slugifyPoolID(draft.name)}
                          />
                        </label>
                        <label className="flex flex-col gap-1 text-submeta text-ink-3">
                          <span>{t("execution.pool_aliases")}</span>
                          <input
                            className={inputCls}
                            value={draft.aliases}
                            onChange={(e) => patch({ aliases: e.target.value })}
                            placeholder="strong, standard"
                          />
                        </label>
                      </div>
                      <div className="flex flex-wrap items-center gap-2">
                        {!draft.isNew && (
                          <Button tone="secondary" size="sm" disabled={resolving} onClick={handleTestResolve}>
                            {t("execution.pool_test")}
                          </Button>
                        )}
                        {view.rollbacks.length > 0 && (
                          <Button tone="quiet" size="sm" disabled={busy} onClick={() => handleRollback()}>
                            {t("execution.undo_last")} ({ago(view.rollbacks[0].at)})
                          </Button>
                        )}
                      </div>
                      {resolveResult && (
                        <div className="rounded-control bg-inset px-3 py-2 font-mono text-submeta text-ink-2">
                          {resolveResult.verdict.level} · {resolveResult.machine || "api"} · {resolveResult.launcher || resolveResult.spec.channel || "-"} · {resolveResult.spec.model || "default"} ({resolveResult.reason})
                          {(resolveResult.verdict.reasons?.length ?? 0) > 0 && (
                            <div className="mt-1 font-sans text-red">{resolveResult.verdict.reasons![0].text}</div>
                          )}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
