import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { api, enc, errorText } from "../../lib/api";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import { Button, cx, Spinner, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, Pill, Row, SettingsHint, settingsInputClass, Switch } from "./SettingsParts";
import { settingsHref } from "./nav";

export interface RoutingProject {
  id: string;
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

export interface RoutedProjectView extends RoutingProject {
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

export interface SessionRoutingConfig {
  enabled: boolean;
  hide_routed_from_main: boolean;
  auto_triage: boolean;
  kb_project_fallback: boolean;
  triage_pool_id?: string;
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

interface RoutingPayload {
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

type StudioTab = "topology" | "routines" | "rules" | "sessions";
type SessionFilter = "all" | "project" | "general" | "routine" | "triage" | "main";

const EMPTY_CONFIG: SessionRoutingConfig = {
  enabled: false,
  hide_routed_from_main: true,
  auto_triage: false,
  kb_project_fallback: false,
  triage_pool_id: "",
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

function routingPath(base: string, manager?: string): string {
  return manager ? `${base}?manager=${enc(manager)}` : base;
}

function sourceLabel(source: string): string {
  const key = `settings-routing.source_${source}`;
  const val = t(key);
  return val === key ? source : val;
}

function parseFolderList(raw: string): string[] {
  return raw
    .split(/[\n,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

/** Compact summary card rendered inside the narrow 760px Assistant Profile settings page. */
export function SessionRoutingSummaryRow({ manager }: { manager?: string }) {
  const [data, setData] = useState<RoutingPayload | null>(null);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      const res = await api<RoutingPayload>(routingPath("/api/v1/assistant/routing", manager));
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
      const saved = await api<RoutingPayload>(routingPath("/api/v1/assistant/routing", manager), {
        method: "PUT",
        body: JSON.stringify({ ...data.config, enabled: next }),
      });
      setData(saved);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const href = settingsHref("routing", null, false, manager);
  const projCount = data?.projects?.length ?? 0;
  const routineCount = data?.routines?.length ?? 0;
  const enabled = data?.config.enabled ?? false;

  return (
    <Group title={t("settings-routing.summary_title")} anchor="session-routing">
      <Row
        label={t("settings-routing.enabled")}
        hint={t("settings-routing.summary_hint")}
        wrapHint
      >
        <Switch
          on={enabled}
          disabled={!data || !data.can_write || busy}
          onChange={(v) => void toggleEnabled(v)}
          label={t("settings-routing.enabled")}
        />
      </Row>
      <a
        href={href}
        onClick={(e) => {
          e.preventDefault();
          navigate(href);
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
            <span>{data?.general_master.status === "ready" ? t("settings-routing.stat_general_ready") : t("settings-routing.stat_general_unset")}</span>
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

/** Full wide-page (max-w-[1120px]) Magpie-style Projects & Routing Studio. */
export function SessionRoutingSettings({ manager }: { manager?: string }) {
  const machines = useStore((s) => s.machines);
  const [config, setConfig] = useState<SessionRoutingConfig>(EMPTY_CONFIG);
  const [projects, setProjects] = useState<RoutedProjectView[]>([]);
  const [generalMaster, setGeneralMaster] = useState<RoutedGeneralMasterView>(EMPTY_GENERAL);
  const [leaders, setLeaders] = useState<RoutedLeaderSummary[]>([]);
  const [assistants, setAssistants] = useState<RoutedAssistantNode[]>([]);
  const [candidates, setCandidates] = useState<RoutedCandidateConversation[]>([]);
  const [routines, setRoutines] = useState<RoutedRoutineRow[]>([]);
  const [apiPools, setApiPools] = useState<RoutedPoolSummary[]>([]);
  const [nodePools, setNodePools] = useState<RoutedPoolSummary[]>([]);
  const [sessions, setSessions] = useState<RoutedSessionRow[]>([]);
  const [canWrite, setCanWrite] = useState(false);

  const [tab, setTab] = useState<StudioTab>("topology");
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Create Project inline form
  const [createOpen, setCreateOpen] = useState(false);
  const [newName, setNewName] = useState("");
  const [newDesc, setNewDesc] = useState("");
  const [newFolders, setNewFolders] = useState("");
  const [newMachine, setNewMachine] = useState("*");
  const [newPool, setNewPool] = useState("");
  const [newMasterMode, setNewMasterMode] = useState<"auto" | "none" | string>("auto");
  const [newEsc, setNewEsc] = useState<string[]>([]);
  const [newCC, setNewCC] = useState<string[]>([]);
  const [creating, setCreating] = useState(false);

  // Inline add-folder per project card
  const [folderDrafts, setFolderDrafts] = useState<Record<string, string>>({});

  // Triage prompt & run state
  const [triagePromptDraft, setTriagePromptDraft] = useState("");
  const [triageBusy, setTriageBusy] = useState(false);
  const [triageSummary, setTriageSummary] = useState<string | null>(null);

  // Standalone override rule form
  const [ruleMachine, setRuleMachine] = useState("*");
  const [rulePattern, setRulePattern] = useState("");
  const [ruleTarget, setRuleTarget] = useState("");
  const [rulePool, setRulePool] = useState("");
  const [rulePriority, setRulePriority] = useState("10");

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
    setProjects(p.projects ?? []);
    setGeneralMaster(p.general_master ?? EMPTY_GENERAL);
    setLeaders(p.leaders ?? []);
    setAssistants(p.assistants ?? []);
    setCandidates(p.candidates ?? []);
    setRoutines(p.routines ?? []);
    setApiPools(p.api_pools ?? []);
    setNodePools(p.node_pools ?? []);
    setCanWrite(Boolean(p.can_write));
  }, []);

  const refresh = useCallback(async (quiet = false) => {
    if (!quiet) setError(null);
    try {
      const [p, sess] = await Promise.all([
        api<RoutingPayload>(routingPath("/api/v1/assistant/routing", manager)),
        api<RoutingSessionsPayload>(routingPath("/api/v1/assistant/routing/sessions", manager)).catch(() => null),
      ]);
      applyPayload(p);
      if (sess) setSessions(sess.sessions ?? []);
    } catch (e) {
      if (!quiet) setError(errorText(e));
    } finally {
      setLoading(false);
    }
  }, [applyPayload, manager]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  // Auto-poll while any Project Master or General Master is starting asynchronously in background.
  const anyStarting = useMemo(
    () => generalMaster.status === "starting" || projects.some((p) => p.master_status === "starting"),
    [generalMaster.status, projects],
  );
  useEffect(() => {
    if (!anyStarting) return;
    const timer = window.setInterval(() => {
      void refresh(true);
    }, 2500);
    return () => window.clearInterval(timer);
  }, [anyStarting, refresh]);

  const saveConfig = useCallback(
    async (next: SessionRoutingConfig, msg?: string) => {
      if (!canWrite) return;
      setSaving(true);
      setError(null);
      try {
        const saved = await api<RoutingPayload>(routingPath("/api/v1/assistant/routing", manager), {
          method: "PUT",
          body: JSON.stringify(next),
        });
        applyPayload(saved);
        if (msg) toast(msg);
        const sess = await api<RoutingSessionsPayload>(routingPath("/api/v1/assistant/routing/sessions", manager)).catch(() => null);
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

  // Materialize a derived legacy leader into config.projects before mutating it cleanly.
  const materializeProject = useCallback(
    (proj: RoutedProjectView): RoutingProject[] => {
      const existing = config.projects ?? [];
      if (!proj.derived && existing.some((p) => p.id === proj.id)) return existing;
      const clean: RoutingProject = {
        id: proj.id,
        name: proj.name,
        description: proj.description,
        machine_id: proj.machine_id || "*",
        folders: proj.folders ?? [],
        master_id: proj.master_id,
        default_pool_id: proj.default_pool_id,
        escalation_targets: proj.escalation_targets,
        report_to: proj.report_to,
        priority: proj.priority,
        enabled: proj.enabled,
      };
      return [...existing, clean];
    },
    [config.projects],
  );

  const updateProject = async (proj: RoutedProjectView, mutate: (p: RoutingProject) => RoutingProject) => {
    const base = materializeProject(proj);
    const nextProjects = base.map((p) => (p.id === proj.id ? mutate(p) : p));
    await saveConfig({ ...config, projects: nextProjects });
  };

  const deleteProject = async (proj: RoutedProjectView) => {
    if (!canWrite) return;
    const nextProjects = (config.projects ?? []).filter((p) => p.id !== proj.id);
    const nextRules = proj.derived && proj.master_id
      ? (config.rules ?? []).filter((r) => r.direction_id !== proj.master_id)
      : config.rules;
    await saveConfig({ ...config, projects: nextProjects, rules: nextRules }, t("settings-routing.toast_saved"));
  };

  const createProject = async () => {
    const name = newName.trim();
    if (!name || !canWrite || creating) return;
    setCreating(true);
    setError(null);
    try {
      const folders = parseFolderList(newFolders);
      const isExistingConv = newMasterMode !== "auto" && newMasterMode !== "none";
      const body: Record<string, unknown> = {
        name,
        description: newDesc.trim() || undefined,
        folders,
        machine_id: newMachine || "*",
        pool_id: newPool || undefined,
        escalation_targets: newEsc.length > 0 ? newEsc : undefined,
        report_to: newCC.length > 0 ? newCC : undefined,
        start_now: newMasterMode === "auto",
      };
      if (isExistingConv) {
        body.conversation_id = newMasterMode;
      }
      const res = await api<RoutingPayload>(routingPath("/api/v1/assistant/routing/masters", manager), {
        method: "POST",
        body: JSON.stringify(body),
      });
      applyPayload(res);
      setCreateOpen(false);
      setNewName("");
      setNewDesc("");
      setNewFolders("");
      setNewPool("");
      setNewMasterMode("auto");
      setNewEsc([]);
      setNewCC([]);
      toast(
        res.master_status === "starting"
          ? t("settings-routing.toast_project_created", { name })
          : t("settings-routing.toast_project_created_no_start", { name }),
      );
      const sess = await api<RoutingSessionsPayload>(routingPath("/api/v1/assistant/routing/sessions", manager)).catch(() => null);
      if (sess) setSessions(sess.sessions ?? []);
    } catch (e) {
      const text = errorText(e);
      setError(text);
      toast(text, "error");
    } finally {
      setCreating(false);
    }
  };

  const startOrBindProjectMaster = async (proj: RoutedProjectView, conversationId?: string) => {
    if (!canWrite) return;
    setSaving(true);
    setError(null);
    try {
      const res = await api<RoutingPayload>(routingPath("/api/v1/assistant/routing/masters", manager), {
        method: "POST",
        body: JSON.stringify({
          project_id: proj.derived ? undefined : proj.id,
          name: proj.name,
          description: proj.description,
          folders: proj.folders ?? [],
          pool_id: proj.default_pool_id || undefined,
          escalation_targets: proj.escalation_targets,
          report_to: proj.report_to,
          conversation_id: conversationId || undefined,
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

  const startOrBindGeneralMaster = async (conversationId?: string) => {
    if (!canWrite) return;
    setSaving(true);
    setError(null);
    try {
      const res = await api<RoutingPayload>(routingPath("/api/v1/assistant/routing/masters", manager), {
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

  const retireMaster = async (masterID: string) => {
    if (!canWrite || !masterID) return;
    setSaving(true);
    try {
      await api(routingPath(`/api/v1/assistant/leaders/${enc(masterID)}`, manager), { method: "DELETE" });
      await refresh();
      toast(t("settings-routing.toast_saved"));
    } catch (e) {
      toast(errorText(e), "error");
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
      const res = await api<TriageRunResult>(routingPath("/api/v1/assistant/routing/triage", manager), {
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
        const target = targetDirection === "__general__"
          ? "general"
          : projects.find((p) => p.master_id === targetDirection)?.id ?? targetDirection;
        await assignRoutine(row.session_id, target);
      } else {
        await api(
          routingPath(`/api/v1/assistant/sessions/${enc(row.machine_id)}/${enc(row.session_id)}/direction`, manager),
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

  const pinSessionFolder = async (row: RoutedSessionRow) => {
    if (!canWrite || !row.cwd) return;
    const matchedProj = row.project_id
      ? projects.find((p) => p.id === row.project_id)
      : row.direction_id
        ? projects.find((p) => p.master_id === row.direction_id)
        : undefined;
    if (matchedProj) {
      await updateProject(matchedProj, (p) => ({
        ...p,
        folders: (p.folders ?? []).includes(row.cwd!) ? p.folders : [...(p.folders ?? []), row.cwd!],
      }));
      toast(t("settings-routing.toast_saved"));
      return;
    }
    const nextRules: SessionRouteRule[] = [
      ...(config.rules ?? []),
      {
        machine_id: row.machine_id || "*",
        pattern: row.cwd,
        direction_id: row.direction_id || "",
        pool_id: row.default_pool || "",
        enabled: true,
        priority: 10,
      },
    ];
    await saveConfig({ ...config, rules: nextRules }, t("settings-routing.toast_saved"));
  };

  const addOverrideRule = async () => {
    const pattern = rulePattern.trim();
    if (!pattern || !canWrite) return;
    const priority = Number.parseInt(rulePriority, 10);
    const nextRules: SessionRouteRule[] = [
      ...(config.rules ?? []),
      {
        machine_id: ruleMachine || "*",
        pattern,
        direction_id: ruleTarget,
        pool_id: rulePool || "",
        enabled: true,
        priority: Number.isFinite(priority) ? priority : 0,
      },
    ];
    await saveConfig({ ...config, rules: nextRules }, t("settings-routing.toast_saved"));
    setRulePattern("");
  };

  // Live session counts per project / general master / assistant
  const sessionCounts = useMemo(() => {
    const byProject: Record<string, number> = {};
    const byDirection: Record<string, number> = {};
    const directMain = { count: 0 };
    const ccByAssistant: Record<string, number> = {};
    let generalCount = 0;
    for (const s of sessions) {
      if (s.project_id) byProject[s.project_id] = (byProject[s.project_id] ?? 0) + 1;
      if (s.direction_id) byDirection[s.direction_id] = (byDirection[s.direction_id] ?? 0) + 1;
      if (s.is_general_master) generalCount++;
      if (!s.direction_id) directMain.count++;
      for (const rt of s.report_to ?? []) {
        ccByAssistant[rt] = (ccByAssistant[rt] ?? 0) + 1;
      }
    }
    return { byProject, byDirection, directMain: directMain.count, ccByAssistant, generalCount };
  }, [sessions]);

  const assistantName = useCallback(
    (id: string) => assistants.find((a) => a.id === id)?.name ?? id.slice(0, 8),
    [assistants],
  );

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

  const readyMastersCount = projects.filter((p) => p.master_status === "ready").length + (generalMaster.status === "ready" ? 1 : 0);

  if (loading) {
    return (
      <div className="flex items-center justify-center py-16">
        <Spinner size={20} />
      </div>
    );
  }

  return (
    <div className="space-y-5" data-testid="session-routing-studio">
      {/* ── Top Studio Header ───────────────────────────────────────────── */}
      <section className="rounded-card bg-surface p-4 shadow-card sm:p-5">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="min-w-0 flex-1">
            <div className="flex flex-wrap items-center gap-2">
              <h1 className="text-[16px] font-semibold text-ink">{t("settings-routing.title")}</h1>
              <Pill tone={config.enabled ? "green" : undefined}>
                {config.enabled ? t("settings-routing.status_on") : t("settings-routing.status_off")}
              </Pill>
              {anyStarting && (
                <span className="inline-flex items-center gap-1.5 rounded-full bg-accent/10 px-2.5 py-0.5 text-[11px] font-medium text-accent">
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

        {/* Metrics & Sub-tab navigation */}
        <div className="mt-4 flex flex-wrap items-center justify-between gap-3 border-t border-line pt-3.5">
          <div className="flex flex-wrap items-center gap-1.5" role="tablist" aria-label={t("settings-routing.title")}>
            {(
              [
                { id: "topology", label: t("settings-routing.tab_topology"), count: projects.length },
                { id: "routines", label: t("settings-routing.tab_routines"), count: routines.length },
                { id: "rules", label: t("settings-routing.tab_rules"), count: (config.rules ?? []).length },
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
                    "inline-flex items-center gap-1.5 rounded-control px-3 py-1.5 text-[12.5px] font-medium transition-colors",
                    active ? "bg-accent text-white shadow-sm" : "bg-field text-ink-2 hover:bg-hover hover:text-ink",
                  )}
                >
                  <span>{item.label}</span>
                  <span
                    className={cx(
                      "rounded-full px-1.5 py-0.2 text-[10.5px] tabular-nums",
                      active ? "bg-white/20 text-white" : "bg-surface text-ink-3",
                    )}
                  >
                    {item.count}
                  </span>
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
          <div role="alert" className="mt-3 rounded-control bg-red/10 px-3 py-2 text-[12px] text-red">
            {error}
          </div>
        )}
      </section>

      {/* ── TAB 1: Projects & Topology ──────────────────────────────────── */}
      {tab === "topology" && (
        <div className="space-y-5">
          {/* Magpie-style 3-stage visual pipeline (horizontal on lg+, stacked vertically on narrow screens) */}
          <section className="rounded-card bg-surface p-4 shadow-card">
            <div className="mb-3 text-[12px] font-medium text-ink-3">{t("settings-routing.flow_title")}</div>
            <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
              <div className="rounded-control border border-line bg-field/60 p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[12.5px] font-semibold text-ink">{t("settings-routing.flow_stage_in")}</span>
                  <Pill tone="accent">{t("settings-routing.stat_sessions", { count: sessions.length })}</Pill>
                </div>
                <p className="mt-1 text-[11.5px] leading-relaxed text-ink-3">{t("settings-routing.flow_stage_in_desc")}</p>
                <div className="mt-2 flex flex-wrap gap-1.5 text-[11px] text-ink-2">
                  <span className="rounded bg-surface px-2 py-0.5">{t("settings-routing.stat_routines", { count: routines.length })}</span>
                  <span className="rounded bg-surface px-2 py-0.5">
                    {config.triage_pool_id ? `API: ${config.triage_pool_id}` : t("settings-routing.triage_pool_default")}
                  </span>
                </div>
              </div>

              <div className="rounded-control border border-accent/35 bg-accent/5 p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[12.5px] font-semibold text-ink">{t("settings-routing.flow_stage_mid")}</span>
                  <Pill tone={readyMastersCount > 0 ? "green" : undefined}>
                    {t("settings-routing.stat_projects", { count: projects.length })}
                  </Pill>
                </div>
                <p className="mt-1 text-[11.5px] leading-relaxed text-ink-3">{t("settings-routing.flow_stage_mid_desc")}</p>
                <div className="mt-2 flex flex-wrap gap-1.5 text-[11px] text-ink-2">
                  <span className="rounded bg-surface px-2 py-0.5">{t("settings-routing.stat_masters", { count: readyMastersCount })}</span>
                  <span className="rounded bg-surface px-2 py-0.5">
                    {generalMaster.status === "ready" ? t("settings-routing.stat_general_ready") : t("settings-routing.stat_general_unset")}
                  </span>
                </div>
              </div>

              <div className="rounded-control border border-line bg-field/60 p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[12.5px] font-semibold text-ink">{t("settings-routing.flow_stage_out")}</span>
                  <Pill>{t("settings-routing.stat_assistants", { count: assistants.length })}</Pill>
                </div>
                <p className="mt-1 text-[11.5px] leading-relaxed text-ink-3">{t("settings-routing.flow_stage_out_desc")}</p>
                <div className="mt-2 flex flex-wrap gap-1.5 text-[11px] text-ink-2">
                  {assistants.slice(0, 4).map((a) => (
                    <span key={a.id} className="max-w-[140px] truncate rounded bg-surface px-2 py-0.5">
                      {a.is_main ? `${a.name} (${t("settings-routing.main_badge")})` : a.name}
                    </span>
                  ))}
                </div>
              </div>
            </div>
          </section>

          {/* Projects Section */}
          <section className="space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-3 px-1">
              <div className="min-w-0">
                <h2 className="text-[14px] font-semibold text-ink">{t("settings-routing.projects_section_title")}</h2>
                <p className="mt-0.5 text-[12px] text-ink-3">{t("settings-routing.projects_section_hint")}</p>
              </div>
              {canWrite && (
                <Button size="sm" tone="accent" onClick={() => setCreateOpen((v) => !v)}>
                  {createOpen ? t("settings-routing.cancel") : `+ ${t("settings-routing.new_project")}`}
                </Button>
              )}
            </div>

            {/* Inline Create Project Card (instant save + async background master launch) */}
            {createOpen && canWrite && (
              <div className="rounded-card border border-accent/40 bg-surface p-4 shadow-card sm:p-5" data-testid="create-project-form">
                <div className="mb-3 text-[13.5px] font-semibold text-ink">{t("settings-routing.new_project_title")}</div>
                <div className="grid grid-cols-1 gap-3.5 md:grid-cols-2">
                  <div>
                    <label className="mb-1 block text-[11.5px] font-medium text-ink-2">{t("settings-routing.project_name")}</label>
                    <input
                      type="text"
                      value={newName}
                      onChange={(e) => setNewName(e.target.value)}
                      placeholder={t("settings-routing.project_name_placeholder")}
                      className={settingsInputClass}
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-[11.5px] font-medium text-ink-2">{t("settings-routing.project_pool")}</label>
                    <select
                      value={newPool}
                      onChange={(e) => setNewPool(e.target.value)}
                      className={settingsInputClass}
                    >
                      <option value="">{t("settings-routing.pool_inherit")}</option>
                      {nodePools.map((p) => (
                        <option key={p.id} value={p.id}>
                          {p.name} ({p.id})
                        </option>
                      ))}
                    </select>
                  </div>
                  <div className="md:col-span-2">
                    <label className="mb-1 block text-[11.5px] font-medium text-ink-2">{t("settings-routing.project_desc")}</label>
                    <input
                      type="text"
                      value={newDesc}
                      onChange={(e) => setNewDesc(e.target.value)}
                      placeholder={t("settings-routing.project_desc_placeholder")}
                      className={settingsInputClass}
                    />
                  </div>
                  <div>
                    <label className="mb-1 block text-[11.5px] font-medium text-ink-2">{t("settings-routing.project_folders")}</label>
                    <textarea
                      rows={3}
                      value={newFolders}
                      onChange={(e) => setNewFolders(e.target.value)}
                      placeholder={t("settings-routing.project_folders_placeholder")}
                      className="w-full rounded-control bg-field px-2.5 py-2 font-mono text-[12px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)]"
                    />
                  </div>
                  <div className="space-y-3">
                    <div>
                      <label className="mb-1 block text-[11.5px] font-medium text-ink-2">{t("settings-routing.project_machine")}</label>
                      <select
                        value={newMachine}
                        onChange={(e) => setNewMachine(e.target.value)}
                        className={settingsInputClass}
                      >
                        <option value="*">{t("settings-routing.all_machines")}</option>
                        {machines.map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.name || m.id}
                          </option>
                        ))}
                      </select>
                    </div>
                    <div>
                      <label className="mb-1 block text-[11.5px] font-medium text-ink-2">{t("settings-routing.project_bind_existing")}</label>
                      <select
                        value={newMasterMode}
                        onChange={(e) => setNewMasterMode(e.target.value)}
                        className={settingsInputClass}
                      >
                        <option value="auto">{t("settings-routing.project_master_auto")}</option>
                        <option value="none">{t("settings-routing.project_master_none")}</option>
                        {candidates.map((c) => (
                          <option key={c.id} value={c.id}>
                            {c.title}
                          </option>
                        ))}
                      </select>
                    </div>
                  </div>
                  {assistants.length > 0 && (
                    <div className="md:col-span-2 grid grid-cols-1 gap-3 md:grid-cols-2">
                      <div>
                        <div className="mb-1.5 text-[11.5px] font-medium text-ink-2">{t("settings-routing.project_escalations")}</div>
                        <div className="flex flex-wrap gap-1.5">
                          {assistants.map((a) => {
                            const on = newEsc.includes(a.id);
                            return (
                              <button
                                key={a.id}
                                type="button"
                                onClick={() => setNewEsc((prev) => toggleID(prev, a.id))}
                                className={cx(
                                  "rounded-full border px-2.5 py-1 text-[11.5px] transition-colors",
                                  on ? "border-accent bg-accent/15 text-accent font-medium" : "border-line bg-field text-ink-2 hover:bg-hover",
                                )}
                              >
                                {a.name}
                                {a.is_main ? ` · ${t("settings-routing.main_badge")}` : ""}
                              </button>
                            );
                          })}
                        </div>
                      </div>
                      <div>
                        <div className="mb-1.5 text-[11.5px] font-medium text-ink-2">{t("settings-routing.project_report_to")}</div>
                        <div className="flex flex-wrap gap-1.5">
                          {assistants.map((a) => {
                            const on = newCC.includes(a.id);
                            return (
                              <button
                                key={a.id}
                                type="button"
                                onClick={() => setNewCC((prev) => toggleID(prev, a.id))}
                                className={cx(
                                  "rounded-full border px-2.5 py-1 text-[11.5px] transition-colors",
                                  on ? "border-accent bg-accent/15 text-accent font-medium" : "border-line bg-field text-ink-2 hover:bg-hover",
                                )}
                              >
                                {a.name}
                              </button>
                            );
                          })}
                        </div>
                      </div>
                    </div>
                  )}
                </div>
                <div className="mt-4 flex flex-wrap items-center justify-end gap-2 border-t border-line pt-3">
                  <Button size="sm" tone="quiet" onClick={() => setCreateOpen(false)} disabled={creating}>
                    {t("settings-routing.cancel")}
                  </Button>
                  <Button size="sm" tone="accent" busy={creating} disabled={!newName.trim() || creating} onClick={() => void createProject()}>
                    {creating ? t("settings-routing.creating") : t("settings-routing.create_project_btn")}
                  </Button>
                </div>
              </div>
            )}

            {/* Project Cards Grid (spacious 1-col / 2-col responsive) */}
            {projects.length === 0 ? (
              <div className="rounded-card border border-dashed border-line bg-surface p-6 text-center text-[12.5px] text-ink-3 shadow-card">
                {t("settings-routing.projects_empty")}
              </div>
            ) : (
              <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
                {projects.map((proj) => {
                  const sCount = Math.max(
                    proj.session_count,
                    sessionCounts.byProject[proj.id] ?? 0,
                    proj.master_id ? (sessionCounts.byDirection[proj.master_id] ?? 0) : 0,
                  );
                  const folderDraft = folderDrafts[proj.id] ?? "";
                  return (
                    <article
                      key={proj.id}
                      data-testid={`project-card-${proj.id}`}
                      className="flex flex-col justify-between rounded-card border border-line bg-surface p-4 shadow-card"
                    >
                      <div className="space-y-3">
                        {/* Card header */}
                        <div className="flex items-start justify-between gap-2">
                          <div className="min-w-0 flex-1">
                            <div className="flex flex-wrap items-center gap-2">
                              <h3 className="truncate text-[14px] font-semibold text-ink">{proj.name}</h3>
                              <Pill
                                tone={
                                  proj.master_status === "ready"
                                    ? "green"
                                    : proj.master_status === "starting"
                                      ? "accent"
                                      : proj.master_status === "error"
                                        ? "red"
                                        : "orange"
                                }
                              >
                                {proj.master_status === "ready"
                                  ? t("settings-routing.master_ready")
                                  : proj.master_status === "starting"
                                    ? t("settings-routing.master_starting")
                                    : proj.master_status === "error"
                                      ? t("settings-routing.master_error")
                                      : t("settings-routing.master_unassigned")}
                              </Pill>
                            </div>
                            {proj.description && (
                              <p className="mt-1 line-clamp-2 text-[12px] leading-relaxed text-ink-3">{proj.description}</p>
                            )}
                          </div>
                          {canWrite && (
                            <div className="flex shrink-0 items-center gap-2">
                              <Switch
                                on={proj.enabled}
                                disabled={saving}
                                onChange={(v) => void updateProject(proj, (p) => ({ ...p, enabled: v }))}
                                label={proj.name}
                              />
                              <button
                                type="button"
                                title={t("settings-routing.delete_project")}
                                onClick={() => void deleteProject(proj)}
                                className="rounded-control p-1 text-ink-3 hover:bg-hover hover:text-red"
                              >
                                <Icon name="x" size={14} />
                              </button>
                            </div>
                          )}
                        </div>

                        {/* Master conversation status & actions */}
                        <div className="rounded-control bg-field/80 p-2.5">
                          {proj.master_status === "ready" && proj.master_id ? (
                            <div className="flex flex-wrap items-center justify-between gap-2">
                              <div className="min-w-0 flex-1">
                                <div className="truncate text-[12.5px] font-medium text-ink">
                                  {proj.master_name || proj.name}
                                </div>
                                <div className="truncate font-mono text-[11px] text-ink-3">{proj.master_id.slice(0, 14)}</div>
                              </div>
                              <div className="flex shrink-0 items-center gap-1.5">
                                <Button size="sm" tone="quiet" onClick={() => openChat(proj.master_id, proj.master_machine_id)}>
                                  {t("settings-routing.open_chat")}
                                </Button>
                                {canWrite && (
                                  <Button size="sm" tone="quiet" disabled={saving} onClick={() => void retireMaster(proj.master_id!)}>
                                    {t("settings-routing.retire_master")}
                                  </Button>
                                )}
                              </div>
                            </div>
                          ) : proj.master_status === "starting" ? (
                            <div className="flex items-start gap-2 text-[12px] text-accent">
                              <span className="mt-0.5 shrink-0"><Spinner size={14} /></span>
                              <div>
                                <div className="font-medium">{t("settings-routing.master_starting")}</div>
                                <div className="mt-0.5 text-[11.5px] text-ink-3">{t("settings-routing.master_starting_hint")}</div>
                              </div>
                            </div>
                          ) : (
                            <div className="space-y-2">
                              {proj.master_status === "error" && proj.master_error && (
                                <div className="text-[11.5px] text-red">{proj.master_error}</div>
                              )}
                              {canWrite && (
                                <div className="flex flex-wrap items-center gap-2">
                                  <Button size="sm" tone="accent" disabled={saving} onClick={() => void startOrBindProjectMaster(proj)}>
                                    {proj.master_status === "error"
                                      ? t("settings-routing.retry_start")
                                      : t("settings-routing.start_master_now")}
                                  </Button>
                                  {candidates.length > 0 && (
                                    <select
                                      value=""
                                      disabled={saving}
                                      onChange={(e) => {
                                        if (e.target.value) void startOrBindProjectMaster(proj, e.target.value);
                                      }}
                                      className={cx(settingsInputClass, "w-auto max-w-[220px] flex-1")}
                                    >
                                      <option value="">{t("settings-routing.bind_candidate")}</option>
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

                        {/* Folders list + inline add */}
                        <div>
                          <div className="mb-1.5 text-[11.5px] font-medium text-ink-2">{t("settings-routing.folders_label")}</div>
                          <div className="flex flex-wrap gap-1.5">
                            {(proj.folders ?? []).length === 0 ? (
                              <span className="text-[11.5px] text-ink-3">{t("settings-routing.folders_empty")}</span>
                            ) : (
                              (proj.folders ?? []).map((folder) => (
                                <span
                                  key={folder}
                                  className="inline-flex max-w-full items-center gap-1 rounded-control bg-field px-2 py-0.5 font-mono text-[11.5px] text-ink"
                                >
                                  <span className="truncate">{folder}</span>
                                  {canWrite && (
                                    <button
                                      type="button"
                                      onClick={() =>
                                        void updateProject(proj, (p) => ({
                                          ...p,
                                          folders: (p.folders ?? []).filter((f) => f !== folder),
                                        }))
                                      }
                                      className="text-ink-3 hover:text-red"
                                      aria-label={`remove ${folder}`}
                                    >
                                      ×
                                    </button>
                                  )}
                                </span>
                              ))
                            )}
                          </div>
                          {canWrite && (
                            <div className="mt-2 flex gap-1.5">
                              <input
                                type="text"
                                value={folderDraft}
                                onChange={(e) => setFolderDrafts((prev) => ({ ...prev, [proj.id]: e.target.value }))}
                                onKeyDown={(e) => {
                                  if (e.key === "Enter" && folderDraft.trim()) {
                                    e.preventDefault();
                                    const nextF = folderDraft.trim();
                                    setFolderDrafts((prev) => ({ ...prev, [proj.id]: "" }));
                                    void updateProject(proj, (p) => ({
                                      ...p,
                                      folders: (p.folders ?? []).includes(nextF) ? p.folders : [...(p.folders ?? []), nextF],
                                    }));
                                  }
                                }}
                                placeholder={t("settings-routing.add_folder_placeholder")}
                                className={cx(settingsInputClass, "h-7 flex-1 font-mono text-[11.5px]")}
                              />
                              <Button
                                size="sm"
                                tone="quiet"
                                disabled={!folderDraft.trim() || saving}
                                onClick={() => {
                                  const nextF = folderDraft.trim();
                                  if (!nextF) return;
                                  setFolderDrafts((prev) => ({ ...prev, [proj.id]: "" }));
                                  void updateProject(proj, (p) => ({
                                    ...p,
                                    folders: (p.folders ?? []).includes(nextF) ? p.folders : [...(p.folders ?? []), nextF],
                                  }));
                                }}
                              >
                                {t("settings-routing.add_folder_btn")}
                              </Button>
                            </div>
                          )}
                        </div>

                        {/* Node Pool & Escalation Assistants */}
                        <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                          <div>
                            <div className="mb-1 text-[11px] font-medium text-ink-3">{t("settings-routing.project_pool")}</div>
                            <select
                              value={proj.default_pool_id ?? ""}
                              disabled={!canWrite || saving}
                              onChange={(e) => void updateProject(proj, (p) => ({ ...p, default_pool_id: e.target.value }))}
                              className={cx(settingsInputClass, "h-7 text-[12px]")}
                            >
                              <option value="">{t("settings-routing.pool_inherit")}</option>
                              {nodePools.map((p) => (
                                <option key={p.id} value={p.id}>
                                  {p.name}
                                </option>
                              ))}
                            </select>
                          </div>
                          <div>
                            <div className="mb-1 text-[11px] font-medium text-ink-3">{t("settings-routing.escalates_to")}</div>
                            <div className="flex flex-wrap gap-1">
                              {assistants.map((a) => {
                                const activeList = proj.effective_escalations ?? proj.escalation_targets ?? [];
                                const on = activeList.includes(a.id);
                                return (
                                  <button
                                    key={a.id}
                                    type="button"
                                    disabled={!canWrite || saving}
                                    onClick={() =>
                                      void updateProject(proj, (p) => ({
                                        ...p,
                                        escalation_targets: toggleID(p.escalation_targets?.length ? p.escalation_targets : activeList, a.id),
                                      }))
                                    }
                                    className={cx(
                                      "max-w-[140px] truncate rounded-full border px-2 py-0.5 text-[11px] transition-colors",
                                      on ? "border-accent bg-accent/15 text-accent font-medium" : "border-line bg-field text-ink-3 hover:bg-hover",
                                    )}
                                  >
                                    {a.name}
                                  </button>
                                );
                              })}
                            </div>
                          </div>
                        </div>
                      </div>

                      {/* Card footer stats */}
                      <div className="mt-3 flex flex-wrap items-center justify-between gap-2 border-t border-line pt-2.5 text-[11.5px] text-ink-3">
                        <span>{t("settings-routing.project_counts", { sessions: sCount, routines: proj.routine_count })}</span>
                        {(proj.report_to ?? []).length > 0 && (
                          <span className="truncate">
                            {t("settings-routing.cc_to")}: {(proj.report_to ?? []).map(assistantName).join(", ")}
                          </span>
                        )}
                      </div>
                    </article>
                  );
                })}
              </div>
            )}
          </section>

          {/* Dedicated General / Unassigned Master Card */}
          <section className="rounded-card border border-dashed border-accent/45 bg-surface p-4 shadow-card sm:p-5" data-testid="general-master-card">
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
              <div className="text-[12px] text-ink-3">
                {t("settings-routing.project_counts", {
                  sessions: sessionCounts.generalCount,
                  routines: generalMaster.routine_count,
                })}
              </div>
            </div>

            <div className="mt-3.5 grid grid-cols-1 gap-3 lg:grid-cols-2">
              <div className="rounded-control bg-field/70 p-3">
                {generalMaster.status === "ready" && generalMaster.id ? (
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="min-w-0">
                      <div className="truncate text-[13px] font-medium text-ink">{generalMaster.name || generalMaster.id}</div>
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
                          onClick={() => void saveConfig({ ...config, general_master_id: "" }, t("settings-routing.toast_saved"))}
                        >
                          {t("settings-routing.general_clear")}
                        </Button>
                      )}
                    </div>
                  </div>
                ) : generalMaster.status === "starting" ? (
                  <div className="flex items-center gap-2 text-[12px] text-accent">
                    <Spinner size={14} />
                    <span>{t("settings-routing.master_starting_hint")}</span>
                  </div>
                ) : (
                  <div className="space-y-2">
                    <p className="text-[12px] text-ink-3">{t("settings-routing.general_fallback_note")}</p>
                    {generalMaster.error && <div className="text-[11.5px] text-red">{generalMaster.error}</div>}
                    {canWrite && (
                      <div className="flex flex-wrap items-center gap-2">
                        <Button size="sm" tone="accent" disabled={saving} onClick={() => void startOrBindGeneralMaster()}>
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

              <div className="rounded-control bg-field/70 p-3">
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
                          "rounded-full border px-2.5 py-1 text-[11.5px] transition-colors",
                          on ? "border-accent bg-accent/15 text-accent font-medium" : "border-line bg-surface text-ink-2 hover:bg-hover",
                        )}
                      >
                        {a.name}
                        {a.is_main ? ` · ${t("settings-routing.main_badge")}` : ""}
                      </button>
                    );
                  })}
                </div>
              </div>
            </div>
          </section>

          {/* Assistants & Escalation Layer (Strictly human Assistants only, ZERO routines!) */}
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
                  <div key={a.id} className="rounded-control border border-line bg-field/60 p-3">
                    <div className="flex items-center justify-between gap-2">
                      <div className="min-w-0 flex-1 truncate text-[13px] font-medium text-ink">{a.name}</div>
                      {a.is_main && <Pill tone="accent">{t("settings-routing.main_badge")}</Pill>}
                    </div>
                    <div className="mt-2 flex flex-wrap items-center gap-1.5 text-[11px] text-ink-3">
                      {a.is_main && <span>{t("settings-routing.assistant_direct", { count: sessionCounts.directMain })}</span>}
                      <span>·</span>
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
        <section className="rounded-card bg-surface shadow-card" data-testid="routines-ownership-panel">
          <div className="border-b border-line px-4 py-3.5 sm:px-5">
            <h2 className="text-[14px] font-semibold text-ink">{t("settings-routing.routines_title")}</h2>
            <p className="mt-0.5 text-[12px] text-ink-3">{t("settings-routing.routines_hint")}</p>
          </div>
          {routines.length === 0 ? (
            <SettingsHint>{t("settings-routing.routines_empty")}</SettingsHint>
          ) : (
            <div className="divide-y divide-line">
              {routines.map((rt) => (
                <div key={`${rt.kind}:${rt.id}`} className="flex flex-wrap items-center justify-between gap-3 px-4 py-3 sm:px-5">
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <Pill tone={rt.kind === "task" ? "accent" : undefined}>
                        {rt.kind === "task" ? t("settings-routing.routine_kind_task") : t("settings-routing.routine_kind_run")}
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
                      {projects.map((p) => (
                        <option key={p.id} value={p.id}>
                          {t("settings-routing.routine_assign_project", { name: p.name })}
                        </option>
                      ))}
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

      {/* ── TAB 3: Rules & Model Triage ─────────────────────────────────── */}
      {tab === "rules" && (
        <div className="space-y-5">
          <Group title={t("settings-routing.triage_title")} footer={t("settings-routing.triage_hint")} anchor="routing-triage">
            <Row label={t("settings-routing.hide_from_main")} hint={t("settings-routing.hide_from_main_hint")} wrapHint>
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
                onChange={(e) => void saveConfig({ ...config, triage_pool_id: e.target.value }, t("settings-routing.toast_saved"))}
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
                  <Button size="sm" tone="quiet" busy={triageBusy} disabled={!canWrite || triageBusy} onClick={() => void runTriage(true)}>
                    {t("settings-routing.run_dry")}
                  </Button>
                  <Button size="sm" tone="accent" busy={triageBusy} disabled={!canWrite || triageBusy} onClick={() => void runTriage(false)}>
                    {t("settings-routing.run_live")}
                  </Button>
                </div>
                <Button
                  size="sm"
                  tone="quiet"
                  disabled={!canWrite || saving || triagePromptDraft === (config.triage_prompt ?? "")}
                  onClick={() => void saveConfig({ ...config, triage_prompt: triagePromptDraft }, t("settings-routing.toast_saved"))}
                >
                  {t("settings-routing.save_triage_prompt")}
                </Button>
              </div>
              {triageSummary && <div className="text-[12px] text-ink-2">{triageSummary}</div>}
            </div>
          </Group>

          <Group title={t("settings-routing.rules_title")} footer={t("settings-routing.rules_hint")} anchor="routing-rules">
            {canWrite && (
              <div className="grid grid-cols-1 gap-2 px-4 py-3 sm:grid-cols-2 lg:grid-cols-6">
                <select value={ruleMachine} onChange={(e) => setRuleMachine(e.target.value)} className={settingsInputClass}>
                  <option value="*">{t("settings-routing.all_machines")}</option>
                  {machines.map((m) => (
                    <option key={m.id} value={m.id}>
                      {m.name || m.id}
                    </option>
                  ))}
                </select>
                <input
                  type="text"
                  value={rulePattern}
                  onChange={(e) => setRulePattern(e.target.value)}
                  placeholder={t("settings-routing.rule_pattern_placeholder")}
                  className={cx(settingsInputClass, "font-mono lg:col-span-2")}
                />
                <select value={ruleTarget} onChange={(e) => setRuleTarget(e.target.value)} className={settingsInputClass}>
                  <option value="">{t("settings-routing.rule_target_main")}</option>
                  {leaders.map((l) => (
                    <option key={l.id} value={l.id}>
                      {l.name}
                    </option>
                  ))}
                </select>
                <select value={rulePool} onChange={(e) => setRulePool(e.target.value)} className={settingsInputClass}>
                  <option value="">{t("settings-routing.pool_inherit")}</option>
                  {nodePools.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name}
                    </option>
                  ))}
                </select>
                <div className="flex gap-1.5">
                  <input
                    type="number"
                    value={rulePriority}
                    onChange={(e) => setRulePriority(e.target.value)}
                    aria-label={t("settings-routing.rule_priority")}
                    className={cx(settingsInputClass, "w-16 text-right tabular-nums")}
                  />
                  <Button size="sm" tone="accent" disabled={!rulePattern.trim() || saving} onClick={() => void addOverrideRule()}>
                    {t("settings-routing.rule_add")}
                  </Button>
                </div>
              </div>
            )}
            {(config.rules ?? []).length === 0 ? (
              <SettingsHint>{t("settings-routing.rules_empty")}</SettingsHint>
            ) : (
              (config.rules ?? []).map((rule, idx) => (
                <div key={rule.id ?? `${rule.machine_id}:${rule.pattern}:${idx}`} className="flex flex-wrap items-center justify-between gap-3 px-4 py-2.5">
                  <div className="min-w-0 flex-1 space-y-0.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <code className="rounded bg-field px-1.5 py-0.5 font-mono text-[12px] text-ink">{rule.pattern}</code>
                      <Pill>{rule.machine_id}</Pill>
                      <Pill tone={rule.direction_id ? "accent" : undefined}>
                        {rule.direction_id
                          ? leaders.find((l) => l.id === rule.direction_id)?.name ?? rule.direction_id.slice(0, 8)
                          : t("settings-routing.rule_target_main")}
                      </Pill>
                      {rule.pool_id && <Pill tone="green">{rule.pool_id}</Pill>}
                      <span className="text-[11px] text-ink-3">P{rule.priority ?? 0}</span>
                    </div>
                  </div>
                  {canWrite && (
                    <div className="flex shrink-0 items-center gap-2">
                      <Switch
                        on={rule.enabled}
                        disabled={saving}
                        onChange={(v) => {
                          const next = (config.rules ?? []).map((r, i) => (i === idx ? { ...r, enabled: v } : r));
                          void saveConfig({ ...config, rules: next });
                        }}
                        label={rule.pattern}
                      />
                      <Button
                        size="sm"
                        tone="quiet"
                        disabled={saving}
                        onClick={() => {
                          const next = (config.rules ?? []).filter((_, i) => i !== idx);
                          void saveConfig({ ...config, rules: next });
                        }}
                      >
                        {t("settings-routing.rule_remove")}
                      </Button>
                    </div>
                  )}
                </div>
              ))
            )}
          </Group>
        </div>
      )}

      {/* ── TAB 4: Live Session Trace ───────────────────────────────────── */}
      {tab === "sessions" && (
        <section className="rounded-card bg-surface shadow-card" data-testid="live-session-trace">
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
                    "rounded-full border px-2.5 py-0.5 text-[11.5px] transition-colors",
                    sessionFilter === id ? "border-accent bg-accent/15 text-accent font-medium" : "border-line bg-field text-ink-2 hover:bg-hover",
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
                  <div key={rowKey} className="flex flex-col gap-2.5 px-4 py-3 sm:px-5 lg:flex-row lg:items-center lg:justify-between">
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
                                [{[row.classification.pool_used, row.classification.model_used].filter(Boolean).join(" / ")}]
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
                        {row.cwd && !row.is_routine && (
                          <Button size="sm" tone="quiet" disabled={saving} onClick={() => void pinSessionFolder(row)}>
                            {t("settings-routing.pin_to_project")}
                          </Button>
                        )}
                        {!row.is_routine && (
                          <Button
                            size="sm"
                            tone="quiet"
                            disabled={triageBusy}
                            onClick={() => void runTriage(false, row.machine_id, row.session_id)}
                          >
                            {t("settings-routing.retriage_one")}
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
