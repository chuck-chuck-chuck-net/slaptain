#!/usr/bin/python3
"""Stamp a lost data volume read-only, offline, at pod start (ADR-036).

A read-write pod is gated by being born read-only: the operator creates every
data database with `olcReadOnly: TRUE` and releases it once the pod's own
history is back. That covers a pod rebuilt from nothing. It does not cover a
pod that lost only its DATA volume: its configuration volume still carries the
databases, slapd creates empty LMDB environments for them at startup, and they
are writable from the first instant — the window ADR-036 exists to close
(amendment of 2026-12-02, "A lost data volume alone bypasses decision 1").

So, before slapd starts: every database on the `data-dirs` list whose
`cn=config` entry exists and whose directory holds no `data.mdb` is given
`olcReadOnly: TRUE` with `slapmodify -n 0`, in one run. The operator then reads
TRUE and evaluates the gate exactly as for a rebuilt pod.

Only the list's databases are candidates. The node-local auth database
(`/data/_slaptain-auth`) and the accesslog databases (`/accesslog/<db>`) are on
no list and are never touched: the first is re-converged by the operator, and a
journal holds no authorship.

Where it writes `TRUE` it also writes what a held database serves (amendment
of 2026-12-11), in the same record: the hold clause first in `olcAccess`,
which refuses every node-local replication identity so that no peer takes a
full refresh from the copy that is about to be refilled, and `olcDbNoSync`
off, so the refill is on disk when the operator releases it. The operator
converges the same list while the database is held and removes both in the
modify that releases it; the clause is a constant, so the two spell it alike
without the stamp knowing which SlapdDatabase a directory belongs to.

The stamp is read back. A pod that could not be stamped fails here rather than
starting writable: unlike the session-log step, which may refuse and still boot, an
unstamped empty database is the defect this exists to prevent.
"""

import os
import subprocess
import sys

import offline_config as sc


LMDB_FILE = "data.mdb"

# The operator's authorshipHoldACL and slapdDefaultReadACL
# (operator/internal/controller/authorship_gate.go); a Go test reads these two
# lines. A list with any clause loses slapd's own default of read for everyone,
# so an empty list gets that default restated behind the clause.
HOLD_ACL = 'to * by dn.children="cn=slaptain-auth" none by * break'
DEFAULT_ACL = 'to * by * read'


class Stamp:
    """`olcReadOnly: TRUE` for one database, and with it the held olcAccess
    list (None when the list already is that) and whether olcDbNoSync must be
    turned off."""

    def __init__(self, dn, access, nosync_off):
        self.dn = dn
        self.access = access
        self.nosync_off = nosync_off

    def __repr__(self):
        return "<stamp %s: access=%r nosync_off=%r>" % (
            self.dn, self.access, self.nosync_off)


def has_data(directory):
    """Whether an LMDB environment exists in directory."""
    return os.path.isfile(os.path.join(directory, LMDB_FILE))


def _clean(path):
    return os.path.normpath(path.rstrip("/")) if path else path


def held_access(current):
    """The olcAccess list a held database carries, from what it carries now
    (prefixes stripped): the clause in front, slapd's default behind it when
    nothing else is there. A list already led by the clause is returned as is.
    The operator's heldACLs(unheldACLs(current))."""
    if current and current[0] == HOLD_ACL:
        return list(current)
    return [HOLD_ACL] + (list(current) if current else [DEFAULT_ACL])


def _access(entry):
    return [sc.strip_index(v) for v in entry.values("olcAccess")]


def _is_true(value):
    return (value or "").strip().upper() == "TRUE"


def plan_stamps(entries, data_root, data_dirs, data_present):
    """The stamps for every listed database with no data. Pure.

    `data_present(directory)` answers for the directory as olcDbDirectory names
    it; passed in so the decision can be tested without a filesystem.
    """
    root = _clean(data_root)
    listed = {_clean(os.path.join(root, d)) for d in data_dirs if d}
    mods = []
    for entry in entries:
        if not entry.has_class("olcMdbConfig"):
            continue
        directory = _clean(entry.first("olcDbDirectory") or "")
        if directory not in listed:
            continue
        if data_present(directory):
            continue
        if _is_true(entry.first("olcReadOnly")):
            continue
        current = _access(entry)
        access = held_access(current)
        mods.append(Stamp(entry.dn, None if access == current else access,
                          _is_true(entry.first("olcDbNoSync"))))
    return mods


def render_stamps(stamps):
    """One `slapmodify` record per database, every attribute inside it: a
    second record would leave a file on disk that is read-only and still
    serves a refresh, durably if the process dies between the two."""
    out = []
    for stamp in stamps:
        out.append(sc._ldif_line("dn", stamp.dn))
        out.append("changetype: modify")
        out.append("replace: olcReadOnly")
        out.append("olcReadOnly: TRUE")
        out.append("-")
        if stamp.access is not None:
            out.append("replace: olcAccess")
            for i, clause in enumerate(stamp.access):
                out.append(sc._ldif_line("olcAccess", "{%d}%s" % (i, clause)))
            out.append("-")
        if stamp.nosync_off:
            out.append("replace: olcDbNoSync")
            out.append("olcDbNoSync: FALSE")
            out.append("-")
        out.append("")
    return "\n".join(out) + "\n" if out else ""


def unverified(entries, dns):
    """The DNs among `dns` that do not read back held: TRUE, the clause first,
    olcDbNoSync not on."""
    by_dn = {e.dn: e for e in entries}
    bad = []
    for dn in dns:
        entry = by_dn.get(dn)
        if (entry is None or not _is_true(entry.first("olcReadOnly"))
                or _access(entry)[:1] != [HOLD_ACL]
                or _is_true(entry.first("olcDbNoSync"))):
            bad.append(dn)
    return bad


def read_dir_list(path):
    """One directory name per line, whitespace stripped, blanks skipped — as
    bootstrap.sh's read_dir_list reads the same file. Missing file: empty."""
    try:
        with open(path, "r", encoding="utf-8") as fh:
            lines = fh.read().split("\n")
    except FileNotFoundError:
        return []
    return ["".join(line.split()) for line in lines if line.strip()]


def plan_from_disk(config_dir, data_root, data_dirs):
    return plan_stamps(
        sc.parse_ldif(sc.slapcat_config(config_dir)), data_root, data_dirs,
        has_data)


def main(argv):
    if len(argv) != 4:
        print("usage: authorship_stamp.py <slapd.d> <data-root> <data-dirs-file>")
        return 2
    config_dir, data_root, dirs_file = argv[1:]
    data_dirs = read_dir_list(dirs_file)

    mods = plan_from_disk(config_dir, data_root, data_dirs)
    if not mods:
        print("Authorship stamp: no data database lost its data")
        return 0
    for mod in mods:
        print("Authorship stamp: %s has no data on this volume; born read-only, "
              "refusing replication identities and synced, until the operator "
              "releases it (ADR-036)" % mod.dn)
    try:
        sc.slapmodify(config_dir, render_stamps(mods))
    except subprocess.CalledProcessError as exc:
        print("ERROR: slapmodify exited %d — the stamp was not written" % exc.returncode)
        return 1

    left = unverified(sc.parse_ldif(sc.slapcat_config(config_dir)),
                      [mod.dn for mod in mods])
    if left:
        print("ERROR: authorship stamp did not take: %s" % left)
        return 1
    print("Authorship stamp: %d database(s) stamped read-only" % len(mods))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
