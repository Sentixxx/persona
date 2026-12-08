// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { EXECUTION_POOL_SLOTS } from "../../lib/execution-pools";
import { registerPoolBindingSlot, registerPoolPanel, resetPoolSlotsForTest, purposePoolSlot, type PoolBindingContext, type PoolPanelProps } from "../../lib/pool-slots";
import { POOL_SLOTS_FOLD_KEY, PoolSlotsBoard, PoolUsageBadge, usePoolSlots } from "./PoolSlotsBoard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const core = new Set(EXECUTION_POOL_SLOTS.map((s) => s.id));
let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const ctx: PoolBindingContext = {
  purposes: [
    { id: "assistant.main", name: "", group: "", kind: "launcher", pool: "node-a", override: {}, effective: {}, revision: 1 },
  ],
  routing: { triagePoolId: "api-a" },
};

function Harness() {
  const slots = usePoolSlots(ctx);
  return (
    <>
      <PoolSlotsBoard slots={slots} ctx={ctx} pools={[{ id: "node-a", kind: "node" }]} renderBinding={(s) => <span key={s.id} data-binding={s.id} />} />
      <div data-testid="badge-node-a"><PoolUsageBadge users={slots.references.get("node-a")} /></div>
    </>
  );
}

const q = <T extends Element = HTMLElement>(sel: string) => host.querySelector<T>(sel);
const click = async (sel: string) => {
  await act(async () => { q<HTMLButtonElement>(sel)!.click(); });
  await flush();
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetPoolSlotsForTest((id) => core.has(id));
});

describe("PoolSlotsBoard", () => {
  it("keeps only the assistant group open at first and says what folded groups hold", async () => {
    await act(async () => root.render(<Harness />));
    await flush();
    expect(q('[data-binding="chat"]')).not.toBeNull();
    expect(q('[data-binding="triage"]')).toBeNull();
    expect(q('[data-testid="pool-slot-group-summary-background"]')?.textContent).toBe(t("execution.pool_group_bound", { bound: 1, total: 3 }));
    await click('[data-testid="pool-slot-group-toggle-background"]');
    expect(q('[data-binding="naming"]')).not.toBeNull();
    expect(JSON.parse(localStorage.getItem(POOL_SLOTS_FOLD_KEY)!)).toMatchObject({ "group:background": true });
  });

  it("folds the whole board and remembers it", async () => {
    await act(async () => root.render(<Harness />));
    await flush();
    await click('[data-testid="pool-slots-board-toggle"]');
    expect(q('[data-pool-slot-group]')).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<Harness />));
    await flush();
    expect(q('[data-pool-slot-group]')).toBeNull();
  });

  it("counts a panel's references folded and loads the panel only when opened", async () => {
    const load = vi.fn(async () => function Demo({ pools }: PoolPanelProps) {
      return <p data-testid="demo-panel">{pools.length}</p>;
    });
    registerPoolPanel({
      id: "demo.panel",
      group: "work",
      titleKey: "execution.pool_panel_projects",
      hintKey: "execution.pool_panel_projects_hint",
      references: async () => [{ poolId: "node-a", label: "Docs" }, { poolId: "node-a", label: "Site" }],
      load,
    });
    await act(async () => root.render(<Harness />));
    await flush();
    expect(q('[data-testid="pool-slot-group-summary-work"]')?.textContent).toBe(t("execution.pool_group_refs", { count: 2 }));
    await click('[data-testid="pool-slot-group-toggle-work"]');
    expect(q('[data-testid="pool-panel-summary-demo.panel"]')?.textContent).toBe(t("execution.pool_panel_summary", { count: 2, pools: 1 }));
    expect(load).not.toHaveBeenCalled();
    await click('[data-testid="pool-panel-toggle-demo.panel"]');
    expect(load).toHaveBeenCalledTimes(1);
    expect(q('[data-testid="demo-panel"]')?.textContent).toBe("1");
    // The pool card mark counts the main chat slot and both projects.
    expect(q('[data-testid="badge-node-a"] [data-testid="pool-usage-badge"]')?.textContent).toBe(t("execution.pool_used_by_count", { count: 3 }));
  });

  it("leaves out what a module registered while that module is not present", async () => {
    registerPoolBindingSlot(purposePoolSlot({ id: "absent.slot", ownerModule: "no-such-module", group: "connectors", labelKey: "x", hintKey: "y", purposeIds: ["absent"], requiredKind: "node" }));
    await act(async () => root.render(<Harness />));
    await flush();
    expect(q('[data-pool-slot-group="connectors"]')).toBeNull();
  });

  it("shows a slot that only follows another without counting it as set or unset", async () => {
    registerPoolBindingSlot({ id: "follow.slot", group: "connectors", labelKey: "x", hintKey: "y", inheritFrom: "agent", purposeIds: ["follow"], requiredKind: "node", read: () => "" });
    await act(async () => root.render(<Harness />));
    await flush();
    expect(q('[data-testid="pool-slots-board-toggle"]')?.textContent).toContain(t("execution.pool_board_summary", { bound: 2, slots: 5, panels: 0 }));
    expect(q('[data-testid="pool-slot-group-summary-connectors"]')?.textContent).toBe("");
    await click('[data-testid="pool-slot-group-toggle-connectors"]');
    expect(q('[data-binding="follow.slot"]')).not.toBeNull();
  });
});
