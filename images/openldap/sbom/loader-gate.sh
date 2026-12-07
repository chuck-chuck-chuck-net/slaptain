#!/bin/sh
# loader-gate.sh ROOT
#
# ADR-054: the staging step leaves the base's libraries to the base, so slapd,
# linked in the build stage, runs against the base's copies — the same upstream
# version and soname, possibly another Debian stable revision. Prove that every
# library the image's own programs and modules need resolves inside ROOT (a
# copy of the runtime stage) by ROOT's own loader: chroot, so nothing of the
# stage running this check can answer for a library the image lacks. The
# loader reports a missing soname and a missing symbol version alike as
# "not found".
#
# Needs root (chroot) and a shell; runs in the gate stage, not in the image.
set -eu

root=$1
ld=$(cd "$root" && ls usr/lib/*/ld-linux*.so.[0-9] | head -n 1)
[ -n "$ld" ] || { echo "loader gate: no dynamic loader in $root" >&2; exit 1; }

# The programs and the slapd modules. Not the SASL plugins: Cyrus SASL loads
# every plugin it finds and skips one that does not load, and libsasldb.so has
# never had its libdb here.
objs=$(cd "$root" && ls usr/sbin/* usr/bin/* usr/lib/ldap/*.so)
fail=0 n=0
for o in $objs; do
    n=$((n + 1))
    out=$(chroot "$root" "/$ld" --list "/$o" 2>&1) || {
        echo "loader gate: /$o does not load:" >&2; echo "$out" >&2; fail=1; continue; }
    case "$out" in *"not found"*)
        echo "loader gate: /$o needs what the image does not have:" >&2
        echo "$out" | grep 'not found' >&2; fail=1 ;;
    esac
done
[ "$fail" = 0 ]
echo "loader gate: OK ($n objects resolve inside the image, loader /$ld)"
