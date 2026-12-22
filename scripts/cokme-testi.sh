#!/usr/bin/env bash
# File: scripts/cokme-testi.sh
# Author: TASK-4
# Purpose: Runs the two crash scenarios of the assignment (odev/ODEV-METNI.md,
#   section 7) on a private local cluster and prints GECTI (passed) or KALDI
#   (failed) for each.
#     T2  load the records, kill -9 one node, then every GET must return the
#         stored text and 20 fixed ASK queries must return the same results
#         as before the kill.
#     T3  kill -9 a random node while ADDs are still running, start it again,
#         then every id whose ADD answered OK must be readable.
#   The cluster is started by this script without Docker: 1 coordinator and
#   the nodes as plain processes with the fake embedder. It uses its own
#   ports (7200, 7201, 7211...) and its own folder (veri/cokme-testi), so a
#   cluster started with scripts/yerel-kume.sh is neither disturbed nor
#   needed. The folder is deleted and recreated for every scenario. It
#   talks to the coordinator through bash's /dev/tcp, so it needs no nc.
#   The placement (basit or shard) and the copy count come from kume.conf;
#   the environment overrides them, for example:
#       YERLESIM=shard KOPYA=2 bash scripts/cokme-testi.sh 5 32 10000 60 disk
#   Exit status: 0 both passed, 1 at least one KALDI, 2 the test could not run.
set -euo pipefail
cd "$(dirname "$0")/.."

usage() {
    echo "cokme-testi.sh [nodes = 5] [text-len = 32] [freq = 10000] [time = 60] [location = memory]"
    echo "    nodes:    number of storage nodes to start (default 5, at least 2)"
    echo "    text-len: length in characters of each stored text (default 32, at least 16)"
    echo "    freq:     how many records are added and read back with GET (default 10000, at least 20)"
    echo "    time:     time limit in seconds for each step: a load, a read-back,"
    echo "              a node being marked CANLI or OLU (default 60)"
    echo "    location: where the nodes keep the records, memory or disk (default memory)"
    return 1
}

if [[ ${1:-} == -h || ${1:-} == --help ]]; then
    usage || exit 0
fi

node_count=${1:-5}
text_length=${2:-32}
record_count=${3:-10000}
time_limit=${4:-60}
location=${5:-memory}

for number_argument in "$node_count" "$text_length" "$record_count" "$time_limit"; do
    [[ $number_argument =~ ^[0-9]+$ ]] || { usage || exit 2; }
done
case $location in
memory) store=bellek ;;
disk) store=disk ;;
*) usage || exit 2 ;;
esac
if ((node_count < 2 || text_length < 16 || record_count < 20 || time_limit < 1 || $# > 5)); then
    usage || exit 2
fi

client_address=127.0.0.1
client_port=7200
cluster_port=7201
node_base_port=7210
work_directory=veri/cokme-testi
ask_query_count=20
ask_result_count=10
first_record_id=1
failed_scenarios=0

# Stops with exit status 2: the test itself could not run.
abort_test() {
    echo "cokme-testi: $*" >&2
    exit 2
}

# Prints the result line of one scenario: label, GECTI or KALDI, and a reason.
report() {
    local scenario_label=$1 verdict=$2 detail=${3:-}
    [[ $verdict == GECTI ]] || failed_scenarios=$((failed_scenarios + 1))
    if [[ -n $detail ]]; then
        echo "$scenario_label: $verdict  ($detail)"
    else
        echo "$scenario_label: $verdict"
    fi
}

# Sends the commands of a file one at a time over one connection, waiting
# for each reply before sending the next, and appends every reply to the
# replies file as it arrives. Waiting matters: the coordinator holds replies
# back while more commands are already queued, so an OK would otherwise
# reach this script long after the ADD was done. An ADD or GET has one
# reply line; an ASK has a "RESULTS <n> ..." line followed by <n> lines.
# Returns 1 when the connection fails or the time limit ends first; the
# replies received until then are kept.
send_file() {
    local commands_file=$1 replies_file=$2 deadline=$((SECONDS + time_limit))
    local connection command_line reply_line result_lines
    : >"$replies_file"
    { exec {connection}<>"/dev/tcp/$client_address/$client_port"; } 2>/dev/null || return 1
    while IFS= read -r command_line; do
        ((SECONDS < deadline)) || break
        printf '%s\n' "$command_line" >&"$connection"
        IFS= read -r -t $((deadline - SECONDS + 1)) reply_line <&"$connection" || break
        printf '%s\n' "$reply_line" >>"$replies_file"
        [[ $reply_line == RESULTS\ * ]] || continue
        result_lines=${reply_line#RESULTS }
        result_lines=${result_lines%% *}
        while ((result_lines > 0)); do
            IFS= read -r -t $((deadline - SECONDS + 1)) reply_line <&"$connection" || break 2
            printf '%s\n' "$reply_line" >>"$replies_file"
            result_lines=$((result_lines - 1))
        done
    done <"$commands_file"
    exec {connection}>&-
    [[ $(grep -c -v '^[0-9]' "$replies_file" || true) -eq $(wc -l <"$commands_file") ]]
}

# Prints the reply to STATS: one line per node, then the TOPLAM line. Prints
# nothing when nobody listens on the client port.
cluster_stats() {
    local connection reply_line
    { exec {connection}<>"/dev/tcp/$client_address/$client_port"; } 2>/dev/null || return 0
    printf 'STATS\n' >&"$connection"
    while IFS= read -r -t 5 reply_line <&"$connection"; do
        printf '%s\n' "$reply_line"
        [[ $reply_line == TOPLAM\ * ]] && break
    done
    exec {connection}>&-
}

# Waits until exactly <count> nodes are in <state> (CANLI or OLU).
wait_for_nodes() {
    local wanted_state=$1 wanted_count=$2 deadline=$((SECONDS + time_limit)) current_count
    while ((SECONDS < deadline)); do
        current_count=$(cluster_stats | grep -c " $wanted_state " || true)
        [[ $current_count -eq $wanted_count ]] && return 0
        sleep 0.2
    done
    return 1
}

start_node() {
    local node_number=$1
    dugum -ad "dugum-$node_number" -koordinator "$client_address:$cluster_port" \
        -dinle "$client_address:$((node_base_port + node_number))" \
        -veri "$work_directory/dugum-$node_number" -depo "$store" \
        >>"$work_directory/dugum-$node_number.log" 2>&1 &
    echo $! >"$work_directory/dugum-$node_number.pid"
    disown
}

kill_node() {
    kill -9 "$(cat "$work_directory/dugum-$1.pid")"
}

stop_cluster() {
    local pid_file
    for pid_file in "$work_directory"/*.pid; do
        [[ -f $pid_file ]] || continue
        kill -9 "$(cat "$pid_file")" 2>/dev/null || true
        rm -f "$pid_file"
    done
}

# Starts a fresh cluster with empty data and waits until every node joined.
start_cluster() {
    local node_number
    stop_cluster
    rm -rf "$work_directory"
    mkdir -p "$work_directory"
    [[ -z $(cluster_stats) ]] || abort_test "port $client_port is already in use"
    VERI=$work_directory/koordinator EMBEDDER=sahte-embedder URETICI='' \
        koordinator -conf kume.conf -istemci "$client_address:$client_port" -kume "$client_address:$cluster_port" \
        >"$work_directory/koordinator.log" 2>&1 &
    echo $! >"$work_directory/koordinator.pid"
    disown
    for node_number in $(seq 1 "$node_count"); do
        start_node "$node_number"
    done
    wait_for_nodes CANLI "$node_count" ||
        abort_test "the cluster did not start within $time_limit s; see $work_directory/*.log"
}

# Writes three files with one line per record: the ADD command, the GET
# command, and the reply the GET must give. The text of a record is its id
# followed by letters, exactly text-len characters, with no spaces.
generate_records() {
    awk -v first="$first_record_id" -v count="$record_count" -v length_wanted="$text_length" \
        -v add_file="$work_directory/add.txt" -v get_file="$work_directory/get.txt" \
        -v expected_file="$work_directory/expected.txt" -v id_file="$work_directory/ids.txt" '
        BEGIN {
            letters = "abcdefghijklmnopqrstuvwxyz"
            for (record = 0; record < count; record++) {
                id = first + record
                text = "kayit-" id "-"
                while (length(text) < length_wanted)
                    text = text substr(letters, (length(text) + id) % 26 + 1, 1)
                text = substr(text, 1, length_wanted)
                print "ADD " id " " text > add_file
                print "GET " id > get_file
                print "TEXT " text > expected_file
                print id > id_file
            }
        }'
}

# Compares the GET replies with the expected ones, line by line. Prints the
# number of wrong or missing replies followed by up to 10 of their ids.
compare_replies() {
    awk -v expected_file="$1" -v replies_file="$2" -v id_file="$3" '
        BEGIN {
            while ((getline id < id_file) > 0) {
                getline wanted < expected_file
                if ((getline received < replies_file) <= 0)
                    received = ""
                if (received != wanted) {
                    wrong++
                    if (wrong <= 10)
                        ids = ids " " id
                }
            }
            print wrong + 0 ids
        }'
}

# Sends the 20 fixed ASK queries and saves the result lines. The header of
# each answer is reduced to its result count, because the number of nodes
# that answered changes when a node is dead.
ask_fixed_queries() {
    local results_file=$1
    awk -v count="$ask_query_count" -v results="$ask_result_count" -v total="$record_count" '
        { text[NR] = substr($0, 6) }
        END { for (query = 0; query < count; query++) print "ASK " results " " text[int(query * total / count) + 1] }
    ' "$work_directory/expected.txt" >"$work_directory/ask.txt"
    send_file "$work_directory/ask.txt" "$results_file.full" || return 1
    sed -E 's/^(RESULTS [0-9]+) .*/\1/' "$results_file.full" >"$results_file"
}

random_below() {
    echo $(((RANDOM * 32768 + RANDOM) % $1))
}

run_t2() {
    local scenario_label="T2 (kill -9 one node, $record_count GET + $ask_query_count ASK)"
    local ok_count victim comparison wrong_count
    start_cluster
    generate_records
    send_file "$work_directory/add.txt" "$work_directory/add-replies.txt" || {
        report "$scenario_label" KALDI "loading did not finish within $time_limit s"
        return
    }
    ok_count=$(grep -c '^OK$' "$work_directory/add-replies.txt" || true)
    if [[ $ok_count -ne $record_count ]]; then
        report "$scenario_label" KALDI "only $ok_count of $record_count ADDs answered OK; first other reply: $(grep -v -m1 '^OK$' "$work_directory/add-replies.txt" || echo none)"
        return
    fi
    ask_fixed_queries "$work_directory/ask-before.txt" || {
        report "$scenario_label" KALDI "ASK before the kill did not finish within $time_limit s"
        return
    }
    victim=$(($(random_below "$node_count") + 1))
    kill_node "$victim"
    wait_for_nodes OLU 1 || {
        report "$scenario_label" KALDI "dugum-$victim was not marked OLU within $time_limit s"
        return
    }
    send_file "$work_directory/get.txt" "$work_directory/get-replies.txt" || true
    comparison=$(compare_replies "$work_directory/expected.txt" "$work_directory/get-replies.txt" "$work_directory/ids.txt")
    wrong_count=${comparison%% *}
    if [[ $wrong_count -ne 0 ]]; then
        report "$scenario_label" KALDI "$wrong_count of $record_count ids not readable after killing dugum-$victim:${comparison#"$wrong_count"}"
        return
    fi
    ask_fixed_queries "$work_directory/ask-after.txt" || true
    if ! cmp -s "$work_directory/ask-before.txt" "$work_directory/ask-after.txt"; then
        report "$scenario_label" KALDI "ASK results changed after killing dugum-$victim; compare $work_directory/ask-before.txt and ask-after.txt"
        return
    fi
    report "$scenario_label" GECTI
}

run_t3() {
    local scenario_label="T3 (kill -9 under ADD load, then restart)"
    local load_pid kill_after replies_so_far victim deadline ok_count comparison wrong_count
    start_cluster
    generate_records
    : >"$work_directory/add-replies.txt"
    send_file "$work_directory/add.txt" "$work_directory/add-replies.txt" &
    load_pid=$!
    kill_after=$((record_count / 5 + $(random_below $((record_count * 3 / 5 + 1)))))
    deadline=$((SECONDS + time_limit))
    while kill -0 "$load_pid" 2>/dev/null && ((SECONDS < deadline)); do
        replies_so_far=$(wc -l <"$work_directory/add-replies.txt")
        ((replies_so_far >= kill_after)) && break
        sleep 0.05
    done
    victim=$(($(random_below "$node_count") + 1))
    kill_node "$victim"
    wait_for_nodes OLU 1 || true
    start_node "$victim"
    wait "$load_pid" || true
    wait_for_nodes CANLI "$node_count" || {
        report "$scenario_label" KALDI "dugum-$victim did not come back as CANLI within $time_limit s"
        return
    }
    paste -d '\t' "$work_directory/add-replies.txt" "$work_directory/ids.txt" "$work_directory/get.txt" "$work_directory/expected.txt" |
        awk -F '\t' -v ids="$work_directory/ok-ids.txt" -v gets="$work_directory/ok-get.txt" -v expected="$work_directory/ok-expected.txt" '
            BEGIN { printf "" > ids; printf "" > gets; printf "" > expected }
            $1 == "OK" { print $2 > ids; print $3 > gets; print $4 > expected }'
    ok_count=$(wc -l <"$work_directory/ok-ids.txt")
    if [[ $ok_count -eq 0 ]]; then
        report "$scenario_label" KALDI "no ADD answered OK, so nothing could be checked"
        return
    fi
    send_file "$work_directory/ok-get.txt" "$work_directory/ok-get-replies.txt" || true
    comparison=$(compare_replies "$work_directory/ok-expected.txt" "$work_directory/ok-get-replies.txt" "$work_directory/ok-ids.txt")
    wrong_count=${comparison%% *}
    if [[ $wrong_count -ne 0 ]]; then
        report "$scenario_label" KALDI "$wrong_count of the $ok_count ids that got OK are not readable after dugum-$victim was killed at ADD $kill_after:${comparison#"$wrong_count"}"
        return
    fi
    report "$scenario_label" GECTI "$ok_count of $record_count ADDs got OK, dugum-$victim killed at ADD $kill_after"
}

go build -o bin/ ./cmd/... || abort_test "go build failed"
export PATH=$PWD/bin:$PATH
trap stop_cluster EXIT

run_t2
run_t3
[[ $failed_scenarios -eq 0 ]]
