#!/usr/bin/env bash
# Run the carrier and workspace bridge against an already running development Hub.
set +x
set -euo pipefail
umask 077

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
HUB_DIR=${HUB_DIR:-${PERSONA_HOME:-$HOME/.persona-core}}
HUB_URL=${HUB_URL:-http://127.0.0.1:18688}
CARRIER_ID=${CARRIER_ID:-carrier}
COMPONENT_ID=${COMPONENT_ID:-cap-workspace}
workspace=$HUB_DIR/cap-workspace
bin=$workspace/bin
carrier_file=$HUB_DIR/.carrier.token
if [[ $CARRIER_ID != carrier ]]; then carrier_file=$HUB_DIR/.carrier-$CARRIER_ID.token; fi
component_file=$HUB_DIR/.component-$COMPONENT_ID.token

for id in "$CARRIER_ID" "$COMPONENT_ID"; do
    if [[ ! $id =~ ^[a-z][a-z0-9-]{0,31}$ || $id == assistant ]]; then
        echo 'Invalid carrier or component ID.' >&2
        exit 1
    fi
done

if ! python3 - "$HUB_URL" <<'PY'
import ipaddress
import sys
from urllib.parse import urlsplit

raw = sys.argv[1]
try:
    url = urlsplit(raw)
    valid = (url.hostname and url.username is None and not url.query and not url.fragment
             and not any(c.isspace() or ord(c) < 32 or c == "\\" for c in raw)
             and (url.port is None or url.port > 0))
    if valid and url.scheme == "https":
        sys.exit(0)
    if valid and url.scheme == "http":
        if url.hostname == "localhost" or ipaddress.ip_address(url.hostname).is_loopback:
            sys.exit(0)
except ValueError:
    pass
sys.exit(1)
PY
then
    echo 'Use an HTTPS Hub URL or an HTTP URL with a loopback address.' >&2
    exit 1
fi

if [[ -n ${HUB_API_TOKEN_FILE:-} ]]; then
    hub_api_token=$(cat "$HUB_API_TOKEN_FILE")
else
    hub_api_token=$(python3 - "$HUB_DIR/hub.json" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as config_file:
    print(json.load(config_file)["token"])
PY
    )
fi
if [[ -z $hub_api_token || $hub_api_token =~ [[:space:]] ]]; then
    echo 'A valid Hub API token is required.' >&2
    exit 1
fi

hub_get() {
    printf 'Authorization: Bearer %s\n' "$hub_api_token" |
        curl --disable --noproxy '*' --fail --silent --show-error --max-time 2 --header @- "${HUB_URL%/}$1"
}

if ! hub_get /api/v1/components >/dev/null; then
    echo 'The Hub components endpoint is unavailable. Check HUB_URL and the Hub API credential.' >&2
    exit 1
fi

mkdir -p "$bin"

# Retain credentials issued by the previous runner while moving them under the
# Hub's top-level token protection.
for kind in carrier component; do
    file=$carrier_file
    if [[ $kind == component ]]; then file=$component_file; fi
    legacy=$workspace/$kind.token
    if [[ -L $file || -L $legacy ]]; then
        echo 'Peer token files must be regular files.' >&2
        exit 1
    fi
    if [[ -f $legacy ]]; then
        chmod 600 "$legacy"
        if [[ ! -e $file ]]; then mv "$legacy" "$file"; fi
        if [[ -e $legacy ]]; then rm -f "$legacy"; fi
    fi
done

(
    cd "$repo/server"
    go build -o "$bin/persona-carrier" ./cmd/persona-carrier
    go build -o "$bin/persona-cap-bridge" ./cmd/persona-cap-bridge
    if [[ -z ${PERSONAD:-} && ( ! -s $carrier_file || ! -s $component_file ) ]]; then
        go build -o "$bin/persona-hub" ./cmd/persona-hub
    fi
)

# Use a newly built Hub CLI by default so first-run enrollment also works
# when the installed Hub CLI predates the token commands.
issue_token() {
    local command=$1 id=$2 file=$3 temporary
    if [[ -s $file ]]; then
        chmod 600 "$file"
        printf 'Using %s from %s\n' "$command" "$file"
        return
    fi
    temporary=$(mktemp "$HUB_DIR/.peer.XXXXXXXX.token")
    chmod 600 "$temporary"
    if [[ -n ${PERSONAD:-} ]]; then
        PERSONA_HOME=$HUB_DIR "$PERSONAD" hub "$command" "$id" >"$temporary" || { rm -f "$temporary"; return 1; }
    else
        PERSONA_HOME=$HUB_DIR "$bin/persona-hub" "$command" "$id" >"$temporary" || { rm -f "$temporary"; return 1; }
    fi
    if [[ ! -s $temporary ]]; then
        rm -f "$temporary"
        printf '%s produced an empty token\n' "$command" >&2
        return 1
    fi
    mv -f "$temporary" "$file"
    printf 'Issued %s to %s\n' "$command" "$file"
}
issue_token carrier-token "$CARRIER_ID" "$carrier_file"
issue_token component-token "$COMPONENT_ID" "$component_file"

carrier_pid=
bridge_pid=
cleanup() {
    if [[ -n $bridge_pid ]]; then kill "$bridge_pid" 2>/dev/null || true; fi
    if [[ -n $carrier_pid ]]; then kill "$carrier_pid" 2>/dev/null || true; fi
    if [[ -n $bridge_pid ]]; then wait "$bridge_pid" 2>/dev/null || true; fi
    if [[ -n $carrier_pid ]]; then wait "$carrier_pid" 2>/dev/null || true; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

PERSONA_HOME=$HUB_DIR "$bin/persona-carrier" --hub "$HUB_URL" --id "$CARRIER_ID" --token-file "$carrier_file" &
carrier_pid=$!
PERSONA_HOME=$HUB_DIR PERSONA_CAP_BRIDGE_API_TOKEN=$hub_api_token \
    "$bin/persona-cap-bridge" --hub "$HUB_URL" --id "$COMPONENT_ID" --token-file "$component_file" \
    --mode=hybrid --state-file "$workspace/state.json" --layout-file "$workspace/layout.json" &
bridge_pid=$!

services_running() {
    kill -0 "$carrier_pid" 2>/dev/null && kill -0 "$bridge_pid" 2>/dev/null
}

# Wait for the bridge to announce its prefix before requesting the manifest.
ready=false
for ((attempt = 0; attempt < 20; attempt++)); do
    services_running || break
    if hub_get /api/v1/components 2>/dev/null |
        python3 -c 'import json, sys; sys.exit(not any(c["id"] == sys.argv[1] for c in json.load(sys.stdin)["components"]))' \
            "$COMPONENT_ID" 2>/dev/null &&
        hub_get /api/v1/cap-workspace/manifest >/dev/null 2>&1; then
        ready=true
        break
    fi
    sleep 1
done
if [[ $ready != true ]]; then
    echo 'Thin-stack smoke check failed. See the carrier and bridge logs above.' >&2
    exit 1
fi
echo 'Thin-stack smoke check passed for components and workspace manifest. Press Ctrl-C to stop.'

while services_running; do sleep 1; done
echo 'A thin-stack service stopped.' >&2
exit 1
