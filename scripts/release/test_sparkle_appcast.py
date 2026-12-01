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

    def _make_item_xml(self, short_version, version, channel="release"):
        sparkle_ns = sparkle_appcast.SPARKLE_NS
        channel_el = f"      <sparkle:channel>{channel}</sparkle:channel>\n" if channel == "beta" else ""
        return (
            '<?xml version="1.0" encoding="utf-8"?>\n'
            f'<rss version="2.0" xmlns:sparkle="{sparkle_ns}" xmlns:dc="{sparkle_appcast.DC_NS}">\n'
            "  <channel>\n"
            "    <title>Persona Link</title>\n"
            "    <language>en</language>\n"
            "    <item>\n"
            f"      <title>Persona Link {short_version}</title>\n"
            f"      <sparkle:version>{version}</sparkle:version>\n"
            f"      <sparkle:shortVersionString>{short_version}</sparkle:shortVersionString>\n"
            f"{channel_el}"
            "      <sparkle:minimumSystemVersion>15.0</sparkle:minimumSystemVersion>\n"
            "      <pubDate>Mon, 30 Nov 2026 12:00:00 +0000</pubDate>\n"
            f'      <enclosure url="https://github.com/nwverse/persona/releases/download/v{short_version}/Persona-Link-{short_version}-mac-universal.zip" '
            f'length="1234" type="application/octet-stream" sparkle:edSignature="{self.KNOWN_VECTOR_SIG}" />\n'
            "    </item>\n"
            "  </channel>\n"
            "</rss>\n"
        )

    def _items_summary(self, xml_text):
        root = ET.fromstring(xml_text)
        ns = sparkle_appcast.SPARKLE_NS
        out = []
        for item in root.findall("./channel/item"):
            sv = item.find(f"{{{ns}}}shortVersionString").text
            v = item.find(f"{{{ns}}}version").text
            ch_el = item.find(f"{{{ns}}}channel")
            ch = ch_el.text if ch_el is not None else None
            out.append((sv, v, ch))
        return out

    def test_merge_appcast_retains_highest_stable_and_beta_with_semver_order(self):
        # Bootstrap without base XML.
        beta1 = self._make_item_xml("1.2.0-beta.1", "202611300100", channel="beta")
        bootstrapped = sparkle_appcast.merge_appcast_xml(None, beta1)
        self.assertEqual(self._items_summary(bootstrapped), [("1.2.0-beta.1", "202611300100", "beta")])
        self.assertIn(f'xmlns:sparkle="{sparkle_appcast.SPARKLE_NS}"', bootstrapped)
        self.assertIn(f'xmlns:dc="{sparkle_appcast.DC_NS}"', bootstrapped)

        # beta.1 -> beta.2 -> beta.10 (numeric prerelease comparison, not string lexicographical).
        beta2 = self._make_item_xml("1.2.0-beta.2", "202611300200", channel="beta")
        merged_b2 = sparkle_appcast.merge_appcast_xml(bootstrapped, beta2)
        self.assertEqual(self._items_summary(merged_b2), [("1.2.0-beta.2", "202611300200", "beta")])

        beta10 = self._make_item_xml("1.2.0-beta.10", "202611301000", channel="beta")
        merged_b10 = sparkle_appcast.merge_appcast_xml(merged_b2, beta10)
        self.assertEqual(self._items_summary(merged_b10), [("1.2.0-beta.10", "202611301000", "beta")])

        # Stale older beta arriving later must not downgrade beta.10.
        merged_no_downgrade = sparkle_appcast.merge_appcast_xml(merged_b10, beta2)
        self.assertEqual(self._items_summary(merged_no_downgrade), [("1.2.0-beta.10", "202611301000", "beta")])

        # Beta -> GA graduation keeps both highest stable (first) and highest beta.
        ga120 = self._make_item_xml("1.2.0", "202611301200", channel="release")
        graduated = sparkle_appcast.merge_appcast_xml(merged_b10, ga120)
        self.assertEqual(
            self._items_summary(graduated),
            [("1.2.0", "202611301200", None), ("1.2.0-beta.10", "202611301000", "beta")],
        )

        # Newer beta 1.3.0-beta.1 keeps GA 1.2.0 while putting 1.3.0-beta.1 first.
        beta130 = self._make_item_xml("1.3.0-beta.1", "202612010100", channel="beta")
        next_beta = sparkle_appcast.merge_appcast_xml(graduated, beta130)
        self.assertEqual(
            self._items_summary(next_beta),
            [("1.3.0-beta.1", "202612010100", "beta"), ("1.2.0", "202611301200", None)],
        )

        # Older GA 1.1.0 does not replace existing GA 1.2.0.
        ga110 = self._make_item_xml("1.1.0", "202611290000", channel="release")
        keep_ga120 = sparkle_appcast.merge_appcast_xml(next_beta, ga110)
        self.assertEqual(
            self._items_summary(keep_ga120),
            [("1.3.0-beta.1", "202612010100", "beta"), ("1.2.0", "202611301200", None)],
        )

        # Same shortVersionString with larger numeric build wins; idempotent rerun keeps 2 items.
        beta130_rebuild = self._make_item_xml("1.3.0-beta.1", "202612010200", channel="beta")
        rebuilt = sparkle_appcast.merge_appcast_xml(keep_ga120, beta130_rebuild)
        self.assertEqual(
            self._items_summary(rebuilt),
            [("1.3.0-beta.1", "202612010200", "beta"), ("1.2.0", "202611301200", None)],
        )
        idempotent = sparkle_appcast.merge_appcast_xml(rebuilt, beta130_rebuild)
        self.assertEqual(
            self._items_summary(idempotent),
            [("1.3.0-beta.1", "202612010200", "beta"), ("1.2.0", "202611301200", None)],
        )

    def test_merge_cli_and_invalid_xml_rejection(self):
        beta1 = self._make_item_xml("1.2.0-beta.1", "202611300100", channel="beta")
        ga120 = self._make_item_xml("1.2.0", "202611301200", channel="release")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            base_path = root / "absent-base.xml"
            incoming_path = root / "incoming.xml"
            out_path = root / "out/appcast-beta.xml"
            incoming_path.write_text(beta1, encoding="utf-8")

            rc = sparkle_appcast.main(["merge", "--base", str(base_path), "--incoming", str(incoming_path), "--out", str(out_path)])
            self.assertEqual(rc, 0)
            self.assertEqual(self._items_summary(out_path.read_text(encoding="utf-8")), [("1.2.0-beta.1", "202611300100", "beta")])

            # Merge GA onto existing output.
            ga_path = root / "ga.xml"
            ga_path.write_text(ga120, encoding="utf-8")
            rc = sparkle_appcast.main(["merge", "--base", str(out_path), "--incoming", str(ga_path), "--out", str(out_path)])
            self.assertEqual(rc, 0)
            self.assertEqual(
                self._items_summary(out_path.read_text(encoding="utf-8")),
                [("1.2.0", "202611301200", None), ("1.2.0-beta.1", "202611300100", "beta")],
            )

        with self.assertRaises(ET.ParseError):
            sparkle_appcast.merge_appcast_xml("<not-valid-xml", ga120)
        with self.assertRaises(ValueError):
            sparkle_appcast.merge_appcast_xml(beta1, "<rss version='2.0'><channel></channel></rss>")
        with self.assertRaisesRegex(ValueError, "unsupported sparkle:channel"):
            sparkle_appcast.merge_appcast_xml(
                None,
                beta1.replace("<sparkle:channel>beta</sparkle:channel>", "<sparkle:channel>nightly</sparkle:channel>"),
            )

    def test_build_appcast_enforces_max_items_and_prerelease_semver(self):
        existing = self._make_item_xml("1.2.0", "202611301200", channel="release")
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "Persona-Link-1.3.0-mac-universal.zip"
            archive.write_bytes(self.KNOWN_VECTOR_PAYLOAD)
            url = "https://github.com/nwverse/persona/releases/download/v1.3.0/Persona-Link-1.3.0-mac-universal.zip"
            single = sparkle_appcast.build_appcast_xml(
                archive,
                url,
                "202612011200",
                "1.3.0",
                self.PRIV_B64,
                merge_existing_xml=existing,
                max_items=1,
            )
            self.assertEqual(self._items_summary(single), [("1.3.0", "202612011200", None)])

            for bad_max in (0, -1, False):
                with self.subTest(max_items=bad_max):
                    with self.assertRaisesRegex(ValueError, "max_items"):
                        sparkle_appcast.build_appcast_xml(
                            archive, url, "202612011200", "1.3.0", self.PRIV_B64, max_items=bad_max
                        )

            for bad_short in ("1.2.0-beta..1", "1.2.0-beta.", "1.2.0-.beta"):
                with self.subTest(short_version=bad_short):
                    with self.assertRaisesRegex(ValueError, "shortVersionString"):
                        sparkle_appcast.build_appcast_xml(
                            archive, url, "202612011200", bad_short, self.PRIV_B64, channel="beta"
                        )

    def test_verify_appcast_checks_rss_https_and_matches_expected_url_in_merged_feed(self):
        pub = sparkle_appcast.ed25519_public_key_b64(self.PRIV_B64)
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            stable_archive = root / "Persona-Link-1.2.0.zip"
            beta_archive = root / "Persona-Link-1.3.0-beta.1.zip"
            stable_archive.write_bytes(self.KNOWN_VECTOR_PAYLOAD)
            beta_archive.write_bytes(b"beta archive payload")

            stable_url = "https://github.com/nwverse/persona/releases/download/v1.2.0/Persona-Link-1.2.0.zip"
            beta_url = "https://github.com/nwverse/persona/releases/download/v1.3.0-beta.1/Persona-Link-1.3.0-beta.1.zip"
            stable_xml = sparkle_appcast.build_appcast_xml(
                stable_archive, stable_url, "202611301200", "1.2.0", self.PRIV_B64
            )
            beta_xml = sparkle_appcast.build_appcast_xml(
                beta_archive, beta_url, "202612010100", "1.3.0-beta.1", self.PRIV_B64, channel="beta"
            )
            merged_xml = sparkle_appcast.merge_appcast_xml(stable_xml, beta_xml)

            # Stable item is second in merged_xml; verify_appcast_xml must find it by expected_url.
            sparkle_appcast.verify_appcast_xml(merged_xml, stable_archive, pub, expected_url=stable_url)
            sparkle_appcast.verify_appcast_xml(merged_xml, beta_archive, pub, expected_url=beta_url)
            with self.assertRaisesRegex(ValueError, "URL"):
                sparkle_appcast.verify_appcast_xml(
                    merged_xml, stable_archive, pub, expected_url="https://github.com/nwverse/persona/absent.zip"
                )

            non_rss = stable_xml.replace("<rss ", "<feed ").replace("</rss>", "</feed>")
            with self.assertRaisesRegex(ValueError, "rss"):
                sparkle_appcast.verify_appcast_xml(non_rss, stable_archive, pub)

            insecure_xml = stable_xml.replace("https://github.com/", "http://github.com/")
            with self.assertRaisesRegex(ValueError, "https://"):
                sparkle_appcast.verify_appcast_xml(insecure_xml, stable_archive, pub)

    def test_build_appcast_strips_versions_and_validates_merge_existing_xml(self):
        existing = self._make_item_xml("1.2.0", "202611301200", channel="release")
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "Persona-Link-1.2.0-mac-universal.zip"
            archive.write_bytes(self.KNOWN_VECTOR_PAYLOAD)
            url = "https://github.com/nwverse/persona/releases/download/v1.2.0/Persona-Link-1.2.0-mac-universal.zip"

            deduped = sparkle_appcast.build_appcast_xml(
                archive,
                url,
                "  202611301200  ",
                "  1.2.0  ",
                self.PRIV_B64,
                merge_existing_xml=existing,
            )
            self.assertEqual(self._items_summary(deduped), [("1.2.0", "202611301200", None)])

            trimmed_url = sparkle_appcast.build_appcast_xml(
                archive,
                f"  {url}  ",
                "202611301200",
                "1.2.0",
                self.PRIV_B64,
            )
            self.assertEqual(
                ET.fromstring(trimmed_url).find("./channel/item/enclosure").attrib["url"],
                url,
            )

            insecure_existing = existing.replace("https://github.com/", "http://github.com/")
            with self.assertRaisesRegex(ValueError, "https://"):
                sparkle_appcast.build_appcast_xml(
                    archive,
                    "https://github.com/nwverse/persona/releases/download/v1.3.0/Persona-Link-1.3.0.zip",
                    "202612011200",
                    "1.3.0",
                    self.PRIV_B64,
                    merge_existing_xml=insecure_existing,
                )

    def test_rejects_leading_zero_semver_and_unicode_digits(self):
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "Persona-Link.zip"
            archive.write_bytes(self.KNOWN_VECTOR_PAYLOAD)
            url = "https://github.com/nwverse/persona/releases/download/v1.2.0/Persona-Link.zip"
            for bad_short in ("01.2.0", "1.02.0", "1.2.03", "1.2.0-01", "1.2.0-beta.01", "1.2.0-\u00b2"):
                with self.subTest(short_version=bad_short):
                    with self.assertRaisesRegex(ValueError, "shortVersionString"):
                        sparkle_appcast.build_appcast_xml(
                            archive, url, "202612011200", bad_short, self.PRIV_B64, channel="beta"
                        )

            bad_len_xml = self._make_item_xml("1.2.0", "202611301200").replace('length="1234"', 'length="\u00b2"')
            with self.assertRaisesRegex(ValueError, "length"):
                sparkle_appcast.merge_appcast_xml(None, bad_len_xml)


if __name__ == "__main__":
    unittest.main()
