// Shared human-readable label resolvers for SessionTree nodes, root pickers, and Todo/Inbox agent links.
// Lives in src/lib/ so Core views and feature modules share one single rule without violating module boundaries.
import { baseName } from "./format";
import type { SessionTreeNode, SessionTreeView } from "./session-tree-wire";
import type { Machine, Session } from "./types";

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const HEX_ID_RE = /^[0-9a-f]{24,}$/i;

export interface SessionLabelLookupContext {
  sessions?: Record<string, Session[]>;
  sessionSummaries?: Session[];
  machines?: Machine[];
}

export function shortSessionId(sessionId: string): string {
  const trimmed = sessionId.trim();
  return trimmed.length > 8 ? trimmed.slice(0, 8) : trimmed;
}

export function isOpaqueSessionTitle(candidate: string | undefined, sessionId: string): boolean {
  const value = candidate?.trim() ?? "";
  if (!value) return true;
  if (value === sessionId.trim()) return true;
  return UUID_RE.test(value) || HEX_ID_RE.test(value);
}

function truncateText(text: string, maxLen: number): string {
  const single = text.replace(/\s+/g, " ").trim();
  if (single.length <= maxLen) return single;
  return `${single.slice(0, maxLen - 1)}…`;
}

function findLiveSession(
  ref: { machine_id: string; session_id: string; resume_handle?: string },
  ctx?: SessionLabelLookupContext,
): Session | undefined {
  if (!ctx) return undefined;
  const sid = ref.resume_handle || ref.session_id;
  const byMachine = ctx.sessions?.[ref.machine_id];
  if (byMachine) {
    const hit = byMachine.find((s) => s.session_id === sid || s.session_id === ref.session_id);
    if (hit) return hit;
  }
  return ctx.sessionSummaries?.find(
    (s) => s.machine_id === ref.machine_id && (s.session_id === sid || s.session_id === ref.session_id),
  );
}

function machineDisplayName(machineId: string, ctx?: SessionLabelLookupContext): string {
  const found = ctx?.machines?.find((m) => m.id === machineId);
  return found?.name?.trim() || machineId;
}

/** Human-readable display title for a SessionTreeNode (or ancestor/root node). */
export function resolveNodeDisplayTitle(
  node: Pick<SessionTreeNode, "machine_id" | "session_id" | "resume_handle" | "title"> & {
    workspace?: Partial<SessionTreeNode["workspace"]>;
  },
  ctx?: SessionLabelLookupContext,
): string {
  const live = findLiveSession(node, ctx);
  if (!isOpaqueSessionTitle(live?.title, node.session_id)) {
    return truncateText(live!.title!, 72);
  }
  if (!isOpaqueSessionTitle(node.title, node.session_id)) {
    return truncateText(node.title!, 72);
  }
  const folder = baseName(live?.workspace_cwd || live?.cwd || node.workspace?.path || node.workspace?.base_cwd || "");
  if (folder) {
    return `${folder} (${shortSessionId(node.session_id)})`;
  }
  return `未命名会话 (${shortSessionId(node.session_id)})`;
}

/** Human-readable display title for a lightweight agent link (e.g. TodoAgent or InboxTaskLink). */
export function resolveAgentLinkTitle(
  agent: { machine_id: string; session_id: string; title?: string; cwd?: string },
  ctx?: SessionLabelLookupContext,
): string {
  const live = findLiveSession(agent, ctx);
  if (!isOpaqueSessionTitle(live?.title, agent.session_id)) {
    return truncateText(live!.title!, 72);
  }
  if (!isOpaqueSessionTitle(agent.title, agent.session_id)) {
    return truncateText(agent.title!, 72);
  }
  const folder = baseName(live?.workspace_cwd || live?.cwd || agent.cwd || "");
  if (folder) {
    return `${folder} (${shortSessionId(agent.session_id)})`;
  }
  return `未命名会话 (${shortSessionId(agent.session_id)})`;
}

/** Resolves a SessionTreeView into a readable picker title + rich `<option>` label. */
export function resolveRootOption(
  tv: SessionTreeView,
  ctx?: SessionLabelLookupContext,
): { title: string; hasReadableTitle: boolean; optionLabel: string } {
  const n = tv.node;
  const p = tv.projection;
  const live = findLiveSession(n, ctx);

  const rawTitle =
    (!isOpaqueSessionTitle(live?.title, n.session_id) ? live?.title : undefined) ||
    (!isOpaqueSessionTitle(p?.title, n.session_id) ? p?.title : undefined) ||
    (!isOpaqueSessionTitle(n.title, n.session_id) ? n.title : undefined);

  const place =
    p?.project_name?.trim() ||
    p?.place_label?.trim() ||
    p?.project_label?.trim() ||
    baseName(p?.full_path || live?.workspace_cwd || live?.cwd || n.workspace?.path || n.workspace?.base_cwd || "");

  const preview = p?.preview?.trim() || n.description?.trim() || "";

  let title = "";
  let hasReadableTitle = false;
  if (rawTitle) {
    title = truncateText(rawTitle, 64);
    hasReadableTitle = true;
  } else if (place) {
    title = `${truncateText(place, 48)} (${shortSessionId(n.session_id)})`;
    hasReadableTitle = true;
  } else if (preview) {
    title = truncateText(preview, 48);
    hasReadableTitle = true;
  } else {
    title = `未命名会话 (${shortSessionId(n.session_id)})`;
  }

  const prefix = n.kind === "project" ? "[项目] " : "";
  const parts: string[] = [`${prefix}${title}`];
  if (place && place !== title && !title.includes(place)) {
    parts.push(truncateText(place, 32));
  }
  const machineLabel = machineDisplayName(n.machine_id, ctx);
  if (machineLabel) {
    parts.push(machineLabel);
  }
  const dirCount = n.directories?.length ?? 0;
  const suffix = dirCount > 0 ? ` [${dirCount} 目录]` : "";
  return {
    title,
    hasReadableTitle,
    optionLabel: `${parts.join(" · ")}${suffix}`,
  };
}
