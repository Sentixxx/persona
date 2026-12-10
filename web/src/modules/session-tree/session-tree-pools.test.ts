import { describe, expect, it } from "vitest";
import type { SessionTreeView } from "../../lib/session-tree-wire";
import { SESSION_TREE_POOLS_PANEL } from "./pool-slots";
import { liveSessionTreeNodes, sessionTreePoolReferences } from "./session-tree-pools";

const view = (
  session_id: string,
  kind: "project" | "issue" | "session",
  state: "active" | "archived" | "canceled",
  default_pool?: string,
  children?: SessionTreeView[],
): SessionTreeView =>
  ({
    node: {
      machine_id: "m1",
      session_id,
      root_machine_id: "m1",
      root_session_id: session_id,
      depth: 0,
      kind,
      title: session_id.toUpperCase(),
      state,
      ...(default_pool ? { default_pool } : {}),
      workspace: { mode: "shared_ro" },
      policy: { max_depth: 3, max_active_children: 3, max_tree_active: 10, allow_write: true },
    },
    children,
  }) as unknown as SessionTreeView;

describe("session-tree pool slots", () => {
  it("registers a work panel owned by the session-tree module", () => {
    expect(SESSION_TREE_POOLS_PANEL).toMatchObject({
      id: "session-tree.default_pool",
      ownerModule: "session-tree",
      group: "work",
    });
  });

  it("extracts active non-project nodes and their pool references", () => {
    const trees = [
      view("proj-1", "project", "active", "p-proj", [
        view("issue-1", "issue", "active", "p-issue"),
        view("sess-archived", "session", "archived", "p-old"),
      ]),
      view("sess-root", "session", "active"),
    ];
    const nodes = liveSessionTreeNodes(trees);
    expect(nodes.map((n) => n.session_id)).toEqual(["issue-1", "sess-root"]);
    expect(sessionTreePoolReferences(nodes)).toEqual([{ poolId: "p-issue", label: "ISSUE-1" }]);
  });
});
