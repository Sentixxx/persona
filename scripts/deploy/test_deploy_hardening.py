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



class StagedDarwinTests(unittest.TestCase):
    def setUp(self):
        workspace = tempfile.TemporaryDirectory()
        self.addCleanup(workspace.cleanup)
        self.repo = Path(workspace.name)
        self.state = self.repo / "state with spaces"
        (self.state / "bin").mkdir(parents=True)
        self.work = self.repo / "server"
        (self.work / "internal/update").mkdir(parents=True)
        (self.work / "bin").mkdir()
        (self.repo / "scripts").mkdir()
        shutil.copy2(ROOT / "scripts/persona_identity.py", self.repo / "scripts")
        for program in ("personad", "persona-node", "persona-manager", "persona-link"):
            for platform in ("darwin-arm64", "darwin-amd64", "linux-amd64"):
                executable(self.work / "bin" / f"{program}-{platform}", "#!/bin/sh\nexit 0\n")

    def run_deploy(self):
        source = DEPLOY.read_text(encoding="utf-8")
        start = source.index("staged_mac_hub=\n")
        end = source.index('for t in "${TARGETS[@]}"; do', start)
        script = (
            "set -eu\n"
            "HUB=local-hub TARGETS=(local-hub) TAGS=fixture LDFLAGS=fixture\n"
            "uname() { printf 'Darwin\\n'; }\n"
            "codesign() { return 0; }\n"
            "field() { return 0; }\n"
            "is_here() { return 0; }\n"
            "state_root() { printf '%s' \"$PERSONA_HOME\"; }\n"
            "machine_platform() { printf 'darwin-arm64'; }\n"
            "go() {\n"
            "  while [ \"$1\" != -o ]; do shift; done\n"
            "  printf '#!/bin/sh\\nexit 0\\n' > \"$2\"\n"
            "  chmod 755 \"$2\"\n"
            "}\n"
            + extract_function(source, "adhoc_identifiers")
            + extract_function(source, "install_bin")
            + extract_function(source, "install_program")
            + source[start:end]
            + 'install_bin "$HUB" bin/personad-darwin-arm64\n'
            + 'install_program "$HUB" darwin-arm64 persona-hub\n'
            + 'install_program "$HUB" darwin-arm64 persona-manager\n'
        )
        return subprocess.run(
            [BASH, "--noprofile", "--norc", "-c", script],
            cwd=self.work,
            env={"HOME": str(self.repo), "PERSONA_HOME": str(self.state), "PATH": os.environ["PATH"]},
            capture_output=True,
            text=True,
            timeout=DEPLOY_TIMEOUT,
        )

    def test_local_hub_deploy_signs_staged_darwin_packages_and_hub_before_install(self):
        signing = self.repo / "server/internal/update/macsign.py"
        signing.write_text(
            "from pathlib import Path\nimport sys\n"
            "assert sys.argv[1] == 'binary'\n"
            "target = Path(sys.argv[2])\n"
            "if '--if-needed' in sys.argv and target.read_text(encoding='utf-8').endswith('# macsigned\\n'):\n"
            "    sys.exit(0)\n"
            "with target.open('a', encoding='utf-8') as f:\n"
            "    f.write('# macsigned\\n')\n",
            encoding="utf-8",
        )
        result = self.run_deploy()
        self.assertEqual(result.returncode, 0, result.stdout + "\n" + result.stderr)
        for name in ("personad", "persona-hub", "persona-manager"):
            content = (self.state / "bin" / name).read_text(encoding="utf-8")
            self.assertEqual(content.count("# macsigned\n"), 1, f"{name}: {content!r}")
            self.assertEqual(content, (self.work / "bin" / f"{name}-darwin-arm64").read_text(encoding="utf-8"))
        for package in (self.work / "bin").iterdir():
            expected = 1 if "-darwin-" in package.name else 0
            self.assertEqual(package.read_bytes().count(b"# macsigned\n"), expected, package.name)

    def test_darwin_signing_failure_aborts_before_touching_live_binaries(self):
        signing = self.repo / "server/internal/update/macsign.py"
        signing.write_text(
            "import sys\n"
            "if sys.argv[5] == 'persona-hub':\n"
            "    sys.exit('macsign: keychain locked for persona-hub')\n",
            encoding="utf-8",
        )
        live_dir = self.state / "bin"
        live_dir.mkdir(exist_ok=True)
        old = live_dir / "personad"
        old.write_bytes(b"previous-live-personad")
        result = self.run_deploy()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("keychain locked for persona-hub", result.stderr)
        self.assertEqual(old.read_bytes(), b"previous-live-personad")
        self.assertEqual(list(live_dir.iterdir()), [old])
        self.assertFalse((self.state / "web").exists())


if __name__ == "__main__":
    unittest.main()
