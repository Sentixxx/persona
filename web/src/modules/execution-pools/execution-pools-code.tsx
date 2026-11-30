import type { ModuleCode, ModulePageProps } from "../../core/module-host";
import { ExecutionStudioWorkspace } from "./ExecutionStudioWorkspace";

function ExecutionPoolsPage(props: ModulePageProps) {
  return <ExecutionStudioWorkspace {...props} />;
}

export const code: ModuleCode = {
  Page: ExecutionPoolsPage,
};
