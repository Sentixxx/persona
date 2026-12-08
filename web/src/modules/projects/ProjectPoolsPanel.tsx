// Pools Studio's projects panel (lib/pool-slots.ts): every live project with the pool its Agents and tasks run on,
// changed in place. Only node pools are offered: project work runs Agents on computers.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import type { PoolPanelProps } from "../../lib/pool-slots";
import { listProjects, updateProject, type ProjectRecord } from "../../lib/projects";
import { toast } from "../../ui/atoms";
import { liveProjects } from "./project-pools";
import { PoolPanelList, PoolPanelSelect } from "../../ui/pool-panel";

export function ProjectPoolsPanel({ pools, onChanged }: PoolPanelProps) {
  const [projects, setProjects] = useState<ProjectRecord[] | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    listProjects()
      .then((list) => live && setProjects(liveProjects(list)))
      .catch((e) => {
        if (!live) return;
        setProjects([]);
        toast(errorText(e), "error");
      });
    return () => {
      live = false;
    };
  }, []);

  const save = async (project: ProjectRecord, poolId: string) => {
    setBusy(project.id);
    try {
      const saved = await updateProject(project.id, { ...project, default_pool: poolId });
      setProjects((list) => list?.map((p) => (p.id === saved.id ? saved : p)) ?? null);
      toast(t("execution.pool_slot_saved", { slot: project.name || project.id }), "ok");
      onChanged();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(null);
    }
  };

  return (
    <PoolPanelList
      loading={projects === null}
      empty={t("execution.pool_panel_projects_empty")}
      rows={(projects ?? []).map((p) => ({
        id: p.id,
        label: p.name || p.id,
        control: (
          <PoolPanelSelect
            label={p.name || p.id}
            value={p.default_pool ?? ""}
            pools={pools}
            kind="node"
            emptyText={t("execution.pool_panel_inherit")}
            disabled={busy === p.id}
            onChange={(v) => void save(p, v)}
            testId={`project-pool-${p.id}`}
          />
        ),
      }))}
    />
  );
}
