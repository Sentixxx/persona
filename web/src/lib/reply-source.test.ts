import { describe, expect, it } from "vitest";
import { firstLine, isDescendant, replySource, type ReplySourceInput } from "./reply-source";
import type { Session } from "./types";
import type { Todo } from "./todos";
import type { Segment, Step, UserMessage } from "./turns";

const work: Step[] = [{ kind: "tool", id: "t", use: { id: "t", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Read" }, images: [] }];
const seg = (user: Partial<UserMessage>, steps: Step[] = work): Pick<Segment, "user" | "steps"> => ({ user: { id: "u", text: "", images: [], contexts: [], ...user }, steps });
const row = (session_id: string, over: Partial<Session> = {}): Session => ({ machine_id: "m", session_id, title: session_id, ...over } as Session);

// lead ── w1 (folded under) ── r1 (herdr parent w1); lead ── w2 (spawned); sib is the lead's sibling under root
const tree = [
  row("root"), row("lead", { parent_session_id: "root" }), row("sib", { parent_session_id: "root" }),
  row("w1", { title: "parser", folded_under: "lead" }), row("r1", { title: "reviewer", parent_agent_id: "w1", folded_under: "lead" }),
  row("w2", { title: "docs", parent_session_id: "lead" }), row("twin-a", { title: "twin", folded_under: "lead" }), row("twin-b", { title: "twin", folded_under: "lead" }),
];
const input = (over: Partial<ReplySourceInput> = {}): ReplySourceInput => ({ mid: "m", sid: "lead", todos: [], sessions: { m: tree }, title: (s) => s.title ?? s.session_id, ...over });
const known = new Map(tree.map((s) => [`m/${s.session_id}`, s]));

describe("isDescendant", () => {
  it("follows the session tree's parent fields up, at any depth", () => {
    expect(isDescendant(row("w1", { folded_under: "lead" }), "m", "lead", known)).toBe(true);
    expect(isDescendant(known.get("m/r1")!, "m", "lead", known)).toBe(true);
    expect(isDescendant(known.get("m/w2")!, "m", "lead", known)).toBe(true);
  });
  it("is false for siblings, the parent, itself and another computer's session of the same id", () => {
    expect(isDescendant(known.get("m/sib")!, "m", "lead", known)).toBe(false);
    expect(isDescendant(known.get("m/root")!, "m", "lead", known)).toBe(false);
    expect(isDescendant(known.get("m/lead")!, "m", "lead", known)).toBe(false);
    expect(isDescendant(row("w1", { machine_id: "m2", folded_under: "lead" }), "m", "lead", known)).toBe(false);
  });
  it("stops on a cycle", () => {
    const a = row("a", { parent_session_id: "b" }), b = row("b", { parent_session_id: "a" });
    expect(isDescendant(a, "m", "lead", new Map([["m/a", a], ["m/b", b]]))).toBe(false);
  });
});

describe("firstLine", () => {
  it("is the first non-empty line, as plain text", () => {
    expect(firstLine("\n\n## **Done**: tests pass\nmore")).toBe("Done: tests pass");
    expect(firstLine(undefined)).toBe("");
  });
});

describe("replySource", () => {
  it("links a descendant's report by the session id its envelope names, even two levels down", () => {
    expect(replySource(seg({ from: "reviewer", fromSession: "r1", text: "LGTM\nmore" }), input())).toEqual({ name: "reviewer", line: "LGTM", target: { kind: "agent", mid: "m", sid: "r1" } });
    expect(replySource(seg({ from: "twin", fromSession: "twin-b", text: "Done" }), input())?.target).toEqual({ kind: "agent", mid: "m", sid: "twin-b" });
  });

  it("keeps a sibling's, a stranger's or an unknown session's report as today: no line, no link", () => {
    expect(replySource(seg({ from: "sib", fromSession: "sib", text: "Hi" }), input())).toBeNull();
    expect(replySource(seg({ from: "root", fromSession: "root", text: "Hi" }), input())).toBeNull();
    expect(replySource(seg({ from: "late", fromSession: "w9", text: "Hi" }), input())).toBeNull();
  });

  it("matches an older peer without an id by name among the descendants only", () => {
    expect(replySource(seg({ from: "parser", text: "Finished" }), input())).toEqual({ name: "parser", line: "Finished", target: { kind: "agent", mid: "m", sid: "w1" } });
    expect(replySource(seg({ from: "twin", text: "hi" }), input())).toEqual({ name: "twin", line: "hi" });
    expect(replySource(seg({ from: "sib", text: "hi" }), input())).toBeNull();
  });

  it("links a relayed conversation only when it is a descendant", () => {
    expect(replySource(seg({ text: "Build green", source: { kind: "conversation", conversation_id: "w2", title: "Docs run" } }), input())?.target).toEqual({ kind: "agent", mid: "m", sid: "w2" });
    expect(replySource(seg({ text: "x", source: { kind: "conversation", conversation_id: "sib", title: "Sibling" } }), input())).toBeNull();
  });

  it("names only a task this conversation opened", () => {
    const todos = [{ id: "t9", title: "Fix login", origin: "lead", created_at: "2026-01-01T00:00:00Z" } as Todo, { id: "t8", title: "Other", origin: "sib" } as Todo];
    const notice = (title: string, todo_id?: string) => seg({ injected: { kind: "task_notice", state: "done", title, todo_id, line: `Task “${title}” is done`, detail: "Merged the fix\nmore" } });
    expect(replySource(notice("Fix login"), input({ todos }))).toEqual({ name: "Fix login", line: "Merged the fix", target: { kind: "task", id: "t9" } });
    expect(replySource(notice("Other", "t8"), input({ todos }))).toBeNull();
  });

  it("draws nothing for the user's own message, or with no work between report and reply", () => {
    expect(replySource(seg({ text: "please do it" }), input())).toBeNull();
    expect(replySource(seg({ from: "parser", fromSession: "w1", text: "x" }, [{ kind: "text", id: "a", item: { id: "a", seq: 2, role: "assistant", kind: "text", text: "ok" } }]), input())).toBeNull();
  });
});
