// Pools Studio's leaders panel (lib/pool-slots.ts): the General Master (unsorted leader) and every live project's
// manager conversation, changed in place. Only node pools are offered: leaders run Agent sessions on computers.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import type { PoolPanelProps } from "../../lib/pool-slots";
import {
  listProjects,
  listUnsortedAssignments,
  updateProject,
  updateUnsortedLeaderSettings,
  type LeaderSettings,
  type ProjectRecord,
  type UnsortedLeader,
} from "../../lib/projects";
import { toast } from "../../ui/atoms";
import { PoolPanelList, PoolPanelSelect } from "../../ui/pool-panel";
import { liveProjects } from "./project-pools";

export function ProjectLeadersPoolsPanel({ pools, onChanged }: PoolPanelProps) {
  const [projects, setProjects] = useState<ProjectRecord[] | null>(null);
  const [unsorted, setUnsorted] = useState<UnsortedLeader | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    Promise.all([
      listProjects(),
      listUnsortedAssignments({ limit: 1 }).catch(() => ({ manager_settings: undefined }) as UnsortedLeader),
    ])
      .then(([list, u]) => {
        if (!live) return;
        setProjects(liveProjects(list));
        setUnsorted(u);
      })
      .catch((e) => {
        if (!live) return;
        setProjects([]);
        setUnsorted({});
        toast(errorText(e), "error");
      });
    return () => {
      live = false;
    };
  }, []);

  const saveGeneral = async (poolId: string) => {
    setBusy("__general__");
    try {
      const next: LeaderSettings = {
        ...unsorted?.manager_settings,
        pool_id: poolId || undefined,
      };
      const saved = await updateUnsortedLeaderSettings(next);
      setUnsorted(saved);
      toast(t("execution.pool_slot_saved", { slot: t("execution.pool_panel_general_master") }), "ok");
      onChanged();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(null);
    }
  };

  const saveProjectLeader = async (project: ProjectRecord, poolId: string) => {
    setBusy(project.id);
    try {
      const next: LeaderSettings = {
        ...project.manager_settings,
        pool_id: poolId || undefined,
      };
      const saved = await updateProject(project.id, { ...project, manager_settings: next });
      setProjects((list) => list?.map((p) => (p.id === saved.id ? saved : p)) ?? null);
      toast(t("execution.pool_slot_saved", { slot: project.name || project.id }), "ok");
      onChanged();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(null);
    }
  };

  const generalLabel = t("execution.pool_panel_general_master");
  const rows = projects === null
    ? []
    : [
        {
          id: "__general__",
          label: generalLabel,
          control: (
            <PoolPanelSelect
              label={generalLabel}
              value={unsorted?.manager_settings?.pool_id ?? ""}
              pools={pools}
              kind="node"
              emptyText={t("execution.pool_panel_leader_inherit")}
              disabled={busy === "__general__"}
              onChange={(v) => void saveGeneral(v)}
              testId="leader-pool-general"
            />
          ),
        },
        ...projects.map((p) => ({
          id: p.id,
          label: p.name || p.id,
          control: (
            <PoolPanelSelect
              label={p.name || p.id}
              value={p.manager_settings?.pool_id ?? ""}
              pools={pools}
              kind="node"
              emptyText={t("execution.pool_panel_leader_inherit")}
              disabled={busy === p.id}
              onChange={(v) => void saveProjectLeader(p, v)}
              testId={`leader-pool-${p.id}`}
            />
          ),
        })),
      ];

  return (
    <PoolPanelList
      loading={projects === null}
      empty={t("execution.pool_panel_leaders_empty")}
      rows={rows}
    />
  );
}
