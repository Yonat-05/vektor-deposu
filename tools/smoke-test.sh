#!/usr/bin/env bash
# File: tools/smoke-test.sh
# Author: TASK-4
# Purpose: Starts a real local cluster without Docker (scripts/yerel-kume.sh:
#   1 coordinator + 3 nodes, fake embedder) and checks the basic promises:
#   all nodes join, the sample tale loads, GET/ASK/STATS answer, and a node
#   killed with SIGKILL is marked OLU. Durability under crashes is tested by
#   scripts/cokme-testi.sh, not here.
#   STORE=bellek|disk selects the node store. SMOKE_CLEAN=1 first deletes the
#   local cluster data (veri/dugum-*, veri/koordinator); CI sets it.
set -euo pipefail
cd "$(dirname "$0")/.."

store=${STORE:-bellek}
client_address=127.0.0.1
client_port=7000
tale_file=veri/ornek-masal.txt

fail() {
    echo "SMOKE FAILED: $*" >&2
    exit 1
}

send_command() {
    printf '%s\nQUIT\n' "$1" | nc -N "$client_address" "$client_port" | grep -v '^BYE$'
}

command -v nc >/dev/null || fail "nc (OpenBSD netcat, supports -N) is required"
if [[ ${SMOKE_CLEAN:-0} == 1 ]]; then
    rm -rf veri/dugum-* veri/koordinator
fi

trap 'bash scripts/yerel-kume.sh durdur >/dev/null 2>&1 || true' EXIT
bash scripts/yerel-kume.sh 3 "$store" >/dev/null

alive_nodes=0
for _ in $(seq 1 20); do
    alive_nodes=$(send_command STATS | grep -c ' CANLI ' || true)
    [[ $alive_nodes -eq 3 ]] && break
    sleep 0.5
done
[[ $alive_nodes -eq 3 ]] || fail "expected 3 CANLI nodes, got $alive_nodes"
echo "ok: 3 nodes joined"

expected_records=$(grep -c . "$tale_file")
load_output=$(bash scripts/yukle.sh "$tale_file")
grep -q "OK: $expected_records " <<<"$load_output" || fail "loading the tale: $load_output"
echo "ok: loaded $expected_records records"

first_sentence=$(grep -m1 . "$tale_file")
[[ $(send_command "GET 1") == "TEXT $first_sentence" ]] || fail "GET 1 did not return the first sentence"
echo "ok: GET 1"

ask_header=$(send_command "ASK 3 Hazine nerede saklanirdi?" | head -n1)
[[ $ask_header == "RESULTS 3 3/3" ]] || fail "ASK header was '$ask_header', expected 'RESULTS 3 3/3'"
echo "ok: ASK 3"

send_command STATS | grep -q "^TOPLAM $expected_records\$" || fail "STATS TOPLAM is not $expected_records"
echo "ok: STATS"

kill -9 "$(cat veri/log/dugum-3.pid)"
dead_nodes=0
for _ in $(seq 1 20); do
    dead_nodes=$(send_command STATS | grep -c ' OLU ' || true)
    [[ $dead_nodes -eq 1 ]] && break
    sleep 0.5
done
[[ $dead_nodes -eq 1 ]] || fail "node 3 was not marked OLU within 10 s of kill -9"
echo "ok: killed node marked OLU"
echo "SMOKE PASSED (store=$store)"
