import { useState } from "react";
import { onDemand } from "../../lib/on-demand";

const todoTimeline = onDemand(() => import("./TodoTimeline"));

export function TodoTimeline({ todoId, manager, updatedAt }: { todoId: string; manager?: string; updatedAt?: string }) {
  const module = todoTimeline.useModule();
  const [chunkAttempt, setChunkAttempt] = useState(0);
  if (module?.TodoTimelineSection) {
    return <module.TodoTimelineSection todoId={todoId} manager={manager} updatedAt={updatedAt} />;
  }
  if (chunkAttempt > 0) return null;
  return (
    <button
      type="button"
      data-testid="todo-timeline-chunk-retry"
      className="sr-only"
      onClick={() => {
        void todoTimeline.load().catch(() => setChunkAttempt(1));
      }}
    />
  );
}
