// The parts a Pools Studio component panel is drawn with (lib/pool-slots.ts "Component panels"), so every module's
// panel looks the same: a compact list of rows, each a name and a pool picker that offers the pools of one kind.
import type { ReactNode } from "react";
import { t } from "../i18n";
import type { PoolPanelPool, PoolSlotKind } from "../lib/pool-slots";
import { cx } from "./atoms";

/** The pool picker's look on Pools Studio's usage page and in its panels: a quiet field, not a bordered box. */
export const poolSelectClass =
  "h-8 w-full min-w-0 cursor-pointer rounded-control bg-field px-2.5 text-[12.5px] text-ink shadow-inset-field outline-none focus:shadow-none ring-inset focus:ring-1 focus:ring-accent disabled:cursor-default disabled:opacity-60 sm:w-[200px]";

export interface PoolPanelRow {
  id: string;
  label: string;
  /** A quieter second line (a scope). */
  detail?: string;
  control: ReactNode;
}

export function PoolPanelList({ rows, loading, empty }: { rows: readonly PoolPanelRow[]; loading: boolean; empty: string }) {
  if (loading) return <p className="px-4 py-3 text-[12px] text-ink-3">{t("execution.pool_panel_loading")}</p>;
  if (rows.length === 0) return <p className="px-4 py-3 text-[12px] text-ink-3">{empty}</p>;
  return (
    <ul className="max-h-72 divide-y divide-line overflow-y-auto" data-testid="pool-panel-list">
      {rows.map((r) => (
        <li key={r.id} className="flex items-center gap-3 py-2 pr-4 pl-8">
          <div className="min-w-0 flex-1">
            <div className="truncate text-[12.5px] text-ink-2">{r.label}</div>
            {r.detail && <div className="truncate text-[11px] text-ink-3">{r.detail}</div>}
          </div>
          {r.control}
        </li>
      ))}
    </ul>
  );
}

export function PoolPanelSelect({
  label,
  value,
  pools,
  kind,
  emptyText,
  disabled,
  onChange,
  testId,
}: {
  label: string;
  value: string;
  pools: readonly PoolPanelPool[];
  kind: PoolSlotKind;
  emptyText: string;
  disabled?: boolean;
  onChange: (poolId: string) => void;
  testId?: string;
}) {
  const allowed = pools.filter((p) => (p.kind === "api" ? "api" : "node") === kind);
  return (
    <select
      aria-label={label}
      data-testid={testId}
      value={value}
      disabled={disabled}
      onChange={(e) => onChange(e.target.value)}
      className={cx(poolSelectClass, "max-sm:max-w-[55%]")}
    >
      <option value="">{emptyText}</option>
      {value && !allowed.some((p) => p.id === value) && <option value={value}>{value}</option>}
      {allowed.map((p) => (
        <option key={p.id} value={p.id}>
          {p.name || p.id}
        </option>
      ))}
    </select>
  );
}
