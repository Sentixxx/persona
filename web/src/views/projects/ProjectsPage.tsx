// Lazy-loaded Projects route entry (list, project detail, and Unsorted).
import { useChosenManager } from "../../lib/manager-choice";
import { ProjectDetailView, UnsortedView } from "./ProjectDetailView";
import { ProjectsListView } from "./ProjectsListView";

export function ProjectsPage({ id, onToggleSidebar }: { id?: string; onToggleSidebar: () => void }) {
  const manager = useChosenManager() ?? "";
  if (!id) return <ProjectsListView key={manager} onToggleSidebar={onToggleSidebar} />;
  if (id === "unsorted") return <UnsortedView key={manager} onToggleSidebar={onToggleSidebar} />;
  return <ProjectDetailView key={`${manager}:${id}`} projectId={id} onToggleSidebar={onToggleSidebar} />;
}
