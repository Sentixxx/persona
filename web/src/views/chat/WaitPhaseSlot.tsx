// Where a Persona conversation's wait shows (ChatView): the wait line (WaitPhaseLine, loaded lazily) while the node
// reports a step before the first words, otherwise what was there before (fallback: the plain Loading, or nothing).
import { lazy, Suspense, type ReactNode } from "react";
import { useSessionLive } from "../../lib/live";

const WaitPhaseLine = lazy(() => import("./WaitPhaseLine").then((m) => ({ default: m.WaitPhaseLine })));

export function WaitPhaseSlot({ mid, sid, fallback = null }: { mid: string; sid: string; fallback?: ReactNode }) {
  const live = useSessionLive(mid, sid);
  if (!live?.phase || live.phase === "replying") return <>{fallback}</>;
  return (
    <Suspense fallback={fallback}>
      <WaitPhaseLine live={live} />
    </Suspense>
  );
}
