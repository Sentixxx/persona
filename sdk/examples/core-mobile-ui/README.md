# Core Mobile UI Extension

A standalone, zero-intrusion Persona extension that surfaces Persona Core's **Session Tree** and **Execution Pools** directly inside the official Persona iOS, Android, and macOS native apps—without shipping a custom TestFlight build or modifying Persona Core internals.

## Why an Extension

- **Works with the official TestFlight / Store app**: Uses Persona's standard declarative UI (`contributes.ui`) slots (`nav_page` and `overview_card`), rendered natively by iOS, Android, and macOS.
- **No duplicate Web entries**: Declares `"clients": ["ios", "android", "mac"]`, so Persona Web keeps its existing React modules unchanged.
- **Decoupled from Core storage refactors**: Talks only to stable, scope-authorized Hub HTTP projections (`/api/v1/sessions/tree*`, `/api/v1/execution/pools*`, `/api/v1/execution/topology`).
- **Native handoff**: Tapping **Open Chat** or **Open Linked To-do** jumps straight into the official app's native conversation (`persona://session/<machine>/<session>`) or task (`persona://task/<id>`) view.

## Build & Install

```bash
# 1. Build the host-platform binary (example: linux-amd64)
mkdir -p bin
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/core-mobile-ui-linux-amd64 .

# 2. Pack and install onto your Persona Core Hub
personad extension pack . -o /tmp/core-mobile-ui.persona-ext.tar.gz
personad extension install /tmp/core-mobile-ui.persona-ext.tar.gz
```
