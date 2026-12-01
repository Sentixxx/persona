// What the Inbox's hand-off bar and rows send, and where View goes (docs/assistant/inbox.md "Item actions"): the same
// requests Hand to AI's dialog makes (InboxDialogs.tsx), held behind the bar's toast (lib/inbox-handoff.ts) instead of
// sent at once, and staying on the page. The item is read again as it goes, so the context is what it holds then and a
// chip's words are its manager's in this page's language.
import { api, ApiError, errorText } from "../../lib/api";
import { startConversation } from "../../lib/assistant-start";
import { baseName, sessionTitle, uuid } from "../../lib/format";
import { agentTarget, handOffSourceKey, recallHandOff, rememberHandOff } from "../../lib/handoff-memory";
import { handOffToMain, itemKey, itemPath, itemRequest, type InboxItem } from "../../lib/inbox";
import { HandOffQueue, setTypedAsk, startTarget, typedAsk, type AgentChoice, type HandOffJob, type HandOffPreset, type HandOffTarget } from "../../lib/inbox-handoff";
import { handOffContext, handOffMessage, recordHandOff } from "../../lib/inbox-page";
import { ownerHeaders } from "../../lib/manager-choice";
import { machineWithHub } from "../../lib/mesh";
import { openNewAgent } from "../../lib/new-agent";
import { isTransient } from "../../lib/ops";
import { adoptConversation, askPersonaOf, entryReason, noteSent, outboxEntry, queueToSession, retryOutboxEntry } from "../../lib/outbox";
import { conversationPage } from "../../lib/conversation-page";
import { navigate } from "../../lib/router";
import { getState, refreshAssistant } from "../../lib/store";
import { t } from "../../i18n";
import { handOffAgents } from "./HandOffTargets";

type Place = { machine_id: string; session_id: string };

/** Per hand-off: the main chat's text and client id kept while a try may have gone (the same hand-off again, never a
 *  second one), an Agent's outbox entry to retry, and where it went (View). */
const attempts = new Map<number, { text: string; id: string }>();
const outboxIds = new Map<number, string>();
const places = new Map<number, Place>();

/** The hub may have taken a hand-off it gave no answer for (InboxDialogs.tsx mayHaveGone). */
const mayHaveGone = (e: unknown) => isTransient(e) || (e instanceof ApiError && (e.code === "assistant_in_doubt" || e.code === "assistant_offline"));

/** The item as it is now with the ask after it; a chip's ask in its manager's words when the item's page has them. */
async function message(job: HandOffJob<InboxItem>): Promise<string> {
  const item = job.item;
  const full = await api<InboxItem>(itemPath(item.id), { headers: itemRequest(item) });
  const ask = (job.preset && full?.handoff?.presets?.find((p) => p.id === job.preset)?.ask) || job.ask;
  return handOffMessage({ ...item, ...full }, ask);
}

/** This source goes there next time (#2121). */
function remember(item: InboxItem, target: HandOffTarget) {
  const key = handOffSourceKey(item.source, item.mutes);
  if (key) rememberHandOff(key, target.kind === "agent" ? agentTarget(target.machine_id, target.session_id) : target.kind);
}

async function deliver(job: HandOffJob<InboxItem>): Promise<void> {
  const { item, target } = job;
  if (target.kind === "agent") {
    // the Agent's outbox keeps it: a Retry is that entry again, not a second message
    const prior = outboxIds.get(job.id);
    const entry = prior ? retryOutboxEntry(target.machine_id, target.session_id, prior) : queueToSession(target.machine_id, target.session_id, { text: await message(job) });
    outboxIds.set(job.id, entry.id);
    if (!(await entry.sent)) {
      const failed = outboxEntry(target.machine_id, target.session_id, entry.id);
      throw new Error((failed && entryReason(failed)) || t("inbox-quick.not_sent"));
    }
    outboxIds.delete(job.id);
    places.set(job.id, target);
    void recordHandOff(item, target, "agent", target.title || item.title);
    remember(item, target);
    return;
  }
  if (target.kind === "main") {
    const kept = attempts.get(job.id);
    const text = kept?.text ?? (await message(job));
    const id = kept?.id ?? uuid();
    attempts.set(job.id, { text, id });
    let to: Place;
    try {
      to = await handOffToMain(item, text, id);
    } catch (e) {
      if (!kept && e instanceof ApiError && (e.status === 404 || e.status === 405)) {
        // An older hub or manager: the text goes to the main conversation as a plain message, which opens, as Hand to
        // AI always did there; nothing to write back to. A failure after it opens shows there with Retry.
        attempts.delete(job.id);
        await askPersonaOf(item.manager, text);
        remember(item, target);
        return;
      }
      if (!mayHaveGone(e)) attempts.delete(job.id);
      throw e;
    }
    attempts.delete(job.id);
    // its requests go to the item's manager; View opens it there, the current assistant unchanged
    adoptConversation(item.manager, to.session_id, to.machine_id);
    noteSent(to.machine_id, to.session_id, { text });
    void refreshAssistant().catch(() => {});
    places.set(job.id, to);
    remember(item, target);
    return;
  }
  // a new conversation of the item's own manager, whatever assistant is current
  const text = await message(job);
  const r = await startConversation({ prompt: text }, ownerHeaders(item.manager));
  void recordHandOff(item, r.session, "conversation", r.session.title);
  adoptConversation(item.manager, r.session.session_id, r.session.machine_id);
  noteSent(r.session.machine_id, r.session.session_id, { text });
  void refreshAssistant().catch(() => {});
  places.set(job.id, r.session);
  remember(item, target);
}

function open(job: HandOffJob<InboxItem>) {
  const to = places.get(job.id);
  if (!to) return;
  places.delete(job.id);
  navigate(job.target.kind === "agent" ? { name: "session", mid: to.machine_id, sid: to.session_id } : conversationPage(to.session_id, to.machine_id, job.item.manager));
}

/** The Inbox's hand-offs, as the toasts show them. */
export const handOffs = new HandOffQueue<InboxItem>({ deliver, open, describe: errorText });
// Undo of a typed ask: its words go back into that item's field, unless something new was typed there meanwhile
handOffs.restore = (key, text) => {
  if (!typedAsk(key).trim()) setTypedAsk(key, text);
};

/** The name of where a hand-off goes, for the bar and the toasts. */
export function targetName(target: HandOffTarget): string {
  if (target.kind === "main") return t("inbox-quick.target_main");
  if (target.kind === "new") return t("inbox-quick.target_new");
  return target.title || t("inbox-quick.agent");
}

/** The Agents this client lists as able to take a hand-off, newest first (HandOffTargets' rule), read when asked rather
 *  than watched: the bar is always on screen, and every push about any Agent would draw it again. */
export function ownAgents(): AgentChoice[] {
  const { sessions, machines } = getState();
  return handOffAgents(Object.values(sessions).flat(), machines).map((s) => ({ machine_id: s.machine_id, session_id: s.session_id, title: sessionTitle(s), machine: machineWithHub(s.machine_id, machines) }));
}

/** Holds `ask` for the Undo window, then hands `item` to `target`. A chip's ask names its preset, so it goes in the
 *  manager's words; a typed one is put back into the field by Undo. */
export function queueHandOff(item: InboxItem, target: HandOffTarget, ask: { preset: HandOffPreset } | { text: string }): number {
  const typed = "text" in ask;
  return handOffs.queue({
    key: itemKey(item),
    item,
    target,
    label: typed ? ask.text : ask.preset.title,
    ask: typed ? ask.text : ask.preset.ask,
    preset: typed ? undefined : ask.preset.id,
    typed,
  });
}

/** A row's one tap (Look into it in the list): where this item's source went last time, else the main chat. */
export function rowTarget(item: InboxItem): HandOffTarget {
  const key = handOffSourceKey(item.source, item.mutes);
  return startTarget(key ? recallHandOff(key) : null, ownAgents()).target;
}

/** New Agent… (#5933): New agent with the item as the card over the first message and `ask` as the message; nothing is
 *  sent before its Start. Once the Agent is going, this source remembers it and the item records it. */
export async function handOffToNewAgent(item: InboxItem, ask: string, onStarted?: (target: HandOffTarget) => void): Promise<void> {
  const full = await api<InboxItem>(itemPath(item.id), { headers: itemRequest(item) });
  openNewAgent({
    forwards: [handOffContext({ ...item, ...full })],
    prompt: ask,
    onStarted: (s) => {
      const title = s.title?.trim() || baseName(s.cwd);
      const target: HandOffTarget = { kind: "agent", machine_id: s.machine_id, session_id: s.session_id, title, machine: machineWithHub(s.machine_id, getState().machines) };
      remember(item, target);
      void recordHandOff(item, s, "agent", title);
      onStarted?.(target);
    },
  });
}
