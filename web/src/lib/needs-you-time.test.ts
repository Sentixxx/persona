// The time line of a Needs you row (#18758): which time each kind of row goes by, and how a deadline reads.
import { describe, expect, it } from "vitest";
import { t } from "../i18n";
import type { NeedsYouItem } from "./assistant-entries";
import { ago, clock } from "./format";
import { needsYouTime, needsYouTimeParts } from "./needs-you-time";
import type { Todo } from "./todos";
import type { Interaction, Session } from "./types";

const now = Date.parse("2026-11-10T09:00:00Z");
const todo = (o: Partial<Todo>): Todo => ({ id: "t1", title: "Release", created_at: "2026-11-10T08:59:00Z", updated_at: "2026-11-10T08:59:00Z", ...o }) as Todo;
const task = (o: Partial<Todo>, asks: Interaction[] = []): NeedsYouItem => ({ kind: "task", key: "task:t1", todo: todo(o), status: "needs_you" as never, asks, countsOpen: true });
const session = { machine_id: "mac", session_id: "s1", title: "Agent", cwd: "/code", status: "blocked" } as Session;

describe("needsYouTime", () => {
  it("goes by the card a row shows first, a question's being an ask", () => {
    const card = { id: "i1", machine_id: "mac", session_id: "s1", kind: "question", created_at: "2026-11-10T08:30:00Z" } as Interaction;
    expect(needsYouTime(task({}, [card]))).toEqual({ since: "2026-11-10T08:30:00Z", asked: true, holds: false });
    expect(needsYouTime({ kind: "agent", key: "agent:s1", session, asks: [{ ...card, kind: "permission" }] })).toEqual({ since: "2026-11-10T08:30:00Z", asked: false, holds: false });
  });

  it("takes a live card's own deadline: an ask_user's, holding when it cannot be undone, or a terminal countdown's", () => {
    const card = { id: "i1", machine_id: "mac", session_id: "s1", kind: "question", created_at: "2026-11-10T08:30:00Z", deadline: "2026-11-10T09:20:00Z" } as Interaction;
    expect(needsYouTime(task({}, [{ ...card, reversible: false }]))).toEqual({ since: "2026-11-10T08:30:00Z", asked: true, deadline: "2026-11-10T09:20:00Z", holds: true });
    expect(needsYouTime(task({}, [{ ...card, reversible: true }]))?.holds).toBe(false);
    const screen = { id: "i2", machine_id: "mac", session_id: "s1", kind: "screen", created_at: "2026-11-10T08:59:00Z", dialog: { question: "Proceed?", deadline_at: "2026-11-10T09:01:30Z" } } as unknown as Interaction;
    expect(needsYouTime(task({}, [screen]))).toEqual({ since: "2026-11-10T08:59:00Z", asked: false, deadline: "2026-11-10T09:01:30Z", holds: false });
    const delegated = { id: "i3", machine_id: "mac", session_id: "s1", kind: "question", created_at: "2026-11-10T08:00:00Z", delegate: { what: "Ship?", deadline: "2026-11-11T08:00:00Z" } } as Interaction;
    expect(needsYouTime(task({}, [delegated]))).toEqual({ since: "2026-11-10T08:00:00Z", asked: true, deadline: "2026-11-11T08:00:00Z", holds: false });
  });

  it("goes by an open ask's round and deadline, not the to-do's creation", () => {
    const ask = { outcome: "decide", verdict: "Merge?", asked_at: "2026-11-08T14:05:00Z", deadline: "2026-11-10T08:00:00Z", default: "never" };
    expect(needsYouTime(task({ ask }))).toEqual({ since: "2026-11-08T14:05:00Z", asked: true, deadline: "2026-11-10T08:00:00Z", holds: true });
  });

  it("goes by a plan's, a message card's and a verification's own time", () => {
    expect(needsYouTime({ kind: "plan", key: "plan:p", plan: { id: "p", conversation: "c", state: "open", tasks: [], created_at: "2026-11-10T08:00:00Z" } })?.since).toBe("2026-11-10T08:00:00Z");
    expect(needsYouTime({ kind: "message", key: "message:m", item: { id: "m", conversation: "c", kind: "message", at: "2026-11-10T07:00:00Z" } })?.since).toBe("2026-11-10T07:00:00Z");
    const check = task({ supervision: { supervisor: "c", state: "user_check", reviews: [{ at: "2026-11-10T06:00:00Z", verdict: "accepted" }] } as never });
    expect(needsYouTime(check)?.since).toBe("2026-11-10T06:00:00Z");
    // an older Pass ask kept through a newer review: the review dates the row
    const kept = task({ ask: { verdict: "Please verify", asked_at: "2026-11-08T06:00:00Z" }, supervision: { supervisor: "c", state: "user_check", reviews: [{ at: "2026-11-10T06:00:00Z", verdict: "accepted" }] } as never });
    expect(needsYouTime(kept)?.since).toBe("2026-11-10T06:00:00Z");
    expect(needsYouTime(task({ ask: { verdict: "Please verify", asked_at: "2026-11-08T06:00:00Z" }, supervision: { supervisor: "c", state: "user_check" } as never }))?.since).toBe("2026-11-08T06:00:00Z");
  });

  it("goes by a review-raised decision's round when it has no structured ask", () => {
    const review = task({ supervision: { supervisor: "c", state: "needs_user", reviews: [{ at: "2026-11-10T07:30:00Z", verdict: "needs_user" }] } as never });
    expect(needsYouTime(review)).toEqual({ since: "2026-11-10T07:30:00Z", asked: true, holds: false });
    expect(needsYouTime(task({ supervision: { supervisor: "c", state: "needs_user" } as never, decision_review: { review_at: "2026-11-10T07:40:00Z" } as never }))?.since).toBe("2026-11-10T07:40:00Z");
  });

  it("tells nothing for a row with no time it can trust", () => {
    expect(needsYouTime(task({}))).toBeUndefined();
    expect(needsYouTime({ kind: "agent", key: "agent:s1", session, asks: [{ id: "i1", machine_id: "mac", session_id: "s1", kind: "plan", created_at: "not a time" } as Interaction] })).toBeUndefined();
    expect(needsYouTime({ kind: "plan", key: "plan:p", plan: { id: "p", conversation: "c", state: "open", tasks: [] } })).toBeUndefined();
  });
});

describe("needsYouTimeParts", () => {
  const text = (deadline: string, holds = false) => needsYouTimeParts({ asked: false, deadline, holds }, now).map((p) => [p.text, p.tone]);

  it("says how long ago within a day, and an ask as asked", () => {
    expect(needsYouTimeParts({ since: "2026-11-10T08:48:00Z", asked: true, holds: false }, now)[0].text).toBe(t("assistant-tasks.time_asked", { when: ago("2026-11-10T08:48:00Z", now) }));
    expect(needsYouTimeParts({ since: "2026-11-10T08:48:00Z", asked: false, holds: false }, now)[0].text).toBe(ago("2026-11-10T08:48:00Z", now));
  });

  it("reads a deadline plain an hour or more ahead, amber within the hour, red past it", () => {
    expect(text("2026-11-10T10:00:00Z")).toEqual([[t("assistant-tasks.time_due", { time: clock("2026-11-10T10:00:00Z") }), undefined]]);
    expect(text("2026-11-10T09:40:00Z")).toEqual([[t("assistant-tasks.time_left", { span: t("assistant-tasks.time_minutes", { count: 40 }) }), "soon"]]);
    // under a minute either side of it: never a whole minute it does not have
    expect(text("2026-11-10T09:00:03Z")).toEqual([[t("assistant-tasks.time_left_under_minute"), "soon"]]);
    expect(text("2026-11-10T08:59:57Z")).toEqual([[t("assistant-tasks.time_just_overdue"), "overdue"]]);
    expect(text("2026-11-08T09:00:00Z")).toEqual([[t("assistant-tasks.time_overdue", { span: t("assistant-tasks.time_days", { count: 2 }) }), "overdue"]]);
    expect(text("2026-11-10T08:00:00Z", true)).toEqual([
      [t("assistant-tasks.time_overdue", { span: t("assistant-tasks.time_hours", { count: 1 }) }), "overdue"],
      [t("assistant-tasks.time_still_waiting"), "overdue"],
    ]);
  });
});
