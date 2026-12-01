// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import type { Session } from "../lib/types";
import { buildSidebarLiveForest } from "./SidebarLiveSessions";

describe("SidebarLiveSessions", () => {
  it("reconstructs multi-level herdr hierarchies, filters offline noise, and sorts by urgency", () => {
    const sessions: Session[] = [
      {
        machine_id: "devbox",
        session_id: "offline-old",
        title: "Old offline codex log",
        cwd: "/repo/old",
        status: "offline",
        state: "offline",
        updated_at: "2026-11-28T10:00:00Z",
      },
      {
        machine_id: "devbox",
        session_id: "lead-1",
        title: "aiden-kit refactor",
        cwd: "/repo/aiden-kit",
        space_name: "aiden-kit",
        status: "idle",
        state: "idle",
        host: "herdr-core",
        updated_at: "2026-12-01T07:00:00Z",
      },
      {
        machine_id: "devbox",
        session_id: "worker-1",
        title: "Build gateway config",
        agent_name: "build-gw-config",
        cwd: "/wt/gw",
        status: "working",
        state: "working",
        activity: "Running tests",
        host: "herdr-core",
        parent_agent_id: "lead-1",
        folded_under: "lead-1",
        updated_at: "2026-12-01T07:30:00Z",
      },
      {
        machine_id: "devbox",
        session_id: "review-1",
        title: "Review gateway config",
        agent_name: "review-gwconfig",
        cwd: "/wt/gw",
        status: "idle",
        state: "idle",
        host: "herdr-core",
        parent_agent_id: "worker-1",
        folded_under: "lead-1",
        updated_at: "2026-12-01T07:25:00Z",
      },
      {
        machine_id: "local",
        session_id: "needs-1",
        title: "Approval needed",
        cwd: "/repo/wksp",
        space_name: "wksp",
        status: "needs_you",
        state: "needs_you",
        pending_interactions: 1,
        asks: "Approve migration?",
        updated_at: "2026-12-01T07:20:00Z",
      },
    ];

    const forest = buildSidebarLiveForest(sessions);
    // offline-old is excluded from live roots; totalCount keeps all 5 for the workbench link.
    expect(forest.totalCount).toBe(5);
    expect(forest.runningCount).toBe(1);
    expect(forest.attentionCount).toBe(1);
    // needs-1 (priority 0) comes first, then lead-1 (bubbled to running priority 2 from worker-1).
    expect(forest.roots.map((r) => r.session.session_id)).toEqual(["needs-1", "lead-1"]);

    const lead = forest.roots[1];
    expect(lead.bucket).toBe("running");
    expect(lead.descendantCount).toBe(2);
    expect(lead.children).toHaveLength(1);
    expect(lead.children[0].workerName).toBe("build-gw-config");
    expect(lead.children[0].activity).toBe("Running tests");
    expect(lead.children[0].children).toHaveLength(1);
    expect(lead.children[0].children[0].workerName).toBe("review-gwconfig");
  });

  it("recognizes paging-hub session.children rollup before child rows are fetched", () => {
    const pagingRoots: Session[] = [
      {
        machine_id: "devbox",
        session_id: "lead-paged",
        title: "Paged herdr lead",
        cwd: "/repo/aiden-kit",
        status: "idle",
        state: "idle",
        children: { total: 4, working: 1, sides: 4, sides_working: 1, sides_unread: 2 },
        updated_at: "2026-12-01T07:00:00Z",
      },
    ];
    const forest = buildSidebarLiveForest(pagingRoots);
    expect(forest.roots).toHaveLength(1);
    const lead = forest.roots[0];
    expect(lead.descendantCount).toBe(4);
    expect(lead.hasHotChildren).toBe(true);
    expect(lead.bucket).toBe("running");
  });
});
