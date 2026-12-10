// Pools Studio's roles panel (lib/pool-slots.ts): every live role with the pool its sessions start on, changed in
// place with the role's revision, so an edit made elsewhere meanwhile is refused rather than overwritten.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import type { PoolPanelProps } from "../../lib/pool-slots";
import { toast } from "../../ui/atoms";
import { PoolPanelList, PoolPanelSelect } from "../../ui/pool-panel";
import { listRoles, roleErrorText, updateRole, type RoleRecord } from "./api";
import { liveRoles, withRolePool } from "./role-pools";

export function RolePoolsPanel({ pools, onChanged }: PoolPanelProps) {
  const [roles, setRoles] = useState<RoleRecord[] | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    listRoles()
      .then((list) => live && setRoles(liveRoles(list)))
      .catch((e) => {
        if (!live) return;
        setRoles([]);
        toast(roleErrorText(e), "error");
      });
    return () => {
      live = false;
    };
  }, []);

  const save = async (role: RoleRecord, poolId: string) => {
    setBusy(role.id);
    try {
      const saved = await updateRole(role.spec.scope_id, role.spec.slug, withRolePool(role.spec, poolId), undefined, role.revision);
      setRoles((list) => list?.map((r) => (r.id === saved.id ? saved : r)) ?? null);
      toast(t("execution.pool_slot_saved", { slot: role.spec.name || role.spec.slug }), "ok");
      onChanged();
    } catch (e) {
      toast(roleErrorText(e), "error");
    } finally {
      setBusy(null);
    }
  };

  return (
    <PoolPanelList
      loading={roles === null}
      empty={t("execution.pool_panel_roles_empty")}
      rows={(roles ?? []).map((r) => {
        const rawScope = r.spec.scope_id?.trim() ?? "";
        const hideOpaqueScope =
          !rawScope ||
          rawScope === "global" ||
          /^lead_/i.test(rawScope) ||
          /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i.test(rawScope);
        return {
          id: r.id,
          label: r.spec.name || r.spec.slug,
          detail: hideOpaqueScope ? undefined : rawScope,
          control: (
            <PoolPanelSelect
              label={r.spec.name || r.spec.slug}
              value={r.spec.launch_settings?.pool_id ?? ""}
              pools={pools}
              kind="node"
              emptyText={t("execution.pool_panel_inherit")}
              disabled={busy === r.id}
              onChange={(v) => void save(r, v)}
              testId={`role-pool-${r.spec.slug}`}
            />
          ),
        };
      })}
    />
  );
}
