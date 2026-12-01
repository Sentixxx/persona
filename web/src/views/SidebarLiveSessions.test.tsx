// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { sliceVisibleSidebarRoots, type SidebarTreeView } from "./SidebarLiveSessions";

function makeProjectedRoot(
  id: string,
  bucket: "attention" | "running" | "idle",
  children?: SidebarTreeView[],
): SidebarTreeView {
  return {
    node: { machine_id: "devbox", session_id: id, depth: 0, title: id, state: "active" },
    rollup: { total: 1 + (children?.length ?? 0) },
    projection: {
      own_status: bucket === "running" ? "working" : bucket === "attention" ? "needs_you" : "idle",
      status: bucket === "running" ? "working" : bucket === "attention" ? "needs_you" : "idle",
      bucket,
      sort_rank: bucket === "attention" ? 0 : bucket === "running" ? 2 : 4,
      live: true,
      auto_expand: Boolean(children && children.length > 0),
      title: id,
    },
    children,
  };
}

describe("SidebarLiveSessions thin projection renderer", () => {
  it("preserves server order, caps overflow idle rows, and retains active nested sessions", () => {
    const nestedChild = makeProjectedRoot("worker-deep", "idle");
    const trees: SidebarTreeView[] = [
      makeProjectedRoot("needs-1", "attention"),
      makeProjectedRoot("run-1", "running"),
      makeProjectedRoot("idle-1", "idle"),
      makeProjectedRoot("idle-2", "idle"),
      makeProjectedRoot("idle-3", "idle", [nestedChild]),
    ];

    const capped = sliceVisibleSidebarRoots(trees, {
      attentionOnly: false,
      showAllIdle: false,
      activeKey: "s:devbox/worker-deep",
      idleCap: 1,
    });
    // Keeps attention + running + first idle + idle-3 (because its nested child is active).
    expect(capped.visibleRoots.map((t) => t.node.session_id)).toEqual([
      "needs-1",
      "run-1",
      "idle-1",
      "idle-3",
    ]);
    expect(capped.hiddenIdleCount).toBe(1);

    const attention = sliceVisibleSidebarRoots(trees, {
      attentionOnly: true,
      showAllIdle: false,
      activeKey: "",
      idleCap: 1,
    });
    expect(attention.visibleRoots.map((t) => t.node.session_id)).toEqual(["needs-1"]);
  });
});
