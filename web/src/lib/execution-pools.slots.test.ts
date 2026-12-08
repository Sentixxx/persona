// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { EXECUTION_POOL_SLOTS, NAMING_POOL_SLOT, PRIMARY_POOL_SLOTS, saveSlotPool, slotPoolId } from "./execution-pools";
import type { ModelPurpose } from "./model-config";

const purpose = (id: string, pool?: string): ModelPurpose => ({
  id, name: id, group: "", kind: id === "inbox.triage" ? "api" : "launcher", override: {}, effective: {}, revision: 1, ...(pool ? { pool } : {}),
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("execution pool slots", () => {
  it("store a pool reference on the purpose whose record runs it", () => {
    const chat = PRIMARY_POOL_SLOTS.find((s) => s.id === "chat");
    expect(chat?.purposeIds[0]).toBe("assistant.main");
    expect(chat?.group).toBe("assistant");
    expect(EXECUTION_POOL_SLOTS.find((s) => s.id === "supervise")?.purposeIds[0]).toBe("assistant.supervise");
  });

  it("read the pool ID directly, never matched back from model settings", () => {
    const chat = PRIMARY_POOL_SLOTS.find((s) => s.id === "chat")!;
    expect(slotPoolId(chat, [purpose("assistant.main", "fast-node")])).toBe("fast-node");
    expect(slotPoolId(chat, [purpose("assistant.main")])).toBe("");
  });

  it("make session routing's triage pool the one control for sorting", () => {
    const triage = PRIMARY_POOL_SLOTS.find((s) => s.id === "triage")!;
    expect(triage.purposeIds[0]).toBe("inbox.triage");
    expect(triage.requiredKind).toBe("api");
    expect(slotPoolId(triage, [purpose("inbox.triage", "fast-api")])).toBe("fast-api");
    expect(slotPoolId(triage, [purpose("inbox.triage", "fast-api")], "other")).toBe("other");
  });

  it("exposes session routing's auto-naming API pool slot", () => {
    expect(NAMING_POOL_SLOT.purposeIds).toEqual([]);
    expect(NAMING_POOL_SLOT.inheritFrom).toBe("triage");
    expect(NAMING_POOL_SLOT.requiredKind).toBe("api");
    expect(EXECUTION_POOL_SLOTS.some((s) => s.id === "naming")).toBe(true);
    expect(slotPoolId(NAMING_POOL_SLOT, [], "triage-api", "naming-api")).toBe("naming-api");
    expect(slotPoolId(NAMING_POOL_SLOT, [], "triage-api", "")).toBe("");
  });

  it("preserves sibling routing pool fields when saving triage or naming slots", async () => {
    const sent: Array<{ method: string; body?: Record<string, unknown> }> = [];
    vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "GET") {
        return new Response(JSON.stringify({
          config: {
            enabled: true,
            triage_pool_id: "triage-api",
            naming_pool_id: "naming-api",
            project_model_sort: { suggest_threshold: 0.6, assign_threshold: 0.85, hourly_call_budget: 20 },
          },
        }), { status: 200, headers: { "content-type": "application/json" } });
      }
      sent.push({ method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
      return new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "content-type": "application/json" } });
    }));

    const triage = PRIMARY_POOL_SLOTS.find((s) => s.id === "triage")!;
    await saveSlotPool(triage, "triage-v2", [purpose("inbox.triage")]);
    await saveSlotPool(NAMING_POOL_SLOT, "naming-v2", []);

    expect(sent).toHaveLength(2);
    expect(sent[0]?.body).toMatchObject({
      triage_pool_id: "triage-v2",
      naming_pool_id: "naming-api",
      project_model_sort: { suggest_threshold: 0.6, assign_threshold: 0.85, hourly_call_budget: 20 },
    });
    expect(sent[1]?.body).toMatchObject({
      triage_pool_id: "triage-api",
      naming_pool_id: "naming-v2",
      project_model_sort: { suggest_threshold: 0.6, assign_threshold: 0.85, hourly_call_budget: 20 },
    });
  });

  it("name every slot through the catalog", () => {
    for (const slot of EXECUTION_POOL_SLOTS) {
      expect(slot.labelKey).toMatch(/^execution\.pool_slot_/);
      expect(slot.hintKey).toMatch(/^execution\.pool_slot_/);
    }
  });
});
