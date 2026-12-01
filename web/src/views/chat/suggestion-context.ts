// What a chat's exchanges need to draw their inline options (InlineChoices.tsx, lib/suggestion-cards.ts): which waiting
// suggestions receded, and the ones whose question call this transcript does not have (drawn at its last exchange).
// ChatView provides it; the value only changes when one of those does, so an exchange's memo holds as items stream in.
import { createContext, useMemo } from "react";
import { directMessages, isSuggestionCard, recededCards, settledCalls, type Recede } from "../../lib/suggestion-cards";
import type { Interaction, Item } from "../../lib/types";

export interface SuggestionContextValue {
  /** Suggestions the user moved past: receded / superseded leave the dock, held ones stay (lib/suggestion-cards.ts). */
  receded: ReadonlyMap<string, Recede>;
  /** Waiting suggestions of this chat with no question call in its transcript, by id: drawn under `tailSegment`. */
  tail: readonly string[];
  tailSegment?: string;
}

export const NO_SUGGESTIONS: SuggestionContextValue = { receded: new Map(), tail: [] };

export const SuggestionContext = createContext<SuggestionContextValue>(NO_SUGGESTIONS);

/** The chat's suggestion state from its own cards, its transcript and this page's sends still on their way. */
export function useSuggestionState({ mid, sid, cards, items, sent, tailSegment }: {
  mid: string;
  sid: string;
  /** The cards docked in this chat (its own and its children's). */
  cards: readonly Interaction[];
  items: readonly Item[];
  sent: readonly { at: number; text: string }[];
  tailSegment?: string;
}): SuggestionContextValue {
  const own = useMemo(() => cards.filter((ix) => ix.machine_id === mid && ix.session_id === sid && isSuggestionCard(ix)), [cards, mid, sid]);
  const key = useMemo(() => {
    if (!own.length) return "";
    const calls = new Set<string>();
    for (const it of items) if (it.kind === "tool_use" && it.tool_use_id) calls.add(it.tool_use_id);
    const receded = [...recededCards(own, directMessages(items, sent), settledCalls(items))];
    const tail = own.filter((ix) => !ix.tool_use_id || !calls.has(ix.tool_use_id)).map((ix) => ix.id);
    return JSON.stringify([receded, tail, tail.length ? tailSegment ?? "" : ""]);
  }, [own, items, sent, tailSegment]);
  return useMemo(() => {
    if (!key) return NO_SUGGESTIONS;
    const [receded, tail, at] = JSON.parse(key) as [[string, Recede][], string[], string];
    return { receded: new Map(receded), tail, tailSegment: at || undefined };
  }, [key]);
}
