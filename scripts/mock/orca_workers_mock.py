"""Orca workers in their coordinator's chat (#4575; docs/integrations/orca.md "Mapping").

MOCK_ORCA_WORKERS=1 adds an Orca coordinator that dispatched two workers into worktrees of their own, one of which
dispatched a third. Each worker's row names the session it was dispatched from in parent_agent_id, as the node sets it
from Orca's worktree.ps (parentPaneKey), so the hub folds them into the coordinator's chat as side sessions
(`sessions_side_fold`, #7944; MOCK_SIDE_FOLD=0 plays a hub without it). =before lists them as a node before #4575 did,
with no parent: four peers. Checked by web/e2e/orca-workers.mjs.
"""
import os

MODE = os.environ.get("MOCK_ORCA_WORKERS", "")
HELP = ("MOCK_ORCA_WORKERS=1|before  an Orca coordinator with three workers folded into its chat as side sessions "
        "(parent_agent_id, #4575); =before lists them as peers, as a node before #4575 did")
MACHINE = "macbook"
COORDINATOR = "c4575000-0000-4000-8000-000000000001"
WORKERS = ("c4575000-0000-4000-8000-000000000002", "c4575000-0000-4000-8000-000000000003",
           "c4575000-0000-4000-8000-000000000004")


def install(hub):
    def row(sid, title, wt, idx, tab, status, state, minutes, last, parent=None):
        wid = "shop::/Users/me/code/shop" + ("" if wt == "main" else "/.worktrees/" + wt)
        kw = dict(space_kind="orca", space_id=wid, space_name=wt, space_index=idx, slot_id=f"tab-{wt}-{tab}",
                  slot_name="claude", slot_index=tab, tab_id=f"tab-{wt}-{tab}", workspace_id=wid,
                  pane_id=f"orca:tab-{wt}-{tab}:leaf1")
        if parent and MODE != "before":
            kw["parent_agent_id"] = parent
        return hub.sess(MACHINE, sid, title, wid.split("::", 1)[1], status, state, wt, idx, "claude", tab, minutes, last, **kw)

    ids = {COORDINATOR, *WORKERS}
    hub.SESSIONS[:] = [s for s in hub.SESSIONS if s["session_id"] not in ids] + [
        row(COORDINATOR, "Plan the checkout rewrite", "main", 1, 1, "done", "idle", 6,
            "Dispatched two workers; waiting for their reports."),
        row(WORKERS[0], "Checkout form validation", "checkout-form", 2, 1, "blocked", "needs_you", 1,
            "Should the old coupon field stay?", parent=COORDINATOR),
        row(WORKERS[1], "Payment retries", "payment-retries", 3, 1, "working", "working", 0,
            "Adding tests for a declined retry.", parent=COORDINATOR),
        row(WORKERS[2], "Document the retry rules", "payment-retries", 3, 2, "done", "unread", 3,
            "The retry rules are written up.", parent=WORKERS[1]),
    ]
    it = hub.it
    hub.ITEMS[COORDINATOR] = [
        it("user", "text", 8, text="Split the checkout rewrite into workers and keep me posted."),
        it("assistant", "text", 6, text="Dispatched two workers: one on the form validation, one on payment retries."),
    ]
    hub.ITEMS[WORKERS[0]] = [
        it("user", "text", 5, text="Validate the checkout form."),
        it("assistant", "text", 1, text="Should the old coupon field stay?"),
    ]
    # The hub's side fold, which mock_hub.py turns on only for MOCK_SIDE_SESSIONS: the hello's features and the list's
    # fold both read SIDE_FOLD when asked.
    hub.SIDE_FOLD = os.environ.get("MOCK_SIDE_FOLD") != "0"


def register(d):
    d.help(HELP)
    if not MODE:
        return
    install(d.hub)
