import { onDemand } from "../../lib/on-demand";

const todoTimeline = onDemand(() => import("./TodoTimeline"));

export function TodoTimeline({ todoId, manager, updatedAt }: { todoId: string; manager?: string; updatedAt?: string }) {
  const module = todoTimeline.useModule();
  // The outer React.lazy + <Suspense fallback={null}> in TodoDetail owns the wrapper chunk's load boundary.
  // The inner on-demand section renders nothing until its chunk is ready; never inject a nameless focusable
  // button into the tab order while pending (the section's own retry bar covers data-load failures).
  if (!module?.TodoTimelineSection) return null;
  return <module.TodoTimelineSection todoId={todoId} manager={manager} updatedAt={updatedAt} />;
}
