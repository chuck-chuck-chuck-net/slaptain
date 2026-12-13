"""Tests for the config-security step the init container runs at every start (ADR-058).

On a TLS cluster `olcDatabase={0}config` carries `olcSecurity: simple_bind=1`,
so slapd refuses a plaintext bind as `cn=admin,cn=config`; on a cluster
without TLS that factor is absent. Every other security factor somebody set on
the entry is kept. The fixtures follow a real 2.7 `slapcat -n 0`, where slapd
writes all of an entry's non-zero factors as one value.

Run with: make test-init
"""

import unittest

import config_security as cs
import offline_config as oc


CONFIG_DN = "olcDatabase={0}config,cn=config"


def dump(*security_values):
    lines = [
        "dn: cn=config", "objectClass: olcGlobal", "",
        "dn: olcDatabase={-1}frontend,cn=config", "objectClass: olcDatabaseConfig",
        "objectClass: olcFrontendConfig", "olcDatabase: {-1}frontend", "",
        "dn: " + CONFIG_DN, "objectClass: olcDatabaseConfig", "olcDatabase: {0}config",
        "olcRootDN: cn=admin,cn=config",
    ]
    lines += ["olcSecurity: " + v for v in security_values]
    lines += ["", "dn: olcDatabase={1}mdb,cn=config", "objectClass: olcDatabaseConfig",
              "objectClass: olcMdbConfig", "olcDatabase: {1}mdb",
              "olcSuffix: dc=example,dc=org", "olcSecurity: ssf=1", ""]
    return oc.parse_ldif("\n".join(lines))


def one(mods):
    """The single modification, or a failure naming what came back."""
    assert len(mods) == 1, mods
    mod = mods[0]
    assert mod.dn == CONFIG_DN, mod.dn
    assert mod.attribute == "olcSecurity", mod.attribute
    return mod


class TLSOn(unittest.TestCase):
    def test_absent_is_added(self):
        mods, refusals = cs.plan(dump(), True)
        self.assertEqual(refusals, [])
        self.assertEqual(one(mods).value, "simple_bind=1")

    def test_present_is_left_alone(self):
        mods, refusals = cs.plan(dump("simple_bind=1"), True)
        self.assertEqual((mods, refusals), ([], []))

    def test_other_factors_are_kept(self):
        mods, _ = cs.plan(dump("ssf=1 update_ssf=64"), True)
        self.assertEqual(one(mods).value, "ssf=1 update_ssf=64 simple_bind=1")

    def test_other_factors_in_separate_values_are_kept(self):
        mods, _ = cs.plan(dump("ssf=1", "update_ssf=64"), True)
        self.assertEqual(one(mods).value, "ssf=1 update_ssf=64 simple_bind=1")

    def test_a_stronger_simple_bind_is_left_alone(self):
        mods, _ = cs.plan(dump("simple_bind=128 ssf=1"), True)
        self.assertEqual(mods, [])

    def test_simple_bind_zero_is_raised(self):
        mods, _ = cs.plan(dump("ssf=1 simple_bind=0"), True)
        self.assertEqual(one(mods).value, "ssf=1 simple_bind=1")

    def test_only_the_config_database_is_written(self):
        # the data database's own olcSecurity is not ours, whatever TLS says
        for tls in (True, False):
            mods, _ = cs.plan(dump(), tls)
            self.assertTrue(all(m.dn == CONFIG_DN for m in mods), mods)


class TLSOff(unittest.TestCase):
    def test_absent_stays_absent(self):
        mods, refusals = cs.plan(dump(), False)
        self.assertEqual((mods, refusals), ([], []))

    def test_only_factor_is_deleted(self):
        mod = one(cs.plan(dump("simple_bind=1"), False)[0])
        self.assertIsNone(mod.value)

    def test_other_factors_are_kept(self):
        mod = one(cs.plan(dump("ssf=1 simple_bind=1 update_ssf=64"), False)[0])
        self.assertEqual(mod.value, "ssf=1 update_ssf=64")

    def test_other_factors_alone_are_left_alone(self):
        mods, _ = cs.plan(dump("ssf=1"), False)
        self.assertEqual(mods, [])


class Idempotence(unittest.TestCase):
    def test_a_written_value_plans_nothing_next_start(self):
        for start, tls in ((dump(), True), (dump("ssf=1"), True),
                           (dump("simple_bind=1"), False), (dump("ssf=1 simple_bind=1"), False)):
            mods, _ = cs.plan(start, tls)
            value = one(mods).value
            after = dump() if value is None else dump(value)
            self.assertEqual(cs.plan(after, tls), ([], []), (value, tls))


class Doubt(unittest.TestCase):
    def test_no_config_database_is_refused(self):
        entries = [e for e in dump("simple_bind=1") if e.dn != CONFIG_DN]
        mods, refusals = cs.plan(entries, False)
        self.assertEqual(mods, [])
        self.assertEqual(len(refusals), 1)


class TLSEnv(unittest.TestCase):
    def test_reads_the_operator_value(self):
        self.assertTrue(cs.tls_enabled("true"))
        self.assertTrue(cs.tls_enabled("TRUE"))
        self.assertFalse(cs.tls_enabled("false"))
        self.assertFalse(cs.tls_enabled(""))


if __name__ == "__main__":
    unittest.main()
