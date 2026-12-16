import { useId, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { refreshAssistant } from "../../../lib/store";
import { toast } from "../../../ui/atoms";
import { Group, Row, Switch } from "../SettingsParts";
import type { AssistantState, ScopedApi } from "./types";

interface MainModeView {
  main_mode: string;
  main_front?: string;
  main_front_machine_id?: string;
}

/** Team mode for the main conversation (docs/assistant/team-mode.md): on, the Persona tab opens a front that answers
 *  and hands the work to the main conversation; off, it opens the main conversation itself. Nothing moves either way. */
export function TeamModeGroup({ manager, info, scopedApi, setInfo }: { manager: string; info: AssistantState | null; scopedApi: ScopedApi;
  setInfo: React.Dispatch<React.SetStateAction<AssistantState | null>> }) {
  const [busy, setBusy] = useState(false);
  const hint = useId();
  const on = info?.main_mode === "team" && Boolean(info.main_front);
  const toggle = async (next: boolean) => {
    setBusy(true);
    try {
      const r = await scopedApi<MainModeView>("/assistant/main-mode", { method: "POST", json: { mode: next ? "team" : "single_agent" } });
      if (r.main_mode !== (next ? "team" : "single_agent")) throw new Error(t("settings-assistantsettings.team_mode_unconfirmed"));
      setInfo((i) => (i ? { ...i, main_mode: r.main_mode, main_front: r.main_front, main_front_machine_id: r.main_front_machine_id } : i));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setBusy(false);
    }
  };
  return (
    <Group anchor="team-mode" title={t("settings-assistantsettings.team_mode_title")}>
      <Row label={t("settings-assistantsettings.team_mode")} hint={t("settings-assistantsettings.team_mode_hint")} hintId={hint} wrapHint anchor="team-mode-switch">
        <Switch on={on} onChange={(v) => void toggle(v)} disabled={!info || info.manager !== manager || busy}
          describedBy={hint} label={t("settings-assistantsettings.team_mode")} />
      </Row>
    </Group>
  );
}
