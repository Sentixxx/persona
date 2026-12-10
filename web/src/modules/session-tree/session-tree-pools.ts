// Which pools non-project session tree nodes name, for Pools Studio's session-tree panel and its "used by" marks.
import { api } from "../../lib/api";
import type { PoolSlotReference } from "../../lib/pool-slots";
import type { SessionTreeNode, SessionTreeView } from "../../lib/session-tree-wire";

const INACTIVE_STATES = new Set(["archived", "canceled"]);

/** Flattens session tree views into active non-project nodes (project nodes are managed by the Projects panel). */
export function liveSessionTreeNodes(trees: readonly SessionTreeView[]): SessionTreeNode[] {
  const out: SessionTreeNode[] = [];
  const seen = new Set<string>();
  const walk = (view: SessionTreeView) => {
    const n = view.node;
    if (n) {
      const key = `${n.machine_id}:${n.session_id}`;
      if (!seen.has(key)) {
        seen.add(key);
        if (n.kind !== "project" && !INACTIVE_STATES.has(n.state)) {
          out.push(n);
        }
      }
    }
    for (const child of view.children ?? []) walk(child);
  };
  for (const tv of trees) walk(tv);
  return out;
}

export async function fetchLiveSessionTreeNodes(): Promise<SessionTreeNode[]> {
  const res = await api<{ trees?: SessionTreeView[] }>("/sessions/tree?scope=trees&limit=100");
  return liveSessionTreeNodes(res.trees ?? []);
}

export function sessionTreePoolReferences(nodes: readonly SessionTreeNode[]): PoolSlotReference[] {
  return nodes
    .filter((n) => n.default_pool)
    .map((n) => ({ poolId: n.default_pool!, label: n.title || n.session_id }));
}
