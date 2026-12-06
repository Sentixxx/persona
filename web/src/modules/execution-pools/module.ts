// Execution Pools, Providers & Gateways, and Device Topology module.
// Plugs into Persona Core via ModuleDescriptor with zero Core edits and zero first-screen bundle cost.
import { moduleFeature } from "../../core/module-flags";
import type { ModuleDescriptor } from "../../core/module-host";
import { currentLanguage } from "../../i18n";

const zh = () => currentLanguage() !== "en";

export const executionPoolsModule: ModuleDescriptor = {
  id: "execution-pools",
  feature: moduleFeature("execution-pools"),
  title: () => (zh() ? "能力池与模型" : "Execution Pools"), // i18n-ignore
  description: () =>
    zh()
      ? "可视化管理模型能力池、提供商与网关、默认模型绑定及设备拓扑。" // i18n-ignore
      : "Manage execution pools, providers & gateways, default model bindings, and device topology.",
  routes: [
    { base: "pools", title: () => (zh() ? "能力池" : "Execution Pools") }, // i18n-ignore
    { base: "providers", title: () => (zh() ? "提供商与网关" : "Providers & Gateways") }, // i18n-ignore
    { base: "topology", title: () => (zh() ? "设备拓扑" : "Device Topology") }, // i18n-ignore
  ],
  modelsPages: [{
    key: "pools",
    before: "connections",
    label: () => (zh() ? "能力池" : "Pools"), // i18n-ignore
    hint: () => (zh() ? "新建工作时可直接点名的能力池。" : "The pools you can name when starting work."), // i18n-ignore
    anchors: ["settings-execution-pools", "execution-pools", "execution-pool-defaults"],
  }],
  settingsRows: ["models.computers"],
  settingsSearch: [
    {
      tab: "models",
      group: () => (zh() ? "能力池" : "Execution pools"), // i18n-ignore
      hint: () => (zh() ? "新建能力池 / 测试路由" : "New pool / Test routing"), // i18n-ignore
      anchor: "settings-execution-pools",
      modelsPage: "pools",
    },
    {
      tab: "models",
      group: () => (zh() ? "电脑分组" : "Computer groups"), // i18n-ignore
      anchor: "settings-execution-zones",
      modelsPage: "computers",
      anchors: ["settings-execution-zones", "execution-zones"],
    },
  ],
  newAgentSlots: ["advanced.options"],
  // Advanced pages stay reachable under Settings › Advanced and via direct routes (/pools, /providers, /topology).
  load: () => import("./execution-pools-code").then((m) => m.code),
};
