import os
from pathlib import Path
import stat
import sys
import tempfile
import unittest
from unittest.mock import patch
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
import sign_darwin_cli


class DarwinSigningTests(unittest.TestCase):
    def test_fixed_identifier_secure_timestamp_and_no_adhoc(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            path = root / "personad-darwin-arm64"
            path.write_bytes(b"binary")
            calls = []

            def run(argv, secret=False):
                calls.append((argv, secret))
                if argv[2] == "-r-":
                    return 'designated => identifier "com.nwverse.personad" and anchor apple generic and certificate leaf[subject.OU] = "TEAM"'
                return ""

            with patch.object(sign_darwin_cli, "run", side_effect=run):
                sign_darwin_cli.sign_one(path, "identity")
            sign_cmd, secret = calls[0]
            self.assertTrue(secret)
            self.assertIn("--options", sign_cmd)
            self.assertIn("--timestamp", sign_cmd)
            self.assertNotIn("--timestamp=none", sign_cmd)
            self.assertIn("com.nwverse.personad", sign_cmd)
            self.assertNotIn("cdhash", calls[2][0])

    def test_rejects_adhoc(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "persona-node-darwin-arm64"
            path.write_bytes(b"binary")
            with patch.object(sign_darwin_cli, "run", return_value='designated => cdhash H"1234"'):
                with self.assertRaisesRegex(RuntimeError, "ad-hoc"):
                    sign_darwin_cli.sign_one(path, "identity")

    def test_notarize_submits_zip_with_0600_temp_key_and_cleans_up(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            b1 = root / "personad-darwin-arm64"
            b2 = root / "persona-node-darwin-amd64"
            b1.write_bytes(b"arm64-bytes")
            b2.write_bytes(b"amd64-bytes")
            observed = {}

            def run(argv, secret=False):
                observed["argv"] = argv
                observed["secret"] = secret
                zip_path = Path(argv[3])
                key_path = Path(argv[argv.index("--key") + 1])
                observed["key_path"] = key_path
                observed["key_mode"] = stat.S_IMODE(key_path.stat().st_mode)
                observed["key_contents"] = key_path.read_text()
                with zipfile.ZipFile(zip_path) as zf:
                    observed["zip_names"] = sorted(zf.namelist())
                    observed["zip_modes"] = {
                        info.filename: stat.S_IMODE(info.external_attr >> 16)
                        for info in zf.infolist()
                    }
                return ""

            with patch.object(sign_darwin_cli, "run", side_effect=run):
                sign_darwin_cli.notarize_files(
                    [b1, b2],
                    key_id="KEY123",
                    issuer="ISS456",
                    key_text="-----BEGIN PRIVATE KEY-----\nTEST\n-----END PRIVATE KEY-----",
                )

            self.assertTrue(observed["secret"])
            self.assertEqual(observed["argv"][:3], ["xcrun", "notarytool", "submit"])
            self.assertEqual(observed["argv"][-1], "--wait")
            self.assertEqual(observed["key_mode"], 0o600)
            self.assertFalse(observed["key_path"].exists())
            self.assertEqual(observed["zip_names"], ["persona-node-darwin-amd64", "personad-darwin-arm64"])
            self.assertEqual(observed["zip_modes"]["personad-darwin-arm64"], 0o755)

    def test_notarize_requires_credentials(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "persona-link-darwin-arm64"
            path.write_bytes(b"bin")
            with self.assertRaisesRegex(RuntimeError, "notarization requires"):
                sign_darwin_cli.notarize_files([path], key_id="", issuer="ISS", key_text="KEY")


if __name__ == "__main__":
    unittest.main()
