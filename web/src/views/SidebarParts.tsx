// What the sidebar's files share: the row and menu types, a row's key, the section heading and count (SidebarSection,
// passed on from here), the badge and dot colors, the pages hook and navigation. It imports none of them (Sidebar,
// SidebarRows, SidebarTree, SidebarRail).
import { createRef, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { t } from "../i18n";
import { foldRows } from "../lib/folded-rows";
import { resolveTab } from "../lib/herdr-tree";
import { useInboxBadge } from "../lib/inbox";
import { useMessagesHome } from "../lib/messages-home";
import { agentKey } from "../lib/pins";
import { enabledNavItems, useModuleStates } from "../core/module-host";
import { NAV_PAGES, extensionNavKey, sidebarActiveKey, sidebarRoute } from "../lib/persona-nav";
import { handoffFrom, sidebarPageOf } from "../lib/handoff";
import { arrangeSections, useSidebarPrefs } from "../lib/sidebar-pages";
import { useStartPageCheck } from "../lib/start-page";
import { useExtensionSlot } from "../lib/extension-slots";
import { toneOf } from "../lib/extension-ui-presentation";
import { colorOf, hue, type UIColor } from "../lib/extension-ui-colors";
import { BUILTIN_PAGE_COLORS, useSidebarIconMode } from "../lib/sidebar-icons";
import { BADGE_TONE, navIcon, pageRoute } from "./extensions/ExtensionSlots";
import { NavPageIcon } from "./extensions/NavPageIcon";
import { href, inWorkView, navigate, parse, type Route } from "../lib/router";
import { scoped, useScope, useScopedCounts } from "../lib/current-assistant";
import { useChosenManager, useShownManager } from "../lib/manager-choice";
import { useOwnerNeeds, useTodoRead } from "../lib/todo-owner-needs";
import { runtimeIdentity } from "../lib/runtime-list";
import { mountAgentRowSource, useStore, type State } from "../lib/store";
import { connPhase } from "../lib/connection";
import type { Session } from "../lib/types";
import type { MenuItem } from "../ui/atoms";
import { agentsFoldAction, setAgentsFolded } from "../lib/sidebar-api";
import { SESSION_LIST_STYLE } from "../ui/list-metrics";
import { FoldAllButton } from "../ui/FoldAllButton";
import type { IconName } from "../ui/icons";
import type { MenuNode } from "../lib/node-actions";
import type { MenuAt } from "../ui/menu-model";

/** The open row's own fill (#2283): it stays while the pointer is elsewhere in the list, a step darker than hover. */
export const CURRENT_ROW = "bg-hover-2";
/** The least an agent row's title gets behind a prefix (styles.css `--row-title-min`, about 4.5 characters). */
export const ROW_TITLE_MIN = "min-w-(--row-title-min)";

/** Machine rows available to resolve a `/t/…` route: the complete rows cached for that machine (exact lookups, clicked
 *  rows, or a non-paging hub), followed by summary rows not already among them, folded like `useAgentSessions`. */
function tabRows(s: Pick<State, "sessions" | "sessionSummaries">, mid: string): Session[] {
  const complete = s.sessions[mid] ?? [];
  const seen = new Set(complete.map((row) => row.session_id));
  const combined = [...complete, ...s.sessionSummaries.filter((row) => row.machine_id === mid && !seen.has(row.session_id))];
  const visible = combined.some((row) => row.hidden_by_directory) ? combined.filter((row) => !row.hidden_by_directory) : combined;
  return foldRows(visible).filter((row) => !row.assistant);
}

/** The row a route lights up in the sidebar: a tab's page is the pane it shows (its row in the tree is the tab's). An
 *  Agent's page opened from inside another page lights that page's row (#12055): its history entry names it, and every
 *  move to another entry draws the sidebar again with the route. */
export function useActiveKey(route: Route): string {
  const work = inWorkView(route);
  const shown = work ? route : sidebarRoute(route, sidebarPageOf(handoffFrom()));
  return useStore((s) => {
    if (work) return "terminal";
    if (shown.name !== "tab") return sidebarActiveKey(shown, s.assistant?.main);
    const pane = resolveTab(tabRows(s, shown.mid), shown);
    if (pane) return rowKey(pane);
    return shown.sid ? rowKey({ machine_id: shown.mid, session_id: shown.sid }) : "";
  });
}

// One function for the component's life, so the rows given it skip a re-render (memo); a click still calls the
// latest onNavigate (the phone's drawer closing).
export function useGo(onNavigate?: () => void): GoFn {
  const latest = useRef(onNavigate);
  useLayoutEffect(() => {
    latest.current = onNavigate;
  });
  return useCallback(
    (to: Route, open?: () => boolean) => (e: React.MouseEvent) => {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
      e.preventDefault();
      // `open`: a row that may open more than its route (Main Chat: the page its conversation kept, #13164)
      if (!open?.()) {
        // Reselecting the open Agent makes it a root: replace its drill-down entry even though the URL is unchanged.
        const root = handoffFrom() !== undefined && href(to) === location.pathname + location.search;
        navigate(to, root, root ? {} : null);
      }
      latest.current?.();
    },
    [],
  );
}

/** One entry of the pages under Persona ("Overview", "Inbox" … "Settings", and the extensions' pages). `badgeLabel`:
 *  what a screen reader hears for the badge in place of its digits, when the number alone does not say what it counts.
 *  `color`: its icon's, only with Settings › Appearance › Sidebar icons on Colored (#10822, lib/sidebar-icons.ts).
 *  `navIconUrl`: optional versioned monochrome template icon URL for an extension nav_page (#18267). */
export type NavPage = { k: string; to: Route; icon: IconName; navIconUrl?: string; manager?: string; label: string; short?: string; badge?: number | string; badgeTone?: keyof typeof BADGE_CLASS; badgeLabel?: string; hint?: string; title?: string; group?: { id: string; title: string }; color?: UIColor };

/** A page's icon in its color (#10822), unless it is the open page, whose icon keeps the open row's ink; none without a
 *  color, so Monochrome draws what it always drew. */
export const pageIconStyle = (color: UIColor | undefined, active: boolean) => (color && !active ? { color: hue(color) } : undefined);

/** History's icon (the Agents' sessions that are not running, by day, #10240) wherever its row is drawn: an activity log.
 *  Each built-in entry has a glyph of its own, outside the icons an extension's page can name (#16282): Scheduled tasks
 *  keeps `clock`, as iOS and Android draw it; Recent has `history`; `calendar` is an extension icon. */
export const HISTORY_ICON: IconName = "activity";

/** A page's spoken name with its badge ("Inbox 3", "To-dos 2 to-dos need you"): the phone's grid, the rail and the folded
 *  titles say what the list's row says. */
export function pageLabel(p: NavPage): string {
  return p.badge === undefined ? p.label : `${p.label} ${p.badgeLabel ?? p.badge}`;
}

/** Minimal Core sidebar pages (Machines, module pages such as Session Tree, extension pages, Settings). */
export function useNavPages() {
  const phase = connPhase(useStore((s) => s.conn), useStore((s) => s.link));
  const scope = useScope();
  const online = useStore((s) => scoped(s.machines, scope).filter((m) => m.online).length);
  const total = useStore((s) => scoped(s.machines, scope).length);
  const assistant = useStore((s) => s.assistant);
  const todosSupported = useStore((s) => s.todosSupported);
  const { layout, board: todoBoard } = useTodoRead(scope);
  const legacyNeeds = useOwnerNeeds(layout !== null && !todoBoard);
  const todosBadge = todoBoard?.counts.needs_you ?? legacyNeeds.size;
  const todosBadgeLabel = todosBadge ? t("sidebar.todos_badge_title", { count: todosBadge }) : undefined;
  const counts = useScopedCounts();
  const inbox = useInboxBadge();
  const slotManager = useChosenManager() ?? undefined;
  const shown = useShownManager();
  const extensionPages = useExtensionSlot("nav_page", slotManager);
  const colored = useSidebarIconMode() === "colored";
  const tint = (p: NavPage, color: UIColor | undefined): NavPage => (colored && color ? { ...p, color } : p);
  const messagesHome = useMessagesHome();

  const main = assistant?.main ? assistant.conversations.find((c) => c.session_id === assistant.main) : undefined;
  const page: Record<(typeof NAV_PAGES)[number], NavPage | false> = {
    home: { k: "home", to: { name: "home" }, icon: "grid", label: t("sidebar.nav_home"), short: t("sidebar.nav_home_short"), badge: counts.badge || undefined, badgeTone: "attention" },
    inbox: { k: "inbox", to: { name: "inbox" }, icon: "inbox", label: t("sidebar.nav_inbox"), short: t("sidebar.nav_inbox_short"), badge: inbox || undefined, badgeTone: "attention", title: inbox ? t("sidebar.inbox_badge_title", { count: inbox }) : undefined },
    messages: messagesHome && { k: "messages", to: { name: "messages", path: [] }, icon: "chat", label: t("sidebar.nav_messages"), short: t("sidebar.nav_messages_short") },
    todos: todosSupported !== false && { k: "todos", to: { name: "todos" }, icon: "todo", label: t("sidebar.nav_todos"), badge: todosBadge || undefined, badgeTone: "attention", badgeLabel: todosBadgeLabel, title: todosBadgeLabel },
    projects: { k: "projects", to: { name: "projects" }, icon: "folder", label: t("sidebar.nav_projects"), short: t("sidebar.nav_projects_short") },
    machines: { k: "machines", to: { name: "machines" }, icon: "machine", label: t("sidebar.nav_machines"), short: t("sidebar.nav_machines_short"), hint: total ? `${online}/${total}` : undefined },
    terminal: false, // History/Work belongs to Agents, not the general Pages list.
    settings: { k: "settings", to: { name: "settings" }, icon: "gear", label: t("sidebar.nav_settings") },
  };
  useModuleStates();
  const modulePages = enabledNavItems().map((m) =>
    m.after === "top" || ((NAV_PAGES as readonly string[]).includes(m.after) && m.after !== "settings") ? m : { ...m, after: "terminal" },
  );
  const mapModule = (m: (typeof modulePages)[number]) => tint({ k: m.key, to: parse(m.path), icon: m.icon, label: m.label(), short: m.short?.() }, m.color);
  const all = [
    ...modulePages.filter((m) => m.after === "top").map(mapModule),
    ...NAV_PAGES.flatMap((k): NavPage[] => [
      ...(k === "settings"
        ? extensionPages.map((u) => {
            const key = extensionNavKey(u.extension, u.id);
            return tint({ k: key, to: pageRoute(u.extension, u.id), icon: navIcon(u.icon), ...(u.nav_icon_url ? { navIconUrl: u.nav_icon_url, manager: shown } : {}), label: u.title, badge: u.badge?.text || undefined, badgeTone: BADGE_TONE[toneOf(u.badge?.tone)], title: u.extension_name ? `${u.title} · ${u.extension_name}` : u.title, group: u.group }, colorOf(u.icon_color));
          })
        : []),
      ...(page[k] ? [tint(page[k], k === "terminal" ? undefined : BUILTIN_PAGE_COLORS[k])] : []),
      ...modulePages.filter((m) => m.after === k).map(mapModule),
    ]),
  ];

  const { sections, more } = arrangeSections(all, useSidebarPrefs());
  const pages = sections.flatMap((s) => s.pages);
  const starredKnown = true;
  useStartPageCheck((k) => all.some((p) => p.k === k), true, starredKnown, slotManager);

  return { phase, online, total, main, pages, sections, more, all, starredKnown };
}

/** The pages under "More" as menu rows (the phone's grid, the rail): a choice opens the page, then `onNavigate`
 *  (the phone's drawer closes, as it does for a tap on any other page). */
export function morePagesMenu(more: NavPage[], activeKey: string, onNavigate?: () => void): MenuItem[] {
  const open = (to: Route) => () => {
    navigate(to);
    onNavigate?.();
  };
  return [
    ...more.map((p): MenuItem => ({
      key: p.k,
      label: p.label,
      ...(p.navIconUrl
        ? {
            lead: (
              <span className={p.k === activeKey ? "text-ink" : "text-ink-3"} style={pageIconStyle(p.color, p.k === activeKey)}>
                <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={14} templateSize={15} />
              </span>
            ),
          }
        : { icon: p.icon }),
      hint: p.badge !== undefined ? String(p.badge) : p.hint,
      checked: p.k === activeKey || undefined,
      onSelect: open(p.to),
    })),
    { key: "-arrange", label: t("sidebar.arrange_pages"), icon: "gear", divider: true, onSelect: open({ name: "settings" }) },
  ];
}

export { NavPageIcon } from "./extensions/NavPageIcon";

export { GroupCount, Section, SidebarGroup } from "./SidebarSection";

const FOLD_LABEL = { "open-block": "sidebar.open_all", "fold-groups": "sidebar.fold_all", "open-groups": "sidebar.open_all" } as const;

/** The Agents title row's one fold control (#3222): it acts on the list under the controls, never on the grouping
 *  tabs, quick filters, search or Filter. Its action follows the group headings on screen, folded by hand, by the
 *  keyboard shortcut or by it, and the block's own fold under the Agents title (`block`, absent where the list cannot
 *  fold), so a click always changes something; a list without groups shows no button (#6447, lib/sidebar-api.ts
 *  `agentsFoldAction`). The row around it is its tooltip's box. */
export function GroupFoldButton({ groups, onAction, block, flat }: { groups: React.RefObject<HTMLElement | null>; onAction: () => void; block?: { folded: boolean; toggle: () => void }; flat?: boolean }) {
  const [seen, setSeen] = useState({ groups: 0, open: false });
  useEffect(() => {
    const root = groups.current;
    if (!root) return;
    const read = () => {
      const shown = [...root.querySelectorAll<HTMLButtonElement>("[data-sidebar-group-heading] button[aria-expanded]")]
        .filter((button) => !button.closest("[data-sidebar-agents-controls], [inert]"));
      const open = shown.some((button) => button.getAttribute("aria-expanded") === "true");
      setSeen((s) => (s.groups === shown.length && s.open === open ? s : { groups: shown.length, open }));
    };
    read();
    const observer = new MutationObserver(read);
    observer.observe(root, { attributes: true, attributeFilter: ["aria-expanded", "inert"], childList: true, subtree: true });
    return () => observer.disconnect();
  }, [groups]);
  const action = agentsFoldAction({ blockFolded: Boolean(block?.folded), flat, groups: seen.groups, open: seen.open });
  if (!action) return null;
  const run = () => {
    if (action === "open-block") block?.toggle();
    setAgentsFolded(action === "fold-groups");
    onAction();
  };
  return <FoldAllButton label={t(FOLD_LABEL[action])} expand={action !== "fold-groups"} onClick={run} className={SESSION_LIST_STYLE.foldButton} testId="agents-fold-all" />;
}


export type RegFn = (k: string) => (el: HTMLElement | null) => void;
/** An agent row's key in the sidebar (highlight, active): sidebarActiveKey's for a session. */
export const rowKey = (s: Pick<Session, "machine_id" | "session_id">) => `s:${agentKey(s)}`;
/** Whether the open row (`activeKey`) is one of these agents': its group opens for it (useFolded). */
export const holdsRow = (sessions: readonly Session[], activeKey: string) => sessions.some((s) => rowKey(s) === activeKey);
/** A row's click: goes to `to`, unless `open` opened what the row stands for itself (true). */
export type GoFn = (to: Route, open?: () => boolean) => (e: React.MouseEvent) => void;
/** `at`: where a right click or the menu key opened it; without it (the ⋯) the row's menu toggles beside its button.
 *  A row's ⋯ lies beside its link, not in it, and gives as `anchor` its parent, the box holding both: the menu
 *  closes on a pointerdown outside its anchor, and a press on the ⋯ has to stay inside it for the click that
 *  follows to toggle. */
export type RowMenuFn = (s: Session, anchor: HTMLElement, at?: MenuAt, readSource?: () => Session | undefined) => void;

/** A filtered list can refresh independently while a menu anchored to its row is open. Each
 *  mounted identity owns its source so a removed or recycled row cannot run an old command. */
export function useRowMenuSource(s: Session) {
  const id = runtimeIdentity(s);
  const current = useMemo(() => createRef<Session>(), [id]);
  const read = useCallback(() => current.current ?? undefined, [current]);
  useLayoutEffect(() => {
    current.current = s;
    return () => { current.current = null; };
  }, [current, s]);
  useLayoutEffect(() => mountAgentRowSource(id, read), [id, read]);
  return read;
}

/** A machine's, a workspace's or a tab's menu (src/lib/node-actions.ts); `toggle`: from its ⋯, which closes it again
 *  (a row's ⋯ anchors it on the box holding the row and the ⋯, as in RowMenuFn). */
export type NodeMenuFn = (node: MenuNode, at: MenuAt, header?: string, toggle?: boolean) => void;

export const BADGE_CLASS = { attention: "bg-field text-attention", red: "bg-red-tint text-red", orange: "bg-orange-tint text-orange", green: "bg-green-tint text-green", accent: "bg-accent-tint text-accent-ink" } as const;

/** The badge of a folded page, as a dot on its icon. */
export const DOT_CLASS = { attention: "bg-attention", red: "bg-red", orange: "bg-orange", green: "bg-green", accent: "bg-accent" } as const;
