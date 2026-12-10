"""Tests for the session-log step the init container runs at every start (ADR-056).

The step reads the pod's own `slapcat -n 0` dump and nothing else. For every
data database carrying an accesslog overlay, the syncprov overlay's
`olcSpSessionlogSource` must name the database in that accesslog overlay's
`olcAccessLogDB`, with no `olcSpSessionlog` beside it. The fixtures are built in
the shape a real 2.7 `slapcat -n 0` prints them, `{N}` ordering prefixes
included.

Run with: make test-init
"""

import unittest
from unittest import mock

import offline_config as oc
import sessionlog_source as ss


def mdb(index, suffix, directory):
    return (
        "dn: olcDatabase={%d}mdb,cn=config\n"
        "objectClass: olcDatabaseConfig\n"
        "objectClass: olcMdbConfig\n"
        "olcDatabase: {%d}mdb\n"
        "olcSuffix: %s\n"
        "olcDbDirectory: %s\n"
        "structuralObjectClass: olcMdbConfig\n" % (index, index, suffix, directory)
    )


def syncprov(db_index, overlay_index=0, *attrs):
    lines = [
        "dn: olcOverlay={%d}syncprov,olcDatabase={%d}mdb,cn=config" % (overlay_index, db_index),
        "objectClass: olcOverlayConfig",
        "objectClass: olcSyncProvConfig",
        "olcOverlay: {%d}syncprov" % overlay_index,
    ]
    lines.extend(attrs)
    lines.append("structuralObjectClass: olcSyncProvConfig")
    return "\n".join(lines) + "\n"


def accesslog(db_index, overlay_index, logdb):
    lines = [
        "dn: olcOverlay={%d}accesslog,olcDatabase={%d}mdb,cn=config" % (overlay_index, db_index),
        "objectClass: olcOverlayConfig",
        "objectClass: olcAccessLogConfig",
        "olcOverlay: {%d}accesslog" % overlay_index,
    ]
    if logdb is not None:
        lines.append("olcAccessLogDB: %s" % logdb)
    lines.append("olcAccessLogOps: writes")
    lines.append("structuralObjectClass: olcAccessLogConfig")
    return "\n".join(lines) + "\n"


HEAD = (
    "dn: cn=config\nobjectClass: olcGlobal\nolcWriteTimeout: 0\n\n"
    "dn: olcDatabase={-1}frontend,cn=config\nobjectClass: olcDatabaseConfig\n"
    "objectClass: olcFrontendConfig\nolcDatabase: {-1}frontend\n\n"
    "dn: olcDatabase={0}config,cn=config\nobjectClass: olcDatabaseConfig\n"
    "olcDatabase: {0}config\n"
)


def config(*entries):
    return HEAD + "\n" + "\n".join(entries)


AUTH = mdb(1, "cn=slaptain-auth", "/data/_slaptain-auth")
DATA = mdb(2, "dc=example,dc=org", "/data/example-db")
LOG = mdb(3, "cn=accesslog-example-db", "/accesslog/example-db")
LOG_SYNCPROV = syncprov(3)
DATA_ACCESSLOG = accesslog(2, 1, "cn=accesslog-example-db")
SP_DN = "olcOverlay={0}syncprov,olcDatabase={2}mdb,cn=config"
SOURCE = "olcSpSessionlogSource: cn=accesslog-example-db"
IN_MEMORY = "olcSpSessionlog: 5000"


def delta_db(*syncprov_attrs):
    """A replicated delta-syncrepl database as the operator leaves it."""
    return config(AUTH, DATA, syncprov(2, 0, *syncprov_attrs), DATA_ACCESSLOG,
                  LOG, LOG_SYNCPROV)


def decide(text):
    mods, refusals = ss.plan(oc.parse_ldif(text))
    return mods, refusals


def described(mods):
    return [(m.dn, m.attribute, m.value, m.delete_also) for m in mods]


class FixtureSanityTest(unittest.TestCase):
    """A fixture that silently lacks the thing a case is about makes it a mirror."""

    def test_the_fixtures_carry_what_their_names_say(self):
        entries = {e.dn: e for e in oc.parse_ldif(delta_db(SOURCE, IN_MEMORY))}
        sp = entries[SP_DN]
        self.assertEqual(sp.values("olcSpSessionlogSource"), ["cn=accesslog-example-db"])
        self.assertEqual(sp.values("olcSpSessionlog"), ["5000"])
        al = entries["olcOverlay={1}accesslog,olcDatabase={2}mdb,cn=config"]
        self.assertEqual(al.first("olcAccessLogDB"), "cn=accesslog-example-db")


class PlanTest(unittest.TestCase):

    def test_a_fresh_bootstrap_has_no_data_database_and_changes_nothing(self):
        # slaptest writes cn=config, the frontend and the config database; the
        # operator creates every data database later, over LDAP.
        self.assertEqual(decide(HEAD), ([], []))
        self.assertEqual(decide(config(AUTH)), ([], []))

    def test_the_source_is_set_to_the_journal_the_accesslog_overlay_names(self):
        mods, refusals = decide(delta_db())
        self.assertEqual(refusals, [])
        self.assertEqual(described(mods),
                         [(SP_DN, "olcSpSessionlogSource", "cn=accesslog-example-db", ())])

    def test_an_in_memory_log_is_removed_in_the_same_record(self):
        mods, _ = decide(delta_db(IN_MEMORY))
        self.assertEqual(described(mods),
                         [(SP_DN, "olcSpSessionlogSource", "cn=accesslog-example-db",
                           ("olcSpSessionlog",))])

    def test_already_correct_is_a_no_op(self):
        self.assertEqual(decide(delta_db(SOURCE)), ([], []))

    def test_the_comparison_folds_case_and_separator_spacing(self):
        self.assertEqual(
            decide(delta_db("olcSpSessionlogSource: CN=Accesslog-Example-DB")), ([], []))

    def test_a_leftover_in_memory_log_beside_the_right_source_is_removed(self):
        mods, _ = decide(delta_db(SOURCE, IN_MEMORY))
        self.assertEqual(described(mods),
                         [(SP_DN, "olcSpSessionlogSource", "cn=accesslog-example-db",
                           ("olcSpSessionlog",))])

    def test_a_source_naming_another_database_is_corrected(self):
        text = config(AUTH, DATA, syncprov(2, 0, "olcSpSessionlogSource: cn=slaptain-auth"),
                      DATA_ACCESSLOG, LOG, LOG_SYNCPROV)
        mods, refusals = decide(text)
        self.assertEqual(refusals, [])
        self.assertEqual(described(mods),
                         [(SP_DN, "olcSpSessionlogSource", "cn=accesslog-example-db", ())])

    def test_the_overlay_ordering_prefix_is_read_not_assumed(self):
        text = config(AUTH, DATA, accesslog(2, 0, "cn=accesslog-example-db"),
                      syncprov(2, 1), LOG, LOG_SYNCPROV)
        mods, _ = decide(text)
        self.assertEqual([m.dn for m in mods],
                         ["olcOverlay={1}syncprov,olcDatabase={2}mdb,cn=config"])

    def test_a_database_without_a_journal_is_left_alone(self):
        # deltaSync: false, or a read-only pod: syncprov (or nothing), no
        # accesslog overlay. Whatever session log it carries is not this step's.
        text = config(AUTH, DATA, syncprov(2, 0, IN_MEMORY))
        self.assertEqual(decide(text), ([], []))
        self.assertEqual(decide(config(AUTH, DATA)), ([], []))

    def test_the_journal_database_itself_is_never_a_target(self):
        # cn=accesslog-<db> carries a syncprov overlay of its own and no
        # accesslog overlay; ADR-022 keeps any session log off it.
        mods, _ = decide(delta_db(SOURCE))
        self.assertNotIn("olcDatabase={3}mdb", " ".join(m.dn for m in mods))

    def test_every_database_is_decided_on_its_own(self):
        data2 = mdb(4, "dc=second,dc=example,dc=net", "/data/second")
        log2 = mdb(5, "cn=accesslog-second", "/accesslog/second")
        text = config(AUTH, DATA, syncprov(2, 0, SOURCE), DATA_ACCESSLOG, LOG, LOG_SYNCPROV,
                      data2, syncprov(4, 0, IN_MEMORY), accesslog(4, 1, "cn=accesslog-second"),
                      log2, syncprov(5))
        mods, refusals = decide(text)
        self.assertEqual(refusals, [])
        self.assertEqual(described(mods),
                         [("olcOverlay={0}syncprov,olcDatabase={4}mdb,cn=config",
                           "olcSpSessionlogSource", "cn=accesslog-second",
                           ("olcSpSessionlog",))])


class RefuseOnDoubtTest(unittest.TestCase):
    """A value naming no configured backend makes syncprov_db_open fail, and the
    pod with it. Every doubt is a refusal: reported, nothing written, the pod
    starts with the configuration it had."""

    def assertRefused(self, text, *words):
        mods, refusals = decide(text)
        self.assertEqual(mods, [])
        self.assertEqual(len(refusals), 1, refusals)
        for word in words:
            self.assertIn(word, refusals[0])

    def test_a_journal_that_is_not_configured(self):
        self.assertRefused(config(AUTH, DATA, syncprov(2), DATA_ACCESSLOG),
                           "cn=accesslog-example-db", "dc=example,dc=org")

    def test_an_accesslog_overlay_naming_no_journal(self):
        self.assertRefused(config(AUTH, DATA, syncprov(2), accesslog(2, 1, None), LOG),
                           "olcAccessLogDB")

    def test_no_syncprov_overlay(self):
        self.assertRefused(config(AUTH, DATA, DATA_ACCESSLOG, LOG), "syncprov")

    def test_two_syncprov_overlays(self):
        self.assertRefused(config(AUTH, DATA, syncprov(2, 0), syncprov(2, 2),
                                  DATA_ACCESSLOG, LOG), "syncprov")

    def test_two_accesslog_overlays(self):
        self.assertRefused(config(AUTH, DATA, syncprov(2), DATA_ACCESSLOG,
                                  accesslog(2, 2, "cn=accesslog-example-db"), LOG),
                           "accesslog")

    def test_a_refusal_never_suppresses_another_databases_write(self):
        data2 = mdb(4, "dc=second,dc=example,dc=net", "/data/second")
        text = config(AUTH, DATA, syncprov(2), DATA_ACCESSLOG, LOG, LOG_SYNCPROV,
                      data2, syncprov(4), accesslog(4, 1, "cn=accesslog-missing"))
        mods, refusals = decide(text)
        self.assertEqual(len(refusals), 1)
        self.assertEqual([m.dn for m in mods], [SP_DN])


class MainTest(unittest.TestCase):
    """The IO shell: write once, read back, and fail the pod only when a write
    it made did not take."""

    def run_main(self, dumps, slapmodify_error=None):
        calls = []

        def slapmodify(config_dir, ldif):
            calls.append(ldif)
            if slapmodify_error is not None:
                raise slapmodify_error

        dumps = list(dumps)
        with mock.patch.object(oc, "slapcat_config", side_effect=lambda d: dumps.pop(0)), \
                mock.patch.object(oc, "slapmodify", side_effect=slapmodify):
            rc = ss.main(["sessionlog_source.py", "/config/slapd.d"])
        return rc, calls

    def test_converged_writes_nothing(self):
        rc, calls = self.run_main([delta_db(SOURCE)])
        self.assertEqual((rc, calls), (0, []))

    def test_a_write_that_reads_back_succeeds(self):
        rc, calls = self.run_main([delta_db(IN_MEMORY), delta_db(SOURCE)])
        self.assertEqual(rc, 0)
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0].count("dn: "), 1)
        self.assertIn("delete: olcSpSessionlog\n", calls[0])

    def test_a_write_that_does_not_read_back_fails_the_pod(self):
        rc, _ = self.run_main([delta_db(), delta_db()])
        self.assertEqual(rc, 1)

    def test_a_failed_slapmodify_fails_the_pod(self):
        import subprocess
        rc, _ = self.run_main([delta_db()], subprocess.CalledProcessError(1, "slapmodify"))
        self.assertEqual(rc, 1)

    def test_a_refusal_alone_does_not_fail_the_pod(self):
        rc, calls = self.run_main([config(AUTH, DATA, syncprov(2), DATA_ACCESSLOG)])
        self.assertEqual((rc, calls), (0, []))


if __name__ == "__main__":
    unittest.main()
