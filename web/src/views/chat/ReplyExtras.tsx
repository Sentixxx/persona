// What an exchange draws right before its last words (SegmentView): the inline options of the questions it asked
// (InlineChoices.tsx) and, over a reply to a child's report, whose report it answers (ReplySourceLine.tsx).
import { useContext, useMemo } from "react";
import { questionCalls } from "../../lib/suggestion-cards";
import type { Segment, Step } from "../../lib/turns";
import { InlineChoices } from "./InlineChoices";
import { maybeReport, ReplySourceLine } from "./ReplySourceLine";
import { SuggestionContext } from "./suggestion-context";

export function ReplyExtras({ seg, steps, mid, sid, words }: {
  seg: Pick<Segment, "id" | "user" | "steps">;
  /** The exchange's own steps (exchangeSteps). */
  steps: readonly Step[];
  mid: string;
  sid: string;
  /** The exchange has last words to draw: the source line goes over them. */
  words: boolean;
}) {
  const { tail, tailSegment } = useContext(SuggestionContext);
  const calls = useMemo(() => questionCalls(steps), [steps]);
  const tailCards = tailSegment === seg.id ? tail : [];
  if (!calls.length && !tailCards.length && !(words && maybeReport(seg))) return null;
  return (
    <>
      {calls.map((call) => <InlineChoices key={call.toolUseId} mid={mid} sid={sid} call={call} />)}
      {tailCards.map((id) => <InlineChoices key={id} mid={mid} sid={sid} cardId={id} />)}
      {words && maybeReport(seg) && <ReplySourceLine seg={seg} mid={mid} sid={sid} />}
    </>
  );
}
