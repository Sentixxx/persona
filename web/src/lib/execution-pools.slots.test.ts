import { describe, expect, it } from "vitest";
import { PRIMARY_POOL_SLOTS } from "./execution-pools";

describe("PRIMARY_POOL_SLOTS", () => {
  it("binds the main chat pool to both the main purpose and conversation defaults", () => {
    const chat = PRIMARY_POOL_SLOTS.find((s) => s.key === "chat");
    expect(chat?.purposeIds).toEqual(["assistant.main", "assistant"]);
    // Without syncAll only assistant.main is saved and new conversations keep the bare default launcher.
    expect(chat?.syncAll).toBe(true);
  });
});
