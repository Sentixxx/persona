// Per-conversation staged cross-engine switch store.
// Kept separate from conversation-switch.ts so first-screen components (ModelPill, ChatView)
// can subscribe without pulling lazy model-panel i18n keys into the startup bundle.
import { useSyncExternalStore } from "react";
import type { ModelPick, Session } from "./types";

export interface StagedConversationSwitch {
  pick: ModelPick;
  engine: string;
  providerLabel: string;
  modelLabel?: string;
}

const stagedSwitches = new Map<string, StagedConversationSwitch>();
const stagedListeners = new Set<() => void>();

function stagedKey(mid: string, sid: string): string {
  return `${mid}/${sid}`;
}

function notifyStaged(): void {
  for (const fn of stagedListeners) fn();
}

function subscribeStaged(fn: () => void): () => void {
  stagedListeners.add(fn);
  return () => stagedListeners.delete(fn);
}

/** Stages a cross-engine target for the next prompt without migrating the conversation yet. */
export function stageConversationSwitch(
  session: Pick<Session, "machine_id" | "session_id">,
  next: StagedConversationSwitch,
): void {
  stagedSwitches.set(stagedKey(session.machine_id, session.session_id), next);
  notifyStaged();
}

/** Clears any staged cross-engine switch for a conversation (e.g. switched back or migrated on send). */
export function clearStagedConversationSwitch(session: Pick<Session, "machine_id" | "session_id">): void {
  if (stagedSwitches.delete(stagedKey(session.machine_id, session.session_id))) {
    notifyStaged();
  }
}

/** Reads the staged cross-engine switch for a conversation, if any. */
export function stagedConversationSwitch(mid: string, sid: string): StagedConversationSwitch | null {
  return stagedSwitches.get(stagedKey(mid, sid)) ?? null;
}

/** Subscribes a React component to a conversation's staged cross-engine switch. */
export function useStagedConversationSwitch(
  session?: Pick<Session, "machine_id" | "session_id"> | null,
): StagedConversationSwitch | null {
  const mid = session?.machine_id ?? "";
  const sid = session?.session_id ?? "";
  return useSyncExternalStore(
    subscribeStaged,
    () => (mid && sid ? stagedConversationSwitch(mid, sid) : null),
    () => null,
  );
}
