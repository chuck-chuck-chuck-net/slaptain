"""Tests for the offline cn=config helpers the init container's steps share.

The fixture below is real `slapcat -F <dir> -n 0` output from OpenLDAP 2.7.1,
trimmed to the attributes that matter. Two databases are kept exactly as slapcat
wrote them because they are the shapes a naive parser gets wrong: the long
suffix of `olcDatabase={3}mdb` is FOLDED across two lines, and the suffix of
`olcDatabase={4}mdb` is BASE64-encoded because it is not ASCII.

Run with: make test-init
"""

import base64
import unittest

import offline_config as sc


# ── Fixtures ──────────────────────────────────────────────────────────────────

# Five databases: frontend and config (no suffix, never a target), the data DB
# `dc=example,dc=com`, its accesslog DB `cn=accesslog-default`, and two more
# whose only job is to exercise LDIF folding and base64. Every mdb database
# carries a syncprov overlay child, with the `{N}` ordering prefix slapd assigns.
CONFIG = """\
dn: cn=config
objectClass: olcGlobal

dn: olcDatabase={-1}frontend,cn=config
objectClass: olcDatabaseConfig
objectClass: olcFrontendConfig
olcDatabase: {-1}frontend
structuralObjectClass: olcDatabaseConfig

dn: olcDatabase={0}config,cn=config
objectClass: olcDatabaseConfig
olcDatabase: {0}config
structuralObjectClass: olcDatabaseConfig

dn: olcDatabase={1}mdb,cn=config
objectClass: olcDatabaseConfig
objectClass: olcMdbConfig
olcDatabase: {1}mdb
olcSuffix: dc=example,dc=com
olcDbDirectory: /data/default
structuralObjectClass: olcMdbConfig

dn: olcOverlay={0}syncprov,olcDatabase={1}mdb,cn=config
objectClass: olcOverlayConfig
objectClass: olcSyncProvConfig
olcOverlay: {0}syncprov
structuralObjectClass: olcSyncProvConfig

dn: olcDatabase={2}mdb,cn=config
objectClass: olcDatabaseConfig
objectClass: olcMdbConfig
olcDatabase: {2}mdb
olcSuffix: cn=accesslog-default
olcDbDirectory: /accesslog/default
structuralObjectClass: olcMdbConfig

dn: olcOverlay={0}syncprov,olcDatabase={2}mdb,cn=config
objectClass: olcOverlayConfig
objectClass: olcSyncProvConfig
olcOverlay: {0}syncprov
structuralObjectClass: olcSyncProvConfig

dn: olcDatabase={3}mdb,cn=config
objectClass: olcDatabaseConfig
objectClass: olcMdbConfig
olcDatabase: {3}mdb
olcSuffix: ou=a-very-long-organizational-unit-name-indeed,dc=exceedingly-long,
 dc=example,dc=net
olcDbDirectory: /data/long
structuralObjectClass: olcMdbConfig

dn: olcOverlay={0}syncprov,olcDatabase={3}mdb,cn=config
objectClass: olcOverlayConfig
objectClass: olcSyncProvConfig
olcOverlay: {0}syncprov
structuralObjectClass: olcSyncProvConfig

dn: olcDatabase={4}mdb,cn=config
objectClass: olcDatabaseConfig
objectClass: olcMdbConfig
olcDatabase: {4}mdb
olcSuffix:: bz3DnG7Dr2NvZGUsZGM9dW5pLGRjPW5ldA==
olcDbDirectory: /data/uni
structuralObjectClass: olcMdbConfig

dn: olcOverlay={0}syncprov,olcDatabase={4}mdb,cn=config
objectClass: olcOverlayConfig
objectClass: olcSyncProvConfig
olcOverlay: {0}syncprov
structuralObjectClass: olcSyncProvConfig
"""

LONG_SUFFIX = ("ou=a-very-long-organizational-unit-name-indeed,"
               "dc=exceedingly-long,dc=example,dc=net")
UNI_SUFFIX = base64.b64decode("bz3DnG7Dr2NvZGUsZGM9dW5pLGRjPW5ldA==").decode("utf-8")

SYNCPROV_1 = "olcOverlay={0}syncprov,olcDatabase={1}mdb,cn=config"


# ── The parser ────────────────────────────────────────────────────────────────

class ParseLDIFTest(unittest.TestCase):

    def test_folded_value_is_rejoined(self):
        entries = {e.dn: e for e in sc.parse_ldif(CONFIG)}
        self.assertEqual(
            entries["olcDatabase={3}mdb,cn=config"].first("olcSuffix"),
            LONG_SUFFIX,
        )

    def test_base64_value_is_decoded(self):
        entries = {e.dn: e for e in sc.parse_ldif(CONFIG)}
        self.assertEqual(
            entries["olcDatabase={4}mdb,cn=config"].first("olcSuffix"),
            UNI_SUFFIX,
        )

    def test_comments_and_blank_lines_are_skipped(self):
        entries = sc.parse_ldif("# a comment\n\ndn: cn=config\nobjectClass: olcGlobal\n")
        self.assertEqual([e.dn for e in entries], ["cn=config"])


# ── The LDIF handed to slapmodify ─────────────────────────────────────────────

class RenderTest(unittest.TestCase):

    def test_replace_record(self):
        ldif = sc.render_modify_ldif([
            sc.Modification(SYNCPROV_1, "olcSpSessionlogSource", "cn=accesslog-default")])
        self.assertEqual(ldif,
                         "dn: " + SYNCPROV_1 + "\n"
                         "changetype: modify\n"
                         "replace: olcSpSessionlogSource\n"
                         "olcSpSessionlogSource: cn=accesslog-default\n"
                         "-\n\n")

    def test_delete_record(self):
        ldif = sc.render_modify_ldif([
            sc.Modification(SYNCPROV_1, "olcSpSessionlogSource", None)])
        self.assertEqual(ldif,
                         "dn: " + SYNCPROV_1 + "\n"
                         "changetype: modify\n"
                         "delete: olcSpSessionlogSource\n"
                         "-\n\n")

    def test_non_ascii_value_is_base64_encoded(self):
        ldif = sc.render_modify_ldif([
            sc.Modification(SYNCPROV_1, "olcSpSessionlogSource", UNI_SUFFIX)])
        self.assertIn("olcSpSessionlogSource:: " +
                      base64.b64encode(UNI_SUFFIX.encode("utf-8")).decode("ascii"), ldif)



class HandoverRenderTest(unittest.TestCase):

    def test_the_paired_delete_rides_the_same_record(self):
        ldif = sc.render_modify_ldif([
            sc.Modification(SYNCPROV_1, "olcSpSessionlogSource",
                            "cn=accesslog-default",
                            delete_also=("olcSpSessionlog",))])
        self.assertEqual(ldif,
                         "dn: " + SYNCPROV_1 + "\n"
                         "changetype: modify\n"
                         "replace: olcSpSessionlogSource\n"
                         "olcSpSessionlogSource: cn=accesslog-default\n"
                         "-\n"
                         "delete: olcSpSessionlog\n"
                         "-\n\n")
        self.assertEqual(ldif.count("dn: "), 1,
                         "two records would write the entry file twice, and the "
                         "file in between carries both attributes")


if __name__ == "__main__":
    unittest.main()
