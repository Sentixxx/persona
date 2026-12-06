import { t } from "../i18n";
import { navigate } from "../lib/router";
import { settingsHref } from "../lib/settings-href";
import { Button, IconButton } from "../ui/atoms";
import { Icon } from "../ui/icons";

export function ModuleUnavailable({ title, onToggleSidebar }: { title: string; onToggleSidebar?: () => void }) {
  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
      </header>
      <div className="flex min-h-0 flex-1 flex-col" role="status">
        <div className="flex flex-1 flex-col items-center justify-center gap-2 px-6 py-12 text-center">
          <span className="mb-1 flex size-10 items-center justify-center rounded-full bg-field text-ink-3">
            <Icon name="gear" size={18} />
          </span>
          <div className="text-sm font-medium text-ink">{title}</div>
          <div className="max-w-80 text-xs leading-relaxed [overflow-wrap:anywhere] text-ink-3">{t("not-found.page_detail")}</div>
          <div className="mt-2">
            <Button className="touch-hit" onClick={() => navigate(settingsHref("general", null, false))}>{t("sidebar.nav_settings")}</Button>
          </div>
        </div>
      </div>
    </div>
  );
}
