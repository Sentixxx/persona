import { describe, expect, it } from "vitest";
import {
  byLastActivityDesc,
  DORMANT_GRACE_MS,
  isDormantSessionNode,
  isInactiveSessionNode,
  lastActivityMs,
  type SessionProjectionStatus,
  type SessionTreeNode,
  type SessionTreeProjection,
} from "./session-tree-wire";

const NOW = Date.parse("2026-12-16T12:00:00Z");
const HOUR = 60 * 60 * 1000;

function node(state: SessionTreeNode["state"], updatedAgoMs?: number, extra: Partial<SessionTreeNode> = {}) {
  return {
    kind: "session" as const,
    state,
    updated_at: updatedAgoMs === undefined ? undefined : new Date(NOW - updatedAgoMs).toISOString(),
    ...extra,
  };
}

function proj(own: SessionProjectionStatus, extra: Partial<SessionTreeProjection> = {}) {
  return { own_status: own, ...extra };
}

describe("session tree dormant grace window", () => {
  it("keeps a just-ended session visible but inactive", () => {
    const n = node("completed", 5 * 60 * 1000);
    expect(isInactiveSessionNode(n, proj("offline"))).toBe(true);
    expect(isDormantSessionNode(n, proj("offline"), NOW)).toBe(false);
  });

  it("folds an ended session away once the grace window passes", () => {
    expect(isDormantSessionNode(node("completed", DORMANT_GRACE_MS - 1), proj("offline"), NOW)).toBe(false);
    expect(isDormantSessionNode(node("completed", DORMANT_GRACE_MS), proj("offline"), NOW)).toBe(true);
    expect(isDormantSessionNode(node("canceled", 72 * HOUR), proj("offline"), NOW)).toBe(true);
  });

  it("uses the freshest of node and projection activity", () => {
    const n = node("completed", 72 * HOUR);
    const p = proj("offline", { sort_at: new Date(NOW - HOUR).toISOString() });
    expect(lastActivityMs(n, p)).toBe(NOW - HOUR);
    expect(isDormantSessionNode(n, p, NOW)).toBe(false);
  });

  it("treats an archived session as dormant at once", () => {
    expect(isDormantSessionNode(node("archived", 0), proj("offline"), NOW)).toBe(true);
    expect(isDormantSessionNode(node("waiting", 0), proj("offline", { archived: true }), NOW)).toBe(true);
  });

  it("never treats active work as inactive or dormant", () => {
    for (const st of ["working", "needs_you", "error", "unread"] as const) {
      const n = node("completed", 72 * HOUR, { hibernated: true });
      expect(isInactiveSessionNode(n, proj(st, { hibernated: true }))).toBe(false);
      expect(isDormantSessionNode(n, proj(st, { hibernated: true }), NOW)).toBe(false);
    }
    expect(isInactiveSessionNode(node("waiting", 72 * HOUR), proj("idle"))).toBe(false);
  });

  it("applies the grace window to hibernated sessions and ignores project folders", () => {
    expect(isDormantSessionNode(node("waiting", 2 * HOUR), proj("idle", { hibernated: true }), NOW)).toBe(false);
    expect(isDormantSessionNode(node("waiting", 48 * HOUR), proj("idle", { hibernated: true }), NOW)).toBe(true);
    expect(isDormantSessionNode({ kind: "project", state: "completed" }, proj("offline"), NOW)).toBe(false);
  });

  it("treats a node without any timestamp as dormant", () => {
    expect(isDormantSessionNode(node("completed"), proj("offline"), NOW)).toBe(true);
  });

  it("orders views by most recent activity first", () => {
    const older = { node: node("completed", 48 * HOUR) as SessionTreeNode, projection: undefined };
    const newer = { node: node("completed", 30 * HOUR) as SessionTreeNode, projection: undefined };
    expect([older, newer].sort(byLastActivityDesc)).toEqual([newer, older]);
  });
});
