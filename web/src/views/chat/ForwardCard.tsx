import { Suspense } from "react";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { removeContext, useContexts } from "../../lib/links";
import type { Context } from "../../lib/turns";

const group = () => import("./ForwardGroup");
const ForwardGroupBars = lazyPage(() => group().then((module) => module.ForwardGroupBars));
const ForwardGroupCards = lazyPage(() => group().then((module) => module.ForwardGroupCards));
const ForwardBar = lazyPage(() => import("./ForwardBar").then((module) => module.ForwardBar));

export function ForwardBars({ draftKey, onRemove }: { draftKey: string; onRemove?: () => void }) {
  const forwards = useContexts(draftKey).filter((ref) => ref.kind === "forward");
  if (!forwards.length) return null;
  return (
    <div className="flex flex-col gap-1.5 px-0.5 pt-0.5" data-forwards>
      <Suspense fallback={null}>
        {forwards.length > 1 ? (
          <ForwardGroupBars forwards={forwards} draftKey={draftKey} onRemove={onRemove} />
        ) : (
          <ForwardBar
            forward={forwards[0]}
            onRemove={() => {
              removeContext(draftKey, forwards[0].id);
              onRemove?.();
            }}
          />
        )}
      </Suspense>
    </div>
  );
}

export function ForwardCards({ blocks, count }: { blocks: Context[]; count: number }) {
  return (
    <Suspense fallback={<span className="text-xs font-medium text-ink-3" data-forward-group-pending>{t("chat-forward.group_heading", { count })}</span>}>
      <ForwardGroupCards blocks={blocks} />
    </Suspense>
  );
}
