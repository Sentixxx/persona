// Execution Pools, Providers & Gateways, and Device Topology module.
// Plugs into Persona Core via ModuleDescriptor with zero Core edits and zero first-screen bundle cost.
import { currentLanguage } from "../../i18n";
import type { ModuleDescriptor } from "../../core/module-host";

const zh = () => currentLanguage() !== "en";

export const executionPoolsModule: ModuleDescriptor = {
  id: "execution-pools",
  title: () => (zh() ? "能力池与模型" : "Execution Pools"),
  description: () =>
    zh()
      ? "可视化管理模型能力池、提供商与网关、默认模型绑定及设备拓扑。"
      : "Manage execution pools, providers & gateways, default model bindings, and device topology.",
  routes: [
    { base: "pools", title: () => (zh() ? "能力池" : "Execution Pools") },
    { base: "providers", title: () => (zh() ? "提供商与网关" : "Providers & Gateways") },
    { base: "topology", title: () => (zh() ? "设备拓扑" : "Device Topology") },
  ],
  // Advanced pages stay reachable under Settings › Advanced and via direct routes (/pools, /providers, /topology).
  load: () => import("./execution-pools-code").then((m) => m.code),
};
