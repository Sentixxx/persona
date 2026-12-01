"""The 2026-12-01 "calmer everyday screens" mock states (#19554), moved out of mock_hub.py under the switch freeze
(#12737, scripts/mock/mock_hub_switches.txt).

The #19554 web redesign added two new MOCK_* environment reads to mock_hub.py; neither may stay there, so the reads
and the fixture they build live here. The generic shaping stays in mock_hub.py and reads the globals this module sets
at registration (the plan_start_mock.py pattern):

- MOCK_TODO_FOLLOW=1 (Overview's "To follow up"): the default to-dos plus eight rows -- three open ones overdue for
  weeks (counted apart, not listed), this week's overdue ones (at most three listed, latest first), two rows with the
  same title in different projects (both listed, told apart by their project) and one due in two days. The original
  inline block ran with the other built-in to-do switches; this domain extends both TODOS_INIT (the /mock/reset source)
  and the live TODOS list at registration, as todo_wait_reasons_mock does.
- MOCK_INBOX_OFFERS=old: a manager from before the item-offers contract (#19151, docs/protocol/protocol.md "Item
  offers"; assistant/inboxoffer) sends neither `can_reply`/`can_draft` on list rows nor the `handoff` block on the
  item page. Any other value (the default) keeps mock_hub.py's offers and the three-language preset words with the
  three most recently updated live Agents that can take a hand-off. The flag is read once at startup, as the inline
  module constant was.
"""
import copy
import os
from datetime import timedelta


HELP = (
    "MOCK_TODO_FOLLOW=1  Overview's To follow up (#19554): the default to-dos plus weeks-old overdue rows (counted "
    "apart), this week's overdue (at most three, latest first), two same-title rows told apart by project, and one due "
    "in two days",
    "MOCK_INBOX_OFFERS=old  Inbox item offers and the hand-off block (#19151, #19554): a manager from before them sends "
    "no can_reply/can_draft on rows and no handoff presets/targets on the item page",
)

# (id, Chinese title, due in days relative to the mock's now, age in days, extra row fields). All made-up data.
FOLLOW_ROWS = (  # i18n-ignore: mock data
    ("tf_old1", "交上个月的报销单", -16, 30, {}),
    ("tf_old2", "回复审稿意见", -14, 25, {}),
    ("tf_old3", "续费域名", -10, 20, {}),
    ("tf_mail1", "Outlook 邮件", -1, 3, {"project": "thesis"}),
    ("tf_mail2", "Outlook 邮件", -2, 4, {"project": "lab-admin"}),
    ("tf_week", "整理组会纪要", -5, 8, {}),
    ("tf_week2", "交实验记录", -6, 9, {}),
    ("tf_soon", "准备周四的分享", 2, 2, {}),
)


def follow_todo(hub, tid, title, due_in, made_days, **kw):
    """One MOCK_TODO_FOLLOW row, with the same fields and time placement the inline block built."""
    t = {"id": tid, "title": title, "notes": "", "done_at": None,
         "created_at": hub.ago(days=made_days), "updated_at": hub.ago(days=made_days),
         "origin": "", "spaces": [], "agents": [], "priority": "",
         "due_date": (hub.NOW + timedelta(days=due_in)).date().isoformat()}
    t.update(kw)
    return t


def add_follow_todos(hub):
    """Append the eight To-follow-up rows to both to-do lists. By registration time mock_hub.py's live TODOS list
    already exists (the same assumption todo_calendar_mock and todo_wait_reasons_mock make when they assign
    hub.TODOS[:]); extend it directly. TODOS_INIT is extended too because GET /mock/reset rebuilds TODOS from it."""
    rows = [follow_todo(hub, tid, title, due_in, made_days, **kw)
            for tid, title, due_in, made_days, kw in FOLLOW_ROWS]
    hub.TODOS_INIT.extend(rows)
    hub.TODOS.extend(copy.deepcopy(rows))


def register(d):
    d.help(*HELP)
    hub = d.hub
    if os.environ.get("MOCK_TODO_FOLLOW") == "1":
        add_follow_todos(hub)
    # mock_hub.py's inbox_offers()/inbox_page() read this global at request time; the inline os.environ read moved here
    # so mock_hub.py gains no new MOCK_* name (#12737). Read once at startup, exactly as the old module constant did.
    hub.INBOX_OFFERS_OLD = os.environ.get("MOCK_INBOX_OFFERS") == "old"
