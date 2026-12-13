"""The WebSocket sign-in the web sends since #27877 (web/src/lib/ws-auth.ts), as the hub reads it
(extractWSSubprotocolToken in server/internal/hub/url_sign.go): `Sec-WebSocket-Protocol: persona, persona-auth.<token as
base64url>`, which keeps the device token off the URL. The hub accepts with `persona` and never echoes the credential. A
browser drops an upgrade whose answer names none of the protocols it offered, so a mock that leaves the header out is a
hub the web cannot reach. Standard library only.
"""
import base64
import re
from urllib.parse import parse_qs, urlparse

SUBPROTOCOL = "persona"
AUTH_PREFIX = "persona-auth."


def offered(headers):
    """The subprotocols an upgrade request offers, in order (one header or several, comma-separated)."""
    return [p.strip() for value in headers.get_all("Sec-WebSocket-Protocol") or [] for p in value.split(",") if p.strip()]


def token(headers, default=""):
    """Use the fallback only when there is no credential."""
    values = [item[len(AUTH_PREFIX):] for item in offered(headers) if item.startswith(AUTH_PREFIX)]
    if not values:
        return default
    if len(values) != 1 or not re.fullmatch(r"[A-Za-z0-9_-]+", values[0]):
        return ""
    encoded = values[0]
    try:
        return base64.urlsafe_b64decode(encoded + "=" * (-len(encoded) % 4)).decode()
    except ValueError:
        return ""


def presented_token(handler):
    bearer = handler.headers.get("Authorization", "").removeprefix("Bearer ").strip()
    if bearer:
        return bearer
    query = (parse_qs(urlparse(handler.path).query).get("token") or [""])[0]
    if handler.headers.get("Upgrade", "").lower() == "websocket":
        return token(handler.headers, query)
    return query


def answer(handler):
    """After `send_response(101)`: name `persona` when the upgrade offered it, as the hub does; nothing otherwise."""
    if SUBPROTOCOL in offered(handler.headers):
        handler.send_header("Sec-WebSocket-Protocol", SUBPROTOCOL)
