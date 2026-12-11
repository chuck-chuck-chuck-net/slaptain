#!/usr/bin/python3
"""Restart an interrupted refill from empty, offline, at pod start (ADR-036).

slapd generates a `contextCSN` at startup for a database whose suffix entry
exists and which stores none: under the pod's own serverID, at the current
time, ahead of all its content. A pod refilling into an empty database is in
that state from its first received entry until its refresh completes, so a
refill stopped there restarts claiming history it does not have, and the
gate then releases it short (amendment of 2026-12-11).

So a refill is never resumed. Every directory on the `data-dirs` list that
holds no `data.mdb` gets a marker file before slapd starts. The list comes from
the ConfigMap, not from `cn=config`, so the marker is in place even when the
database does not exist yet and the operator ADDs it later. At every start:

    marker   olcReadOnly in slapd.d      action
    present  TRUE, or no entry           wipe data and journal, keep the marker
    present  FALSE (or not set)          delete the marker
    absent   (no data.mdb)               write the marker
    absent   (data.mdb present)          nothing

One case the table leaves implicit: a marker on a released database whose
`data.mdb` is gone is kept. That copy is about to refill again (the
authorship stamp holds it later in this same start) and the marker is what
protects the refill.

The release (`olcReadOnly: FALSE`) is the commit: only a verified copy reaches
it. Wipe means `data.mdb` and `lock.mdb` in the data directory and in the
database's journal directory; the directories stay. A journal describing a
discarded copy is the same generated state, so it goes with the data.

A consumer-only cluster holds `olcReadOnly: TRUE` permanently, and the rule
would wipe it at every start. The operator says which mode the cluster is in
with the key `consumer-only` in the directory-list ConfigMap; only `false`
enables markers. `true`, or no key at all (an operator that predates it),
leaves markers alone: neither written nor honoured.

Runs before authorship_stamp.py: a wipe recreates the empty database the stamp
looks for. A wipe that did not take fails the pod: a held, marked database
that reopens is the defect this exists to prevent.

Usage: refill_marker.py <slapd.d> <data-root> <accesslog-root> <database-dirs>
"""

import collections
import os
import sys

import authorship_stamp as stamp
import offline_config as oc


MARKER = ".slaptain-refill"
LMDB_FILES = ("data.mdb", "lock.mdb")

# kind: "mark", "wipe" or "unmark". directory: the data directory. journal: the
# journal directory wiped with it, or None when there is none to find.
Action = collections.namedtuple("Action", "kind directory journal")


def _clean(path):
    return os.path.normpath(path.rstrip("/")) if path else path


def markers_enabled(text):
    """Whether the `consumer-only` file enables markers: only `false` does.

    `text` is the file's content, None when the file is absent."""
    return text is not None and text.strip() == "false"


def _journal_from_config(db, entries):
    """The directory of the database the accesslog overlay of db names, or None.

    The overlay is found in the dump, never by a reconstructed DN: its `{N}`
    prefix depends on the order the overlays were added."""
    suffix = "," + db.dn
    for e in entries:
        if not e.dn.endswith(suffix) or "," in e.dn[: -len(suffix)]:
            continue
        if oc.strip_index(e.first("olcOverlay") or "") != "accesslog":
            continue
        logdb = oc.normalize_dn(e.first("olcAccessLogDB") or "")
        for target in entries:
            if (target.has_class("olcMdbConfig")
                    and oc.normalize_dn(target.first("olcSuffix") or "") == logdb):
                return _clean(target.first("olcDbDirectory") or "") or None
    return None


def plan_refill(entries, data_root, accesslog_root, data_dirs, accesslog_dirs,
                enabled, data_present, marker_present):
    """The marker actions for one pod start. Pure.

    `data_present(directory)` and `marker_present(directory)` answer for a data
    directory; passed in so the decision can be tested without a filesystem.
    """
    if not enabled:
        return []
    root = _clean(data_root)
    by_directory = {_clean(e.first("olcDbDirectory")): e
                    for e in entries
                    if e.has_class("olcMdbConfig") and e.first("olcDbDirectory")}
    actions = []
    for name in data_dirs:
        if not name:
            continue
        directory = _clean(os.path.join(root, name))
        has_data = data_present(directory)
        if not marker_present(directory):
            if not has_data:
                actions.append(Action("mark", directory, None))
            continue
        db = by_directory.get(directory)
        if db is not None and (db.first("olcReadOnly") or "").upper() != "TRUE":
            if has_data:
                actions.append(Action("unmark", directory, None))
            continue
        if db is not None:
            journal = _journal_from_config(db, entries)
        elif name in accesslog_dirs:
            # No entry: the configuration went with the data, and the operator
            # ADDs the database later. The journal directory is keyed on the CR
            # name (ADR-019) and the data directory on spec.dataDirectory when
            # set, so the list matches by name only where the two coincide;
            # otherwise this step has no journal to find.
            journal = _clean(os.path.join(accesslog_root, name))
        else:
            journal = None
        actions.append(Action("wipe", directory, journal))
    return actions


# ── The IO around it ──────────────────────────────────────────────────────────

def marker_present(directory):
    return os.path.isfile(os.path.join(directory, MARKER))


def apply(action):
    """Carry out one action. Returns what is still wrong after it: empty when
    it took."""
    marker = os.path.join(action.directory, MARKER)
    if action.kind == "mark":
        with open(marker, "w", encoding="utf-8") as fh:
            fh.write("refilling; restarted from empty until released (ADR-036)\n")
            fh.flush()
            os.fsync(fh.fileno())
        return [] if marker_present(action.directory) else [marker]
    if action.kind == "unmark":
        os.unlink(marker)
        return [marker] if marker_present(action.directory) else []
    left = []
    for directory in filter(None, (action.directory, action.journal)):
        for name in LMDB_FILES:
            path = os.path.join(directory, name)
            if os.path.lexists(path):
                os.unlink(path)
            if os.path.lexists(path):
                left.append(path)
    return left


def _read(path):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            return fh.read()
    except FileNotFoundError:
        return None


def main(argv):
    if len(argv) != 5:
        print("usage: refill_marker.py <slapd.d> <data-root> <accesslog-root> <database-dirs>")
        return 2
    config_dir, data_root, accesslog_root, dirs_path = argv[1:]
    mode = _read(os.path.join(dirs_path, "consumer-only"))
    if not markers_enabled(mode):
        print("Refill marker: off (consumer-only is %s)"
              % ("not stated" if mode is None else repr(mode.strip())))
        return 0

    actions = plan_refill(
        oc.parse_ldif(oc.slapcat_config(config_dir)), data_root, accesslog_root,
        stamp.read_dir_list(os.path.join(dirs_path, "data-dirs")),
        stamp.read_dir_list(os.path.join(dirs_path, "accesslog-dirs")),
        True, stamp.has_data, marker_present)
    if not actions:
        print("Refill marker: nothing to do")
        return 0
    failed = False
    for action in actions:
        if action.kind == "mark":
            print("Refill marker: %s has no data; marked, a refill into it "
                  "restarts from empty until released (ADR-036)" % action.directory)
        elif action.kind == "unmark":
            print("Refill marker: %s was released; marker removed" % action.directory)
        else:
            print("Refill marker: %s is marked and still held, an interrupted "
                  "refill; wiping data and journal (%s) (ADR-036)"
                  % (action.directory, action.journal or "no journal found"))
        try:
            left = apply(action)
        except OSError as exc:
            left = [str(exc)]
        if left:
            print("ERROR: refill marker: %s did not take: %s" % (action.kind, left))
            failed = True
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
