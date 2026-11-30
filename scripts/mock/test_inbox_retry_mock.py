"""POST /api/v1/inbox/{id}/retry on the mock (MOCK_INBOX_EVENTS=1), as the hub answers it (#19152, docs/assistant/inbox.md
"Retry failed handling"): the failed event goes back to looking with the retry in its chain, anything not failed is 409
inbox_retry_stale with the item, an unknown id is 404, and MOCK_INBOX_RETRY=old is a hub from before the route.
"""
import json
import unittest
from urllib.error import HTTPError
from urllib.request import Request, urlopen

from test_inbox_showcase_flag_mock import Hub as MockHub

FAILED = "lark:oc_demo6:600"


class Hub(MockHub):
    def call(self, method, path, body=None):
        data = json.dumps(body if body is not None else {}).encode() if method == "POST" else None
        request = Request(self.base + path, method=method, data=data,
                          headers={"Authorization": "Bearer mock", "Content-Type": "application/json"})
        try:
            with urlopen(request, timeout=5) as res:
                return res.status, json.load(res)
        except HTTPError as e:
            with e:
                return e.code, json.load(e)


class RetryTests(unittest.TestCase):
    def setUp(self):
        self.hub = Hub(MOCK_INBOX_EVENTS="1")
        self.addCleanup(self.hub.stop)

    def test_a_failed_event_goes_back_to_looking_once(self):
        status, item = self.hub.call("POST", "/api/v1/inbox/%s/retry" % FAILED)
        self.assertEqual(status, 200)
        self.assertEqual(item["handling"]["state"], "looking")
        self.assertNotIn("error", item["handling"])
        self.assertEqual(item["status"], "working")
        self.assertEqual(item["chain"][-1]["text"], "请 AI 分身再试一次")
        # A second retry finds it handling: the hub's stale answer carries the item as it is.
        status, body = self.hub.call("POST", "/api/v1/inbox/%s/retry" % FAILED)
        self.assertEqual(status, 409)
        self.assertEqual(body["code"], "inbox_retry_stale")
        self.assertEqual(body["item"]["handling"]["state"], "looking")
        _, kept = self.hub.call("GET", "/mock/inbox_retry")
        self.assertEqual(kept["requests"], [{"id": FAILED}, {"id": FAILED}])

    def test_an_item_that_did_not_fail_is_stale_and_an_unknown_one_is_not_found(self):
        _, listed = self.hub.call("GET", "/api/v1/inbox?sources=all")
        other = next(x["id"] for x in listed["items"] if (x.get("handling") or {}).get("state") not in (None, "failed"))
        status, body = self.hub.call("POST", "/api/v1/inbox/%s/retry" % other)
        self.assertEqual((status, body["code"], body["item"]["id"]), (409, "inbox_retry_stale", other))
        status, body = self.hub.call("POST", "/api/v1/inbox/no-such-item/retry")
        self.assertEqual((status, body["code"]), (404, "not_found"))


class OlderHubTests(unittest.TestCase):
    def test_a_hub_from_before_the_route_answers_404_and_takes_the_instruction(self):
        hub = Hub(MOCK_INBOX_EVENTS="1", MOCK_INBOX_RETRY="old")
        self.addCleanup(hub.stop)
        status, _ = hub.call("POST", "/api/v1/inbox/%s/retry" % FAILED)
        self.assertEqual(status, 404)
        _, listed = hub.call("GET", "/api/v1/inbox?sources=all")
        failed = next(x for x in listed["items"] if x["id"] == FAILED)
        self.assertEqual(failed["handling"]["state"], "failed", "the older hub changed the item")
        # What the apps send it instead: the instruction at version 0, as the hub takes it on an event with no suggestion.
        status, item = hub.call("POST", "/api/v1/inbox/%s/suggestion" % FAILED,
                                {"version": 0, "action": "instruct", "text": "请再试一次。", "client_id": "c1"})
        self.assertEqual(status, 200)
        self.assertEqual(item["handling"]["state"], "looking")
        self.assertNotIn("error", item["handling"])
        self.assertEqual(item["chain"][-1]["text"], "你说：请再试一次。")
        # Another version with no suggestion stays stale.
        status, body = hub.call("POST", "/api/v1/inbox/%s/suggestion" % FAILED, {"version": 3, "action": "instruct", "text": "x"})
        self.assertEqual((status, body["code"]), (409, "suggestion_stale"))


if __name__ == "__main__":
    unittest.main()
