// Settings › Assistant Profile: one page per domain instead of one long scroll (persona-pages.ts names them).
// Each page owns its domain's sole source of truth without duplicating Pool Slots (/pools), Session Tree (/session-tree),
// Routines (/routines), or Session Routing (?tab=routing). A page is mounted when first opened and kept hidden while the
// tab stays open so unsaved drafts survive switching pages.
import { useCallback, useEffect, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import { Button, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Segmented } from "../assistant/parts";
import { PersonaAvatar, usePersona } from "../assistant/Persona";
import { ConfigurationManager } from "./ConfigurationManager";
import { PERSONA_PAGES, shownPersonaPage, type PersonaPage } from "./persona-pages";
import { MemoryPage } from "./persona/MemoryPage";
import { RuntimePage } from "./persona/RuntimePage";
import { SecurityPage } from "./persona/SecurityPage";
import { SupervisionPage } from "./persona/SupervisionPage";
import type { AgentsPatch, AssistantState, ScopedApi } from "./persona/types";
import { Pill } from "./SettingsParts";

const pageLabel = (p: PersonaPage): string => t(`settings-assistantsettings.page_${p}`);
const pageHint = (p: PersonaPage): string => t(`settings-assistantsettings.page_${p}_hint`);

export interface AssistantSettingsProps {
  /** Without its header (the profile page and Settings shell have their own). */
  bare?: boolean;
  manager?: string;
  revealAnchor?: string;
  /** The domain page the URL asks for (persona-pages.ts requestedPersonaPage); null: the first page (`memory`). */
  requested?: PersonaPage | null;
  /** Called when the user switches pages; when omitted, the component manages its own page state locally. */
  onPage?: (page: PersonaPage) => void;
}

export function AssistantSettings({ bare, manager, requested, revealAnchor, onPage }: AssistantSettingsProps = {}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <AssistantSettingsForManager
          key={JSON.stringify([target, owner])}
          manager={target}
          owner={owner}
          bare={bare}
          requested={requested}
          revealAnchor={revealAnchor}
          onPage={onPage}
        />
      )}
    </ConfigurationManager>
  );
}

function AssistantSettingsForManager({
  manager,
  owner,
  bare,
  requested,
  revealAnchor,
  onPage,
}: {
  manager: string;
  owner: string;
  bare?: boolean;
  requested?: PersonaPage | null;
  revealAnchor?: string;
  onPage?: (page: PersonaPage) => void;
}) {
  const scopedApi = useCallback<ScopedApi>(
    (path, init) => api(path, { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager } }),
    [manager],
  );
  const persona = usePersona();
  const machines = useStore((s) => s.machines);
  const [info, setInfo] = useState<AssistantState | null>(null);
  const [error, setError] = useState("");
  const [agentsBusy, setAgentsBusy] = useState(false);

  const [localPage, setLocalPage] = useState<PersonaPage>(() => shownPersonaPage(requested));
  const page = onPage ? shownPersonaPage(requested) : (requested ? shownPersonaPage(requested) : localPage);
  const selectPage = (next: PersonaPage) => {
    if (onPage) onPage(next);
    else setLocalPage(next);
  };

  const [opened, setOpened] = useState<readonly PersonaPage[]>(() => [page]);
  const drawn = opened.includes(page) ? opened : [...opened, page];
  if (drawn !== opened) setOpened(drawn);

  const load = useCallback(() => {
    setError("");
    scopedApi<AssistantState>("/assistant").then((r) => setInfo(r), (e) => setError(errorText(e)));
  }, [scopedApi]);

  useEffect(() => {
    load();
  }, [load]);

  const setAgents = useCallback(async (patch: AgentsPatch) => {
    const before = info;
    setAgentsBusy(true);
    setInfo((i) => (i ? { ...i, ...patch } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      setInfo((i) => (i ? {
        ...i,
        agent_tasks: r.agent_tasks ?? i.agent_tasks,
        close_ended_terminals: r.close_ended_terminals ?? i.close_ended_terminals,
        inbox_signals: r.inbox_signals ?? i.inbox_signals,
        inbox_todo_forward: r.inbox_todo_forward ?? i.inbox_todo_forward,
        main_supervises_own_tasks: r.main_supervises_own_tasks ?? i.main_supervises_own_tasks,
        archive_closed_days: r.archive_closed_days ?? i.archive_closed_days,
        idle_close_hours: r.idle_close_hours ?? i.idle_close_hours,
      } : i));
    } catch (e) {
      setInfo((i) => (i && before ? {
        ...i,
        agent_tasks: before.agent_tasks,
        close_ended_terminals: before.close_ended_terminals,
        inbox_signals: before.inbox_signals,
        inbox_todo_forward: before.inbox_todo_forward,
        main_supervises_own_tasks: before.main_supervises_own_tasks,
        archive_closed_days: before.archive_closed_days,
        idle_close_hours: before.idle_close_hours,
      } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setAgentsBusy(false);
    }
  }, [info, scopedApi]);

  const machine = machines.find((m) => m.id === info?.machine_id);
  const machineName = machine?.name || info?.machine_id || "";

  if (!info && !error) return <Loading />;

  const renderPage = (p: PersonaPage) => {
    switch (p) {
      case "memory":
        return <MemoryPage manager={manager} owner={owner} info={info} scopedApi={scopedApi} setInfo={setInfo} />;
      case "supervision":
        return <SupervisionPage manager={manager} info={info} scopedApi={scopedApi} setInfo={setInfo} agentsBusy={agentsBusy} setAgents={setAgents} />;
      case "security":
        return <SecurityPage manager={manager} info={info} scopedApi={scopedApi} setInfo={setInfo} />;
      case "runtime":
        return <RuntimePage manager={manager} owner={owner} info={info} scopedApi={scopedApi} setInfo={setInfo} agentsBusy={agentsBusy} setAgents={setAgents}
          revealRepositories={revealAnchor === "repositories" || revealAnchor === "repository-mirror-defaults"} />;
    }
  };

  return (
    <div data-persona-page={page}>
      {!bare && (
        <div className="mb-6 flex items-center gap-3 px-1">
          <PersonaAvatar
            size={44}
            fallback={
              <span className="flex size-11 shrink-0 items-center justify-center rounded-full bg-ink text-surface">
                <Icon name="spark" size={18} />
              </span>
            }
          />
          <div className="min-w-0 flex-1">
            <div className="text-[15px] font-semibold text-ink">{persona.name}</div>
            <div className="truncate text-[12px] text-ink-3">
              {machineName ? t("settings-assistantsettings.subtitle_on", { machine: machineName }) : t("settings-assistantsettings.subtitle")}
            </div>
          </div>
          {machine && (
            <Pill tone={machine.online ? "green" : undefined}>
              {machine.online ? t("settings-assistantsettings.online") : t("settings-assistantsettings.offline")}
            </Pill>
          )}
        </div>
      )}

      {error && (
        <div className="mb-4 flex items-center gap-3">
          <p role="alert" className="min-w-0 flex-1 text-[13px] break-words text-red">{error}</p>
          <Button icon="retry" onClick={load}>{t("settings-assistantsettings.retry")}</Button>
        </div>
      )}

      <Segmented<PersonaPage>
        label={t("settings-assistantsettings.pages_label")}
        value={page}
        compact
        wrap
        options={PERSONA_PAGES.map((p) => ({ v: p, label: pageLabel(p) }))}
        onChange={selectPage}
      />
      <p className="mt-2 mb-4 px-1 text-submeta leading-relaxed text-ink-3">{pageHint(page)}</p>

      {PERSONA_PAGES.filter((p) => drawn.includes(p)).map((p) => (
        <div key={p} data-persona-panel={p} hidden={p !== page}>
          {renderPage(p)}
        </div>
      ))}
    </div>
  );
}
