import { useLayoutEffect, useMemo } from "react";
import { createPortal } from "react-dom";
import { Icon } from "../../../ui/icons";

// The explanation an empty section used to show, under the chip: on hover after a short pause and on keyboard focus,
// as the fold-all button's tip (ui/FoldAllButton.tsx), left-aligned since the row starts at the page's edge.
const TIP =
  "pointer-events-none invisible absolute top-full left-0 z-30 mt-1 w-max max-w-60 rounded-control bg-tooltip-bg px-2.5 py-1.5 text-xs leading-snug text-tooltip-fg shadow-overlay transition-[visibility] peer-hover/fold:visible peer-hover/fold:delay-300 peer-focus-visible/fold:visible";

/** Where an empty section of the classic to-do page goes (D-6): its order in the row of "+" chips under the notes. */
export const ADD_CHIP_ORDER = { source: 1, repo: 2, topic: 3, decision: 4, agent: 5, naming: 6 } as const;

/**
 * An empty section of the to-do's page drawn as one small "+" chip in the row under the notes, instead of a headed box
 * of explanation. The section keeps rendering it (its state, dialogs and add action stay its own); the chip only lands
 * in the row (`row`), in its place by `order` in the markup itself whichever section answers first, so the tab order is
 * the row's and the page's markup is the same however its sections answered. Its click is the section's add button, or
 * for a section with nothing to add here, opens the section; `hint` is the explanation the empty section showed.
 */
export function DetailAddChip({ row, order, label, hint, onClick, testId }: {
  row: HTMLElement | null;
  order: number;
  label: string;
  hint: string;
  onClick: () => void;
  testId: string;
}) {
  // one to-do page at a time: its chips' test ids name their tips (no useId: the page's markup stays the same per to-do)
  const tipId = `${testId}-tip`;
  // its own box in the row, kept before the first chip that goes after it; gone with the chip, so an empty row is :empty
  const box = useMemo(() => (row ? row.ownerDocument.createElement("span") : null), [row]);
  useLayoutEffect(() => {
    if (!row || !box) return;
    box.className = "relative";
    box.dataset.order = String(order);
    const after = [...row.children].find((el) => Number((el as HTMLElement).dataset.order) > order);
    row.insertBefore(box, after ?? null);
    return () => box.remove();
  }, [row, box, order]);
  if (!box) return null;
  return createPortal(
    <>
      <button
        type="button"
        data-testid={testId}
        aria-describedby={tipId}
        onClick={onClick}
        className="peer/fold touch-hit inline-flex h-7 items-center gap-1 rounded-full px-2.5 text-label whitespace-nowrap text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-accent"
      >
        <Icon name="plus" size={12} stroke={2} />
        {label}
      </button>
      <span id={tipId} data-testid={tipId} className={TIP}>
        {hint}
      </span>
    </>,
    box,
  );
}
