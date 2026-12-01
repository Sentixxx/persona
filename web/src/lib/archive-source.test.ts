// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it } from "vitest";
import { initI18n } from "../i18n";
import { formatArchiveSource } from "./archive-source";
import { compileSearchAsCode, DEFAULT_DIMENSION_FILTERS, NO_FACETS, parseSearchQuery } from "./agent-chatlist-filter";
import { listedAgents } from "./sessions";
import { archivedNow, noteArchived, noteArchivedList } from "./agent-archives";
import { getState, reset, upsertSession } from "./store";
import ArchivedNotice from "../ui/ArchivedNotice";
import { SessionInfoDialog } from "../views/chat/SessionInfoDialog";
import type { Session } from "./types";

const baseSession = (patch: Partial<Session> = {}): Session => ({
  machine_id: "box",
  session_id: "sess-archived-1",
  title: "Archived work",
  cwd: "/work/repo",
  status: "offline",
  state: "offline",
  agent: "codex",
  archived: true,
  archive_changed_at: "2026-11-20T12:00:00Z",
  archive_source: { kind: "user", action: "archive_close", client: "ios-app", device: "Phone" },
  ...patch,
});

afterEach(async () => {
  await initI18n("en");
  noteArchivedList([]);
  reset();
});

describe("archive provenance formatting and UI", () => {
  it("formats every archive source kind in en, zh-Hans and ja", async () => {
    await initI18n("en");
    expect(formatArchiveSource({ kind: "user", action: "archive", client: "web", device: "Browser" })).toBe("Archived on Web · Browser");
    expect(formatArchiveSource({ kind: "user", action: "archive_close", client: "ios-app", device: "Phone" })).toBe("Closed and archived on iOS · Phone");
    expect(formatArchiveSource({ kind: "user", action: "force_archive", client: "android" })).toBe("Force-archived on Android");
    expect(formatArchiveSource({ kind: "space_close", client: "web" })).toBe("Archived by Close Space on Web");
    expect(formatArchiveSource({ kind: "assistant", tool: "agent_archive", session_id: "conv1" })).toBe("Archived by assistant (agent_archive)");
    expect(formatArchiveSource({ kind: "idle_api", extension: "sweeper", reason: "idle 2h" })).toBe("Archived by extension “sweeper”");
    expect(formatArchiveSource({ kind: "auto_closed" })).toBe("Auto-archived after being closed");
    expect(formatArchiveSource({ kind: "task_retired", todo_id: "todo_1" })).toBe("Auto-archived after linked task finished");
    expect(formatArchiveSource({ kind: "auto_active" })).toBe("Auto-restored on new activity");
    expect(formatArchiveSource(undefined)).toBe("");

    await initI18n("zh-Hans");
    expect(formatArchiveSource({ kind: "task_retired", todo_id: "todo_1" })).toBe("关联任务完成后自动归档");
    expect(formatArchiveSource({ kind: "user", action: "archive", client: "ios-app", device: "Phone" })).toBe("在iOS App · Phone手动归档");

    await initI18n("ja");
    expect(formatArchiveSource({ kind: "task_retired", todo_id: "todo_1" })).toBe("関連タスク完了後に自動アーカイブ");
  });

  it("excludes archived rows from listedAgents, supports is:archived, and clears archived state on restore", () => {
    const active = baseSession({ session_id: "active-1", archived: false, status: "idle", state: "idle" });
    const archived = baseSession({ session_id: "arch-1", archived: true });
    expect(listedAgents([active, archived]).map((s) => s.session_id)).toEqual(["active-1"]);

    const parsed = parseSearchQuery("is:archived deploy");
    expect(parsed.archived).toBe(true);
    expect(parsed.terms).toEqual(["deploy"]);
    const plan = compileSearchAsCode("is:archived", { ...DEFAULT_DIMENSION_FILTERS, query: "is:archived" }, NO_FACETS);
    const ctx = { machines: [], pins: { sessions: [], workspaces: [], spaces: [] }, interactions: [], now: Date.now() };
    expect(plan.predicates.every((p) => p(archived, ctx))).toBe(true);
    expect(plan.predicates.every((p) => p(active, ctx))).toBe(false);

    upsertSession(archived);
    expect(archivedNow("box", "arch-1")).toBe(true);
    noteArchived(archived, false);
    expect(archivedNow("box", "arch-1")).toBe(false);
    expect(getState().sessions.box?.find((s) => s.session_id === "arch-1")?.archived).toBe(false);
  });

  it("renders archive source in ArchivedNotice and SessionInfoDialog", async () => {
    await initI18n("en");
    const session = baseSession({
      archive_source: { kind: "task_retired", action: "task_retired", todo_id: "todo_retire99" },
      read_only_reason: "Linked task finished",
    });
    const noticeHtml = renderToStaticMarkup(createElement(ArchivedNotice, { session }));
    expect(noticeHtml).toContain("Linked task finished");
    expect(noticeHtml).toContain("Auto-archived after linked task finished");
    expect(noticeHtml).toContain("Restore");

    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    try {
      act(() => {
        root.render(createElement(SessionInfoDialog, {
          session,
          machineName: "Workstation",
          open: true,
          onClose: () => {},
          info: {
            session_id: session.session_id,
            cwd: "/work/repo",
            archived: true,
            archive_changed_at: session.archive_changed_at,
            archive_source: session.archive_source,
          },
          renderDelegated: () => null,
        }));
      });
      const dialogText = document.body.textContent ?? "";
      expect(dialogText).toContain("Archive");
      expect(dialogText).toContain("Auto-archived after linked task finished");
      expect(dialogText).toContain("todo_retire99");
    } finally {
      act(() => root.unmount());
      host.remove();
    }
  });
});
