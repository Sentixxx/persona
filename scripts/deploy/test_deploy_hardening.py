"""deploy.sh hardening: ad-hoc identifier for persona-hub, version check in install_program, and local hub deploys."""
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
DEPLOY = ROOT / "scripts/deploy/deploy.sh"
BASH = shutil.which("bash") or "/bin/bash"
DEPLOY_TIMEOUT = 120


def executable(path, text):
    path.write_text(text, encoding="utf-8")
    path.chmod(0o755)


def extract_function(source, name):
    match = re.search(rf"^{re.escape(name)}\(\) \{{\n.*?^\}}\n", source, re.S | re.M)
    assert match, f"{name} not found in deploy.sh"
    return match.group(0)


class InstallProgramHardeningTests(unittest.TestCase):
    def setUp(self):
        self.source = DEPLOY.read_text(encoding="utf-8")
        self.adhoc = extract_function(self.source, "adhoc_identifiers")
        self.install = extract_function(self.source, "install_program")

    def _setup_workspace(self, tmp):
        root = Path(tmp)
        work = root / "server"
        (work / "bin").mkdir(parents=True)
        scripts = root / "scripts"
        scripts.mkdir()
        shutil.copy2(ROOT / "scripts/persona_identity.py", scripts / "persona_identity.py")
        state = root / "state with spaces"
        (state / "bin").mkdir(parents=True)
        tools = root / "tools"
        tools.mkdir()
        return root, work, state, tools

    def test_darwin_build_checks_installed_signature_before_install(self):
        with tempfile.TemporaryDirectory() as tmp:
            root, work, state, tools = self._setup_workspace(tmp)
            log = root / "codesign.log"
            executable(tools / "uname", f"#!{BASH}\nprintf 'Darwin\\n'\n")
            executable(
                tools / "codesign",
                f"#!{BASH}\nprintf '%s\\n' \"$*\" >> {shlex.quote(str(log))}\n",
            )
            signing = work / "internal/update/macsign.py"
            signing.parent.mkdir(parents=True)
            signing.write_text(
                "from pathlib import Path\nimport sys\n"
                "assert sys.argv[1] == 'binary'\n"
                "staged, installed, runtime = map(Path, sys.argv[2:5])\n"
                "assert staged.is_file() and staged == runtime / 'bin/persona-hub.new'\n"
                "assert installed == runtime / 'bin/persona-hub'\n"
                "staged.with_suffix('.checked').touch()\n"
            )
            for plat, expect_signed in (("darwin-arm64", True), ("darwin-amd64", True), ("linux-amd64", False)):
                log.write_text("", encoding="utf-8")
                script = (
                    "set -eu\n"
                    "LDFLAGS=fixture\n"
                    "TAGS=fixture\n"
                    "PERSONA_HUB_SSH=unused\n"
                    "is_here() { return 0; }\n"
                    "state_root() { printf '%s' \"$PERSONA_HOME\"; }\n"
                    "go() {\n"
                    "  local out=\"\"\n"
                    "  while [ $# -gt 0 ]; do\n"
                    "    if [ \"$1\" = -o ]; then out=$2; shift 2; else shift; fi\n"
                    "  done\n"
                    "  printf '#!/bin/sh\\n[ \"$1\" = version ] && exit 0\\nexit 2\\n' > \"$out\"\n"
                    "  chmod 755 \"$out\"\n"
                    "}\n"
                    + self.adhoc
                    + self.install
                    + f"install_program hub {plat} persona-hub\n"
                )
                env = {
                    "PATH": str(tools) + os.pathsep + os.environ["PATH"],
                    "HOME": str(root),
                    "PERSONA_HOME": str(state),
                }
                result = subprocess.run(
                    [BASH, "--noprofile", "--norc", "-c", script],
                    cwd=work,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=30,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                recorded = log.read_text(encoding="utf-8").splitlines()
                checked = state / "bin/persona-hub.checked"
                self.assertEqual(checked.exists(), expect_signed)
                checked.unlink(missing_ok=True)
                # Signing is delegated to macsign.py, whose marker above verifies the staged target.
                self.assertEqual(recorded, [])

    def test_install_program_checks_version_before_replacing_local_and_remote(self):
        for mode in ("local", "remote"):
            for candidate_ok in (False, True):
                with self.subTest(mode=mode, candidate_ok=candidate_ok), tempfile.TemporaryDirectory() as tmp:
                    root, work, state, _ = self._setup_workspace(tmp)
                    target = state / "bin/persona-hub"
                    prev = state / "bin/persona-hub.prev"
                    target.write_text("#!/bin/sh\necho old\n", encoding="utf-8")
                    target.chmod(0o755)
                    prev.write_text("#!/bin/sh\necho rollback\n", encoding="utf-8")
                    prev.chmod(0o755)
                    version_log = root / "version.log"
                    if candidate_ok:
                        candidate_body = (
                            "#!/bin/sh\n"
                            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(version_log))}\n"
                            "[ \"$1\" = version ] && echo 'v1.0.0-new' && exit 0\n"
                            "exit 2\n"
                        )
                    else:
                        candidate_body = (
                            "#!/bin/sh\n"
                            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(version_log))}\n"
                            "echo 'cannot execute binary' >&2\n"
                            "exit 126\n"
                        )
                    script = (
                        "set -eu\n"
                        "LDFLAGS=fixture\n"
                        "TAGS=fixture\n"
                        "PERSONA_HUB_SSH=unused\n"
                        f"is_here() {{ [ {shlex.quote(mode)} = local ]; }}\n"
                        "state_root() { printf '%s' \"$PERSONA_HOME\"; }\n"
                        "persona_alias_binaries() { python3 ../scripts/persona_identity.py --alias-binaries \"$1\"; }\n"
                        "export -f persona_alias_binaries\n"
                        "remote_state() { bash -c \"$2\"; }\n"
                        "go() {\n"
                        "  local out=\"\"\n"
                        "  while [ $# -gt 0 ]; do\n"
                        "    if [ \"$1\" = -o ]; then out=$2; shift 2; else shift; fi\n"
                        "  done\n"
                        f"  printf %s {shlex.quote(candidate_body)} > \"$out\"\n"
                        "  chmod 755 \"$out\"\n"
                        "}\n"
                            + self.install
                        + "install_program hub linux-amd64 persona-hub\n"
                    )
                    env = {
                        "PATH": os.environ["PATH"],
                        "HOME": str(root),
                        "PERSONA_HOME": str(state),
                    }
                    result = subprocess.run(
                        [BASH, "--noprofile", "--norc", "-c", script],
                        cwd=work,
                        env=env,
                        capture_output=True,
                        text=True,
                        timeout=30,
                    )
                    self.assertEqual(version_log.read_text(encoding="utf-8").splitlines(), ["version"])
                    self.assertFalse((state / "bin/persona-hub.new").exists(), ".new staged binary leaked")
                    if candidate_ok:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn("v1.0.0-new", target.read_text(encoding="utf-8"))
                        self.assertEqual(prev.read_text(encoding="utf-8"), "#!/bin/sh\necho old\n")
                    else:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn("does not run there", result.stderr)
                        self.assertEqual(target.read_text(encoding="utf-8"), "#!/bin/sh\necho old\n")
                        self.assertEqual(prev.read_text(encoding="utf-8"), "#!/bin/sh\necho rollback\n")



if __name__ == "__main__":
    unittest.main()
