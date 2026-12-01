#!/usr/bin/env python3
"""Tests of core_size.py's line counts (the builds are left to the script's own runs)."""
import importlib.util
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("core_size", Path(__file__).with_name("core_size.py"))
core_size = importlib.util.module_from_spec(spec)
spec.loader.exec_module(core_size)


class CoreSizeTests(unittest.TestCase):
    def test_line_counts_do_not_require_unrelated_blobs(self):
        local_vars = ("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
                      "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES")
        env = {key: value for key, value in os.environ.items() if key not in local_vars}
        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ, env, clear=True):
            root = Path(directory)

            def git(*args):
                return subprocess.check_output(
                    ["git", "-C", directory, "-c", "user.name=Fixture",
                     "-c", "user.email=fixture@example.com", "-c", "core.hooksPath=/dev/null", *args],
                    timeout=10,
                ).strip()

            git("init", "-q")
            server = root / "server"
            server.mkdir()
            (server / "notes.txt").write_text("unrelated archive data\n")
            git("add", "server")
            git("commit", "-qm", "notes only")
            with patch.object(core_size, "ROOT", root):
                empty = {"core_lines": 0, "core_test_lines": 0, "modules": {}}
                self.assertEqual(core_size.count("HEAD"), empty)

                (server / "main.go").write_text("package main\n")
                (server / "main_test.go").write_text("package main\n")
                git("add", "server")
                git("commit", "-qm", "add Go sources")
                # A count-only run must not attempt to load the unrelated blob.
                asset = git("rev-parse", "HEAD:server/notes.txt").decode()
                (root / ".git" / "objects" / asset[:2] / asset[2:]).unlink()
                self.assertEqual(core_size.count("HEAD"), dict(empty, core_lines=1, core_test_lines=1))

    def test_counts_core_and_each_module_apart(self):
        r = core_size.count("HEAD")
        self.assertGreater(r["core_lines"], 100000)
        self.assertGreater(r["core_test_lines"], 0)
        modules = {p.parent.name for p in (core_size.ROOT / "server/internal/modules").glob("*/module.json")}
        self.assertTrue(modules)
        self.assertLessEqual(modules, set(r["modules"]))
        for mid in modules:
            self.assertGreater(r["modules"][mid]["lines"], 0, mid)


if __name__ == "__main__":
    unittest.main()
