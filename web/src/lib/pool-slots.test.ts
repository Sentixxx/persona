// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { EXECUTION_POOL_SLOTS } from "./execution-pools";
import type { ModelPurpose } from "./model-config";
import {
  addPoolSlotSource,
  effectiveSlotPool,
  loadPoolSlotSources,
  poolBindingSlot,
  poolBindingSlots,
  poolPanels,
  poolReferenceIndex,
  poolSlotGroups,
  purposePoolSlot,
  registerPoolBindingSlot,
  registerPoolPanel,
  resetPoolSlotsForTest,
  subscribePoolSlots,
  type PoolBindingContext,
} from "./pool-slots";

const core = new Set(EXECUTION_POOL_SLOTS.map((s) => s.id));
const purpose = (id: string, pool?: string): ModelPurpose => ({
  id, name: id, group: "", kind: "launcher", override: {}, effective: {}, revision: 4, ...(pool ? { pool } : {}),
});

afterEach(() => {
  resetPoolSlotsForTest((id) => core.has(id));
  vi.unstubAllGlobals();
});

describe("pool slot registry", () => {
  it("holds the core slots in their groups, ordered", () => {
    const inGroup = (g: string) => poolBindingSlots().filter((s) => s.group === g).map((s) => s.id);
    expect(inGroup("assistant")).toEqual(["chat", "agent", "schedule", "meeting.room"]);
    expect(inGroup("background")).toEqual(["triage", "supervise", "naming", "kb", "translate"]);
    expect(inGroup("connectors")).toEqual(["inbox.agent"]);
    expect(poolBindingSlot("naming")?.group).toBe("background");
    expect(poolSlotGroups().map((g) => g.id)).toEqual(["assistant", "background", "work", "connectors"]);
  });

  it("refuses a second slot with a taken id but accepts the same object again", () => {
    const slot = purposePoolSlot({ id: "demo.slot", ownerModule: "demo", group: "work", labelKey: "x", hintKey: "y", purposeIds: ["demo"], requiredKind: "node" });
    registerPoolBindingSlot(slot);
    expect(() => registerPoolBindingSlot(slot)).not.toThrow();
    expect(() => registerPoolBindingSlot({ ...slot })).toThrow(/already registered/);
    expect(() => registerPoolPanel({ id: "demo.slot", group: "work", titleKey: "x", hintKey: "y", load: async () => () => null })).toThrow(/already registered/);
  });

  it("tells subscribers when something registers and draws unknown groups last", () => {
    const seen = vi.fn();
    const stop = subscribePoolSlots(seen);
    registerPoolPanel({ id: "demo.panel", group: "elsewhere", titleKey: "x", hintKey: "y", load: async () => () => null });
    stop();
    expect(seen).toHaveBeenCalledTimes(1);
    expect(poolPanels().map((p) => p.id)).toEqual(["demo.panel"]);
    expect(poolSlotGroups().at(-1)?.id).toBe("elsewhere");
  });

  it("follows the inherited slot while a slot is unset", () => {
    const supervise = poolBindingSlot("supervise")!;
    const naming = poolBindingSlot("naming")!;
    const ctx: PoolBindingContext = { purposes: [purpose("assistant.main", "main-pool"), purpose("assistant.supervise")], routing: { triagePoolId: "api-pool" } };
    expect(effectiveSlotPool(supervise, ctx)).toEqual({ poolId: "main-pool", inherited: true });
    expect(effectiveSlotPool(naming, ctx)).toEqual({ poolId: "api-pool", inherited: true });
    expect(effectiveSlotPool(naming, { ...ctx, routing: { triagePoolId: "api-pool", namingPoolId: "own" } })).toEqual({ poolId: "own", inherited: false });
  });

  it("indexes who refers to each pool from slots and panels, never by inheritance", () => {
    const ctx: PoolBindingContext = { purposes: [purpose("assistant.main", "p1"), purpose("agent.new", "p1")], routing: {} };
    const index = poolReferenceIndex(poolBindingSlots(), ctx, { projects: [{ poolId: "p2", label: "Docs" }, { poolId: "p1", label: "Site" }] }, (s) => s.id);
    expect(index.get("p1")).toEqual(["chat", "agent", "Site"]);
    expect(index.get("p2")).toEqual(["Docs"]);
    expect(index.has("")).toBe(false);
  });

  it("saves a module's purpose slot on that purpose's record with its revision", async () => {
    const sent: Array<{ url: string; method: string; body: unknown; manager: string | null }> = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      sent.push({ url, method: init?.method ?? "GET", body: init?.body ? JSON.parse(String(init.body)) : undefined, manager: new Headers(init?.headers).get("X-Persona-Manager") });
      return new Response("{}", { status: 200, headers: { "content-type": "application/json" } });
    }));
    const slot = purposePoolSlot({ id: "demo.agent", group: "connectors", labelKey: "x", hintKey: "y", purposeIds: ["demo.agent"], requiredKind: "node" });
    const ctx: PoolBindingContext = { purposes: [purpose("demo.agent", "old")] };
    expect(slot.read(ctx)).toBe("old");
    await slot.write("", ctx);
    expect(sent[0]).toMatchObject({ method: "PATCH", body: { revision: 4, pool: null } });
    expect(sent[0]?.url).toContain("/model-config/purposes/demo.agent");
    await expect(slot.write("p", { purposes: [] })).rejects.toThrow("demo.agent");
  });

  it("loads declared sources once, leaving out one that fails", async () => {
    const good = vi.fn(async () => registerPoolPanel({ id: "lazy.panel", group: "work", titleKey: "x", hintKey: "y", load: async () => () => null }));
    const bad = vi.fn(async () => { throw new Error("chunk failed"); });
    addPoolSlotSource(good);
    addPoolSlotSource(bad);
    addPoolSlotSource(good);
    await loadPoolSlotSources();
    await loadPoolSlotSources();
    expect(good).toHaveBeenCalledTimes(1);
    expect(bad).toHaveBeenCalledTimes(1);
    expect(poolPanels().map((p) => p.id)).toContain("lazy.panel");
  });
});
