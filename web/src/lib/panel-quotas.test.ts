import { describe, expect, it } from "vitest";
import { localLauncherProvider, localSubscriptionQuota, quotaFetchSkipped } from "./panel-quotas";
import { weeklyQuota } from "./quota";
import type { UsageAccount } from "./usage-windows";

describe("localSubscriptionQuota", () => {
  const now = new Date(Date.now() - 60_000).toISOString();
  const future = new Date(Date.now() + 3 * 86400_000).toISOString();
  const sample: UsageAccount = {
    id: "codex-1",
    provider: "codex",
    name: "Codex Pro",
    plan: "pro",
    local: true,
    machines: ["MacBook"],
    sampled_at: now,
    windows: [{ label: "7d", window_minutes: 10080, used_percent: 75, resets_at: future }],
  };

  it("maps an unambiguous local subscription window to the model panel rail's weekly quota", () => {
    const q = localSubscriptionQuota([sample], "codex", "MacBook");
    expect(q?.quota?.gateway_name).toBe("Codex Pro");
    const w = weeklyQuota(q);
    expect(w).toMatchObject({ remaining: 25, tone: "orange" });
    expect(w?.window.label).toBe("7d");
  });

  it("matches named local launchers via their agent or agent_type", () => {
    const claude: UsageAccount = { ...sample, id: "claude-1", provider: "claude", name: "Claude Max" };
    const provider = localLauncherProvider("claude-work", { name: "claude-work", agent: "claude" });
    expect(provider).toBe("claude");
    expect(localSubscriptionQuota([claude], provider, "MacBook")?.quota?.gateway_name).toBe("Claude Max");
    expect(localLauncherProvider("work-codex", { name: "work-codex", agent_type: "Codex" })).toBe("codex");
  });

  it("refuses to guess when two local accounts match or the machine differs", () => {
    expect(localSubscriptionQuota([sample], "codex", "OtherMac")).toBeUndefined();
    expect(localSubscriptionQuota([sample, { ...sample, id: "codex-2" }], "codex", "MacBook")).toBeUndefined();
    expect(localSubscriptionQuota([{ ...sample, stale: true }], "codex", "MacBook")).toBeUndefined();
  });

  it("never treats a registered local file as a launcher binding", () => {
    const file = { ...sample, display_only: true, machine_launchers: { box1: ["codex"] } };
    expect(localSubscriptionQuota([file], "codex", "MacBook", { machineId: "box1", launcherName: "codex" })).toBeUndefined();
    expect(localSubscriptionQuota([file, sample], "codex", "MacBook")?.quota?.gateway_name).toBe(sample.name);
  });

  it("matches Antigravity accounts across agy/antigravity aliases and selects the healthiest per-model pool", () => {
    const agyGroupsOnly: UsageAccount = {
      ...sample,
      id: "agy-1",
      provider: "agy",
      name: "Antigravity Pro",
      windows: [
        { label: "5h", window_minutes: 300, used_percent: 100, resets_at: future, model: "Gemini Models" },
        { label: "7d", window_minutes: 10080, used_percent: 100, resets_at: future, model: "Gemini Models" },
        { label: "5h", window_minutes: 300, used_percent: 20, resets_at: future, model: "Claude and GPT models" },
        { label: "7d", window_minutes: 10080, used_percent: 35, resets_at: future, model: "Claude and GPT models" },
      ],
    };
    for (const provider of ["agy", "antigravity", "antigravity-desktop"]) {
      const q = localSubscriptionQuota([agyGroupsOnly], provider, "MacBook");
      expect(q?.quota?.gateway_name).toBe("Antigravity Pro");
      expect(weeklyQuota(q)).toMatchObject({ remaining: 65, tone: "accent", window: { label: "7d" } });
    }
    const legacyAntigravity: UsageAccount = {
      ...sample,
      id: "antigravity-1",
      provider: "antigravity",
      name: "Antigravity Plan",
      windows: [
        { label: "5h", window_minutes: 300, used_percent: 95, resets_at: future, model: "Third party" },
        { label: "7d", window_minutes: 10080, used_percent: 30, resets_at: future },
      ],
    };
    expect(weeklyQuota(localSubscriptionQuota([legacyAntigravity], "agy", "MacBook"))).toMatchObject({ remaining: 70, tone: "accent" });
    // Refuses to guess when both agy and antigravity local accounts exist on the same machine.
    expect(localSubscriptionQuota([agyGroupsOnly, legacyAntigravity], "agy", "MacBook")).toBeUndefined();
  });

  it("prefers the pool with higher headroom when another pool is blocked on a shorter window", () => {
    const blockedShort: UsageAccount = {
      ...sample,
      id: "agy-2",
      provider: "agy",
      name: "Antigravity",
      windows: [
        { label: "5h", window_minutes: 300, used_percent: 100, resets_at: future, model: "Gemini Models" },
        { label: "7d", window_minutes: 10080, used_percent: 10, resets_at: future, model: "Gemini Models" },
        { label: "5h", window_minutes: 300, used_percent: 15, resets_at: future, model: "Claude and GPT models" },
        { label: "7d", window_minutes: 10080, used_percent: 40, resets_at: future, model: "Claude and GPT models" },
      ],
    };
    expect(weeklyQuota(localSubscriptionQuota([blockedShort], "agy", "MacBook"))).toMatchObject({ remaining: 60, tone: "accent" });
  });

  it("resolves per-launcher Antigravity quota via machine_launchers when multiple accounts exist on one machine", () => {
    const acctA: UsageAccount = {
      ...sample,
      id: "agy-a",
      provider: "antigravity",
      name: "Account A",
      machine_launchers: { box1: ["agy", "agy-acct-a"] },
      windows: [{ label: "7d", window_minutes: 10080, used_percent: 36, resets_at: future, model: "Gemini Models" }],
    };
    const acctB: UsageAccount = {
      ...sample,
      id: "agy-b",
      provider: "antigravity",
      name: "Account B",
      machine_launchers: { box1: ["agy-acct-b"] },
      windows: [{ label: "7d", window_minutes: 10080, used_percent: 99, resets_at: future, model: "Gemini Models" }],
    };
    const all = [acctA, acctB];

    expect(weeklyQuota(localSubscriptionQuota(all, "agy", "MacBook", { machineId: "box1", launcherName: "agy" }))).toMatchObject({ remaining: 64, tone: "accent" });
    expect(weeklyQuota(localSubscriptionQuota(all, "agy", "MacBook", { machineId: "box1", launcherName: "agy-acct-a" }))).toMatchObject({ remaining: 64, tone: "accent" });
    expect(weeklyQuota(localSubscriptionQuota(all, "agy", "MacBook", { machineId: "box1", launcherName: "agy-acct-b" }))).toMatchObject({ remaining: 1, tone: "red" });

    // Unbound launcher or duplicate binding stays fail-closed (never guesses across accounts).
    expect(localSubscriptionQuota(all, "agy", "MacBook", { machineId: "box1", launcherName: "agy-other" })).toBeUndefined();
    expect(localSubscriptionQuota(all, "agy", "MacBook", { machineId: "box2", launcherName: "agy-acct-a" })).toBeUndefined();
    expect(localSubscriptionQuota([acctA], "agy", "MacBook", { machineId: "box1", launcherName: "agy-acct-b" })).toBeUndefined();
    expect(localSubscriptionQuota([acctA], "agy", "MacBook", { machineId: "box2", launcherName: "agy" })).toBeUndefined();
    const dup: UsageAccount = { ...acctB, id: "agy-dup", machine_launchers: { box1: ["agy-acct-a"] } };
    expect(localSubscriptionQuota([acctA, dup], "agy", "MacBook", { machineId: "box1", launcherName: "agy-acct-a" })).toBeUndefined();
  });
});

describe("quotaFetchSkipped", () => {
  it("skips gatewayless Antigravity sources and wrappers", () => {
    for (const source of ["agy", "agy-remote", "antigravity-desktop"]) {
      expect(quotaFetchSkipped(`launcher-${source}`, { name: `launcher-${source}`, source })).toBe(true);
    }
    expect(quotaFetchSkipped("agy-acct-a", { name: "agy-acct-a", source: "path", agent: "agy" })).toBe(true);
    expect(quotaFetchSkipped("agy-acct-b", { name: "agy-acct-b", source: "zshrc", agent_type: "antigravity" })).toBe(true);
    expect(quotaFetchSkipped("agy-gw", { name: "agy-gw", source: "path", agent: "agy", base_url: "https://gw.example.com" })).toBe(false);
  });
});
