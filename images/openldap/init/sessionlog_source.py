#!/usr/bin/python3
"""Give every delta-syncrepl data database its journal as session log (ADR-056).

slapd cannot set `olcSpSessionlogSource` on a running server: the online path
of its configuration handler frees the value and then stores the freed pointer.
Read from `slapd.d` at startup it is fine. So the init container sets it here,
offline, at every pod start, before slapd runs.

The value is derived from the pod's own configuration and from nothing else:
for every data database carrying an accesslog overlay, its syncprov overlay's
`olcSpSessionlogSource` must name the database in that accesslog overlay's
`olcAccessLogDB`, and no in-memory `olcSpSessionlog` may stand beside it. Where
that is not so, both are put right in ONE `slapmodify` record, so the entry
file on disk is never one carrying both or neither.

A database without an accesslog overlay (plain syncrepl, a read-only pod, the
journal database itself) is not touched.

Refuse on doubt: a source naming a database that is not configured makes
`syncprov_db_open` fail, and the pod with it. So a database whose overlays are
not exactly one accesslog overlay naming a configured database and exactly one
syncprov overlay is reported and left as it is, and the pod starts with the
configuration it had. A write that was made and does not read back fails the
pod.

Usage: sessionlog_source.py <slapd.d>
"""

import subprocess
import sys

import offline_config as oc


SOURCE = "olcSpSessionlogSource"
IN_MEMORY = "olcSpSessionlog"


def _overlays(db_entry, entries, kind):
    """The direct overlay children of a database entry of one kind.

    Read from the dump: the `{N}` ordering prefix slapd assigns depends on the
    order the overlays were added, so the DN is never reconstructed.
    """
    suffix = "," + db_entry.dn
    found = []
    for e in entries:
        if not e.dn.endswith(suffix) or "," in e.dn[: -len(suffix)]:
            continue
        overlay = e.first("olcOverlay")
        if overlay is not None and oc.strip_index(overlay) == kind:
            found.append(e)
    return found


def plan(entries):
    """(modifications, refusals) for a parsed `slapcat -n 0` dump. Pure."""
    suffixes = {oc.normalize_dn(e.first("olcSuffix"))
                for e in entries
                if e.has_class("olcMdbConfig") and e.first("olcSuffix") is not None}
    mods = []
    refusals = []
    for db in entries:
        if not db.has_class("olcMdbConfig"):
            continue
        logs = _overlays(db, entries, "accesslog")
        if not logs:
            continue
        what = db.first("olcSuffix") or db.dn
        if len(logs) != 1:
            refusals.append("%s carries %d accesslog overlays, not 1" % (what, len(logs)))
            continue
        logdb = logs[0].first("olcAccessLogDB")
        if logdb is None:
            refusals.append("%s: its accesslog overlay has no olcAccessLogDB" % what)
            continue
        if oc.normalize_dn(logdb) not in suffixes:
            refusals.append("%s: its journal %s is not a configured database" % (what, logdb))
            continue
        provs = _overlays(db, entries, "syncprov")
        if len(provs) != 1:
            refusals.append("%s carries %d syncprov overlays, not 1" % (what, len(provs)))
            continue
        prov = provs[0]
        current = prov.values(SOURCE)
        in_memory = prov.values(IN_MEMORY)
        if (len(current) == 1 and oc.normalize_dn(current[0]) == oc.normalize_dn(logdb)
                and not in_memory):
            continue
        mods.append(oc.Modification(prov.dn, SOURCE, logdb,
                                    delete_also=(IN_MEMORY,) if in_memory else ()))
    return mods, refusals


def plan_from_disk(config_dir):
    return plan(oc.parse_ldif(oc.slapcat_config(config_dir)))


def main(argv):
    if len(argv) != 2:
        print("usage: sessionlog_source.py <slapd.d>")
        return 2
    config_dir = argv[1]

    mods, refusals = plan_from_disk(config_dir)
    for refusal in refusals:
        print("Session log: REFUSED, left as it is: %s" % refusal)
    if not mods:
        print("Session log: every journal-backed database already sources it")
        return 0
    for mod in mods:
        print("Session log: %s" % mod)
    try:
        oc.slapmodify(config_dir, oc.render_modify_ldif(mods))
    except subprocess.CalledProcessError as exc:
        print("ERROR: slapmodify exited %d; the session log source was not written"
              % exc.returncode)
        return 1

    left, _ = plan_from_disk(config_dir)
    if left:
        print("ERROR: the session log source did not take: %s" % left)
        return 1
    print("Session log: set on %d database(s)" % len(mods))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
