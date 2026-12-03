// The one place the sidebar decides "is this a Project's manager" (docs/assistant/projects.md). A Project is a node in
// the session tree and that node's conversation is its manager: in the live tree it is the root of kind "project", and
// among the 常驻 leaders it is the conversation a project record names as its manager. Both answers come from the hub
// (the tree's node kind and project_id, GET /api/v1/projects), never from a title.
// The project list loads lazily through lib/projects.ts so the Projects client stays out of the first screen.
import { useEffect, useSyncExternalStore } from "react";
import type { ProjectManager, ProjectManagerOpenResponse, ProjectRecord } from "./projects";
import type { Route } from "./router";
import type { SessionTreeView } from "./session-tree-wire";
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

/** Every id a project-bound leader is known by: its direction (the 常驻 id) and its conversation's session. */
export function projectBoundLeaderIds(projects: readonly ProjectRecord[] | null | undefined): ReadonlySet<string> {
  const out = new Set<string>();
  for (const p of projects ?? []) {
    if (!hasFolder(p)) continue;
    for (const id of [p.master_direction_id, p.manager?.direction_id, p.manager?.session_id, p.manager_session_id]) {
      if (id) out.add(id);
    }
  }
  return out;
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
  return enabled && snap.manager === (chosenManager() ?? "") ? snap.projects : null;
}

/** Tests: forget the list. */
export function resetProjectList() {
  snapshot = { manager: "", projects: null };
  inflight = null;
  again = false;
}
