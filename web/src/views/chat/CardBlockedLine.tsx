// Under a card this page can't answer (#7497): why, and the one way to answer it here where there is one (Live link,
// the ⋯ menu's action). Once linked, the session's new row can approve, the card answers and this line goes. Off the
// first screen and the idle tier: Interactions.tsx loads it (lazyPage) with the first card that is blocked, its strings
// (`chat-cardblocked`) in the rest of the catalog.
import { useState } from "react";
import { t } from "../../i18n";
import { attachLive } from "../../lib/attach-live";
import type { Interaction } from "../../lib/types";
import { Button } from "../../ui/atoms";

type CardStatus = { ix: Interaction } & ({ block: "attach" | "computer" } | { line: string });

export function CardBlockedLine(props: CardStatus) {
  const [linking, setLinking] = useState(false);
  const { ix } = props;
  if ("line" in props) {
    const awaiting = ix.answer_delivery === "unconfirmed" && ix.native_question_indices?.length;
    return (
      <div className="rounded-control border border-line bg-surface px-3 py-2 text-label text-ink-2">
        {ix.questions?.map((question, index) => <p key={index}>{question.question}</p>)}
        <p className="mt-1 font-medium text-ink">{t("chat-cardblocked.question_submitted")}</p>
        <p data-card-pending role="status">{awaiting ? t("chat-cardblocked.question_awaiting_receipt") : props.line}</p>
      </div>
    );
  }
  const { block } = props;
  const link = async () => {
    setLinking(true);
    try {
      await attachLive(ix);
    } finally {
      setLinking(false);
    }
  };
  return (
    <div data-card-blocked={block} role="status" className="mt-1 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5 px-1 text-xs text-attention">
      <p className="min-w-0 flex-1 basis-64 [overflow-wrap:anywhere]">{t(ix.terminal_only && ix.kind === "screen" ? "chat-cardblocked.hooks_review" : ix.question_source_unavailable ? "chat-cardblocked.source_unavailable" : block === "attach" ? "chat-cardblocked.attach" : "chat-cardblocked.computer")}</p>
      {block === "attach" && (
        <Button size="sm" icon="link" busy={linking} disabled={linking} onClick={() => void link()}>
          {t("chat-chatview.attach")}
        </Button>
      )}
    </div>
  );
}
