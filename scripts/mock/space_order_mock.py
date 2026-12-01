"""The Agents list's space order from the hub (#19150, #19276; docs/protocol/protocol.md "Space order").

MOCK_SPACE_ORDER=1 (with MOCK_SESSIONS_LIST=1) replaces the Agents with one computer's spaces in each state: one needs
you, one finished and unseen, one working, two idle, and a pinned Agent that needs you in one of the idle ones (a pinned
Agent counts for no space). The hub has `sessions_space_order`: a page read with `with_space_order=1` answers
`space_order`, the spaces ordered by the rule the managers use (docs/protocol/agent-states.md "Space order"), and a
pin or an unpin sends the `sessions_list` hint with `"space_order": true`. `=old` is the same fixture from an older hub
(no feature, no order); `=reverse` sends the rule's order backwards, so a screenshot shows the app drawing the hub's
order and not its own. GET /mock/space_order says how many pages asked for it and what the order is now.
"""
import os

MODE = os.environ.get("MOCK_SPACE_ORDER", "")
HELP = ("MOCK_SPACE_ORDER=1|old|reverse  one computer's spaces in each state and a pinned Agent; the hub's space order "
        "(sessions_space_order, with_space_order=1), =old without it, =reverse backwards (#19276)")
MACHINE = "studio"
PINNED = "5a0e0d3c-0000-4000-8000-000000000006"


def install(hub):
    sess = hub.sess
    hub.SESSIONS[:] = [
        sess(MACHINE, "5a0e0d3c-0000-4000-8000-000000000001", "Approve the schema change", "/Users/me/code/api",
             "idle", "needs_you", "api", 1, "migrate", 1, 9, "Waiting for your answer on the new column."),
        sess(MACHINE, "5a0e0d3c-0000-4000-8000-000000000002", "Write the release notes", "/Users/me/code/docs",
             "idle", "unread", "docs", 2, "notes", 1, 4, "The release notes are ready for a look."),
        sess(MACHINE, "5a0e0d3c-0000-4000-8000-000000000003", "Fix the login form", "/Users/me/code/web",
             "working", "working", "web", 3, "login", 1, 1, "Running the form tests.", state_since=hub.ago(minutes=6)),
        sess(MACHINE, "5a0e0d3c-0000-4000-8000-000000000004", "Tidy the reading list", "/Users/me/notes",
             "idle", "idle", "notes", 4, "reading", 1, 40, "Done: the list is sorted by topic.", seen_at=hub.ago(minutes=30)),
        sess(MACHINE, "5a0e0d3c-0000-4000-8000-000000000005", "Resize the hero image", "/Users/me/code/site",
             "idle", "idle", "site", 5, "images", 1, 70, "Done: the image is 40% smaller.", seen_at=hub.ago(minutes=60)),
        sess(MACHINE, PINNED, "Check the build warnings", "/Users/me/code/site",
             "idle", "needs_you", "site", 5, "warnings", 2, 2, "Should the deprecated flag go too?"),
    ]
    hub.INTERACTIONS.clear()
    hub.MOCK_INTERACTIONS.clear()
    hub.PINS.update(spaces=[], sessions=[MACHINE + "/" + PINNED])


def urgency(row):
    """The space order's urgency of one row (docs/protocol/agent-states.md "Space order"), read off the mock's states."""
    state = row.get("state")
    if state == "needs_you":
        return 0
    if state == "unread":
        return 1
    if state == "working" and not row.get("background_waiting"):
        return 2
    return 4 if state == "unknown" else 3


def order(hub, query):
    """The spaces of the computers the read covers, ordered as the managers order them; never None."""
    pinned = set(hub.PINS.get("sessions") or [])
    machine, manager = query.get("machine_id", [""])[0], query.get("manager", [""])[0]
    spaces = {}
    for row in hub.out_by_machine(hub.all_sessions()):
        if (row.get("assistant") or row.get("state") == "offline" or row.get("hidden_by_directory") or row.get("folded_under")
                or row["machine_id"] + "/" + row["session_id"] in pinned or (machine and row["machine_id"] != machine)
                or (manager and row.get("manager") != manager)):
            continue
        key = (row["machine_id"], row.get("space_id") or row.get("workspace_id") or "")
        at = (row.get("state_since") if row.get("state") == "working" else None) or row.get("updated_at") or ""
        best = spaces.get(key, (5, ""))
        spaces[key] = (min(best[0], urgency(row)), max(best[1], at))
    # Most urgent, then the latest (ISO times compare as text), then "<machine>/<group>" with "-" for no group.
    ranked = sorted(spaces.items(), key=lambda item: (item[1][0], _desc(item[1][1]), item[0][0] + "/" + (item[0][1] or "-")))
    out = [{"machine_id": mid, "id": group} for (mid, group), _ in ranked]
    return out[::-1] if MODE == "reverse" else out


def _desc(text):
    """A key that sorts text backwards (the latest time first)."""
    return [-ord(c) for c in text] + [1]


def register(d):
    d.help(HELP)
    if not MODE:
        return
    hub = d.hub
    install(hub)
    d.on_reset(lambda: install(hub))
    asked = {"pages": 0}
    if MODE == "old":
        return  # the fixture from an older hub: no feature, and a with_space_order key is ignored like any unknown one
    d.feature("sessions_space_order")

    def sessions(h, req):
        if req.query.get("with_space_order", [""])[0] not in ("1", "true"):
            return False
        page, status = hub.paged_sessions({k: v for k, v in req.query.items() if k != "with_space_order"})
        if status == 200 and "sessions" in page:
            asked["pages"] += 1
            page = {**page, "space_order": order(hub, req.query)}
        return h.send_json(page, status)

    def pins(h, req):
        body = req.json()
        hub.PINS.update(spaces=list(body.get("spaces") or []), sessions=list(body.get("sessions") or []))
        # A pin changes no row: the hint keeps the list's revision and says the order changed (hub spaceOrderHint).
        hub.broadcast({"type": "sessions_list", "revision": hub.current_list_revision(), "space_order": True})
        return h.send_json(hub.PINS)

    d.route("GET", r"/api/v1/sessions", sessions)
    d.route("PUT", r"/api/v1/pins", pins)
    d.route("GET", r"/mock/space_order", lambda h, req: h.send_json({**asked, "order": order(hub, {})}))
