// Settings › Assistant › Supervision › Project Master routing, Execution Pool binding & stateless session triage.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, errorText } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { composing } from "../../lib/send-history";
import { useStore } from "../../lib/store";
import { Button, Loading, toast } from "../../ui/atoms";
import { cleanContextDirPattern } from "./ContextDirFilterSettings";
import { Group, Pill, Row, settingsInputClass, Switch } from "./SettingsParts";

export interface SessionRouteRule {
  id?: string;
  machine_id: string;
  pattern: string;
  direction_id: string;
  pool_id?: string;
  enabled: boolean;
  priority?: number;
}

export interface SessionRoutingConfig {
  enabled: boolean;
  hide_routed_from_main: boolean;
  auto_triage: boolean;
  kb_project_fallback: boolean;
  triage_pool_id?: string;
  rules: SessionRouteRule[];
}

export interface RoutedLeaderSummary {
  id: string;
  name: string;
  project?: string;
  ended?: boolean;
}

export interface RoutedPoolSummary {
  id: string;
  name: string;
  kind: string;
}

export interface SessionRoutingResponse {
  config: SessionRoutingConfig;
  leaders: RoutedLeaderSummary[];
  api_pools?: RoutedPoolSummary[];
  node_pools?: RoutedPoolSummary[];
  can_write?: boolean;
}

export interface SessionTriageClassification {
  machine_id: string;
  session_id: string;
  direction_id?: string;
  category: string;
  topic?: string;
  urgency: string;
  action: string;
  summary?: string;
  source: string;
}

export interface RoutedSessionRow {
  machine_id: string;
  session_id: string;
  title: string;
  cwd?: string;
  state: string;
  direction_id: string;
  direction_name?: string;
  default_pool?: string;
  source: string;
  matched_pattern?: string;
  hidden_from_main: boolean;
  classification?: SessionTriageClassification;
}

export function validateSessionRoutePattern(raw: string, machineId: string, existing: SessionRouteRule[]): string {
  const p = cleanContextDirPattern(raw);
  if (!p) return "";
  if (!p.startsWith("/") && !p.startsWith("~/") && !p.startsWith("*")) {
    return t("settings-routing.err_pattern");
  }
  if (p === "/" || p === "~" || p === "*" || p === "**" || p === "/*") {
    return t("settings-routing.err_pattern");
  }
  const targetMachine = machineId.trim() || "*";
  if (existing.some((r) => (r.machine_id || "*") === targetMachine && cleanContextDirPattern(r.pattern) === p)) {
    return t("settings-routing.err_duplicate");
  }
  return "";
}

export function SessionRoutingSettings({ manager }: { manager?: string }) {
  const machines = useStore((s) => s.machines);
  const [config, setConfig] = useState<SessionRoutingConfig | null>(null);
  const [leaders, setLeaders] = useState<RoutedLeaderSummary[]>([]);
  const [apiPools, setApiPools] = useState<RoutedPoolSummary[]>([]);
  const [nodePools, setNodePools] = useState<RoutedPoolSummary[]>([]);
  const [canWrite, setCanWrite] = useState(true);
  const [error, setError] = useState("");
  const [unsupported, setUnsupported] = useState(false);
  const [reload, setReload] = useState(0);
  const [busy, setBusy] = useState(false);

  // Add-rule form state.
  const [machineId, setMachineId] = useState("*");
  const [directionId, setDirectionId] = useState("");
  const [poolId, setPoolId] = useState("");
  const [pattern, setPattern] = useState("");

  // Live preview state.
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewBusy, setPreviewBusy] = useState(false);
  const [previewRows, setPreviewRows] = useState<RoutedSessionRow[]>([]);

  const scopedApi = <T,>(path: string, init?: Parameters<typeof api<T>>[1]) =>
    api<T>(path, manager ? { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager } } : init);

  useEffect(() => {
    let dead = false;
    setError("");
    setUnsupported(false);
    scopedApi<SessionRoutingResponse>("/assistant/routing")
      .then((r) => {
        if (dead) return;
        const cfg = r.config ?? {
          enabled: false,
          hide_routed_from_main: false,
          auto_triage: false,
          kb_project_fallback: false,
          triage_pool_id: "",
          rules: [],
        };
        const activeLeaders = Array.isArray(r.leaders) ? r.leaders : [];
        setConfig({
          enabled: Boolean(cfg.enabled),
          hide_routed_from_main: Boolean(cfg.hide_routed_from_main),
          auto_triage: Boolean(cfg.auto_triage),
          kb_project_fallback: Boolean(cfg.kb_project_fallback),
          triage_pool_id: cfg.triage_pool_id ?? "",
          rules: Array.isArray(cfg.rules) ? cfg.rules : [],
        });
        setLeaders(activeLeaders);
        setApiPools(Array.isArray(r.api_pools) ? r.api_pools : []);
        setNodePools(Array.isArray(r.node_pools) ? r.node_pools : []);
        setCanWrite(r.can_write !== false);
        setDirectionId((prev) => prev || activeLeaders[0]?.id || "");
      })
      .catch((e) => {
        if (dead) return;
        if (e instanceof ApiError && e.status === 404) setUnsupported(true);
        else setError(errorText(e));
      });
    return () => {
      dead = true;
    };
  }, [manager, reload]);

  const readOnly = !canWrite;

  const save = async (next: SessionRoutingConfig) => {
    if (busy || readOnly) return false;
    const before = config;
    setBusy(true);
    try {
      const saved = await scopedApi<SessionRoutingResponse>("/assistant/routing", { method: "PUT", json: next });
      setConfig({
        enabled: Boolean(saved.config?.enabled),
        hide_routed_from_main: Boolean(saved.config?.hide_routed_from_main),
        auto_triage: Boolean(saved.config?.auto_triage),
        kb_project_fallback: Boolean(saved.config?.kb_project_fallback),
        triage_pool_id: saved.config?.triage_pool_id ?? "",
        rules: Array.isArray(saved.config?.rules) ? saved.config.rules : [],
      });
      if (Array.isArray(saved.leaders)) setLeaders(saved.leaders);
      if (Array.isArray(saved.api_pools)) setApiPools(saved.api_pools);
      if (Array.isArray(saved.node_pools)) setNodePools(saved.node_pools);
      toast(t("settings-routing.saved"), "ok");
      return true;
    } catch (e) {
      setConfig(before);
      toast(t("settings-routing.save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      setBusy(false);
    }
  };

  const loadPreview = async () => {
    if (previewBusy) return;
    setPreviewBusy(true);
    try {
      const res = await scopedApi<{ sessions: RoutedSessionRow[] }>("/assistant/routing/sessions");
      setPreviewRows(Array.isArray(res.sessions) ? res.sessions : []);
      setPreviewOpen(true);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setPreviewBusy(false);
    }
  };

  const runDryTriage = async () => {
    if (previewBusy || readOnly) return;
    setPreviewBusy(true);
    try {
      const res = await scopedApi<{ evaluated: number; cached: number }>("/assistant/routing/triage", {
        method: "POST",
        json: { dry_run: true, limit: 12 },
      });
      toast(t("settings-routing.triage_done", { evaluated: res.evaluated ?? 0, cached: res.cached ?? 0 }), "ok");
      const preview = await scopedApi<{ sessions: RoutedSessionRow[] }>("/assistant/routing/sessions");
      setPreviewRows(Array.isArray(preview.sessions) ? preview.sessions : []);
      setPreviewOpen(true);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setPreviewBusy(false);
    }
  };

  const patternErr = config ? validateSessionRoutePattern(pattern, machineId, config.rules) : "";
  const canAdd = Boolean(config && !busy && !readOnly && cleanContextDirPattern(pattern) && !patternErr);

  const handleAddRule = async () => {
    if (!config || !canAdd) return;
    const cleaned = cleanContextDirPattern(pattern);
    const nextRule: SessionRouteRule = {
      machine_id: machineId.trim() || "*",
      pattern: cleaned,
      direction_id: directionId.trim(),
      ...(poolId.trim() ? { pool_id: poolId.trim() } : {}),
      enabled: true,
    };
    const ok = await save({ ...config, rules: [...config.rules, nextRule] });
    if (ok) setPattern("");
  };

  const handleToggleRule = (index: number, enabled: boolean) => {
    if (!config) return;
    const nextRules = config.rules.map((r, i) => (i === index ? { ...r, enabled } : r));
    void save({ ...config, rules: nextRules });
  };

  const handleRemoveRule = (index: number) => {
    if (!config) return;
    const nextRules = config.rules.filter((_, i) => i !== index);
    void save({ ...config, rules: nextRules });
  };

  const machineName = (id: string) => {
    if (!id || id === "*") return t("settings-routing.machine_all");
    return machines.find((m) => m.id === id)?.name || id;
  };

  const leaderName = (id: string) => {
    if (!id) return t("settings-routing.master_main");
    return leaders.find((l) => l.id === id)?.name || id.slice(0, 8);
  };

  const poolName = (id: string) => {
    return nodePools.find((p) => p.id === id)?.name || id;
  };

  return (
    <Group title={t("settings-routing.title")} footer={t("settings-routing.footer")} anchor="session-routing">
      {unsupported ? (
        <p className="px-4 py-3 text-[12.5px] text-ink-3">{t("settings-routing.unsupported")}</p>
      ) : error ? (
        <div className="flex items-center justify-between gap-3 px-4 py-3 text-[12.5px] text-bad">
          <span className="min-w-0 flex-1 break-words">{t("settings-routing.load_failed", { error })}</span>
          <Button size="sm" onClick={() => setReload((n) => n + 1)}>
            {t("settings-routing.retry")}
          </Button>
        </div>
      ) : !config ? (
        <div className="px-4 py-3">
          <Loading />
        </div>
      ) : (
        <>
          <Row label={t("settings-routing.enabled_label")} hint={t("settings-routing.enabled_hint")} wrapHint>
            <Switch
              on={config.enabled}
              onChange={(v) => void save({ ...config, enabled: v })}
              disabled={busy || readOnly}
              label={t("settings-routing.enabled_label")}
            />
          </Row>
          <Row label={t("settings-routing.hide_from_main_label")} hint={t("settings-routing.hide_from_main_hint")} wrapHint>
            <Switch
              on={config.hide_routed_from_main}
              onChange={(v) => void save({ ...config, hide_routed_from_main: v })}
              disabled={busy || readOnly || !config.enabled}
              label={t("settings-routing.hide_from_main_label")}
            />
          </Row>
          <Row label={t("settings-routing.auto_triage_label")} hint={t("settings-routing.auto_triage_hint")} wrapHint>
            <Switch
              on={config.auto_triage}
              onChange={(v) => void save({ ...config, auto_triage: v })}
              disabled={busy || readOnly || !config.enabled}
              label={t("settings-routing.auto_triage_label")}
            />
          </Row>
          <Row label={t("settings-routing.triage_pool_label")} hint={t("settings-routing.triage_pool_hint")} wrapHint>
            <select
              aria-label={t("settings-routing.triage_pool_label")}
              value={config.triage_pool_id ?? ""}
              disabled={busy || readOnly || !config.enabled || !config.auto_triage}
              onChange={(e) => void save({ ...config, triage_pool_id: e.target.value })}
              className="min-w-0 max-w-full rounded-control bg-field px-2.5 py-2 text-[12.5px] text-ink shadow-inset-field"
            >
              <option value="">{t("settings-routing.triage_pool_default")}</option>
              {apiPools.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name} ({p.id})
                </option>
              ))}
            </select>
          </Row>
          <Row label={t("settings-routing.kb_fallback_label")} hint={t("settings-routing.kb_fallback_hint")} wrapHint>
            <Switch
              on={config.kb_project_fallback}
              onChange={(v) => void save({ ...config, kb_project_fallback: v })}
              disabled={busy || readOnly || !config.enabled}
              label={t("settings-routing.kb_fallback_label")}
            />
          </Row>

          {leaders.length === 0 && (
            <p className="px-4 py-2 text-[12px] text-ink-3">{t("settings-routing.no_leaders")}</p>
          )}

          {config.rules.length === 0 ? (
            <p className="px-4 py-2.5 text-[12.5px] text-ink-3">{t("settings-routing.empty_rules")}</p>
          ) : (
            <div className="divide-y divide-hair">
              {config.rules.map((rule, idx) => (
                <div
                  key={`${rule.machine_id}:${rule.pattern}`}
                  className="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5"
                >
                  <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
                    <Pill tone={rule.direction_id ? "accent" : undefined}>{leaderName(rule.direction_id)}</Pill>
                    {rule.pool_id && <Pill tone="green">{poolName(rule.pool_id)}</Pill>}
                    <code className="break-all font-mono text-[12.5px] text-ink">{rule.pattern}</code>
                    <span className="text-[11.5px] text-ink-3">{machineName(rule.machine_id)}</span>
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <Switch
                      on={rule.enabled}
                      onChange={(v) => handleToggleRule(idx, v)}
                      disabled={busy || readOnly}
                      label={t("settings-routing.toggle_rule", { pattern: rule.pattern })}
                    />
                    {!readOnly && (
                      <Button size="sm" onClick={() => handleRemoveRule(idx)} disabled={busy}>
                        {t("settings-routing.remove_rule")}
                      </Button>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}

          {!readOnly && (
            <div className="space-y-2 border-t border-hair px-4 py-3">
              <div className="flex flex-wrap items-center gap-2">
                <select
                  aria-label={t("settings-routing.master_label")}
                  value={directionId}
                  disabled={busy}
                  onChange={(e) => setDirectionId(e.target.value)}
                  className="min-w-0 max-w-full rounded-control bg-field px-2.5 py-2 text-[12.5px] text-ink shadow-inset-field"
                >
                  {leaders.map((l) => (
                    <option key={l.id} value={l.id}>
                      {l.name}
                    </option>
                  ))}
                  <option value="">{t("settings-routing.master_main")}</option>
                </select>
                <select
                  aria-label={t("settings-routing.node_pool_label")}
                  value={poolId}
                  disabled={busy}
                  onChange={(e) => setPoolId(e.target.value)}
                  className="min-w-0 max-w-full rounded-control bg-field px-2.5 py-2 text-[12.5px] text-ink shadow-inset-field"
                >
                  <option value="">{t("settings-routing.node_pool_none")}</option>
                  {nodePools.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name} ({p.id})
                    </option>
                  ))}
                </select>
                <select
                  aria-label={t("settings-routing.machine_label")}
                  value={machineId}
                  disabled={busy}
                  onChange={(e) => setMachineId(e.target.value)}
                  className="min-w-0 max-w-full rounded-control bg-field px-2.5 py-2 text-[12.5px] text-ink shadow-inset-field"
                >
                  <option value="*">{t("settings-routing.machine_all")}</option>
                  {machines.map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.name || m.id}
                    </option>
                  ))}
                </select>
                <input
                  type="text"
                  aria-label={t("settings-routing.pattern_label")}
                  placeholder={t("settings-routing.pattern_placeholder")}
                  value={pattern}
                  disabled={busy}
                  onChange={(e) => setPattern(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" && !composing(e.nativeEvent) && canAdd) {
                      e.preventDefault();
                      void handleAddRule();
                    }
                  }}
                  className={`${settingsInputClass} min-w-[200px] flex-1 font-mono`}
                />
                <Button size="sm" tone="accent" onClick={() => void handleAddRule()} disabled={!canAdd}>
                  {t("settings-routing.add_rule")}
                </Button>
              </div>
              {patternErr && <p className="text-[12px] text-bad">{patternErr}</p>}
            </div>
          )}

          <div className="space-y-2 border-t border-hair px-4 py-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-[12.5px] font-medium text-ink">{t("settings-routing.preview_title")}</span>
              <div className="flex items-center gap-2">
                <Button size="sm" onClick={() => void loadPreview()} disabled={previewBusy}>
                  {t("settings-routing.preview_refresh")}
                </Button>
                {!readOnly && (
                  <Button size="sm" onClick={() => void runDryTriage()} disabled={previewBusy}>
                    {t("settings-routing.preview_triage_dry_run")}
                  </Button>
                )}
              </div>
            </div>
            {previewOpen && (
              previewRows.length === 0 ? (
                <p className="text-[12px] text-ink-3">{t("settings-routing.preview_empty")}</p>
              ) : (
                <div className="max-h-60 divide-y divide-hair overflow-y-auto rounded-control border border-hair">
                  {previewRows.slice(0, 30).map((row) => (
                    <div key={`${row.machine_id}:${row.session_id}`} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-[12px]">
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="truncate font-medium text-ink">{row.title}</span>
                          <Pill tone={row.direction_id ? "accent" : undefined}>
                            {row.direction_id ? row.direction_name || leaderName(row.direction_id) : t("settings-routing.master_main")}
                          </Pill>
                          {row.default_pool && <Pill tone="green">{poolName(row.default_pool)}</Pill>}
                          <span className="text-[11px] text-ink-3">{row.source}</span>
                          {row.classification?.category && (
                            <Pill>
                              {row.classification.category}
                              {row.classification.topic ? `/${row.classification.topic}` : ""}
                            </Pill>
                          )}
                          {row.hidden_from_main && <Pill>{t("settings-routing.preview_hidden_badge")}</Pill>}
                          {row.classification?.action === "escalate_main" && (
                            <Pill tone="red">{t("settings-routing.preview_escalated_badge")}</Pill>
                          )}
                        </div>
                        {row.cwd && <div className="truncate font-mono text-[11px] text-ink-3">{row.cwd}</div>}
                      </div>
                    </div>
                  ))}
                </div>
              )
            )}
          </div>
        </>
      )}
    </Group>
  );
}
