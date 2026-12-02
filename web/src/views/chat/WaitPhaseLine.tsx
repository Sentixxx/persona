// A Persona conversation's wait before its first words, said as the assistant would say it (proto.SessionLive.Phase,
// node/assistant_live_phase.go). Until now the whole wait was one "Processing…", which reads as stuck when a cold turn
// takes most of a minute. Each line stands for a step the node saw happen, never a rotation of busy words: on the way
// ("On it, taking a look"), reading today's snapshot with the real count of what waits for the owner, reading the
// message, thinking. A wait past the node's threshold says so plainly and that sending again is not needed; a retry
// says it is trying again. Its words fade up when the step changes; slow is calm (no shimmer), not frantic.
// Loaded lazily from ChatView (WaitPhaseSlot), so the first screen keeps its plain Loading and its keys.
import { t } from "../../i18n";
import type { SessionLive } from "../../lib/types";
import { TICKING_DURATION, workDuration } from "../../lib/work-groups";
import { PixelGrid, Shimmer } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import "../../ui/stream/stream.css";

export type WaitPhaseKey = "starting" | "loading" | "loading_waiting" | "waiting" | "thinking" | "slow" | "retry";

/** What the wait line says for live, or null when there is no wait to tell (no phase, or the words came). */
export function waitPhaseWords(live: SessionLive | null | undefined): { key: WaitPhaseKey; text: string } | null {
  const phase = live?.phase;
  if (!phase || phase === "replying") return null;
  const thinking = phase === "thinking";
  if (!thinking && (live.retry_attempt ?? 0) > 0) return { key: "retry", text: t("chat-waitphase.retry") };
  if (!thinking && live.slow) {
    // how long it really waited: honest, and it shows the wait is alive
    const s = live.elapsed_s ?? 0;
    return { key: "slow", text: s > 0 ? `${t("chat-waitphase.slow")} · ${workDuration(s * 1000, TICKING_DURATION)}` : t("chat-waitphase.slow") };
  }
  if (phase === "loading") {
    const count = live.facts?.waiting_on_owner ?? 0;
    return count > 0
      ? { key: "loading_waiting", text: t("chat-waitphase.loading_waiting", { count }) }
      : { key: "loading", text: t("chat-waitphase.loading") };
  }
  return { key: phase, text: t(`chat-waitphase.${phase}`) };
}

function Mark({ k }: { k: WaitPhaseKey }) {
  if (k === "thinking") {
    return <Icon name="spark" size={13} className="shrink-0 text-thinking-ink motion-safe:animate-[status-breath_1.6s_ease-in-out_infinite]" />;
  }
  if (k === "slow") return <Icon name="clock" size={13} className="shrink-0 text-ink-3" />;
  return <PixelGrid />;
}

export function WaitPhaseLine({ live }: { live: SessionLive | null | undefined }) {
  const words = waitPhaseWords(live);
  if (!words) return null;
  const calm = words.key === "slow";
  return (
    <div role="status" aria-live="polite" data-wait-phase={words.key} className="flex min-w-0 items-center gap-2.5">
      <span className="flex size-[14px] shrink-0 items-center justify-center" data-wait-mark={words.key}>
        <Mark k={words.key} />
      </span>
      {/* keyed on the step: a new step's words fade up, the same step's do not move */}
      <span key={words.key} className="min-w-0 truncate text-[13px] font-medium motion-safe:animate-[fade-up_280ms_ease-out]">
        {calm ? <span className="text-ink-2">{words.text}</span> : <Shimmer>{words.text}</Shimmer>}
      </span>
    </div>
  );
}
