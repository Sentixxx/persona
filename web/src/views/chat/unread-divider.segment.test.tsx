// @vitest-environment jsdom
// Where the unread divider lands inside an exchange (SegmentView `unreadAfter`), drawn through the real ChatLineView.
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeAll, describe, expect, it } from "vitest";
import { initI18n } from "../../i18n";
import { chatLines } from "../../lib/turns";
import type { FeedItem } from "../../lib/feed";
import type { Item } from "../../lib/types";
import { ChatLineView } from "./Lines";
import { assistantRowUnread, firstUnread, lineUnread } from "./unread-divider";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SEEN = Date.parse("2026-12-01T09:21:00Z");
const expandFold = async () => {};
let seq = 0;
const user = (text: string, ts?: string): Item => ({ id: `${++seq}#0`, seq, role: "user", kind: "text", text, ts });
const reply = (text: string, ts?: string): Item => ({ id: `${++seq}#0`, seq, role: "assistant", kind: "text", text, ts });

let root: ReturnType<typeof createRoot> | undefined;
afterEach(() => act(() => root?.unmount()));
beforeAll(() => initI18n("en"));

/** Draws the transcript as ChatView does: the exchange the rows pick holds the divider. Returns the page's text with
 *  the divider written as `|DIVIDER|`, and how many dividers there are. */
async function draw(items: Item[], seenAt: number | undefined = SEEN) {
  const lines = chatLines(items);
  const row = firstUnread(lines.map((l) => ({ id: l.id, ...lineUnread(l) })), seenAt ?? undefined);
  const host = document.createElement("div");
  root = createRoot(host);
  await act(async () => {
    root!.render(lines.map((line) => (
      <ChatLineView key={line.id} line={line} mid="m" sid="s" expandFold={expandFold} unreadAfter={line.id === row ? seenAt : undefined} />
    )));
  });
  const marks = host.querySelectorAll("[data-unread-divider]");
  marks.forEach((m) => (m.textContent = "|DIVIDER|"));
  return { text: (host.textContent ?? "").replace(/\s+/g, " "), count: marks.length, row };
}

const before = (text: string, a: string, b: string) => text.indexOf(a) >= 0 && text.indexOf(a) < text.indexOf(b);

describe("the unread divider inside an exchange", () => {
  it("1a. you sent and left; the reply came later: between your message and it", async () => {
    const { text, count } = await draw([
      user("Fix the build", "2026-12-01T09:00:00Z"), reply("Fixed.", "2026-12-01T09:00:40Z"),
      user("Run the suite", "2026-12-01T09:30:00Z"), reply("All passed.", "2026-12-01T10:05:00Z"),
    ]);
    expect(count).toBe(1);
    expect(before(text, "Run the suite", "|DIVIDER|")).toBe(true);
    expect(before(text, "|DIVIDER|", "All passed.")).toBe(true);
  });

  it("1b. a read reply, then a later one in the same exchange: between the two replies", async () => {
    const { text, count } = await draw([
      user("Fix the build", "2026-12-01T09:00:00Z"), reply("Fixed.", "2026-12-01T09:00:40Z"),
      user("Run the suite", "2026-12-01T09:20:00Z"), reply("Started the suite.", "2026-12-01T09:20:40Z"),
      reply("The suite finished.", "2026-12-01T10:05:00Z"),
    ]);
    expect(count).toBe(1);
    expect(before(text, "Started the suite.", "|DIVIDER|")).toBe(true);
    expect(before(text, "|DIVIDER|", "The suite finished.")).toBe(true);
  });

  it("2. several later replies: one divider, before the first of them (a folded one: before its fold)", async () => {
    const { text, count } = await draw([
      user("Fix the build", "2026-12-01T09:00:00Z"), reply("Fixed.", "2026-12-01T09:00:40Z"),
      user("Run the suite", "2026-12-01T09:20:00Z"), reply("Started.", "2026-12-01T09:20:40Z"),
      reply("Half done.", "2026-12-01T09:50:00Z"), reply("Done.", "2026-12-01T10:05:00Z"),
      user("Open the PR", "2026-12-01T10:10:00Z"), reply("Opened.", "2026-12-01T10:11:00Z"),
    ]);
    // Three replies: the earlier two fold into the exchange's work summary ("Worked for …", workBlocks) and "Done." is
    // its last words. The first unread reply is in the fold, which the line cannot split: it goes over the summary.
    expect(count).toBe(1);
    expect(before(text, "Run the suite", "|DIVIDER|")).toBe(true);
    expect(before(text, "|DIVIDER|", "Worked for")).toBe(true);
    expect(before(text, "|DIVIDER|", "Done.")).toBe(true);
    expect(before(text, "Fixed.", "|DIVIDER|")).toBe(true);
  });

  it("2b. both replies of an exchange came later: one divider, before the first", async () => {
    const { text, count } = await draw([
      user("Fix the build", "2026-12-01T09:00:00Z"), reply("Fixed.", "2026-12-01T09:00:40Z"),
      user("Run the suite", "2026-12-01T09:20:00Z"), reply("Started.", "2026-12-01T09:40:00Z"),
      reply("Done.", "2026-12-01T10:05:00Z"),
    ]);
    // "Started." folds into the work summary, "Done." is the last words: the line goes over the summary
    expect(count).toBe(1);
    expect(before(text, "Run the suite", "|DIVIDER|")).toBe(true);
    expect(before(text, "|DIVIDER|", "Worked for")).toBe(true);
    expect(before(text, "|DIVIDER|", "Done.")).toBe(true);
  });

  it("3. a message from another device after the mark, then replies: between that message and the replies (chosen)", async () => {
    // seen_at cannot tell a message sent here and then left from one sent elsewhere, so a message of yours never
    // counts as unread: the line always sits over the agent's words (docs/web/web.md "Unread divider").
    const { text, count } = await draw([
      user("Fix the build", "2026-12-01T09:00:00Z"), reply("Fixed.", "2026-12-01T09:00:40Z"),
      user("Sent from the phone", "2026-12-01T10:00:00Z"), reply("On it.", "2026-12-01T10:01:00Z"),
    ]);
    expect(count).toBe(1);
    expect(before(text, "Sent from the phone", "|DIVIDER|")).toBe(true);
    expect(before(text, "|DIVIDER|", "On it.")).toBe(true);
  });

  it("4. an exchange whose replies have no times keeps the divider above it", async () => {
    const { text, count, row } = await draw([
      user("Fix the build", "2026-12-01T09:00:00Z"), reply("Fixed.", "2026-12-01T09:00:40Z"),
      user("Run the suite", "2026-12-01T10:00:00Z"), reply("Done, no time on this one."),
    ]);
    // the exchange is picked by its own time (its message's), its reply has none to place the line by
    expect(row).toBeDefined();
    expect(count).toBe(1);
    expect(before(text, "Fixed.", "|DIVIDER|")).toBe(true);
    expect(before(text, "|DIVIDER|", "Run the suite")).toBe(true);
  });

  it("draws nothing without a mark, or with nothing newer", async () => {
    const items = [user("Fix the build", "2026-12-01T09:00:00Z"), reply("Fixed.", "2026-12-01T09:00:40Z")];
    expect((await draw(items, undefined)).count).toBe(0);
    act(() => root?.unmount());
    expect((await draw(items)).count).toBe(0);
  });
});

describe("5. assistant timeline rows", () => {
  const feed = (id: string, at: string): FeedItem => ({ id, conversation: "c", at, kind: "task" });
  it("a feed card or a hand-off run newer than the mark is where the divider goes (above the row)", () => {
    const chat = chatLines([user("Plan a trip", "2026-12-01T09:00:00Z"), reply("Here is a plan.", "2026-12-01T09:00:40Z")])[0];
    const rows = [
      { kind: "chat" as const, id: chat.id, line: chat },
      { kind: "day" as const, id: "day-2026-12-01" },
      { kind: "handoff_run" as const, id: "run-1", items: [feed("t1", "2026-12-01T09:10:00Z"), feed("t2", "2026-12-01T10:00:00Z")] },
      { kind: "feed" as const, id: "f3", item: feed("t3", "2026-12-01T10:30:00Z") },
    ];
    expect(firstUnread(rows.map(assistantRowUnread), SEEN)).toBe("run-1");
    expect(firstUnread(rows.map(assistantRowUnread), Date.parse("2026-12-01T10:10:00Z"))).toBe("f3");
  });
});
