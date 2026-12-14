// @vitest-environment jsdom
// The Resources page's first screen (#21789): today's tokens with the hub's pace (#21788) and without it, the
// computers' CPU and memory together with only the exceptions under them, and the quotas left in their tones.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Machine, MachineMetrics } from "../../lib/types";
import type { UsageHours } from "../../lib/usage-history";
import type { UsageAccount } from "../../lib/usage-windows";

const hub = vi.hoisted(() => ({ hours: null as unknown, accounts: [] as unknown[] }));
vi.mock("../../lib/usage-history", async (orig) => ({
  ...(await orig<typeof import("../../lib/usage-history")>()),
  fetchUsageHours: () => (hub.hours ? Promise.resolve(hub.hours) : Promise.reject(new Error("an older hub"))),
}));
vi.mock("../../lib/usage-windows", async (orig) => ({
  ...(await orig<typeof import("../../lib/usage-windows")>()),
  useUsageWindows: () => hub.accounts,
}));
import { fleetOf, ResourcesSummary, windowName, type ResourcesSection } from "./ResourcesSummary";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const GB = 2 ** 30;
let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  // the chart measures its width
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  hub.hours = null;
  hub.accounts = [];
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const machine = (id: string, online = true, cores = 8): Machine => ({ id, name: id, online, system: { cores, memory: 16 * GB } }) as Machine;
const metric = (id: string, cpu: number, memUsed: number, memTotal = 16 * GB, today = 0): MachineMetrics => ({
  machine_id: id,
  online: true,
  points: [],
  latest: { t: 1, cpu, mem_used: memUsed, mem_total: memTotal },
  usage: { today: { in: today, cache_read: today * 9, req: 3 }, per_minute: 1000, recent: [] },
});

async function show(machines: Machine[], metrics: MachineMetrics[], sections: ResourcesSection[] = [], opened: string[] = []) {
  await act(async () => root.render(<ResourcesSummary machines={machines} metrics={metrics} onSection={(s) => sections.push(s)} onMachine={(id) => opened.push(id)} />));
  await act(async () => {});
}

describe("computers together", () => {
  it("weighs CPU by cores, adds memory up, and lists only the busy and the offline ones", () => {
    const f = fleetOf(
      [machine("a", true, 8), machine("b", true, 24), machine("c", false)],
      [metric("a", 95, 10 * GB), metric("b", 15, 4 * GB, 48 * GB)],
    );
    expect(f.cpu).toBeCloseTo((95 * 8 + 15 * 24) / 32);
    expect(f.cores).toBe(32);
    expect(f.mem).toBeCloseTo((14 / 64) * 100);
    expect([f.online, f.total]).toEqual([2, 3]);
    expect(f.exceptions.map((e) => [e.id, e.level])).toEqual([["a", "critical"], ["c", "offline"]]);
    expect(f.exceptions[0].detail).toBe("CPU 95%");
  });

  it("says memory alone when only memory is high, and nothing when all are well", () => {
    expect(fleetOf([machine("a")], [metric("a", 10, 13.5 * GB)]).exceptions.map((e) => [e.level, e.detail])).toEqual([["warning", "内存 84%"]]);
    expect(fleetOf([machine("a")], [metric("a", 10, 2 * GB)]).exceptions).toEqual([]);
  });

  it("opens an exception's computer, and each card's title goes to its section", async () => {
    const sections: ResourcesSection[] = [];
    const opened: string[] = [];
    await show([machine("a"), machine("b", false)], [metric("a", 96, 2 * GB)], sections, opened);
    act(() => host.querySelector<HTMLButtonElement>('[data-rs-exception="critical"]')!.click());
    expect(opened).toEqual(["a"]);
    expect(host.querySelector('[data-rs-exception="offline"]')?.textContent).toContain("离线");
    for (const id of ["rs-today-title", "rs-computers-title"]) act(() => host.querySelector<HTMLButtonElement>(`#${id}`)!.click());
    expect(sections).toEqual(["tokens", "computers"]);
  });
});

describe("today's tokens", () => {
  const hours = (pace?: UsageHours["pace"]): UsageHours => ({
    zone: "UTC",
    hours: [
      { t: 0, date: "2026-12-02", hour: 23, cache_read: 5 },
      { t: 3600, date: "2026-12-03", hour: 0, cache_read: 400 },
      { t: 7200, date: "2026-12-03", hour: 1, cache_read: 600 },
    ],
    machines: [],
    total: {},
    stored: true,
    pace,
  });

  it("says today's tokens, the day's projection and how far ahead of a usual day it is (the hub's pace)", async () => {
    hub.hours = hours({ today: 1_200_000, usual_by_now: 1_000_000, usual_day: 3_000_000, projected: 3_200_000, days: 7, usual_hours: Array(24).fill(125_000) });
    await show([machine("a")], [metric("a", 10, 2 * GB, 16 * GB, 10)]);
    expect(host.querySelector("[data-rs-used]")?.textContent).toBe("1.2M");
    expect(host.querySelector("[data-rs-projected]")?.textContent).toBe("≈ 3.2M");
    const ahead = host.querySelector("[data-rs-ahead]")!;
    expect(ahead.getAttribute("data-rs-ahead")).toBe("20");
    expect(ahead.textContent).toContain("比平时同一时刻多 20%");
  });

  it("without a pace (an older hub): today's hours added up, no projection", async () => {
    hub.hours = hours();
    await show([machine("a")], [metric("a", 10, 2 * GB, 16 * GB, 10)]);
    expect(host.querySelector("[data-rs-used]")?.textContent).toBe("1K");
    expect(host.querySelector("[data-rs-projected]")).toBeNull();
    expect(host.querySelector("[data-rs-ahead]")).toBeNull();
  });

  it("without the hours: the computers' cards added up", async () => {
    await show([machine("a"), machine("b")], [metric("a", 10, 2 * GB, 16 * GB, 10), metric("b", 10, 2 * GB, 16 * GB, 20)]);
    expect(host.querySelector("[data-rs-used]")?.textContent).toBe("300"); // (10 + 90) + (20 + 180)
  });
});

describe("subscription quotas", () => {
  const soon = new Date(Date.now() + 50 * 60_000).toISOString();
  const account = (id: string, windows: UsageAccount["windows"]): UsageAccount => ({ id, provider: "claude", name: id, windows, sampled_at: new Date().toISOString() });

  it("draws each window left in its tone, a reset time only on the ones running low, the tightest account first", async () => {
    hub.accounts = [
      account("calm", [{ label: "7d", window_minutes: 10080, used_percent: 30 }]),
      account("tight", [{ label: "5h", window_minutes: 300, used_percent: 86, resets_at: soon }, { label: "7d", window_minutes: 10080, used_percent: 41, resets_at: soon }]),
    ];
    await show([], []);
    const accounts = [...host.querySelectorAll("[data-rs-account]")].map((a) => a.getAttribute("data-rs-account"));
    expect(accounts).toEqual(["tight", "calm"]);
    const rows = [...host.querySelectorAll("[data-rs-account=tight] [data-rs-tone]")];
    expect(rows.map((r) => r.getAttribute("data-rs-tone"))).toEqual(["orange", "green"]);
    expect(rows[0].textContent).toContain("14%");
    expect(host.querySelector("[data-rs-account=tight]")?.textContent).toMatch(/后重置/);
    expect(host.querySelector("[data-rs-account=calm]")?.textContent).not.toMatch(/重置/);
  });

  it("has no card without an account, and no computers card without a computer", async () => {
    await show([], []);
    expect(host.querySelector(".rs-quotas")).toBeNull();
    expect(host.querySelector(".rs-computers")).toBeNull();
    expect(host.querySelector(".rs-today")).not.toBeNull();
  });

  it("names windows in words", () => {
    expect(windowName({ label: "5h", window_minutes: 300, used_percent: 0 })).toBe("5 小时");
    expect(windowName({ label: "7d", window_minutes: 10080, used_percent: 0 })).toBe("7 天");
    expect(windowName({ label: "7d", window_minutes: 10080, used_percent: 0, model: "opus" })).toBe("7 天 · opus");
    expect(windowName({ label: "x", window_minutes: 0, used_percent: 0, title: "Daily" })).toBe("Daily");
  });
});
