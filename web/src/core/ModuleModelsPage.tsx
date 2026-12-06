// A feature module's sub-page inside Settings › Models (core/module-host.ts `modelsPages`, docs/web/web.md "Modules"):
// loads the module's strings and code on first open and renders its page inside an error boundary. While the module is
// off it draws nothing, and a throw leaves only that page out.
import { Component, useEffect, useState, type ReactNode } from "react";
import { Loading } from "../ui/atoms";
import { loadedModule, loadModule, useModuleStates, type ModuleModelsPageProps } from "./module-host";

class ModelsPageBoundary extends Component<{ id: string; children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  componentDidCatch(error: unknown) {
    console.error(`module "${this.props.id}" failed in a Models page`, error);
  }
  render() {
    return this.state.failed ? null : this.props.children;
  }
}

export function ModuleModelsPage({ module: id, page, onMissing, onPage }: ModuleModelsPageProps & { module: string; page: string }) {
  useModuleStates();
  const Page = loadedModule(id)?.modelsPages?.[page];
  const [failed, setFailed] = useState<string>();
  useEffect(() => {
    if (Page) return;
    let live = true;
    setFailed(undefined);
    loadModule(id).catch((e: unknown) => {
      console.error(`module "${id}" could not load`, e);
      if (live) setFailed(id);
    });
    return () => {
      live = false;
    };
  }, [id, Page]);
  if (failed === id) return null;
  if (!Page) return <div className="px-4 py-4"><Loading /></div>;
  return (
    <ModelsPageBoundary id={id}>
      <Page onMissing={onMissing} onPage={onPage} />
    </ModelsPageBoundary>
  );
}
