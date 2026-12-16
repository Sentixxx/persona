// The one place the sidebar decides "is this a Project's manager" and, more broadly, "is this live-tree node one of the
// assistant's own conversations rather than a work session" (docs/assistant/projects.md). A Project is a node in the
// session tree and that node's conversation is its manager: in the live tree it is the root of kind "project", and
// among the 常驻 leaders it is the conversation a project record names as its manager. Both answers come from the hub
// (the tree's node kind and project_id, GET /api/v1/projects, GET /api/v1/assistant), never from a title.
// Every assistant conversation (Main chat, the leaders, each project's manager, the background supervisor) is listed
// under Persona chats; Active sessions lists only work sessions.
// The project list loads lazily through lib/projects.ts so the Projects client stays out of the first screen.
import { useEffect, useSyncExternalStore } from "react";
import type { ProjectManager, ProjectManagerOpenResponse, ProjectRecord } from "./projects";
import type { Route } from "./router";
import { isDormantSessionView, isInactiveSessionView, type SessionTreeView } from "./session-tree-wire";
import type { AssistantInfo } from "./types";
import { chosenManager, onManagerChoice } from "./manager-choice";
import { onHubEvent } from "./store";

/** A live-tree root that is a Project's own node, and so its manager conversation, with the project it stands for. */
export function projectManagerProjectId(tv: Pick<SessionTreeView, "node" | "projection">): string | undefined {
  if (tv.node.kind !== "project") return undefined;
  return tv.projection?.project_id || undefined;
}

/** Projects whose manager lives under its project folder: archived and merged ones have no folder, so their leader
 *  stays wherever leaders are listed. */
function hasFolder(p: Pick<ProjectRecord, "status">): boolean {
  return p.status !== "archived" && p.status !== "merged";
}

/** Every id a project's manager is known by: its direction (the 常驻 id) and its conversation's session. */
export function projectManagerIds(p: ProjectRecord): string[] {
  return [p.master_direction_id, p.manager?.direction_id, p.manager?.session_id, p.manager_session_id].filter((id): id is string => !!id);
}

/** Projects whose manager 常驻 lists: those with a folder (active or paused), in the hub's order. */
export function activeProjects(projects: readonly ProjectRecord[] | null | undefined): ProjectRecord[] {
  return (projects ?? []).filter(hasFolder);
}

/** Every id a project-bound leader is known by, over the projects that have a folder. */
export function projectBoundLeaderIds(projects: readonly ProjectRecord[] | null | undefined): ReadonlySet<string> {
  const out = new Set<string>();
  for (const p of activeProjects(projects)) for (const id of projectManagerIds(p)) out.add(id);
  return out;
}

// ── Active sessions: work sessions only ─────────────────────────────────────────────────────

/** Every conversation id of the assistant's own that a live-tree node can stand for: Main chat, the background
 *  supervisor, the leaders and every Persona conversation the assistant lists. */
export function assistantConversationIds(
  assistant: Pick<AssistantInfo, "main" | "background_supervisor" | "leaders" | "conversations"> | null | undefined,
  projects?: readonly ProjectRecord[] | null,
): ReadonlySet<string> {
  const out = new Set<string>();
  if (assistant?.main) out.add(assistant.main);
  if (assistant?.background_supervisor) out.add(assistant.background_supervisor);
  for (const id of assistant?.leaders ?? []) if (id) out.add(id);
  for (const c of assistant?.conversations ?? []) if (c.session_id) out.add(c.session_id);
  for (const id of projectBoundLeaderIds(projects)) out.add(id);
  return out;
}

/** The one rule for "this live-tree node is an assistant conversation, not a work session": a project node (its
 *  manager) or a node whose conversation is one of the assistant's own. */
export function isAssistantConversationNode(tv: Pick<SessionTreeView, "node">, assistantIds: ReadonlySet<string>): boolean {
  const n = tv.node;
  if (n.kind === "project") return true;
  return assistantIds.has(n.session_id) || (!!n.resume_handle && assistantIds.has(n.resume_handle));
}

/** Active sessions as work sessions only. */
export type WorkSessionForest = {
  /** The roots to list: an assistant conversation's root is replaced by its live children, each with its own subtree,
   *  in the hub's root order (sort rank, then newest first). */
  roots: SessionTreeView[];
  /** The project a lifted root came from, when its parent was a project node. */
  liftedFrom: ReadonlyMap<SessionTreeView, string>;
  /** Each project node (its manager) by project id, for the By project folder heading. */
  projectNodes: ReadonlyMap<string, SessionTreeView>;
};

const sortTime = (tv: SessionTreeView) => {
  const at = tv.projection?.sort_at ? Date.parse(tv.projection.sort_at) : NaN;
  return Number.isNaN(at) ? 0 : at;
};

/** The hub's root order (server/internal/sessiontree/projection.go compareProjectedViews). */
function compareRoots(a: SessionTreeView, b: SessionTreeView): number {
  const ar = a.projection?.sort_rank ?? 5;
  const br = b.projection?.sort_rank ?? 5;
  if (ar !== br) return ar - br;
  const at = sortTime(a);
  const bt = sortTime(b);
  if (at !== bt) return bt - at;
  const atitle = a.projection?.title ?? "";
  const btitle = b.projection?.title ?? "";
  if (atitle !== btitle) return atitle < btitle ? -1 : 1;
  if (a.node.machine_id !== b.node.machine_id) return a.node.machine_id < b.node.machine_id ? -1 : 1;
  return a.node.session_id < b.node.session_id ? -1 : a.node.session_id > b.node.session_id ? 1 : 0;
}

/** Splits the live forest into work sessions: assistant conversations never become rows, and their children are not
 *  lost but take their place at the top level (the live ones and those that ended recently, as the live scope lists
 *  live roots plus roots still inside the dormant grace window). */
export function workSessionForest(trees: readonly SessionTreeView[], assistantIds: ReadonlySet<string>): WorkSessionForest {
  const liftedFrom = new Map<SessionTreeView, string>();
  const projectNodes = new Map<string, SessionTreeView>();
  if (!trees.some((tv) => isAssistantConversationNode(tv, assistantIds))) return { roots: [...trees], liftedFrom, projectNodes };
  const roots: SessionTreeView[] = [];
  const seen = new Set<SessionTreeView>();
  const lift = (tv: SessionTreeView, from: string | undefined) => {
    if (seen.has(tv)) return;
    seen.add(tv);
    if (!isAssistantConversationNode(tv, assistantIds)) {
      roots.push(tv);
      if (from) liftedFrom.set(tv, from);
      return;
    }
    const projectId = projectManagerProjectId(tv);
    if (projectId && !projectNodes.has(projectId)) projectNodes.set(projectId, tv);
    for (const ch of tv.children ?? []) {
      const recentlyEnded = isInactiveSessionView(ch) && !isDormantSessionView(ch);
      if (ch.projection?.live === false && !recentlyEnded) continue;
      lift(ch, projectId ?? from);
    }
  };
  for (const tv of trees) lift(tv, undefined);
  roots.sort(compareRoots);
  return { roots, liftedFrom, projectNodes };
}

/** The manager of a project as the project list last reported it. */
export function projectManagerOf(projects: readonly ProjectRecord[] | null | undefined, projectId: string): ProjectManager | undefined {
  const p = projects?.find((x) => x.id === projectId);
  if (!p) return undefined;
  return p.manager ?? (p.master_direction_id ? { direction_id: p.master_direction_id, state: "not_started" } : undefined);
}

/** Opens a project's manager conversation: straight to it when it has a conversation, otherwise asks the hub to start
 *  or resume it (POST /projects/{id}/manager/open) and then goes there. */
export async function openProjectManagerRoute(projectId: string, known: ProjectManager | undefined, ownerManager?: string): Promise<Route | null> {
  const m = await import("./projects");
  if (known?.machine_id && known.session_id && known.state !== "not_started") {
    return m.projectManagerRoute(known, ownerManager);
  }
  const res: ProjectManagerOpenResponse = await m.openProjectManager(projectId);
  void refreshProjectList();
  return m.projectManagerRoute(m.extractOpenedManager(res, known), ownerManager);
}

// ── The project list, shared by every sidebar reader ────────────────────────────────────────

type Snapshot = { manager: string; projects: readonly ProjectRecord[] | null };

let snapshot: Snapshot = { manager: "", projects: null };
const subs = new Set<() => void>();
let inflight: Promise<void> | null = null;
let again = false;

function publish(next: Snapshot) {
  snapshot = next;
  subs.forEach((s) => s());
}

/** Reads GET /projects for the shown manager; a hub without Projects (or a role that cannot read them) leaves it empty. */
export function refreshProjectList(): Promise<void> {
  if (inflight) {
    again = true;
    return inflight;
  }
  const manager = chosenManager() ?? "";
  inflight = import("./projects")
    .then((m) => m.listProjects())
    .then(
      (projects) => publish({ manager, projects }),
      () => publish({ manager, projects: snapshot.manager === manager ? snapshot.projects : [] }),
    )
    .finally(() => {
      inflight = null;
      if (again) {
        again = false;
        void refreshProjectList();
      }
    });
  return inflight;
}

function subscribe(l: () => void) {
  subs.add(l);
  return () => void subs.delete(l);
}

const get = () => snapshot;

export function currentProjects(snap = snapshot) {
  return snap.manager === (chosenManager() ?? "") ? snap.projects : null;
}

/** The current project list (null until read), read and kept fresh only while `enabled`: on mount, when leaders or
 *  the tree change on the hub, and when the shown manager changes. */
export function useProjectList(enabled: boolean): readonly ProjectRecord[] | null {
  const snap = useSyncExternalStore(subscribe, get, get);
  useEffect(() => {
    if (!enabled) return;
    void refreshProjectList();
    const refresh = () => void refreshProjectList();
    const offs = [onHubEvent("directions", refresh), onHubEvent("hello", refresh), onManagerChoice(refresh)];
    return () => {
      for (const off of offs) off();
    };
  }, [enabled]);
  return enabled ? currentProjects(snap) : null;
}

/** Tests: forget the list. */
export function resetProjectList() {
  snapshot = { manager: "", projects: null };
  inflight = null;
  again = false;
}
