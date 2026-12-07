// The Project Detail slots (core/module-host.ts `projectDetailSlots`, docs/web/web.md "Modules"): where a project's
// detail page draws sections contributed by enabled modules. A module that names a slot has its code loaded when the
// page first reaches the slot; until it is in, and for a module that is off, the slot draws nothing, so with no module
// filling it the page is as it was. A module's part that throws is left out, never the page.
import { Component, useEffect, useMemo, type ReactNode } from "react";
import { loadModule, projectDetailSlotFillers, useModuleStates, type ProjectDetailSlot, type ProjectDetailSlotComponents, type ProjectDetailSlotProps } from "./module-host";

class SlotBoundary extends Component<{ id: string; children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  componentDidCatch(error: unknown) {
    console.error(`module "${this.props.id}" failed in a Project Detail slot`, error);
  }
  render() {
    return this.state.failed ? null : this.props.children;
  }
}

function useProjectDetailSlot<S extends ProjectDetailSlot>(slot: S): { id: string; Component: NonNullable<ProjectDetailSlotComponents[S]> }[] {
  const states = useModuleStates();
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const fillers = useMemo(() => projectDetailSlotFillers(slot), [slot, states]);
  const missing = fillers.filter((f) => !f.Component).map((f) => f.id).join(",");
  useEffect(() => {
    for (const id of missing ? missing.split(",") : []) {
      loadModule(id).catch((e: unknown) => console.error(`module "${id}" could not load`, e));
    }
  }, [missing]);
  return useMemo(() => fillers.filter((f): f is { id: string; Component: NonNullable<ProjectDetailSlotComponents[S]> } => Boolean(f.Component)), [fillers]);
}

/** One Project Detail slot: what each enabled module draws there for this project. */
export function ProjectDetailSlots({ slot, ...props }: { slot: ProjectDetailSlot } & ProjectDetailSlotProps) {
  const fillers = useProjectDetailSlot(slot);
  return (
    <>
      {fillers.map(({ id, Component: Part }) => (
        <SlotBoundary key={id} id={id}>
          <Part {...props} />
        </SlotBoundary>
      ))}
    </>
  );
}
