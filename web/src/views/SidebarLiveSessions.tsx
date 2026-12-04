// Thin live-sessions sidebar renderer consuming server-computed projections from
// GET /api/v1/sessions/tree?scope=live (server/internal/sessiontree/projection.go).
// Combines server-first multi-level Session Tree projections with upstream Sidebar UX:
// sticky controls, persistent fold/expand with active-child reveal (`useFolded`),
// collapse/expand all, grouping & quick filters, engaged order freeze, StatusMark / StateTally,
// CodingAgentAvatar, hover detail cards (`sidebarRowHover`), and row context menus (`AgentRowMenu`).
import { memo, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../i18n";
import { AGENT_ARCHIVES_FEATURE, appArchiveDeps, archiveAgent } from "../lib/agent-archives";
import type { AgentMutes } from "../lib/agent-groups";
import { api, errorText } from "../lib/api";
import { storedValue, storeValue } from "../lib/compatibility";
import { useAgentDetails } from "../lib/context-usage";
import { useLeftDraft } from "../lib/drafts";
import type { FoldedCounts } from "../lib/folded-counts";
import { baseName } from "../lib/format";
import { machineWithHub } from "../lib/mesh";
import { useShownManager } from "../lib/manager-choice";
import { launchDisplayEngine, type AgentLaunch } from "../lib/new-agent";
import { isPinned, NO_PINS, type AgentPins } from "../lib/pins";
import { openProjectManagerRoute, projectManagerOf, projectManagerProjectId, useProjectList } from "../lib/project-managers";
import { href, navigate } from "../lib/router";
import { draftLine } from "../lib/row-line";
import { isMuted } from "../lib/session-actions";
import type {
  SessionProjectionStatus,
  SessionTreeListCounts,
  SessionTreeListResponse,
  SessionTreeNode,
  SessionTreeView,
} from "../lib/session-tree-wire";
import { AGENTS_FOLD, agentsFoldAction, setAllFolded } from "../lib/sidebar-api";
import { useHeldOrder, useSidebarEngaged } from "../lib/sidebar-engaged";
import { markAllSeenLabel, stateCount } from "../lib/state-labels";
import { getState, onHubEvent, rememberSessionRow, useStore } from "../lib/store";
import { timeOrNaN } from "../lib/times";
import type { AgentState, Machine, Session, StatusMarkState } from "../lib/types";
import { FoldScope, useFolded } from "../lib/use-folded";
import { Collapse, cx, Menu, sidebarFoldMotion, toast, useMenu, useNow, type MenuItem } from "../ui/atoms";
import { CodingAgentAvatar } from "../ui/CodingAgentAvatar";
import { contextMenuProps } from "../ui/context-menu";
import { FoldAllButton } from "../ui/FoldAllButton";
import { Icon } from "../ui/icons";
import { SESSION_LIST_STYLE } from "../ui/list-metrics";
import { ListError } from "../ui/ListError";
import type { MenuAt } from "../ui/menu-model";
import { StateTally, StatusMark } from "../ui/StatusMark";
import { AgentRowMenu, MarkSeenDialog as MarkSeenDialogContent } from "./AgentMenus";
import { DeleteSessionDialog, RenameDialog } from "./chat/SessionDialogs";
import { lazyDialog } from "./LazyOverlay";
import { CURRENT_ROW, GroupCount, Section, SidebarGroup, type GoFn, type RegFn } from "./SidebarParts";
import { sidebarRowHover } from "./SidebarRowHover";
import { NavRow } from "./SidebarRows";
import { ShowMoreRow } from "./SidebarSection";

const DEFAULT_IDLE_CAP = 6;
const GROUPING_KEY = "persona.liveSidebarGrouping";
const FILTER_KEY = "persona.liveSidebarFilter";

const EMPTY_MACHINES: Machine[] = [];
const EMPTY_LAUNCHES: Record<string, AgentLaunch> = {};
const EMPTY_FEATURES: string[] = [];
const NO_MUTES: AgentMutes = { sessions: [], spaces: [] };

const LinkTodoDialog = memo(lazyDialog(() => import("./LinkTodoDialog").then((m) => m.LinkTodoDialog)));
const MarkSeenDialog = memo(MarkSeenDialogContent);

export type LiveSidebarGrouping = "status" | "project" | "machine";
export type LiveSidebarFilter = "all" | "needs_you" | "running" | "unread" | "trees";

function readGrouping(): LiveSidebarGrouping {
  const raw = storedValue(GROUPING_KEY);
  return raw === "project" || raw === "machine" ? raw : "status";
}

function readFilter(): LiveSidebarFilter {
  const raw = storedValue(FILTER_KEY);
  return raw === "needs_you" || raw === "running" || raw === "unread" || raw === "trees" ? raw : "all";
}

function compactAgo(iso: string | undefined, now: number): string {
  if (!iso) return "";
  const ms = timeOrNaN(iso);
  if (!Number.isFinite(ms)) return "";
  const delta = Math.max(0, now - ms);
  if (delta < 60_000) return "now";
  if (delta < 3_600_000) return `${Math.floor(delta / 60_000)}m`;
  if (delta < 86_400_000) return `${Math.floor(delta / 3_600_000)}h`;
  return `${Math.floor(delta / 86_400_000)}d`;
}

function keyOf(n: Pick<SessionTreeNode, "machine_id" | "session_id">): string {
  return `${n.machine_id}/${n.session_id}`;
}

/** Check whether any descendant matches the currently open sidebar key (local transient navigation focus). */
export function subtreeContainsKey(tv: SessionTreeView, activeKey: string): boolean {
  if (!activeKey) return false;
  for (const ch of tv.children ?? []) {
    if (`s:${keyOf(ch.node)}` === activeKey || subtreeContainsKey(ch, activeKey)) return true;
  }
  return false;
}

function treeContainsKey(tv: SessionTreeView, activeKey: string): boolean {
  return Boolean(activeKey) && (`s:${keyOf(tv.node)}` === activeKey || subtreeContainsKey(tv, activeKey));
}

function listContainsKey(trees: readonly SessionTreeView[], activeKey: string): boolean {
  return Boolean(activeKey) && trees.some((tv) => treeContainsKey(tv, activeKey));
}

/** Partition already server-ordered live roots into visible rows + optional overflow idle count. */
export function sliceVisibleSidebarRoots(
  trees: readonly SessionTreeView[],
  opts: { attentionOnly: boolean; showAllIdle: boolean; activeKey: string; idleCap?: number },
): { visibleRoots: SessionTreeView[]; hiddenIdleCount: number } {
  const filtered = opts.attentionOnly
    ? trees.filter((tv) => tv.projection?.bucket === "attention")
    : [...trees];
  if (opts.attentionOnly || opts.showAllIdle) {
    return { visibleRoots: filtered, hiddenIdleCount: 0 };
  }
  const cap = opts.idleCap ?? DEFAULT_IDLE_CAP;
  const primary: SessionTreeView[] = [];
  const idle: SessionTreeView[] = [];
  for (const tv of filtered) {
    if (tv.projection?.bucket === "idle") idle.push(tv);
    else primary.push(tv);
  }
  const keptIdle = idle.slice(0, cap);
  const keptKeys = new Set(keptIdle.map((tv) => `s:${keyOf(tv.node)}`));
  for (const extra of idle.slice(cap)) {
    const k = `s:${keyOf(extra.node)}`;
    if ((k === opts.activeKey || subtreeContainsKey(extra, opts.activeKey)) && !keptKeys.has(k)) {
      keptIdle.push(extra);
    }
  }
  return {
    visibleRoots: [...primary, ...keptIdle],
    hiddenIdleCount: Math.max(0, idle.length - keptIdle.length),
  };
}

function capIdleTrees(
  idle: readonly SessionTreeView[],
  showAllIdle: boolean,
  activeKey: string,
  idleCap = DEFAULT_IDLE_CAP,
): { visible: SessionTreeView[]; hiddenCount: number } {
  if (showAllIdle || idle.length <= idleCap) {
    return { visible: [...idle], hiddenCount: 0 };
  }
  const kept = idle.slice(0, idleCap);
  const keptKeys = new Set(kept.map((tv) => `s:${keyOf(tv.node)}`));
  for (const extra of idle.slice(idleCap)) {
    const k = `s:${keyOf(extra.node)}`;
    if ((k === activeKey || subtreeContainsKey(extra, activeKey)) && !keptKeys.has(k)) {
      kept.push(extra);
    }
  }
  return { visible: kept, hiddenCount: Math.max(0, idle.length - kept.length) };
}

function matchesQuickFilter(tv: SessionTreeView, filter: LiveSidebarFilter): boolean {
  const p = tv.projection;
  switch (filter) {
    case "all":
      return true;
    case "needs_you":
      return p?.status === "needs_you" || p?.status === "error" || Boolean(p?.needs_you) || Boolean(p?.has_error);
    case "running":
      return p?.bucket === "running" || p?.status === "working";
    case "unread":
      return p?.status === "unread" || Boolean(p?.unread);
    case "trees":
      return (tv.children?.length ?? 0) > 0 || Boolean(p?.views?.includes("trees"));
  }
}

function foldedCountsFor(trees: readonly SessionTreeView[]): FoldedCounts {
  let needs_you = 0;
  let working = 0;
  let unread = 0;
  for (const tv of trees) {
    const st = tv.projection?.status;
    if (st === "needs_you" || st === "error") needs_you++;
    else if (st === "working") working++;
    else if (st === "unread") unread++;
  }
  return { needs_you, working, bg_waiting: 0, unread };
}

interface DescendantSummary {
  total: number;
  needs_you: number;
  error: number;
  working: number;
  unread: number;
}

/** Sum server-computed `own_status` across descendants so folded parents show exact child health. */
export function summarizeDescendants(tv: SessionTreeView): DescendantSummary {
  const out: DescendantSummary = { total: 0, needs_you: 0, error: 0, working: 0, unread: 0 };
  const walk = (nodes: readonly SessionTreeView[] | undefined) => {
    if (!nodes) return;
    for (const ch of nodes) {
      out.total++;
      const st = ch.projection?.own_status ?? ch.projection?.status;
      if (st === "needs_you") out.needs_you++;
      else if (st === "error") out.error++;
      else if (st === "working") out.working++;
      else if (st === "unread") out.unread++;
      walk(ch.children);
    }
  };
  walk(tv.children);
  return out;
}

function statusToMark(st: SessionProjectionStatus | undefined): StatusMarkState {
  switch (st) {
    case "needs_you":
      return "needs_you";
    case "error":
      return "error";
    case "working":
      return "working";
    case "unread":
      return "unread";
    case "offline":
      return "offline";
    default:
      return "idle";
  }
}

function statusToAgentState(st: SessionProjectionStatus | undefined): AgentState {
  switch (st) {
    case "needs_you":
      return "needs_you";
    case "working":
      return "working";
    case "unread":
      return "unread";
    case "offline":
      return "offline";
    default:
      return "idle";
  }
}

/** Synthesize a Session object from the live store (when present) merged with the server projection. */
function resolveSessionForNode(tv: SessionTreeView): Session {
  const n = tv.node;
  const p = tv.projection;
  const st = typeof getState === "function" ? getState() : undefined;
  const sid = n.resume_handle || n.session_id;
  const live =
    st?.sessions?.[n.machine_id]?.find((s) => s.session_id === sid) ??
    st?.sessionSummaries?.find((s) => s.machine_id === n.machine_id && s.session_id === sid);
  const mark = statusToMark(p?.own_status ?? p?.status);
  const agentState = statusToAgentState(p?.own_status ?? p?.status);
  const base: Session = live ?? {
    machine_id: n.machine_id,
    session_id: sid,
    title: p?.title || n.title || n.session_id,
    cwd: p?.full_path || n.workspace.path || n.workspace.base_cwd || "",
    status: mark,
    state: agentState,
    branch: p?.branch || n.workspace.branch,
    agent: p?.agent,
    agent_label: p?.agent,
    model: p?.raw_model || p?.model,
    host: p?.host,
    updated_at: p?.sort_at || n.updated_at || n.created_at,
    last_text: p?.preview,
    activity: p?.activity,
    space_name: p?.place_label ?? p?.project_label,
    workspace_cwd: p?.full_path || n.workspace.path,
    turn_error: p?.has_error ? p?.preview : undefined,
    pending_interactions: p?.needs_you ? 1 : 0,
    todo: n.todo_id ? { id: n.todo_id, title: n.title || n.todo_id } : undefined,
  };
  if (!live) return base;
  return {
    ...live,
    title: live.title || p?.title || n.title || n.session_id,
    branch: live.branch || p?.branch || n.workspace.branch,
    cwd: live.cwd || p?.full_path || n.workspace.path || "",
    model: live.model || p?.raw_model || p?.model,
    host: live.host || p?.host,
    activity: live.activity || p?.activity,
    last_text: live.last_text || p?.preview,
  };
}

const FOLD_LABEL = {
  "open-block": "sidebar.open_all",
  "fold-groups": "sidebar.fold_all",
  "open-groups": "sidebar.open_all",
} as const;

/** Collapse-all / Expand-all control watching both group headings and nested tree disclosures. */
function LiveFoldAllButton({
  rootRef,
  blockFolded,
  onToggleBlock,
  onAction,
}: {
  rootRef: React.RefObject<HTMLElement | null>;
  blockFolded: boolean;
  onToggleBlock: () => void;
  onAction: () => void;
}) {
  const [seen, setSeen] = useState({ groups: 0, open: false });

  useEffect(() => {
    const root = rootRef.current;
    if (!root) return;
    const read = () => {
      const buttons = [
        ...root.querySelectorAll<HTMLButtonElement>(
          "[data-sidebar-group-heading] button[aria-expanded], button[data-live-tree-toggle][aria-expanded]",
        ),
      ].filter((button) => !button.closest("[data-sidebar-agents-controls], [inert]"));
      const open = buttons.some((button) => button.getAttribute("aria-expanded") === "true");
      setSeen((prev) => (prev.groups === buttons.length && prev.open === open ? prev : { groups: buttons.length, open }));
    };
    read();
    const observer = new MutationObserver(read);
    observer.observe(root, { attributes: true, attributeFilter: ["aria-expanded", "inert"], childList: true, subtree: true });
    return () => observer.disconnect();
  }, [rootRef]);

  const action = agentsFoldAction({ blockFolded, groups: seen.groups, open: seen.open });
  if (!action) return null;

  const run = () => {
    if (action === "open-block") onToggleBlock();
    setAllFolded(action === "fold-groups", AGENTS_FOLD);
    onAction();
  };

  return (
    <FoldAllButton
      label={t(FOLD_LABEL[action])}
      expand={action !== "fold-groups"}
      onClick={run}
      className={SESSION_LIST_STYLE.foldButton}
      testId="live-sessions-fold-all"
    />
  );
}

interface LiveTreeRowProps {
  tv: SessionTreeView;
  depth: number;
  grouping: LiveSidebarGrouping;
  machines: readonly Machine[];
  machineName: (id: string) => string;
  pins: AgentPins;
  mutes: AgentMutes;
  showDetails: boolean;
  engaged: boolean;
  now: number;
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
  onRowMenu: (tv: SessionTreeView, anchor: HTMLElement, at?: MenuAt) => void;
  /** Opens a project's manager conversation (starting it when needed); a project node's row has no chat of its own. */
  onOpenProject?: (projectId: string) => void;
}

/** One node in the live session tree: aligned left avatar/status column, compact single-line default
 *  (second line only for actionable signals or when Appearance details are enabled), single zero-shift
 *  inline child toggle pill, and fixed end slot where timestamp swaps in-place for the row menu button. */
const LiveTreeNode = memo(function LiveTreeNode({
  tv,
  depth,
  grouping,
  machines,
  machineName,
  pins,
  mutes,
  showDetails,
  engaged,
  now,
  reg,
  hover,
  activeKey,
  go,
  onRowMenu,
  onOpenProject,
}: LiveTreeRowProps) {
  const n = tv.node;
  const p = tv.projection;
  const k = keyOf(n);
  const rowK = `s:${k}`;
  const isActive = activeKey === rowK;
  const rawKids = tv.children ?? [];
  const kids = useHeldOrder(rawKids, (ch) => keyOf(ch.node), engaged);
  const hasKids = kids.length > 0;
  const hasActiveDescendant = hasKids && subtreeContainsKey(tv, activeKey);

  // Follow server auto_expand until the user explicitly folds/unfolds; auto-reveal active descendants via `holds`.
  const defaultFolded = !(hasKids && Boolean(p?.auto_expand));
  const [nodeFolded, toggleNodeFolded] = useFolded(`live-tree:${k}`, defaultFolded, {
    follow: true,
    holds: hasActiveDescendant,
  });
  const isExpanded = hasKids && !nodeFolded;

  const regRow = useMemo(() => reg(rowK), [reg, rowK]);
  const draft = draftLine(useLeftDraft(k));
  const rel = compactAgo(p?.sort_at || n.updated_at, now);
  // A node's conversation is its resume handle when it has one (a continuation or a leader's own conversation); a
  // project node has no chat of its own: its row opens the project's manager, as the project folder header does.
  const projectId = projectManagerProjectId(tv);
  const to = useMemo(
    () =>
      projectId
        ? ({ name: "projects" as const, id: projectId })
        : ({ name: "session" as const, mid: n.machine_id, sid: n.resume_handle || n.session_id }),
    [projectId, n.machine_id, n.resume_handle, n.session_id],
  );
  const title = p?.title || n.title || n.session_id;

  // When expanded, show this node's own status so parent vs child states are distinct; when folded, show rolled-up status.
  const shownStatus = isExpanded ? (p?.own_status ?? p?.status) : p?.status;
  const markState = statusToMark(shownStatus);
  const isUnread = shownStatus === "unread";
  const isIdle = shownStatus === "idle" || shownStatus === "offline";
  const rowPinned = isPinned(n, pins);
  const rowMuted = isMuted({ machine_id: n.machine_id, session_id: n.session_id, space_name: p?.place_label ?? p?.project_label }, mutes);

  const avatarSession = useMemo(
    () => ({
      agent: p?.agent,
      agent_label: p?.agent,
      model: p?.raw_model || p?.model,
      host: p?.host,
    }),
    [p?.agent, p?.raw_model, p?.model, p?.host],
  );
  const machineObj = useMemo(() => machines.find((m) => m.id === n.machine_id), [machines, n.machine_id]);

  const descendants = useMemo(() => (hasKids ? summarizeDescendants(tv) : null), [hasKids, tv]);

  const subMeta = useMemo(() => {
    const parts: string[] = [];
    if (p?.retrying) parts.push(t("sidebar.live_retrying"));
    else if (p?.hibernated) parts.push(t("sidebar.live_hibernated"));
    const place = p?.place_label ?? p?.project_label;
    if (place && (showDetails || grouping === "project")) parts.push(place);
    if (showDetails) {
      if (p?.branch) parts.push(p.branch);
      if (machines.length > 1 && grouping !== "machine") parts.push(machineName(n.machine_id));
      if (typeof p?.context_pct === "number" && p.context_pct >= 60) parts.push(`${p.context_pct}%`);
    }
    return parts.join(" · ");
  }, [p?.retrying, p?.hibernated, showDetails, p?.place_label, p?.project_label, p?.branch, p?.context_pct, grouping, machines.length, machineName, n.machine_id]);

  // Use the second line for live signals, the place in Project grouping, or selected details.
  const secondLine = useMemo((): { text: string; lead?: string; tone: "draft" | "error" | "attention" | "working" | "unread" | "meta" } | null => {
    if (draft) return { text: draft.text, lead: draft.lead, tone: "draft" };
    if (p?.has_error && p.preview) return { text: p.preview, tone: "error" };
    if ((shownStatus === "needs_you" || p?.needs_you) && p?.preview) return { text: p.preview, tone: "attention" };
    if (p?.activity) return { text: p.activity, tone: "working" };
    if (isUnread && p?.preview) return { text: p.preview, tone: "unread" };
    if (subMeta) return { text: subMeta, tone: "meta" };
    return null;
  }, [draft, p?.has_error, p?.preview, p?.needs_you, p?.activity, shownStatus, isUnread, subMeta]);

  const hoverProps = useMemo(
    () =>
      sidebarRowHover(() => {
        const s = resolveSessionForNode(tv);
        const detailTitle = p?.worker_name && depth > 0 ? `[${p.worker_name}] ${title}` : title;
        return {
          title: detailTitle,
          session: s,
          titleDetail: p?.worker_name && depth > 0 ? title : undefined,
          draft,
          working: markState === "working",
        };
      }),
    [tv, p?.worker_name, depth, title, draft, markState],
  );

  const handleLinkClick = useCallback(
    (event: React.MouseEvent) => {
      if (projectId && onOpenProject && !event.metaKey && !event.ctrlKey && !event.shiftKey && event.button === 0) {
        event.preventDefault();
        onOpenProject(projectId);
        return;
      }
      if (typeof rememberSessionRow === "function") {
        rememberSessionRow(resolveSessionForNode(tv));
      }
      go(to)(event);
    },
    [tv, go, to, projectId, onOpenProject],
  );

  const descendantCount = descendants?.total ?? Math.max(0, (tv.rollup.total ?? 1) - 1);
  const topChildState: StatusMarkState | null = !descendants
    ? null
    : descendants.needs_you > 0
      ? "needs_you"
      : descendants.error > 0
        ? "error"
        : descendants.working > 0
          ? "working"
          : descendants.unread > 0
            ? "unread"
            : null;
  const childBreakdownTip = useMemo(() => {
    if (!descendants) return "";
    const head = t("sidebar.live_children_badge", { count: descendantCount });
    const parts: string[] = [];
    if (descendants.needs_you > 0) parts.push(`${t("sidebar.live_status_needs_you")} ${descendants.needs_you}`);
    if (descendants.working > 0) parts.push(`${t("sidebar.live_status_working")} ${descendants.working}`);
    if (descendants.unread > 0) parts.push(`${t("sidebar.live_status_unread")} ${descendants.unread}`);
    const detail = parts.length > 0 ? `${head} · ${parts.join(" · ")}` : head;
    return `${detail} (${isExpanded ? t("sidebar.live_collapse_children") : t("sidebar.live_expand_children")})`;
  }, [descendants, descendantCount, isExpanded]);

  return (
    <div data-live-tree-node={k}>
      <div
        ref={regRow}
        onMouseEnter={() => hover(rowK)}
        onMouseLeave={() => hover(null)}
        className={cx(
          "group/row relative z-10 flex min-w-0 items-start rounded-[7px] transition-colors",
          isActive && CURRENT_ROW,
        )}
      >
        <a
          href={href(to)}
          onClick={handleLinkClick}
          {...contextMenuProps((at, el) => onRowMenu(tv, el.closest(".group\\/row") as HTMLElement ?? el, at))}
          {...hoverProps}
          onFocus={() => hover(rowK)}
          onBlur={() => hover(null)}
          aria-current={isActive ? "page" : undefined}
          className="relative flex min-w-0 flex-1 items-start gap-2 rounded-[7px] py-1.5 pl-2 pr-1 sidebar-row transition-transform duration-150 active:scale-[0.98] [@media(pointer:coarse)]:min-h-11"
        >
          <span className="mt-[1px] flex shrink-0 items-center gap-1.5">
            <CodingAgentAvatar session={avatarSession} size={16} markSize={15} ring="canvas" machine={machineObj} decorative />
            <span className="flex size-3.5 shrink-0 items-center justify-center">
              <StatusMark state={markState} size="md" />
            </span>
          </span>

          <span className="flex min-w-0 flex-1 flex-col">
            <span className="flex min-w-0 items-center gap-1">
              {p?.worker_name && depth > 0 && (
                <span className="max-w-[76px] shrink-0 truncate rounded bg-field px-1 py-px font-mono text-[10px] text-ink-2">
                  {p.worker_name}
                </span>
              )}
              <span
                className={cx(
                  "min-w-0 flex-1 truncate text-[13px] leading-[18px]",
                  isActive
                    ? "font-medium text-ink"
                    : isUnread
                      ? "font-medium text-ink"
                      : isIdle
                        ? "text-ink-2"
                        : "text-ink",
                )}
              >
                {title}
              </span>
              {depth > 0 && rowPinned && (
                <span title={t("sidebar.pinned")} className="shrink-0 text-accent">
                  <Icon name="pin" size={10} stroke={2.2} />
                </span>
              )}
              {rowMuted && (
                <span title={t("sidebar.muted")} className="shrink-0 text-ink-3">
                  <Icon name="bellOff" size={10} stroke={2.2} />
                </span>
              )}
            </span>

            {secondLine && (
              <span
                data-row-line
                className={cx(
                  "truncate text-[11.5px] leading-4",
                  secondLine.tone === "error"
                    ? "text-red/90"
                    : secondLine.tone === "attention"
                      ? "text-attention"
                      : secondLine.tone === "working"
                        ? "text-green"
                        : secondLine.tone === "unread"
                          ? "text-ink-2"
                          : "text-ink-3",
                )}
              >
                {secondLine.lead && (
                  <span className="font-medium text-attention">{secondLine.lead}</span>
                )}
                {secondLine.text}
              </span>
            )}
          </span>
        </a>

        {/* Fixed trailing rail: child expand/collapse pill never shifts when timestamp swaps to ⋯ on hover. */}
        <div className="relative z-20 flex shrink-0 items-center gap-0.5 self-start pt-[5px] pr-1 [@media(pointer:coarse)]:pt-1.5">
          {hasKids && (
            <button
              type="button"
              data-live-tree-toggle
              aria-expanded={isExpanded}
              aria-label={t("sidebar.live_dispatched_children", { count: descendantCount })}
              title={childBreakdownTip}
              onClick={(e) => {
                e.stopPropagation();
                toggleNodeFolded();
                hover(null);
              }}
              className={cx(
                "touch-hit inline-flex h-5 shrink-0 items-center gap-1 rounded-[5px] px-1.5 font-mono text-[10.5px] leading-none tabular-nums transition-colors [@media(pointer:coarse)]:h-8 [@media(pointer:coarse)]:px-2",
                !isExpanded && (topChildState === "needs_you" || topChildState === "error")
                  ? "bg-field text-attention hover:bg-hover-2"
                  : isExpanded
                    ? "text-ink-2 hover:bg-hover-2 hover:text-ink"
                    : "bg-field/70 text-ink-3 hover:bg-hover-2 hover:text-ink",
              )}
            >
              {!isExpanded && topChildState && <StatusMark state={topChildState} size="sm" label={false} />}
              <Icon
                name="chevron"
                size={9}
                stroke={2.4}
                className="shrink-0 opacity-75 transition-transform"
                style={{ ...sidebarFoldMotion(isExpanded), transform: isExpanded ? "none" : "rotate(-90deg)" }}
              />
              <span>{descendantCount}</span>
            </button>
          )}

          <div className="relative flex h-5 w-6 shrink-0 items-center justify-end [@media(hover:none)]:h-8 [@media(hover:none)]:w-8">
            {rel && (
              <span
                className={cx(
                  "pointer-events-none font-mono text-[10px] tabular-nums text-ink-3/80",
                  isActive ? "invisible" : "group-hover/row:invisible group-focus-within/row:invisible [@media(hover:none)]:invisible",
                )}
              >
                {rel}
              </span>
            )}
            <button
              type="button"
              data-live-row-menu
              aria-label={t("sidebar.agent_actions")}
              aria-haspopup="menu"
              title={t("sidebar.more")}
              tabIndex={-1}
              onClick={(e) => {
                e.stopPropagation();
                const box = e.currentTarget.closest(".group\\/row") as HTMLElement | null;
                onRowMenu(tv, box ?? e.currentTarget);
              }}
              className={cx(
                "absolute inset-0 items-center justify-center rounded-[5px] text-ink-3 hover:text-ink [@media(hover:none)]:flex",
                isActive ? "flex hover:bg-hover" : "hidden group-hover/row:flex group-focus-within/row:flex hover:bg-hover-2",
              )}
            >
              <Icon name="more" size={14} />
            </button>
          </div>
        </div>
      </div>

      {hasKids && (
        <Collapse open={isExpanded} sidebarFold>
          <div
            data-live-tree-children={k}
            className={cx("mt-px flex flex-col gap-px border-l border-line", depth >= 3 ? "ml-[11px] pl-1" : "ml-[15px] pl-1.5")}
            inert={!isExpanded || undefined}
          >
            {kids.map((ch) => (
              <LiveTreeNode
                key={keyOf(ch.node)}
                tv={ch}
                depth={depth + 1}
                grouping={grouping}
                machines={machines}
                machineName={machineName}
                pins={pins}
                mutes={mutes}
                showDetails={showDetails}
                engaged={engaged}
                now={now}
                reg={reg}
                hover={hover}
                activeKey={activeKey}
                go={go}
                onRowMenu={onRowMenu}
                onOpenProject={onOpenProject}
              />
            ))}
          </div>
        </Collapse>
      )}
    </div>
  );
});

const LiveGroupSection = memo(function LiveGroupSection({
  foldKey,
  defaultFolded,
  first,
  trees,
  title,
  activeKey,
  showIdleCap,
  showAllIdle,
  onToggleShowAllIdle,
  renderTree,
}: {
  foldKey: string;
  defaultFolded: boolean;
  first?: boolean;
  trees: readonly SessionTreeView[];
  title: ReactNode;
  activeKey: string;
  showIdleCap?: boolean;
  showAllIdle?: boolean;
  onToggleShowAllIdle?: () => void;
  renderTree: (tv: SessionTreeView) => ReactNode;
}) {
  const holds = listContainsKey(trees, activeKey);
  const [folded, toggle] = useFolded(foldKey, defaultFolded, { follow: true, holds });
  const tally = useMemo(() => foldedCountsFor(trees), [trees]);
  const capped = showIdleCap
    ? capIdleTrees(trees, Boolean(showAllIdle), activeKey)
    : { visible: trees, hiddenCount: 0 };

  return (
    <Section
      first={first}
      title={title}
      folded={folded}
      onToggle={toggle}
      right={
        <span className="flex shrink-0 items-center gap-1.5">
          {folded && <StateTally counts={tally} />}
          <GroupCount n={trees.length} label={t("sidebar.agent_count", { count: trees.length })} />
        </span>
      }
    >
      <div className="flex flex-col gap-px">
        {capped.visible.map(renderTree)}
        {showIdleCap && capped.hiddenCount > 0 && onToggleShowAllIdle && (
          <ShowMoreRow
            label={t("sidebar.live_show_more_idle", { count: capped.hiddenCount })}
            onClick={onToggleShowAllIdle}
          />
        )}
        {showIdleCap && showAllIdle && trees.length > DEFAULT_IDLE_CAP && onToggleShowAllIdle && (
          <ShowMoreRow label={t("sidebar.live_collapse_idle")} onClick={onToggleShowAllIdle} />
        )}
      </div>
    </Section>
  );
});

/** A project in By project: the folder heading IS the project's manager conversation (the project node of the tree).
 *  Its name opens that conversation, the chevron beside it folds the folder, and the heading carries the manager's own
 *  state; the rows under it are only the project's other sessions, never the manager again. */
const ProjectFolderSection = memo(function ProjectFolderSection({
  projectId,
  label,
  manager,
  managerKey,
  first,
  trees,
  activeKey,
  renderTree,
  onOpen,
}: {
  projectId: string;
  label: string;
  /** The project's own tree node, when the live tree lists it. */
  manager?: SessionTreeView;
  /** The manager conversation's sidebar key (`j:<id>`), when the project list names it. */
  managerKey?: string;
  first?: boolean;
  trees: readonly SessionTreeView[];
  activeKey: string;
  renderTree: (tv: SessionTreeView) => ReactNode;
  onOpen: (projectId: string) => void;
}) {
  const managerOpen = Boolean(managerKey) && activeKey === managerKey;
  const holds = listContainsKey(trees, activeKey);
  const [folded, toggle] = useFolded(`live-project:${projectId}`, false, { follow: true, holds });
  const tally = useMemo(() => foldedCountsFor(trees), [trees]);
  const p = manager?.projection;
  const own = p?.own_status ?? p?.status;
  const state = manager ? statusToMark(own) : null;
  const hint = p?.retrying ? t("sidebar.live_retrying") : p?.hibernated ? t("sidebar.live_hibernated") : "";
  const name = label || projectId;
  const foldLabel = folded ? t("sidebar.live_project_expand", { name }) : t("sidebar.live_project_collapse", { name });
  return (
    <SidebarGroup
      className={first ? "mt-1" : "mt-3"}
      heading={
        <div data-project-folder={projectId} data-manager-state={own} className="group/sec relative flex select-none items-center gap-1 px-2 pb-1">
          <button
            type="button"
            data-project-folder-toggle
            aria-expanded={!folded}
            aria-label={foldLabel}
            title={foldLabel}
            onClick={toggle}
            className="touch-hit relative z-10 -ml-1 flex size-4 shrink-0 items-center justify-center rounded-chip text-ink-3 hover:bg-hover hover:text-ink-2 [@media(pointer:coarse)]:w-7"
          >
            <Icon name="chevron" size={10} stroke={2.4} className="transition-transform" style={{ ...sidebarFoldMotion(!folded), transform: folded ? "rotate(-90deg)" : "none" }} />
          </button>
          <button
            type="button"
            data-project-folder-open
            aria-label={t("sidebar.live_project_open_manager", { name })}
            aria-current={managerOpen ? "page" : undefined}
            onClick={() => onOpen(projectId)}
            className={cx(
              "touch-hit relative z-10 flex min-w-0 flex-1 items-center gap-1.5 whitespace-nowrap rounded-[5px] text-left text-[11px] font-semibold hover:text-ink",
              managerOpen ? "text-ink" : state === "unread" ? "text-ink-2" : "text-ink-3",
            )}
          >
            <Icon name="folder" size={11} stroke={2} className="shrink-0" />
            <span className="min-w-0 truncate">{name}</span>
            {state && state !== "idle" && <StatusMark state={state} size="sm" />}
            {hint && <span data-project-folder-hint className="shrink-0 font-normal text-ink-3">{hint}</span>}
          </button>
          <span className="flex shrink-0 items-center gap-1.5">
            {folded && <StateTally counts={tally} />}
            <GroupCount n={trees.length} label={t("sidebar.agent_count", { count: trees.length })} />
          </span>
        </div>
      }
    >
      <Collapse open={!folded} sidebarFold unclipped>
        <div className="flex flex-col gap-px" inert={folded || undefined}>
          {trees.map(renderTree)}
        </div>
      </Collapse>
    </SidebarGroup>
  );
});

interface Props {
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
  onNewAgent: () => void;
  onNavigate?: () => void;
  notices?: ReactNode;
}

export const SidebarLiveSessions = memo(function SidebarLiveSessions({
  reg,
  hover,
  activeKey,
  go,
  onNewAgent,
  onNavigate,
  notices,
}: Props) {
  const machines = useStore((s) => s.machines ?? EMPTY_MACHINES);
  const allLaunches = useStore((s) => s.launches ?? EMPTY_LAUNCHES);
  const pins = useStore((s) => s.pins ?? NO_PINS);
  const mutes = useStore((s) => s.mutes ?? NO_MUTES);
  const features = useStore((s) => s.features ?? EMPTY_FEATURES);
  const archives = features.includes(AGENT_ARCHIVES_FEATURE);
  const showDetails = useAgentDetails();
  const launches = useMemo(
    () => Object.values(allLaunches).filter((launch) => launch.phase !== "ready"),
    [allLaunches],
  );

  const containerRef = useRef<HTMLDivElement>(null);
  const engaged = useSidebarEngaged(containerRef);
  const [blockFolded, toggleBlockFolded] = useFolded("sidebar-live-sessions", false, { all: false });
  const [launchesFolded, toggleLaunches] = useFolded("agents-launching", false, {
    holds: launches.some((l) => activeKey === `s:${l.machineId}/${l.id}`),
    scope: AGENTS_FOLD,
  });

  const [grouping, setGroupingState] = useState<LiveSidebarGrouping>(readGrouping);
  const [filter, setFilterState] = useState<LiveSidebarFilter>(readFilter);
  const [showAllIdle, setShowAllIdle] = useState(false);

  const [trees, setTrees] = useState<SessionTreeView[]>([]);
  const [counts, setCounts] = useState<SessionTreeListCounts | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [archivedKeys, setArchivedKeys] = useState<ReadonlySet<string>>(() => new Set());

  const listMenu = useMenu();
  const [rowMenu, setRowMenu] = useState<{ s: Session; anchor: HTMLElement; at?: MenuAt } | null>(null);
  const [renaming, setRenaming] = useState<Session | null>(null);
  const [deleting, setDeleting] = useState<Session | null>(null);
  const [linkTarget, setLinkTarget] = useState<Session | undefined>(undefined);
  const [confirmSeen, setConfirmSeen] = useState<Session[] | null>(null);

  const inflight = useRef(false);
  const pending = useRef(false);

  const loadLiveTrees = useCallback(() => {
    if (inflight.current) {
      pending.current = true;
      return;
    }
    inflight.current = true;
    void api<SessionTreeListResponse>("/sessions/tree?scope=live&limit=200")
      .then((res) => {
        setTrees(Array.isArray(res?.trees) ? res.trees : []);
        if (res?.counts) setCounts(res.counts);
        setArchivedKeys((prev) => (prev.size > 0 ? new Set() : prev));
        setLoadError(null);
        setLoaded(true);
      })
      .catch((err) => {
        setLoadError(errorText(err));
        setLoaded(true);
      })
      .finally(() => {
        inflight.current = false;
        if (pending.current) {
          pending.current = false;
          loadLiveTrees();
        }
      });
  }, []);

  useEffect(() => {
    loadLiveTrees();
    let timer: ReturnType<typeof setTimeout> | null = null;
    const schedule = () => {
      if (timer) clearTimeout(timer);
      timer = setTimeout(loadLiveTrees, 350);
    };
    const offs = [
      onHubEvent("session_tree", schedule),
      onHubEvent("sessions_list", schedule),
      onHubEvent("sessions", schedule),
      onHubEvent("sessions_delta", schedule),
      onHubEvent("hello", schedule),
    ];
    return () => {
      if (timer) clearTimeout(timer);
      for (const off of offs) off();
    };
  }, [loadLiveTrees]);

  const now = useNow(60_000, trees.length > 0);
  const visibleTrees = useMemo(
    () => (archivedKeys.size === 0 ? trees : trees.filter((tv) => !archivedKeys.has(keyOf(tv.node)))),
    [trees, archivedKeys],
  );
  const orderedTrees = useHeldOrder(visibleTrees, (tv) => keyOf(tv.node), engaged);

  const machineName = useMemo(() => {
    const map = new Map<string, string>();
    for (const m of machines) map.set(m.id, machineWithHub(m.id, machines) || m.name || m.id);
    return (id: string) => map.get(id) || id;
  }, [machines]);

  const chooseGrouping = useCallback(
    (g: LiveSidebarGrouping) => {
      storeValue(GROUPING_KEY, g);
      setGroupingState(g);
      hover(null);
    },
    [hover],
  );

  const chooseFilter = useCallback(
    (f: LiveSidebarFilter) => {
      storeValue(FILTER_KEY, f);
      setFilterState(f);
      hover(null);
    },
    [hover],
  );

  const filterCounts = useMemo(() => {
    let needs_you = 0;
    let running = 0;
    let unread = 0;
    let treeCount = 0;
    for (const tv of orderedTrees) {
      if (matchesQuickFilter(tv, "needs_you")) needs_you++;
      if (matchesQuickFilter(tv, "running")) running++;
      if (matchesQuickFilter(tv, "unread")) unread++;
      if (matchesQuickFilter(tv, "trees")) treeCount++;
    }
    return { needs_you, running, unread, trees: treeCount };
  }, [orderedTrees]);

  const visibleFilterChips = useMemo(() => {
    const items: Array<{ key: LiveSidebarFilter; label: string; count?: number; state?: StatusMarkState; icon?: "workflow" }> = [
      { key: "all", label: t("sidebar.live_filter_all_chip") },
    ];
    if (filterCounts.needs_you > 0 || filter === "needs_you") {
      items.push({ key: "needs_you", label: t("sidebar.live_status_needs_you"), count: filterCounts.needs_you, state: "needs_you" });
    }
    if (filterCounts.running > 0 || filter === "running") {
      items.push({ key: "running", label: t("sidebar.live_status_working"), count: filterCounts.running, state: "working" });
    }
    if (filterCounts.unread > 0 || filter === "unread") {
      items.push({ key: "unread", label: t("sidebar.live_status_unread"), count: filterCounts.unread, state: "unread" });
    }
    if (filterCounts.trees > 0 || filter === "trees") {
      items.push({ key: "trees", label: t("sidebar.live_filter_trees"), count: filterCounts.trees, icon: "workflow" });
    }
    return items;
  }, [filterCounts, filter]);

  const filteredTrees = useMemo(
    () => (filter === "all" ? orderedTrees : orderedTrees.filter((tv) => matchesQuickFilter(tv, filter))),
    [orderedTrees, filter],
  );

  // Pinned roots lift to their own Pinned section (newest pin first), matching upstream Sidebar.tsx.
  const { pinnedTrees, unpinnedTrees } = useMemo(() => {
    if (!pins.sessions.length) return { pinnedTrees: [] as SessionTreeView[], unpinnedTrees: filteredTrees };
    const order = new Map(pins.sessions.map((k, i) => [k, i]));
    const pinned: SessionTreeView[] = [];
    const rest: SessionTreeView[] = [];
    for (const tv of filteredTrees) {
      if (order.has(keyOf(tv.node))) pinned.push(tv);
      else rest.push(tv);
    }
    pinned.sort((a, b) => (order.get(keyOf(a.node)) ?? 0) - (order.get(keyOf(b.node)) ?? 0));
    return { pinnedTrees: pinned, unpinnedTrees: rest };
  }, [filteredTrees, pins.sessions]);

  const [pinnedFolded, togglePinned] = useFolded("agents-pinned", false, {
    holds: listContainsKey(pinnedTrees, activeKey),
    scope: AGENTS_FOLD,
  });

  const unreadSessions = useMemo(
    () => (filter === "unread" ? filteredTrees.map((tv) => resolveSessionForNode(tv)) : []),
    [filter, filteredTrees],
  );

  const statusBuckets = useMemo(() => {
    const attention: SessionTreeView[] = [];
    const running: SessionTreeView[] = [];
    const idle: SessionTreeView[] = [];
    for (const tv of unpinnedTrees) {
      const b = tv.projection?.bucket;
      if (b === "attention") attention.push(tv);
      else if (b === "running") running.push(tv);
      else idle.push(tv);
    }
    return { attention, running, idle };
  }, [unpinnedTrees]);

  // By project: a project's own node is its manager, so it becomes the folder's heading and its children the folder's
  // rows, beside the project's other filed roots (lib/project-managers.ts decides which node that is).
  const projectGroups = useMemo(() => {
    if (grouping !== "project") return [];
    type Group = { key: string; label: string; manager?: SessionTreeView; trees: SessionTreeView[]; other: boolean };
    const map = new Map<string, Group>();
    const other: SessionTreeView[] = [];
    const groupOf = (id: string, name: string | undefined) => {
      let g = map.get(id);
      if (!g) map.set(id, (g = { key: id, label: name ?? "", trees: [], other: false }));
      else if (!g.label && name) g.label = name;
      return g;
    };
    for (const tv of unpinnedTrees) {
      const { project_id: id, project_name: name } = tv.projection ?? {};
      if (!id) {
        other.push(tv);
        continue;
      }
      const g = groupOf(id, name);
      if (projectManagerProjectId(tv) === id && !g.manager) {
        g.manager = tv;
        const kids = tv.children ?? [];
        g.trees.push(...(filter === "all" ? kids : kids.filter((ch) => matchesQuickFilter(ch, filter))));
      } else {
        g.trees.push(tv);
      }
    }
    const list: Group[] = [...map.values()];
    if (other.length > 0) {
      list.push({ key: "", label: t("lib-todo-tree.unsorted"), trees: other, other: true });
    }
    return list;
  }, [grouping, unpinnedTrees, filter]);

  // Project nodes can show in any grouping; read the project list only when one is on screen.
  const hasProjectNode = useMemo(() => {
    const walk = (tv: SessionTreeView): boolean => tv.node.kind === "project" || (tv.children ?? []).some(walk);
    return filteredTrees.some(walk);
  }, [filteredTrees]);
  const projects = useProjectList(grouping === "project" || hasProjectNode);
  const shownManager = useShownManager();
  const managerKeyOf = useCallback(
    (projectId: string) => {
      const m = projectManagerOf(projects, projectId);
      const id = m?.direction_id || m?.session_id;
      return id ? `j:${id}` : undefined;
    },
    [projects],
  );
  const opening = useRef(new Set<string>());
  const openProjectManager = useCallback(
    (projectId: string) => {
      if (opening.current.has(projectId)) return;
      opening.current.add(projectId);
      hover(null);
      void openProjectManagerRoute(projectId, projectManagerOf(projects, projectId), shownManager)
        .then((route) => {
          if (!route) return;
          navigate(route);
          onNavigate?.();
        })
        .catch((err) => toast(errorText(err), "error"))
        .finally(() => opening.current.delete(projectId));
    },
    [projects, shownManager, hover, onNavigate],
  );

  const machineGroups = useMemo(() => {
    if (grouping !== "machine") return [];
    const map = new Map<string, SessionTreeView[]>();
    for (const tv of unpinnedTrees) {
      const mid = tv.node.machine_id;
      const list = map.get(mid);
      if (list) list.push(tv);
      else map.set(mid, [tv]);
    }
    return [...map.entries()].map(([id, list]) => ({
      id,
      name: machineName(id),
      online: machines.find((m) => m.id === id)?.online !== false,
      trees: list,
    }));
  }, [grouping, unpinnedTrees, machines, machineName]);

  const blockTally = useMemo(() => {
    const fromTrees = foldedCountsFor(orderedTrees);
    if (fromTrees.needs_you || fromTrees.working || fromTrees.unread) return fromTrees;
    if (!counts) return fromTrees;
    return {
      needs_you: counts.needs_you ?? 0,
      working: counts.running ?? 0,
      bg_waiting: 0,
      unread: counts.unread ?? 0,
    };
  }, [orderedTrees, counts]);

  const totalCount = counts?.total ?? trees.length;

  const openWorkbench = useCallback(() => {
    navigate({ name: "module", module: "session-tree", base: "session-tree", path: [] });
    onNavigate?.();
  }, [onNavigate]);

  const openTreeBoard = useCallback(
    (n: Pick<SessionTreeNode, "machine_id" | "session_id">) => {
      const seg = `${encodeURIComponent(n.machine_id)}~${encodeURIComponent(n.session_id)}`;
      navigate({ name: "module", module: "session-tree", base: "session-tree", path: [seg] });
      onNavigate?.();
    },
    [onNavigate],
  );

  const onRowMenu = useCallback((tv: SessionTreeView, anchor: HTMLElement, at?: MenuAt) => {
    const s = resolveSessionForNode(tv);
    setRowMenu((prev) => (!at && prev?.anchor === anchor ? null : { s, anchor, at }));
  }, []);

  const handleArchive = useCallback(
    async (s: Session) => {
      const k = keyOf(s);
      setArchivedKeys((prev) => new Set(prev).add(k));
      const ok = await archiveAgent(s, false, appArchiveDeps);
      if (!ok) {
        setArchivedKeys((prev) => {
          const next = new Set(prev);
          next.delete(k);
          return next;
        });
      }
      loadLiveTrees();
    },
    [loadLiveTrees],
  );

  const listItems = useMemo<MenuItem[]>(
    () => [
      {
        key: "workbench",
        label: t("sidebar.live_open_workbench"),
        icon: "workflow",
        onSelect: () => {
          openWorkbench();
          hover(null);
        },
      },
      ...(archives
        ? [
            {
              key: "archived",
              label: t("agentmenus.archived_agents"),
              icon: "archive" as const,
              divider: true,
              onSelect: () => {
                navigate({ name: "agent-archives" });
                onNavigate?.();
                hover(null);
              },
            },
          ]
        : []),
    ],
    [archives, openWorkbench, onNavigate, hover],
  );

  const renderTree = useCallback(
    (tv: SessionTreeView) => (
      <LiveTreeNode
        key={keyOf(tv.node)}
        tv={tv}
        depth={0}
        grouping={grouping}
        machines={machines}
        machineName={machineName}
        pins={pins}
        mutes={mutes}
        showDetails={showDetails}
        engaged={engaged}
        now={now}
        reg={reg}
        hover={hover}
        activeKey={activeKey}
        go={go}
        onRowMenu={onRowMenu}
        onOpenProject={openProjectManager}
      />
    ),
    [grouping, machines, machineName, pins, mutes, showDetails, engaged, now, reg, hover, activeKey, go, onRowMenu, openProjectManager],
  );

  const groupings: ReadonlyArray<{ key: LiveSidebarGrouping; label: string }> = [
    { key: "status", label: t("sidebar.live_group_status") },
    { key: "project", label: t("sidebar.live_group_project") },
    { key: "machine", label: t("sidebar.live_group_machine") },
  ];

  const singleStatusFlat = grouping === "status" && (filter === "needs_you" || filter === "running" || filter === "unread");

  return (
    <div data-sidebar-live-sessions ref={containerRef}>
      <SidebarGroup
        className="mt-3"
        heading={
          <div data-sidebar-agents-controls className="pb-1">
            <div className="group/sec relative flex sidebar-heading select-none items-center gap-1 px-2 [@media(pointer:coarse)]:pr-0">
              <button
                type="button"
                aria-expanded={!blockFolded}
                onClick={toggleBlockFolded}
                className="touch-hit relative z-10 flex min-w-0 flex-1 items-center gap-1 whitespace-nowrap text-left text-[11px] font-semibold text-ink-3 hover:text-ink-2"
              >
                <span className="min-w-0 truncate">{t("sidebar.live_sessions_heading")}</span>
                <Icon
                  name="chevron"
                  size={10}
                  stroke={2.4}
                  className="shrink-0 transition-transform"
                  style={{ ...sidebarFoldMotion(!blockFolded), transform: blockFolded ? "rotate(-90deg)" : "none" }}
                />
              </button>
              {blockFolded && <StateTally counts={blockTally} />}
              <LiveFoldAllButton
                rootRef={containerRef}
                blockFolded={blockFolded}
                onToggleBlock={toggleBlockFolded}
                onAction={() => hover(null)}
              />
              {listItems.length > 0 && (
                <button
                  type="button"
                  data-testid="live-sessions-list-menu"
                  title={t("sidebar.list_menu")}
                  aria-label={t("sidebar.list_menu")}
                  aria-haspopup="menu"
                  aria-expanded={Boolean(listMenu.anchor)}
                  onClick={listMenu.open}
                  className={cx(
                    "touch-hit relative z-10 flex size-5 shrink-0 items-center justify-center rounded-[5px] text-ink-3 hover:bg-hover hover:text-ink-2 [@media(pointer:coarse)]:size-11",
                    listMenu.anchor && "bg-hover",
                  )}
                >
                  <Icon name="more" size={12} stroke={2} />
                </button>
              )}
              <button
                type="button"
                onClick={onNewAgent}
                title={t("sidebar.live_new_agent")}
                aria-label={t("sidebar.live_new_agent")}
                className="touch-hit relative z-10 flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink [@media(pointer:coarse)]:size-11"
              >
                <Icon name="plus" size={13} stroke={2.1} />
              </button>
            </div>

            <Collapse open={!blockFolded} sidebarFold>
              <div inert={blockFolded || undefined}>
                <div
                  role="radiogroup"
                  aria-label={t("sidebar.grouping_header")}
                  className="mt-1 mx-0.5 flex gap-0.5 rounded-full bg-inset p-0.5 shadow-hairline"
                >
                  {groupings.map((g) => {
                    const on = g.key === grouping;
                    return (
                      <button
                        key={g.key}
                        type="button"
                        role="radio"
                        aria-checked={on}
                        onClick={() => chooseGrouping(g.key)}
                        className={cx(
                          "touch-hit relative z-10 flex h-5.5 min-w-0 flex-auto items-center justify-center whitespace-nowrap rounded-full px-1.5 text-[11px] transition-[background-color,color,box-shadow] duration-150",
                          on ? "bg-surface font-medium text-ink shadow-btn" : "text-ink-2 hover:bg-hover hover:text-ink",
                        )}
                      >
                        <span className="truncate">{g.label}</span>
                      </button>
                    );
                  })}
                </div>

                {visibleFilterChips.length > 1 && (
                  <div
                    role="radiogroup"
                    aria-label={t("sidebar.quick_filters")}
                    className="mt-1 flex flex-wrap gap-0.5 px-0.5"
                  >
                    {visibleFilterChips.map((chip) => {
                      const on = chip.key === filter;
                      return (
                        <button
                          key={chip.key}
                          type="button"
                          role="radio"
                          aria-checked={on}
                          aria-label={chip.count === undefined ? chip.label : `${chip.label} ${chip.count}`}
                          onClick={() => chooseFilter(chip.key)}
                          className={cx(
                            "touch-hit relative z-10 flex h-5.5 items-center gap-1 whitespace-nowrap rounded-full px-1.5 text-[11px] transition-[background-color,color,box-shadow] duration-150",
                            on ? "bg-surface font-medium text-ink shadow-btn" : "text-ink-2 hover:bg-hover hover:text-ink",
                          )}
                        >
                          {chip.state && <StatusMark state={chip.state} size="sm" label={false} />}
                          {chip.icon && <Icon name={chip.icon} size={10} stroke={2} className="shrink-0 text-ink-3" />}
                          <span>{chip.label}</span>
                          {chip.count !== undefined && (
                            <span className={cx("tabular-nums", on ? "text-ink-2" : "text-ink-3")}>{chip.count}</span>
                          )}
                        </button>
                      );
                    })}
                  </div>
                )}
              </div>
            </Collapse>
          </div>
        }
      >
        {listMenu.anchor && <Menu anchor={listMenu.anchor} onClose={listMenu.close} align="right" items={listItems} />}
        <FoldScope.Provider value={AGENTS_FOLD}>
          <Collapse open={!blockFolded} sidebarFold unclipped>
            <div className="space-y-px" inert={blockFolded || undefined}>
              {!blockFolded && notices}

              {unreadSessions.length > 0 && (
                <button
                  type="button"
                  onClick={() => setConfirmSeen(unreadSessions)}
                  className="relative z-10 mt-1 flex w-full items-center gap-2 rounded-[7px] px-2 sidebar-row text-left transition-[background-color,transform] duration-100 hover:bg-hover active:scale-[0.98] [@media(pointer:coarse)]:min-h-11"
                >
                  <span className="flex size-3.5 shrink-0 items-center justify-center text-green">
                    <Icon name="check" size={13} stroke={2.4} />
                  </span>
                  <span className="min-w-0 flex-1 truncate text-[13px] text-ink">{markAllSeenLabel()}</span>
                  <span className="shrink-0 whitespace-nowrap text-[11px] text-ink-3 tabular-nums">
                    {stateCount("unread", unreadSessions.length)}
                  </span>
                </button>
              )}

              {pinnedTrees.length > 0 && (
                <Section
                  first
                  title={
                    <span className="flex items-center gap-1">
                      <Icon name="pin" size={10} stroke={2.2} />
                      {t("sidebar.pinned_section")}
                    </span>
                  }
                  folded={pinnedFolded}
                  onToggle={togglePinned}
                  right={
                    <span className="flex shrink-0 items-center gap-1.5">
                      {pinnedFolded && <StateTally counts={foldedCountsFor(pinnedTrees)} />}
                      <GroupCount n={pinnedTrees.length} label={t("sidebar.agent_count", { count: pinnedTrees.length })} />
                    </span>
                  }
                >
                  <div data-live-pinned-section className="flex flex-col gap-px">
                    {pinnedTrees.map(renderTree)}
                  </div>
                </Section>
              )}

              {launches.length > 0 && (
                <Section
                  title={t("sidebar.launching")}
                  folded={launchesFolded}
                  onToggle={toggleLaunches}
                  right={<GroupCount n={launches.length} label={t("sidebar.launching_count", { count: launches.length })} />}
                >
                  {launches.map((launch) => (
                    <NavRow
                      key={launch.id}
                      k={`s:${launch.machineId}/${launch.id}`}
                      reg={reg}
                      hover={hover}
                      active={activeKey === `s:${launch.machineId}/${launch.id}`}
                      to={{ name: "session", mid: launch.machineId, sid: launch.id }}
                      go={go}
                      icon={launch.phase === "failed" ? "retry" : "agent"}
                      agent={launch.phase === "failed" ? undefined : launchDisplayEngine(launch)}
                      label={launch.text || baseName(launch.cwd) || t("sidebar.launch_untitled")}
                      hint={launch.phase === "failed" ? t("sidebar.launch_failed") : t("sidebar.launch_background")}
                    />
                  ))}
                </Section>
              )}

              {!loaded && orderedTrees.length === 0 ? (
                <p role="status" className="px-2 py-1.5 text-[12px] text-ink-3">
                  {t("sidebar.loading")}
                </p>
              ) : loadError && orderedTrees.length === 0 ? (
                <ListError text={t("sidebar.agents_read_failed", { error: loadError })} onRetry={loadLiveTrees} />
              ) : filteredTrees.length === 0 ? (
                filter !== "all" ? (
                  <div className="mt-1 flex items-center gap-2 px-2 py-1.5 text-[12px] text-ink-3">
                    <span className="min-w-0 flex-1 truncate">{t("sidebar.no_match")}</span>
                    <button
                      type="button"
                      onClick={() => chooseFilter("all")}
                      className="touch-hit relative z-10 shrink-0 whitespace-nowrap rounded-control px-1.5 py-0.5 text-[12px] font-medium text-accent-ink hover:bg-hover"
                    >
                      {t("sidebar.show_all")}
                    </button>
                  </div>
                ) : (
                  <div className="px-2 py-1.5 text-[12px] text-ink-3">{t("sidebar.live_empty_active")}</div>
                )
              ) : singleStatusFlat ? (
                unpinnedTrees.length > 0 && <div className="mt-1 flex flex-col gap-px">{unpinnedTrees.map(renderTree)}</div>
              ) : grouping === "status" ? (
                <>
                  {statusBuckets.attention.length > 0 && (
                    <LiveGroupSection
                      first={pinnedTrees.length === 0 && launches.length === 0}
                      foldKey="live-bucket:attention"
                      defaultFolded={false}
                      trees={statusBuckets.attention}
                      activeKey={activeKey}
                      renderTree={renderTree}
                      title={
                        <span className="flex min-w-0 items-center gap-1.5">
                          <StatusMark state="needs_you" size="sm" label={false} />
                          <span className="truncate">{t("sidebar.live_bucket_attention")}</span>
                        </span>
                      }
                    />
                  )}
                  {statusBuckets.running.length > 0 && (
                    <LiveGroupSection
                      first={pinnedTrees.length === 0 && launches.length === 0 && statusBuckets.attention.length === 0}
                      foldKey="live-bucket:running"
                      defaultFolded={false}
                      trees={statusBuckets.running}
                      activeKey={activeKey}
                      renderTree={renderTree}
                      title={
                        <span className="flex min-w-0 items-center gap-1.5">
                          <StatusMark state="working" size="sm" label={false} />
                          <span className="truncate">{t("sidebar.live_bucket_running")}</span>
                        </span>
                      }
                    />
                  )}
                  {statusBuckets.idle.length > 0 && (
                    <LiveGroupSection
                      first={pinnedTrees.length === 0 && launches.length === 0 && statusBuckets.attention.length === 0 && statusBuckets.running.length === 0}
                      foldKey="live-bucket:idle"
                      defaultFolded={statusBuckets.attention.length + statusBuckets.running.length > 0}
                      trees={statusBuckets.idle}
                      activeKey={activeKey}
                      showIdleCap
                      showAllIdle={showAllIdle}
                      onToggleShowAllIdle={() => setShowAllIdle((v) => !v)}
                      renderTree={renderTree}
                      title={
                        <span className="flex min-w-0 items-center gap-1.5">
                          <StatusMark state="idle" size="sm" label={false} />
                          <span className="truncate">{t("sidebar.live_bucket_idle")}</span>
                        </span>
                      }
                    />
                  )}
                </>
              ) : grouping === "project" ? (
                projectGroups.map((g, i) =>
                  g.other ? (
                    <LiveGroupSection
                      key={g.key}
                      first={i === 0 && pinnedTrees.length === 0 && launches.length === 0}
                      foldKey={`live-project:${g.key}`}
                      defaultFolded={false}
                      trees={g.trees}
                      activeKey={activeKey}
                      renderTree={renderTree}
                      title={
                        <span className="flex min-w-0 items-center gap-1.5">
                          <Icon name="layers" size={11} stroke={2} className="shrink-0 text-ink-3" />
                          <span className="truncate">{g.label}</span>
                        </span>
                      }
                    />
                  ) : (
                    <ProjectFolderSection
                      key={g.key}
                      projectId={g.key}
                      label={g.label}
                      manager={g.manager}
                      managerKey={managerKeyOf(g.key)}
                      first={i === 0 && pinnedTrees.length === 0 && launches.length === 0}
                      trees={g.trees}
                      activeKey={activeKey}
                      renderTree={renderTree}
                      onOpen={openProjectManager}
                    />
                  ),
                )
              ) : (
                machineGroups.map((mg, i) => (
                  <LiveGroupSection
                    key={mg.id}
                    first={i === 0 && pinnedTrees.length === 0 && launches.length === 0}
                    foldKey={`live-machine:${mg.id}`}
                    defaultFolded={!mg.online}
                    trees={mg.trees}
                    activeKey={activeKey}
                    renderTree={renderTree}
                    title={
                      <span className="flex min-w-0 items-center gap-1.5">
                        <span
                          aria-hidden
                          className={cx("size-1.5 shrink-0 rounded-full", mg.online ? "bg-green" : "bg-line-strong")}
                        />
                        <span className="truncate">{mg.name}</span>
                      </span>
                    }
                  />
                ))
              )}

              {(counts?.history ?? 0) > 0 && (
                <button
                  type="button"
                  onClick={openWorkbench}
                  className="relative z-10 mt-0.5 flex w-full items-center justify-between rounded-[7px] px-2 py-1 text-[11px] text-ink-3 transition-colors hover:bg-hover hover:text-ink [@media(pointer:coarse)]:min-h-11"
                >
                  <span>{t("sidebar.live_open_workbench")}</span>
                  <span className="font-mono text-[10px] tabular-nums">{totalCount} →</span>
                </button>
              )}
            </div>
          </Collapse>
        </FoldScope.Provider>
      </SidebarGroup>

      {rowMenu && (
        <AgentRowMenu
          s={rowMenu.s}
          anchor={rowMenu.anchor}
          at={rowMenu.at}
          onClose={() => setRowMenu(null)}
          onOpenBoard={(s) => openTreeBoard(s)}
          onArchive={handleArchive}
          onRename={setRenaming}
          onDelete={setDeleting}
          onLinkTodo={setLinkTarget}
        />
      )}
      {renaming && (
        <RenameDialog
          open
          session={renaming}
          onClose={() => {
            setRenaming(null);
            loadLiveTrees();
          }}
        />
      )}
      {deleting && (
        <DeleteSessionDialog
          open
          session={deleting}
          machineName={machineName(deleting.machine_id)}
          onClose={() => {
            setDeleting(null);
            loadLiveTrees();
          }}
        />
      )}
      <MarkSeenDialog
        list={confirmSeen}
        onClose={() => setConfirmSeen(null)}
        onDone={() => {
          setConfirmSeen(null);
          loadLiveTrees();
        }}
      />
      <LinkTodoDialog open={Boolean(linkTarget)} session={linkTarget} onClose={() => setLinkTarget(undefined)} />
    </div>
  );
});
