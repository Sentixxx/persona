import { memo, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { api } from "../lib/api";
import { href, navigate } from "../lib/router";
import { onHubEvent, useStore } from "../lib/store";
import { timeOrNaN } from "../lib/times";
import type { Session } from "../lib/types";
import { useFolded } from "../lib/use-folded";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { CURRENT_ROW, Section, type GoFn, type RegFn } from "./SidebarParts";

export type LiveSessionBucket = "attention" | "running" | "idle" | "offline";

export interface SidebarLiveNode {
  key: string;
  session: Session;
  bucket: LiveSessionBucket;
  /** Lower number = higher urgency (0 needs_you, 1 error, 2 working, 3 unread, 4 idle, 5 offline). */
  priority: number;
  updatedMs: number;
  updatedISO: string;
  title: string;
  workerName: string;
  activity: string;
  preview: string;
  projectLabel: string;
  unread: boolean;
  hasError: boolean;
  needsYou: boolean;
  children: SidebarLiveNode[];
  /** Known descendant count (max of loaded descendants and paging-hub `session.children.total` rollup). */
  descendantCount: number;
  /** True when the paging hub reports active/attention children in `session.children`. */
  hasHotChildren: boolean;
}

const DEFAULT_IDLE_CAP = 6;

function compactAgo(ms: number): string {
  if (!ms) return "";
  const delta = Math.max(0, Date.now() - ms);
  if (delta < 60_000) return "now";
  if (delta < 3_600_000) return `${Math.floor(delta / 60_000)}m`;
  if (delta < 86_400_000) return `${Math.floor(delta / 3_600_000)}h`;
  return `${Math.floor(delta / 86_400_000)}d`;
}

function cleanText(raw: string | undefined, maxLen = 90): string {
  if (!raw) return "";
  const cleaned = raw
    .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
    .replace(/[`*_~#>]+/g, "")
    .replace(/\s+/g, " ")
    .trim();
  if (cleaned.length <= maxLen) return cleaned;
  return cleaned.slice(0, maxLen - 1).trimEnd() + "…";
}

function extractWorkerName(s: Session): string {
  const raw = s.agent_name?.trim() || "";
  if (!raw) return "";
  const lower = raw.toLowerCase();
  if (
    lower === ".codex" ||
    lower === "codex" ||
    lower === "codex cli" ||
    lower === "claude" ||
    lower === "claude code" ||
    lower === "agy"
  ) {
    return "";
  }
  return raw;
}

function deriveProject(s: Session): string {
  const space = s.space_name?.trim();
  if (space) return space;
  const path = (s.repo_root || s.workspace_cwd || s.cwd || "").trim();
  if (!path) return "";
  const segs = path.replace(/\/+$/, "").split("/").filter(Boolean);
  if (segs.length === 0) return "";
  if (
    (segs.length <= 2 && (segs[0] === "home" || segs[0] === "Users")) ||
    (segs.length <= 3 && segs[0] === "data00" && segs[1] === "home")
  ) {
    return "";
  }
  return segs[segs.length - 1];
}

function classifyLiveSession(s: Session): {
  bucket: LiveSessionBucket;
  priority: number;
  unread: boolean;
  hasError: boolean;
  needsYou: boolean;
} {
  const raw = (s.state || s.status || "").toLowerCase();
  const isOffline = raw === "offline" || raw === "done" || raw === "completed";
  const unread = !s.locallySeen && raw === "unread";
  const hasError = raw === "error" || raw === "failed" || Boolean(s.turn_error);
  const needsYou =
    (s.pending_interactions ?? 0) > 0 ||
    raw === "needs_you" ||
    raw === "waiting_approval" ||
    Boolean(s.awaits_reply);

  if (needsYou && !isOffline) {
    return { bucket: "attention", priority: 0, unread, hasError, needsYou: true };
  }
  if (hasError && !isOffline) {
    return { bucket: "attention", priority: 1, unread, hasError: true, needsYou: false };
  }
  if ((raw === "working" || raw === "active") && !isOffline) {
    return { bucket: "running", priority: 2, unread: false, hasError: false, needsYou: false };
  }
  if (unread && !isOffline) {
    return { bucket: "attention", priority: 3, unread: true, hasError: false, needsYou: false };
  }
  if (raw === "idle" || raw === "waiting") {
    return { bucket: "idle", priority: 4, unread: false, hasError: false, needsYou: false };
  }
  return { bucket: "offline", priority: 5, unread: false, hasError, needsYou: false };
}

function directParentKey(s: Session, hasKey: (k: string) => boolean): string | null {
  const self = `${s.machine_id}/${s.session_id}`;
  const tryKey = (mid: string | undefined, sid: string | undefined): string | null => {
    const m = mid?.trim();
    const id = sid?.trim();
    if (!m || !id) return null;
    const k = `${m}/${id}`;
    if (k === self || !hasKey(k)) return null;
    return k;
  };
  // Prefer direct herdr/side parent (`parent_agent_id`) before root-flattened `folded_under`
  // so multi-level herdr dispatch trees render with accurate nesting in the sidebar.
  return (
    tryKey(s.machine_id, s.parent_agent_id) ||
    tryKey(s.parent_machine_id || s.machine_id, s.parent_session_id) ||
    tryKey(s.machine_id, s.parent_thread_id) ||
    tryKey(s.folded_under_machine_id || s.machine_id, s.folded_under)
  );
}

function compareNodes(a: SidebarLiveNode, b: SidebarLiveNode): number {
  if (a.priority !== b.priority) return a.priority - b.priority;
  if (a.updatedMs !== b.updatedMs) return b.updatedMs - a.updatedMs;
  return a.title.localeCompare(b.title);
}

function bestTimestamp(s: Session): { iso: string; ms: number } {
  let bestIso = "";
  let bestMs = 0;
  for (const iso of [s.updated_at, s.activity_at, s.state_since]) {
    if (!iso) continue;
    const ms = timeOrNaN(iso);
    if (Number.isFinite(ms) && ms > bestMs) {
      bestMs = ms;
      bestIso = iso;
    }
  }
  return { iso: bestIso, ms: bestMs };
}

/**
 * Build the live observable sidebar session forest:
 * - Deduplicates full + summary + fetched child session rows
 * - Reconstructs multi-level herdr (`parent_agent_id`) and subagent hierarchies
 * - Honors paging-hub `session.children` rollup counts even before child rows are fetched
 * - Filters out purely offline/historical root branches so the sidebar stays focused on live work
 * - Bubbles urgency and recency from active children up to their parent
 */
export function buildSidebarLiveForest(rawSessions: readonly Session[]): {
  roots: SidebarLiveNode[];
  runningCount: number;
  attentionCount: number;
  totalCount: number;
} {
  const byKey = new Map<string, Session>();
  for (const s of rawSessions) {
    if (!s.machine_id || !s.session_id || s.deleted || s.assistant) continue;
    const k = `${s.machine_id}/${s.session_id}`;
    const existing = byKey.get(k);
    if (
      !existing ||
      (!existing.last_text && s.last_text) ||
      (!existing.activity && s.activity) ||
      (!existing.children && s.children)
    ) {
      byKey.set(k, s);
    }
  }

  const hasKey = (k: string) => byKey.has(k);
  const parentOf = new Map<string, string>();
  for (const [k, s] of byKey.entries()) {
    const pk = directParentKey(s, hasKey);
    if (pk) parentOf.set(k, pk);
  }

  // Cycle-safe parent adjacency.
  const childrenByParent = new Map<string, string[]>();
  const rootKeys: string[] = [];
  for (const k of byKey.keys()) {
    const pk = parentOf.get(k);
    let validParent = false;
    if (pk) {
      const seen = new Set<string>([k]);
      let step: string | undefined = pk;
      let cyclic = false;
      while (step) {
        if (seen.has(step)) {
          cyclic = true;
          break;
        }
        seen.add(step);
        step = parentOf.get(step);
      }
      if (!cyclic) {
        validParent = true;
        const list = childrenByParent.get(pk);
        if (list) list.push(k);
        else childrenByParent.set(pk, [k]);
      }
    }
    if (!validParent) rootKeys.push(k);
  }

  let runningCount = 0;
  let attentionCount = 0;
  const visited = new Set<string>();

  const buildNode = (k: string, isRoot: boolean): SidebarLiveNode | null => {
    if (visited.has(k)) return null;
    visited.add(k);
    const s = byKey.get(k);
    if (!s) return null;

    const cls = classifyLiveSession(s);
    const { iso: updatedISO, ms: updatedMs } = bestTimestamp(s);
    const rawKids = childrenByParent.get(k) ?? [];
    const kids: SidebarLiveNode[] = [];
    for (const ck of rawKids) {
      const built = buildNode(ck, false);
      if (built) kids.push(built);
    }
    kids.sort(compareNodes);

    // Paging-hub `session.children` rollup reports folded descendants even before their rows are fetched.
    const rollup = s.children;
    const rollupTotal = rollup?.total ?? 0;
    const rollupNeeds = (rollup?.needs_you ?? 0) + (rollup?.sides_needs_you ?? 0);
    const rollupWorking = (rollup?.working ?? 0) + (rollup?.sides_working ?? 0);
    const rollupUnread = rollup?.sides_unread ?? 0;
    const hasHotChildren =
      rollupNeeds > 0 ||
      rollupWorking > 0 ||
      rollupUnread > 0 ||
      kids.some((c) => c.bucket === "running" || c.bucket === "attention" || c.hasHotChildren);

    // At root level, drop purely offline branches that have neither live children nor hot child rollups.
    if (isRoot && cls.bucket === "offline" && kids.length === 0 && !hasHotChildren) {
      return null;
    }

    if (cls.bucket === "running") runningCount++;
    if (cls.bucket === "attention") attentionCount++;

    let priority = cls.priority;
    let bucket = cls.bucket;
    let bestMs = updatedMs;
    let bestISO = updatedISO;
    let loadedDescendants = 0;

    for (const ch of kids) {
      loadedDescendants += 1 + ch.descendantCount;
      if (ch.priority < priority) {
        priority = ch.priority;
        bucket = ch.bucket;
      }
      if (ch.updatedMs > bestMs) {
        bestMs = ch.updatedMs;
        bestISO = ch.updatedISO;
      }
    }

    // If child rows are not fetched yet on a paging hub, bubble urgency from the rollup counts too.
    if (loadedDescendants === 0 && rollupTotal > 0) {
      if (rollupNeeds > 0 && priority > 0) {
        priority = 0;
        bucket = "attention";
      } else if (rollupWorking > 0 && priority > 2) {
        priority = 2;
        bucket = "running";
      } else if (rollupUnread > 0 && priority > 3) {
        priority = 3;
        bucket = "attention";
      }
    }

    const descendantCount = Math.max(loadedDescendants, rollupTotal);
    const title = cleanText(s.title || s.agent_name || s.cwd || s.session_id, 72) || s.session_id;
    const activity = cls.bucket === "running" ? cleanText(s.activity, 40) : "";
    const preview = cleanText(
      (cls.hasError && s.turn_error) || s.asks || s.last_text || "",
      76,
    );

    return {
      key: k,
      session: s,
      bucket,
      priority,
      updatedMs: bestMs,
      updatedISO: bestISO,
      title,
      workerName: extractWorkerName(s),
      activity,
      preview,
      projectLabel: deriveProject(s),
      unread: cls.unread,
      hasError: cls.hasError,
      needsYou: cls.needsYou,
      children: kids,
      descendantCount,
      hasHotChildren,
    };
  };

  const roots: SidebarLiveNode[] = [];
  for (const rk of rootKeys) {
    const built = buildNode(rk, true);
    if (built) roots.push(built);
  }
  roots.sort(compareNodes);

  return {
    roots,
    runningCount,
    attentionCount,
    totalCount: byKey.size,
  };
}

function LiveDot({ node }: { node: SidebarLiveNode }) {
  if (node.bucket === "running") {
    return (
      <span className="relative flex size-2.5 shrink-0 items-center justify-center" title="运行中">
        <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-green opacity-40" />
        <span className="relative inline-flex size-1.5 rounded-full bg-green" />
      </span>
    );
  }
  if (node.hasError) {
    return <span className="size-1.5 shrink-0 rounded-full bg-red" title="执行出错" />;
  }
  if (node.needsYou) {
    return <span className="size-1.5 shrink-0 rounded-full bg-orange" title="等你处理" />;
  }
  if (node.unread) {
    return <span className="size-1.5 shrink-0 rounded-full bg-accent" title="未读回复" />;
  }
  if (node.bucket === "offline") {
    return <span className="size-1.5 shrink-0 rounded-full border border-ink-3/50 bg-transparent" title="已结束 / 离线" />;
  }
  return <span className="size-1.5 shrink-0 rounded-full bg-ink-3/55" title="在线空闲" />;
}

interface Props {
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
  onNewAgent: () => void;
}

export const SidebarLiveSessions = memo(function SidebarLiveSessions({
  reg,
  hover,
  activeKey,
  go,
  onNewAgent,
}: Props) {
  const sessionsByMachine = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const machines = useStore((s) => s.machines);

  const [folded, toggleFolded] = useFolded("sidebar-live-sessions", false);
  const [attentionOnly, setAttentionOnly] = useState(false);
  const [showAllIdle, setShowAllIdle] = useState(false);
  const [expandOverrides, setExpandOverrides] = useState<Record<string, boolean>>({});

  // On paging hubs (`roots=1`), folded children are omitted from `sessionSummaries` and only
  // announced via `session.children.total`. Fetch them on demand (for expanded or active-child parents)
  // and keep them refreshed on `sessions_list` hub invalidations.
  const [fetchedByParent, setFetchedByParent] = useState<Record<string, Session[]>>({});
  const [loadingParents, setLoadingParents] = useState<Record<string, boolean>>({});
  const [refreshTick, setRefreshTick] = useState(0);
  const inflight = useRef(new Set<string>());

  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | null = null;
    const off = onHubEvent("sessions_list", () => {
      if (timer) clearTimeout(timer);
      timer = setTimeout(() => setRefreshTick((n) => n + 1), 400);
    });
    return () => {
      if (timer) clearTimeout(timer);
      off();
    };
  }, []);

  const machineName = useMemo(() => {
    const map = new Map<string, string>();
    for (const m of machines) map.set(m.id, m.name || m.id);
    return (id: string) => map.get(id) || id;
  }, [machines]);

  const forest = useMemo(() => {
    const fetchedFlat = Object.values(fetchedByParent).flat();
    const combined: Session[] = [
      ...Object.values(sessionsByMachine).flat(),
      ...sessionSummaries,
      ...fetchedFlat,
    ];
    return buildSidebarLiveForest(combined);
  }, [sessionsByMachine, sessionSummaries, fetchedByParent]);

  const filteredRoots = useMemo(() => {
    if (!attentionOnly) return forest.roots;
    return forest.roots.filter((n) => n.bucket === "attention");
  }, [forest.roots, attentionOnly]);

  const { visibleRoots, hiddenIdleCount } = useMemo(() => {
    if (attentionOnly || showAllIdle) {
      return { visibleRoots: filteredRoots, hiddenIdleCount: 0 };
    }
    const primary: SidebarLiveNode[] = [];
    const idle: SidebarLiveNode[] = [];
    for (const n of filteredRoots) {
      if (n.bucket === "idle") idle.push(n);
      else primary.push(n);
    }
    const keptIdle = idle.slice(0, DEFAULT_IDLE_CAP);
    const keptKeys = new Set(keptIdle.map((x) => `s:${x.key}`));
    for (const extra of idle.slice(DEFAULT_IDLE_CAP)) {
      if (`s:${extra.key}` === activeKey && !keptKeys.has(activeKey)) {
        keptIdle.push(extra);
      }
    }
    return {
      visibleRoots: [...primary, ...keptIdle],
      hiddenIdleCount: Math.max(0, idle.length - keptIdle.length),
    };
  }, [filteredRoots, attentionOnly, showAllIdle, activeKey]);

  const isNodeExpanded = (node: SidebarLiveNode): boolean => {
    if (node.key in expandOverrides) return expandOverrides[node.key];
    return (
      node.descendantCount > 0 &&
      (node.hasHotChildren || node.children.some((c) => `s:${c.key}` === activeKey))
    );
  };

  // Identify every visible root that is expanded and reports folded children on the paging hub.
  const expandedParentsToFetch = useMemo(() => {
    const out: Array<{ key: string; mid: string; sid: string }> = [];
    if (folded) return out;
    for (const node of visibleRoots) {
      if ((node.session.children?.total ?? 0) <= 0) continue;
      if (!isNodeExpanded(node)) continue;
      out.push({ key: node.key, mid: node.session.machine_id, sid: node.session.session_id });
    }
    return out;
  }, [visibleRoots, folded, expandOverrides, activeKey]);

  const fetchSignature = useMemo(
    () => expandedParentsToFetch.map((p) => p.key).join(","),
    [expandedParentsToFetch],
  );

  useEffect(() => {
    if (expandedParentsToFetch.length === 0) return;
    let canceled = false;
    for (const target of expandedParentsToFetch) {
      if (inflight.current.has(target.key)) continue;
      inflight.current.add(target.key);
      setLoadingParents((prev) => (prev[target.key] ? prev : { ...prev, [target.key]: true }));
      const qs = new URLSearchParams({
        parent_machine_id: target.mid,
        parent_session_id: target.sid,
        summary: "1",
        limit: "50",
      });
      void api<{ sessions?: Session[] }>(`/api/v1/sessions?${qs.toString()}`)
        .then((res) => {
          if (canceled) return;
          const rows = Array.isArray(res?.sessions) ? res.sessions : [];
          setFetchedByParent((prev) => ({ ...prev, [target.key]: rows }));
        })
        .catch(() => {})
        .finally(() => {
          inflight.current.delete(target.key);
          if (!canceled) {
            setLoadingParents((prev) => {
              if (!prev[target.key]) return prev;
              const next = { ...prev };
              delete next[target.key];
              return next;
            });
          }
        });
    }
    return () => {
      canceled = true;
    };
  }, [fetchSignature, refreshTick]);

  const openWorkbench = () => {
    navigate({ name: "module", module: "session-tree", base: "session-tree", path: [] });
  };

  const openTreeBoard = (s: Session) => {
    const seg = `${encodeURIComponent(s.machine_id)}~${encodeURIComponent(s.session_id)}`;
    navigate({ name: "module", module: "session-tree", base: "session-tree", path: [seg] });
  };

  const renderNode = (node: SidebarLiveNode, depth = 0): ReactNode => {
    const s = node.session;
    const rowK = `s:${node.key}`;
    const isActive = activeKey === rowK;
    const hasExpandable = node.descendantCount > 0 || node.children.length > 0;
    const isExpanded = isNodeExpanded(node);
    const isLoadingKids = Boolean(loadingParents[node.key]) && node.children.length === 0;
    const rel = compactAgo(node.updatedMs);
    const to = { name: "session" as const, mid: s.machine_id, sid: s.session_id };
    const subMeta = [
      node.projectLabel,
      machines.length > 1 ? machineName(s.machine_id) : "",
    ]
      .filter(Boolean)
      .join(" · ");
    const tooltip = [
      node.workerName ? `[${node.workerName}] ${node.title}` : node.title,
      node.activity ? `正在：${node.activity}` : "",
      node.preview ? `最新：${node.preview}` : "",
      [node.projectLabel, s.branch, s.agent, machineName(s.machine_id)].filter(Boolean).join(" · "),
    ]
      .filter(Boolean)
      .join("\n");

    const indentStyle = depth > 0 ? { paddingLeft: `${8 + Math.min(depth, 3) * 14}px` } : undefined;

    return (
      <div key={node.key}>
        <div
          ref={reg(rowK)}
          style={indentStyle}
          onMouseEnter={() => hover(rowK)}
          onMouseLeave={() => hover(null)}
          className={cx(
            "group relative z-10 flex items-start gap-1.5 rounded-[7px] px-2 py-1.5 transition-colors",
            isActive && CURRENT_ROW,
          )}
        >
          <a
            href={href(to)}
            onClick={go(to)}
            title={tooltip}
            className="flex min-w-0 flex-1 items-start gap-1.5 text-left outline-none"
          >
            <span className="mt-[4px] flex shrink-0 items-center gap-1">
              {depth > 0 && <Icon name="cornerDownRight" size={10} className="text-ink-3/70" />}
              <LiveDot node={node} />
            </span>

            <span className="min-w-0 flex-1">
              <span className="flex min-w-0 items-center gap-1">
                {node.workerName && depth > 0 && (
                  <span className="max-w-[84px] shrink-0 truncate rounded bg-field px-1 py-px font-mono text-[9.5px] text-ink-2">
                    {node.workerName}
                  </span>
                )}
                <span
                  className={cx(
                    "min-w-0 flex-1 truncate text-[12.5px] leading-tight",
                    node.bucket === "idle" || node.bucket === "offline"
                      ? "text-ink-2"
                      : "font-medium text-ink",
                  )}
                >
                  {node.title}
                </span>
              </span>

              {(node.activity || (node.bucket === "attention" && node.preview) || subMeta) && (
                <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[10.5px] leading-tight text-ink-3">
                  {node.activity ? (
                    <span className="truncate text-green">{node.activity}</span>
                  ) : node.bucket === "attention" && node.preview ? (
                    <span className={cx("truncate", node.hasError && "text-red/85")}>{node.preview}</span>
                  ) : (
                    <span className="truncate">{subMeta}</span>
                  )}
                </span>
              )}
            </span>
          </a>

          {/* Trailing controls: child tree expand + relative time / board jump */}
          <div className="mt-px flex shrink-0 items-center gap-1">
            {hasExpandable && (
              <>
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    openTreeBoard(s);
                  }}
                  title="打开子会话看板"
                  className="hidden rounded p-0.5 text-ink-3 hover:bg-hover hover:text-ink group-hover:inline-flex"
                >
                  <Icon name="workflow" size={11} />
                </button>
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    setExpandOverrides((prev) => ({ ...prev, [node.key]: !isExpanded }));
                  }}
                  aria-expanded={isExpanded}
                  aria-label={isExpanded ? "收起子会话" : "展开子会话"}
                  title={`${node.descendantCount} 个派发子会话（点击展开/收起）`}
                  className="inline-flex items-center gap-0.5 rounded border border-line/70 bg-field px-1.5 py-0.5 font-mono text-[10px] text-ink-2 transition-colors hover:border-accent hover:text-ink"
                >
                  <Icon name={isExpanded ? "chevron" : "chevronRight"} size={9} />
                  <span>{node.descendantCount}</span>
                </button>
              </>
            )}
            {rel && (
              <span className="font-mono text-[10px] tabular-nums text-ink-3/85 group-hover:hidden">
                {rel}
              </span>
            )}
          </div>
        </div>

        {hasExpandable && isExpanded && (
          <div className="mt-px space-y-px">
            {isLoadingKids ? (
              <div
                style={{ paddingLeft: `${8 + Math.min(depth + 1, 3) * 14}px` }}
                className="py-1 text-[11px] text-ink-3"
              >
                正在加载子会话…
              </div>
            ) : (
              node.children.map((ch) => renderNode(ch, depth + 1))
            )}
          </div>
        )}
      </div>
    );
  };

  return (
    <div data-sidebar-live-sessions className="mt-2">
      <Section
        top
        title={
          <span className="flex items-center gap-1.5">
            <span>活跃会话</span>
            {forest.runningCount > 0 && (
              <span className="inline-flex items-center gap-0.5 font-mono text-[10.5px] font-medium text-green tabular-nums">
                <span className="size-1.5 rounded-full bg-green" />
                {forest.runningCount}
              </span>
            )}
            {forest.attentionCount > 0 && (
              <span className="inline-flex items-center gap-0.5 font-mono text-[10.5px] font-medium text-orange tabular-nums">
                <span className="size-1.5 rounded-full bg-orange" />
                {forest.attentionCount}
              </span>
            )}
          </span>
        }
        folded={folded}
        onToggle={toggleFolded}
        right={
          <span className="flex items-center gap-0.5">
            {forest.attentionCount > 0 && (
              <button
                type="button"
                onClick={() => setAttentionOnly((v) => !v)}
                title={attentionOnly ? "显示全部活跃会话" : "仅看待处理会话"}
                className={cx(
                  "relative z-10 rounded px-1.5 py-0.5 text-[10.5px] transition-colors",
                  attentionOnly
                    ? "bg-orange/15 font-medium text-orange"
                    : "text-ink-3 hover:bg-hover hover:text-ink",
                )}
              >
                待处理
              </button>
            )}
            <button
              type="button"
              onClick={onNewAgent}
              title="新建 Agent 会话"
              aria-label="新建 Agent 会话"
              className="relative z-10 flex size-6 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink"
            >
              <Icon name="plus" size={13} stroke={2.1} />
            </button>
          </span>
        }
      >
        <div className="space-y-px">
          {visibleRoots.length === 0 ? (
            <div className="px-2 py-1.5 text-[11.5px] text-ink-3">
              {attentionOnly ? "暂无待处理会话" : "暂无活跃会话"}
            </div>
          ) : (
            visibleRoots.map((node) => renderNode(node, 0))
          )}

          {hiddenIdleCount > 0 && (
            <button
              type="button"
              onClick={() => setShowAllIdle(true)}
              className="relative z-10 w-full rounded-[7px] px-2 py-1 text-left text-[11.5px] text-ink-3 hover:bg-hover hover:text-ink-2"
            >
              展开其余 {hiddenIdleCount} 个空闲会话
            </button>
          )}
          {showAllIdle && !attentionOnly && forest.roots.some((n) => n.bucket === "idle") && (
            <button
              type="button"
              onClick={() => setShowAllIdle(false)}
              className="relative z-10 w-full rounded-[7px] px-2 py-1 text-left text-[11.5px] text-ink-3 hover:bg-hover hover:text-ink-2"
            >
              收起空闲会话
            </button>
          )}

          {forest.totalCount > 0 && (
            <button
              type="button"
              onClick={openWorkbench}
              className="relative z-10 flex w-full items-center justify-between rounded-[7px] px-2 py-1 text-[11.5px] text-ink-3 transition-colors hover:bg-hover hover:text-ink"
            >
              <span>全部会话工作台</span>
              <span className="font-mono text-[10.5px] tabular-nums">{forest.totalCount} →</span>
            </button>
          )}
        </div>
      </Section>
    </div>
  );
});
