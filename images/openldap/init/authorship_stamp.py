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

The stamp is read back. A pod that could not be stamped fails here rather than
starting writable: unlike the session-log step, which may refuse and still boot, an
unstamped empty database is the defect this exists to prevent.
"""

import os
import subprocess
import sys

import offline_config as sc


LMDB_FILE = "data.mdb"


def has_data(directory):
    """Whether an LMDB environment exists in directory."""
    return os.path.isfile(os.path.join(directory, LMDB_FILE))


def _clean(path):
    return os.path.normpath(path.rstrip("/")) if path else path


def plan_stamps(entries, data_root, data_dirs, data_present):
    """The modifications that stamp every listed database with no data. Pure.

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
        if (entry.first("olcReadOnly") or "").upper() == "TRUE":
            continue
        mods.append(sc.Modification(entry.dn, "olcReadOnly", "TRUE"))
    return mods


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
        print("Authorship stamp: %s has no data on this volume; born read-only "
              "until the operator releases it (ADR-036)" % mod.dn)
    try:
        sc.slapmodify(config_dir, sc.render_modify_ldif(mods))
    except subprocess.CalledProcessError as exc:
        print("ERROR: slapmodify exited %d — the stamp was not written" % exc.returncode)
        return 1

    left = plan_from_disk(config_dir, data_root, data_dirs)
    if left:
        print("ERROR: authorship stamp did not take: %s" % left)
        return 1
    print("Authorship stamp: %d database(s) stamped read-only" % len(mods))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
