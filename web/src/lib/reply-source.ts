// The source line over a reply (docs/web/web.md "Source line on replies"): in a lead's chat or the Assistant's, a
// reply to what one of its own child sessions reported says whose report it answers, "<child> · <first line of the
// report>", and opens that child. Sessions follow a folder model: only the reply owner's own children and their
// descendants in the session tree get a line. A report from any other session (a sibling, a peer elsewhere) keeps
// today's display, the message's own block with no new link; bringing another conversation in stays the user's @ pill.
// It reads what the report already carries into the parent's transcript:
//   - a peer session's message (Item.from, the sender's name, and Item.from_session, its id when the envelope says,
//     on this chat's computer since a peer inbox is a local socket);
//   - a relayed conversation's words (Item.source kind "conversation": its conversation_id and title);
//   - a task's notice (Item.injected kind "task_notice"): only a task this conversation opened.
// An older peer without an id is matched by name among this chat's descendants: exactly one links, two are drawn
// without a link, none gets no line.
import { taskOfInjected } from "./injected";
import { plainMarkdown } from "./plain-markdown";
import type { Segment } from "./turns";
import type { Session } from "./types";
import type { Todo } from "./todos";

export type SourceTarget =
  | { kind: "task"; id: string }
  | { kind: "agent"; mid: string; sid: string };

export interface ReplySource {
  /** The child session's (or task's) name. */
  name: string;
  /** The first line of what it reported. */
  line: string;
  /** What tapping it opens; absent when the child cannot be told apart. */
  target?: SourceTarget;
}

export interface ReplySourceInput {
  /** This chat's computer and conversation id: the reply owner, the root the reports must come from under. */
  mid: string;
  sid: string;
  todos: readonly Todo[];
  /** Every session the store knows, by machine: the session tree is read off their parent fields. */
  sessions: Readonly<Record<string, readonly Session[]>>;
  /** A session's name as the chat shows it (lib/format.ts sessionTitle). */
  title: (s: Session) => string;
}

/** How deep a tree is walked up before giving up (a cycle in stale data must not hang the chat). */
const MAX_DEPTH = 32;

const keyOf = (mid: string, sid: string) => `${mid}/${sid}`;

/**
 * A session's parent in the session tree, as the hub projects it (sessiontree/projection.go directLiveParentKey, in its
 * order): its direct herdr or side parent, the session that spawned it, its parent thread, then the session it folds
 * under. Only a parent the store knows counts.
 */
function parentOf(s: Session, known: ReadonlyMap<string, Session>): Session | undefined {
  const tries: [string | undefined, string | undefined][] = [
    [s.machine_id, s.parent_agent_id],
    [s.parent_machine_id || s.machine_id, s.parent_session_id],
    [s.machine_id, s.parent_thread_id],
    [s.folded_under_machine_id || s.machine_id, s.folded_under],
  ];
  for (const [mid, sid] of tries) {
    const id = sid?.trim();
    if (!mid || !id || (mid === s.machine_id && id === s.session_id)) continue;
    const row = known.get(keyOf(mid, id));
    if (row) return row;
  }
  return undefined;
}

function index(sessions: ReplySourceInput["sessions"]): Map<string, Session> {
  const out = new Map<string, Session>();
  for (const list of Object.values(sessions)) for (const s of list) out.set(keyOf(s.machine_id, s.session_id), s);
  return out;
}

/** Whether `s` is a child or deeper descendant of the session `mid/sid` in the session tree (never itself). */
export function isDescendant(s: Session, mid: string, sid: string, known: ReadonlyMap<string, Session>): boolean {
  let at: Session | undefined = s;
  for (let depth = 0; at && depth < MAX_DEPTH; depth++) {
    at = parentOf(at, known);
    if (at && at.machine_id === mid && at.session_id === sid) return true;
  }
  return false;
}

/** The first non-empty line of a report, as plain text. */
export function firstLine(text: string | undefined): string {
  for (const line of (text ?? "").split("\n")) {
    const plain = plainMarkdown(line).replace(/\s+/g, " ").trim();
    if (plain) return plain;
  }
  return "";
}

/**
 * Whose report an exchange's reply answers, or null when its message is not a report from one of this chat's own
 * descendants. Only when there is something between the report and the reply (the work it did) is the line worth
 * drawing: right under the report it would say again what is just above it.
 */
export function replySource(seg: Pick<Segment, "user" | "steps">, input: ReplySourceInput): ReplySource | null {
  const u = seg.user;
  if (!u || !seg.steps.some((s) => s.kind !== "text")) return null;
  const known = index(input.sessions);
  const mine = (s: Session | undefined): s is Session => Boolean(s && isDescendant(s, input.mid, input.sid, known));
  if (u.from && u.fromSession) {
    const child = known.get(keyOf(input.mid, u.fromSession));
    // unknown (not listed yet) or not under this chat: a peer, shown as today without a link
    if (!mine(child)) return null;
    const name = u.from.trim() || input.title(child);
    return { name, line: firstLine(u.text), target: { kind: "agent", mid: child.machine_id, sid: child.session_id } };
  }
  if (u.from) {
    const name = u.from.trim();
    const named = [...known.values()].filter((c) => (input.title(c) === name || c.title?.trim() === name) && mine(c));
    if (!named.length) return null;
    const child = named.length === 1 ? named[0] : undefined;
    return { name, line: firstLine(u.text), ...(child ? { target: { kind: "agent", mid: child.machine_id, sid: child.session_id } } : {}) };
  }
  if (u.source?.kind === "conversation") {
    const id = u.source.conversation_id;
    const row = id ? [...known.values()].find((s) => s.session_id === id) : undefined;
    if (!mine(row)) return null;
    const name = u.source.title?.trim() || input.title(row);
    return { name, line: firstLine(u.text), target: { kind: "agent", mid: row.machine_id, sid: row.session_id } };
  }
  if (u.injected?.kind === "task_notice") {
    const id = taskOfInjected(u.injected, input.todos, input.sid);
    const todo = id ? input.todos.find((t) => t.id === id) : undefined;
    // a task this conversation opened is its own; another conversation's task is not this chat's to link
    if (!todo || todo.origin !== input.sid) return null;
    const name = u.injected.title?.trim() || todo.title?.trim() || "";
    if (!name) return null;
    return { name, line: firstLine(u.injected.detail) || firstLine(u.injected.line), target: { kind: "task", id: todo.id } };
  }
  return null;
}
