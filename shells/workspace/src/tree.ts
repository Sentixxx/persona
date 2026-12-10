import type { DisclosureNode } from "./types";

export interface TreeRow { node: DisclosureNode; depth: number; hasChildren: boolean; expanded: boolean }

/** Flat nodes -> visible indented rows. Orphans (unknown/cyclic parents) become roots; input order is kept. */
export function buildTree(nodes: DisclosureNode[], expandedOverride: Record<string, boolean> = {}): TreeRow[] {
  const byKey = new Map<string, DisclosureNode>();
  for (const n of nodes) if (!byKey.has(n.key)) byKey.set(n.key, n);
  const children = new Map<string, DisclosureNode[]>();
  const roots: DisclosureNode[] = [];
  for (const n of byKey.values()) {
    const p = n.parent_id;
    if (p && p !== n.key && byKey.has(p) && !cyclic(byKey, n)) {
      const list = children.get(p) ?? [];
      list.push(n);
      children.set(p, list);
    } else roots.push(n);
  }
  const out: TreeRow[] = [];
  const walk = (n: DisclosureNode, depth: number) => {
    const kids = children.get(n.key) ?? [];
    const hasChildren = kids.length > 0 || n.expandable === true;
    const expanded = hasChildren && (expandedOverride[n.key] ?? n.default_expanded ?? false);
    out.push({ node: n, depth, hasChildren, expanded });
    if (expanded) for (const k of kids) walk(k, depth + 1);
  };
  for (const r of roots) walk(r, 0);
  return out;
}

function cyclic(byKey: Map<string, DisclosureNode>, n: DisclosureNode): boolean {
  const seen = new Set([n.key]);
  let cur = n.parent_id;
  while (cur) {
    if (seen.has(cur)) return true;
    seen.add(cur);
    cur = byKey.get(cur)?.parent_id;
  }
  return false;
}
