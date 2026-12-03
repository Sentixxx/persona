import { describe, expect, it } from "vitest";
import { EXECUTION_POOL_SLOTS, PRIMARY_POOL_SLOTS, slotPoolId } from "./execution-pools";
import type { ModelPurpose } from "./model-config";

const purpose = (id: string, pool?: string): ModelPurpose => ({
  id, name: id, group: "", kind: id === "inbox.triage" ? "api" : "launcher", override: {}, effective: {}, revision: 1, ...(pool ? { pool } : {}),
});

describe("execution pool slots", () => {
  it("store a pool reference on the purpose whose record runs it", () => {
    const chat = PRIMARY_POOL_SLOTS.find((s) => s.key === "chat");
    expect(chat?.purposeIds[0]).toBe("assistant.main");
    expect(chat?.store).toBe("purpose");
    expect(EXECUTION_POOL_SLOTS.find((s) => s.key === "supervise")?.purposeIds[0]).toBe("assistant.supervise");
  });

  it("read the pool ID directly, never matched back from model settings", () => {
    const chat = PRIMARY_POOL_SLOTS.find((s) => s.key === "chat")!;
    expect(slotPoolId(chat, [purpose("assistant.main", "fast-node")])).toBe("fast-node");
    expect(slotPoolId(chat, [purpose("assistant.main")])).toBe("");
  });

  it("make session routing's triage pool the one control for sorting", () => {
    const triage = PRIMARY_POOL_SLOTS.find((s) => s.key === "triage")!;
    expect(triage.store).toBe("triage");
    expect(triage.requiredKind).toBe("api");
    expect(slotPoolId(triage, [purpose("inbox.triage", "fast-api")])).toBe("fast-api");
    expect(slotPoolId(triage, [purpose("inbox.triage", "fast-api")], "other")).toBe("other");
  });

  it("name every slot through the catalog", () => {
    for (const slot of EXECUTION_POOL_SLOTS) {
      expect(slot.labelKey).toMatch(/^execution\.pool_slot_/);
      expect(slot.hintKey).toMatch(/^execution\.pool_slot_/);
    }
  });
});
