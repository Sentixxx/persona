// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentModel as LauncherAgentModel } from "../../lib/launcher-models";
import type { ModelPurpose } from "../../lib/model-config";
import { modelPatch } from "../../lib/model-config-execution";
import { draftToProfileInput, profileDraftProblems, profileToDraft } from "../../lib/model-profile-editor";
import { resolveFollowBinding } from "../../lib/new-agent-follow";
import {
  formatOrchestratorSummary,
  groupOrchestratorRoleCandidates,
  isOrchestratorModelId,
  resolveOrchestratorRoleDefaults,
  selectRoleVariantForFamily,
  validateRoleModelInput,
} from "../../lib/orchestrator-models";
import { OrchestratorPickers } from "./OrchestratorPickers";
import { initI18n } from "../../i18n";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const CATALOG: LauncherAgentModel[] = [
  { id: "gemini-4-neon-low", name: "Gemini 4 Neon (Low)", efforts: ["low", "high", "xhigh"], default_effort: "low" },
  { id: "gemini-4-neon-high", name: "Gemini 4 Neon (High)", efforts: ["low", "high", "xhigh"], default_effort: "high" },
  { id: "gemini-4-neon-xhigh", name: "Gemini 4 Neon (XHigh)", efforts: ["low", "high", "xhigh"], default_effort: "xhigh" },
  { id: "gemini-4-hydrogen-medium", name: "Gemini 4 Hydrogen (Medium)", efforts: ["medium", "high"], default_effort: "medium" },
  { id: "gemini-4-hydrogen-high", name: "Gemini 4 Hydrogen (High)", efforts: ["medium", "high"], default_effort: "high" },
  { id: "claude-sonnet-4", name: "Claude Sonnet 4" },
  {
    id: "gemini-pro-orchestrator-neon",
    name: "Orchestrator (Neon)",
    efforts: [],
    orchestrator: {
      default_planner: "gemini-4-neon-high",
      default_executor: "gemini-4-hydrogen-high",
    },
  },
];

describe("orchestrator-models & pickers", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("excludes Orchestrator models and groups role effort variants cleanly", () => {
    expect(isOrchestratorModelId("gemini-pro-orchestrator-neon")).toBe(true);
    expect(isOrchestratorModelId("gemini-4-neon-high")).toBe(false);

    const families = groupOrchestratorRoleCandidates(CATALOG);
    expect(families.map((f) => f.baseId)).toEqual(["gemini-4-neon", "gemini-4-hydrogen", "claude-sonnet-4"]);
    expect(families[0].variants.map((v) => v.effort)).toEqual(["low", "high", "xhigh"]);
    expect(families[2].variants).toHaveLength(1);
    expect(selectRoleVariantForFamily(families[0], "xhigh")).toBe("gemini-4-neon-xhigh");
    expect(selectRoleVariantForFamily(families[0])).toBe("gemini-4-neon-high");

    expect(validateRoleModelInput("gemini-pro-orchestrator-neon", CATALOG).problem).toBe("recursive");
    expect(validateRoleModelInput("bad model", CATALOG).problem).toBe("invalid");
    expect(validateRoleModelInput("gemini-4-neon-xhigh", CATALOG)).toEqual({ id: "gemini-4-neon-xhigh" });
  });

  it("resolves role defaults from inherited -> local_default -> catalog spec", () => {
    expect(
      resolveOrchestratorRoleDefaults({
        models: CATALOG,
        selectedModel: "gemini-pro-orchestrator-neon",
        localDefault: { orchestrator: { planner: "gemini-4-neon-xhigh" } },
      }),
    ).toEqual({ planner: "gemini-4-neon-xhigh", executor: "gemini-4-hydrogen-high" });

    expect(
      formatOrchestratorSummary(
        { planner: "gemini-4-neon-xhigh", executor: "gemini-4-hydrogen-medium" },
        CATALOG,
        { planner: "Planner", executor: "Executor" },
      ),
    ).toContain("Planner: Gemini 4 Neon (XHigh)");
  });

  it("renders Planner and Executor pickers and updates variant & family selections", () => {
    const onChange = vi.fn();
    act(() => {
      root.render(
        <OrchestratorPickers
          models={CATALOG}
          value={undefined}
          defaults={{ planner: "gemini-4-neon-high", executor: "gemini-4-hydrogen-high" }}
          onChange={onChange}
        />,
      );
    });

    const plannerSelect = host.querySelector<HTMLSelectElement>('[data-testid="orchestrator-planner-model"]')!;
    const plannerEffort = host.querySelector<HTMLSelectElement>('[data-testid="orchestrator-planner-effort"]')!;
    expect(plannerSelect.options[0].textContent).toContain("Gemini 4 Neon (High)");
    expect(plannerEffort.options[0].textContent).toContain("High");

    act(() => {
      plannerEffort.value = "xhigh";
      plannerEffort.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(onChange).toHaveBeenLastCalledWith({ planner: "gemini-4-neon-xhigh" });

    act(() => {
      plannerSelect.value = "claude-sonnet-4";
      plannerSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(onChange).toHaveBeenLastCalledWith({ planner: "claude-sonnet-4" });
  });

  it("builds modelPatch and profile payloads safely across versions", () => {
    const agyPurpose: ModelPurpose = {
      id: "agent.new",
      name: "Agents",
      group: "Models",
      kind: "launcher",
      override: {
        provider: "launcher.agy",
        model: "gemini-pro-orchestrator-neon",
        orchestrator: { planner: "gemini-4-neon-xhigh" },
      },
      effective: {
        provider: "launcher.agy",
        model: "gemini-pro-orchestrator-neon",
        orchestrator: { planner: "gemini-4-neon-xhigh" },
      },
      revision: 3,
      fields: ["provider", "model", "effort", "permission_mode"],
    };

    // Clearing orchestrator sends explicit null only when override previously held orchestrator. A model save carries
    // no permission mode: that choice lives in Safety & approvals (#19286).
    expect(
      modelPatch(agyPurpose, { provider: "launcher.agy", model: "gemini-pro-orchestrator-neon", effort: "", runtime: "" }),
    ).toEqual({
      revision: 3,
      provider: "launcher.agy",
      model: "gemini-pro-orchestrator-neon",
      effort: null,
      orchestrator: null,
    });

    // Unrelated non-orchestrator purpose must never emit orchestrator key.
    const claudePurpose: ModelPurpose = { ...agyPurpose, override: { provider: "launcher.claude", model: "opus" }, effective: { provider: "launcher.claude", model: "opus" } };
    expect(
      "orchestrator" in modelPatch(claudePurpose, { provider: "launcher.claude", model: "opus", effort: "high", runtime: "" }),
    ).toBe(false);

    // Profile draft validation blocks recursive Orchestrator roles and effort on Orchestrator models.
    const draft = profileToDraft({
      id: "p1",
      name: "P1",
      changes: [],
      purposes: {
        "agent.new": {
          provider: "launcher.agy",
          model: "gemini-pro-orchestrator-neon",
          orchestrator: { planner: "gemini-pro-orchestrator-neon" },
        },
      },
      tiers: {
        orch: {
          launcher: "agy",
          model: "gemini-pro-orchestrator-neon",
          orchestrator: { planner: "gemini-4-neon-xhigh", executor: "gemini-4-hydrogen-medium" },
        },
      },
    });
    expect(profileDraftProblems(draft).length).toBeGreaterThan(0);
    draft.purposes["agent.new"].orchestrator = { planner: "gemini-4-neon-xhigh" };
    expect(profileDraftProblems(draft)).toEqual([]);
    const input = draftToProfileInput(draft, 2);
    expect(input.purposes?.["agent.new"].orchestrator).toEqual({ planner: "gemini-4-neon-xhigh" });
    expect(input.tiers?.orch.orchestrator).toEqual({ planner: "gemini-4-neon-xhigh", executor: "gemini-4-hydrogen-medium" });

    // Follow binding preserves orchestrator defaults without effort.
    expect(
      resolveFollowBinding(
        {
          provider: "agy",
          model: "gemini-pro-orchestrator-neon",
          effort: "high",
          orchestrator: { planner: "gemini-4-neon-xhigh" },
        },
        null,
      ),
    ).toEqual({
      provider: "launcher.agy",
      model: "gemini-pro-orchestrator-neon",
      orchestrator: { planner: "gemini-4-neon-xhigh" },
    });
  });
});
