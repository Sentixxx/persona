import { describe, expect, it, vi } from "vitest";

vi.mock("./store", () => ({ onHubEvent: () => () => {} }));

import { workSessionForest } from "./project-managers";
import type { SessionTreeView } from "./session-tree-wire";

function view(id: string, kind: "project" | "session", opts: { live: boolean; ended?: boolean; agoMs?: number; children?: SessionTreeView[] }): SessionTreeView {
  return {
    node: {
      machine_id: "devbox",
      session_id: id,
      root_machine_id: "devbox",
      root_session_id: "proj",
      depth: kind === "project" ? 0 : 1,
      kind,
      state: opts.ended ? "completed" : "active",
      workspace: { mode: "shared_ro" },
      policy: { max_depth: 3, max_active_children: 4, max_tree_active: 12, allow_write: true },
    },
    rollup: { total: 1 },
    projection: {
      own_status: opts.ended ? "offline" : "working",
      status: opts.ended ? "offline" : "working",
      bucket: opts.ended ? "history" : "running",
      sort_rank: opts.ended ? 5 : 2,
      live: opts.live,
      project_id: kind === "project" ? "p1" : undefined,
      sort_at: opts.agoMs === undefined ? undefined : new Date(Date.now() - opts.agoMs).toISOString(),
    },
    children: opts.children,
  };
}

describe("workSessionForest", () => {
  it("lifts a project's live and recently ended children but drops dormant ones", () => {
    const working = view("working", "session", { live: true, agoMs: 0 });
    const justEnded = view("just-ended", "session", { live: false, ended: true, agoMs: 10 * 60 * 1000 });
    const longEnded = view("long-ended", "session", { live: false, ended: true, agoMs: 3 * 24 * 60 * 60 * 1000 });
    const project = view("proj", "project", { live: true, agoMs: 0, children: [working, justEnded, longEnded] });
    const forest = workSessionForest([project], new Set());
    expect(forest.roots.map((tv) => tv.node.session_id).sort()).toEqual(["just-ended", "working"]);
    expect(forest.liftedFrom.get(justEnded)).toBe("p1");
  });
});
