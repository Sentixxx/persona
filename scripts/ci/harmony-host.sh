#!/usr/bin/env bash
# Run the HarmonyOS host suites against the same Rust helper used by the NAPI replay tests.
set -euo pipefail
source "$(dirname "$0")/common.sh"
ci_rust_toolchain
cd "$CI_ROOT/native/app-core"
ci_run 'ArkTS host replay helper' 600 cargo build --locked -p persona-core-ohos --example host_replay
target_dir="$(cd "${CARGO_TARGET_DIR:-target}" && pwd)"
ci_run 'ArkTS core host tests' 900 env PERSONA_CORE_HOST_REPLAY="$target_dir/debug/examples/host_replay" \
  node --test --test-timeout=60000 "$CI_ROOT"/harmony/tests/*.test.mjs "$CI_ROOT"/harmony/tests/core-host/*.test.mjs \
  "$CI_ROOT"/harmony/tests/domain/*.test.mjs
