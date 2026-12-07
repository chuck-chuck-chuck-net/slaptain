#!/bin/sh
# dpkg-records.sh STAGING BASE_STATUS_D PACKAGES_OUT [OURS...]
#
# ADR-054 decision 1. A runtime image assembled by copying files out of a stage
# where the .debs are installed brings the files and leaves behind the dpkg
# records that say which package each came from, and a scanner reads only the
# records: without them an SBOM lists the distroless base and no OpenLDAP. So
# every file under STAGING is resolved to its package (dpkg-query -S, in the
# stage that installed it), and that package's record is written the way
# distroless writes its own — STAGING/var/lib/dpkg/status.d/<package> with no
# Status field, plus <package>.md5sums, narrowed to the files actually staged.
#
# A file that belongs to no package fails unless it is named in OURS (absolute
# paths as the image will carry them). So does a file that belongs to a package
# the base records (BASE_STATUS_D, the base image's /var/lib/dpkg/status.d):
# the staging step leaves the base's libraries to the base, so a security update
# of the base reaches the image, and a staged copy would overwrite it with the
# build stage's revision under the base's record. The base's records are never
# touched.
#
# PACKAGES_OUT (outside STAGING, never shipped) lists every package found as
# "name version", for sbom-gate.sh to check the scan against.
set -eu

staging=$1 base=$2 out=$3
shift 3
ours=" $* "

status="$staging/var/lib/dpkg/status.d"
install -d "$status"
tmp=$(mktemp -d)

(cd "$staging" && find . ! -type d) | sed 's|^\.||' | sort > "$tmp/staged"
: > "$tmp/owners"
fail=0
while read -r f; do
    case "$ours" in *" $f "*) continue ;; esac
    owner=$(dpkg-query -S "$f" 2>/dev/null | grep -v '^diversion ' | sed -n '1s/: .*//p')
    case "$owner" in
      "") echo "dpkg records: $f belongs to no package and is not one of ours" >&2; fail=1 ;;
      *,*) echo "dpkg records: $f is claimed by more than one package ($owner)" >&2; fail=1 ;;
      *) if [ -e "$base/${owner%%:*}" ]; then
             echo "dpkg records: $f belongs to ${owner%%:*}, which the base provides — it must not be staged" >&2
             fail=1
         else
             echo "$owner" >> "$tmp/owners"
         fi ;;
    esac
done < "$tmp/staged"
[ "$fail" = 0 ]

sed 's|^/||' "$tmp/staged" > "$tmp/staged.rel"
: > "$out"
for pkg in $(sort -u "$tmp/owners"); do
    name=${pkg%%:*}
    ver=$(dpkg-query -W -f '${Version}' "$pkg")
    echo "$name $ver" >> "$out"
    dpkg-query -s "$pkg" \
        | awk '/^[^ ]/ { skip = /^(Status|Conffiles):/ } !skip' > "$status/$name"
    if [ -e "/var/lib/dpkg/info/$pkg.md5sums" ]; then
        awk 'NR == FNR { keep[$0]; next } ($2 in keep)' "$tmp/staged.rel" \
            "/var/lib/dpkg/info/$pkg.md5sums" > "$status/$name.md5sums"
    fi
    echo "dpkg records: $name $ver"
done
grep -q '^slapd ' "$out"
rm -rf "$tmp"
