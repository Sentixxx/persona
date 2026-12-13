import { t } from "../../i18n";
import type { Supervision } from "../../lib/supervision";

/** Localized presentation of the manager's durable acceptance recheck. */
export function acceptanceRecheckText(sup: Supervision | undefined): string | undefined {
  const waiting = sup?.acceptance_recheck;
  return waiting ? t("assistant-brief.recheck_returned", { reason: t(`assistant-brief.recheck_reason_${waiting.reason}`) }) : undefined;
}

export function RecheckStatus({ supervision }: { supervision?: Supervision }) {
  const recheck = supervision?.acceptance_recheck;
  return (
    <div role="status" data-acceptance-recheck className="w-full rounded-control border border-line bg-surface p-3 text-sm leading-relaxed">
      <div className="font-medium text-ink">{acceptanceRecheckText(supervision) || t("assistant-brief.recheck_loading")}</div>
      {recheck && <div className="mt-1 text-label text-ink-2">{t(recheck.queued ? "assistant-brief.recheck_queued" : "assistant-brief.recheck_retrying")}</div>}
    </div>
  );
}
