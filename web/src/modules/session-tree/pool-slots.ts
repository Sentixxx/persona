// The session-tree module's pool slots (lib/pool-slots.ts): each active non-project session tree node's default pool.
// Imported by the module list; the tree client and panel load only when Pools Studio reads or opens them.
import { registerPoolPanel, type PoolComponentPanel } from "../../lib/pool-slots";

export const SESSION_TREE_POOLS_PANEL: PoolComponentPanel = {
  id: "session-tree.default_pool",
  ownerModule: "session-tree",
  group: "work",
  order: 30,
  titleKey: "execution.pool_panel_session_tree",
  hintKey: "execution.pool_panel_session_tree_hint",
  references: async () => {
    const { fetchLiveSessionTreeNodes, sessionTreePoolReferences } = await import("./session-tree-pools");
    return sessionTreePoolReferences(await fetchLiveSessionTreeNodes());
  },
  load: () => import("./SessionTreePoolsPanel").then((m) => m.SessionTreePoolsPanel),
};

registerPoolPanel(SESSION_TREE_POOLS_PANEL);
