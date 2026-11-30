import base64
from datetime import datetime, timezone
from pathlib import Path
import sys
import tempfile
import unittest
import xml.etree.ElementTree as ET

sys.path.insert(0, str(Path(__file__).resolve().parent))
import sparkle_appcast


class SparkleAppcastTests(unittest.TestCase):
    SEED = bytes(range(32))
    PRIV_B64 = base64.b64encode(SEED).decode("ascii")
    # Matches Sparkle 2.10.1's `sign_update --ed-key-file - -p` output for SEED and b"hello sparkle archive bytes".
    KNOWN_VECTOR_PAYLOAD = b"hello sparkle archive bytes"
    KNOWN_VECTOR_SIG = "DfQcwTppnOjoP/PfalBnsd1gcAnLRD6bOWCIMmhkHRKAdDv0Hy/LZnh3iKHa3ZhdQJUZwZSQTpBvll5vmcrVCg=="

    def test_ed25519_matches_sparkle_sign_update_vector(self):
        sig = sparkle_appcast.ed25519_sign_bytes(self.PRIV_B64, self.KNOWN_VECTOR_PAYLOAD)
        self.assertEqual(sig, self.KNOWN_VECTOR_SIG)

        pub = sparkle_appcast.ed25519_public_key_b64(self.PRIV_B64)
        self.assertTrue(sparkle_appcast.ed25519_verify_bytes(pub, sig, self.KNOWN_VECTOR_PAYLOAD))
        self.assertFalse(sparkle_appcast.ed25519_verify_bytes(pub, sig, b"tampered"))

        combined_priv = base64.b64encode(self.SEED + base64.b64decode(pub)).decode("ascii")
        self.assertEqual(sparkle_appcast.ed25519_public_key_b64(combined_priv), pub)
        self.assertEqual(sparkle_appcast.ed25519_sign_bytes(combined_priv, self.KNOWN_VECTOR_PAYLOAD), sig)

    def test_generates_and_verifies_stable_and_beta_appcasts(self):
        pub = sparkle_appcast.ed25519_public_key_b64(self.PRIV_B64)
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / "Persona-Link-1.2.0-mac-universal.zip"
            archive.write_bytes(self.KNOWN_VECTOR_PAYLOAD)

            stable_url = "https://github.com/nwverse/persona/releases/download/v1.2.0/Persona-Link-1.2.0-mac-universal.zip"
            stable_xml = sparkle_appcast.build_appcast_xml(
                archive,
                stable_url,
                "202611301200",
                "1.2.0",
                self.PRIV_B64,
                channel="release",
                expected_public_key_b64=pub,
                pub_date=datetime(2026, 11, 30, 12, 0, tzinfo=timezone.utc),
            )
            sparkle_appcast.verify_appcast_xml(stable_xml, archive, pub, expected_url=stable_url)
            stable_root = ET.fromstring(stable_xml)
            self.assertIsNone(stable_root.find("./channel/item/{http://www.andymatuschak.org/xml-namespaces/sparkle}channel"))
            self.assertEqual(
                stable_root.find("./channel/item/enclosure").attrib["{http://www.andymatuschak.org/xml-namespaces/sparkle}edSignature"],
                self.KNOWN_VECTOR_SIG,
            )

            beta_url = "https://github.com/nwverse/persona/releases/download/v1.3.0-beta.1/Persona-Link-1.3.0-beta.1-mac-universal.zip"
            beta_xml = sparkle_appcast.build_appcast_xml(
                archive,
                beta_url,
                "202611301300",
                "1.3.0-beta.1",
                self.PRIV_B64,
                channel="beta",
                expected_public_key_b64=pub,
                merge_existing_xml=stable_xml,
            )
            sparkle_appcast.verify_appcast_xml(beta_xml, archive, pub, expected_url=beta_url)
            beta_root = ET.fromstring(beta_xml)
            items = beta_root.findall("./channel/item")
            self.assertEqual(len(items), 2)
            self.assertEqual(items[0].find("{http://www.andymatuschak.org/xml-namespaces/sparkle}channel").text, "beta")

    def test_rejects_mismatched_public_key_and_insecure_url(self):
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "Persona-Link-1.2.0-mac-universal.zip"
            archive.write_bytes(self.KNOWN_VECTOR_PAYLOAD)
            wrong_pub = base64.b64encode(b"\x01" * 32).decode("ascii")
            with self.assertRaisesRegex(ValueError, "SUPublicEDKey"):
                sparkle_appcast.build_appcast_xml(
                    archive,
                    "https://github.com/nwverse/persona/releases/download/v1.2.0/Persona-Link.zip",
                    "202611301200",
                    "1.2.0",
                    self.PRIV_B64,
                    expected_public_key_b64=wrong_pub,
                )
            with self.assertRaisesRegex(ValueError, "https://"):
                sparkle_appcast.build_appcast_xml(
                    archive,
                    "http://github.com/nwverse/persona/releases/download/v1.2.0/Persona-Link.zip",
                    "202611301200",
                    "1.2.0",
                    self.PRIV_B64,
                )


if __name__ == "__main__":
    unittest.main()
