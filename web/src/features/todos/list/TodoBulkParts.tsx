// The small pieces of selecting several to-dos (2026-12-01): a row's check box, a section's Select all, and the
// toolbar's Select. The bar with the actions is TodoBulkBar.tsx.
import { useContext } from "react";
import { t } from "../../../i18n";
import { cx } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { TodoBulkContext, useBulkOn } from "./bulk-store";
import type { TodoBulk } from "./useTodoBulk";

/** A row's check box while selecting, where its tick ring is otherwise: a square, filled when picked, red when its last
 *  call failed. Drawn only: the row's own button is the checkbox a click, Space or a screen reader uses. */
export function BulkBox({ checked, failed, className }: { checked: boolean; failed?: boolean; className?: string }) {
  return (
    <span
      aria-hidden
      data-testid="todo-bulk-check"
      data-checked={checked || undefined}
      className={cx(
        "flex size-4 shrink-0 items-center justify-center rounded-[4px] border transition-colors",
        failed ? "border-red bg-red text-white" : checked ? "border-accent-ink bg-accent-ink text-surface" : "border-line-strong text-transparent",
        className,
      )}
    >
      <Icon name={failed ? "x" : "check"} size={10} stroke={2.6} />
    </span>
  );
}

/** Why a picked row's last call failed, under its title. */
export function BulkError({ error }: { error: string }) {
  return (
    <div data-testid="todo-bulk-error" title={error} className="mt-0.5 flex min-w-0 items-center gap-1 text-submeta text-red">
      <Icon name="alertCircle" size={11} stroke={2.2} className="shrink-0" />
      <span className="truncate">{error}</span>
    </div>
  );
}

/** A section's Select all / Deselect all while selecting (`state` from `useBulkSection`); `name` is the section's. */
export function BulkSectionToggle({ ids, state, name, className }: { ids: readonly string[]; state: "none" | "some" | "all"; name: string; className?: string }) {
  const store = useContext(TodoBulkContext);
  if (!store) return null;
  const label = state === "all" ? t("todos.bulk_section_none") : t("todos.bulk_section_all");
  return (
    <button
      type="button"
      data-testid="todo-bulk-section"
      data-state={state}
      aria-label={`${label}: ${name}`}
      onClick={(e) => {
        e.stopPropagation();
        store.toggleMany(ids);
      }}
      className={cx("touch-hit flex shrink-0 items-center rounded-chip px-1.5 text-submeta font-medium whitespace-nowrap text-accent-ink hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent", className)}
    >
      {label}
    </button>
  );
}

/** The toolbar's Select: turns selecting on, and off again. */
export function BulkModeButton({ bulk }: { bulk: TodoBulk }) {
  const on = useBulkOn(bulk.store);
  return (
    <button
      type="button"
      data-testid="todos-bulk-toggle"
      aria-pressed={on}
      onClick={() => (on ? bulk.exit() : bulk.enter())}
      className={cx(
        "touch-hit inline-flex h-8 shrink-0 items-center rounded-control px-2.5 text-submeta font-medium whitespace-nowrap transition-colors focus-visible:outline-2 focus-visible:outline-accent",
        on ? "bg-accent-tint text-accent-ink" : "bg-inset text-ink-2 shadow-hairline hover:bg-hover hover:text-ink",
      )}
    >
      {t("todos.bulk_select")}
    </button>
  );
}
