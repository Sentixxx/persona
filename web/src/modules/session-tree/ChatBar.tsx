import { useEffect, useState } from "react";
import type { ChatBarPlace, ChatPageProps } from "../../core/module-host";
import { t } from "../../i18n";
import { navigate } from "../../lib/router";
import { resolveNodeDisplayTitle } from "../../lib/session-tree-labels";
import { getState } from "../../lib/store";
import { onHubEvent } from "../../lib/store";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import {
  createHubSessionTreeAdapter,
  encodeNodeSegment,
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
    const load = () => {
      adapter
        .getTree(mid, sid)
        .then((view) => {
          if (!active) return;
          const ancestors = view.ancestors && view.ancestors.length > 0 ? view.ancestors : [view.node];
          const isInHierarchy =
            Boolean(view.projection?.persisted) ||
            ancestors.length > 1 ||
            (view.children?.length ?? 0) > 0 ||
            (view.node.directories?.length ?? 0) > 0;
          setHit(isInHierarchy ? { view, ancestors } : null);
        })
        .catch(() => {
          if (active) setHit(null);
        });
    };
    load();
    const off = onHubEvent("session_tree", load);
    return () => {
      active = false;
      off();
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
              {resolveNodeDisplayTitle(a, getState())}
            </button>
          </span>
        ))}
        <span className="hidden shrink-0 font-mono text-[11px] text-ink-3 sm:inline">
          {t("session-tree.chatbar_meta", {
            depth: n.depth,
            maxDepth: n.policy.max_depth,
            workspace:
              n.workspace.mode === "isolated_worktree"
                ? t("session-tree.workspace_worktree", {
                    branch: n.workspace.branch || t("session-tree.workspace_worktree_default"),
                  })
                : t("session-tree.workspace_shared_ro"),
          })}
          {n.workspace.dirty ? t("session-tree.chatbar_dirty") : ""}
        </span>
      </div>
      <Button
        tone="secondary"
        size="sm"
        onClick={() => navigate({ name: "session", mid, sid, view: "board" })}
      >
        {childCount > 0 ? t("session-tree.chatbar_board_count", { count: childCount }) : t("session-tree.chatbar_board")}
      </Button>
    </div>
  );
}
