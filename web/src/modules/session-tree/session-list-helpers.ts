import type { Session } from "../../lib/types";
import { timeOrNaN } from "../../lib/times";
import {
  flattenTree,
  nodeKey,
  type SessionTreeNode,
  type SessionTreeRollup,
  type SessionTreeState,
  type SessionTreeView,
} from "./contracts";

export type SessionBucket = "attention" | "running" | "idle" | "history";
export type SessionViewFilter = "active" | "attention" | "trees" | "all";
export type SessionGroupBy = "status" | "project" | "machine";

export interface EnrichedSessionItem {
  key: string;
  tree: SessionTreeView;
  live?: Session;
  persisted: boolean;
  bucket: SessionBucket;
  priority: number;
  updatedMs: number;
  updatedISO: string;
  title: string;
  preview: string;
  activity: string;
  projectLabel: string;
  fullPath: string;
  branch: string;
  agentLabel: string;
  /** Meaningful worker/role name (e.g. herdr worker `build-gw-config`), empty for generic CLI defaults. */
  workerName: string;
  isHerdr: boolean;
  shortModel: string;
  contextPct: number | null;
  unread: boolean;
  needsAttention: boolean;
  hasError: boolean;
  isOffline: boolean;
  childCount: number;
  descendantCount: number;
  /** Direct children (both persisted tree children and live herdr/subagent children), recursively enriched. */
  children: EnrichedSessionItem[];
}

export interface SessionSectionGroup {
  id: string;
  label: string;
  bucket?: SessionBucket;
  items: EnrichedSessionItem[];
  activeCount: number;
  attentionCount: number;
  defaultCollapsed?: boolean;
}

/** Strip common Markdown syntax so a 1-line title or preview stays crisp and readable. */
export function cleanSingleLine(raw: string | undefined, maxLen = 140): string {
  if (!raw) return "";
  const cleaned = raw
    .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1")
    .replace(/[`*_~#>]+/g, "")
    .replace(/\s+/g, " ")
    .trim();
  if (cleaned.length <= maxLen) return cleaned;
  return cleaned.slice(0, maxLen - 1).trimEnd() + "…";
}

/** Compact a raw gateway/runtime model ID into a short readable badge. */
export function compactModelName(model: string | undefined): string {
  if (!model) return "";
  let s = model.trim();
  s = s.replace(/^(group\/auto-|auto\/|codex\/|anthropic\/|openai\/|google\/)/i, "");
  s = s.replace(/-\d{8}$/, "");
  return s;
}

/** Extract a meaningful herdr/subagent worker role name while filtering generic CLI names. */
export function extractWorkerName(live?: Session): string {
  const raw = live?.agent_name?.trim() || "";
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

/** Derive a concise workspace/project label from space_name, repo, or working path. */
export function deriveProjectLabel(tree: SessionTreeView, live?: Session): string {
  const space = live?.space_name?.trim();
  if (space) return space;
  const repo = tree.node.repo?.trim();
  if (repo) {
    const parts = repo.replace(/\/+$/, "").split("/");
    return parts[parts.length - 1] || repo;
  }
  const path = (live?.repo_root || live?.workspace_cwd || live?.cwd || tree.node.workspace.path || "").trim();
  if (!path) return "";
  const segs = path.replace(/\/+$/, "").split("/").filter(Boolean);
  if (segs.length === 0) return "";
  const tail = segs[segs.length - 1];
  if (
    (segs.length <= 2 && (segs[0] === "home" || segs[0] === "Users")) ||
    (segs.length <= 3 && segs[0] === "data00" && segs[1] === "home")
  ) {
    return "~";
  }
  return tail;
}

export function hubSessionToTreeState(s: Session): SessionTreeState {
  const st = (s.state || s.status || "").toLowerCase();
  if ((s.pending_interactions ?? 0) > 0 || st === "needs_you" || st === "waiting_approval") return "needs_you";
  if (st === "error" || st === "failed" || Boolean(s.turn_error)) return "failed";
  if (st === "working" || st === "active") return "active";
  if (st === "unread" || s.awaits_reply) return "needs_you";
  if (st === "waiting" || st === "idle") return "waiting";
  if (st === "done" || st === "completed" || st === "offline") return "completed";
  return "waiting";
}

export function hubSessionToTreeNode(s: Session): SessionTreeNode {
  const state = hubSessionToTreeState(s);
  const isolated = Boolean(s.worktree && s.repo_root && s.worktree !== s.repo_root);
  return {
    machine_id: s.machine_id,
    session_id: s.session_id,
    root_machine_id: s.machine_id,
    root_session_id: s.session_id,
    depth: 0,
    kind: "session",
    title: s.title || s.agent_name || s.cwd || s.session_id,
    state,
    updated_at: s.updated_at || s.state_since,
    workspace: {
      mode: isolated ? "isolated_worktree" : "shared_ro",
      path: s.workspace_cwd || s.cwd || "",
      branch: s.branch || undefined,
      auto_commit: false,
    },
    policy: {
      max_depth: 3,
      max_active_children: 4,
      max_tree_active: 12,
      allow_write: true,
      allow_outbound: false,
    },
  };
}

function singleNodeRollup(n: SessionTreeNode): SessionTreeRollup {
  return {
    total: 1,
    active: n.state === "active" ? 1 : 0,
    waiting: n.state === "waiting" ? 1 : 0,
    in_review: n.state === "in_review" ? 1 : 0,
    needs_you: n.state === "needs_you" ? 1 : 0,
    completed: n.state === "completed" ? 1 : 0,
    failed: n.state === "failed" ? 1 : 0,
    canceled: n.state === "canceled" ? 1 : 0,
    isolated_worktrees: n.workspace.mode === "isolated_worktree" ? 1 : 0,
    dirty_worktrees: n.workspace.dirty ? 1 : 0,
    max_depth: n.depth,
    issues: n.kind === "issue" ? 1 : 0,
    projects: n.kind === "project" ? 1 : 0,
  };
}

function mergeRollups(a: SessionTreeRollup, b: SessionTreeRollup): SessionTreeRollup {
  return {
    total: (a.total ?? 0) + (b.total ?? 0),
    active: (a.active ?? 0) + (b.active ?? 0),
    waiting: (a.waiting ?? 0) + (b.waiting ?? 0),
    in_review: (a.in_review ?? 0) + (b.in_review ?? 0),
    needs_you: (a.needs_you ?? 0) + (b.needs_you ?? 0),
    completed: (a.completed ?? 0) + (b.completed ?? 0),
    failed: (a.failed ?? 0) + (b.failed ?? 0),
    canceled: (a.canceled ?? 0) + (b.canceled ?? 0),
    isolated_worktrees: (a.isolated_worktrees ?? 0) + (b.isolated_worktrees ?? 0),
    dirty_worktrees: (a.dirty_worktrees ?? 0) + (b.dirty_worktrees ?? 0),
    max_depth: Math.max(a.max_depth ?? 0, b.max_depth ?? 0),
    issues: (a.issues ?? 0) + (b.issues ?? 0),
    projects: (a.projects ?? 0) + (b.projects ?? 0),
  };
}

function directLiveParentKey(s: Session, hasKey: (k: string) => boolean): string | null {
  const self = `${s.machine_id}/${s.session_id}`;
  const tryKey = (mid: string | undefined, sid: string | undefined): string | null => {
    const m = mid?.trim();
    const id = sid?.trim();
    if (!m || !id) return null;
    const k = `${m}/${id}`;
    if (k === self || !hasKey(k)) return null;
    return k;
  };
  // Direct parent first: herdr-core's `parent_agent_id` preserves multi-level chains
  // (Lead -> Worker -> Reviewer), whereas `folded_under` is flattened to the root.
  return (
    tryKey(s.machine_id, s.parent_agent_id) ||
    tryKey(s.parent_machine_id || s.machine_id, s.parent_session_id) ||
    tryKey(s.machine_id, s.parent_thread_id) ||
    tryKey(s.folded_under_machine_id || s.machine_id, s.folded_under)
  );
}

function classifyItem(tree: SessionTreeView, live?: Session): {
  bucket: SessionBucket;
  priority: number;
  unread: boolean;
  needsAttention: boolean;
  hasError: boolean;
  isOffline: boolean;
} {
  const n = tree.node;
  const rawState = (live?.state || live?.status || "").toLowerCase();
  const isOffline =
    rawState === "offline" ||
    (!live && (n.state === "completed" || n.state === "canceled"));
  const unread = Boolean(live && !live.locallySeen && rawState === "unread");
  const hasPending = (live?.pending_interactions ?? 0) > 0;
  const hasError = n.state === "failed" || rawState === "error" || rawState === "failed" || Boolean(live?.turn_error);
  const inReview = n.state === "in_review" || (tree.rollup.in_review ?? 0) > 0;
  const needsYou =
    (!live && n.state === "needs_you") ||
    rawState === "needs_you" ||
    rawState === "waiting_approval" ||
    hasPending ||
    Boolean(live?.awaits_reply);

  if (needsYou || inReview) {
    return { bucket: "attention", priority: 0, unread, needsAttention: true, hasError, isOffline: false };
  }
  if (hasError && !isOffline) {
    return { bucket: "attention", priority: 1, unread, needsAttention: true, hasError: true, isOffline: false };
  }
  if ((rawState === "working" || (!live && n.state === "active")) && !isOffline) {
    return { bucket: "running", priority: 2, unread, needsAttention: false, hasError, isOffline: false };
  }
  if (unread) {
    return { bucket: "attention", priority: 3, unread: true, needsAttention: true, hasError, isOffline: false };
  }
  if (rawState === "idle" || rawState === "waiting" || (!live && n.state === "waiting")) {
    return { bucket: "idle", priority: 4, unread: false, needsAttention: false, hasError, isOffline: false };
  }
  return { bucket: "history", priority: 5, unread: false, needsAttention: false, hasError, isOffline: true };
}

function resolveUpdatedTime(tree: SessionTreeView, live?: Session): { iso: string; ms: number } {
  const candidates = [live?.updated_at, tree.node.updated_at, live?.activity_at, live?.state_since, tree.node.created_at];
  let bestIso = "";
  let bestMs = 0;
  for (const iso of candidates) {
    if (!iso) continue;
    const ms = timeOrNaN(iso);
    if (Number.isFinite(ms) && ms > bestMs) {
      bestMs = ms;
      bestIso = iso;
    }
  }
  return { iso: bestIso, ms: bestMs };
}

function buildEnrichedRecursive(
  tree: SessionTreeView,
  liveByKey: Map<string, Session>,
  persistedKeys: Set<string>,
): EnrichedSessionItem {
  const n = tree.node;
  const k = nodeKey(n);
  const live = liveByKey.get(k);
  const persisted = persistedKeys.has(k);
  const cls = classifyItem(tree, live);
  const { iso: updatedISO, ms: updatedMs } = resolveUpdatedTime(tree, live);
  const rawTitle = n.title || live?.title || n.session_id;
  const title = cleanSingleLine(rawTitle, 110) || n.session_id;

  const activity = cls.bucket === "running" ? cleanSingleLine(live?.activity, 60) : "";
  const previewRaw =
    (cls.hasError && live?.turn_error) ||
    live?.asks ||
    live?.last_text ||
    n.artifact_summary ||
    n.description ||
    "";
  const preview = cleanSingleLine(previewRaw, 150);

  const projectLabel = deriveProjectLabel(tree, live);
  const fullPath = live?.workspace_cwd || live?.cwd || n.workspace.path || "";
  const branch = live?.branch || n.workspace.branch || "";
  const agentLabel = (live?.agent_label || live?.agent || "").trim();
  const workerName = extractWorkerName(live);
  const isHerdr = Boolean(
    live &&
      (live.host === "herdr-core" ||
        live.host === "herdr" ||
        live.space_kind === "herdr-core" ||
        live.space_kind === "herdr"),
  );
  const shortModel = compactModelName(live?.model || live?.requested_model);

  const ctxTokens = live?.context_tokens ?? 0;
  const ctxWindow = live?.context_window ?? 0;
  const contextPct = ctxTokens > 0 && ctxWindow > 0 ? Math.min(100, Math.round((ctxTokens / ctxWindow) * 100)) : null;

  const enrichedChildren = (tree.children ?? [])
    .map((c) => buildEnrichedRecursive(c, liveByKey, persistedKeys))
    .sort(compareEnrichedItems);

  let priority = cls.priority;
  let bucket = cls.bucket;
  let bestUpdatedMs = updatedMs;
  let bestUpdatedISO = updatedISO;

  // Bubble urgency & recency from active descendants so a Lead with running workers stays prominent.
  for (const ch of enrichedChildren) {
    if (ch.priority < priority) {
      priority = ch.priority;
      bucket = ch.bucket;
    }
    if (ch.updatedMs > bestUpdatedMs) {
      bestUpdatedMs = ch.updatedMs;
      bestUpdatedISO = ch.updatedISO;
    }
  }

  return {
    key: k,
    tree,
    live,
    persisted,
    bucket,
    priority,
    updatedMs: bestUpdatedMs,
    updatedISO: bestUpdatedISO,
    title,
    preview,
    activity,
    projectLabel,
    fullPath,
    branch,
    agentLabel,
    workerName,
    isHerdr,
    shortModel,
    contextPct,
    unread: cls.unread,
    needsAttention: cls.needsAttention,
    hasError: cls.hasError,
    isOffline: cls.isOffline,
    childCount: enrichedChildren.length,
    descendantCount: Math.max(0, (tree.rollup.total ?? 1) - 1),
    children: enrichedChildren,
  };
}

export function compareEnrichedItems(a: EnrichedSessionItem, b: EnrichedSessionItem): number {
  if (a.priority !== b.priority) return a.priority - b.priority;
  if (a.updatedMs !== b.updatedMs) return b.updatedMs - a.updatedMs;
  return a.title.localeCompare(b.title);
}

/**
 * Merge persisted hierarchical trees with live Hub sessions, reconstruct true multi-level
 * herdr (`parent_agent_id`) and subagent (`parent_session_id` / `parent_thread_id` / `folded_under`)
 * SessionTreeView hierarchies, enrich every node with live telemetry, and sort by urgency + recency.
 */
export function mergeAndEnrichRootSessions(
  persistedTrees: readonly SessionTreeView[],
  liveSessions: readonly Session[],
): {
  roots: EnrichedSessionItem[];
  liveByKey: Map<string, Session>;
  allMergedTrees: SessionTreeView[];
} {
  const liveByKey = new Map<string, Session>();
  for (const s of liveSessions) {
    if (!s.machine_id || !s.session_id || s.deleted || s.assistant) continue;
    const k = `${s.machine_id}/${s.session_id}`;
    const existing = liveByKey.get(k);
    if (!existing || (!existing.last_text && s.last_text) || (!existing.model && s.model)) {
      liveByKey.set(k, s);
    }
  }

  // 1. Collect all nodes (persisted + live) into a unified flat map.
  const nodeByKey = new Map<string, SessionTreeNode>();
  const persistedKeys = new Set<string>();
  const persistedParentByKey = new Map<string, string>();

  for (const t of persistedTrees) {
    for (const n of flattenTree(t)) {
      const k = nodeKey(n);
      persistedKeys.add(k);
      nodeByKey.set(k, { ...n });
      if (n.parent_machine_id && n.parent_session_id) {
        persistedParentByKey.set(k, `${n.parent_machine_id}/${n.parent_session_id}`);
      }
    }
  }

  for (const [k, s] of liveByKey.entries()) {
    if (!nodeByKey.has(k)) {
      nodeByKey.set(k, hubSessionToTreeNode(s));
    }
  }

  const hasKey = (k: string) => nodeByKey.has(k);

  // 2. Resolve direct parent for every node (persisted parent wins; else live direct parent).
  const parentOf = new Map<string, string>();
  for (const k of nodeByKey.keys()) {
    const persistedParent = persistedParentByKey.get(k);
    if (persistedParent && persistedParent !== k && hasKey(persistedParent)) {
      parentOf.set(k, persistedParent);
      continue;
    }
    const live = liveByKey.get(k);
    if (live) {
      const liveParent = directLiveParentKey(live, hasKey);
      if (liveParent) {
        parentOf.set(k, liveParent);
      }
    }
  }

  // 3. Cycle-safe depth/root assignment & adjacency map.
  const childrenByParent = new Map<string, string[]>();
  const rootKeys: string[] = [];

  for (const [k, n] of nodeByKey.entries()) {
    const seen = new Set<string>([k]);
    let pk = parentOf.get(k);
    let depth = 0;
    let rootKey = k;
    let cyclic = false;
    let step = pk;
    while (step) {
      if (seen.has(step)) {
        cyclic = true;
        break;
      }
      seen.add(step);
      depth++;
      rootKey = step;
      step = parentOf.get(step);
    }
    if (cyclic) {
      pk = undefined;
      depth = 0;
      rootKey = k;
    }
    const [rootMid, rootSid] = rootKey.split("/");
    if (pk) {
      const [pm, ps] = pk.split("/");
      n.parent_machine_id = pm;
      n.parent_session_id = ps;
      n.root_machine_id = rootMid;
      n.root_session_id = rootSid;
      n.depth = depth;
      const list = childrenByParent.get(pk);
      if (list) list.push(k);
      else childrenByParent.set(pk, [k]);
    } else {
      n.parent_machine_id = undefined;
      n.parent_session_id = undefined;
      n.root_machine_id = n.machine_id;
      n.root_session_id = n.session_id;
      n.depth = 0;
      rootKeys.push(k);
    }
  }

  // 4. Build true recursive SessionTreeView trees with accurate rollups.
  const builtKeys = new Set<string>();
  const buildView = (k: string): SessionTreeView => {
    builtKeys.add(k);
    const n = nodeByKey.get(k)!;
    let rollup = singleNodeRollup(n);
    const childKeys = childrenByParent.get(k) ?? [];
    const childViews: SessionTreeView[] = [];
    for (const ck of childKeys) {
      if (builtKeys.has(ck)) continue;
      const cv = buildView(ck);
      childViews.push(cv);
      rollup = mergeRollups(rollup, cv.rollup);
    }
    return {
      node: n,
      rollup,
      children: childViews.length > 0 ? childViews : undefined,
    };
  };

  const allMergedTrees = rootKeys.map((rk) => buildView(rk));
  const roots = allMergedTrees
    .map((tv) => buildEnrichedRecursive(tv, liveByKey, persistedKeys))
    .sort(compareEnrichedItems);

  return { roots, liveByKey, allMergedTrees };
}

export function matchesSessionQuery(item: EnrichedSessionItem, rawQuery: string): boolean {
  const q = rawQuery.trim().toLowerCase();
  if (!q) return true;
  const haystack = [
    item.title,
    item.workerName,
    item.preview,
    item.activity,
    item.projectLabel,
    item.fullPath,
    item.branch,
    item.tree.node.machine_id,
    item.tree.node.session_id,
    item.tree.node.default_pool,
    item.agentLabel,
    item.shortModel,
  ]
    .filter(Boolean)
    .join(" ")
    .toLowerCase();
  if (haystack.includes(q)) return true;
  return item.children.some((c) => matchesSessionQuery(c, q));
}

export function filterEnrichedSessions(
  items: readonly EnrichedSessionItem[],
  opts: { view: SessionViewFilter; machine: string; query: string },
): EnrichedSessionItem[] {
  return items.filter((item) => {
    if (opts.machine && opts.machine !== "all" && item.tree.node.machine_id !== opts.machine) {
      return false;
    }
    if (opts.view === "attention" && item.bucket !== "attention") return false;
    if (opts.view === "trees") {
      const hasDirs = (item.tree.node.directories?.length ?? 0) > 0;
      if (!hasDirs && item.childCount === 0 && !item.persisted) return false;
    }
    if (!matchesSessionQuery(item, opts.query)) return false;
    return true;
  });
}

const BUCKET_META: Record<SessionBucket, { label: string }> = {
  attention: { label: "待处理" },
  running: { label: "运行中" },
  idle: { label: "在线空闲" },
  history: { label: "历史与离线" },
};

export function groupEnrichedSessions(
  items: readonly EnrichedSessionItem[],
  groupBy: SessionGroupBy,
  view: SessionViewFilter,
  hasSearchQuery: boolean,
  machineLabel: (id: string) => string,
): SessionSectionGroup[] {
  if (groupBy === "status") {
    const order: SessionBucket[] = ["attention", "running", "idle", "history"];
    const byBucket: Record<SessionBucket, EnrichedSessionItem[]> = {
      attention: [],
      running: [],
      idle: [],
      history: [],
    };
    for (const item of items) byBucket[item.bucket].push(item);

    const hasLiveItems = byBucket.attention.length + byBucket.running.length + byBucket.idle.length > 0;
    const sections: SessionSectionGroup[] = [];
    for (const bucket of order) {
      const list = byBucket[bucket];
      if (list.length === 0) continue;
      sections.push({
        id: `status:${bucket}`,
        label: BUCKET_META[bucket].label,
        bucket,
        items: list,
        activeCount: bucket === "running" ? list.length : 0,
        attentionCount: bucket === "attention" ? list.length : 0,
        defaultCollapsed: bucket === "history" && view === "active" && hasLiveItems && !hasSearchQuery,
      });
    }
    return sections;
  }

  const hasLiveItems = items.some((it) => it.bucket !== "history");
  const deferHistory = view === "active" && hasLiveItems && !hasSearchQuery;
  const deferredHistory: EnrichedSessionItem[] = [];

  const map = new Map<string, SessionSectionGroup>();
  for (const item of items) {
    if (deferHistory && item.bucket === "history") {
      deferredHistory.push(item);
      continue;
    }
    const key =
      groupBy === "project"
        ? item.projectLabel || "未归属目录"
        : item.tree.node.machine_id;
    const label = groupBy === "machine" ? machineLabel(key) : key;
    let grp = map.get(key);
    if (!grp) {
      grp = {
        id: `${groupBy}:${key}`,
        label,
        items: [],
        activeCount: 0,
        attentionCount: 0,
      };
      map.set(key, grp);
    }
    grp.items.push(item);
    if (item.bucket === "running") grp.activeCount++;
    if (item.bucket === "attention") grp.attentionCount++;
  }

  const groups = [...map.values()];
  groups.sort((a, b) => {
    const aBest = a.items[0];
    const bBest = b.items[0];
    if (aBest.priority !== bBest.priority) return aBest.priority - bBest.priority;
    if (aBest.updatedMs !== bBest.updatedMs) return bBest.updatedMs - aBest.updatedMs;
    return b.items.length - a.items.length;
  });
  if (deferredHistory.length > 0) {
    groups.push({
      id: "status:history",
      label: BUCKET_META.history.label,
      bucket: "history",
      items: deferredHistory,
      activeCount: 0,
      attentionCount: 0,
      defaultCollapsed: true,
    });
  }
  return groups;
}
