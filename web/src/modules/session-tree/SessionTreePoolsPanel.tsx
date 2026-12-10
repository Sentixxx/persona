// Pools Studio's session-tree panel (lib/pool-slots.ts): active non-project session tree nodes with their default
// execution pool, changed in place via PUT /api/v1/sessions/tree/config.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import type { PoolPanelProps } from "../../lib/pool-slots";
import type { SessionTreeNode } from "../../lib/session-tree-wire";
import { toast } from "../../ui/atoms";
import { PoolPanelList, PoolPanelSelect } from "../../ui/pool-panel";
import { fetchLiveSessionTreeNodes } from "./session-tree-pools";

export function SessionTreePoolsPanel({ pools, onChanged }: PoolPanelProps) {
  const [nodes, setNodes] = useState<SessionTreeNode[] | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    fetchLiveSessionTreeNodes()
      .then((list) => live && setNodes(list))
      .catch((e) => {
        if (!live) return;
        setNodes([]);
        toast(errorText(e), "error");
      });
    return () => {
      live = false;
    };
  }, []);

  const nodeKey = (n: SessionTreeNode) => `${n.machine_id}:${n.session_id}`;

  const save = async (node: SessionTreeNode, poolId: string) => {
    const key = nodeKey(node);
    setBusy(key);
    try {
      const res = await api<{ node: SessionTreeNode }>("/sessions/tree/config", {
        method: "PUT",
        json: {
          machine_id: node.machine_id,
          session_id: node.session_id,
          default_pool: poolId,
        },
      });
      const updated = res.node ?? { ...node, default_pool: poolId };
      setNodes((list) => list?.map((n) => (nodeKey(n) === key ? { ...n, default_pool: updated.default_pool } : n)) ?? null);
      toast(t("execution.pool_slot_saved", { slot: node.title || node.session_id }), "ok");
      onChanged();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(null);
    }
  };

  return (
    <PoolPanelList
      loading={nodes === null}
      empty={t("execution.pool_panel_session_tree_empty")}
      rows={(nodes ?? []).map((n) => {
        const key = nodeKey(n);
        const label = n.title || n.session_id;
        return {
          id: key,
          label,
          control: (
            <PoolPanelSelect
              label={label}
              value={n.default_pool ?? ""}
              pools={pools}
              kind="node"
              emptyText={t("execution.pool_panel_inherit")}
              disabled={busy === key}
              onChange={(v) => void save(n, v)}
              testId={`session-tree-pool-${n.session_id}`}
            />
          ),
        };
      })}
    />
  );
}
