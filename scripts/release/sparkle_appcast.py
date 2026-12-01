#!/usr/bin/env python3
"""Generate and verify Sparkle 2 EdDSA-signed RSS 2.0 appcast feeds without external Python deps."""
import argparse
import base64
import copy
from datetime import datetime, timezone
from email.utils import format_datetime
import hashlib
import os
from pathlib import Path
import re
import sys
import xml.etree.ElementTree as ET

SPARKLE_NS = "http://www.andymatuschak.org/xml-namespaces/sparkle"
DC_NS = "http://purl.org/dc/elements/1.1/"

# RFC 8032 Ed25519 curve constants.
_P = 2**255 - 19
_L = 2**252 + 27742317777372353535851937790883648493
_D = (-121665 * pow(121666, _P - 2, _P)) % _P
_I = pow(2, (_P - 1) // 4, _P)


def _recover_x(y, sign):
    if y >= _P:
        return None
    x2 = (y * y - 1) * pow((_D * y * y + 1) % _P, _P - 2, _P) % _P
    if x2 == 0:
        return None if sign else 0
    x = pow(x2, (_P + 3) // 8, _P)
    if (x * x - x2) % _P != 0:
        x = (x * _I) % _P
    if (x * x - x2) % _P != 0:
        return None
    if (x & 1) != sign:
        x = _P - x
    return x


_BY = (4 * pow(5, _P - 2, _P)) % _P
_BX = _recover_x(_BY, 0)
_B = (_BX, _BY, 1, (_BX * _BY) % _P)
_ID_PT = (0, 1, 1, 0)


def _point_add(p1, p2):
    x1, y1, z1, t1 = p1
    x2, y2, z2, t2 = p2
    a = ((y1 - x1) * (y2 - x2)) % _P
    b = ((y1 + x1) * (y2 + x2)) % _P
    c = (2 * _D * t1 * t2) % _P
    d = (2 * z1 * z2) % _P
    e = (b - a) % _P
    f = (d - c) % _P
    g = (d + c) % _P
    h = (b + a) % _P
    return ((e * f) % _P, (g * h) % _P, (f * g) % _P, (e * h) % _P)


def _scalar_mult(pt, n):
    acc = _ID_PT
    cur = pt
    while n > 0:
        if n & 1:
            acc = _point_add(acc, cur)
        cur = _point_add(cur, cur)
        n >>= 1
    return acc


def _encode_point(pt):
    x, y, z, _ = pt
    zinv = pow(z, _P - 2, _P)
    xp = (x * zinv) % _P
    yp = (y * zinv) % _P
    return (yp | ((xp & 1) << 255)).to_bytes(32, "little")


def _decode_point(raw):
    if len(raw) != 32:
        return None
    val = int.from_bytes(raw, "little")
    y = val & ((1 << 255) - 1)
    sign = (val >> 255) & 1
    x = _recover_x(y, sign)
    if x is None:
        return None
    return (x, y, 1, (x * y) % _P)


def _decode_seed(key_b64):
    cleaned = "".join((key_b64 or "").split())
    if not cleaned:
        raise ValueError("empty EdDSA private key")
    raw = base64.b64decode(cleaned, validate=True)
    if len(raw) == 32:
        return raw
    if len(raw) == 64:
        seed, embedded_pub = raw[:32], raw[32:]
        if ed25519_public_key_bytes(seed) != embedded_pub:
            raise ValueError("64-byte Ed25519 key public suffix does not match seed")
        return seed
    raise ValueError(f"unsupported Ed25519 private key length {len(raw)} bytes (expected 32 or 64)")


def _secret_scalar_and_prefix(seed):
    h = hashlib.sha512(seed).digest()
    a = int.from_bytes(h[:32], "little")
    a &= (1 << 254) - 8
    a |= 1 << 254
    return a, h[32:]


def ed25519_public_key_bytes(seed):
    a, _ = _secret_scalar_and_prefix(seed)
    return _encode_point(_scalar_mult(_B, a))


def ed25519_public_key_b64(private_key_b64):
    seed = _decode_seed(private_key_b64)
    return base64.b64encode(ed25519_public_key_bytes(seed)).decode("ascii")


def ed25519_sign_bytes(private_key_b64, message):
    seed = _decode_seed(private_key_b64)
    a, prefix = _secret_scalar_and_prefix(seed)
    pub = _encode_point(_scalar_mult(_B, a))
    r = int.from_bytes(hashlib.sha512(prefix + message).digest(), "little") % _L
    r_bytes = _encode_point(_scalar_mult(_B, r))
    k = int.from_bytes(hashlib.sha512(r_bytes + pub + message).digest(), "little") % _L
    s = (r + k * a) % _L
    return base64.b64encode(r_bytes + s.to_bytes(32, "little")).decode("ascii")


def ed25519_verify_bytes(public_key_b64, signature_b64, message):
    try:
        pub_raw = base64.b64decode("".join((public_key_b64 or "").split()), validate=True)
        sig_raw = base64.b64decode("".join((signature_b64 or "").split()), validate=True)
    except ValueError:
        return False
    if len(pub_raw) != 32 or len(sig_raw) != 64:
        return False
    a_pt = _decode_point(pub_raw)
    r_pt = _decode_point(sig_raw[:32])
    s = int.from_bytes(sig_raw[32:], "little")
    if a_pt is None or r_pt is None or s >= _L:
        return False
    k = int.from_bytes(hashlib.sha512(sig_raw[:32] + pub_raw + message).digest(), "little") % _L
    lhs = _scalar_mult(_B, 8 * s)
    rhs = _point_add(_scalar_mult(r_pt, 8), _scalar_mult(a_pt, (8 * k) % _L))
    return _encode_point(lhs) == _encode_point(rhs)


def read_secret_input(env_name=None, file_path=None):
    if file_path is not None:
        return Path(file_path).read_text(encoding="utf-8").strip()
    if env_name:
        return os.environ.get(env_name, "").strip()
    return ""


def _tag(name, ns=SPARKLE_NS):
    return f"{{{ns}}}{name}"


def _build_item(title, version, short_version, url, length, ed_signature, min_system_version, channel, pub_date):
    item = ET.Element("item")
    t = ET.SubElement(item, "title")
    t.text = f"{title} {short_version}"

    sv = ET.SubElement(item, _tag("version"))
    sv.text = str(version)

    ssv = ET.SubElement(item, _tag("shortVersionString"))
    ssv.text = str(short_version)

    if channel == "beta":
        ch = ET.SubElement(item, _tag("channel"))
        ch.text = "beta"

    msv = ET.SubElement(item, _tag("minimumSystemVersion"))
    msv.text = str(min_system_version)

    pd = ET.SubElement(item, "pubDate")
    pd.text = format_datetime(pub_date.astimezone(timezone.utc), usegmt=False)

    enc = ET.SubElement(
        item,
        "enclosure",
        {
            "url": url,
            "length": str(length),
            "type": "application/octet-stream",
            _tag("edSignature"): ed_signature,
        },
    )
    return item


def build_appcast_xml(
    archive_path,
    url,
    version,
    short_version,
    private_key_b64,
    *,
    channel="release",
    min_system_version="15.0",
    title="Persona Link",
    expected_public_key_b64=None,
    merge_existing_xml=None,
    max_items=10,
    pub_date=None,
):
    archive_path = Path(archive_path)
    if not archive_path.is_file():
        raise ValueError(f"archive file not found: {archive_path}")
    url = str(url).strip()
    version = str(version).strip()
    short_version = str(short_version).strip()
    min_system_version = str(min_system_version).strip()
    title = str(title).strip() or "Persona Link"
    if not url.startswith("https://"):
        raise ValueError("appcast enclosure url must use https://")
    if isinstance(max_items, bool) or not isinstance(max_items, int) or max_items < 1:
        raise ValueError("appcast max_items must be a positive integer")
    _version_sort_key(short_version, version)
    norm_channel = "beta" if channel in ("beta",) else "release"
    if channel not in ("release", "stable", "beta"):
        raise ValueError(f"unsupported appcast channel: {channel}")

    derived_pub = ed25519_public_key_b64(private_key_b64)
    if expected_public_key_b64:
        expected = "".join(expected_public_key_b64.split())
        if expected != derived_pub:
            raise ValueError("Sparkle EdDSA private key does not match SUPublicEDKey")

    payload = archive_path.read_bytes()
    ed_sig = ed25519_sign_bytes(private_key_b64, payload)
    if not ed25519_verify_bytes(derived_pub, ed_sig, payload):
        raise ValueError("internal Ed25519 signature self-check failed")

    ET.register_namespace("sparkle", SPARKLE_NS)
    ET.register_namespace("dc", DC_NS)

    rss = ET.Element("rss", {"version": "2.0"})
    ch_el = ET.SubElement(rss, "channel")
    ch_title = ET.SubElement(ch_el, "title")
    ch_title.text = title
    ch_lang = ET.SubElement(ch_el, "language")
    ch_lang.text = "en"

    new_item = _build_item(
        title=title,
        version=version,
        short_version=short_version,
        url=url,
        length=len(payload),
        ed_signature=ed_sig,
        min_system_version=min_system_version,
        channel=norm_channel,
        pub_date=pub_date or datetime.now(timezone.utc),
    )
    ch_el.append(new_item)
    seen = {(version, short_version)}

    if merge_existing_xml and len(seen) < max_items:
        existing_channel = _parse_feed_root(merge_existing_xml, "existing")
        for old_item in existing_channel.findall("item"):
            _extract_item_meta(old_item)
            v_el = old_item.find(_tag("version"))
            sv_el = old_item.find(_tag("shortVersionString"))
            key = (v_el.text.strip(), sv_el.text.strip())
            if key in seen:
                continue
            seen.add(key)
            ch_el.append(copy.deepcopy(old_item))
            if len(seen) >= max_items:
                break

    ET.indent(rss, space="  ")
    return '<?xml version="1.0" encoding="utf-8"?>\n' + ET.tostring(rss, encoding="unicode") + "\n"


_SEMVER_RE = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z.-]+))?\Z")
_BUILD_RE = re.compile(r"^[0-9]+(?:\.[0-9]+)*\Z")
_ASCII_DIGITS_RE = re.compile(r"^[0-9]+\Z")


def _version_sort_key(short_version, build_version):
    sv_match = _SEMVER_RE.fullmatch((short_version or "").strip())
    if sv_match is None:
        raise ValueError(f"invalid appcast shortVersionString: {short_version!r}")
    bv = (build_version or "").strip()
    if _BUILD_RE.fullmatch(bv) is None:
        raise ValueError(f"invalid appcast sparkle:version: {build_version!r}")
    major, minor, patch = int(sv_match.group(1)), int(sv_match.group(2)), int(sv_match.group(3))
    prerelease = sv_match.group(4)
    if prerelease is None:
        is_stable = 1
        pre_key = ()
    else:
        is_stable = 0
        parts = prerelease.split(".")
        pre_list = []
        for part in parts:
            if not part:
                raise ValueError(f"invalid appcast shortVersionString prerelease: {short_version!r}")
            if _ASCII_DIGITS_RE.fullmatch(part) is not None:
                if part != "0" and part.startswith("0"):
                    raise ValueError(f"invalid appcast shortVersionString prerelease: {short_version!r}")
                pre_list.append((0, int(part), ""))
            else:
                pre_list.append((1, 0, part))
        pre_key = tuple(pre_list)
    build_key = tuple(int(part) for part in bv.split("."))
    return (major, minor, patch, is_stable, pre_key, build_key)


def _extract_item_meta(item):
    if item.tag != "item":
        raise ValueError(f"expected <item>, got <{item.tag}>")
    v_el = item.find(_tag("version"))
    sv_el = item.find(_tag("shortVersionString"))
    if v_el is None or not (v_el.text or "").strip():
        raise ValueError("appcast item missing sparkle:version")
    if sv_el is None or not (sv_el.text or "").strip():
        raise ValueError("appcast item missing sparkle:shortVersionString")
    enc = item.find("enclosure")
    if enc is None:
        raise ValueError("appcast item missing enclosure")
    url = (enc.attrib.get("url") or "").strip()
    if not url.startswith("https://"):
        raise ValueError(f"appcast enclosure url must use https://: {url!r}")
    length_str = (enc.attrib.get("length") or "").strip()
    if _ASCII_DIGITS_RE.fullmatch(length_str) is None:
        raise ValueError(f"appcast enclosure length must be numeric: {length_str!r}")
    ed_sig = (enc.attrib.get(_tag("edSignature")) or "").strip()
    if not ed_sig:
        raise ValueError("appcast item enclosure missing sparkle:edSignature")
    ch_el = item.find(_tag("channel"))
    raw_channel = (ch_el.text or "").strip() if ch_el is not None else ""
    if raw_channel == "":
        channel_bucket = "stable"
    elif raw_channel == "beta":
        channel_bucket = "beta"
    else:
        raise ValueError(f"unsupported sparkle:channel: {raw_channel!r}")
    sort_key = _version_sort_key(sv_el.text.strip(), v_el.text.strip())
    return channel_bucket, sort_key


def _uses_namespace(element, ns_uri):
    prefix = f"{{{ns_uri}}}"
    for node in element.iter():
        if node.tag.startswith(prefix) or any(key.startswith(prefix) for key in node.attrib):
            return True
    return False


def _parse_feed_root(xml_text, label):
    root = ET.fromstring(xml_text)
    if root.tag != "rss":
        raise ValueError(f"{label} appcast root must be <rss>, got <{root.tag}>")
    channel = root.find("channel")
    if channel is None:
        raise ValueError(f"{label} appcast missing <channel>")
    return channel


def merge_appcast_xml(base_xml, incoming_xml, *, title="Persona Link"):
    if not (incoming_xml or "").strip():
        raise ValueError("incoming appcast XML is empty")
    in_channel = _parse_feed_root(incoming_xml, "incoming")
    in_items = list(in_channel.findall("item"))
    if not in_items:
        raise ValueError("incoming appcast contains no <item> entries")

    base_items = []
    if base_xml is not None:
        if not base_xml.strip():
            raise ValueError("base appcast XML is empty")
        base_channel = _parse_feed_root(base_xml, "base")
        base_items = list(base_channel.findall("item"))

    best = {}
    for item in base_items:
        bucket, sort_key = _extract_item_meta(item)
        if bucket not in best or sort_key > best[bucket][0]:
            best[bucket] = (sort_key, copy.deepcopy(item))
    for item in in_items:
        bucket, sort_key = _extract_item_meta(item)
        if bucket not in best or sort_key >= best[bucket][0]:
            best[bucket] = (sort_key, copy.deepcopy(item))

    ET.register_namespace("sparkle", SPARKLE_NS)
    ET.register_namespace("dc", DC_NS)

    rss = ET.Element("rss", {"version": "2.0"})
    ch_el = ET.SubElement(rss, "channel")
    in_title_el = in_channel.find("title")
    ch_title = ET.SubElement(ch_el, "title")
    ch_title.text = (in_title_el.text or "").strip() if in_title_el is not None and (in_title_el.text or "").strip() else title
    ch_lang = ET.SubElement(ch_el, "language")
    ch_lang.text = "en"

    for _, item in sorted(best.values(), key=lambda entry: entry[0], reverse=True):
        ch_el.append(item)

    if not _uses_namespace(rss, SPARKLE_NS):
        rss.attrib["xmlns:sparkle"] = SPARKLE_NS
    if not _uses_namespace(rss, DC_NS):
        rss.attrib["xmlns:dc"] = DC_NS

    ET.indent(rss, space="  ")
    output = '<?xml version="1.0" encoding="utf-8"?>\n' + ET.tostring(rss, encoding="unicode") + "\n"
    ET.fromstring(output)
    return output


def verify_appcast_xml(xml_text, archive_path, public_key_b64, expected_url=None):
    channel = _parse_feed_root(xml_text, "verified")
    items = list(channel.findall("item"))
    if not items:
        raise ValueError("appcast contains no items")
    for item in items:
        _extract_item_meta(item)
    want_url = expected_url.strip() if expected_url else None
    if want_url:
        target = next(
            (item for item in items if (item.find("enclosure").attrib.get("url") or "").strip() == want_url),
            None,
        )
        if target is None:
            first_url = (items[0].find("enclosure").attrib.get("url") or "").strip()
            raise ValueError(f"enclosure URL mismatch: {first_url} != {want_url}")
    else:
        target = items[0]
    enc = target.find("enclosure")
    payload = Path(archive_path).read_bytes()
    length = int(enc.attrib["length"].strip())
    if length != len(payload):
        raise ValueError(f"enclosure length mismatch: {length} != {len(payload)}")
    sig = enc.attrib.get(_tag("edSignature"), "")
    if not ed25519_verify_bytes(public_key_b64, sig, payload):
        raise ValueError("appcast EdDSA signature failed verification")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    gen = sub.add_parser("generate")
    gen.add_argument("--archive", type=Path, required=True)
    gen.add_argument("--url", required=True)
    gen.add_argument("--version", required=True)
    gen.add_argument("--short-version", required=True)
    gen.add_argument("--channel", choices=("release", "stable", "beta"), default="release")
    gen.add_argument("--min-system-version", default="15.0")
    gen.add_argument("--title", default="Persona Link")
    gen.add_argument("--out", type=Path, required=True)
    gen.add_argument("--merge-existing", type=Path)
    gen.add_argument("--max-items", type=int, default=10)
    gen.add_argument("--private-key-env", default="SPARKLE_EDDSA_PRIVATE_KEY")
    gen.add_argument("--private-key-file", type=Path)
    gen.add_argument("--expected-public-key", default="")
    gen.add_argument("--expected-public-key-env", default="SPARKLE_PUBLIC_ED_KEY")

    pk = sub.add_parser("public-key")
    pk.add_argument("--private-key-env", default="SPARKLE_EDDSA_PRIVATE_KEY")
    pk.add_argument("--private-key-file", type=Path)

    ver = sub.add_parser("verify")
    ver.add_argument("--appcast", type=Path, required=True)
    ver.add_argument("--archive", type=Path, required=True)
    ver.add_argument("--public-key", default="")
    ver.add_argument("--public-key-env", default="SPARKLE_PUBLIC_ED_KEY")
    ver.add_argument("--url", default="")

    merge = sub.add_parser("merge")
    merge.add_argument("--base", type=Path)
    merge.add_argument("--incoming", type=Path, required=True)
    merge.add_argument("--out", type=Path, required=True)
    merge.add_argument("--title", default="Persona Link")

    args = parser.parse_args(argv)
    if args.command == "public-key":
        priv = read_secret_input(args.private_key_env, args.private_key_file)
        print(ed25519_public_key_b64(priv))
        return 0
    if args.command == "verify":
        pub = (args.public_key or os.environ.get(args.public_key_env, "")).strip()
        verify_appcast_xml(args.appcast.read_text(encoding="utf-8"), args.archive, pub, expected_url=args.url or None)
        print(f"Verified {args.appcast.name} against {args.archive.name}")
        return 0
    if args.command == "merge":
        base_xml = args.base.read_text(encoding="utf-8") if args.base and args.base.is_file() else None
        incoming_xml = args.incoming.read_text(encoding="utf-8")
        merged = merge_appcast_xml(base_xml, incoming_xml, title=args.title)
        args.out.parent.mkdir(parents=True, exist_ok=True)
        args.out.write_text(merged, encoding="utf-8")
        print(f"Merged Sparkle appcast {args.out}")
        return 0

    priv = read_secret_input(args.private_key_env, args.private_key_file)
    expected_pub = (args.expected_public_key or os.environ.get(args.expected_public_key_env, "")).strip() or None
    existing = args.merge_existing.read_text(encoding="utf-8") if args.merge_existing and args.merge_existing.is_file() else None
    xml = build_appcast_xml(
        args.archive,
        args.url,
        args.version,
        args.short_version,
        priv,
        channel=args.channel,
        min_system_version=args.min_system_version,
        title=args.title,
        expected_public_key_b64=expected_pub,
        merge_existing_xml=existing,
        max_items=args.max_items,
    )
    if expected_pub:
        verify_appcast_xml(xml, args.archive, expected_pub, expected_url=args.url)
    args.out.parent.mkdir(parents=True, exist_ok=True)
    args.out.write_text(xml, encoding="utf-8")
    print(f"Generated Sparkle appcast {args.out}")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, ET.ParseError) as error:
        print(f"Sparkle appcast failed: {error}", file=sys.stderr)
        raise SystemExit(1)
