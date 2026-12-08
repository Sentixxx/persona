// Settings › Routing & triage (slimmed studio: no duplicate project CRUD).
// Tree projects are linked as compact read-only rows to their Project pages;
// this view owns General / Unsorted manager, routine ownership, model triage, and live session tracking.
import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { tRich } from "../../i18n/rich";
import { api, enc, errorText } from "../../lib/api";
import { BASE } from "../../lib/base";
import { href, navigate, onLinkClick } from "../../lib/router";
import { Button, cx, Spinner, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, Pill, Row, SettingsHint, settingsInputClass, Switch } from "./SettingsParts";
import { settingsHref } from "./nav";

export interface RoutingProject {
  id: string;
  project_id?: string;
  node_key?: string;
  name: string;
  description?: string;
  machine_id?: string;
  folders?: string[];
  master_id?: string;
  default_pool_id?: string;
  escalation_targets?: string[];
  report_to?: string[];
  priority?: number;
  enabled: boolean;
}

export interface RoutedProjectManager {
  direction_id?: string;
  name?: string;
  machine_id?: string;
  session_id?: string;
  state: "running" | "hibernated" | "not_started" | "needs_device" | string;
}

export interface RoutedProjectView extends RoutingProject {
  manager?: RoutedProjectManager;
  master_name?: string;
  master_machine_id?: string;
  master_status: "ready" | "starting" | "unassigned" | "error";
  master_error?: string;
  effective_escalations?: string[];
  session_count: number;
  routine_count: number;
  derived?: boolean;
}

export interface RoutedGeneralMasterView {
  id?: string;
  name?: string;
  machine_id?: string;
  status: "ready" | "starting" | "unassigned" | "error";
  error?: string;
  escalation_targets?: string[];
  session_count: number;
  routine_count: number;
}

export interface SessionRouteRule {
  id?: string;
  machine_id: string;
  pattern: string;
  direction_id: string;
  project_id?: string;
  project_name?: string;
  report_to?: string[];
  pool_id?: string;
  enabled: boolean;
  priority?: number;
}

interface ProjectModelSortSettings {
  suggest_threshold: number;
  assign_threshold: number;
  hourly_call_budget: number;
}

const PROJECT_MODEL_FIELDS = ["suggest_threshold", "assign_threshold", "hourly_call_budget"] as const;

export interface SessionRoutingConfig {
  enabled: boolean;
  hide_routed_from_main: boolean;
  auto_triage: boolean;
  kb_project_fallback: boolean;
  triage_pool_id?: string;
  naming_pool_id?: string;
  project_model_sort?: ProjectModelSortSettings;
  triage_prompt?: string;
  general_master_id?: string;
  general_escalations?: string[];
  projects?: RoutingProject[];
  task_assignments?: Record<string, string>;
  master_escalations?: Record<string, string[]>;
  rules: SessionRouteRule[];
}

export interface RoutedLeaderSummary {
  id: string;
  name: string;
  machine_id?: string;
  project?: string;
  project_id?: string;
  project_name?: string;
  folders?: string[];
  notes?: string;
  escalation_targets?: string[];
  is_general?: boolean;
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

export interface RoutedRoutineRow {
  id: string;
  kind: "task" | "run";
  title: string;
  machine_id?: string;
  session_id?: string;
  cwd?: string;
  schedule?: string;
  enabled: boolean;
  state?: string;
  updated_at?: string;
  assigned_target?: string;
  project_id?: string;
  project_name?: string;
  direction_id?: string;
  direction_name?: string;
  is_general_master?: boolean;
  escalation_targets?: string[];
  source: string;
  match_reason?: string;
}

export interface RoutedPoolSummary {
  id: string;
  name: string;
  kind: "api" | "node" | string;
}

export interface SessionTriageClassification {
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
  turn_at?: string;
  at?: string;
}

export interface RoutedSessionRow {
  machine_id: string;
  session_id: string;
  title: string;
  cwd?: string;
  state: string;
  is_routine?: boolean;
  project_id?: string;
  project_name?: string;
  direction_id: string;
  direction_name?: string;
  is_general_master?: boolean;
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

export interface RoutingPayload {
  config: SessionRoutingConfig;
  projects: RoutedProjectView[];
  general_master: RoutedGeneralMasterView;
  leaders: RoutedLeaderSummary[];
  assistants: RoutedAssistantNode[];
  candidates: RoutedCandidateConversation[];
  routines: RoutedRoutineRow[];
  api_pools: RoutedPoolSummary[];
  node_pools: RoutedPoolSummary[];
  can_write: boolean;
  master_status?: string;
}

interface RoutingSessionsPayload {
  enabled: boolean;
  leaders: RoutedLeaderSummary[];
  sessions: RoutedSessionRow[];
}

interface TriageRunResult {
  dry_run: boolean;
  scanned: number;
  classified: number;
  cached: number;
  skipped: number;
  errors: number;
}

export interface SessionRoutingSnapshot {
  payload: RoutingPayload;
  sessions?: RoutedSessionRow[];
  tab?: StudioTab;
}

type StudioTab = "overview" | "routines" | "triage" | "sessions";
type SessionFilter = "all" | "project" | "general" | "routine" | "triage" | "main";

const EMPTY_CONFIG: SessionRoutingConfig = {
  enabled: false,
  hide_routed_from_main: true,
  auto_triage: false,
  kb_project_fallback: false,
  triage_pool_id: "",
  naming_pool_id: "",
  triage_prompt: "",
  general_master_id: "",
  general_escalations: [],
  projects: [],
  task_assignments: {},
  master_escalations: {},
  rules: [],
};

const EMPTY_GENERAL: RoutedGeneralMasterView = {
  status: "unassigned",
  session_count: 0,
  routine_count: 0,
};

function routingPreferencesBody(config: SessionRoutingConfig): string {
  return JSON.stringify({
    enabled: config.enabled,
    hide_routed_from_main: config.hide_routed_from_main,
    auto_triage: config.auto_triage,
    kb_project_fallback: config.kb_project_fallback,
    triage_pool_id: config.triage_pool_id,
    naming_pool_id: config.naming_pool_id,
    triage_prompt: config.triage_prompt,
    general_master_id: config.general_master_id,
    general_escalations: config.general_escalations,
    task_assignments: config.task_assignments,
    master_escalations: config.master_escalations,
  });
}

function routingPath(base: string, manager?: string): string {
  return manager ? `${base}?manager=${enc(manager)}` : base;
}

function sourceLabel(source: string): string {
  const key = `settings-routing.source_${source}`;
  const val = t(key);
  return val === key ? source : val;
}

function projectRouteId(proj: Pick<RoutedProjectView, "id" | "project_id">): string {
  return proj.project_id || proj.id;
}

/** Whether a routing project row represents a real tree project that can open `/project/<id>`. */
function projectLinkSlug(proj: Pick<RoutedProjectView, "id" | "project_id" | "node_key" | "derived">): string | null {
  if (proj.project_id) return proj.project_id;
  if (proj.derived && !proj.node_key) return null;
  if (!proj.id || proj.id.startsWith("lead_")) return null;
  return proj.id;
}

function tabForSection(section?: string | null): StudioTab | null {
  switch (section) {
    case "routing-general":
      return "overview";
    case "routing-routines":
      return "routines";
    case "routing-triage":
      return "triage";
    case "routing-sessions":
      return "sessions";
    default:
      return null;
  }
}

function projectManagerBadge(proj: RoutedProjectView): {
  label: string;
  tone?: "green" | "accent" | "orange" | "red";
} {
  if (proj.manager?.state) {
    switch (proj.manager.state) {
      case "running":
        return { label: t("settings-routing.manager_state_running"), tone: "green" };
      case "hibernated":
        return { label: t("settings-routing.manager_state_hibernated") };
      case "not_started":
        return { label: t("settings-routing.manager_state_not_started") };
      case "offline":
        return { label: t("settings-routing.manager_state_offline"), tone: "orange" };
      case "needs_device":
        return { label: t("settings-routing.manager_state_needs_device"), tone: "orange" };
      default:
        return { label: proj.manager.state };
    }
  }
  switch (proj.master_status) {
    case "ready":
      return { label: t("settings-routing.master_ready"), tone: "green" };
    case "starting":
      return { label: t("settings-routing.master_starting"), tone: "accent" };
    case "error":
      return { label: t("settings-routing.master_error"), tone: "red" };
    default:
      return { label: t("settings-routing.master_unassigned"), tone: "orange" };
  }
}

/** Compact summary card rendered inside the narrow 760px Assistant Profile settings page. */
export function SessionRoutingSummaryRow({ manager }: { manager?: string }) {
  const [data, setData] = useState<RoutingPayload | null>(null);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      const res = await api<RoutingPayload>(routingPath("/assistant/routing", manager));
      setData(res);
    } catch {
      setData(null);
    }
  }, [manager]);

  useEffect(() => {
    void load();
  }, [load]);

  const toggleEnabled = async (next: boolean) => {
    if (!data || !data.can_write || busy) return;
    setBusy(true);
    try {
      const saved = await api<RoutingPayload>(routingPath("/assistant/routing", manager), {
        method: "PUT",
        body: routingPreferencesBody({ ...data.config, enabled: next }),
      });
      setData(saved);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const to = settingsHref("routing", null, false, manager);
  const projCount = data?.projects?.length ?? 0;
  const routineCount = data?.routines?.length ?? 0;
  const enabled = data?.config.enabled ?? false;

  return (
    <Group title={t("settings-routing.summary_title")} anchor="session-routing">
      <Row label={t("settings-routing.enabled")} hint={t("settings-routing.summary_hint")} wrapHint>
        <Switch
          on={enabled}
          disabled={!data || !data.can_write || busy}
          onChange={(v) => void toggleEnabled(v)}
          label={t("settings-routing.enabled")}
        />
      </Row>
      <a
        href={to}
        onClick={(e) => {
          e.preventDefault();
          navigate(to);
        }}
        className="flex items-center justify-between gap-3 px-4 py-3 text-left transition-colors hover:bg-hover"
      >
        <div className="min-w-0 flex-1">
          <div className="text-[13px] font-medium text-ink">{t("settings-routing.open_studio")}</div>
          <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11.5px] text-ink-3">
            <span>{t("settings-routing.stat_projects", { count: projCount })}</span>
            <span>·</span>
            <span>{t("settings-routing.stat_routines", { count: routineCount })}</span>
            <span>·</span>
            <span>
              {data?.general_master.status === "ready"
                ? t("settings-routing.stat_general_ready")
                : t("settings-routing.stat_general_unset")}
            </span>
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          <Pill tone={enabled ? "green" : undefined}>
            {enabled ? t("settings-routing.status_on") : t("settings-routing.status_off")}
          </Pill>
          <Icon name="chevronRight" size={12} stroke={2} className="text-ink-3" />
        </div>
      </a>
    </Group>
  );
}

/** Wide-page Routing & triage settings view (no duplicate project creation or editing). */
export function SessionRoutingSettings({
  manager,
  section,
  initialData,
}: {
  manager?: string;
  /** Optional Settings search anchor used to activate the matching sub-tab. */
  section?: string | null;
  /** Optional static snapshot for tests or visual showcases; skips network fetches when provided. */
  initialData?: SessionRoutingSnapshot;
}) {
  const [config, setConfig] = useState<SessionRoutingConfig>(() => initialData?.payload.config ?? EMPTY_CONFIG);
  const [projects, setProjects] = useState<RoutedProjectView[]>(() => initialData?.payload.projects ?? []);
  const [generalMaster, setGeneralMaster] = useState<RoutedGeneralMasterView>(
    () => initialData?.payload.general_master ?? EMPTY_GENERAL,
  );
  const [leaders, setLeaders] = useState<RoutedLeaderSummary[]>(() => initialData?.payload.leaders ?? []);
  const [assistants, setAssistants] = useState<RoutedAssistantNode[]>(() => initialData?.payload.assistants ?? []);
  const [candidates, setCandidates] = useState<RoutedCandidateConversation[]>(
    () => initialData?.payload.candidates ?? [],
  );
  const [routines, setRoutines] = useState<RoutedRoutineRow[]>(() => initialData?.payload.routines ?? []);
  const [apiPools, setApiPools] = useState<RoutedPoolSummary[]>(() => initialData?.payload.api_pools ?? []);
  const [sessions, setSessions] = useState<RoutedSessionRow[]>(() => initialData?.sessions ?? []);
  const [canWrite, setCanWrite] = useState(() => Boolean(initialData?.payload.can_write));

  const [tab, setTab] = useState<StudioTab>(() => initialData?.tab ?? tabForSection(section) ?? "overview");
  const [loading, setLoading] = useState(() => !initialData);

  useEffect(() => {
    const next = tabForSection(section);
    if (next) setTab(next);
  }, [section]);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Triage prompt & run state
  const [projectModelDraft, setProjectModelDraft] = useState<Partial<Record<keyof ProjectModelSortSettings, string>>>({});
  const [triagePromptDraft, setTriagePromptDraft] = useState(() => initialData?.payload.config.triage_prompt ?? "");
  const [triageBusy, setTriageBusy] = useState(false);
  const [triageSummary, setTriageSummary] = useState<string | null>(null);

  // Live session trace filter
  const [sessionFilter, setSessionFilter] = useState<SessionFilter>("all");
  const [sessionQuery, setSessionQuery] = useState("");
  const [rowBusy, setRowBusy] = useState<string | null>(null);

  const applyPayload = useCallback((p: RoutingPayload) => {
    const cfg = p.config ?? EMPTY_CONFIG;
    setConfig({
      ...EMPTY_CONFIG,
      ...cfg,
      projects: cfg.projects ?? [],
      rules: cfg.rules ?? [],
      task_assignments: cfg.task_assignments ?? {},
      master_escalations: cfg.master_escalations ?? {},
      general_escalations: cfg.general_escalations ?? [],
    });
    setTriagePromptDraft(cfg.triage_prompt ?? "");
    setProjectModelDraft({});
    setProjects(p.projects ?? []);
    setGeneralMaster(p.general_master ?? EMPTY_GENERAL);
    setLeaders(p.leaders ?? []);
    setAssistants(p.assistants ?? []);
    setCandidates(p.candidates ?? []);
    setRoutines(p.routines ?? []);
    setApiPools(p.api_pools ?? []);
    setCanWrite(Boolean(p.can_write));
  }, []);

  const refresh = useCallback(
    async (quiet = false) => {
      if (initialData) return;
      if (!quiet) setError(null);
      const sessionsPromise = api<RoutingSessionsPayload>(routingPath("/assistant/routing/sessions", manager))
        .then((sess) => {
          if (sess) setSessions(sess.sessions ?? []);
        })
        .catch(() => null);
      try {
        const p = await api<RoutingPayload>(routingPath("/assistant/routing", manager));
        applyPayload(p);
      } catch (e) {
        if (!quiet) setError(errorText(e));
      } finally {
        setLoading(false);
      }
      void sessionsPromise;
    },
    [applyPayload, initialData, manager],
  );

  useEffect(() => {
    void refresh();
  }, [refresh]);

  // Auto-poll while the General manager or any project manager is starting asynchronously.
  const anyStarting = useMemo(
    () => generalMaster.status === "starting" || projects.some((p) => p.master_status === "starting"),
    [generalMaster.status, projects],
  );
  useEffect(() => {
    if (!anyStarting || initialData) return;
    const timer = window.setInterval(() => {
      void refresh(true);
    }, 2500);
    return () => window.clearInterval(timer);
  }, [anyStarting, initialData, refresh]);

  const saveConfig = useCallback(
    async (next: SessionRoutingConfig, msg?: string) => {
      if (!canWrite) return;
      setSaving(true);
      setError(null);
      try {
        const saved = await api<RoutingPayload>(routingPath("/assistant/routing", manager), {
          method: "PUT",
          body: routingPreferencesBody(next),
        });
        applyPayload(saved);
        if (msg) toast(msg);
        const sess = await api<RoutingSessionsPayload>(routingPath("/assistant/routing/sessions", manager)).catch(
          () => null,
        );
        if (sess) setSessions(sess.sessions ?? []);
      } catch (e) {
        const text = errorText(e);
        setError(text);
        toast(text, "error");
      } finally {
        setSaving(false);
      }
    },
    [applyPayload, canWrite, manager],
  );

  const startOrBindGeneralMaster = async (conversationId?: string) => {
    if (!canWrite) return;
    setSaving(true);
    setError(null);
    try {
      const res = await api<RoutingPayload>(routingPath("/assistant/routing/masters", manager), {
        method: "POST",
        body: JSON.stringify({
          is_general: true,
          name: generalMaster.name || t("settings-routing.general_title"),
          conversation_id: conversationId || undefined,
          escalation_targets: config.general_escalations,
          start_now: !conversationId,
        }),
      });
      applyPayload(res);
      toast(conversationId ? t("settings-routing.toast_saved") : t("settings-routing.toast_master_starting"));
    } catch (e) {
      const text = errorText(e);
      setError(text);
      toast(text, "error");
    } finally {
      setSaving(false);
    }
  };

  const openChat = (sid?: string, mid?: string) => {
    if (!sid) return;
    navigate({ name: "persona", sid, ...(mid ? { mid } : {}), ...(manager ? { manager } : {}) });
  };

  const toggleID = (list: string[] | undefined, id: string): string[] => {
    const cur = list ?? [];
    return cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id];
  };

  const assignRoutine = async (routineID: string, target: string) => {
    const next = { ...(config.task_assignments ?? {}) };
    if (!target) {
      delete next[routineID];
    } else {
      next[routineID] = target;
    }
    await saveConfig({ ...config, task_assignments: next }, t("settings-routing.toast_routine_assigned"));
  };

  const runTriage = async (dryRun: boolean, machineID?: string, sessionID?: string) => {
    if (!canWrite || triageBusy) return;
    setTriageBusy(true);
    setError(null);
    try {
      const res = await api<TriageRunResult>(routingPath("/assistant/routing/triage", manager), {
        method: "POST",
        body: JSON.stringify({
          dry_run: dryRun,
          ...(machineID ? { machine_id: machineID } : {}),
          ...(sessionID ? { session_id: sessionID } : {}),
        }),
      });
      const text = t("settings-routing.triage_done", {
        classified: res.classified,
        cached: res.cached,
        skipped: res.skipped,
        errors: res.errors,
      });
      setTriageSummary(text);
      toast(text);
      await refresh(true);
    } catch (e) {
      const text = errorText(e);
      setError(text);
      toast(text, "error");
    } finally {
      setTriageBusy(false);
    }
  };

  const reassignSession = async (row: RoutedSessionRow, targetDirection: string) => {
    if (!canWrite) return;
    const key = `${row.machine_id}:${row.session_id}`;
    setRowBusy(key);
    try {
      if (row.is_routine) {
        const target =
          targetDirection === "__general__"
            ? "general"
            : projects.find((p) => p.master_id === targetDirection || p.manager?.direction_id === targetDirection)
                ?.id ?? targetDirection;
        await assignRoutine(row.session_id, target);
      } else {
        await api(
          routingPath(`/assistant/sessions/${enc(row.machine_id)}/${enc(row.session_id)}/direction`, manager),
          {
            method: "PUT",
            body: JSON.stringify({ direction_id: targetDirection }),
          },
        );
        toast(t("settings-routing.toast_reassigned"));
        await refresh(true);
      }
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setRowBusy(null);
    }
  };

  // Live session counts per project / general master / assistant
  const sessionCounts = useMemo(() => {
    const byProject: Record<string, number> = {};
    const byDirection: Record<string, number> = {};
    let directMain = 0;
    const ccByAssistant: Record<string, number> = {};
    let generalCount = 0;
    for (const s of sessions) {
      if (s.project_id) byProject[s.project_id] = (byProject[s.project_id] ?? 0) + 1;
      if (s.direction_id) byDirection[s.direction_id] = (byDirection[s.direction_id] ?? 0) + 1;
      if (s.is_general_master) generalCount++;
      if (!s.direction_id) directMain++;
      for (const rt of s.report_to ?? []) {
        ccByAssistant[rt] = (ccByAssistant[rt] ?? 0) + 1;
      }
    }
    return { byProject, byDirection, directMain, ccByAssistant, generalCount };
  }, [sessions]);

  const filteredSessions = useMemo(() => {
    const q = sessionQuery.trim().toLowerCase();
    return sessions.filter((s) => {
      if (sessionFilter === "project" && (!s.direction_id || s.is_general_master)) return false;
      if (sessionFilter === "general" && !s.is_general_master) return false;
      if (sessionFilter === "routine" && !s.is_routine) return false;
      if (sessionFilter === "triage" && s.source !== "triage" && !s.classification) return false;
      if (sessionFilter === "main" && s.direction_id !== "") return false;
      if (!q) return true;
      return (
        s.title.toLowerCase().includes(q) ||
        (s.cwd ?? "").toLowerCase().includes(q) ||
        (s.project_name ?? "").toLowerCase().includes(q) ||
        (s.direction_name ?? "").toLowerCase().includes(q) ||
        (s.match_reason ?? "").toLowerCase().includes(q) ||
        (s.classification?.reason ?? "").toLowerCase().includes(q)
      );
    });
  }, [sessions, sessionFilter, sessionQuery]);

  const readyMastersCount =
    projects.filter((p) => p.manager?.state === "running" || (!p.manager && p.master_status === "ready")).length +
    (generalMaster.status === "ready" ? 1 : 0);

  const projectsRoute = { name: "module" as const, module: "projects", base: "projects", path: [] as string[] };
  const rulesPathHref = `${BASE}/projects/rules`;

  if (loading) {
    return (
      <div className="flex items-center justify-center py-16">
        <Spinner size={20} />
      </div>
    );
  }

  return (
    <div className="space-y-5" data-testid="session-routing-studio">
      {/* ── Top Header ──────────────────────────────────────────────────── */}
      <section className="rounded-card bg-surface p-4 shadow-card sm:p-5">
        <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between sm:gap-4">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <h1 className="text-[16px] font-semibold text-ink">{t("settings-routing.title")}</h1>
              <Pill tone={config.enabled ? "green" : undefined}>
                {config.enabled ? t("settings-routing.status_on") : t("settings-routing.status_off")}
              </Pill>
              {anyStarting && (
                <span className="inline-flex items-center gap-1.5 rounded-full bg-accent-tint px-2.5 py-0.5 text-[11px] font-medium text-accent-ink">
                  <Spinner size={11} />
                  {t("settings-routing.master_starting")}
                </span>
              )}
            </div>
            <p className="mt-1 text-[12.5px] leading-relaxed text-ink-3">{t("settings-routing.studio_subtitle")}</p>
          </div>
          <div className="flex shrink-0 items-center gap-2.5">
            <span className="text-[12.5px] font-medium text-ink-2">{t("settings-routing.enabled")}</span>
            <Switch
              on={config.enabled}
              disabled={!canWrite || saving}
              onChange={(v) => void saveConfig({ ...config, enabled: v }, t("settings-routing.toast_saved"))}
              label={t("settings-routing.enabled")}
            />
          </div>
        </div>

        {/* Sub-tab navigation */}
        <div className="mt-4 flex flex-wrap items-center justify-between gap-3 border-t border-line pt-3.5">
          <div className="flex flex-wrap items-center gap-1.5" role="tablist" aria-label={t("settings-routing.title")}>
            {(
              [
                { id: "overview", label: t("settings-routing.tab_overview"), count: projects.length },
                { id: "routines", label: t("settings-routing.tab_routines"), count: routines.length },
                { id: "triage", label: t("settings-routing.tab_triage"), count: null },
                { id: "sessions", label: t("settings-routing.tab_sessions"), count: sessions.length },
              ] as const
            ).map((item) => {
              const active = tab === item.id;
              return (
                <button
                  key={item.id}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  onClick={() => setTab(item.id)}
                  className={cx(
                    "touch-hit inline-flex items-center gap-1.5 whitespace-nowrap rounded-control px-3 py-1.5 text-[12.5px] font-medium transition-colors",
                    active ? "bg-accent text-white shadow-sm" : "bg-field text-ink-2 hover:bg-hover hover:text-ink",
                  )}
                >
                  <span>{item.label}</span>
                  {item.count !== null && (
                    <span
                      className={cx(
                        "rounded-full px-1.5 text-[10.5px] tabular-nums",
                        active ? "bg-white/20 text-white" : "bg-surface text-ink-3",
                      )}
                    >
                      {item.count}
                    </span>
                  )}
                </button>
              );
            })}
          </div>

          <div className="flex flex-wrap items-center gap-1.5 text-[11.5px] text-ink-3">
            <Pill>{t("settings-routing.stat_masters", { count: readyMastersCount })}</Pill>
            <Pill>{t("settings-routing.stat_assistants", { count: assistants.length })}</Pill>
            <Button size="sm" tone="quiet" onClick={() => void refresh()} disabled={saving}>
              {t("settings-routing.refresh")}
            </Button>
          </div>
        </div>

        {!canWrite && (
          <div className="mt-3 rounded-control bg-field px-3 py-2 text-[12px] text-ink-3">
            {t("settings-routing.readonly_hint")}
          </div>
        )}
        {error && (
          <div role="alert" className="mt-3 rounded-control bg-red-tint px-3 py-2 text-[12px] text-red">
            {error}
          </div>
        )}
      </section>

      {/* ── TAB 1: Overview (Compact Project Links + General Manager + Assistants) ── */}
      {tab === "overview" && (
        <div className="space-y-5">
          {/* Compact Projects List (read-only links to Project pages) */}
          <section className="space-y-2.5" data-testid="routing-projects-list">
            <div className="flex flex-wrap items-center justify-between gap-2 px-1">
              <div className="min-w-0">
                <h2 className="text-[14px] font-semibold text-ink">{t("settings-routing.projects_section_title")}</h2>
                <p className="mt-0.5 text-[12px] text-ink-3">{t("settings-routing.projects_section_hint")}</p>
              </div>
              <a
                href={href(projectsRoute)}
                onClick={(e) => onLinkClick(e, projectsRoute)}
                data-testid="manage-projects-link"
                className="touch-hit inline-flex h-8 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-control bg-surface px-3 text-[12.5px] font-medium text-accent-ink shadow-btn transition-colors hover:bg-hover"
              >
                <span>{t("settings-routing.manage_projects")}</span>
                <Icon name="arrowUpRight" size={13} />
              </a>
            </div>

            <div className="overflow-hidden rounded-card bg-surface shadow-card">
              {projects.length === 0 ? (
                <div className="px-4 py-4 text-[12.5px] text-ink-3">{t("settings-routing.projects_empty")}</div>
              ) : (
                <div className="divide-y divide-line">
                  {projects.map((proj) => {
                    const slug = projectRouteId(proj);
                    const linkSlug = projectLinkSlug(proj);
                    const to = linkSlug ? { name: "module" as const, module: "projects", base: "projects", path: [linkSlug] } : null;
                    const badge = projectManagerBadge(proj);
                    const managerName = proj.manager?.name || proj.master_name;
                    const sCount = Math.max(
                      proj.session_count,
                      sessionCounts.byProject[slug] ?? 0,
                      proj.master_id ? (sessionCounts.byDirection[proj.master_id] ?? 0) : 0,
                    );
                    const content = (
                      <>
                        <div className="flex min-w-0 flex-1 items-center gap-2.5">
                          <Icon name="folder" size={15} className="shrink-0 text-accent-ink" />
                          <div className="min-w-0 flex-1">
                            <div className="flex flex-wrap items-center gap-2">
                              <span className="truncate text-[13.5px] font-medium text-ink">{proj.name}</span>
                              <Pill tone={badge.tone}>{badge.label}</Pill>
                            </div>
                            {managerName && managerName !== proj.name && (
                              <div className="mt-0.5 truncate text-[12px] text-ink-3">{managerName}</div>
                            )}
                          </div>
                        </div>
                        <div className="flex shrink-0 items-center gap-2 text-[12px] tabular-nums text-ink-3">
                          <span>
                            {t("settings-routing.project_counts", { sessions: sCount, routines: proj.routine_count })}
                          </span>
                          {to && <Icon name="chevronRight" size={14} className="text-ink-3" />}
                        </div>
                      </>
                    );
                    return to ? (
                      <a
                        key={slug}
                        href={href(to)}
                        onClick={(e) => onLinkClick(e, to)}
                        data-testid={`routing-project-row-${slug}`}
                        className="touch-hit flex min-h-12 flex-wrap items-center justify-between gap-3 px-4 py-2.5 transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
                      >
                        {content}
                      </a>
                    ) : (
                      <div
                        key={slug}
                        data-testid={`routing-project-row-${slug}`}
                        className="flex min-h-12 flex-wrap items-center justify-between gap-3 px-4 py-2.5"
                      >
                        {content}
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          </section>

          {/* General / Unsorted Manager Card */}
          <section
            data-settings-group="routing-general"
            data-testid="general-master-card"
            className="rounded-card bg-surface p-4 shadow-card sm:p-5"
          >
            <div className="flex flex-wrap items-start justify-between gap-3">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="text-[14px] font-semibold text-ink">{t("settings-routing.general_title")}</h2>
                  <Pill
                    tone={
                      generalMaster.status === "ready"
                        ? "green"
                        : generalMaster.status === "starting"
                          ? "accent"
                          : generalMaster.status === "error"
                            ? "red"
                            : undefined
                    }
                  >
                    {generalMaster.status === "ready"
                      ? t("settings-routing.master_ready")
                      : generalMaster.status === "starting"
                        ? t("settings-routing.master_starting")
                        : generalMaster.status === "error"
                          ? t("settings-routing.master_error")
                          : t("settings-routing.stat_general_unset")}
                  </Pill>
                </div>
                <p className="mt-1 text-[12px] leading-relaxed text-ink-3">{t("settings-routing.general_subtitle")}</p>
              </div>
              <div className="text-[12px] tabular-nums text-ink-3">
                {t("settings-routing.project_counts", {
                  sessions: sessionCounts.generalCount,
                  routines: generalMaster.routine_count,
                })}
              </div>
            </div>

            <div className="mt-3.5 grid grid-cols-1 gap-3 lg:grid-cols-2">
              <div className="rounded-control bg-inset p-3 shadow-hairline">
                {generalMaster.status === "ready" && generalMaster.id ? (
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="min-w-0">
                      <div className="truncate text-[13px] font-medium text-ink">
                        {generalMaster.name || generalMaster.id}
                      </div>
                      <div className="font-mono text-[11px] text-ink-3">{generalMaster.id.slice(0, 16)}</div>
                    </div>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <Button size="sm" tone="quiet" onClick={() => openChat(generalMaster.id, generalMaster.machine_id)}>
                        {t("settings-routing.open_chat")}
                      </Button>
                      {canWrite && (
                        <Button
                          size="sm"
                          tone="quiet"
                          disabled={saving}
                          onClick={() =>
                            void saveConfig({ ...config, general_master_id: "" }, t("settings-routing.toast_saved"))
                          }
                        >
                          {t("settings-routing.general_clear")}
                        </Button>
                      )}
                    </div>
                  </div>
                ) : generalMaster.status === "starting" ? (
                  <div className="flex items-center gap-2 text-[12px] text-accent-ink">
                    <Spinner size={14} />
                    <span>{t("settings-routing.master_starting_hint")}</span>
                  </div>
                ) : (
                  <div className="space-y-2">
                    <p className="text-[12px] text-ink-3">{t("settings-routing.general_fallback_note")}</p>
                    {generalMaster.error && <div className="text-[11.5px] text-red">{generalMaster.error}</div>}
                    {canWrite && (
                      <div className="flex flex-wrap items-center gap-2">
                        <Button
                          size="sm"
                          tone="accent"
                          disabled={saving}
                          onClick={() => void startOrBindGeneralMaster()}
                        >
                          {t("settings-routing.general_start_btn")}
                        </Button>
                        {(leaders.length > 0 || candidates.length > 0) && (
                          <select
                            value=""
                            disabled={saving}
                            onChange={(e) => {
                              if (e.target.value) void startOrBindGeneralMaster(e.target.value);
                            }}
                            className={cx(settingsInputClass, "w-auto max-w-[260px] flex-1")}
                          >
                            <option value="">{t("settings-routing.general_bind_placeholder")}</option>
                            {leaders.map((l) => (
                              <option key={l.id} value={l.id}>
                                {l.name}
                              </option>
                            ))}
                            {candidates.map((c) => (
                              <option key={c.id} value={c.id}>
                                {c.title}
                              </option>
                            ))}
                          </select>
                        )}
                      </div>
                    )}
                  </div>
                )}
              </div>

              <div className="rounded-control bg-inset p-3 shadow-hairline">
                <div className="mb-1.5 text-[11.5px] font-medium text-ink-2">{t("settings-routing.escalates_to")}</div>
                <div className="flex flex-wrap gap-1.5">
                  {assistants.map((a) => {
                    const activeList = generalMaster.escalation_targets ?? config.general_escalations ?? [];
                    const on = activeList.includes(a.id);
                    return (
                      <button
                        key={a.id}
                        type="button"
                        disabled={!canWrite || saving}
                        onClick={() =>
                          void saveConfig(
                            {
                              ...config,
                              general_escalations: toggleID(
                                config.general_escalations?.length ? config.general_escalations : activeList,
                                a.id,
                              ),
                            },
                            t("settings-routing.toast_saved"),
                          )
                        }
                        className={cx(
                          "touch-hit rounded-full px-2.5 py-1 text-[11.5px] transition-colors",
                          on
                            ? "bg-accent-tint font-medium text-accent-ink shadow-hairline"
                            : "bg-surface text-ink-2 shadow-hairline hover:bg-hover",
                        )}
                      >
                        {a.name}
                        {a.is_main && a.name !== t("settings-routing.main_badge")
                          ? ` · ${t("settings-routing.main_badge")}`
                          : ""}
                      </button>
                    );
                  })}
                </div>
              </div>
            </div>
          </section>

          {/* Assistants & Escalation Layer (read-only summary) */}
          <section className="rounded-card bg-surface p-4 shadow-card">
            <div className="mb-3">
              <h2 className="text-[13.5px] font-semibold text-ink">{t("settings-routing.assistants_title")}</h2>
              <p className="mt-0.5 text-[12px] text-ink-3">{t("settings-routing.assistants_hint")}</p>
            </div>
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-3">
              {assistants.map((a) => {
                const escFromCount =
                  projects.filter((p) => (p.effective_escalations ?? []).includes(a.id)).length +
                  (generalMaster.status === "ready" && (generalMaster.escalation_targets ?? []).includes(a.id) ? 1 : 0);
                return (
                  <div key={a.id} className="rounded-control bg-inset p-3 shadow-hairline">
                    <div className="flex items-center justify-between gap-2">
                      <div className="min-w-0 flex-1 truncate text-[13px] font-medium text-ink">{a.name}</div>
                      {a.is_main && <Pill tone="accent">{t("settings-routing.main_badge")}</Pill>}
                    </div>
                    <div className="mt-2 flex flex-wrap items-center gap-1.5 text-[11px] text-ink-3">
                      {a.is_main && (
                        <>
                          <span>{t("settings-routing.assistant_direct", { count: sessionCounts.directMain })}</span>
                          <span>·</span>
                        </>
                      )}
                      <span>{t("settings-routing.assistant_cc", { count: sessionCounts.ccByAssistant[a.id] ?? 0 })}</span>
                      <span>·</span>
                      <span>{t("settings-routing.assistant_esc", { count: escFromCount })}</span>
                    </div>
                    <div className="mt-2.5">
                      <Button size="sm" tone="quiet" onClick={() => openChat(a.id, a.machine_id)}>
                        {t("settings-routing.open_chat")}
                      </Button>
                    </div>
                  </div>
                );
              })}
            </div>
          </section>
        </div>
      )}

      {/* ── TAB 2: Routine Ownership ────────────────────────────────────── */}
      {tab === "routines" && (
        <section
          data-settings-group="routing-routines"
          data-testid="routines-ownership-panel"
          className="rounded-card bg-surface shadow-card"
        >
          <div className="border-b border-line px-4 py-3.5 sm:px-5">
            <h2 className="text-[14px] font-semibold text-ink">{t("settings-routing.routines_title")}</h2>
            <p className="mt-0.5 text-[12px] text-ink-3">{t("settings-routing.routines_hint")}</p>
          </div>
          {routines.length === 0 ? (
            <SettingsHint>{t("settings-routing.routines_empty")}</SettingsHint>
          ) : (
            <div className="divide-y divide-line">
              {routines.map((rt) => (
                <div
                  key={`${rt.kind}:${rt.id}`}
                  className="flex flex-wrap items-center justify-between gap-3 px-4 py-3 sm:px-5"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Pill tone={rt.kind === "task" ? "accent" : undefined}>
                        {rt.kind === "task"
                          ? t("settings-routing.routine_kind_task")
                          : t("settings-routing.routine_kind_run")}
                      </Pill>
                      <span className="truncate text-[13px] font-medium text-ink">{rt.title}</span>
                      {rt.schedule && <span className="text-[11.5px] text-ink-3">{rt.schedule}</span>}
                    </div>
                    <div className="flex flex-wrap items-center gap-2 text-[11.5px] text-ink-3">
                      <Pill tone={rt.is_general_master ? "orange" : rt.direction_id ? "green" : undefined}>
                        {rt.project_name || rt.direction_name || sourceLabel(rt.source)}
                      </Pill>
                      {rt.match_reason && <span className="truncate">{rt.match_reason}</span>}
                    </div>
                  </div>
                  <div className="flex shrink-0 flex-wrap items-center gap-2">
                    <select
                      aria-label={rt.title}
                      value={rt.assigned_target ?? ""}
                      disabled={!canWrite || saving}
                      onChange={(e) => void assignRoutine(rt.id, e.target.value)}
                      className={cx(settingsInputClass, "w-auto max-w-[240px]")}
                    >
                      <option value="">{t("settings-routing.routine_assign_auto")}</option>
                      <option value="general">{t("settings-routing.routine_assign_general")}</option>
                      {projects.map((p) => {
                        const slug = projectRouteId(p);
                        return (
                          <option key={slug} value={slug}>
                            {t("settings-routing.routine_assign_project", { name: p.name })}
                          </option>
                        );
                      })}
                    </select>
                    {rt.session_id && (
                      <Button size="sm" tone="quiet" onClick={() => openChat(rt.session_id, rt.machine_id)}>
                        {t("settings-routing.routine_open")}
                      </Button>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </section>
      )}

      {/* ── TAB 3: Model Triage ─────────────────────────────────────────── */}
      {tab === "triage" && (
        <div className="space-y-5">
          <Group
            title={t("settings-routing.triage_title")}
            footer={t("settings-routing.triage_hint")}
            anchor="routing-triage"
          >
            <Row
              label={t("settings-routing.hide_from_main")}
              hint={t("settings-routing.hide_from_main_hint")}
              wrapHint
            >
              <Switch
                on={config.hide_routed_from_main}
                disabled={!canWrite || saving}
                onChange={(v) => void saveConfig({ ...config, hide_routed_from_main: v })}
                label={t("settings-routing.hide_from_main")}
              />
            </Row>
            <Row label={t("settings-routing.auto_triage")} hint={t("settings-routing.auto_triage_hint")} wrapHint>
              <Switch
                on={config.auto_triage}
                disabled={!canWrite || saving}
                onChange={(v) => void saveConfig({ ...config, auto_triage: v })}
                label={t("settings-routing.auto_triage")}
              />
            </Row>
            <Row label={t("settings-routing.kb_fallback")} hint={t("settings-routing.kb_fallback_hint")} wrapHint>
              <Switch
                on={config.kb_project_fallback}
                disabled={!canWrite || saving}
                onChange={(v) => void saveConfig({ ...config, kb_project_fallback: v })}
                label={t("settings-routing.kb_fallback")}
              />
            </Row>
            <Row label={t("settings-routing.triage_pool")}>
              <select
                value={config.triage_pool_id ?? ""}
                disabled={!canWrite || saving}
                onChange={(e) =>
                  void saveConfig({ ...config, triage_pool_id: e.target.value }, t("settings-routing.toast_saved"))
                }
                className={cx(settingsInputClass, "w-auto max-w-[260px]")}
              >
                <option value="">{t("settings-routing.triage_pool_default")}</option>
                {apiPools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name} ({p.id})
                  </option>
                ))}
              </select>
            </Row>
            <Row label={t("settings-routing.naming_pool")}>
              <select
                value={config.naming_pool_id ?? ""}
                disabled={!canWrite || saving}
                onChange={(e) =>
                  void saveConfig({ ...config, naming_pool_id: e.target.value }, t("settings-routing.toast_saved"))
                }
                className={cx(settingsInputClass, "w-auto max-w-[260px]")}
              >
                <option value="">{t("settings-routing.naming_pool_default")}</option>
                {apiPools.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.name} ({p.id})
                  </option>
                ))}
              </select>
            </Row>
            {config.project_model_sort && (
              <form
                className="space-y-2.5 px-4 py-3"
                onSubmit={(event) => {
                  event.preventDefault();
                  const saved = config.project_model_sort!;
                  const next = {
                    suggest_threshold: Number(projectModelDraft.suggest_threshold || saved.suggest_threshold),
                    assign_threshold: Number(projectModelDraft.assign_threshold || saved.assign_threshold),
                    hourly_call_budget: Number(projectModelDraft.hourly_call_budget || saved.hourly_call_budget),
                  };
                  void saveConfig({ ...config, project_model_sort: next }, t("settings-routing.toast_saved"));
                }}
              >
                <div className="text-sm font-medium text-ink">{t("settings-routing.project_model_sort")}</div>
                <p className="text-sm text-ink-3">{t("settings-routing.project_model_sort_hint")}</p>
                <div className="flex flex-wrap gap-3">
                  {PROJECT_MODEL_FIELDS.map((field) => (
                    <label key={field} className="space-y-1">
                      <span className="block text-sm text-ink-2">{t(`settings-routing.project_${field}`)}</span>
                      <input
                        className={settingsInputClass}
                        type="number"
                        required
                        min={0}
                        max={field === "hourly_call_budget" ? 5000 : 1}
                        step={field === "hourly_call_budget" ? 1 : "any"}
                        value={projectModelDraft[field] ?? config.project_model_sort![field]}
                        onChange={(event) => setProjectModelDraft({ ...projectModelDraft, [field]: event.target.value })}
                        disabled={!canWrite || saving}
                      />
                    </label>
                  ))}
                </div>
                <Button
                  type="submit"
                  size="sm"
                  tone="secondary"
                  disabled={!canWrite || saving || PROJECT_MODEL_FIELDS.every((field) => !projectModelDraft[field] ||
                    Number(projectModelDraft[field]) === config.project_model_sort![field])}
                >
                  {t("settings-routing.project_sort_save")}
                </Button>
              </form>
            )}
            <div className="space-y-2.5 px-4 py-3">
              <div className="text-[12.5px] font-medium text-ink">{t("settings-routing.triage_prompt_label")}</div>
              <textarea
                rows={3}
                value={triagePromptDraft}
                disabled={!canWrite || saving}
                onChange={(e) => setTriagePromptDraft(e.target.value)}
                placeholder={t("settings-routing.triage_prompt_placeholder")}
                className="w-full rounded-control bg-field px-3 py-2 text-[12.5px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
              />
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    size="sm"
                    tone="quiet"
                    busy={triageBusy}
                    disabled={!canWrite || triageBusy}
                    onClick={() => void runTriage(true)}
                  >
                    {t("settings-routing.run_dry")}
                  </Button>
                  <Button
                    size="sm"
                    tone="accent"
                    busy={triageBusy}
                    disabled={!canWrite || triageBusy}
                    onClick={() => void runTriage(false)}
                  >
                    {t("settings-routing.run_live")}
                  </Button>
                </div>
                <Button
                  size="sm"
                  tone="quiet"
                  disabled={!canWrite || saving || triagePromptDraft === (config.triage_prompt ?? "")}
                  onClick={() =>
                    void saveConfig({ ...config, triage_prompt: triagePromptDraft }, t("settings-routing.toast_saved"))
                  }
                >
                  {t("settings-routing.save_triage_prompt")}
                </Button>
              </div>
              {triageSummary && <div className="text-[12px] text-ink-2">{triageSummary}</div>}
            </div>
          </Group>

          <div className="flex items-center gap-2 rounded-card bg-inset px-4 py-3 text-[12.5px] text-ink-2 shadow-hairline">
            <Icon name="info" size={14} className="shrink-0 text-ink-3" />
            <span>
              {tRich("settings-routing.triage_rules_pointer", {
                rules: (
                  <a
                    href={rulesPathHref}
                    data-testid="routing-rules-link"
                    onClick={(e) => {
                      if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
                      e.preventDefault();
                      navigate("/projects/rules");
                    }}
                    className="font-medium text-accent-ink underline-offset-2 hover:underline"
                  >
                    {t("settings-routing.triage_rules_link")}
                  </a>
                ),
              })}
            </span>
          </div>
        </div>
      )}

      {/* ── TAB 4: Live Session Tracking ────────────────────────────────── */}
      {tab === "sessions" && (
        <section
          data-settings-group="routing-sessions"
          data-testid="live-session-trace"
          className="rounded-card bg-surface shadow-card"
        >
          <div className="space-y-3 border-b border-line px-4 py-3.5 sm:px-5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <h2 className="text-[14px] font-semibold text-ink">{t("settings-routing.sessions_title")}</h2>
                <p className="mt-0.5 text-[12px] text-ink-3">{t("settings-routing.sessions_hint")}</p>
              </div>
              <input
                type="search"
                value={sessionQuery}
                onChange={(e) => setSessionQuery(e.target.value)}
                placeholder={t("settings-routing.sessions_search")}
                className={cx(settingsInputClass, "w-full sm:w-64")}
              />
            </div>
            <div className="flex flex-wrap gap-1.5">
              {(
                [
                  ["all", t("settings-routing.filter_all")],
                  ["project", t("settings-routing.filter_project")],
                  ["general", t("settings-routing.filter_general")],
                  ["routine", t("settings-routing.filter_routine")],
                  ["triage", t("settings-routing.filter_triage")],
                  ["main", t("settings-routing.filter_main")],
                ] as const
              ).map(([id, label]) => (
                <button
                  key={id}
                  type="button"
                  onClick={() => setSessionFilter(id)}
                  className={cx(
                    "touch-hit rounded-full px-2.5 py-0.5 text-[11.5px] transition-colors",
                    sessionFilter === id
                      ? "bg-accent-tint font-medium text-accent-ink shadow-hairline"
                      : "bg-field text-ink-2 hover:bg-hover",
                  )}
                >
                  {label}
                </button>
              ))}
            </div>
          </div>

          {filteredSessions.length === 0 ? (
            <SettingsHint>{t("settings-routing.sessions_empty")}</SettingsHint>
          ) : (
            <div className="divide-y divide-line">
              {filteredSessions.slice(0, 120).map((row) => {
                const rowKey = `${row.machine_id}:${row.session_id}`;
                return (
                  <div
                    key={rowKey}
                    className="flex flex-col gap-2.5 px-4 py-3 sm:px-5 lg:flex-row lg:items-center lg:justify-between"
                  >
                    <div className="min-w-0 flex-1 space-y-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        {row.is_routine && <Pill tone="accent">{t("settings-routing.routine_kind_run")}</Pill>}
                        <span className="truncate text-[13px] font-medium text-ink">{row.title}</span>
                        <Pill tone={row.is_general_master ? "orange" : row.direction_id ? "green" : undefined}>
                          {row.project_name || row.direction_name || t("settings-routing.source_main")}
                        </Pill>
                        <Pill>{sourceLabel(row.source)}</Pill>
                        {row.default_pool && <Pill>{row.default_pool}</Pill>}
                      </div>
                      {row.cwd && <div className="truncate font-mono text-[11px] text-ink-3">{row.cwd}</div>}
                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11.5px] text-ink-2">
                        {row.match_reason && (
                          <span>
                            <span className="text-ink-3">{t("settings-routing.reason_rule")}: </span>
                            {row.match_reason}
                          </span>
                        )}
                        {row.classification?.reason && (
                          <span>
                            <span className="text-ink-3">{t("settings-routing.reason_model")}: </span>
                            {row.classification.reason}
                            {(row.classification.pool_used || row.classification.model_used) && (
                              <span className="ml-1 font-mono text-[10.5px] text-ink-3">
                                {[row.classification.pool_used, row.classification.model_used]
                                  .filter(Boolean)
                                  .join(" / ")}
                              </span>
                            )}
                          </span>
                        )}
                      </div>
                    </div>

                    {canWrite && (
                      <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                        <select
                          aria-label={row.title}
                          value={row.is_general_master && row.is_routine ? "__general__" : row.direction_id}
                          disabled={rowBusy === rowKey}
                          onChange={(e) => void reassignSession(row, e.target.value)}
                          className={cx(settingsInputClass, "h-7 w-auto max-w-[190px] text-[12px]")}
                        >
                          <option value="">{t("settings-routing.rule_target_main")}</option>
                          {row.is_routine && generalMaster.id && (
                            <option value="__general__">{t("settings-routing.routine_assign_general")}</option>
                          )}
                          {leaders.map((l) => (
                            <option key={l.id} value={l.id}>
                              {l.project_name || l.name}
                            </option>
                          ))}
                        </select>
                        {!row.is_routine && (
                          <Button
                            size="sm"
                            tone="quiet"
                            disabled={triageBusy}
                            onClick={() => void runTriage(false, row.machine_id, row.session_id)}
                          >
                            {t("settings-routing.retriage_session")}
                          </Button>
                        )}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </section>
      )}
    </div>
  );
}
