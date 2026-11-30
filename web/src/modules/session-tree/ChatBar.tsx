import { useEffect, useState } from "react";
import "./session-tree.css";
import type { ChatBarPlace, ChatPageProps } from "../../core/module-host";
import { navigate } from "../../lib/router";
import { createHubAssistantBridge, type SessionTreeView } from "./contracts";

const hubBridge = createHubAssistantBridge();

/**
 * Plugs into Persona Core's native Assistant / Agent chat page (`chat.bar` dock slot) with zero Core edits.
 * Shows the session's position in its Session Tree (depth, worktree mode, child rollups) and links straight
 * into the full plugin-assembled Session Tree workspace.
 */
export function SessionTreeChatBar({ mid, sid, place }: ChatPageProps & { place: ChatBarPlace; take: (taken: boolean) => void }) {
  const [view, setView] = useState<SessionTreeView | null>(null);

  useEffect(() => {
    if (place !== "dock" || !mid || !sid) return;
    let active = true;
    hubBridge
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
    <div className="st-chatbar">
      <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 0, overflow: "hidden" }}>
        <span className="st-pill st-pill-issue">
          {n.kind} · d{n.depth}/{n.policy.max_depth}
        </span>
        <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
          {n.workspace.mode === "isolated_worktree"
            ? `worktree ${n.workspace.branch || n.workspace.path || ""}${n.workspace.dirty ? " (uncommitted)" : ""}`
            : "shared_ro"}
        </span>
        <span style={{ color: "var(--st-muted)", whiteSpace: "nowrap" }}>
          · {view.rollup.total} node(s), {view.rollup.in_review ?? 0} in review
        </span>
      </div>
      <button
        type="button"
        onClick={() => navigate({ name: "module", module: "session-tree", base: "session-tree", path: [n.machine_id, n.session_id] })}
        className="st-btn st-btn-primary"
        style={{ padding: "3px 10px", fontSize: 11 }}
      >
        Open Tree
      </button>
    </div>
  );
}
