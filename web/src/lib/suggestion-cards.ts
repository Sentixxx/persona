// Suggestion cards (docs/web/web.md "Inline options and soft recede"): a question an agent or the assistant asks with
// options to pick, drawn as one-tap buttons under its reply as well as in the dock. Only a plain pick qualifies: one
// question, a single choice, two or more options, nothing secret, nothing that approves or proposes. Permission, plan,
// terminal and form cards, a task's approval batch, a session review, the tool-loop check and the triage card never do.
//
// A suggestion the user talks past recedes: a direct, unquoted message within RECEDE_WINDOW_MS after the card, with no
// pick, or a newer suggestion of the same session with the same options. Only suggestion cards ever recede, and only
// while nothing is blocked on them:
//   - a card asked without waiting (Interaction.no_wait: an ask_user with wait false, a Codex async ask) or whose call
//     the transcript shows settled leaves the dock and every pending count ("receded" / "superseded"); its inline
//     buttons stay clickable;
//   - any other card may have an agent blocked on its call. A plain message never answers such a question: the hub
//     either withdraws the card itself (the assistant's ask_user, interaction_resolved, so it is gone from the store) or
//     leaves the agent waiting (a terminal's AskUserQuestion refuses the send as dialog_open; Codex's app-server queues
//     it behind the question). So a blocking card still in the store is still waiting: it is "held", staying in the
//     dock and every count, its row at full strength with a line that the agent still waits.
//
// Receding is derived, not stored: it reads only what the hub already syncs to every device (the card, and the
// transcript's user messages and tool results), so every client reaches the same answer. This page's own sends count
// too while they are on their way or sent, so the card recedes the moment the message goes; a refused send does not.
import { splitQuote } from "./drafts";
import { injectedOf } from "./injected";
import { sourceOf } from "./message-source";
import { parseUserText } from "./turns";
import { isSessionReview } from "./types";
import { askUserAnswers, optionDisplay, toolQuestions, type ToolQuestion } from "./tool-detail";
import type { Interaction, Item, Question } from "./types";
import type { Step } from "./turns";

/** How long after a suggestion a direct message makes it recede. */
export const RECEDE_WINDOW_MS = 5 * 60 * 1000;

/** The tools whose calls ask the user a question (lib/decision-details.ts names the same set). */
export function isQuestionTool(name: string | undefined): boolean {
  return name === "AskUserQuestion" || name === "ask_user" || Boolean(name?.endsWith("__ask_user")) || name === "request_user_input";
}

/** Cards that look like questions but are checks, approvals or manager work: never a suggestion, never receded. */
const NOT_SUGGESTIONS = new Set(["persona_tool_loop", "persona_triage"]);

/** Whether a card is a suggestion: one single-choice question with two or more plain options and nothing else to it. */
export function isSuggestionCard(ix: Interaction): boolean {
  if (ix.kind !== "question" || ix.mirror_of || ix.secret) return false;
  if (ix.approval_batch_id || ix.approval_item_id || ix.owner_proposal || ix.outward_write) return false;
  if (NOT_SUGGESTIONS.has(ix.tool_name ?? "") || isSessionReview(ix)) return false;
  const qs = ix.questions ?? [];
  if (qs.length !== 1) return false;
  const q = qs[0];
  const options = q.options ?? [];
  return !q.multi_select && options.length >= 2 && options.every((o) => o.label.trim() && !o.action);
}

export interface ChoiceOption {
  /** The label as the agent wrote it: what the answer sends back. */
  label: string;
  /** The label without "(Recommended)". */
  text: string;
  description?: string;
  recommended: boolean;
}

/** A question's options in button order: the recommended one first (the question's own `recommend`, the delegate's,
 *  or Claude's "(Recommended)" suffix), the others as the agent ordered them. The first button is the filled one. */
export function choiceOptions(q: Pick<Question, "options" | "recommend">, recommend?: string): ChoiceOption[] {
  const want = (recommend ?? q.recommend ?? "").trim();
  const options = (q.options ?? []).map((o) => {
    const shown = optionDisplay(o.label);
    return { label: o.label, text: shown.text, description: o.description, recommended: shown.recommended || Boolean(want && (o.label.trim() === want || shown.text === want)) };
  });
  const first = options.findIndex((o) => o.recommended);
  return first > 0 ? [options[first], ...options.slice(0, first), ...options.slice(first + 1)] : options;
}

/** The option an answer names, by its label or its shown text; undefined for words typed instead. */
export function pickedOption(options: readonly ChoiceOption[], answer: string | undefined): ChoiceOption | undefined {
  const a = answer?.trim();
  if (!a) return undefined;
  return options.find((o) => o.label.trim() === a || o.text === a);
}

/** One question call in an exchange, as the inline row reads it: what it asked, its options, and what was picked when
 *  its result says (the answer is recorded there, as before). */
export interface QuestionCall {
  toolUseId: string;
  question: string;
  options: ChoiceOption[];
  /** The answer its result records, as written; absent while it waits or when nobody answered. */
  answer?: string;
  /** Its call has a result: answered, closed or refused. */
  settled: boolean;
}

/** The single-choice question calls among an exchange's steps, in order. */
export function questionCalls(steps: readonly Step[]): QuestionCall[] {
  const out: QuestionCall[] = [];
  for (const s of steps) {
    if (s.kind !== "tool" || !isQuestionTool(s.use.tool_name) || !s.use.tool_use_id) continue;
    const qs: ToolQuestion[] = toolQuestions(s.use.tool_input);
    if (qs.length !== 1 || qs[0].multiSelect || qs[0].options.length < 2) continue;
    const q = qs[0];
    const answers = s.result?.text ? askUserAnswers(s.result.text, qs) : {};
    out.push({ toolUseId: s.use.tool_use_id, question: q.question, options: choiceOptions({ options: q.options }), answer: answers[q.question], settled: Boolean(s.result) });
  }
  return out;
}

/** A message the user sent straight into the chat: when, and its words (to tell a quoted reply). */
export interface DirectMessage {
  at: number;
  text: string;
}

/** The user's own messages in a transcript: typed here or elsewhere, not a peer's, a relay's or anything Persona put in. */
export function directMessages(items: readonly Item[], sent: readonly { at: number; text: string }[] = []): DirectMessage[] {
  const out: DirectMessage[] = [];
  for (const it of items) {
    if (it.role !== "user" || it.kind !== "text" || it.from || it.wake) continue;
    const injected = injectedOf(it);
    if (injected || sourceOf(it, injected)) continue;
    const at = it.ts ? Date.parse(it.ts) : NaN;
    if (Number.isFinite(at)) out.push({ at, text: parseUserText(it.text ?? "").text });
  }
  for (const m of sent) out.push({ at: m.at, text: m.text });
  return out;
}

/** receded / superseded: out of the dock and the counts. held: the same reason, but an agent may be blocked on the
 *  card, so it stays everywhere. */
export type Recede = "receded" | "superseded" | "held";

/** Whether a recede takes the card out of the dock and the pending counts. */
export const leavesDock = (r: Recede | undefined): boolean => r === "receded" || r === "superseded";

/** Whether an agent may be blocked on the card's call: asked waiting (no `no_wait`) and its call not settled in the
 *  transcript. Unknown is blocking: an older hub's card stays put. */
export function blocksAgent(ix: Interaction, settledCalls: ReadonlySet<string>): boolean {
  if (ix.no_wait) return false;
  return !(ix.tool_use_id && settledCalls.has(ix.tool_use_id));
}

/** The calls a transcript has a result for, by tool_use_id. */
export function settledCalls(items: readonly Item[]): Set<string> {
  const out = new Set<string>();
  for (const it of items) if (it.kind === "tool_result" && it.tool_use_id) out.add(it.tool_use_id);
  return out;
}

const optionKey = (ix: Interaction) => (ix.questions?.[0]?.options ?? []).map((o) => optionDisplay(o.label).text.toLowerCase()).sort().join("\u0000");
const createdMs = (ix: Interaction) => (ix.created_at ? Date.parse(ix.created_at) : NaN);

/**
 * Which of a chat's waiting cards recede, by id. A suggestion is `superseded` when a newer suggestion of the same session
 * offers the same options, and `receded` when a direct, unquoted message came in the RECEDE_WINDOW_MS after it; either
 * becomes `held` while an agent may be blocked on it (blocksAgent). Every other card is never in the result.
 */
export function recededCards(cards: readonly Interaction[], messages: readonly DirectMessage[], settled: ReadonlySet<string> = new Set()): Map<string, Recede> {
  const out = new Map<string, Recede>();
  const suggestions = cards.filter(isSuggestionCard);
  const newest = new Map<string, Interaction>();
  for (const ix of suggestions) {
    const key = `${ix.machine_id}/${ix.session_id}/${optionKey(ix)}`;
    const held = newest.get(key);
    if (!held) newest.set(key, ix);
    else if ((createdMs(ix) || 0) > (createdMs(held) || 0)) {
      out.set(held.id, "superseded");
      newest.set(key, ix);
    } else out.set(ix.id, "superseded");
  }
  for (const ix of suggestions) {
    if (out.has(ix.id)) continue;
    const from = createdMs(ix);
    if (!Number.isFinite(from)) continue;
    if (messages.some((m) => m.at > from && m.at <= from + RECEDE_WINDOW_MS && splitQuote(m.text) === null)) out.set(ix.id, "receded");
  }
  for (const ix of suggestions) if (out.has(ix.id) && blocksAgent(ix, settled)) out.set(ix.id, "held");
  return out;
}
