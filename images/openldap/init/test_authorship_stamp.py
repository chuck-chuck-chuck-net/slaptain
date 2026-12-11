"""Tests for the offline authorship stamp (ADR-036, amendment of 2026-12-02).

A read-write pod whose data volume was lost but whose configuration volume
survived restarts with its data databases still in cn=config, and slapd creates
empty LMDB environments for them. Without a stamp they are writable from the
first instant, which is exactly the window ADR-036 closes for a pod rebuilt
from nothing. The planner decides, from the `slapcat -n 0` dump, the data-dirs
list and what is on disk, which databases get `olcReadOnly: TRUE`.

Run with: make test-init
"""

import os
import tempfile
import unittest

import authorship_stamp as st
import offline_config as sc


def mdb(index, suffix, directory, readonly=None, access=(), nosync=None):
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
    for i, clause in enumerate(access):
        lines.append("olcAccess: {%d}%s" % (i, clause))
    if nosync is not None:
        lines.append("olcDbNoSync: %s" % nosync)
    lines.append("structuralObjectClass: olcMdbConfig")
    return "\n".join(lines) + "\n"


def config(*databases):
    head = (
        "dn: cn=config\nobjectClass: olcGlobal\n\n"
        "dn: olcDatabase={0}config,cn=config\nobjectClass: olcDatabaseConfig\n"
        "olcDatabase: {0}config\n\n"
    )
    return head + "\n".join(databases)


AUTH = mdb(1, "cn=slaptain-auth", "/data/_slaptain-auth")
DATA = mdb(2, "dc=example,dc=org", "/data/example-db")
LOG = mdb(3, "cn=accesslog-example-db", "/accesslog/example-db")
DATA2 = mdb(4, "dc=second,dc=example,dc=net", "/data/second-dir")


def stamped(config_text, data_dirs, with_data):
    """The DNs the planner stamps, given the directories that hold a data.mdb."""
    mods = st.plan_stamps(
        sc.parse_ldif(config_text), "/data", data_dirs,
        lambda directory: directory in with_data)
    return sorted(mod.dn for mod in mods)


class PlanStampsTest(unittest.TestCase):

    def test_a_listed_database_without_data_is_stamped(self):
        self.assertEqual(
            stamped(config(AUTH, DATA, LOG), ["example-db"], set()),
            ["olcDatabase={2}mdb,cn=config"])

    def test_a_listed_database_with_data_is_left_alone(self):
        self.assertEqual(
            stamped(config(AUTH, DATA, LOG), ["example-db"], {"/data/example-db"}),
            [])

    def test_one_already_read_only_is_not_rewritten(self):
        held = mdb(2, "dc=example,dc=org", "/data/example-db", readonly="TRUE")
        self.assertEqual(stamped(config(AUTH, held), ["example-db"], set()), [])

    def test_one_released_and_emptied_is_stamped_again(self):
        released = mdb(2, "dc=example,dc=org", "/data/example-db", readonly="FALSE")
        self.assertEqual(
            stamped(config(AUTH, released), ["example-db"], set()),
            ["olcDatabase={2}mdb,cn=config"])

    def test_the_auth_and_accesslog_databases_are_never_touched(self):
        # Neither is on the data-dirs list, and both lose their data with the
        # volume too: the auth database is re-converged by the operator, and a
        # journal holds no authorship.
        self.assertEqual(stamped(config(AUTH, DATA, LOG), [], set()), [])

    def test_a_data_directory_names_the_database_not_its_cr(self):
        # spec.dataDirectory differs from the CR name; the list carries the
        # directory, and so does olcDbDirectory.
        self.assertEqual(
            stamped(config(AUTH, DATA, DATA2), ["example-db", "second-dir"],
                    {"/data/example-db"}),
            ["olcDatabase={4}mdb,cn=config"])

    def test_a_trailing_slash_in_the_directory_still_matches(self):
        slashed = mdb(2, "dc=example,dc=org", "/data/example-db/")
        self.assertEqual(
            stamped(config(slashed), ["example-db"], set()),
            ["olcDatabase={2}mdb,cn=config"])

    def test_a_fresh_configuration_has_nothing_to_stamp(self):
        self.assertEqual(stamped(config(), ["example-db"], set()), [])

    def test_a_directory_outside_the_data_volume_is_not_matched(self):
        elsewhere = mdb(2, "dc=example,dc=org", "/srv/example-db")
        self.assertEqual(stamped(config(elsewhere), ["example-db"], set()), [])


# The literals the operator converges (operator/internal/controller,
# authorship_gate.go). The Go test TestAuthorshipStampSpellsTheSameClause reads
# this module's HOLD_ACL and DEFAULT_ACL lines; these pin what is rendered.
WANT_HOLD = 'to * by dn.children="cn=slaptain-auth" none by * break'
WANT_DEFAULT = 'to * by * read'
USER = ['to attrs=userPassword by self write by * auth', 'to * by users read']


def plan_one(entry_text, data_dirs=("example-db",)):
    mods = st.plan_stamps(sc.parse_ldif(config(entry_text)), "/data",
                          list(data_dirs), lambda d: False)
    assert len(mods) == 1, mods
    return mods[0]


class HoldTest(unittest.TestCase):
    """ADR-036 amendment of 2026-12-11: where the stamp writes TRUE, it writes
    the hold clause first in olcAccess and turns olcDbNoSync off, in the same
    record, exactly as the operator's ADD does."""

    def test_the_literals_are_the_operators(self):
        self.assertEqual(st.HOLD_ACL, WANT_HOLD)
        self.assertEqual(st.DEFAULT_ACL, WANT_DEFAULT)

    def test_a_declared_list_gets_the_clause_in_front(self):
        stamp = plan_one(mdb(2, "dc=example,dc=org", "/data/example-db",
                             readonly="FALSE", access=USER))
        self.assertEqual(stamp.access, [WANT_HOLD] + USER)

    def test_an_empty_list_gets_the_clause_and_slapds_default(self):
        stamp = plan_one(mdb(2, "dc=example,dc=org", "/data/example-db"))
        self.assertEqual(stamp.access, [WANT_HOLD, WANT_DEFAULT])

    def test_a_list_that_already_leads_with_the_clause_is_not_rewritten(self):
        # Hand-released, emptied before the operator's next pass took the
        # clause out: the list is already the held list.
        stamp = plan_one(mdb(2, "dc=example,dc=org", "/data/example-db",
                             readonly="FALSE", access=[WANT_HOLD] + USER))
        self.assertIsNone(stamp.access)

    def test_nosync_is_turned_off(self):
        stamp = plan_one(mdb(2, "dc=example,dc=org", "/data/example-db",
                             nosync="TRUE"))
        self.assertTrue(stamp.nosync_off)

    def test_nosync_absent_or_off_is_left_alone(self):
        for nosync in (None, "FALSE"):
            stamp = plan_one(mdb(2, "dc=example,dc=org", "/data/example-db",
                                 nosync=nosync))
            self.assertFalse(stamp.nosync_off, nosync)


class RenderTest(unittest.TestCase):

    def test_one_record_per_database_carrying_every_attribute(self):
        mods = st.plan_stamps(
            sc.parse_ldif(config(
                mdb(2, "dc=example,dc=org", "/data/example-db",
                    access=USER, nosync="TRUE"),
                DATA2)),
            "/data", ["example-db", "second-dir"], lambda d: False)
        self.assertEqual(
            st.render_stamps(mods),
            "dn: olcDatabase={2}mdb,cn=config\nchangetype: modify\n"
            "replace: olcReadOnly\nolcReadOnly: TRUE\n-\n"
            "replace: olcAccess\n"
            "olcAccess: {0}" + WANT_HOLD + "\n"
            "olcAccess: {1}" + USER[0] + "\n"
            "olcAccess: {2}" + USER[1] + "\n-\n"
            "replace: olcDbNoSync\nolcDbNoSync: FALSE\n-\n\n"
            "dn: olcDatabase={4}mdb,cn=config\nchangetype: modify\n"
            "replace: olcReadOnly\nolcReadOnly: TRUE\n-\n"
            "replace: olcAccess\n"
            "olcAccess: {0}" + WANT_HOLD + "\n"
            "olcAccess: {1}" + WANT_DEFAULT + "\n-\n\n")

    def test_a_record_that_needs_no_access_change_only_stamps(self):
        stamp = plan_one(mdb(2, "dc=example,dc=org", "/data/example-db",
                             access=[WANT_HOLD, WANT_DEFAULT]))
        self.assertEqual(
            st.render_stamps([stamp]),
            "dn: olcDatabase={2}mdb,cn=config\nchangetype: modify\n"
            "replace: olcReadOnly\nolcReadOnly: TRUE\n-\n\n")


class VerifyTest(unittest.TestCase):
    """The read-back: a stamp that did not take fails the pod."""

    def test_a_stamped_database_reads_back(self):
        held = mdb(2, "dc=example,dc=org", "/data/example-db", readonly="TRUE",
                   access=[WANT_HOLD, WANT_DEFAULT])
        self.assertEqual(
            st.unverified(sc.parse_ldif(config(held)), ["olcDatabase={2}mdb,cn=config"]), [])

    def test_a_missing_clause_is_reported(self):
        held = mdb(2, "dc=example,dc=org", "/data/example-db", readonly="TRUE")
        self.assertEqual(
            st.unverified(sc.parse_ldif(config(held)), ["olcDatabase={2}mdb,cn=config"]),
            ["olcDatabase={2}mdb,cn=config"])

    def test_nosync_left_on_is_reported(self):
        held = mdb(2, "dc=example,dc=org", "/data/example-db", readonly="TRUE",
                   access=[WANT_HOLD, WANT_DEFAULT], nosync="TRUE")
        self.assertEqual(
            st.unverified(sc.parse_ldif(config(held)), ["olcDatabase={2}mdb,cn=config"]),
            ["olcDatabase={2}mdb,cn=config"])


class HasDataTest(unittest.TestCase):

    def test_an_lmdb_file_is_data_and_an_empty_directory_is_not(self):
        with tempfile.TemporaryDirectory() as d:
            self.assertFalse(st.has_data(d))
            open(os.path.join(d, "data.mdb"), "wb").close()
            self.assertTrue(st.has_data(d))

    def test_a_missing_directory_holds_no_data(self):
        self.assertFalse(st.has_data("/nonexistent/slaptain/example-db"))


if __name__ == "__main__":
    unittest.main()
