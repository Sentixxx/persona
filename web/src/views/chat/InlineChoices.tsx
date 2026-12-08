// A suggestion's options as one-tap buttons under the reply that asked (docs/web/web.md "Inline options and soft
// recede", lib/suggestion-cards.ts). The first is the recommended one, filled; the others outlined. A tap answers the
// card through the same path as its card in the dock (lib/card-answer.ts answerCard), so the pick is recorded where it
// always was (the question call's result). Once picked, the same row shows the pick with a check and the others muted,
// instead of a bubble of its own. A receded suggestion is drawn muted, its buttons still live.
import { useContext, useState } from "react";
import { answerCard } from "../../lib/card-answer";
import { answerBlock } from "../../lib/format";
import { cardSessionRow, useStore, type AnsweredCard, type State } from "../../lib/store";
import { choiceOptions, isSuggestionCard, leavesDock, pickedOption, type ChoiceOption, type QuestionCall } from "../../lib/suggestion-cards";
import type { Interaction } from "../../lib/types";
import { t } from "../../i18n";
import { Button, cx, toast } from "../../ui/atoms";
import { SuggestionContext } from "./suggestion-context";

type Ref = { mid: string; sid: string; call?: QuestionCall; cardId?: string };

const sameCard = (ix: Interaction, { mid, sid, call, cardId }: Ref) =>
  ix.machine_id === mid && ix.session_id === sid && (cardId ? ix.id === cardId : Boolean(call && ix.tool_use_id === call.toolUseId));

function waitingCard(s: State, ref: Ref): Interaction | undefined {
  return s.interactions.find((ix) => sameCard(ix, ref));
}

function answeredCard(s: State, ref: Ref): AnsweredCard | undefined {
  for (const a of Object.values(s.answered)) if (sameCard(a.ix, ref)) return a;
  return undefined;
}

/** The pick an answered card's resolution names, as sent (or as the hub says it took). */
function resolvedAnswer(a: AnsweredCard | undefined, question: string): string | undefined {
  const r = a?.resolution;
  if (!r || r.dismiss === true || r.cancel === true) return undefined;
  const v = (r.answers as Record<string, unknown> | undefined)?.[question];
  return typeof v === "string" ? v : undefined;
}

export function InlineChoices(props: Ref & { /** The reply's words are folded above: say what is asked. */ showQuestion?: boolean }) {
  const { mid, sid, call, showQuestion = true } = props;
  const { receded } = useContext(SuggestionContext);
  const waiting = useStore((s) => waitingCard(s, props));
  const answered = useStore((s) => answeredCard(s, props));
  const card = waiting && isSuggestionCard(waiting) ? waiting : undefined;
  const block = useStore(() => (card ? answerBlock(card, cardSessionRow(mid, sid)) : null));
  const [local, setLocal] = useState<string>();
  const [busy, setBusy] = useState(false);
  const q = card?.questions?.[0] ?? (answered && isSuggestionCard(answered.ix) ? answered.ix.questions?.[0] : undefined);
  const question = q?.question ?? call?.question ?? "";
  const options: ChoiceOption[] = q ? choiceOptions(q, (card ?? answered?.ix)?.delegate?.recommend) : call?.options ?? [];
  const picked = pickedOption(options, local ?? resolvedAnswer(answered, question) ?? call?.answer);
  // a call nobody answers any more (closed, expired, answered in words) draws nothing
  if (!question || options.length < 2 || (!card && !picked)) return null;
  // held (the user moved on, but an agent may be blocked on this): drawn as waiting, with a line saying so
  const recede = card ? receded.get(card.id) : undefined;
  const state = picked ? "answered" : leavesDock(recede) ? "receded" : recede === "held" ? "held" : "waiting";
  const canPick = state !== "answered" && Boolean(card) && block === null && !busy;
  const pick = async (o: ChoiceOption) => {
    if (!card || !canPick) return;
    setLocal(o.label);
    setBusy(true);
    try {
      const r = await answerCard(card, { answers: { [question]: o.label } });
      if (!r.ok) {
        setLocal(undefined);
        toast(r.error, "error");
      } else if (r.already) toast(t("chat-interactions.already_answered"), "info");
    } finally {
      setBusy(false);
    }
  };
  return (
    <div
      role="group"
      aria-label={t("chat-choices.options_for", { question })}
      data-inline-choices={state}
      data-card-id={card?.id}
      className={cx("flex min-w-0 flex-col gap-1.5 transition-opacity duration-200", state === "receded" && "opacity-60 hover:opacity-100 focus-within:opacity-100")}
    >
      {showQuestion && <p className="line-clamp-2 text-[13px] leading-[1.45] text-ink-2 [overflow-wrap:anywhere]">{question}</p>}
      <div className="flex min-w-0 flex-wrap gap-1.5">
        {options.map((o, i) => {
          const chosen = picked?.label === o.label;
          const tone = state === "answered" ? (chosen ? "secondary" : "quiet") : i === 0 && state !== "receded" ? "primary" : "secondary";
          const label = [o.text, o.recommended ? t("chat-choices.recommended") : "", chosen ? t("chat-choices.picked") : ""].filter(Boolean).join(", ");
          return (
            <Button
              key={o.label}
              tone={tone}
              icon={chosen ? "check" : undefined}
              // the pick stays enabled so it keeps full strength in both themes (a tap on it does nothing: pick() checks);
              // the options not taken take the disabled look
              disabled={!canPick && !chosen}
              aria-pressed={state === "answered" ? chosen : undefined}
              aria-label={label}
              title={o.description ? `${o.text}\n${o.description}` : o.text}
              className="max-w-full min-w-0"
              testId="inline-choice"
              onClick={() => void pick(o)}
            >
              <span className="min-w-0 truncate">{o.text}</span>
            </Button>
          );
        })}
      </div>
      {state === "receded" && <span className="text-[11.5px] text-ink-3">{t("chat-choices.receded")}</span>}
      {state === "held" && <span className="text-[11.5px] text-ink-2" role="status">{t("chat-choices.held")}</span>}
      {card && block !== null && state !== "answered" && <span className="text-[11.5px] text-ink-3">{t("chat-choices.blocked")}</span>}
    </div>
  );
}
