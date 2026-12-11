#!/bin/bash
# A multi-provider node stopped while it refills an empty database restarts
# with a contextCSN that slapd generated, ahead of everything it holds.
#
# Three multi-provider nodes A, B, C (serverIDs 1, 2, 3), delta-syncrepl, one
# replication identity cn=repl,cn=auth that is NOT a rootDN, so ACLs apply to
# it. B authors most of the entries. Then B loses its data and its journal
# (configuration kept, data database "readonly on"), refills from A and C, and
# is stopped once it holds KILL_AT entries. Only supported operations: write
# entries, stop a node, delete a node's database directories, start a node.
#
# On restart syncprov_db_open (syncprov.c:4106-4146) finds a suffix entry and
# no contextCSN, and generates one under B's serverID at the current time.
# B's cookie now claims serverID 2 up to the restart, so every provider
# suppresses the serverID 2 entries B has not received (syncprov.c:3043).
# When the journal has no checkpoint, its contextCSN is generated the same way;
# a peer's delta consumer falls back to a full refresh of B's half-filled data
# database and syncrepl_del_nonpresent deletes every serverID 2 entry B did not
# list (nonpresent_callback, syncrepl.c:6236, bounded per serverID by B's
# cookie at :6285-6291). The deletes replicate.
#
# Environment:
#   ARM=base     as configured above
#   ARM=acl      base, and while B's data database is readonly its ACL denies
#                the replication identity (the journal keeps its grant)
#   ARM=marker   acl, and a refill interrupted while readonly is discarded at
#                restart: data and journal are wiped before slapd starts
#   SIG=TERM|KILL        how B is stopped mid-refill (default TERM)
#   LOGCKP="1 1"         syncprov-checkpoint on the journal; LOGCKP="" = none
#   N=10000 KILL_AT=2000 entries authored by B; stop B once it holds KILL_AT
#   KILL_AT_WAIT=180     seconds to wait for KILL_AT before stopping B anyway
#   LOGDIR=<dir>         copy the three slapd logs there at the end (optional)
#   IMAGE=<image>        container image (default below), see README.md
set -u

# ── container plumbing ──────────────────────────────────────────────────────
# Without this block the script runs on any host with OpenLDAP 2.7 installed
# (set SCHEMA, MODPATH and SRV to match).
IMAGE=${IMAGE:-localhost/repro/slapd-plain-upstream:2.7.2}
if [ -z "${REPRO_IN_CONTAINER:-}" ] && [ -z "${REPRO_ON_HOST:-}" ]; then
  here=$(cd "$(dirname "$0")" && pwd)
  logmount=()
  if [ -n "${LOGDIR:-}" ]; then
    mkdir -p "$LOGDIR"; logmount=(-v "$(cd "$LOGDIR" && pwd)":/logs:Z)
  fi
  exec podman run --rm -e REPRO_IN_CONTAINER=1 \
    -e ARM="${ARM:-base}" -e SIG="${SIG:-TERM}" -e LOGCKP="${LOGCKP-1 1}" \
    -e N="${N:-10000}" -e KILL_AT="${KILL_AT:-2000}" -e KILL_AT_WAIT="${KILL_AT_WAIT:-180}" \
    ${LOGDIR:+-e LOGDIR=/logs} "${logmount[@]}" \
    -v "$here":/h:ro,Z "$IMAGE" bash /h/repro.sh
fi
# ────────────────────────────────────────────────────────────────────────────

ARM=${ARM:-base}; SIG=${SIG:-TERM}; LOGCKP=${LOGCKP-1 1}
N=${N:-10000}; KILL_AT=${KILL_AT:-2000}; KILL_AT_WAIT=${KILL_AT_WAIT:-180}
SCHEMA=${SCHEMA:-/etc/ldap/schema}; MODPATH=${MODPATH:-/usr/lib/ldap}
SRV=${SRV:-/srv/exp}
SUFFIX="dc=example,dc=org"; LOG="cn=accesslog"; PW=secret; DBG=${DBG:-16384}
REPL="cn=repl,cn=auth"
declare -A PORT=([A]=9001 [B]=9002 [C]=9003) SID=([A]=1 [B]=2 [C]=3)
TOTAL=$((N + 1002))   # suffix + N by B + 500 by A + 500 by C + the witness

case $ARM in base|acl|marker) ;; *) echo "ARM must be base, acl or marker" >&2; exit 2;; esac
case $SIG in TERM|KILL) ;; *) echo "SIG must be TERM or KILL" >&2; exit 2;; esac

say() { printf '\n\033[1m=== %s\033[0m\n' "$*"; }
ts()  { date -u +%H:%M:%S.%N | cut -c1-12; }

data_acl() {   # $1 readonly|writable
  if [ "$ARM" != base ] && [ "$1" = readonly ]; then
    echo "access to * by dn.exact=\"$REPL\" none by * none"
  else
    echo "access to * by dn.exact=\"$REPL\" read by * none"
  fi
}

write_conf() { # $1 node  $2 readonly|writable
  local n=$1 d=$SRV/$1 ro=off stanzas="" p
  [ "$2" = readonly ] && ro=on
  for p in A B C; do
    [ "$p" = "$n" ] && continue
    stanzas+="syncrepl rid=0${SID[$n]}${SID[$p]} provider=ldap://127.0.0.1:${PORT[$p]}
  bindmethod=simple binddn=\"$REPL\" credentials=$PW
  searchbase=\"$SUFFIX\" type=refreshAndPersist retry=\"2 +\" timeout=3
  syncdata=accesslog logbase=\"$LOG\" logfilter=\"(&(objectClass=auditWriteObject)(reqResult=0))\"
"
  done
  cat > "$d/slapd.conf" <<EOF
include $SCHEMA/core.schema
include $SCHEMA/cosine.schema
include $SCHEMA/inetorgperson.schema
pidfile  $d/slapd.pid
argsfile $d/slapd.args
modulepath $MODPATH
moduleload back_mdb
moduleload syncprov
moduleload accesslog
serverID ${SID[$n]}

# local to each node, never replicated: holds the replication identity
database  mdb
suffix    "cn=auth"
directory $d/auth
rootdn    "cn=admin,cn=auth"
rootpw    $PW
access to * by * read

# the journal
database  mdb
suffix    "$LOG"
directory $d/log
maxsize   1073741824
rootdn    "cn=admin,$LOG"
rootpw    $PW
index     entryCSN,objectClass,reqEnd,reqResult,reqStart,reqDN eq
limits dn.exact="$REPL" size=unlimited time=unlimited
access to * by dn.exact="$REPL" read by * none
overlay   syncprov
syncprov-nopresent  TRUE
syncprov-reloadhint TRUE
${LOGCKP:+syncprov-checkpoint $LOGCKP}

database  mdb
suffix    "$SUFFIX"
directory $d/data
maxsize   1073741824
rootdn    "cn=admin,$SUFFIX"
rootpw    $PW
readonly  $ro
index     objectClass,entryCSN,entryUUID eq
limits dn.exact="$REPL" size=unlimited time=unlimited
$(data_acl "$2")
$stanzas
multiprovider TRUE
overlay   syncprov
syncprov-checkpoint 100 10
syncprov-sessionlog 5000
overlay   accesslog
logdb     "$LOG"
logops    writes
logsuccess TRUE
logpurge  07+00:00 01+00:00
EOF
}

init_auth() { # $1 node
  mkdir -p "$SRV/$1/auth"
  slapadd -q -f "$SRV/$1/slapd.conf" -b "cn=auth" <<EOF
dn: cn=auth
objectClass: organizationalRole
cn: auth

dn: $REPL
objectClass: simpleSecurityObject
objectClass: organizationalRole
cn: repl
userPassword: $PW
EOF
}

start() { # $1 node
  local n=$1
  slapd -f "$SRV/$n/slapd.conf" -h "ldap://127.0.0.1:${PORT[$n]}/" -d "$DBG" >>"$SRV/$n.log" 2>&1 &
  disown
  for _ in $(seq 200); do
    ldapsearch -x -H "ldap://127.0.0.1:${PORT[$n]}" -b "" -s base >/dev/null 2>&1 && return 0; sleep 0.1
  done; echo "node $n did not come up" >&2; exit 1
}
stop() { # $1 node  $2 signal
  local pf=$SRV/$1/slapd.pid pid; [ -f "$pf" ] || return 0; pid=$(cat "$pf")
  kill -"${2:-TERM}" "$pid"
  for _ in $(seq 600); do
    kill -0 "$pid" 2>/dev/null || { rm -f "$pf"; return 0; }; sleep 0.1
  done
  echo "node $1 did not stop" >&2; exit 1
}
q() { # $1 node, rest: ldapsearch arguments, bound as the data rootDN
  local n=$1; shift
  ldapsearch -LLL -o ldif-wrap=no -x -H "ldap://127.0.0.1:${PORT[$n]}" -D "cn=admin,$SUFFIX" -w $PW "$@" 2>/dev/null
}
count()     { q "$1" -b "$SUFFIX" "(objectClass=*)" 1.1 | grep -c '^dn:'; }
count_sid() { q "$1" -b "$SUFFIX" "(objectClass=*)" entryCSN | grep -c "#00$2#"; }
ctx()       { q "$1" -b "$SUFFIX" -s base contextCSN | sed -n 's/^contextCSN: //p' | tr '\n' ' '; }
has()       { q "$1" -b "cn=$2,$SUFFIX" -s base 1.1 | grep -c '^dn:'; }
report() {
  local n
  for n in A B C; do
    printf '%s  total=%-6s sid1=%-5s sid2=%-6s sid3=%-5s witness=%s  contextCSN=%s\n' "$n" \
      "$(count $n)" "$(count_sid $n 1)" "$(count_sid $n 2)" "$(count_sid $n 3)" "$(has $n witness)" "$(ctx $n)"
  done
}
gen() { # $1 prefix  $2 count
  local i; for i in $(seq 1 "$2"); do printf 'dn: cn=%s%d,%s\nobjectClass: organizationalRole\ncn: %s%d\n\n' "$1" "$i" "$SUFFIX" "$1" "$i"; done
}
add() { # $1 node, LDIF on stdin
  ldapadd -c -x -H "ldap://127.0.0.1:${PORT[$1]}" -D "cn=admin,$SUFFIX" -w $PW >/dev/null 2>&1
}
wait_converged() { # until A, B, C report the same total three polls running, or $1 seconds
  local stable=0 last="" cur i
  for i in $(seq "${1:-120}"); do
    cur="$(count A)/$(count B)/$(count C)"
    if [ "$cur" = "$last" ]; then stable=$((stable+1)); [ $stable -ge 3 ] && break; else stable=0; fi
    last=$cur; sleep 1
  done
  echo "totals A/B/C after ${i}s: $cur   (complete: $TOTAL)"
}
since() { tail -n +"$(( $2 + 1 ))" "$SRV/$1.log"; } # $1 node  $2 line count to skip
lines() { wc -l < "$SRV/$1.log"; }

# ── setup ───────────────────────────────────────────────────────────────────
rm -rf "$SRV"; mkdir -p "$SRV"
for n in A B C; do mkdir -p "$SRV/$n/data" "$SRV/$n/log"; write_conf $n writable; init_auth $n; done
say "ARM=$ARM SIG=$SIG LOGCKP=[$LOGCKP] N=$N KILL_AT=$KILL_AT  $(slapd -VV 2>&1 | head -1)"
printf 'dn: %s\nobjectClass: dcObject\nobjectClass: organization\no: x\ndc: example\n' "$SUFFIX" \
  | slapadd -q -f "$SRV/A/slapd.conf" -b "$SUFFIX"
for n in A B C; do start $n; done
say "load: $N entries written at B, 500 at A, 500 at C, then cn=witness at B"
gen b "$N" | add B
gen a 500 | add A
gen c 500 | add C
printf 'dn: cn=witness,%s\nobjectClass: organizationalRole\ncn: witness\n' "$SUFFIX" | add B
wait_converged 180
report

# ── B loses its data and journal; configuration kept, data database readonly
say "B loses its data and journal (stopped with SIGTERM, directories emptied, data database readonly on)"
stop B TERM
rm -rf "$SRV/B/data" "$SRV/B/log"; mkdir -p "$SRV/B/data" "$SRV/B/log"
write_conf B readonly
[ "$ARM" = marker ] && touch "$SRV/B/data/.refill"
start B
say "$(ts) B refills from A and C; stop it with SIG$SIG once it holds >= $KILL_AT entries"
deadline=$((SECONDS + KILL_AT_WAIT)); c=0
while [ $SECONDS -lt $deadline ]; do c=$(count B); [ "$c" -ge "$KILL_AT" ] && break; sleep 0.05; done
if [ "$c" -ge "$TOTAL" ]; then
  echo "$(ts) B holds $c of $TOTAL entries: the refill had COMPLETED, nothing was interrupted (lower KILL_AT)"
elif [ "$c" -ge "$KILL_AT" ]; then
  echo "$(ts) B holds $c of $TOTAL entries (target $KILL_AT reached); stopping with SIG$SIG"
else
  echo "$(ts) B holds $c of $TOTAL entries: target $KILL_AT NOT reached in ${KILL_AT_WAIT}s; stopping with SIG$SIG anyway"
fi
stop B "$SIG"
echo "$(ts) B stopped"

# ── restart ─────────────────────────────────────────────────────────────────
if [ "$ARM" = marker ] && [ -f "$SRV/B/data/.refill" ] && grep -q '^readonly  on' "$SRV/B/slapd.conf"; then
  say "refill interrupted while readonly: wipe B's data and journal before slapd starts"
  rm -rf "$SRV/B/data" "$SRV/B/log"; mkdir -p "$SRV/B/data" "$SRV/B/log"; touch "$SRV/B/data/.refill"
fi
mA=$(lines A); mB=$(lines B); mC=$(lines C)
say "$(ts) B restarts"
start B
sleep 1
gen_lines=$(since B "$mB" | grep -a "generated a new ctxcsn" | sed 's/^[^ ]* [^ ]* //')
echo "${gen_lines:-B generated no contextCSN at startup}"
wait_converged 180
report

# ── B made writable: readonly off, replication read restored ────────────────
say "B made writable (readonly off, the replication identity can read its data again)"
stop B TERM; write_conf B writable; rm -f "$SRV/B/data/.refill"; start B
wait_converged 120
report

say "the peers' replication from B since B's restart"
for n in A C; do
  case $n in A) m=$mA;; C) m=$mC;; esac
  rid="rid=0${SID[$n]}2"
  log=$(since $n "$m")
  echo "-- $n ($rid, consumer of B)"
  echo "   delta-sync lost sync, switched to full refresh: $(grep -ac "$rid delta-sync lost sync" <<<"$log")"
  echo "   refresh results:"
  grep -ao "$rid SYNC RESULT err=[0-9]*" <<<"$log" | sed 's/.*err=/err=/' | sort | uniq -c | sed 's/^/     /'
  echo "   entries deleted as not present on B (syncrepl_del_nonpresent): $(grep -ac 'syncrepl_del_nonpresent: .* be_delete' <<<"$log")"
  echo "   deletes replayed from a peer's journal:                        $(grep -ac 'syncrepl_message_to_op: .* be_delete' <<<"$log")"
done

say "B refusing the peers since its restart"
since B "$mB" | grep -aE "is newer than provider" | sed 's/^[^ ]* [^ ]* conn=[0-9]* op=[0-9]* //' | sort | uniq -c | head -5

say "result"
for n in A B C; do
  t=$(count $n); w=$(has $n witness)
  if [ "$t" -eq "$TOTAL" ] && [ "$w" -eq 1 ]; then v=complete; else v="SHORT by $((TOTAL - t)), witness=$w"; fi
  printf '%s  %s/%s  %s\n' "$n" "$t" "$TOTAL" "$v"
done

for n in A B C; do stop $n TERM; done
if [ -n "${LOGDIR:-}" ]; then cp "$SRV"/*.log "$LOGDIR"/ && echo "slapd logs copied to $LOGDIR"; fi
true
