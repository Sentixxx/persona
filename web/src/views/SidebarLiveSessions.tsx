// Thin live-sessions sidebar renderer consuming server-computed projections from
// GET /api/v1/sessions/tree?scope=live (server/internal/sessiontree/projection.go).
// No status classification, urgency sorting, rollup bubbling, or tree assembly runs here.
import { memo, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { api } from "../lib/api";
import { href, navigate } from "../lib/router";
import { onHubEvent, useStore } from "../lib/store";
import { timeOrNaN } from "../lib/times";
import { useFolded } from "../lib/use-folded";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { CURRENT_ROW, Section, type GoFn, type RegFn } from "./SidebarParts";

export type SidebarProjectionStatus = "needs_you" | "error" | "working" | "unread" | "idle" | "offline";
export type SidebarViewBucket = "attention" | "running" | "idle" | "history";

export interface SidebarProjectedNode {
  machine_id: string;
  session_id: string;
  parent_machine_id?: string;
  parent_session_id?: string;
  depth: number;
  title?: string;
  state: string;
  updated_at?: string;
}

export interface SidebarTreeProjection {
  own_status: SidebarProjectionStatus;
  status: SidebarProjectionStatus;
  bucket: SidebarViewBucket;
  sort_rank: number;
  sort_at?: string;
  auto_expand?: boolean;
  live?: boolean;
  persisted?: boolean;
  views?: string[];
  title?: string;
  preview?: string;
  activity?: string;
  worker_name?: string;
  project_label?: string;
  full_path?: string;
  branch?: string;
  agent?: string;
  model?: string;
  raw_model?: string;
  context_pct?: number;
  host?: string;
  unread?: boolean;
  needs_you?: boolean;
  has_error?: boolean;
}

export interface SidebarTreeRollup {
  total: number;
  working?: number;
  unread?: number;
  error?: number;
  idle?: number;
  offline?: number;
  attention?: number;
}

export interface SidebarTreeView {
  node: SidebarProjectedNode;
  rollup: SidebarTreeRollup;
  projection?: SidebarTreeProjection;
  children?: SidebarTreeView[];
}

export interface SidebarTreeCounts {
  total: number;
  active: number;
  running: number;
  attention: number;
  needs_you: number;
  unread: number;
  trees: number;
  history: number;
}

export interface SidebarTreeResponse {
  trees?: SidebarTreeView[];
  counts?: SidebarTreeCounts;
}

const DEFAULT_IDLE_CAP = 6;

function compactAgo(iso: string | undefined): string {
  if (!iso) return "";
  const ms = timeOrNaN(iso);
  if (!Number.isFinite(ms)) return "";
  const delta = Math.max(0, Date.now() - ms);
  if (delta < 60_000) return "now";
  if (delta < 3_600_000) return `${Math.floor(delta / 60_000)}m`;
  if (delta < 86_400_000) return `${Math.floor(delta / 3_600_000)}h`;
  return `${Math.floor(delta / 86_400_000)}d`;
}

function keyOf(n: Pick<SidebarProjectedNode, "machine_id" | "session_id">): string {
  return `${n.machine_id}/${n.session_id}`;
}

/** Check whether any descendant matches the currently open sidebar key (local transient navigation focus). */
function subtreeContainsKey(tv: SidebarTreeView, activeKey: string): boolean {
  for (const ch of tv.children ?? []) {
    if (`s:${keyOf(ch.node)}` === activeKey || subtreeContainsKey(ch, activeKey)) return true;
  }
  return false;
}

/** Partition already server-ordered live roots into visible rows + optional overflow idle count. */
export function sliceVisibleSidebarRoots(
  trees: readonly SidebarTreeView[],
  opts: { attentionOnly: boolean; showAllIdle: boolean; activeKey: string; idleCap?: number },
): { visibleRoots: SidebarTreeView[]; hiddenIdleCount: number } {
  const filtered = opts.attentionOnly
    ? trees.filter((tv) => tv.projection?.bucket === "attention")
    : [...trees];
  if (opts.attentionOnly || opts.showAllIdle) {
    return { visibleRoots: filtered, hiddenIdleCount: 0 };
  }
  const cap = opts.idleCap ?? DEFAULT_IDLE_CAP;
  const primary: SidebarTreeView[] = [];
  const idle: SidebarTreeView[] = [];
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

function LiveDot({ proj }: { proj?: SidebarTreeProjection }) {
  const status = proj?.status ?? "idle";
  if (status === "working") {
    return (
      <span className="relative flex size-2.5 shrink-0 items-center justify-center" title="运行中">
        <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-green opacity-40" />
        <span className="relative inline-flex size-1.5 rounded-full bg-green" />
      </span>
    );
  }
  if (status === "error") {
    return <span className="size-1.5 shrink-0 rounded-full bg-red" title="执行出错" />;
  }
  if (status === "needs_you") {
    return <span className="size-1.5 shrink-0 rounded-full bg-orange" title="等你处理" />;
  }
  if (status === "unread") {
    return <span className="size-1.5 shrink-0 rounded-full bg-accent" title="未读回复" />;
  }
  if (status === "offline") {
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
  const machines = useStore((s) => s.machines);
  const [folded, toggleFolded] = useFolded("sidebar-live-sessions", false);
  const [attentionOnly, setAttentionOnly] = useState(false);
  const [showAllIdle, setShowAllIdle] = useState(false);
  const [expandOverrides, setExpandOverrides] = useState<Record<string, boolean>>({});
  const [trees, setTrees] = useState<SidebarTreeView[]>([]);
  const [counts, setCounts] = useState<SidebarTreeCounts | null>(null);
  const inflight = useRef(false);
  const pending = useRef(false);

  const loadLiveTrees = useCallback(() => {
    if (inflight.current) {
      pending.current = true;
      return;
    }
    inflight.current = true;
    void api<SidebarTreeResponse>("/sessions/tree?scope=live&limit=200")
      .then((res) => {
        setTrees(Array.isArray(res?.trees) ? res.trees : []);
        if (res?.counts) setCounts(res.counts);
      })
      .catch(() => {})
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

  const machineName = useMemo(() => {
    const map = new Map<string, string>();
    for (const m of machines) map.set(m.id, m.name || m.id);
    return (id: string) => map.get(id) || id;
  }, [machines]);

  const { visibleRoots, hiddenIdleCount } = useMemo(
    () => sliceVisibleSidebarRoots(trees, { attentionOnly, showAllIdle, activeKey }),
    [trees, attentionOnly, showAllIdle, activeKey],
  );

  const runningCount = counts?.running ?? 0;
  const attentionCount = counts?.attention ?? 0;
  const totalCount = counts?.total ?? trees.length;

  const openWorkbench = () => {
    navigate({ name: "module", module: "session-tree", base: "session-tree", path: [] });
  };

  const openTreeBoard = (n: SidebarProjectedNode) => {
    const seg = `${encodeURIComponent(n.machine_id)}~${encodeURIComponent(n.session_id)}`;
    navigate({ name: "module", module: "session-tree", base: "session-tree", path: [seg] });
  };

  const renderNode = (tv: SidebarTreeView, depth = 0): ReactNode => {
    const n = tv.node;
    const p = tv.projection;
    const k = keyOf(n);
    const rowK = `s:${k}`;
    const isActive = activeKey === rowK;
    const kids = tv.children ?? [];
    const descendantCount = Math.max(0, (tv.rollup.total ?? 1) - 1);
    const hasKids = kids.length > 0;
    const defaultExpanded = hasKids && (Boolean(p?.auto_expand) || subtreeContainsKey(tv, activeKey));
    const isExpanded = k in expandOverrides ? expandOverrides[k] : defaultExpanded;
    const rel = compactAgo(p?.sort_at || n.updated_at);
    const to = { name: "session" as const, mid: n.machine_id, sid: n.session_id };
    const title = p?.title || n.title || n.session_id;
    const subMeta = [
      p?.project_label,
      machines.length > 1 ? machineName(n.machine_id) : "",
    ]
      .filter(Boolean)
      .join(" · ");
    const tooltip = [
      p?.worker_name ? `[${p.worker_name}] ${title}` : title,
      p?.activity ? `正在：${p.activity}` : "",
      p?.preview ? `最新：${p.preview}` : "",
      [p?.project_label, p?.branch, p?.agent, p?.model, machineName(n.machine_id)].filter(Boolean).join(" · "),
    ]
      .filter(Boolean)
      .join("\n");

    const indentStyle = depth > 0 ? { paddingLeft: `${8 + Math.min(depth, 3) * 14}px` } : undefined;
    const mutedTitle = p?.bucket === "idle" || p?.bucket === "history";

    return (
      <div key={k}>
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
              <LiveDot proj={p} />
            </span>

            <span className="min-w-0 flex-1">
              <span className="flex min-w-0 items-center gap-1">
                {p?.worker_name && depth > 0 && (
                  <span className="max-w-[84px] shrink-0 truncate rounded bg-field px-1 py-px font-mono text-[9.5px] text-ink-2">
                    {p.worker_name}
                  </span>
                )}
                <span
                  className={cx(
                    "min-w-0 flex-1 truncate text-[12.5px] leading-tight",
                    mutedTitle ? "text-ink-2" : "font-medium text-ink",
                  )}
                >
                  {title}
                </span>
              </span>

              {(p?.activity || (p?.bucket === "attention" && p?.preview) || subMeta) && (
                <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[10.5px] leading-tight text-ink-3">
                  {p?.activity ? (
                    <span className="truncate text-green">{p.activity}</span>
                  ) : p?.bucket === "attention" && p?.preview ? (
                    <span className={cx("truncate", p.has_error && "text-red/85")}>{p.preview}</span>
                  ) : (
                    <span className="truncate">{subMeta}</span>
                  )}
                </span>
              )}
            </span>
          </a>

          <div className="mt-px flex shrink-0 items-center gap-1">
            {hasKids && (
              <>
                <button
                  type="button"
                  onClick={(e) => {
                    e.stopPropagation();
                    openTreeBoard(n);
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
                    setExpandOverrides((prev) => ({ ...prev, [k]: !isExpanded }));
                  }}
                  aria-expanded={isExpanded}
                  aria-label={isExpanded ? "收起子会话" : "展开子会话"}
                  title={`${descendantCount} 个派发子会话（点击展开/收起）`}
                  className="inline-flex items-center gap-0.5 rounded border border-line/70 bg-field px-1.5 py-0.5 font-mono text-[10px] text-ink-2 transition-colors hover:border-accent hover:text-ink"
                >
                  <Icon name={isExpanded ? "chevron" : "chevronRight"} size={9} />
                  <span>{descendantCount}</span>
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

        {hasKids && isExpanded && (
          <div className="mt-px space-y-px">
            {kids.map((ch) => renderNode(ch, depth + 1))}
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
            {runningCount > 0 && (
              <span className="inline-flex items-center gap-0.5 font-mono text-[10.5px] font-medium text-green tabular-nums">
                <span className="size-1.5 rounded-full bg-green" />
                {runningCount}
              </span>
            )}
            {attentionCount > 0 && (
              <span className="inline-flex items-center gap-0.5 font-mono text-[10.5px] font-medium text-orange tabular-nums">
                <span className="size-1.5 rounded-full bg-orange" />
                {attentionCount}
              </span>
            )}
          </span>
        }
        folded={folded}
        onToggle={toggleFolded}
        right={
          <span className="flex items-center gap-0.5">
            {attentionCount > 0 && (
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
            visibleRoots.map((tv) => renderNode(tv, 0))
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
          {showAllIdle && !attentionOnly && trees.some((tv) => tv.projection?.bucket === "idle") && (
            <button
              type="button"
              onClick={() => setShowAllIdle(false)}
              className="relative z-10 w-full rounded-[7px] px-2 py-1 text-left text-[11.5px] text-ink-3 hover:bg-hover hover:text-ink-2"
            >
              收起空闲会话
            </button>
          )}

          {totalCount > 0 && (
            <button
              type="button"
              onClick={openWorkbench}
              className="relative z-10 flex w-full items-center justify-between rounded-[7px] px-2 py-1 text-[11.5px] text-ink-3 transition-colors hover:bg-hover hover:text-ink"
            >
              <span>全部会话工作台</span>
              <span className="font-mono text-[10.5px] tabular-nums">{totalCount} →</span>
            </button>
          )}
        </div>
      </Section>
    </div>
  );
});
