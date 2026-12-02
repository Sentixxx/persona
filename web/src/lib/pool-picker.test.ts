import { describe, expect, it } from "vitest";
import type { ExecutionCatalog } from "./execution";
import type { ExecutionPoolView } from "./execution-pools";
import { buildPoolOptions, concreteModelForPoolChoice, matchActivePoolChoice } from "./pool-picker";

const sampleCatalog: ExecutionCatalog = {
  machines: [],
  runtimes: [
    { runtime: "claude", efforts: ["low", "medium", "high"] },
    { runtime: "agy", efforts: ["low", "medium", "high", "xhigh"] },
  ],
  channels: [
    {
      name: "magpie",
      kind: "managed",
      models: [
        { canonical: "auto/claude-opus-5-5", name: "Claude Opus 5.5", efforts: ["low", "medium", "high"] },
        { canonical: "auto/claude-sonnet-5-5", name: "Claude Sonnet 5.5", efforts: ["low", "high"] },
      ],
    },
    {
      name: "native:agy",
      kind: "native",
      models: [
        { canonical: "gemini-4-neon-low", name: "Gemini 4 Neon (Low)" },
        { canonical: "gemini-4-neon-medium", name: "Gemini 4 Neon (Medium)" },
        { canonical: "gemini-4-neon-high", name: "Gemini 4 Neon (High)" },
        { canonical: "gemini-4-neon-xhigh", name: "Gemini 4 Neon (XHigh)" },
      ],
    },
  ],
  aliases: [
    { launcher: "magpie", spec: { runtime: "claude", channel: "magpie" } },
    { launcher: "agy", spec: { runtime: "agy", channel: "native:agy" } },
  ],
};

const samplePools: ExecutionPoolView[] = [
  {
    id: "claude-api",
    name: "Claude API",
    kind: "node",
    ready_machines: ["local"],
    active_tasks: 0,
    available_slots: 4,
    candidates: [
      { launcher: "magpie", spec: { runtime: "claude", channel: "magpie", model: "auto/claude-opus-5-5", effort: "high" } },
      { launcher: "magpie", spec: { runtime: "claude", channel: "magpie", model: "auto/claude-sonnet-5-5", effort: "high" } },
    ],
  },
  {
    id: "seed",
    name: "seed",
    kind: "node",
    ready_machines: ["local"],
    active_tasks: 0,
    available_slots: 4,
    candidates: [
      {
        launcher: "magpie",
        spec: { runtime: "claude", channel: "magpie", model: "super-relay/model_api/seed-serving-dev-test-20261128" },
      },
    ],
  },
  {
    id: "neon",
    name: "neon",
    kind: "node",
    ready_machines: ["local"],
    active_tasks: 0,
    available_slots: 4,
    candidates: [
      { launcher: "agy", spec: { runtime: "agy", channel: "native:agy", model: "gemini-4-neon-medium", effort: "medium" } },
    ],
  },
  {
    id: "codex-api",
    name: "Codex API",
    kind: "api",
    ready_machines: [],
    active_tasks: 0,
    available_slots: 4,
    spec: { runtime: "codex", channel: "magpie-codex", model: "auto/gpt-6-astra" },
  },
];

describe("pool-picker", () => {
  it("builds node pool options only, folds Antigravity effort variants, and preserves passthrough IDs", () => {
    const options = buildPoolOptions(samplePools, { execCatalog: sampleCatalog });
    expect(options.map((o) => o.id)).toEqual(["claude-api", "seed", "neon"]);

    const claude = options.find((o) => o.id === "claude-api")!;
    expect(claude.models[0]?.launcher).toBe("magpie");
    expect(claude.models.map((m) => m.model)).toEqual(["auto/claude-opus-5-5", "auto/claude-sonnet-5-5"]);
    expect(claude.models[0]?.efforts).toEqual(["low", "medium", "high"]);

    const seed = options.find((o) => o.id === "seed")!;
    expect(seed.models.map((m) => m.model)).toEqual(["super-relay/model_api/seed-serving-dev-test-20261128"]);

    const neon = options.find((o) => o.id === "neon")!;
    expect(neon.models[0]?.launcher).toBe("agy");
    expect(neon.models).toHaveLength(1);
    expect(neon.models[0]?.baseModel).toBe("gemini-4-neon");
    expect(neon.models[0]?.efforts).toEqual(["low", "medium", "high", "xhigh"]);
    expect(neon.models[0]?.variants).toEqual({
      low: "gemini-4-neon-low",
      medium: "gemini-4-neon-medium",
      high: "gemini-4-neon-high",
      xhigh: "gemini-4-neon-xhigh",
    });
    expect(concreteModelForPoolChoice(neon.models[0]!, "xhigh")).toBe("gemini-4-neon-xhigh");
    expect(concreteModelForPoolChoice(neon.models[0]!, "high")).toBe("gemini-4-neon-high");
    expect(concreteModelForPoolChoice(neon.models[0]!, "low")).toBe("gemini-4-neon-low");
  });

  it("matches active pool and model for both exact passthrough IDs and folded effort variants", () => {
    const options = buildPoolOptions(samplePools, { execCatalog: sampleCatalog });

    const seedHit = matchActivePoolChoice(options, {
      launcher: "magpie",
      model: "super-relay/model_api/seed-serving-dev-test-20261128",
    });
    expect(seedHit?.option.id).toBe("seed");
    expect(seedHit?.choice.baseModel).toBe("super-relay/model_api/seed-serving-dev-test-20261128");

    const neonHit = matchActivePoolChoice(options, {
      launcher: "agy",
      model: "gemini-4-neon-xhigh",
    });
    expect(neonHit?.option.id).toBe("neon");
    expect(neonHit?.choice.baseModel).toBe("gemini-4-neon");

    const claudeHit = matchActivePoolChoice(options, {
      launcher: "magpie",
      model: "auto/claude-sonnet-5-5",
      effort: "high",
    });
    expect(claudeHit?.option.id).toBe("claude-api");
    expect(claudeHit?.choice.model).toBe("auto/claude-sonnet-5-5");
  });
});
