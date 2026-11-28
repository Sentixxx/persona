// Settings › Models › Execution Pools (docs/assistant/execution-pools.md): named capability pools across computers,
// showing both materialized pools and lazily auto-migrated legacy tiers / direct-API purposes with live readiness,
// concurrency slots, interactive dry-run resolution, Materialize-on-Write editing, and undoable rollback.
import { useEffect, useId, useState } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { isRevisionConflict, runtimeLabel } from "../../lib/execution";
import {
  deleteExecutionPool, executionPools, resolveExecutionPool, rollbackExecutionPools, saveExecutionPool,
  type ExecutionPoolCatalogView, type ExecutionPoolConfig, type ExecutionPoolKind, type ExecutionPoolMemberMode,
  type ExecutionPoolResolveResult, type ExecutionPoolView,
} from "../../lib/execution-pools";
import { ago } from "../../lib/format";
import { useStore } from "../../lib/store";
import { Button, Dialog, Loading, Pill, toast } from "../../ui/atoms";
import { Group, SettingsHint } from "./SettingsParts";

const POOL_ID_RE = /^[a-z0-9][a-z0-9_-]{0,31}$/;
const field = "h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

const emptyPool = (): ExecutionPoolConfig => ({
  id: "",
  name: "",
  description: "",
  kind: "node",
  member_mode: "auto_matching",
  machines: [],
  spec: { runtime: "claude", channel: "", model: "", effort: "" },
  launcher: "",
  aliases: [],
  max_concurrent_tasks: 0,
});

function sourceTone(p: ExecutionPoolView): "green" | "orange" | undefined {
  if (p.materialized) return "green";
  return "orange";
}

function sourceLabel(p: ExecutionPoolView): string {
  if (p.materialized) return t("execution.pool_source_saved");
  if (p.source === "legacy_tier") return t("execution.pool_source_legacy_tier");
  if (p.source === "legacy_purpose") return t("execution.pool_source_legacy_purpose");
  return t("execution.pool_source_saved");
}

function specSummary(p: ExecutionPoolConfig): string {
  const parts: string[] = [];
  if (p.spec?.runtime) parts.push(runtimeLabel(p.spec.runtime));
  if (p.spec?.channel) parts.push(p.spec.channel);
  if (p.spec?.model) parts.push(p.spec.model);
  if (p.spec?.effort) parts.push(p.spec.effort);
  if (parts.length === 0 && p.launcher) parts.push(p.launcher);
  const extra = (p.candidates?.length ?? 0) > 1 ? ` (+${(p.candidates?.length ?? 1) - 1})` : "";
  return (parts.join(" · ") || p.launcher || "-") + extra;
}

export function ExecutionPoolsCard() {
  const machines = useStore((s) => s.machines);
  const [view, setView] = useState<ExecutionPoolCatalogView | null>(null);
  const [error, setError] = useState("");
  const [missing, setMissing] = useState(false);
  const [editing, setEditing] = useState<{ pool: ExecutionPoolConfig; isNew: boolean; materialized: boolean } | null>(null);
  const [resolving, setResolving] = useState<{ pool: ExecutionPoolView; result: ExecutionPoolResolveResult | null; sticky: string; loading: boolean; error: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [round, setRound] = useState(0);
  const reload = () => setRound((n) => n + 1);

  useEffect(() => {
    let live = true;
    executionPools()
      .then((v) => live && (setView({ revision: v.revision ?? 0, pools: v.pools ?? [], rollbacks: v.rollbacks ?? [] }), setError("")))
      .catch((e) => {
        if (!live) return;
        if (e instanceof ApiError && e.status === 404) setMissing(true);
        else setError(errorText(e));
      });
    return () => {
      live = false;
    };
  }, [round]);

  if (missing) return null;

  const failed = (e: unknown) => {
    if (isRevisionConflict(e)) {
      toast(t("execution.pool_conflict"), "error");
      reload();
    } else {
      toast(errorText(e), "error");
    }
  };

  const handleSave = async (draft: ExecutionPoolConfig) => {
    setBusy(true);
    try {
      await saveExecutionPool(draft, view?.revision);
      toast(t("execution.pool_saved", { pool: draft.id }), "ok");
      setEditing(null);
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

  const handleRollback = async (revision?: number) => {
    setBusy(true);
    try {
      await rollbackExecutionPools(revision);
      toast(t("execution.pool_rolled_back"), "ok");
      reload();
    } catch (e) {
      failed(e);
    } finally {
      setBusy(false);
    }
  };

  const runResolve = async (pool: ExecutionPoolView, sticky: string) => {
    setResolving({ pool, result: null, sticky, loading: true, error: "" });
    try {
      const result = await resolveExecutionPool({
        pool: pool.id,
        ...(sticky ? { sticky_machine: sticky } : {}),
      });
      setResolving({ pool, result, sticky, loading: false, error: "" });
    } catch (e) {
      setResolving({ pool, result: null, sticky, loading: false, error: errorText(e) });
    }
  };

  const machineName = (id: string) => machines.find((d) => d.id === id)?.name || id;

  return (
    <>
      <Group
        title={t("execution.pools_title")}
        footer={t("execution.pools_footer")}
        anchor="execution-pools"
        right={
          <div className="flex items-center gap-1.5">
            {(view?.rollbacks.length ?? 0) > 0 && (
              <Button tone="secondary" size="sm" disabled={busy} onClick={() => handleRollback()}>
                {t("execution.undo_last")}
              </Button>
            )}
            <Button tone="accent" size="sm" icon="plus" disabled={busy} onClick={() => setEditing({ pool: emptyPool(), isNew: true, materialized: false })}>
              {t("execution.pool_add")}
            </Button>
          </div>
        }
      >
        {!view && !error && <Loading />}
        {error && <SettingsHint alert>{error}</SettingsHint>}
        {view && view.pools.length === 0 && <SettingsHint>{t("execution.pools_empty")}</SettingsHint>}
        {view?.pools.map((p) => {
          const isNode = (p.kind ?? "node") === "node";
          const slotText = p.max_concurrent_tasks
            ? t("execution.pool_slots_capped", { active: p.active_tasks, max: p.max_concurrent_tasks })
            : t("execution.pool_slots_unlimited", { active: p.active_tasks });
          return (
            <div key={p.id} data-pool={p.id} className="flex flex-col gap-1.5 px-4 py-3">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-meta font-medium text-ink">{p.name || p.id}</span>
                <span className="font-mono text-submeta text-ink-3">{p.id}</span>
                <Pill tone={sourceTone(p)} size="sm">{sourceLabel(p)}</Pill>
                <Pill size="sm">{isNode ? t("execution.pool_kind_node") : t("execution.pool_kind_api")}</Pill>
                <span className="flex-1" />
                <div className="flex items-center gap-1.5">
                  <Button tone="quiet" size="sm" onClick={() => runResolve(p, "")}>
                    {t("execution.pool_test")}
                  </Button>
                  <Button size="sm" onClick={() => setEditing({ pool: p, isNew: false, materialized: p.materialized })}>
                    {p.materialized ? t("execution.channel_edit") : t("execution.pool_materialize")}
                  </Button>
                  {p.materialized && (
                    <Button tone="quiet" size="sm" disabled={busy} onClick={() => handleDelete(p.id)}>
                      {p.legacy_ref ? t("execution.pool_revert") : t("execution.channel_delete")}
                    </Button>
                  )}
                </div>
              </div>
              {p.description && <div className="text-submeta text-ink-2">{p.description}</div>}
              <div className="flex flex-wrap items-center gap-2 text-submeta text-ink-3">
                <span>{specSummary(p)}</span>
                <span>·</span>
                <span>{slotText}</span>
                {isNode && (
                  <>
                    <span>·</span>
                    <span>
                      {p.member_mode === "explicit"
                        ? t("execution.pool_members_explicit", { count: p.machines?.length ?? 0 })
                        : t("execution.pool_members_auto")}
                    </span>
                  </>
                )}
              </div>
              {isNode && (
                <div className="flex flex-wrap gap-1">
                  {p.ready_machines.length > 0 ? p.ready_machines.map((m) => (
                    <Pill key={m} tone="green" size="sm">{machineName(m)}</Pill>
                  )) : (
                    <Pill tone="orange" size="sm">{t("execution.pool_no_ready")}</Pill>
                  )}
                  {(p.aliases?.length ?? 0) > 0 && p.aliases!.map((a) => (
                    <Pill key={a} size="sm">{t("execution.pool_alias", { alias: a })}</Pill>
                  ))}
                </div>
              )}
            </div>
          );
        })}
        {(view?.rollbacks.length ?? 0) > 0 && (
          <div className="border-t border-line/60 px-4 py-2.5 text-submeta text-ink-3">
            {t("execution.point_meta", { revision: view!.revision, when: ago(view!.rollbacks[0].at) })}
          </div>
        )}
      </Group>

      {editing && (
        <PoolEditorDialog
          initial={editing.pool}
          isNew={editing.isNew}
          materialized={editing.materialized}
          busy={busy}
          devices={machines}
          onClose={() => setEditing(null)}
          onSave={handleSave}
        />
      )}

      {resolving && (
        <Dialog open onClose={() => setResolving(null)} title={t("execution.pool_resolve_title", { pool: resolving.pool.id })} width={460}>
          <div className="flex flex-col gap-3">
            {(resolving.pool.kind ?? "node") === "node" && (
              <label className="flex flex-col gap-1 text-submeta text-ink-2">
                <span>{t("execution.pool_sticky_machine")}</span>
                <select
                  className={field}
                  value={resolving.sticky}
                  onChange={(e) => runResolve(resolving.pool, e.target.value)}
                >
                  <option value="">{t("execution.automatic")}</option>
                  {machines.map((d) => (
                    <option key={d.id} value={d.id}>{d.name || d.id} ({d.online ? "online" : "offline"})</option>
                  ))}
                </select>
              </label>
            )}
            {resolving.loading && <Loading />}
            {resolving.error && <SettingsHint alert>{resolving.error}</SettingsHint>}
            {resolving.result && (
              <div className="flex flex-col gap-2 rounded-control bg-inset p-3 text-submeta">
                <div className="flex flex-wrap items-center gap-2">
                  <Pill tone={resolving.result.verdict.level === "allowed" ? "green" : resolving.result.verdict.level === "notice" ? "orange" : "red"} size="sm">
                    {resolving.result.verdict.level}
                  </Pill>
                  <span className="font-medium text-ink">
                    {resolving.result.machine ? machineName(resolving.result.machine) : t("execution.pool_kind_api")}
                  </span>
                  {resolving.result.sticky_hit && <Pill tone="green" size="sm">sticky</Pill>}
                  <span className="text-ink-3">({resolving.result.reason})</span>
                </div>
                <div className="font-mono text-ink-2">
                  {[resolving.result.launcher, resolving.result.spec.runtime, resolving.result.spec.channel, resolving.result.spec.model, resolving.result.spec.effort].filter(Boolean).join(" · ")}
                </div>
                {(resolving.result.verdict.reasons?.length ?? 0) > 0 && (
                  <div className="text-red">{resolving.result.verdict.reasons![0].text}</div>
                )}
              </div>
            )}
            <div className="flex justify-end">
              <Button tone="quiet" onClick={() => setResolving(null)}>{t("common.close")}</Button>
            </div>
          </div>
        </Dialog>
      )}
    </>
  );
}

function PoolEditorDialog({
  initial, isNew, materialized, busy, devices, onClose, onSave,
}: {
  initial: ExecutionPoolConfig;
  isNew: boolean;
  materialized: boolean;
  busy: boolean;
  devices: { id: string; name?: string; online?: boolean }[];
  onClose: () => void;
  onSave: (draft: ExecutionPoolConfig) => void;
}) {
  const idInput = useId();
  const [id, setId] = useState(initial.id || "");
  const [name, setName] = useState(initial.name || "");
  const [description, setDescription] = useState(initial.description || "");
  const [kind, setKind] = useState<ExecutionPoolKind>(initial.kind || "node");
  const [memberMode, setMemberMode] = useState<ExecutionPoolMemberMode>(initial.member_mode || "auto_matching");
  const [machines, setMachines] = useState<string[]>(initial.machines ?? []);
  const [runtime, setRuntime] = useState(initial.spec?.runtime || "");
  const [channel, setChannel] = useState(initial.spec?.channel || "");
  const [launcher, setLauncher] = useState(initial.launcher || "");
  const [model, setModel] = useState(initial.spec?.model || "");
  const [effort, setEffort] = useState(initial.spec?.effort || "");
  const [aliases, setAliases] = useState((initial.aliases ?? []).join(", "));
  const [maxConc, setMaxConc] = useState(String(initial.max_concurrent_tasks ?? 0));
  const [err, setErr] = useState("");

  const toggleMachine = (mid: string) => {
    setMachines((cur) => (cur.includes(mid) ? cur.filter((x) => x !== mid) : [...cur, mid]));
  };

  const submit = () => {
    const cleanID = id.trim();
    if (!POOL_ID_RE.test(cleanID)) {
      setErr(t("execution.pool_err_id"));
      return;
    }
    if (kind === "node" && memberMode === "explicit" && machines.length === 0) {
      setErr(t("execution.pool_err_machines"));
      return;
    }
    if (!launcher.trim() && !runtime.trim() && !channel.trim() && !model.trim()) {
      setErr(t("execution.pool_err_target"));
      return;
    }
    setErr("");
    onSave({
      id: cleanID,
      name: name.trim() || cleanID,
      description: description.trim(),
      kind,
      member_mode: kind === "node" ? memberMode : undefined,
      machines: kind === "node" && memberMode === "explicit" ? machines : undefined,
      spec: {
        runtime: runtime.trim() || undefined,
        channel: channel.trim() || undefined,
        model: model.trim() || undefined,
        effort: effort.trim() || undefined,
      },
      launcher: launcher.trim() || undefined,
      aliases: aliases.split(",").map((s) => s.trim()).filter(Boolean),
      max_concurrent_tasks: Math.max(0, Number.parseInt(maxConc, 10) || 0),
    });
  };

  return (
    <Dialog
      open
      onClose={onClose}
      title={isNew ? t("execution.pool_new_title") : materialized ? t("execution.pool_edit_title", { pool: initial.id }) : t("execution.pool_materialize_title", { pool: initial.id })}
      width={500}
    >
      <div className="flex max-h-[75vh] flex-col gap-3 overflow-y-auto pr-1">
        {err && <SettingsHint alert>{err}</SettingsHint>}
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>ID</span>
            <input id={idInput} className={field} disabled={!isNew} value={id} onChange={(e) => setId(e.target.value)} placeholder="coding-pool" />
          </label>
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.channel_display_name")}</span>
            <input className={field} value={name} onChange={(e) => setName(e.target.value)} placeholder="Main Coding Pool" />
          </label>
        </div>
        <label className="flex flex-col gap-1 text-submeta text-ink-2">
          <span>{t("execution.pool_description")}</span>
          <input className={field} value={description} onChange={(e) => setDescription(e.target.value)} />
        </label>
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.pool_kind")}</span>
            <select className={field} value={kind} onChange={(e) => setKind(e.target.value as ExecutionPoolKind)}>
              <option value="node">{t("execution.pool_kind_node")}</option>
              <option value="api">{t("execution.pool_kind_api")}</option>
            </select>
          </label>
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.pool_max_concurrent")}</span>
            <input className={field} type="number" min={0} max={1000} value={maxConc} onChange={(e) => setMaxConc(e.target.value)} />
          </label>
        </div>
        {kind === "node" && (
          <div className="flex flex-col gap-2">
            <label className="flex flex-col gap-1 text-submeta text-ink-2">
              <span>{t("execution.pool_member_mode")}</span>
              <select className={field} value={memberMode} onChange={(e) => setMemberMode(e.target.value as ExecutionPoolMemberMode)}>
                <option value="auto_matching">{t("execution.pool_members_auto")}</option>
                <option value="explicit">{t("execution.pool_members_explicit_label")}</option>
              </select>
            </label>
            {memberMode === "explicit" && (
              <div className="flex flex-wrap gap-1.5 rounded-control bg-inset p-2.5">
                {devices.map((d) => {
                  const on = machines.includes(d.id);
                  return (
                    <Button key={d.id} size="sm" tone={on ? "accent" : "quiet"} onClick={() => toggleMachine(d.id)}>
                      {d.name || d.id}
                    </Button>
                  );
                })}
                {devices.length === 0 && <span className="text-submeta text-ink-3">{t("execution.scope_none")}</span>}
              </div>
            )}
          </div>
        )}
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.runtime")}</span>
            <input className={field} value={runtime} onChange={(e) => setRuntime(e.target.value)} placeholder="claude / codex / agy" />
          </label>
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.channel")}</span>
            <input className={field} value={channel} onChange={(e) => setChannel(e.target.value)} placeholder="native:claude / gw" />
          </label>
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.model")}</span>
            <input className={field} value={model} onChange={(e) => setModel(e.target.value)} placeholder="model id" />
          </label>
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.effort")}</span>
            <input className={field} value={effort} onChange={(e) => setEffort(e.target.value)} placeholder="low / medium / high" />
          </label>
        </div>
        <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.binding_alias")}</span>
            <input className={field} value={launcher} onChange={(e) => setLauncher(e.target.value)} placeholder="optional launcher alias" />
          </label>
          <label className="flex flex-col gap-1 text-submeta text-ink-2">
            <span>{t("execution.pool_aliases")}</span>
            <input className={field} value={aliases} onChange={(e) => setAliases(e.target.value)} placeholder="strong, standard" />
          </label>
        </div>
        <div className="flex justify-end gap-2 pt-2">
          <Button tone="quiet" onClick={onClose}>{t("common.cancel")}</Button>
          <Button tone="accent" disabled={busy} onClick={submit}>{t("execution.channel_save")}</Button>
        </div>
      </div>
    </Dialog>
  );
}
