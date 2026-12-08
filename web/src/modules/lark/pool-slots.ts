// The lark connector's pool slot (lib/pool-slots.ts): where its `/agent` conversations start. The hub keeps no pool
// of the connector's own: its purpose (`lark.agent`) runs on the Default Agent's pool unless it has a model of its own
// (docs/assistant/execution-pools.md "Assistant purposes"), so the slot shows that pool and offers no picker.
// Named as a source by the module list; loaded when Pools Studio opens.
import { registerPoolBindingSlot, type PoolBindingSlot } from "../../lib/pool-slots";

export const LARK_AGENT_POOL_SLOT: PoolBindingSlot = {
  id: "lark.agent",
  ownerModule: "lark",
  group: "connectors",
  order: 10,
  labelKey: "execution.pool_slot_lark_agent",
  hintKey: "execution.pool_slot_lark_agent_hint",
  inheritKey: "execution.pool_slot_lark_agent_inherit",
  inheritFrom: "agent",
  purposeIds: ["lark.agent"],
  requiredKind: "node",
  read: () => "",
};

registerPoolBindingSlot(LARK_AGENT_POOL_SLOT);
