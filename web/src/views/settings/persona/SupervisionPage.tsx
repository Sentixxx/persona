import { useId, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { navigate } from "../../../lib/router";
import { refreshAssistant } from "../../../lib/store";
import { useInboxSourcesShown } from "../../../lib/subscriptions";
import { cx, toast } from "../../../ui/atoms";
import { ContextDirFilterSettings } from "../ContextDirFilterSettings";
import { Group, Row, settingsInputClass, Switch } from "../SettingsParts";
import { TriageSettings } from "../TriageSettings";
import {
  DELIVERY_GATES,
  LEGACY_SUPERVISION_MODES,
  SUPERVISION_MODES,
  supervisionModeOf,
  type AgentsPatch,
  type AssistantState,
  type ScopedApi,
} from "./types";

export interface SupervisionPageProps {
  manager: string;
  info: AssistantState | null;
  scopedApi: ScopedApi;
  setInfo: React.Dispatch<React.SetStateAction<AssistantState | null>>;
  agentsBusy: boolean;
  setAgents: (patch: AgentsPatch) => Promise<void>;
}

export function SupervisionPage({ manager, info, scopedApi, setInfo, agentsBusy, setAgents }: SupervisionPageProps) {
  const hasInboxSources = useInboxSourcesShown() === true;
  const [startBusy, setStartBusy] = useState(false);
  const [supervisionBusy, setSupervisionBusy] = useState(false);
  const [deliveryBusy, setDeliveryBusy] = useState(false);
  const [quietBusy, setQuietBusy] = useState(false);
  const [foldBusy, setFoldBusy] = useState(false);
  const [interjectBusy, setInterjectBusy] = useState(false);
  const [relayBusy, setRelayBusy] = useState(false);
  const relayHint = useId();
  const relayNeedsBackground = info?.main_background_folded === false;
  const [recentBusy, setRecentBusy] = useState(false);
  const [suggestBusy, setSuggestBusy] = useState(false);

  const supervisionMode = supervisionModeOf(info);
  const supervisionChoices: readonly string[] = typeof info?.auto_supervision_mode === "string" ? SUPERVISION_MODES : LEGACY_SUPERVISION_MODES;
  const deduplicateInboxForward = info?.integrations_v2 === true && hasInboxSources;

  const setStartRequested = async (on: boolean) => {
    setStartBusy(true);
    setInfo((i) => (i ? { ...i, start_requested_tasks: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { start_requested_tasks: on } });
      setInfo((i) => (i ? { ...i, start_requested_tasks: r.start_requested_tasks ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, start_requested_tasks: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setStartBusy(false);
    }
  };

  const setSupervisionMode = async (mode: string) => {
    setSupervisionBusy(true);
    try {
      const body = typeof info?.auto_supervision_mode === "string" ? { auto_supervision_mode: mode } : { auto_supervision_messages: mode !== "off" };
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: body });
      if (r.manager !== manager || supervisionModeOf(r) !== mode) throw new Error(t("settings-assistantsettings.auto_supervision_mode_unconfirmed"));
      setInfo((i) => (i ? { ...i, auto_supervision_mode: r.auto_supervision_mode, auto_supervision_messages: r.auto_supervision_messages } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setSupervisionBusy(false);
    }
  };

  const setDeliveryGate = async (gate: string) => {
    setDeliveryBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { delivery_gate: gate } });
      if (r.manager !== manager || r.delivery_gate !== gate) throw new Error(t("settings-assistantsettings.delivery_gate_unconfirmed"));
      setInfo((i) => (i ? { ...i, delivery_gate: r.delivery_gate } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setDeliveryBusy(false);
    }
  };

  const setQuiet = async (on: boolean) => {
    setQuietBusy(true);
    setInfo((i) => (i ? { ...i, main_tasks_quiet: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { main_tasks_quiet: on } });
      setInfo((i) => (i ? { ...i, main_tasks_quiet: r.main_tasks_quiet ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, main_tasks_quiet: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setQuietBusy(false);
    }
  };

  const setFolded = async (on: boolean) => {
    setFoldBusy(true);
    setInfo((i) => (i ? { ...i, main_background_folded: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { main_background_folded: on } });
      setInfo((i) => (i ? { ...i, main_background_folded: r.main_background_folded ?? on } : i));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      setInfo((i) => (i ? { ...i, main_background_folded: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setFoldBusy(false);
    }
  };

  const setInterjectBackground = async (on: boolean) => {
    const before = info?.interject_background;
    if (interjectBusy || typeof before !== "boolean" || before === on) return;
    setInterjectBusy(true);
    setInfo((i) => (i ? { ...i, interject_background: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { interject_background: on } });
      if ((r.manager && r.manager !== manager) || r.interject_background !== on) {
        throw new Error(t("settings-assistantsettings.follow_up_behavior_unconfirmed"));
      }
      setInfo((i) => (i ? { ...i, interject_background: r.interject_background } : i));
      void Promise.resolve(refreshAssistant()).catch(() => {});
    } catch (e) {
      setInfo((i) => (i && typeof before === "boolean" ? { ...i, interject_background: before } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setInterjectBusy(false);
    }
  };

  const setRelayReplies = async (on: boolean) => {
    setRelayBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { fold_routine_relay_replies: on } });
      if (r.manager !== manager || r.fold_routine_relay_replies !== on) throw new Error(t("settings-assistantsettings.relay_unconfirmed"));
      setInfo((i) => (i ? { ...i, fold_routine_relay_replies: on } : i));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setRelayBusy(false);
    }
  };

  const setRecentTaskChats = async (on: boolean) => {
    setRecentBusy(true);
    setInfo((i) => (i ? { ...i, recent_task_chats: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { recent_task_chats: on } });
      setInfo((i) => (i ? { ...i, recent_task_chats: r.recent_task_chats ?? on } : i));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      setInfo((i) => (i ? { ...i, recent_task_chats: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setRecentBusy(false);
    }
  };

  const setSuggestions = async (on: boolean) => {
    setSuggestBusy(true);
    setInfo((i) => (i ? { ...i, next_suggestions: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { next_suggestions: on } });
      setInfo((i) => (i ? { ...i, next_suggestions: r.next_suggestions ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, next_suggestions: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setSuggestBusy(false);
    }
  };

  const hasChatDisplay =
    typeof info?.fold_routine_relay_replies === "boolean" ||
    typeof info?.recent_task_chats === "boolean" ||
    typeof info?.next_suggestions === "boolean";

  return (
    <>
      <Group title={t("settings-assistantsettings.proactive_title")}>
        <Row label={t("settings-assistantsettings.start_requested")} hint={t("settings-assistantsettings.start_footer")} wrapHint anchor="start-requested">
          <Switch on={info?.start_requested_tasks ?? true} onChange={(v) => void setStartRequested(v)} disabled={!info || startBusy} label={t("settings-assistantsettings.start_requested")} />
        </Row>
        {supervisionMode !== undefined && info && (
          <Row label={t("settings-assistantsettings.auto_supervision_mode")} hint={t("settings-assistantsettings.auto_supervision_mode_hint")} wrapHint stackOnNarrow anchor="auto-supervision-mode">
            <select
              aria-label={t("settings-assistantsettings.auto_supervision_mode")}
              value={supervisionMode}
              disabled={info.manager !== manager || supervisionBusy}
              className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field pointer-coarse:min-h-11"
              onChange={(e) => void setSupervisionMode(e.target.value)}
            >
              {!supervisionChoices.includes(supervisionMode) && <option value={supervisionMode} disabled>{supervisionMode}</option>}
              {supervisionChoices.map((m) => <option key={m} value={m}>{t(`settings-assistantsettings.auto_supervision_mode_${m}`)}</option>)}
            </select>
          </Row>
        )}
        {typeof info?.main_supervises_own_tasks === "boolean" && (
          <Row label={t("settings-assistantsettings.main_supervises")} hint={t("settings-assistantsettings.main_supervises_hint")} wrapHint anchor="main-supervises">
            <Switch on={info.main_supervises_own_tasks} onChange={(v) => void setAgents({ main_supervises_own_tasks: v })} disabled={agentsBusy} label={t("settings-assistantsettings.main_supervises")} />
          </Row>
        )}
        {typeof info?.delivery_gate === "string" && (
          <Row label={t("settings-assistantsettings.delivery_gate")} hint={t("settings-assistantsettings.delivery_gate_hint")} wrapHint stackOnNarrow anchor="delivery-gate">
            <select
              aria-label={t("settings-assistantsettings.delivery_gate")}
              value={info.delivery_gate}
              disabled={info.manager !== manager || deliveryBusy}
              className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field pointer-coarse:min-h-11"
              onChange={(e) => void setDeliveryGate(e.target.value)}
            >
              {!(DELIVERY_GATES as readonly string[]).includes(info.delivery_gate) && <option value={info.delivery_gate} disabled>{info.delivery_gate}</option>}
              {DELIVERY_GATES.map((gate) => <option key={gate} value={gate}>{t(`settings-assistantsettings.delivery_gate_${gate}`)}</option>)}
            </select>
          </Row>
        )}
        {typeof info?.inbox_todo_forward === "boolean" && !deduplicateInboxForward && (
          <Row anchor="inbox-todo-forward" label={t("settings-assistantsettings.inbox_todo_forward")} hint={t("settings-assistantsettings.inbox_todo_forward_hint")} wrapHint>
            <Switch on={info.inbox_todo_forward} onChange={(v) => void setAgents({ inbox_todo_forward: v })} disabled={agentsBusy} label={t("settings-assistantsettings.inbox_todo_forward")} />
          </Row>
        )}
        <Row label={t("settings-assistantsettings.quiet_tasks")} anchor="quiet-tasks">
          <Switch on={info?.main_tasks_quiet ?? true} onChange={(v) => void setQuiet(v)} disabled={!info || quietBusy} label={t("settings-assistantsettings.quiet_tasks")} />
        </Row>
        <Row label={t("settings-assistantsettings.background_folded")} anchor="background-folded">
          <Switch on={info?.main_background_folded ?? true} onChange={(v) => void setFolded(v)} disabled={!info || foldBusy} label={t("settings-assistantsettings.background_folded")} />
        </Row>
      </Group>

      {typeof info?.interject_background === "boolean" && (
        <Group footer={t("settings-assistantsettings.follow_up_behavior_footer")} anchor="follow-up-behavior">
          <Row label={t("settings-assistantsettings.follow_up_behavior")}>
            <select
              aria-label={t("settings-assistantsettings.follow_up_behavior")}
              value={info.interject_background ? "immediate" : "queue"}
              disabled={interjectBusy}
              className={cx(settingsInputClass, "w-full sm:w-auto")}
              onChange={(e) => void setInterjectBackground(e.target.value === "immediate")}
            >
              <option value="queue">{t("settings-assistantsettings.follow_up_behavior_queue")}</option>
              <option value="immediate">{t("settings-assistantsettings.follow_up_behavior_immediate")}</option>
            </select>
          </Row>
        </Group>
      )}

      {hasChatDisplay && (
        <Group>
          {typeof info?.fold_routine_relay_replies === "boolean" && (
            <Row label={t("settings-assistantsettings.relay_replies")} wrapHint anchor="relay-replies"
              hint={t(relayNeedsBackground ? "settings-assistantsettings.relay_replies_inactive_hint" : "settings-assistantsettings.relay_replies_footer")}
              hintId={relayHint} muted={relayNeedsBackground}>
              <Switch on={info.fold_routine_relay_replies} onChange={(v) => void setRelayReplies(v)} disabled={relayBusy}
                describedBy={relayHint} label={t("settings-assistantsettings.relay_replies")} />
            </Row>
          )}
          {typeof info?.recent_task_chats === "boolean" && (
            <Row label={t("settings-assistantsettings.recent_task_chats")} hint={t("settings-assistantsettings.recent_task_chats_footer")} wrapHint anchor="recent-task-chats">
              <Switch on={info.recent_task_chats} onChange={(v) => void setRecentTaskChats(v)} disabled={recentBusy} label={t("settings-assistantsettings.recent_task_chats")} />
            </Row>
          )}
          {typeof info?.next_suggestions === "boolean" && (
            <Row label={t("settings-assistantsettings.next_suggestions")} hint={t("settings-assistantsettings.next_suggestions_footer")} wrapHint anchor="next-suggestions">
              <Switch on={info.next_suggestions} onChange={(v) => void setSuggestions(v)} disabled={suggestBusy} label={t("settings-assistantsettings.next_suggestions")} />
            </Row>
          )}
        </Group>
      )}

      <TriageSettings onModel={() => navigate("/pools")} />

      <ContextDirFilterSettings manager={manager} />
    </>
  );
}
