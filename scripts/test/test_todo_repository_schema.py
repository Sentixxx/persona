"""Hold the repository tools' advertised input schemas and the shared input cases to each other, without a model or hub.

The identity rules (a requested_ref names its kind, and only a non-default kind carries a value; a link is a url
alone, or a kind with a number) are enforced by the server's tool input check, which names the offending field
(TestRepositoryToolInputCases in server/internal/assistant runs every case below through it). The schemas stay flat
so Gemini accepts them; the hub's MCP server stripped the oneOf branches that used to state these rules for every
client anyway (#18978). This test keeps the shared case table from losing any original case, checks that the schemas
still accept every valid input, and pins which invalid inputs the schemas refuse too.
"""

import json
from pathlib import Path
import unittest

from test_extension_schema import Validator

ROOT = Path(__file__).resolve().parents[2]
CASES = ROOT / "server/internal/assistant/testdata/todo_repository_tool_inputs.json"
URL = "https://github.com/example/web/pull/7"


def original_ref_cases():
    """The requested_ref cases this test held before the rules moved to the server: (ref or None, valid)."""
    yield None, True
    for ref, valid in [({"kind": "default"}, True), ({}, False), ({"value": "main"}, False),
                       ({"kind": "default", "value": "main"}, False),
                       ({"kind": "default", "value": ""}, False),
                       ({"kind": "unknown"}, False), ({"kind": "default", "extra": True}, False)]:
        yield ref, valid
    for kind, value in [("branch", "feature/example"), ("tag", "v1.0"),
                        ("commit", "a" * 40), ("ref", "refs/pull/7/head")]:
        for ref, valid in [({"kind": kind, "value": value}, True), ({"kind": kind}, False),
                           ({"kind": kind, "value": ""}, False), ({"kind": kind, "value": 7}, False)]:
            yield ref, valid


def original_link_cases():
    """The links cases this test held before: (links, valid)."""
    for count, valid in [(0, True), (1, True), (50, True), (51, False)]:
        yield [{"kind": "issue", "number": str(i + 1)} for i in range(count)], valid
    for kind in ("issue", "pull_request"):
        for number, valid in [("1", True), ("9" * 20, True), ("", False), ("0", False),
                              ("01", False), ("9" * 21, False), ("-1", False),
                              ("1.0", False), ("1x", False), (" 1", False), (7, False)]:
            yield [{"kind": kind, "number": number}], valid
    yield [{"url": URL, "title": "Example fix"}], True
    for link, valid in [({}, False), ({"title": "Only a title"}, False),
                        ({"kind": "issue"}, False), ({"number": "7"}, False),
                        ({"url": ""}, False), ({"url": URL}, True),
                        ({"kind": "issue", "number": "7"}, True),
                        ({"url": URL, "kind": "issue"}, False),
                        ({"url": URL, "number": "7"}, False),
                        ({"url": URL, "kind": "issue", "number": "7"}, False)]:
        yield [link], valid


def case_links(case):
    if "link_count" in case:
        return [{"kind": "issue", "number": str(i + 1)} for i in range(case["link_count"])]
    return case["links"]


class TodoRepositorySchemaTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schemas = {}
        for name in ("todo_create", "todo_repositories_set", "todo_repository_links_set"):
            text = (ROOT / "server/internal/prompts/mcp/todo" / (name + ".md")).read_text()
            cls.schemas[name] = json.loads(text.split("```json\n", 1)[1].rsplit("\n```", 1)[0])
        cls.validator = Validator(cls.schemas)
        cls.cases = json.loads(CASES.read_text())

    def schema_errors(self, row=None, links=None):
        """The schema errors per tool for one repository row, or for one links list (rows of the first two tools
        and the links of the third)."""
        if links is not None:
            row = {"repo_id": "repo_example", "links": links}
        calls = {
            "todo_create": {"title": "Example work", "repository_bindings": {
                "catalog_revision": 1, "repositories": [row]}},
            "todo_repositories_set": {"id": "todo_example", "expected_revision": 0,
                                      "expected_catalog_revision": 1, "repositories": [row]},
        }
        if links is not None:
            calls["todo_repository_links_set"] = {"id": "todo_example", "repo_id": "repo_example",
                                                  "expected_revision": 0, "links": links}
        return {name: self.validator.errors(self.schemas[name], args, name) for name, args in calls.items()}

    def check(self, case, errors_by_tool):
        for name, errors in errors_by_tool.items():
            with self.subTest(tool=name, case=case):
                if "error" not in case:
                    self.assertEqual(errors, [], "the schema refuses a valid input")
                elif case["schema"] == "rejects":
                    self.assertNotEqual(errors, [], "the schema no longer refuses this input")
                else:
                    self.assertEqual(case["schema"], "accepts")
                    self.assertEqual(errors, [], "the schema refuses an input the table leaves to the server; "
                                                 "say so with schema: rejects")

    def test_ref_cases_hold_against_the_schemas(self):
        for case in self.cases["requested_refs"]:
            row = {"repo_id": "repo_example"}
            if "requested_ref" in case:
                row["requested_ref"] = case["requested_ref"]
            self.check(case, self.schema_errors(row=row))

    def test_link_cases_hold_against_the_schemas(self):
        for case in self.cases["links"]:
            self.check(case, self.schema_errors(links=case_links(case)))

    def test_every_case_is_well_formed(self):
        for group in ("requested_refs", "links"):
            for case in self.cases[group]:
                with self.subTest(case=case):
                    self.assertLessEqual(set(case), {"requested_ref", "links", "link_count", "error", "schema", "note"})
                    self.assertEqual("error" in case, "schema" in case)
                    if "error" in case:
                        self.assertIn(case["schema"], ("rejects", "accepts"))
                        self.assertTrue(case["error"].startswith("requested_ref" if group == "requested_refs" else "links"))

    def test_no_original_case_is_lost(self):
        refs = [(c.get("requested_ref"), "requested_ref" in c, "error" not in c)
                for c in self.cases["requested_refs"]]
        for ref, valid in original_ref_cases():
            with self.subTest(ref=ref):
                self.assertIn((ref, ref is not None, valid), refs)
        links = [(case_links(c), "error" not in c) for c in self.cases["links"]]
        for value, valid in original_link_cases():
            with self.subTest(links=value[:2]):
                self.assertIn((value, valid), links)

    def test_requests_without_bindings_stay_valid(self):
        for args in ({"title": "Ordinary work"}, {"title": "Empty bindings", "repository_bindings": {
                "catalog_revision": 0, "repositories": []}}):
            self.assertEqual(self.validator.errors(self.schemas["todo_create"], args, "todo_create"), [])


if __name__ == "__main__":
    unittest.main()
