"""Tests for the refill marker (ADR-036, amendment of 2026-12-11, decision 1).

slapd generates a `contextCSN` at startup for a database whose suffix entry
exists and which stores none, under the pod's own serverID, ahead of all its
content. A refill stopped in that window restarts claiming history it does not
have. So an interrupted refill is restarted from empty: the init container
marks every listed data directory that holds no `data.mdb`, and at the next
start wipes data and journal of a marked database that is still held. The
release (`olcReadOnly: FALSE`) is the commit that retires the marker.

The planner decides from the `slapcat -n 0` dump, the two directory lists,
the consumer-only key and what is on disk.

Run with: make test-init
"""

import os
import tempfile
import unittest

import offline_config as oc
import refill_marker as rm


def mdb(index, suffix, directory, readonly=None):
    lines = [
        "dn: olcDatabase={%d}mdb,cn=config" % index,
        "objectClass: olcDatabaseConfig",
        "objectClass: olcMdbConfig",
        "olcDatabase: {%d}mdb" % index,
        "olcSuffix: %s" % suffix,
        "olcDbDirectory: %s" % directory,
    ]
    if readonly is not None:
        lines.append("olcReadOnly: %s" % readonly)
    return "\n".join(lines) + "\n"


def accesslog_overlay(index, logdb, n=0):
    return (
        "dn: olcOverlay={%d}accesslog,olcDatabase={%d}mdb,cn=config\n"
        "objectClass: olcOverlayConfig\nobjectClass: olcAccessLogConfig\n"
        "olcOverlay: {%d}accesslog\nolcAccessLogDB: %s\n" % (n, index, n, logdb))


def config(*parts):
    head = (
        "dn: cn=config\nobjectClass: olcGlobal\n\n"
        "dn: olcDatabase={0}config,cn=config\nobjectClass: olcDatabaseConfig\n"
        "olcDatabase: {0}config\n\n"
    )
    return head + "\n".join(parts)


AUTH = mdb(1, "cn=slaptain-auth", "/data/_slaptain-auth")
LOG = mdb(2, "cn=accesslog-example-db", "/accesslog/example-db")


def data(readonly):
    """The data database at /data/example-db, journalled to LOG."""
    return mdb(3, "dc=example,dc=org", "/data/example-db", readonly) + \
        "\n" + accesslog_overlay(3, "cn=accesslog-example-db")


HELD = data("TRUE")
RELEASED = data("FALSE")
NO_ATTRIBUTE = data(None)

WIPE = ("wipe", "/data/example-db", "/accesslog/example-db")
MARK = ("mark", "/data/example-db", None)
UNMARK = ("unmark", "/data/example-db", None)


def plan(config_text, data=(), markers=(), data_dirs=("example-db",),
         accesslog_dirs=("example-db",), enabled=True):
    actions = rm.plan_refill(
        oc.parse_ldif(config_text), "/data", "/accesslog",
        list(data_dirs), list(accesslog_dirs), enabled,
        lambda d: d in data, lambda d: d in markers)
    return sorted((a.kind, a.directory, a.journal) for a in actions)


class RuleTableTest(unittest.TestCase):
    """The amendment's table, row by row."""

    def test_marker_and_held_wipes_data_and_journal(self):
        self.assertEqual(
            plan(config(AUTH, LOG, HELD), data={"/data/example-db"},
                 markers={"/data/example-db"}),
            [WIPE])

    def test_marker_and_held_without_data_still_wipes_the_journal(self):
        self.assertEqual(
            plan(config(AUTH, LOG, HELD), markers={"/data/example-db"}),
            [WIPE])

    def test_held_is_read_case_insensitively(self):
        self.assertEqual(
            plan(config(AUTH, LOG, data("true")), data={"/data/example-db"},
                 markers={"/data/example-db"}),
            [WIPE])

    def test_marker_and_no_database_entry_wipes(self):
        # Configuration lost too: the operator ADDs the database later. The
        # journal comes from the accesslog-dirs list, matched by name.
        self.assertEqual(
            plan(config(AUTH), data={"/data/example-db"},
                 markers={"/data/example-db"}),
            [WIPE])

    def test_marker_and_released_removes_the_marker(self):
        self.assertEqual(
            plan(config(AUTH, LOG, RELEASED), data={"/data/example-db"},
                 markers={"/data/example-db"}),
            [UNMARK])

    def test_an_entry_without_olcreadonly_is_released(self):
        self.assertEqual(
            plan(config(AUTH, LOG, NO_ATTRIBUTE), data={"/data/example-db"},
                 markers={"/data/example-db"}),
            [UNMARK])

    def test_no_marker_and_no_data_writes_the_marker(self):
        self.assertEqual(plan(config(AUTH)), [MARK])

    def test_no_marker_and_no_data_with_an_entry_writes_the_marker(self):
        self.assertEqual(plan(config(AUTH, LOG, HELD)), [MARK])

    def test_marker_released_but_no_data_keeps_the_marker(self):
        # A released database whose data.mdb is gone is a refill about to
        # start: the stamp holds it in this same start, and the marker must
        # survive to protect that refill.
        self.assertEqual(
            plan(config(AUTH, LOG, RELEASED), markers={"/data/example-db"}), [])


class PositiveControlsTest(unittest.TestCase):

    def test_a_released_database_is_never_wiped(self):
        for markers in (set(), {"/data/example-db"}):
            for present in (set(), {"/data/example-db"}):
                kinds = [a[0] for a in plan(config(AUTH, LOG, RELEASED),
                                            data=present, markers=markers)]
                self.assertNotIn("wipe", kinds, (markers, present))

    def test_data_without_a_marker_is_never_touched(self):
        for db in (HELD, RELEASED, NO_ATTRIBUTE):
            self.assertEqual(
                plan(config(AUTH, LOG, db), data={"/data/example-db"}), [])

    def test_disabled_never_writes_or_wipes(self):
        # consumer-only `true`, or no key at all (an operator that predates it).
        for db in (HELD, RELEASED):
            for markers in (set(), {"/data/example-db"}):
                for present in (set(), {"/data/example-db"}):
                    self.assertEqual(
                        plan(config(AUTH, LOG, db), data=present,
                             markers=markers, enabled=False), [])

    def test_unlisted_databases_are_never_candidates(self):
        # The auth database and the journals are on no data-dirs list.
        self.assertEqual(
            plan(config(AUTH, LOG, HELD), data_dirs=(),
                 markers={"/data/_slaptain-auth", "/accesslog/example-db"}),
            [])


class JournalTest(unittest.TestCase):

    def test_the_journal_comes_from_the_configuration_not_the_name(self):
        # spec.dataDirectory differs from the CR name; the journal is keyed on
        # the CR name (ADR-019) and found through olcAccessLogDB.
        db = mdb(3, "dc=example,dc=org", "/data/other-dir", "TRUE") + "\n" + \
            accesslog_overlay(3, "cn=accesslog-example-db")
        self.assertEqual(
            plan(config(AUTH, LOG, db), data_dirs=("other-dir",),
                 markers={"/data/other-dir"}),
            [("wipe", "/data/other-dir", "/accesslog/example-db")])

    def test_a_database_without_an_accesslog_overlay_has_no_journal(self):
        db = mdb(3, "dc=example,dc=org", "/data/example-db", "TRUE")
        self.assertEqual(
            plan(config(AUTH, LOG, db), markers={"/data/example-db"}),
            [("wipe", "/data/example-db", None)])

    def test_no_entry_and_no_matching_list_name_leaves_the_journal_unknown(self):
        self.assertEqual(
            plan(config(AUTH), markers={"/data/other-dir"},
                 data_dirs=("other-dir",), accesslog_dirs=("example-db",)),
            [("wipe", "/data/other-dir", None)])

    def test_a_trailing_slash_in_the_directory_still_matches(self):
        db = mdb(3, "dc=example,dc=org", "/data/example-db/", "TRUE")
        self.assertEqual(
            plan(config(AUTH, db), markers={"/data/example-db"},
                 accesslog_dirs=()),
            [("wipe", "/data/example-db", None)])


class EnabledTest(unittest.TestCase):

    def test_only_false_enables_the_marker(self):
        self.assertTrue(rm.markers_enabled("false"))
        self.assertTrue(rm.markers_enabled("false\n"))
        self.assertFalse(rm.markers_enabled("true"))
        self.assertFalse(rm.markers_enabled(None))   # file absent
        self.assertFalse(rm.markers_enabled(""))
        self.assertFalse(rm.markers_enabled("False"))


class WipeTest(unittest.TestCase):

    def test_wipe_removes_the_lmdb_files_and_nothing_else(self):
        with tempfile.TemporaryDirectory() as root:
            d = os.path.join(root, "data")
            j = os.path.join(root, "journal")
            for path in (d, j):
                os.mkdir(path)
                for name in ("data.mdb", "lock.mdb", "keep"):
                    open(os.path.join(path, name), "wb").close()
            open(os.path.join(d, rm.MARKER), "wb").close()
            rm.apply(rm.Action("wipe", d, j))
            self.assertEqual(sorted(os.listdir(d)), [rm.MARKER, "keep"])
            self.assertEqual(sorted(os.listdir(j)), ["keep"])

    def test_mark_and_unmark(self):
        with tempfile.TemporaryDirectory() as d:
            rm.apply(rm.Action("mark", d, None))
            self.assertTrue(rm.marker_present(d))
            rm.apply(rm.Action("unmark", d, None))
            self.assertFalse(rm.marker_present(d))


if __name__ == "__main__":
    unittest.main()
