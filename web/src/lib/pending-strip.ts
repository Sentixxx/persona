// The pending and pinned strip over the composer (docs/web/web.md "Pending and pinned strip"): one line, "Pending (N) ·
// Pinned (M)" with the newest waiting item's one line, that opens a list to jump to each. It summarises and navigates;
// the cards in the dock stay where a card is answered in full.
import type { Interaction, Session } from "./types";

export interface StripInput {
  /** This chat's waiting cards, receded ones already left out (lib/suggestion-cards.ts). */
  pending: readonly Interaction[];
  /** The pinned agents this chat shows. */
  pinned: readonly Session[];
  /** A phone-width dock with the keyboard up: the dock folds its cards to one line already, and the strip steps aside. */
  narrow: boolean;
  keyboard: boolean;
}

export interface Strip {
  pending: number;
  pinned: number;
  /** The newest waiting card: its line is the strip's. */
  latest?: Interaction;
}

const createdMs = (ix: Interaction) => (ix.created_at ? Date.parse(ix.created_at) || 0 : 0);

/**
 * What the strip shows, or null when it would only repeat the dock: nothing pinned and at most one card (the dock shows
 * that one in full), or a narrow dock while typing.
 */
export function pendingStrip({ pending, pinned, narrow, keyboard }: StripInput): Strip | null {
  if (narrow && keyboard) return null;
  if (!pinned.length && pending.length < 2) return null;
  let latest: Interaction | undefined;
  for (const ix of pending) if (!latest || createdMs(ix) >= createdMs(latest)) latest = ix;
  return { pending: pending.length, pinned: pinned.length, latest };
}

/** The pinned agents a chat shows: every pin in the Assistant, the pinned children of an Agent's chat. */
export function chatPins(pinned: readonly Session[], here: { mid: string; sid: string; assistant: boolean }): Session[] {
  if (here.assistant) return [...pinned];
  return pinned.filter((s) => s.folded_under === here.sid && (s.folded_under_machine_id || s.machine_id) === here.mid);
}
