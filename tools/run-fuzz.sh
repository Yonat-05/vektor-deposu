#!/usr/bin/env bash
# File: tools/run-fuzz.sh
# Author: TASK-4
# Purpose: Finds every Fuzz target in the module and runs each one for
#   FUZZ_TIME (default 30s). Go can fuzz only one target per command, so the
#   targets are discovered with "go test -list" and run one by one.
#   Exits non-zero on the first failure; the failing input is saved under
#   testdata/fuzz/ of that package and must be committed with the fix.
set -euo pipefail
cd "$(dirname "$0")/.."

fuzz_time=${FUZZ_TIME:-30s}
targets_run=0
for package_path in $(go list ./...); do
    for target_name in $(go test -list '^Fuzz' "$package_path" | grep '^Fuzz' || true); do
        echo "== fuzzing $package_path $target_name for $fuzz_time"
        go test -run '^$' -fuzz "^${target_name}\$" -fuzztime "$fuzz_time" "$package_path"
        targets_run=$((targets_run + 1))
    done
done
echo "fuzz targets run: $targets_run"
