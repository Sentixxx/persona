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
  navItems: [
    {
      key: "pools",
      path: "/pools",
      icon: "layers",
      label: () => (zh() ? "能力池" : "Pools"),
      short: () => (zh() ? "能力池" : "Pools"),
      color: "purple",
      after: "top",
    },
    {
      key: "topology",
      path: "/topology",
      icon: "hub",
      label: () => (zh() ? "设备拓扑" : "Topology"),
      short: () => (zh() ? "拓扑" : "Topology"),
      color: "teal",
      after: "machines",
    },
    {
      key: "providers",
      path: "/providers",
      icon: "plug",
      label: () => (zh() ? "提供商与网关" : "Providers"),
      short: () => (zh() ? "提供商" : "Providers"),
      color: "orange",
      after: "machines",
    },
  ],
  load: () => import("./execution-pools-code").then((m) => m.code),
};
