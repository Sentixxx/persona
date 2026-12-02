// Explicit logical-conversation switching. Preparing never sends a model input;
// a retry keeps the exact operation/epoch after an uncertain response.
// Cross-engine UI picks are staged per conversation and only migrated when the user sends a prompt.
import { useSyncExternalStore } from "react";
import { t } from "../i18n";
import { api } from "./api";
import { uuid } from "./format";
import type { ModelPick, Session } from "./types";

export const ASSISTANT_SEGMENTS_FEATURE = "assistant_segments";
export interface ConversationSwitchRequest {
  operation_id: string;
  expected_epoch: number;
  source_machine_id: string;
  machine_id: string;
  /** The four dimensions' runtime and channel; the hub accepts them next to the launcher (logicalSwitchRequest). */
  runtime?: string;
  channel?: string;
  launcher: string;
  model?: string;
  effort?: string;
  permission_mode?: string;
}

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
const path = (session: Pick<Session, "machine_id" | "session_id">) => `/assistant/conversations/${encodeURIComponent(session.session_id)}`;
export interface ConversationSwitchState { enabled: boolean; epoch: number; supervision_required?: boolean }
export const conversationSwitchState = (session: Pick<Session, "machine_id" | "session_id">): Promise<ConversationSwitchState> => api(`${path(session)}/segments?machine_id=${encodeURIComponent(session.machine_id)}`);
export async function prepareConversationSwitch(session: Session, pick: ModelPick): Promise<ConversationSwitchRequest> {
  const state = await conversationSwitchState(session);
  if (!state.enabled || !Number.isSafeInteger(state.epoch) || state.epoch < 1) throw new Error(t("chat-modelpanel.switch_unavailable"));
  // Built field by field: the hub decodes this body strictly (DisallowUnknownFields), so a pick that grows a field
  // must never leak it into the request and turn the switch into a 400.
  const request: ConversationSwitchRequest = {
    operation_id: uuid(), expected_epoch: state.epoch,
    source_machine_id: session.machine_id, machine_id: session.machine_id, launcher: pick.launcher,
  };
  if (pick.runtime) request.runtime = pick.runtime;
  if (pick.channel) request.channel = pick.channel;
  if (pick.model) request.model = pick.model;
  if (pick.effort) request.effort = pick.effort;
  if (session.permission_mode) request.permission_mode = session.permission_mode;
  return request;
}
export async function submitConversationSwitch(session: Session, request: ConversationSwitchRequest): Promise<void> {
  await api(`${path(session)}/switch`, { method: "POST", json: request });
}

export { assistantSwitchNeeded } from "./assistant-execution";
