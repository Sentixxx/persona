import type { ModuleCode, ModuleModelsPageProps, ModulePageProps } from "../../core/module-host";
import { ExecutionPoolsCard } from "./ExecutionPoolsCard";
import { ExecutionStudioWorkspace } from "./ExecutionStudioWorkspace";
import { NewAgentPoolChoice } from "./NewAgentPoolChoice";
import { TopologyZonesCard } from "./TopologyZonesCard";

function ExecutionPoolsPage(props: ModulePageProps) {
  return <ExecutionStudioWorkspace {...props} />;
}

function PoolsModelsPage({ onMissing, onPage }: ModuleModelsPageProps) {
  return (
    <section id="settings-execution-pools" className="scroll-mt-4">
      <ExecutionPoolsCard onMissing={onMissing} onConnections={() => onPage("connections")} />
    </section>
  );
}

function ComputersZonesRow() {
  return (
    <section id="settings-execution-zones" className="scroll-mt-4">
      <TopologyZonesCard />
    </section>
  );
}

export const code: ModuleCode = {
  Page: ExecutionPoolsPage,
  modelsPages: { pools: PoolsModelsPage },
  settingsRows: { "models.computers": ComputersZonesRow },
  newAgent: { "advanced.options": NewAgentPoolChoice },
};
