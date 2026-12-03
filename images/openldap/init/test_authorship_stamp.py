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
import startup_config as sc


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
    for mod in mods:
        assert mod.attribute == "olcReadOnly" and mod.value == "TRUE", mod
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


class RenderTest(unittest.TestCase):

    def test_the_stamp_is_one_replace_record_per_database(self):
        mods = st.plan_stamps(
            sc.parse_ldif(config(DATA, DATA2)), "/data",
            ["example-db", "second-dir"], lambda d: False)
        self.assertEqual(
            sc.render_modify_ldif(mods),
            "dn: olcDatabase={2}mdb,cn=config\nchangetype: modify\n"
            "replace: olcReadOnly\nolcReadOnly: TRUE\n-\n\n"
            "dn: olcDatabase={4}mdb,cn=config\nchangetype: modify\n"
            "replace: olcReadOnly\nolcReadOnly: TRUE\n-\n\n")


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
