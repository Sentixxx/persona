// Settings' way to every subscription window while the sidebar card is hidden below its attention threshold.
import { t } from "../../i18n";
import { openPanel, usePanel } from "../../lib/panel";
import { Button } from "../../ui/atoms";
import { Row } from "./SettingsParts";

export function UsageSettingsRow() {
  const open = usePanel()?.kind === "usage";
  return (
    <Row label={t("usage.title")} hint={t("usage.settings_hint")} wrapHint anchor="usage">
      <Button expanded={open} onClick={() => openPanel({ kind: "usage" })}>{t("usage.view_all")}</Button>
    </Row>
  );
}
