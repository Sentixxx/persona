// The New Agent slots (core/module-host.ts `newAgentSlots`, docs/web/web.md "Modules"): where the New Agent sheet
// draws launch-option fields contributed by enabled modules. Modules load only when the sheet opens; while a module is
// off (or the sheet is closed), nothing loads and no field or launch override is offered.
import { Component, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { loadModule, newAgentSlotFillers, useModuleStates, type NewAgentLaunchPatch, type NewAgentSlot, type NewAgentSlotComponents } from "./module-host";

class SlotBoundary extends Component<{ id: string; children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  componentDidCatch(error: unknown) {
    console.error(`module "${this.props.id}" failed in a New Agent slot`, error);
  }
  render() {
    return this.state.failed ? null : this.props.children;
  }
}

function useNewAgentSlot<S extends NewAgentSlot>(slot: S, active: boolean): { id: string; Component: NonNullable<NewAgentSlotComponents[S]> }[] {
  const states = useModuleStates();
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const fillers = useMemo(() => (active ? newAgentSlotFillers(slot) : []), [slot, active, states]);
  const missing = fillers.filter((f) => !f.Component).map((f) => f.id).join(",");
  useEffect(() => {
    if (!active) return;
    for (const id of missing ? missing.split(",") : []) {
      loadModule(id).catch((e: unknown) => console.error(`module "${id}" could not load`, e));
    }
  }, [active, missing]);
  return useMemo(() => fillers.filter((f): f is { id: string; Component: NonNullable<NewAgentSlotComponents[S]> } => Boolean(f.Component)), [fillers]);
}

function samePatch(a: NewAgentLaunchPatch | undefined, b: NewAgentLaunchPatch | undefined): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return (
    a.pool === b.pool &&
    a.stickyMachine === b.stickyMachine &&
    a.launcher === b.launcher &&
    a.model === b.model &&
    a.effort === b.effort &&
    a.displayLauncher === b.displayLauncher &&
    a.displayEngine === b.displayEngine &&
    a.displayModel === b.displayModel
  );
}

/** Hands a slot its `offer` callback and clears any reported patch when the slot unmounts. */
function PatchReporter({ report, children }: { report: (patch: NewAgentLaunchPatch | undefined) => void; children: (offer: (patch: NewAgentLaunchPatch | undefined) => void) => ReactNode }) {
  useLayoutEffect(() => () => report(undefined), [report]);
  return <>{children(report)}</>;
}

/** `advanced.options`: fields modules add inside New Agent's Advanced options, and their merged launch patch. */
export function useNewAgentSlots(open: boolean, machineId: string): { patch: NewAgentLaunchPatch; slot: ReactNode; hasSlot: boolean } {
  const fillers = useNewAgentSlot("advanced.options", open);
  const [values, setValues] = useState<Record<string, NewAgentLaunchPatch | undefined>>({});
  const fns = useRef(new Map<string, (patch: NewAgentLaunchPatch | undefined) => void>());
  const reportFor = useCallback((id: string) => {
    let fn = fns.current.get(id);
    if (!fn) {
      fn = (patch) => setValues((v) => (samePatch(v[id], patch) ? v : { ...v, [id]: patch }));
      fns.current.set(id, fn);
    }
    return fn;
  }, []);
  const patch = useMemo(() => {
    const merged: NewAgentLaunchPatch = {};
    if (!open) return merged;
    for (const f of fillers) {
      const p = values[f.id];
      if (p) Object.assign(merged, p);
    }
    return merged;
  }, [open, fillers, values]);
  const slot = fillers.map(({ id, Component: Part }) => (
    <SlotBoundary key={id} id={id}>
      <PatchReporter report={reportFor(id)}>
        {(offer) => <Part open={open} machineId={machineId} offer={offer} />}
      </PatchReporter>
    </SlotBoundary>
  ));
  return { patch, slot, hasSlot: fillers.length > 0 };
}
