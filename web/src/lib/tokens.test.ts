import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { formatTokens, hitRate, hitRuns, nearestStep, offlineRuns, totalTokens, type MachineUsage } from "./tokens";
import { perMinute, stackLayers, stepMinutes } from "./usage-rate";

// The token count rule every client shares (docs/design/DESIGN_SYSTEM.md "Token counts", #19300): the hub and the apps
// replay the same cases.
const fixture = JSON.parse(readFileSync(new URL("../../../spec/fixtures/token-count/cases.json", import.meta.url), "utf8")) as {
  cases: { name: string; input: { tokens: number }; expected: { text: string } }[];
};

describe("formatTokens", () => {
  it("has the shared cases", () => expect(fixture.cases.length).toBeGreaterThan(0));
  it.each(fixture.cases.map((c) => [c.name, c.input.tokens, c.expected.text] as const))("%s: %d → %s", (_, n, want) => {
    expect(formatTokens(n)).toBe(want);
  });
});

const usage = (points: MachineUsage["points"], step = 60): MachineUsage => ({
  machine_id: "m", online: true, range: "1h", step, points, total: {}, models: [], launchers: [], launchers_known: true,
});

describe("usage charts", () => {
  it("sums and the hit rate", () => {
    const u = { in: 10, cache_write: 20, cache_read: 270, out: 5, req: 3 };
    expect(totalTokens(u)).toBe(305);
    expect(hitRate(u)).toBe(0.9);
    expect(hitRate({ out: 5 })).toBeUndefined();
    expect(perMinute(600, { step: 600 }, 0)).toBe(60);
  });

  // The step under way covers only what had passed when the report came (#9205): 3 minutes into a 10-minute step its
  // sums are 3 minutes' worth, so its rate is the same as a whole step's at the same pace, and as the 1h view's minutes.
  it("divides the step under way by the part that has passed", () => {
    const tenMinutes = { step: 600, at: 6_000 + 180 };
    expect(stepMinutes(tenMinutes, 6_000)).toBe(3); // 3 minutes in
    expect(perMinute(3_000, tenMinutes, 6_000)).toBe(1_000);
    expect(stepMinutes(tenMinutes, 5_400)).toBe(10); // the step before: whole
    expect(stepMinutes({ step: 600, at: 6_000 + 20 }, 6_000)).toBe(1); // at least a minute
    expect(stepMinutes({ step: 600, at: 5_900 }, 6_000)).toBe(1); // this device's clock behind the hub's
    expect(stepMinutes({ step: 3_600, at: 7_200 + 1_800 }, 7_200)).toBe(30); // half an hour of an hourly step
    expect(stepMinutes({ step: 60, at: 6_030 }, 6_000)).toBe(1); // the 1h view's minutes, as before
    expect(stepMinutes({ step: 600 }, 6_000)).toBe(10); // no arrival time: whole steps
    const u = usage([{ t: 5_400, out: 10_000 }, { t: 6_000, out: 3_000 }], 600);
    u.at = 6_000 + 180;
    expect(stackLayers(u, ["out"])[0].points.map((p) => p.y1)).toEqual([1_000, 1_000]);
  });

  it("stacks the kinds from the bottom, per minute", () => {
    const u = usage([{ t: 0, in: 600, out: 1200, cache_write: 0, cache_read: 6000 }], 600);
    const layers = stackLayers(u, ["in", "out", "cache_read"]);
    expect(layers.map((l) => [l.kind, l.points[0].y0, l.points[0].y1])).toEqual([["in", 0, 60], ["out", 60, 180], ["cache_read", 180, 780]]);
  });

  it("finds offline runs and breaks the hit rate where there are too few replies", () => {
    const u = usage([
      { t: 0, in: 10, cache_read: 90, req: 5 },
      { t: 60, in: 10, cache_read: 90, req: 1 },
      { t: 120, gap: true },
      { t: 180, gap: true },
      { t: 240, in: 10, cache_read: 90, req: 3 },
    ]);
    expect(offlineRuns(u)).toEqual([[120, 240]]);
    expect(hitRuns(u).map((r) => r.map((p) => p.t))).toEqual([[0], [240]]);
    expect(nearestStep(u, 130)).toBeUndefined(); // over the offline time
    expect(nearestStep(u, 250)?.t).toBe(240);
  });
});
