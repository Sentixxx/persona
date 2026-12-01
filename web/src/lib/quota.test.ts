import { describe, expect, it } from "vitest";
import { gatewayName, poolTrouble, quotaAmount, quotaCount, quotaFooter, quotaPercent, quotaReset, quotaTone, quotaUnlimited, quotaUsage, weeklyQuota } from "./quota";

describe("launcher quota", () => {
  it("names the gateway by the hub's name, else its id", () => {
    expect(gatewayName({ gateway: "example-gateway", gateway_name: "示例网关" })).toBe("示例网关");
    expect(gatewayName({ gateway: "example-gateway" })).toBe("example-gateway");
    expect(gatewayName({ gateway: "", gateway_name: " " })).toBe("gateway");
  });

  it("reads amounts by unit", () => {
    expect(quotaAmount({ label: "每周", used: 496, limit: 800, unit: "usd" })).toBe("$496 / $800");
    expect(quotaAmount({ label: "每周", used: 2.5, limit: 10, unit: "usd" })).toBe("$2.50 / $10.00");
    expect(quotaAmount({ label: "每月", used: 6401, limit: 10000, unit: "credits" })).toBe("6.4K / 10K");
    expect(quotaAmount({ label: "TPM", used: 8400, limit: 500000, unit: "tokens" })).toBe("8.4K / 500K token");
    expect(quotaAmount({ label: "日", used: 3, limit: 100, unit: "requests" })).toBe("3 / 100 次");
    expect(quotaAmount({ label: "5 小时", used_ratio: 0.42, used: 42, limit: 100, unit: "percent" })).toBe("已用 42%");
    expect(quotaAmount({ label: "5 小时", used_ratio: 1, exhausted: true })).toBe("已用完");
    expect(quotaAmount({ label: "x" })).toBe("—");
  });

  // Token counts, and the request and credit counts beside them, read K / M / B in every language, never 万 / 亿
  // (docs/design/DESIGN_SYSTEM.md "Token counts", #19300).
  it("counts in K, M and B", () => {
    expect(quotaCount(287)).toBe("287");
    expect(quotaCount(12000)).toBe("12K");
    expect(quotaCount(210552323)).toBe("211M");
    expect(quotaUsage({ label: "今日", requests: 12_400, tokens: 210552323, cost_usd: 123.12 })).toBe("12.4K 次 · 211M token · $123");
    expect(quotaUsage({ label: "今日", requests: 1, tokens: 2 })).toBe("1 次 · 2 token");
  });

  it("moves up a unit where rounding reaches the next one (#9913)", () => {
    // the unit follows the number as it is shown, as formatTokens does (999,500 → 1M, not 1000K)
    expect(quotaCount(999_499)).toBe("999K");
    expect(quotaCount(999_500)).toBe("1M");
    expect(quotaCount(99_999_999)).toBe("100M");
    expect(quotaCount(999_999_999)).toBe("1B");
    expect(quotaCount(-999_999_999)).toBe("-1B");
    expect(quotaCount(999.4)).toBe("999");
    expect(quotaCount(999.5)).toBe("1K");
    expect(quotaAmount({ label: "每月", used: 999_999_800, limit: 1e9, unit: "tokens" })).toBe("1B / 1B token");
  });

  it("selects the tightest weekly window for a provider's rail bar, and nothing when it is unknown", () => {
    const answer = { quota: { gateway: "g", budget: [{ label: "每周预算", used_ratio: 0.62 }], pools: [
      { name: "a", windows: [{ label: "5 小时", used_ratio: 0.99 }, { label: "每周", used_ratio: 0.77, resets_at: "2099-01-01T00:00:00Z" }] },
      { name: "b", windows: [{ label: "monthly", used_ratio: 0.95 }] },
    ] } };
    expect(weeklyQuota(answer)).toMatchObject({ remaining: 23, tone: "orange", window: { label: "每周", resets_at: "2099-01-01T00:00:00Z" } });
    expect(weeklyQuota({ quota: { gateway: "g", budget: [{ label: "weekly", used_ratio: 0.95 }] } })).toMatchObject({ remaining: 5, tone: "red" });
    expect(weeklyQuota({ quota: { gateway: "g", budget: [{ label: "weekly", used_ratio: 0.1, exhausted: true }] } })).toMatchObject({ remaining: 0, tone: "red" });
    expect(weeklyQuota({ quota: { gateway: "g", budget: [{ label: "weekly", used_ratio: 0.2 }, { label: "weekly", exhausted: true }] } })).toMatchObject({ remaining: 0, tone: "red", window: { exhausted: true } });
    expect(weeklyQuota({ quota: { gateway: "g", budget: [{ label: "weekly", used: 8, limit: 10 }] } })).toMatchObject({ remaining: 20, tone: "orange" });
    expect(weeklyQuota({ quota: { gateway: "g", budget: [{ label: "monthly", used_ratio: 0.5 }] } })).toBeUndefined();
    expect(weeklyQuota({ unsupported: true, error: "no" })).toBeUndefined();
  });

  it("tones a bar by how much is used", () => {
    expect(quotaTone(0.5)).toBe("accent");
    expect(quotaTone(0.7)).toBe("orange");
    expect(quotaTone(0.9)).toBe("red");
    expect(quotaTone(0.1, true)).toBe("red");
    expect(quotaPercent(1.4)).toBe(100);
    expect(quotaPercent(-1)).toBe(0);
  });

  it("tells trouble from a pool without a quota interface", () => {
    expect(poolTrouble({ name: "a" })).toBe(false);
    expect(poolTrouble({ name: "a", state: "unsupported" })).toBe(false);
    expect(poolTrouble({ name: "a", state: "cooldown" })).toBe(true);
  });

  it("reads resets and the footer", () => {
    const now = Date.parse("2026-11-04T08:00:00Z");
    expect(quotaReset("2026-11-04T07:00:00Z", now)).toBe("已重置");
    expect(quotaReset("2026-11-05T07:00:00Z", now)).toMatch(/重置$/);
    expect(quotaReset("nope", now)).toBe("");
    expect(quotaUnlimited({ gateway: "g" })).toBe(true);
    expect(quotaUnlimited({ gateway: "g", note: "n" })).toBe(false);
    const footer = quotaFooter({ machine: "m1", checked_at: "t", quota: { gateway: "g", key_name: "k" } }, () => "示例电脑", () => "刚刚");
    expect(footer).toBe("网关 Key 名称：k；由 示例电脑 读取，Key 始终保留在该电脑本地；刚刚读取，1 分钟内再次打开将沿用此结果。");
    expect(quotaFooter({}, (x) => x, () => "")).toBe("");
  });
});
