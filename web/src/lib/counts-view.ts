import type { CountsView } from "./counts-wire";
import type { ManagerList } from "./managers";

export type KeptCountsViews = ReadonlyMap<string, CountsView>;

export function acceptCountsView(kept: KeptCountsViews, manager: string, value: unknown): KeptCountsViews {
  const view = value as CountsView | null;
  if (!view || typeof view.epoch !== "string" || !view.epoch || !Number.isSafeInteger(view.rev) || view.rev < 0 ||
      !Number.isFinite(view.as_of) || typeof view.build !== "string" || !view.counts || typeof view.counts !== "object" || Array.isArray(view.counts)) return kept;
  const count = view.counts.agents_needs_you;
  if (count !== undefined && (!count || !Number.isSafeInteger(count.n) || count.n < 0)) return kept;
  const previous = kept.get(manager);
  if (previous?.epoch === view.epoch && previous.rev >= view.rev) return kept;
  return new Map(kept).set(manager, view);
}

export function agentsNeedsYouCountState(
  kept: KeptCountsViews,
  features: readonly string[],
  roster: ManagerList | null,
  manager?: string,
): number | "pending" | undefined {
  if (!features.includes("counts_view")) return undefined;
  if (!roster) return "pending";
  const managers = roster.managers.filter((entry) => !entry.installing && (manager === undefined || entry.id === manager));
  if (!managers.length || (manager !== undefined && managers.length !== 1)) return undefined;
  let total = 0;
  let pending = false;
  for (const entry of managers) {
    if (entry.online && entry.counts_view !== true) return undefined;
    const view = kept.get(entry.id);
    if (!view && entry.online) {
      pending = true;
      continue;
    }
    const count = view?.counts.agents_needs_you;
    if (!count) return undefined;
    total += count.n;
  }
  return pending ? "pending" : total;
}
