import { describe, expect, it } from "vitest";
import "../../lib/execution-pools";
import { effectiveSlotPool, poolBindingSlot } from "../../lib/pool-slots";
import { LARK_AGENT_POOL_SLOT } from "./pool-slots";

describe("lark pool slot", () => {
  it("binds the connector's own purpose in the connectors group", () => {
    expect(poolBindingSlot("lark.agent")).toBe(LARK_AGENT_POOL_SLOT);
    expect(LARK_AGENT_POOL_SLOT).toMatchObject({ ownerModule: "lark", group: "connectors", requiredKind: "node", purposeIds: ["lark.agent"] });
  });

  it("follows the Default Agent's pool and offers no picker, as the hub keeps none of its own", () => {
    expect(LARK_AGENT_POOL_SLOT.write).toBeUndefined();
    expect(LARK_AGENT_POOL_SLOT.inheritFrom).toBe("agent");
    const ctx = { purposes: [{ id: "agent.new", name: "", group: "", kind: "launcher", pool: "node-a", override: {}, effective: {}, revision: 1 }] } as never;
    expect(effectiveSlotPool(LARK_AGENT_POOL_SLOT, ctx)).toEqual({ poolId: "node-a", inherited: true });
  });
});
