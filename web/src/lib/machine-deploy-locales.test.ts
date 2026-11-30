import { expect, it, vi } from "vitest";
import type { Machine } from "./types";

it.each([
  ["en", "Switching", "2 conversations", "1 conversation is"],
  ["zh-Hans", "正在切换", "2 个对话", "1 个对话"],
  ["ja", "切り替え中", "2 件の会話", "1 件の会話"],
] as const)("shows optional hot-update fields in %s", async (language, switching, two, one) => {
  vi.resetModules();
  const { initI18n } = await import("../i18n");
  await initI18n(language);
  const { machineDeployment } = await import("./machine-deploy");
  const machine: Machine = { id: "computer", name: "Example", online: true, node_version: "v2", kind: "link", can_deploy: true };
  expect(machineDeployment({ ...machine, deploy_phase: "switching" }).label).toBe(switching);
  expect(machineDeployment({ ...machine, legacy_runners: 2 }).message).toContain(two);
  expect(machineDeployment({ ...machine, legacy_runners: 1 }).message).toContain(one);
  expect(machineDeployment(machine).visible).toBe(false);
});

it("keeps the old deployment sequence and gives hot updates their own sequence", async () => {
  const { deploymentSteps } = await import("./machine-deploy");
  expect(deploymentSteps(false)).toEqual(["waiting_idle", "transferring", "draining", "restarting", "confirming", "done"]);
  expect(deploymentSteps(true)).toEqual(["transferring", "switching", "done"]);
});
