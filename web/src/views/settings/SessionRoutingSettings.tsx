// Settings › Assistant › Supervision › Magpie-style Project Master & Multi-Assistant Routing Studio.
// Provides explicit observability and operability over:
//   1. Deterministic folder rules (priority, machine, primary master, multi-assistant report_to, node pool)
//   2. Project Masters (in-place 1-step creation/promotion, open chat, retire, configurable escalation targets)
//   3. Multiple Assistants (direct, CC'd, escalated, and Master-shielded live counts)
//   4. Live Session Routing Trace (explicit rule match_reason & model judgment rationale, inline re-assign,
//      single-session re-triage, and 1-click "pin folder as rule").
import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, enc, errorText } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { composing } from "../../lib/send-history";
import { useStore } from "../../lib/store";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { cleanContextDirPattern } from "./ContextDirFilterSettings";
import { Group, Pill, Row, settingsInputClass, Switch } from "./SettingsParts";

export interface SessionRouteRule {
  id?: string;
  machine_id: string;
  pattern: string;
  direction_id: string;
  report_to?: string[];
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
  triage_prompt?: string;
  master_escalations?: Record<string, string[]>;
  rules: SessionRouteRule[];
}

export interface RoutedLeaderSummary {
  id: string;
  name: string;
  machine_id?: string;
  project?: string;
  notes?: string;
  escalation_targets?: string[];
  ended?: boolean;
}

export interface RoutedAssistantNode {
  id: string;
  name: string;
  machine_id?: string;
  is_main?: boolean;
}

export interface RoutedCandidateConversation {
  id: string;
  title: string;
  machine_id?: string;
  updated_at?: string;
}

export interface RoutedPoolSummary {
  id: string;
  name: string;
  kind: string;
}

export interface SessionRoutingResponse {
  config: SessionRoutingConfig;
  leaders: RoutedLeaderSummary[];
  assistants?: RoutedAssistantNode[];
  candidates?: RoutedCandidateConversation[];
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
  reason?: string;
  pool_used?: string;
  model_used?: string;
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
  report_to?: string[];
  escalation_targets?: string[];
  default_pool?: string;
  source: string;
  matched_rule_id?: string;
  matched_pattern?: string;
  match_reason?: string;
  hidden_from_main: boolean;
  classification?: SessionTriageClassification;
}

type TraceFilter =
  | { kind: "all" }
  | { kind: "master"; id?: string }
  | { kind: "assistant"; id?: string }
  | { kind: "rule"; id: string }
  | { kind: "escalated" }
  | { kind: "unmapped" };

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
  const [assistants, setAssistants] = useState<RoutedAssistantNode[]>([]);
  const [candidates, setCandidates] = useState<RoutedCandidateConversation[]>([]);
  const [apiPools, setApiPools] = useState<RoutedPoolSummary[]>([]);
  const [nodePools, setNodePools] = useState<RoutedPoolSummary[]>([]);
  const [canWrite, setCanWrite] = useState(true);
  const [error, setError] = useState("");
  const [unsupported, setUnsupported] = useState(false);
  const [reload, setReload] = useState(0);
  const [busy, setBusy] = useState(false);

  // Triage prompt draft.
  const [promptDraft, setPromptDraft] = useState("");

  // In-place Project Master creation / promotion form.
  const [createOpen, setCreateOpen] = useState(false);
  const [createMode, setCreateMode] = useState<"new" | "promote">("new");
  const [masterName, setMasterName] = useState("");
  const [masterCandidateId, setMasterCandidateId] = useState("");
  const [masterPattern, setMasterPattern] = useState("");
  const [masterMachine, setMasterMachine] = useState("*");
  const [masterPool, setMasterPool] = useState("");
  const [masterNotes, setMasterNotes] = useState("");
  const [masterEscalationIds, setMasterEscalationIds] = useState<string[]>([]);

  // Add-rule form state.
  const [machineId, setMachineId] = useState("*");
  const [directionId, setDirectionId] = useState("");
  const [ruleReportTo, setRuleReportTo] = useState<string[]>([]);
  const [poolId, setPoolId] = useState("");
  const [priority, setPriority] = useState("0");
  const [pattern, setPattern] = useState("");

  // Live routing trace & topology counts.
  const [previewBusy, setPreviewBusy] = useState(false);
  const [previewRows, setPreviewRows] = useState<RoutedSessionRow[]>([]);
  const [traceFilter, setTraceFilter] = useState<TraceFilter>({ kind: "all" });
  const [traceQuery, setTraceQuery] = useState("");
  const [rowBusyKey, setRowBusyKey] = useState("");

  const scopedApi = useCallback(
    <T,>(path: string, init?: Parameters<typeof api<T>>[1]) =>
      api<T>(path, manager ? { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager } } : init),
    [manager],
  );

  const applyResponse = useCallback((r: SessionRoutingResponse) => {
    const cfg = r.config ?? {
      enabled: false,
      hide_routed_from_main: false,
      auto_triage: false,
      kb_project_fallback: false,
      triage_pool_id: "",
      triage_prompt: "",
      master_escalations: {},
      rules: [],
    };
    const activeLeaders = Array.isArray(r.leaders) ? r.leaders : [];
    const assts = Array.isArray(r.assistants) ? r.assistants : [];
    const cands = Array.isArray(r.candidates) ? r.candidates : [];
    setConfig({
      enabled: Boolean(cfg.enabled),
      hide_routed_from_main: Boolean(cfg.hide_routed_from_main),
      auto_triage: Boolean(cfg.auto_triage),
      kb_project_fallback: Boolean(cfg.kb_project_fallback),
      triage_pool_id: cfg.triage_pool_id ?? "",
      triage_prompt: cfg.triage_prompt ?? "",
      master_escalations: cfg.master_escalations ?? {},
      rules: Array.isArray(cfg.rules) ? cfg.rules : [],
    });
    setPromptDraft(cfg.triage_prompt ?? "");
    setLeaders(activeLeaders);
    setAssistants(assts);
    setCandidates(cands);
    setApiPools(Array.isArray(r.api_pools) ? r.api_pools : []);
    setNodePools(Array.isArray(r.node_pools) ? r.node_pools : []);
    setCanWrite(r.can_write !== false);
    setDirectionId((prev) => prev || activeLeaders[0]?.id || "");
    setMasterCandidateId((prev) => prev || cands[0]?.id || "");
  }, []);

  const refreshSessions = useCallback(async () => {
    setPreviewBusy(true);
    try {
      const res = await scopedApi<{ sessions: RoutedSessionRow[] }>("/assistant/routing/sessions");
      setPreviewRows(Array.isArray(res.sessions) ? res.sessions : []);
    } catch {
      // Non-fatal during initial load; explicit refresh button surfaces errors.
    } finally {
      setPreviewBusy(false);
    }
  }, [scopedApi]);

  useEffect(() => {
    let dead = false;
    setError("");
    setUnsupported(false);
    scopedApi<SessionRoutingResponse>("/assistant/routing")
      .then((r) => {
        if (dead) return;
        applyResponse(r);
        void refreshSessions();
      })
      .catch((e) => {
        if (dead) return;
        if (e instanceof ApiError && e.status === 404) setUnsupported(true);
        else setError(errorText(e));
      });
    return () => {
      dead = true;
    };
  }, [scopedApi, applyResponse, refreshSessions, reload]);

  const readOnly = !canWrite;
  const mainAssistant = useMemo(() => assistants.find((a) => a.is_main), [assistants]);

  const save = async (next: SessionRoutingConfig) => {
    if (busy || readOnly) return false;
    const before = config;
    setBusy(true);
    try {
      const saved = await scopedApi<SessionRoutingResponse>("/assistant/routing", { method: "PUT", json: next });
      applyResponse(saved);
      void refreshSessions();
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

  const handleCreateOrPromoteMaster = async () => {
    if (busy || readOnly) return;
    const trimmedName = masterName.trim();
    const convId = createMode === "promote" ? masterCandidateId.trim() : "";
    if (!convId && !trimmedName) return;
    setBusy(true);
    try {
      const saved = await scopedApi<SessionRoutingResponse & { leader?: { name?: string } }>("/assistant/routing/masters", {
        method: "POST",
        json: {
          name: trimmedName,
          ...(convId ? { conversation_id: convId } : {}),
          ...(masterPool.trim() ? { pool_id: masterPool.trim() } : {}),
          ...(masterPattern.trim() ? { pattern: cleanContextDirPattern(masterPattern), machine_id: masterMachine.trim() || "*" } : {}),
          ...(masterNotes.trim() ? { notes: masterNotes.trim() } : {}),
          ...(masterEscalationIds.length > 0 ? { escalation_targets: masterEscalationIds } : {}),
        },
      });
      applyResponse(saved);
      void refreshSessions();
      toast(t("settings-routing.master_created", { name: saved.leader?.name || trimmedName || convId.slice(0, 8) }), "ok");
      setCreateOpen(false);
      setMasterName("");
      setMasterPattern("");
      setMasterNotes("");
      setMasterEscalationIds([]);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const handleRetireMaster = async (id: string) => {
    if (busy || readOnly) return;
    setBusy(true);
    try {
      await scopedApi(`/assistant/directions/${enc(id)}/end`, { method: "POST" });
      toast(t("settings-routing.master_ended"), "ok");
      setReload((n) => n + 1);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const handleToggleMasterEscalation = (masterId: string, assistantId: string) => {
    if (!config || busy || readOnly) return;
    const current = config.master_escalations?.[masterId] ?? (mainAssistant ? [mainAssistant.id] : []);
    const nextList = current.includes(assistantId)
      ? current.filter((x) => x !== assistantId)
      : [...current, assistantId];
    const nextEsc = { ...(config.master_escalations ?? {}) };
    if (nextList.length === 0) delete nextEsc[masterId];
    else nextEsc[masterId] = nextList;
    void save({ ...config, master_escalations: nextEsc });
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
      await refreshSessions();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setPreviewBusy(false);
    }
  };

  const handleRetriageSingle = async (row: RoutedSessionRow) => {
    if (readOnly) return;
    const key = `${row.machine_id}:${row.session_id}`;
    setRowBusyKey(key);
    try {
      await scopedApi("/assistant/routing/triage", {
        method: "POST",
        json: { dry_run: false, machine_id: row.machine_id, session_id: row.session_id, limit: 1 },
      });
      toast(t("settings-routing.preview_retriaged"), "ok");
      await refreshSessions();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setRowBusyKey("");
    }
  };

  const handleReassignSession = async (row: RoutedSessionRow, target: string) => {
    if (readOnly) return;
    const key = `${row.machine_id}:${row.session_id}`;
    setRowBusyKey(key);
    try {
      // "__auto__" clears explicit owner filing (null); "__main__" pins standalone (""); otherwise files to Master ID.
      const direction = target === "__auto__" ? null : target === "__main__" ? "" : target;
      await scopedApi(`/assistant/sessions/${enc(row.machine_id)}/${enc(row.session_id)}/direction`, {
        method: "PUT",
        json: { direction },
      });
      toast(t("settings-routing.preview_reassigned"), "ok");
      await refreshSessions();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setRowBusyKey("");
    }
  };

  const handlePinFolderAsRule = (row: RoutedSessionRow) => {
    if (!row.cwd) return;
    setPattern(row.cwd);
    setMachineId(row.machine_id || "*");
    if (row.direction_id) setDirectionId(row.direction_id);
  };

  const patternErr = config ? validateSessionRoutePattern(pattern, machineId, config.rules) : "";
  const canAdd = Boolean(config && !busy && !readOnly && cleanContextDirPattern(pattern) && !patternErr);

  const handleAddRule = async () => {
    if (!config || !canAdd) return;
    const cleaned = cleanContextDirPattern(pattern);
    const parsedPriority = Number.parseInt(priority, 10);
    const nextRule: SessionRouteRule = {
      machine_id: machineId.trim() || "*",
      pattern: cleaned,
      direction_id: directionId.trim(),
      ...(ruleReportTo.length > 0 ? { report_to: ruleReportTo } : {}),
      ...(poolId.trim() ? { pool_id: poolId.trim() } : {}),
      enabled: true,
      priority: Number.isFinite(parsedPriority) ? parsedPriority : 0,
    };
    const ok = await save({ ...config, rules: [...config.rules, nextRule] });
    if (ok) {
      setPattern("");
      setRuleReportTo([]);
      setPriority("0");
    }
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

  const assistantName = (id: string) => {
    const a = assistants.find((x) => x.id === id);
    if (a) return a.is_main ? `${a.name} (${t("settings-routing.assistant_main_badge")})` : a.name;
    return leaders.find((l) => l.id === id)?.name || id.slice(0, 8);
  };

  const poolName = (id: string) => nodePools.find((p) => p.id === id)?.name || id;

  // Live topology aggregates.
  const stats = useMemo(() => {
    const byRule: Record<string, number> = {};
    const byMaster: Record<string, { total: number; needs: number; working: number }> = {};
    const byAssistant: Record<string, { direct: number; cc: number; escalated: number }> = {};
    let masterTotal = 0;
    let mainDirect = 0;
    let escalatedTotal = 0;
    let unmappedTotal = 0;
    let shieldedTotal = 0;

    const ensureAsst = (id: string) => {
      if (!byAssistant[id]) byAssistant[id] = { direct: 0, cc: 0, escalated: 0 };
      return byAssistant[id];
    };

    for (const row of previewRows) {
      if (row.matched_rule_id) byRule[row.matched_rule_id] = (byRule[row.matched_rule_id] ?? 0) + 1;
      if (row.source === "main" || row.source === "triage") unmappedTotal++;
      if (row.hidden_from_main) shieldedTotal++;

      const isEscalated = row.classification?.action === "escalate_main";
      if (isEscalated) escalatedTotal++;

      if (row.direction_id) {
        masterTotal++;
        if (!byMaster[row.direction_id]) byMaster[row.direction_id] = { total: 0, needs: 0, working: 0 };
        byMaster[row.direction_id].total++;
        if (row.state === "needs_you") byMaster[row.direction_id].needs++;
        if (row.state === "working") byMaster[row.direction_id].working++;
        if (isEscalated) {
          for (const target of row.escalation_targets ?? (mainAssistant ? [mainAssistant.id] : [])) {
            ensureAsst(target).escalated++;
          }
        }
      } else {
        mainDirect++;
        if (mainAssistant) ensureAsst(mainAssistant.id).direct++;
      }

      for (const cc of row.report_to ?? []) {
        ensureAsst(cc).cc++;
      }
    }
    return { byRule, byMaster, byAssistant, masterTotal, mainDirect, escalatedTotal, unmappedTotal, shieldedTotal };
  }, [previewRows, mainAssistant]);

  const filteredRows = useMemo(() => {
    const q = traceQuery.trim().toLowerCase();
    return previewRows.filter((row) => {
      switch (traceFilter.kind) {
        case "master":
          if (traceFilter.id ? row.direction_id !== traceFilter.id : !row.direction_id) return false;
          break;
        case "assistant":
          if (traceFilter.id) {
            const isMainTarget = mainAssistant?.id === traceFilter.id;
            const hitDirect = isMainTarget && !row.direction_id;
            const hitCC = (row.report_to ?? []).includes(traceFilter.id);
            const hitEsc = row.classification?.action === "escalate_main" && (row.escalation_targets ?? []).includes(traceFilter.id);
            if (!hitDirect && !hitCC && !hitEsc) return false;
          } else if (row.direction_id) {
            return false;
          }
          break;
        case "rule":
          if (row.matched_rule_id !== traceFilter.id) return false;
          break;
        case "escalated":
          if (row.classification?.action !== "escalate_main") return false;
          break;
        case "unmapped":
          if (row.source !== "main" && row.source !== "triage") return false;
          break;
      }
      if (!q) return true;
      const hay = [
        row.title,
        row.cwd,
        row.direction_name,
        row.source,
        row.matched_pattern,
        row.match_reason,
        row.classification?.category,
        row.classification?.topic,
        row.classification?.reason,
        row.classification?.summary,
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();
      return hay.includes(q);
    });
  }, [previewRows, traceFilter, traceQuery, mainAssistant]);

  const openChat = (sid: string, mid?: string) => {
    navigate({ name: "persona", sid, ...(mid ? { mid } : {}), ...(manager ? { manager } : {}) });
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

          {/* Editable model triage criteria for observability & operability */}
          {!readOnly && (
            <div className="space-y-1.5 border-t border-hair px-4 py-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <div className="text-[12.5px] font-medium text-ink">{t("settings-routing.triage_prompt_label")}</div>
                  <div className="text-[11.5px] text-ink-3">{t("settings-routing.triage_prompt_hint")}</div>
                </div>
                <Button
                  size="sm"
                  disabled={busy || promptDraft === (config.triage_prompt ?? "")}
                  onClick={() => void save({ ...config, triage_prompt: promptDraft })}
                >
                  {t("settings-routing.triage_prompt_save")}
                </Button>
              </div>
              <textarea
                rows={2}
                aria-label={t("settings-routing.triage_prompt_label")}
                placeholder={t("settings-routing.triage_prompt_placeholder")}
                value={promptDraft}
                disabled={busy}
                onChange={(e) => setPromptDraft(e.target.value)}
                className={`${settingsInputClass} w-full resize-y py-1.5 text-[12px]`}
              />
            </div>
          )}

          {/* Magpie-style 3-Stage Explicit Routing Topology */}
          <div className="space-y-3 border-t border-hair px-4 py-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-[13px] font-medium text-ink">{t("settings-routing.topology_title")}</span>
              <div className="flex flex-wrap items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => setTraceFilter({ kind: "all" })}
                  className={cx(
                    "rounded-full border px-2.5 py-0.5 text-[11.5px]",
                    traceFilter.kind === "all" ? "border-[var(--accent)] text-ink font-medium" : "border-hair text-ink-2",
                  )}
                >
                  {t("settings-routing.stat_all", { n: previewRows.length })}
                </button>
                <button
                  type="button"
                  onClick={() => setTraceFilter({ kind: "master" })}
                  className={cx(
                    "rounded-full border px-2.5 py-0.5 text-[11.5px]",
                    traceFilter.kind === "master" && !traceFilter.id ? "border-[var(--accent)] text-ink font-medium" : "border-hair text-ink-2",
                  )}
                >
                  {t("settings-routing.stat_master", { n: stats.masterTotal })}
                </button>
                <button
                  type="button"
                  onClick={() => setTraceFilter({ kind: "assistant" })}
                  className={cx(
                    "rounded-full border px-2.5 py-0.5 text-[11.5px]",
                    traceFilter.kind === "assistant" && !traceFilter.id ? "border-[var(--accent)] text-ink font-medium" : "border-hair text-ink-2",
                  )}
                >
                  {t("settings-routing.stat_main", { n: stats.mainDirect })}
                </button>
                <button
                  type="button"
                  onClick={() => setTraceFilter({ kind: "escalated" })}
                  className={cx(
                    "rounded-full border px-2.5 py-0.5 text-[11.5px]",
                    traceFilter.kind === "escalated" ? "border-[var(--accent)] text-ink font-medium" : "border-hair text-ink-2",
                  )}
                >
                  {t("settings-routing.stat_escalated", { n: stats.escalatedTotal })}
                </button>
                <button
                  type="button"
                  onClick={() => setTraceFilter({ kind: "unmapped" })}
                  className={cx(
                    "rounded-full border px-2.5 py-0.5 text-[11.5px]",
                    traceFilter.kind === "unmapped" ? "border-[var(--accent)] text-ink font-medium" : "border-hair text-ink-2",
                  )}
                >
                  {t("settings-routing.stat_unmapped", { n: stats.unmappedTotal })}
                </button>
              </div>
            </div>

            <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
              {/* Column 1: Folder Rules & Model Triage Entry */}
              <div className="space-y-2 rounded-control border border-hair bg-surface p-2.5">
                <div className="text-[11.5px] font-medium uppercase tracking-wide text-ink-3">
                  {t("settings-routing.col_rules")}
                </div>
                {config.rules.length === 0 ? (
                  <p className="text-[12px] text-ink-3">{t("settings-routing.empty_rules")}</p>
                ) : (
                  <div className="space-y-1.5">
                    {config.rules.map((rule, idx) => {
                      const hits = rule.id ? (stats.byRule[rule.id] ?? 0) : 0;
                      const active = traceFilter.kind === "rule" && traceFilter.id === rule.id;
                      return (
                        <div
                          key={`${rule.machine_id}:${rule.pattern}`}
                          className={cx(
                            "rounded-control border p-2 text-[12px]",
                            active ? "border-[var(--accent)]" : "border-hair",
                            !rule.enabled && "opacity-60",
                          )}
                        >
                          <div className="flex items-start justify-between gap-2">
                            <button
                              type="button"
                              onClick={() => rule.id && setTraceFilter(active ? { kind: "all" } : { kind: "rule", id: rule.id })}
                              className="min-w-0 flex-1 text-left"
                            >
                              <div className="flex flex-wrap items-center gap-1.5">
                                <code className="break-all font-mono text-[12px] text-ink">{rule.pattern}</code>
                                <Pill>{hits}</Pill>
                                {rule.priority ? <span className="text-[10.5px] text-ink-3">P{rule.priority}</span> : null}
                              </div>
                              <div className="mt-1 flex flex-wrap items-center gap-1 text-[11px] text-ink-3">
                                <span>→</span>
                                <Pill tone={rule.direction_id ? "accent" : undefined}>{leaderName(rule.direction_id)}</Pill>
                                {rule.pool_id && <Pill tone="green">{poolName(rule.pool_id)}</Pill>}
                                {(rule.report_to ?? []).map((cc) => (
                                  <Pill key={cc}>+{assistantName(cc)}</Pill>
                                ))}
                                <span>· {machineName(rule.machine_id)}</span>
                              </div>
                            </button>
                            <div className="flex shrink-0 items-center gap-1.5">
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
                        </div>
                      );
                    })}
                  </div>
                )}
                <button
                  type="button"
                  onClick={() => setTraceFilter({ kind: "unmapped" })}
                  className={cx(
                    "flex w-full items-center justify-between rounded-control border border-dashed p-2 text-left text-[11.5px]",
                    traceFilter.kind === "unmapped" ? "border-[var(--accent)] text-ink" : "border-hair text-ink-2",
                  )}
                >
                  <span>{t("settings-routing.unmapped_entry")}</span>
                  <span className="flex items-center gap-1">
                    <Pill tone={config.auto_triage ? "accent" : undefined}>
                      {config.triage_pool_id || "agent.triage"}
                    </Pill>
                    <Pill>{stats.unmappedTotal}</Pill>
                  </span>
                </button>
              </div>

              {/* Column 2: Project Masters (peer coordinator layer) + 1-step Create/Promote */}
              <div className="space-y-2 rounded-control border border-hair bg-surface p-2.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[11.5px] font-medium uppercase tracking-wide text-ink-3">
                    {t("settings-routing.col_masters")}
                  </span>
                  {!readOnly && (
                    <Button size="sm" tone="accent" onClick={() => setCreateOpen((v) => !v)} disabled={busy}>
                      {createOpen ? t("settings-routing.master_cancel") : t("settings-routing.master_new_btn")}
                    </Button>
                  )}
                </div>

                {createOpen && !readOnly && (
                  <div className="space-y-2 rounded-control border border-[var(--accent)] bg-field/40 p-2.5 text-[12px]">
                    {candidates.length > 0 && (
                      <div className="flex gap-1.5">
                        <Button
                          size="sm"
                          tone={createMode === "new" ? "accent" : undefined}
                          onClick={() => setCreateMode("new")}
                        >
                          {t("settings-routing.master_mode_new")}
                        </Button>
                        <Button
                          size="sm"
                          tone={createMode === "promote" ? "accent" : undefined}
                          onClick={() => setCreateMode("promote")}
                        >
                          {t("settings-routing.master_mode_promote")}
                        </Button>
                      </div>
                    )}
                    {createMode === "promote" && candidates.length > 0 && (
                      <select
                        aria-label={t("settings-routing.master_candidate_label")}
                        value={masterCandidateId}
                        onChange={(e) => setMasterCandidateId(e.target.value)}
                        className="w-full rounded-control bg-field px-2.5 py-1.5 text-[12px] text-ink shadow-inset-field"
                      >
                        {candidates.map((c) => (
                          <option key={c.id} value={c.id}>
                            {c.title} ({c.id.slice(0, 8)})
                          </option>
                        ))}
                      </select>
                    )}
                    <input
                      type="text"
                      aria-label={t("settings-routing.master_name_placeholder")}
                      placeholder={t("settings-routing.master_name_placeholder")}
                      value={masterName}
                      onChange={(e) => setMasterName(e.target.value)}
                      className={`${settingsInputClass} w-full`}
                    />
                    <div className="flex flex-wrap gap-1.5">
                      <input
                        type="text"
                        aria-label={t("settings-routing.pattern_label")}
                        placeholder={t("settings-routing.pattern_placeholder")}
                        value={masterPattern}
                        onChange={(e) => setMasterPattern(e.target.value)}
                        className={`${settingsInputClass} min-w-[140px] flex-1 font-mono`}
                      />
                      <select
                        aria-label={t("settings-routing.machine_label")}
                        value={masterMachine}
                        onChange={(e) => setMasterMachine(e.target.value)}
                        className="rounded-control bg-field px-2 py-1.5 text-[12px] text-ink shadow-inset-field"
                      >
                        <option value="*">*</option>
                        {machines.map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.name || m.id}
                          </option>
                        ))}
                      </select>
                    </div>
                    <select
                      aria-label={t("settings-routing.node_pool_label")}
                      value={masterPool}
                      onChange={(e) => setMasterPool(e.target.value)}
                      className="w-full rounded-control bg-field px-2.5 py-1.5 text-[12px] text-ink shadow-inset-field"
                    >
                      <option value="">{t("settings-routing.node_pool_none")}</option>
                      {nodePools.map((p) => (
                        <option key={p.id} value={p.id}>
                          {p.name} ({p.id})
                        </option>
                      ))}
                    </select>
                    <input
                      type="text"
                      placeholder={t("settings-routing.master_notes_placeholder")}
                      value={masterNotes}
                      onChange={(e) => setMasterNotes(e.target.value)}
                      className={`${settingsInputClass} w-full`}
                    />
                    {assistants.length > 1 && (
                      <div className="space-y-1">
                        <div className="text-[11px] text-ink-3">{t("settings-routing.master_escalates_to")}</div>
                        <div className="flex flex-wrap gap-1.5">
                          {assistants.map((a) => {
                            const checked = masterEscalationIds.includes(a.id);
                            return (
                              <label key={a.id} className="inline-flex cursor-pointer items-center gap-1 rounded-control border border-hair px-2 py-0.5 text-[11px]">
                                <input
                                  type="checkbox"
                                  checked={checked}
                                  onChange={() =>
                                    setMasterEscalationIds((prev) =>
                                      prev.includes(a.id) ? prev.filter((x) => x !== a.id) : [...prev, a.id],
                                    )
                                  }
                                />
                                <span>{a.name}</span>
                              </label>
                            );
                          })}
                        </div>
                      </div>
                    )}
                    <div className="flex justify-end">
                      <Button
                        size="sm"
                        tone="accent"
                        disabled={busy || (createMode === "new" ? !masterName.trim() : !masterCandidateId.trim())}
                        onClick={() => void handleCreateOrPromoteMaster()}
                      >
                        {createMode === "promote"
                          ? t("settings-routing.master_promote_submit")
                          : t("settings-routing.master_create_submit")}
                      </Button>
                    </div>
                  </div>
                )}

                {leaders.length === 0 ? (
                  <p className="text-[12px] text-ink-3">{t("settings-routing.master_empty")}</p>
                ) : (
                  <div className="space-y-1.5">
                    {leaders.map((lead) => {
                      const st = stats.byMaster[lead.id] ?? { total: 0, needs: 0, working: 0 };
                      const active = traceFilter.kind === "master" && traceFilter.id === lead.id;
                      const escList = config.master_escalations?.[lead.id] ?? lead.escalation_targets ?? (mainAssistant ? [mainAssistant.id] : []);
                      return (
                        <div
                          key={lead.id}
                          className={cx(
                            "space-y-1.5 rounded-control border p-2 text-[12px]",
                            active ? "border-[var(--accent)]" : "border-hair",
                          )}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <button
                              type="button"
                              onClick={() => setTraceFilter(active ? { kind: "all" } : { kind: "master", id: lead.id })}
                              className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
                            >
                              <Pill tone="accent">{lead.name}</Pill>
                              <span className="text-[11px] text-ink-3">
                                {st.total} ({st.working}w / {st.needs}!)
                              </span>
                            </button>
                            <div className="flex shrink-0 items-center gap-1">
                              <Button size="sm" onClick={() => openChat(lead.id, lead.machine_id)}>
                                {t("settings-routing.master_open_chat")}
                              </Button>
                              {!readOnly && (
                                <Button size="sm" onClick={() => void handleRetireMaster(lead.id)} disabled={busy}>
                                  {t("settings-routing.master_retire")}
                                </Button>
                              )}
                            </div>
                          </div>
                          {assistants.length > 0 && (
                            <div className="flex flex-wrap items-center gap-1 text-[11px] text-ink-3">
                              <span>{t("settings-routing.master_escalates_to")}:</span>
                              {assistants.map((a) => {
                                const on = escList.includes(a.id);
                                return (
                                  <button
                                    key={a.id}
                                    type="button"
                                    disabled={busy || readOnly}
                                    onClick={() => handleToggleMasterEscalation(lead.id, a.id)}
                                    className={cx(
                                      "rounded-full border px-1.5 py-0.5 text-[10.5px]",
                                      on ? "border-[var(--accent)] text-ink" : "border-hair text-ink-3 opacity-60",
                                    )}
                                  >
                                    {on ? "✓ " : ""}
                                    {a.name}
                                  </button>
                                );
                              })}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>

              {/* Column 3: Assistants (Main + multiple side assistants) */}
              <div className="space-y-2 rounded-control border border-hair bg-surface p-2.5">
                <div className="text-[11.5px] font-medium uppercase tracking-wide text-ink-3">
                  {t("settings-routing.col_assistants")}
                </div>
                <div className="space-y-1.5">
                  {assistants.map((a) => {
                    const st = stats.byAssistant[a.id] ?? { direct: 0, cc: 0, escalated: 0 };
                    const active = traceFilter.kind === "assistant" && traceFilter.id === a.id;
                    return (
                      <div
                        key={a.id}
                        className={cx(
                          "space-y-1 rounded-control border p-2 text-[12px]",
                          active ? "border-[var(--accent)]" : "border-hair",
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <button
                            type="button"
                            onClick={() => setTraceFilter(active ? { kind: "all" } : { kind: "assistant", id: a.id })}
                            className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
                          >
                            <Pill tone={a.is_main ? "accent" : undefined}>
                              {a.is_main ? t("settings-routing.assistant_main_badge") : t("settings-routing.assistant_side_badge")}
                            </Pill>
                            <span className="truncate font-medium text-ink">{a.name}</span>
                          </button>
                          <Button size="sm" onClick={() => openChat(a.id, a.machine_id)}>
                            {t("settings-routing.master_open_chat")}
                          </Button>
                        </div>
                        <div className="text-[11px] text-ink-3">
                          {t("settings-routing.assistant_stats", {
                            direct: st.direct,
                            cc: st.cc,
                            escalated: st.escalated,
                          })}
                        </div>
                        {a.is_main && stats.shieldedTotal > 0 && (
                          <div className="text-[11px] text-ink-3">
                            {t("settings-routing.assistant_shielded", { n: stats.shieldedTotal })}
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>
              </div>
            </div>
          </div>

          {/* Add Folder Rule Form (supports multi-assistant report_to + Node Pool + Priority) */}
          {!readOnly && (
            <div className="space-y-2 border-t border-hair px-4 py-3">
              <div className="text-[12.5px] font-medium text-ink">{t("settings-routing.rules_title")}</div>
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
                  type="number"
                  aria-label={t("settings-routing.priority_label")}
                  placeholder="P0"
                  value={priority}
                  disabled={busy}
                  onChange={(e) => setPriority(e.target.value)}
                  className={`${settingsInputClass} w-20 font-mono`}
                />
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
              {assistants.length > 0 && (
                <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] text-ink-3">
                  <span>{t("settings-routing.report_to_label")}:</span>
                  {assistants.map((a) => {
                    const checked = ruleReportTo.includes(a.id);
                    return (
                      <label key={a.id} className="inline-flex cursor-pointer items-center gap-1 rounded-control border border-hair px-2 py-0.5 text-[11px] text-ink-2">
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={() =>
                            setRuleReportTo((prev) => (prev.includes(a.id) ? prev.filter((x) => x !== a.id) : [...prev, a.id]))
                          }
                        />
                        <span>{a.name}</span>
                      </label>
                    );
                  })}
                </div>
              )}
              {patternErr && <p className="text-[12px] text-bad">{patternErr}</p>}
            </div>
          )}

          {/* Live Session Routing Trace & Per-Session Operability */}
          <div className="space-y-2 border-t border-hair px-4 py-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-[12.5px] font-medium text-ink">
                {t("settings-routing.preview_title")} ({filteredRows.length})
              </span>
              <div className="flex flex-wrap items-center gap-2">
                <input
                  type="search"
                  aria-label={t("settings-routing.preview_search")}
                  placeholder={t("settings-routing.preview_search")}
                  value={traceQuery}
                  onChange={(e) => setTraceQuery(e.target.value)}
                  className={`${settingsInputClass} min-w-[220px] text-[12px]`}
                />
                {traceFilter.kind !== "all" && (
                  <Button size="sm" onClick={() => setTraceFilter({ kind: "all" })}>
                    {t("settings-routing.preview_clear_filter")}
                  </Button>
                )}
                <Button size="sm" onClick={() => void refreshSessions()} disabled={previewBusy}>
                  {t("settings-routing.preview_refresh")}
                </Button>
                {!readOnly && (
                  <Button size="sm" onClick={() => void runDryTriage()} disabled={previewBusy}>
                    {t("settings-routing.preview_triage_dry_run")}
                  </Button>
                )}
              </div>
            </div>

            {filteredRows.length === 0 ? (
              <p className="text-[12px] text-ink-3">{t("settings-routing.preview_empty")}</p>
            ) : (
              <div className="max-h-96 divide-y divide-hair overflow-y-auto rounded-control border border-hair">
                {filteredRows.slice(0, 50).map((row) => {
                  const key = `${row.machine_id}:${row.session_id}`;
                  const rowBusy = rowBusyKey === key;
                  const selectVal =
                    row.source === "owner_filing"
                      ? row.direction_id
                      : row.source === "owner_standalone"
                        ? "__main__"
                        : "__auto__";
                  return (
                    <div key={key} className="space-y-1.5 px-3 py-2.5 text-[12px]">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
                          <span className="truncate font-medium text-ink">{row.title}</span>
                          <span className="text-[11px] text-ink-3">→</span>
                          <Pill tone={row.direction_id ? "accent" : undefined}>
                            {row.direction_id ? row.direction_name || leaderName(row.direction_id) : t("settings-routing.master_main")}
                          </Pill>
                          {(row.report_to ?? []).map((cc) => (
                            <Pill key={cc}>+{assistantName(cc)}</Pill>
                          ))}
                          {row.default_pool && <Pill tone="green">{poolName(row.default_pool)}</Pill>}
                          <Pill>{row.source}</Pill>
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
                        {!readOnly && (
                          <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                            <select
                              aria-label={`Reassign ${row.title}`}
                              value={selectVal}
                              disabled={rowBusy}
                              onChange={(e) => void handleReassignSession(row, e.target.value)}
                              className="rounded-control bg-field px-2 py-1 text-[11px] text-ink shadow-inset-field"
                            >
                              <option value="__auto__">{t("settings-routing.preview_reassign_auto")}</option>
                              <option value="__main__">{t("settings-routing.preview_reassign_main")}</option>
                              {leaders.map((l) => (
                                <option key={l.id} value={l.id}>
                                  {l.name}
                                </option>
                              ))}
                            </select>
                            {row.cwd && (
                              <Button size="sm" onClick={() => handlePinFolderAsRule(row)} disabled={rowBusy}>
                                {t("settings-routing.preview_make_rule")}
                              </Button>
                            )}
                            <Button size="sm" onClick={() => void handleRetriageSingle(row)} disabled={rowBusy}>
                              {t("settings-routing.preview_retriage")}
                            </Button>
                          </div>
                        )}
                      </div>

                      {row.cwd && <div className="truncate font-mono text-[11px] text-ink-3">{row.machine_id}: {row.cwd}</div>}

                      {/* Explicit rule match reason + model judgment rationale */}
                      <div className="space-y-0.5 text-[11.5px] text-ink-2">
                        {row.match_reason && (
                          <div>
                            <span className="font-medium text-ink-3">{t("settings-routing.preview_reason_rule")}: </span>
                            <span>{row.match_reason}</span>
                          </div>
                        )}
                        {row.classification && (row.classification.reason || row.classification.summary) && (
                          <div>
                            <span className="font-medium text-ink-3">{t("settings-routing.preview_reason_model")}: </span>
                            <span>{row.classification.reason || row.classification.summary}</span>
                            {(row.classification.pool_used || row.classification.model_used) && (
                              <span className="ml-1.5 font-mono text-[10.5px] text-ink-3">
                                [{[row.classification.pool_used, row.classification.model_used].filter(Boolean).join(" / ")}]
                              </span>
                            )}
                          </div>
                        )}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        </>
      )}
    </Group>
  );
}
