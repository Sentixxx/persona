import { t } from "../i18n";
import type { StatusMarkState } from "../lib/types";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { SegmentedTrack } from "../ui/Segmented";
import { StatusMark } from "../ui/StatusMark";

export function SidebarSegments<Key extends string>({ options, selection, onChoose, filters, compact }: {
  options: readonly { key: Key; label: string; short?: string; count?: number; state?: StatusMarkState; icon?: "workflow" }[];
  selection: Key;
  onChoose: (key: Key) => void;
  filters?: boolean;
  compact?: boolean;
}) {
  const selected = options.findIndex((option) => option.key === selection);
  const length = options.length;
  return (
    <SegmentedTrack
      role="radiogroup"
      label={t(filters ? "sidebar.quick_filters" : "sidebar.grouping_header")}
      thumbClassName="rounded-full"
      className={cx("flex min-w-0 gap-0.5 p-0.5", filters ? "flex-wrap rounded-control" : "rounded-full", compact ? "mx-0.5 mt-1" : !filters && "mx-1 mt-1.5")}
    >
      {options.map(({ key, label, short, count, state, icon }, index) => {
        const on = index === selected;
        return (
          <button
            key={key}
            type="button"
            role="radio"
            aria-checked={on}
            aria-label={count === undefined ? label : `${label} ${count}`}
            title={short ? label : undefined}
            data-selected={on}
            tabIndex={index === Math.max(selected, 0) ? 0 : -1}
            onClick={() => onChoose(key)}
            onKeyDown={(event) => {
              const next = event.key === "ArrowRight" || event.key === "ArrowDown" ? (index + 1) % length
                : event.key === "ArrowLeft" || event.key === "ArrowUp" ? (index + length - 1) % length
                : event.key === "Home" ? 0 : event.key === "End" ? length - 1 : -1;
              if (next < 0) return;
              event.preventDefault();
              onChoose(options[next].key);
              event.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>(':scope > [role="radio"]')[next]?.focus();
            }}
            className={cx(
              "touch-hit relative z-10 flex min-w-0 items-center justify-center gap-1 whitespace-nowrap rounded-full px-1.5 transition-colors duration-150",
              compact ? "h-5.5 text-[11px]" : "h-6 text-submeta",
              !filters && "flex-auto",
              on ? "font-medium text-ink" : "text-ink-2 hover:bg-hover hover:text-ink",
            )}
          >
            {state && <StatusMark state={state} size="sm" label={!compact} waiting={key === "bg_waiting"} />}
            {icon && <Icon name={icon} size={10} stroke={2} className="shrink-0 text-ink-3" />}
            <span className="truncate">{short ?? label}</span>
            {count !== undefined && <span className={cx("tabular-nums", on ? "text-ink-2" : "text-ink-3")}>{count}</span>}
          </button>
        );
      })}
    </SegmentedTrack>
  );
}
