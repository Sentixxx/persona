// Thin UI helpers over server-computed SessionTreeView projections.
// All status classification, urgency sorting, multi-level hierarchy reconstruction,
// rollup bubbling, and auto-expand decisions are owned by the Go server
// (server/internal/sessiontree/projection.go).
import { t } from "../../i18n";
import {
  nodeKey,
  type SessionTreeListCounts,
  type SessionTreeProjection,
  type SessionTreeView,
  type SessionViewBucket,
} from "./contracts";

export type SessionViewFilter = "active" | "attention" | "trees" | "all";
export type SessionGroupBy = "status" | "project" | "machine";

export interface SessionSectionGroup {
  id: string;
  label: string;
  bucket?: SessionViewBucket;
  items: SessionTreeView[];
  activeCount: number;
  attentionCount: number;
  defaultCollapsed?: boolean;
}

/**
 * Return the server-computed projection for a node.
 * Falls back to a minimal neutral shape ONLY when talking to an older hub during rolling upgrade.
 */
export function projectionOf(tree: SessionTreeView): SessionTreeProjection {
  if (tree.projection) return tree.projection;
  const n = tree.node;
  const isDone = n.state === "completed" || n.state === "canceled" || n.state === "archived";
  const bucket: SessionViewBucket =
    n.state === "in_review" || n.state === "needs_you" || n.state === "failed"
      ? "attention"
      : n.state === "active"
        ? "running"
        : isDone
          ? "history"
          : "idle";
  return {
    own_status: isDone ? "offline" : n.state === "active" ? "working" : n.state === "waiting" ? "idle" : "needs_you",
    status: isDone ? "offline" : n.state === "active" ? "working" : n.state === "waiting" ? "idle" : "needs_you",
    bucket,
    sort_rank: bucket === "attention" ? 0 : bucket === "running" ? 2 : bucket === "idle" ? 4 : 5,
    sort_at: n.updated_at,
    live: !isDone,
    persisted: true,
    views: isDone ? ["trees", "all"] : ["active", "trees", "all"],
    title: n.title || n.session_id,
    preview: n.artifact_summary || n.description || "",
    full_path: n.workspace.path || "",
    branch: n.workspace.branch || "",
  };
}

/** Collect keys of nodes marked persisted by the server projection. */
export function collectPersistedKeys(trees: readonly SessionTreeView[]): Set<string> {
  const out = new Set<string>();
  const walk = (tv: SessionTreeView) => {
    if (tv.projection?.persisted) out.add(nodeKey(tv.node));
    for (const ch of tv.children ?? []) walk(ch);
  };
  for (const t of trees) walk(t);
  return out;
}

/** Compute fallback counts when an older hub omits top-level `counts` or when filtering locally by machine. */
export function countsFromProjectedTrees(
  trees: readonly SessionTreeView[],
  machineFilter: string,
  serverCounts?: SessionTreeListCounts,
): SessionTreeListCounts {
  if (serverCounts && (!machineFilter || machineFilter === "all")) {
    return serverCounts;
  }
  const counts: SessionTreeListCounts = {
    total: 0,
    active: 0,
    running: 0,
    attention: 0,
    needs_you: 0,
    unread: 0,
    trees: 0,
    history: 0,
  };
  for (const tv of trees) {
    if (machineFilter && machineFilter !== "all" && tv.node.machine_id !== machineFilter) continue;
    const p = projectionOf(tv);
    counts.total++;
    if (p.live) counts.active++;
    else counts.history++;
    if (p.bucket === "running") counts.running++;
    if (p.bucket === "attention") counts.attention++;
    if (p.status === "needs_you") counts.needs_you++;
    if (p.status === "unread") counts.unread++;
    if (p.views?.includes("trees")) counts.trees++;
  }
  return counts;
}

export function matchesProjectedQuery(tv: SessionTreeView, rawQuery: string): boolean {
  const q = rawQuery.trim().toLowerCase();
  if (!q) return true;
  const p = projectionOf(tv);
  const haystack = [
    p.title,
    p.worker_name,
    p.preview,
    p.activity,
    p.project_name,
    p.place_label ?? p.project_label,
    p.full_path,
    p.branch,
    tv.node.machine_id,
    tv.node.session_id,
    tv.node.default_pool,
    p.agent,
    p.model,
    p.raw_model,
  ]
    .filter(Boolean)
    .join(" ")
    .toLowerCase();
  if (haystack.includes(q)) return true;
  return (tv.children ?? []).some((ch) => matchesProjectedQuery(ch, q));
}

/** Filter already server-sorted trees by server-computed view membership, machine, and instant local search. */
export function filterProjectedTrees(
  trees: readonly SessionTreeView[],
  opts: { view: SessionViewFilter; machine: string; query: string },
): SessionTreeView[] {
  return trees.filter((tv) => {
    if (opts.machine && opts.machine !== "all" && tv.node.machine_id !== opts.machine) {
      return false;
    }
    const p = projectionOf(tv);
    if (opts.view === "attention" && p.bucket !== "attention") return false;
    if (opts.view === "trees" && !p.views?.includes("trees")) return false;
    if (!matchesProjectedQuery(tv, opts.query)) return false;
    return true;
  });
}

function bucketLabel(bucket: SessionViewBucket): string {
  switch (bucket) {
    case "attention":
      return t("session-tree.bucket_attention");
    case "running":
      return t("session-tree.bucket_running");
    case "idle":
      return t("session-tree.bucket_idle");
    case "history":
      return t("session-tree.bucket_history");
  }
}

/** Group already server-sorted SessionTreeViews into UI sections without re-sorting items. */
export function groupProjectedTrees(
  trees: readonly SessionTreeView[],
  groupBy: SessionGroupBy,
  view: SessionViewFilter,
  hasSearchQuery: boolean,
  machineLabel: (id: string) => string,
): SessionSectionGroup[] {
  if (groupBy === "status") {
    const order: SessionViewBucket[] = ["attention", "running", "idle", "history"];
    const byBucket: Record<SessionViewBucket, SessionTreeView[]> = {
      attention: [],
      running: [],
      idle: [],
      history: [],
    };
    for (const tv of trees) {
      byBucket[projectionOf(tv).bucket].push(tv);
    }
    const hasLive = byBucket.attention.length + byBucket.running.length + byBucket.idle.length > 0;
    const sections: SessionSectionGroup[] = [];
    for (const bucket of order) {
      const list = byBucket[bucket];
      if (list.length === 0) continue;
      sections.push({
        id: `status:${bucket}`,
        label: bucketLabel(bucket),
        bucket,
        items: list,
        activeCount: bucket === "running" ? list.length : 0,
        attentionCount: bucket === "attention" ? list.length : 0,
        defaultCollapsed: bucket === "history" && view === "active" && hasLive && !hasSearchQuery,
      });
    }
    return sections;
  }

  const hasLive = trees.some((tv) => projectionOf(tv).live);
  const deferHistory = view === "active" && hasLive && !hasSearchQuery;
  const deferredHistory: SessionTreeView[] = [];
  const map = new Map<string, SessionSectionGroup>();

  // Because `trees` is already server-ordered by (sort_rank asc, sort_at desc),
  // insertion order of groups naturally orders projects/machines by their hottest session first.
  for (const tv of trees) {
    const p = projectionOf(tv);
    if (deferHistory && !p.live) {
      deferredHistory.push(tv);
      continue;
    }
    const key = groupBy === "project" ? p.project_id ?? "" : tv.node.machine_id;
    const label = groupBy === "machine" ? machineLabel(key) : p.project_name || t("lib-todo-tree.unsorted");
    let grp = map.get(key);
    if (!grp) {
      grp = { id: `${groupBy}:${key}`, label, items: [], activeCount: 0, attentionCount: 0 };
      map.set(key, grp);
    }
    grp.items.push(tv);
    if (p.bucket === "running") grp.activeCount++;
    if (p.bucket === "attention") grp.attentionCount++;
  }

  const groups = [...map.values()];
  if (deferredHistory.length > 0) {
    groups.push({
      id: "status:history",
      label: bucketLabel("history"),
      bucket: "history",
      items: deferredHistory,
      activeCount: 0,
      attentionCount: 0,
      defaultCollapsed: true,
    });
  }
  return groups;
}
