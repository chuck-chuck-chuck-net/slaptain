#!/usr/bin/env bash
# freeze-watch.sh — catch a slapd that accepts connections and answers nothing.
#
# ADR-030 describes the state: slapd keeps its listener, a TCP probe passes,
# and no LDAP operation completes. It has been seen right after the ADR-036
# authorship-gate e2e spec, on the read-write pod that spec had cut off, and it
# lasts minutes. By the time anyone looks, a later spec has usually replaced
# the pod. This script watches every read-write pod of one cluster while a run
# is going, and on the first confirmed freeze captures what can only be read
# from the live process, before anything replaces it.
#
# Usage:
#   tests/freeze-watch.sh <context> [--namespace NS] [--cluster NAME]
#                         [--out DIR] [--minutes N]
#
# Probe: the readiness probe's own command (ldapwhoami -x on localhost, ADR-030)
# run in the slapd container under `timeout`. A probe that TIMES OUT twice, 5 s
# apart, on a Running pod is a freeze; a refused connection is a pod starting
# and is ignored.
#
# Capture, per frozen pod, into <out>/<pod>-<UTC timestamp>/:
#   pod.yaml, events.txt, slapd.log, exporter.log, operator.log
#   threads.txt   per thread: name, state, wchan and kernel stack
#                 (/proc/1/task/*), then 5 s of strace -f on slapd
#   gdb.txt       info threads + thread apply all bt (needs gdb in the toolkit)
#   core.gz       gcore of slapd (sent as base64 and decoded here). Symbolise it offline against the -debug
#                 image of the same tag (docs/DEBUG-IMAGES.md).
# The process reads go through `slctl debug`, which adds an ephemeral toolkit
# container with SYS_PTRACE in a privileged namespace; it stays on the pod
# until the pod is recreated. Each pod is captured once.
set -euo pipefail

usage() { sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'; exit "${1:-0}"; }

[[ $# -ge 1 ]] || usage 1
case "$1" in -h|--help) usage 0 ;; -*) echo "the first argument is the kube context" >&2; usage 1 ;; esac
CTX="$1"; shift
NS="slaptain-testing"; CLUSTER="slapd"; OUT="freeze-captures"; MINUTES=120
while [[ $# -gt 0 ]]; do
    case "$1" in
        --namespace) NS="$2"; shift 2 ;;
        --cluster)   CLUSTER="$2"; shift 2 ;;
        --out)       OUT="$2"; shift 2 ;;
        --minutes)   MINUTES="$2"; shift 2 ;;
        -h|--help)   usage 0 ;;
        *)           echo "unknown argument: $1" >&2; usage 1 ;;
    esac
done
command -v slctl >/dev/null || { echo "slctl not on PATH (make install-slctl)" >&2; exit 1; }
kubectl config get-contexts "$CTX" >/dev/null 2>&1 || { echo "no kube context $CTX" >&2; exit 1; }
mkdir -p "$OUT"
k() { kubectl --context "$CTX" -n "$NS" "$@"; }
log() { echo "$(date -u +%H:%M:%S) $*"; }

# probe <pod>: 0 answered, 124 timed out, anything else not a freeze.
probe() {
    timeout 8 kubectl --context "$CTX" -n "$NS" exec "$1" -c slapd -- \
        /usr/bin/ldapwhoami -x -H ldap://localhost:1024 >/dev/null 2>&1
}

capture() {
    local pod="$1" dir
    dir="$OUT/$pod-$(date -u +%Y%m%dT%H%M%SZ)"
    mkdir -p "$dir"
    log "FREEZE on $pod — capturing into $dir"
    k get pod "$pod" -o yaml >"$dir/pod.yaml" 2>&1 || true
    k get events --field-selector "involvedObject.name=$pod" --sort-by=.lastTimestamp >"$dir/events.txt" 2>&1 || true
    k logs "$pod" -c slapd --tail=5000 >"$dir/slapd.log" 2>&1 || true
    k logs "$pod" -c exporter --tail=500 >"$dir/exporter.log" 2>&1 || true
    kubectl --context "$CTX" -n slaptain-system logs deploy/slaptain --since=20m >"$dir/operator.log" 2>&1 || true

    local ord="${pod##*-}"
    local dbg=(slctl debug "$CLUSTER" --context "$CTX" -n "$NS" --pod "$ord" --)
    "${dbg[@]}" bash -c '
        for t in /proc/1/task/*; do
            echo "== task ${t##*/} $(cat $t/comm) state=$(cut -d" " -f3 $t/stat) wchan=$(cat $t/wchan 2>/dev/null)"
            cat $t/stack 2>/dev/null
        done
        echo "== strace (5 s)"
        timeout 5 strace -f -tt -p 1 2>&1 | head -3000
        if command -v gdb >/dev/null; then
            echo "== gdb"
            gdb -p 1 -batch -ex "info threads" -ex "thread apply all bt" 2>&1
        else
            echo "== gdb: not in this toolkit image"
        fi
    ' </dev/null >"$dir/threads.txt" 2>&1 || true
    awk '/^== gdb/{f=1} f' "$dir/threads.txt" >"$dir/gdb.txt"
    # Container output reaches us through its log, which is line-oriented text
    # and does not carry a binary intact: the core travels as base64.
    "${dbg[@]}" bash -c '
        command -v gcore >/dev/null || exit 3
        gcore -o /tmp/slapd-core 1 >/dev/null 2>&1 && gzip /tmp/slapd-core.1 && base64 -w 76 /tmp/slapd-core.1.gz
    ' </dev/null 2>"$dir/core.err" | base64 -d >"$dir/core.gz" 2>>"$dir/core.err" || true
    [[ -s "$dir/core.gz" ]] || rm -f "$dir/core.gz"
    log "captured $pod: $(ls "$dir" | tr '\n' ' ')"
}

declare -A captured=()
deadline=$(( $(date +%s) + MINUTES * 60 ))
log "watching the read-write pods of $CLUSTER in $CTX/$NS for $MINUTES min"
while [[ $(date +%s) -lt $deadline ]]; do
    for pod in $(k get pods -o jsonpath='{range .items[?(@.status.phase=="Running")]}{.metadata.name}{"\n"}{end}' \
                 | grep -E "^${CLUSTER}-[0-9]+$" || true); do
        [[ -n "${captured[$pod]:-}" ]] && continue
        rc=0; probe "$pod" || rc=$?
        [[ $rc -eq 124 ]] || continue
        sleep 5
        rc=0; probe "$pod" || rc=$?
        if [[ $rc -eq 124 ]]; then
            captured[$pod]=1
            capture "$pod"
        fi
    done
    sleep 5
done
log "done; captures in $OUT"
