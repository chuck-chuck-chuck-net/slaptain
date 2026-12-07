#!/bin/sh
# sbom-gate.sh SCAN_ROOT PACKAGES
#
# ADR-054 decision 2: scan the filesystem the image ships (SCAN_ROOT, a copy of
# the runtime stage) with the scanner a deployment would use, and require slapd
# at the version this build installed — read from this stage's dpkg database —
# plus every package in PACKAGES (written by dpkg-records.sh, not derived from
# this scan) at its exact version. Without the records this scan lists the
# distroless base and nothing of OpenLDAP: an empty answer that reads exactly
# like a clean one.
#
# Needs syft on PATH (the image's is scratch with a static binary, so it is
# copied into a stage that has a shell and the dpkg database).
set -eu

root=$1 pkgs=$2
export SYFT_CHECK_FOR_APP_UPDATE=false
tmp=$(mktemp -d)

printf '{{range .artifacts}}{{.type}} {{.name}} {{.version}}\n{{end}}' > "$tmp/sbom.tmpl"
syft scan "dir:$root" -q -o template -t "$tmp/sbom.tmpl" | sort -u > "$tmp/found"
echo "sbom gate: syft lists $(grep -c '^deb ' "$tmp/found") Debian packages:"
grep '^deb ' "$tmp/found" | sed 's/^deb /  /'

want=$(dpkg-query -W -f '${Version}' slapd)
grep -qx "deb slapd ${want}" "$tmp/found" || {
    echo "sbom gate: syft does not list slapd ${want} in the runtime image" >&2
    exit 1; }

missing=0
while read -r pkg ver; do
    grep -qx "deb ${pkg} ${ver}" "$tmp/found" || {
        echo "sbom gate: syft does not list ${pkg} ${ver}" >&2; missing=1; }
done < "$pkgs"
[ "$missing" = 0 ]
echo "sbom gate: OK (slapd ${want}, and all $(wc -l < "$pkgs") staged packages)"
rm -rf "$tmp"
