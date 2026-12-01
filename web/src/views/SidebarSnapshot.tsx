// The Agents list drawn from this browser's last copy (lib/agents-snapshot.ts) while the hub is read again: the line
// that says the list is the last one and from when, and the menu an Agent's or a space's ⋯ opens meanwhile, which
// changes nothing until the hub has answered.
import { t } from "../i18n";
import { shortTime } from "../lib/format";
import { Menu } from "../ui/atoms";
import { Icon } from "../ui/icons";
import type { MenuAt } from "../ui/menu-model";

export function SnapshotNote({ at, offline }: { at: number; /** The hub was not reached (the page's Offline). */ offline: boolean }) {
  const time = shortTime(new Date(at).toISOString());
  return (
    <p data-agents-snapshot={offline ? "offline" : "loading"} className="mt-1 flex items-center gap-1.5 px-2 py-1 text-label text-ink-3">
      <Icon name={offline ? "cloud" : "history"} size={12} className="shrink-0" />
      <span className="min-w-0 truncate">{offline ? t("sidebar.snapshot_offline", { time }) : t("sidebar.snapshot_loading", { time })}</span>
    </p>
  );
}

export function SnapshotMenu({ at, onClose }: { at: MenuAt; onClose: () => void }) {
  return <Menu anchor={at.anchor ?? null} point={at.point} onClose={onClose} width={232} items={[{ key: "wait", label: t("sidebar.snapshot_menu"), icon: "hub", disabled: true, onSelect: () => {} }]} />;
}
