import { useEffect, useState } from "react";
import type { ChatBarPlace, ChatPageProps } from "../../core/module-host";
import { navigate } from "../../lib/router";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { createHubSessionTreeAdapter, type SessionTreeView } from "./contracts";

const adapter = createHubSessionTreeAdapter();

/**
 * Native Persona `chat.bar` plugin slot: floats quietly above the Composer inside Persona's real
 * Assistant / Agent chat view whenever the open session belongs to a Session Tree.
 */
export function SessionTreeChatBar({ mid, sid, place }: ChatPageProps & { place: ChatBarPlace; take: (taken: boolean) => void }) {
  const [view, setView] = useState<SessionTreeView | null>(null);

  useEffect(() => {
    if (place !== "dock" || !mid || !sid) return;
    let active = true;
    adapter
      .getTree(mid, sid)
      .then((res) => {
        if (active) setView(res);
      })
      .catch(() => {
        if (active) setView(null);
      });
    return () => {
      active = false;
    };
  }, [mid, sid, place]);

  if (place !== "dock" || !view) return null;
  const n = view.node;
  return (
    <div className="mx-3 mb-1.5 flex items-center justify-between gap-2 rounded-control border border-line bg-surface px-3 py-1.5 text-xs">
      <div className="flex min-w-0 items-center gap-2 truncate text-ink-2">
        <Icon name="workflow" size={14} className="shrink-0 text-accent" />
        <span className="font-mono text-[11px] text-ink">
          {n.kind} · d{n.depth}/{n.policy.max_depth}
        </span>
        <span className="truncate font-mono text-[11px] text-ink-3">
          {n.workspace.mode === "isolated_worktree" ? `wt:${n.workspace.branch || "isolated"}` : "shared_ro"}
          {n.workspace.dirty ? " · uncommitted" : ""}
        </span>
        <span className="hidden text-ink-3 sm:inline">
          · {view.rollup.total} node(s), {view.rollup.in_review ?? 0} in review
        </span>
      </div>
      <Button
        tone="secondary"
        size="sm"
        onClick={() => navigate({ name: "module", module: "session-tree", base: "session-tree", path: [n.machine_id, n.session_id] })}
      >
        Tree
      </Button>
    </div>
  );
}
