// Click-only switcher content: roster rows, appearance, other hubs and the shared Menu. The eager owner keeps all dialog state.
import { t } from "../i18n";
import { managerOrder, statusLine, switcherLine, switcherManagers, type Manager, type ManagerList } from "../lib/managers";
import { navigate } from "../lib/router";
import { AssistantAvatar } from "../ui/AssistantAvatar";
import { Menu, type MenuItem } from "../ui/atoms";
import { type IconName } from "../ui/icons";
import { ASSISTANT_MENU_WIDTH } from "../ui/menu-model";
import { setTheme, useTheme, type Theme } from "./theme";

interface BaseProps {
  anchor: HTMLElement;
  beforeBackClose?: () => void;
  onClose: () => void;
}

interface ListProps extends BaseProps {
  roster: ManagerList | null;
  current: string;
  badges: Record<string, number>;
  now: number;
  onSwitch: (m: Manager) => void;
  onShowCode: (m: Manager) => void | Promise<void>;
  onNewAssistant: () => void;
}

interface SidebarProps extends ListProps {
  mode: "sidebar";
  hasAssistant: boolean;
  otherHubs: MenuItem[];
  onDisconnect: () => void;
}

interface SettingsProps extends ListProps {
  mode: "settings";
}

interface HubProps extends BaseProps {
  mode: "hub";
  otherHubs: MenuItem[];
}

export type AssistantSwitcherMenuProps = SidebarProps | SettingsProps | HubProps;

function assistantItems({ roster, current, badges, now, onSwitch, onShowCode, onNewAssistant }: ListProps): MenuItem[] {
  if (!roster) return [];
  const installed = managerOrder(roster);
  const installing = roster.managers.filter((m) => m.installing);
  // the Default tag counts a hidden built-in too (it still runs); only its row is left out (#9055)
  const several = installed.length > 1;
  const listed = switcherManagers(roster);
  const row = (m: Manager): MenuItem => ({
    key: `assistant:${m.id}`,
    label: m.name,
    tag: several && m.id === roster.default ? t("settings-managers.default") : undefined,
    detail: switcherLine(m, now),
    lead: <AssistantAvatar id={m.id} name={m.name} isDefault={m.id === roster.default} size={28} status={statusLine(m, now).tone} ring="ring-surface" />,
    // an offline one: the whole row faded (avatar, name and line), still chosen like the others
    dim: !m.online && !m.installing,
    ...(m.installing ? {} : { radio: true, checked: m.id === current, badge: m.id === current ? 0 : badges[m.id] ?? 0, badgeLabel: t("sidebar.switcher_count", { count: badges[m.id] ?? 0 }) }),
    onSelect: () => {
      if (m.installing) void onShowCode(m);
      else if (m.id !== current) onSwitch(m);
    },
  });
  return [
    ...[...listed, ...installing].map(row),
    { key: "new-assistant", label: t("sidebar.new_assistant"), icon: "plus" as const, divider: true, onSelect: onNewAssistant },
    { key: "manage-assistants", label: t("sidebar.manage_assistants"), icon: "gear" as const, onSelect: () => navigate("/settings?tab=managers") },
  ];
}

function SidebarMenu(props: SidebarProps) {
  const { anchor, onClose, beforeBackClose, hasAssistant, otherHubs, onDisconnect } = props;
  const theme = useTheme();
  const themes: { k: Theme; label: string; icon: IconName }[] = [
    { k: "system", label: t("sidebar.theme_system"), icon: "monitor" },
    { k: "light", label: t("sidebar.theme_light"), icon: "sun" },
    { k: "dark", label: t("sidebar.theme_dark"), icon: "moon" },
  ];
  const items: MenuItem[] = [
    ...(hasAssistant ? assistantItems(props) : []),
    // Keep the appearance rows in this menu: a narrow-screen submenu would cover Settings and Disconnect.
    ...(hasAssistant ? [{ key: "appearance", label: t("sidebar.appearance"), heading: true, divider: true, onSelect: () => {} }] : []),
    ...themes.map((x) => ({ key: x.k, label: x.label, icon: x.icon, checked: theme === x.k, onSelect: () => setTheme(x.k) })),
    ...otherHubs,
    { key: "settings", label: t("sidebar.nav_settings"), icon: "gear", divider: otherHubs.length > 0, onSelect: () => navigate({ name: "settings" }) },
    { key: "logout", label: t("sidebar.disconnect"), icon: "logout", danger: true, onSelect: onDisconnect },
  ];
  return <Menu anchor={anchor} onClose={onClose} beforeBackClose={beforeBackClose} width={hasAssistant ? ASSISTANT_MENU_WIDTH.roster : ASSISTANT_MENU_WIDTH.product} header={hasAssistant ? t("sidebar.assistants") : t("sidebar.appearance")} items={items} />;
}

function SettingsMenu(props: SettingsProps) {
  return <Menu anchor={props.anchor} onClose={props.onClose} beforeBackClose={props.beforeBackClose} width={264} header={t("sidebar.assistants")} items={assistantItems(props)} />;
}

function HubMenu({ anchor, onClose, beforeBackClose, otherHubs }: HubProps) {
  return <Menu anchor={anchor} onClose={onClose} beforeBackClose={beforeBackClose} width={220} header={t("hubs.group_title")} items={otherHubs} />;
}

export function AssistantSwitcherMenu(props: AssistantSwitcherMenuProps) {
  if (props.mode === "sidebar") return <SidebarMenu {...props} />;
  if (props.mode === "settings") return <SettingsMenu {...props} />;
  return <HubMenu {...props} />;
}
