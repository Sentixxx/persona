import { useEffect, useState } from "react";
import type { ChatBarPlace, ChatPageProps } from "../../core/module-host";
import { navigate } from "../../lib/router";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import {
  createHubSessionTreeAdapter,
  encodeNodeSegment,
  findNodeInTrees,
  nodeKey,
  type SessionTreeNode,
  type SessionTreeView,
} from "./contracts";

const adapter = createHubSessionTreeAdapter();

/**
 * Native Persona `chat.bar` plugin slot: floats quietly above the Composer inside Persona's real
 * Assistant / Agent chat view whenever the open session belongs to a Session hierarchy, offering
 * clickable multi-level breadcrumb navigation back into any ancestor board.
 */
export function SessionTreeChatBar({ mid, sid, place }: ChatPageProps & { place: ChatBarPlace; take: (taken: boolean) => void }) {
  const [hit, setHit] = useState<{ view: SessionTreeView; ancestors: SessionTreeNode[] } | null>(null);

  useEffect(() => {
    if (place !== "dock" || !mid || !sid) return;
    let active = true;
    adapter
      .listTrees()
      .then((trees) => {
        if (!active) return;
        const found = findNodeInTrees(trees, `${mid}/${sid}`);
        setHit(found ? { view: found.view, ancestors: found.path } : null);
      })
      .catch(() => {
        if (active) setHit(null);
      });
    return () => {
      active = false;
    };
  }, [mid, sid, place]);

  if (place !== "dock" || !hit) return null;
  const n = hit.view.node;
  const segments = hit.ancestors.map(encodeNodeSegment);
  const childCount = hit.view.children?.length ?? 0;

  return (
    <div className="mx-3 mb-1.5 flex items-center justify-between gap-2 rounded-control border border-line bg-surface px-3 py-1.5 text-xs">
      <div className="flex min-w-0 items-center gap-1.5 overflow-x-auto text-ink-2">
        <Icon name="workflow" size={14} className="shrink-0 text-accent" />
        {hit.ancestors.map((a, idx) => (
          <span key={nodeKey(a)} className="flex shrink-0 items-center gap-1">
            {idx > 0 && <Icon name="chevronRight" size={11} className="text-ink-3" />}
            <button
              type="button"
              onClick={() =>
                navigate({
                  name: "module",
                  module: "session-tree",
                  base: "session-tree",
                  path: segments.slice(0, idx + 1),
                })
              }
              className="max-w-[140px] truncate hover:text-ink"
            >
              {a.title || a.session_id}
            </button>
          </span>
        ))}
        <span className="hidden shrink-0 font-mono text-[11px] text-ink-3 sm:inline">
          · d{n.depth}/{n.policy.max_depth} ·{" "}
          {n.workspace.mode === "isolated_worktree" ? `wt:${n.workspace.branch || "isolated"}` : "shared_ro"}
          {n.workspace.dirty ? " · uncommitted" : ""}
        </span>
      </div>
      <Button
        tone="secondary"
        size="sm"
        onClick={() => navigate({ name: "module", module: "session-tree", base: "session-tree", path: segments })}
      >
        Board{childCount > 0 ? ` (${childCount})` : ""}
      </Button>
    </div>
  );
}
