import { Suspense, useEffect, useId, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { lazyPage } from "../../../lib/lazy-page";
import { mainRuntimeDetails, type MainExecution } from "../../../lib/main-runtime";
import { navigate } from "../../../lib/router";
import { useStore } from "../../../lib/store";
import { Button, Loading, toast } from "../../../ui/atoms";
import { PageBoundary } from "../../PageBoundary";
import { AgentAutoNaming, supportsAgentAutoNaming } from "../AgentAutoNaming";
import { CacheKeepaliveSettings, type CacheKeepaliveState } from "../CacheKeepaliveSettings";
import { Group, Row, settingsInputClass, Switch } from "../SettingsParts";
import { TaskTrust } from "../TaskTrust";
import { resolveWorkspaceCleanupRetention, WorkspaceCleanupRetentionRow } from "../WorkspaceCleanupRetention";
import { TeamModeGroup } from "./TeamModeGroup";
import { MAX_ARCHIVE_DAYS, MAX_IDLE_HOURS, supervisionModeOf, type AgentsPatch, type AssistantState, type ScopedApi } from "./types";

const WorkspaceNaming = lazyPage(() => import("../../../ui/WorkspaceNaming").then((m) => m.WorkspaceNamingSettingsGroup));
const Repositories = lazyPage(() => import("../Repositories").then((module) => module.Repositories));

export interface RuntimePageProps {
  revealRepositories?: boolean;
  manager: string;
  owner: string;
  info: AssistantState | null;
  scopedApi: ScopedApi;
  setInfo: React.Dispatch<React.SetStateAction<AssistantState | null>>;
  agentsBusy: boolean;
  setAgents: (patch: AgentsPatch) => Promise<void>;
}

export function RuntimePage({ manager, owner, info, scopedApi, setInfo, agentsBusy, setAgents, revealRepositories }: RuntimePageProps) {
  const machines = useStore((s) => s.machines);
  const [execution, setExecution] = useState<MainExecution | null>(null);
  const [workspaceBusy, setWorkspaceBusy] = useState(false);
  const [retentionBusy, setRetentionBusy] = useState(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  const [supervisionTriageBusy, setSupervisionTriageBusy] = useState(false);
  const triageHint = useId();
  const mode = supervisionModeOf(info);
  const routineMessagesOff = mode !== undefined && mode !== "all";
  const [interactiveBusy, setInteractiveBusy] = useState(false);

  useEffect(() => {
    let dead = false;
    scopedApi<MainExecution>("/assistant?view=main-runtime").then(
      (r) => { if (!dead) setExecution(r); },
      () => { if (!dead) setExecution(null); },
    );
    return () => { dead = true; };
  }, [scopedApi]);

  const setWorkspacePreference = async (value: "prefer-existing" | "prefer-new") => {
    setWorkspaceBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { task_workspace_preference: value } });
      if (r.manager !== manager || r.task_workspace_preference !== value) throw new Error(t("settings-assistantsettings.workspace_unconfirmed"));
      setInfo((i) => (i ? { ...i, task_workspace_preference: r.task_workspace_preference } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setWorkspaceBusy(false);
    }
  };

  const setWorkspaceCleanupRetention = async (value: string) => {
    if (!info || info.manager !== manager || retentionBusy) return;
    const previous = info.workspace_cleanup_retention;
    if (value === resolveWorkspaceCleanupRetention(previous)) return;
    setRetentionBusy(true);
    setInfo((current) => current?.manager === manager ? { ...current, workspace_cleanup_retention: value } : current);
    try {
      const saved = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { workspace_cleanup_retention: value } });
      if (saved.manager !== manager || saved.workspace_cleanup_retention !== value) {
        throw new Error(t("settings-assistantsettings.workspace_cleanup_retention_unconfirmed"));
      }
    } catch (error) {
      setInfo((current) => current?.manager === manager && current.workspace_cleanup_retention === value
        ? { ...current, workspace_cleanup_retention: previous } : current);
      if (mounted.current) toast(t("settings-assistantsettings.save_failed", { error: errorText(error) }), "error");
    } finally {
      if (mounted.current) setRetentionBusy(false);
    }
  };

  const setSupervisionTriage = async (on: boolean) => {
    setSupervisionTriageBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { supervision_triage: on } });
      if (r.manager !== manager || r.supervision_triage !== on) throw new Error(t("settings-assistantsettings.supervision_triage_unconfirmed"));
      setInfo((i) => (i ? { ...i, supervision_triage: r.supervision_triage } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setSupervisionTriageBusy(false);
    }
  };

  const setInteractive = async (on: boolean) => {
    setInteractiveBusy(true);
    setInfo((i) => (i ? { ...i, claude_interactive: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { claude_interactive: on } });
      setInfo((i) => (i ? { ...i, claude_interactive: r.claude_interactive ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, claude_interactive: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setInteractiveBusy(false);
    }
  };

  const machine = machines.find((m) => m.id === info?.machine_id);
  const machineName = machine?.name || info?.machine_id || "";
  const routed = info?.main_machine_id && execution?.machine_id && execution.machine_id !== info.main_machine_id;
  const runtime = routed ? {} : mainRuntimeDetails(info?.main, execution ?? undefined);

  return (
    <>
      <TeamModeGroup manager={manager} info={info} scopedApi={scopedApi} setInfo={setInfo} />
      <Group title={t("settings-assistantsettings.trust_title")}>
        <Row label={t("settings-assistantsettings.workspace_preference")} hint={t("settings-assistantsettings.workspace_hint")} wrapHint stackOnNarrow anchor="workspace-preference">
          <select
            aria-label={t("settings-assistantsettings.workspace_preference")}
            value={info?.task_workspace_preference ?? "prefer-existing"}
            disabled={!info || info.manager !== manager || workspaceBusy}
            className="w-full min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-[13px] text-ink shadow-inset-field sm:w-auto [@media(pointer:coarse)]:min-h-11"
            onChange={(e) => void setWorkspacePreference(e.target.value as "prefer-existing" | "prefer-new")}
          >
            <option value="prefer-existing">{t("settings-assistantsettings.workspace_prefer_existing")}</option>
            <option value="prefer-new">{t("settings-assistantsettings.workspace_prefer_new")}</option>
          </select>
        </Row>
        <WorkspaceCleanupRetentionRow
          value={info?.workspace_cleanup_retention}
          disabled={!info || info.manager !== manager || retentionBusy}
          onChange={(value) => void setWorkspaceCleanupRetention(value)}
        />
        <TaskTrust manager={manager} machineName={(id) => machines.find((m) => m.id === id)?.name || id} />
      </Group>

      <PageBoundary page="repositories">
        <Suspense fallback={<Loading />}>
          <Repositories manager={manager} owner={owner} defaultExpanded={revealRepositories} />
        </Suspense>
      </PageBoundary>

      {info?.manager === manager && info.workspace_naming_version && (
        <div data-settings-group="workspace-naming">
          <PageBoundary page="workspace-naming">
            <Suspense fallback={<Loading />}>
              <WorkspaceNaming manager={manager} owner={owner} version={info.workspace_naming_version} />
            </Suspense>
          </PageBoundary>
        </div>
      )}

      {info && (
        <Group anchor="agents" title={t("settings-assistantsettings.agents_title")}>
          {supportsAgentAutoNaming(info) && (
            <AgentAutoNaming
              info={info}
              manager={manager}
              owner={owner}
              onSaved={(patch) => setInfo((current) => (current ? { ...current, ...patch } : current))}
            />
          )}
          {typeof info.supervision_triage === "boolean" && (
            <Row label={t("settings-assistantsettings.supervision_triage")} wrapHint anchor="supervision-triage"
              hint={t(routineMessagesOff ? "settings-assistantsettings.supervision_routine_inactive_hint" : "settings-assistantsettings.supervision_triage_hint")}
              hintId={triageHint} muted={routineMessagesOff}>
              <Switch on={info.supervision_triage} onChange={(v) => void setSupervisionTriage(v)} disabled={info.manager !== manager || supervisionTriageBusy}
                describedBy={triageHint} label={t("settings-assistantsettings.supervision_triage")} />
            </Row>
          )}
          {typeof info.agent_tasks === "boolean" && (
            <Row label={t("settings-assistantsettings.agent_tasks")} hint={t("settings-assistantsettings.agent_tasks_hint")} wrapHint>
              <Switch on={info.agent_tasks} onChange={(v) => void setAgents({ agent_tasks: v })} disabled={agentsBusy} label={t("settings-assistantsettings.agent_tasks")} />
            </Row>
          )}
          {typeof info.close_ended_terminals === "boolean" && (
            <Row label={t("settings-assistantsettings.close_ended_terminals")} hint={t("settings-assistantsettings.close_ended_terminals_hint")} wrapHint>
              <Switch on={info.close_ended_terminals} onChange={(v) => void setAgents({ close_ended_terminals: v })} disabled={agentsBusy} label={t("settings-assistantsettings.close_ended_terminals")} />
            </Row>
          )}
          {typeof info.inbox_signals === "boolean" && (
            <Row label={t("settings-assistantsettings.inbox_signals")} hint={t("settings-assistantsettings.inbox_signals_hint")} wrapHint>
              <Switch on={info.inbox_signals} onChange={(v) => void setAgents({ inbox_signals: v })} disabled={agentsBusy} label={t("settings-assistantsettings.inbox_signals")} />
            </Row>
          )}
          {typeof info.idle_close_hours === "number" && (
            <Row label={t("settings-assistantsettings.idle_close")} hint={t("settings-assistantsettings.idle_close_hint")} wrapHint>
              <DaysField value={info.idle_close_hours} max={MAX_IDLE_HOURS} disabled={agentsBusy} label={t("settings-assistantsettings.idle_close")} onCommit={(hours) => void setAgents({ idle_close_hours: hours })} />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.idle_close_unit")}</span>
            </Row>
          )}
          {typeof info.archive_closed_days === "number" && (
            <Row label={t("settings-assistantsettings.archive_closed")} hint={t("settings-assistantsettings.archive_closed_hint")} wrapHint>
              <DaysField value={info.archive_closed_days} disabled={agentsBusy} label={t("settings-assistantsettings.archive_closed")} onCommit={(days) => void setAgents({ archive_closed_days: days })} />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.archive_closed_unit")}</span>
            </Row>
          )}
        </Group>
      )}

      <Group
        anchor="runs-on"
        title={t("settings-assistantsettings.runs_on_title")}
        footer={machineName ? t("settings-assistantsettings.runs_on_footer", { machine: machineName }) : t("settings-assistantsettings.runs_on_none")}
        right={<Button tone="quiet" size="sm" onClick={() => navigate("/topology")}>{t("settings-nav.adv_topology")}</Button>}
      >
        <Row label={t("settings-assistantsettings.machine")} anchor="runs-on-machine">
          <span className="max-w-[220px] truncate">{machineName || t("settings-assistantsettings.machine_none")}</span>
        </Row>
        {runtime.place && (
          <Row label={t("settings-assistantsettings.main_place")}>
            <span data-main-runtime-place className="max-w-[220px] truncate" title={runtime.place}>{runtime.place}</span>
          </Row>
        )}
        {runtime.runtime && (
          <Row label={t("settings-assistantsettings.main_runtime")} hint={runtime.note} wrapHint>
            <span data-main-runtime-tool className="max-w-[220px] truncate" title={runtime.runtime}>{runtime.runtime}</span>
          </Row>
        )}
        <Row label={t("settings-assistantsettings.cwd")} mono anchor="runs-on-cwd">
          <span className="max-w-[300px] truncate" title={info?.cwd}>{info?.cwd || "~/.persona/assistant"}</span>
        </Row>
        {info?.timezone && <Row label={t("settings-assistantsettings.timezone")}>{info.timezone}</Row>}
      </Group>

      {info && (
        <CacheKeepaliveSettings
          value={info}
          save={async (patch) => {
            const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
            if (r.manager !== manager || Object.entries(patch).some(([key, v]) => r[key as keyof CacheKeepaliveState] !== v)) {
              throw new Error(t("settings-cachekeepalive.unconfirmed"));
            }
            setInfo((current) => (current ? {
              ...current,
              cache_keepalive: r.cache_keepalive,
              cache_keepalive_minutes: r.cache_keepalive_minutes,
              cache_keepalive_max: r.cache_keepalive_max,
            } : current));
          }}
        />
      )}

      {typeof info?.claude_interactive === "boolean" && (
        <Group anchor="claude-interactive" footer={t("settings-assistantsettings.claude_interactive_footer")}>
          <Row label={t("settings-assistantsettings.claude_interactive")}>
            <Switch on={info.claude_interactive} onChange={(v) => void setInteractive(v)} disabled={interactiveBusy} label={t("settings-assistantsettings.claude_interactive")} />
          </Row>
        </Group>
      )}
    </>
  );
}

function DaysField({ value, max = MAX_ARCHIVE_DAYS, disabled, label, onCommit }: { value: number; max?: number; disabled?: boolean; label: string; onCommit: (days: number) => void }) {
  const [draft, setDraft] = useState(String(value));
  const [was, setWas] = useState(value);
  if (was !== value) {
    setWas(value);
    setDraft(String(value));
  }
  const commit = () => {
    const days = Number(draft);
    if (draft.trim() === "" || !Number.isInteger(days) || days < 0 || days > max) return setDraft(String(value));
    if (days !== value) onCommit(days);
  };
  return (
    <input
      type="number"
      inputMode="numeric"
      min={0}
      max={max}
      step={1}
      aria-label={label}
      value={draft}
      disabled={disabled}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={commit}
      onKeyDown={(e) => {
        if (e.key === "Enter") e.currentTarget.blur();
      }}
      className={`${settingsInputClass} max-w-20 shrink-0 text-right tabular-nums`}
    />
  );
}
