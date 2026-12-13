#!/usr/bin/python3
"""Refuse plaintext binds as the cn=config admin on a TLS cluster (ADR-058).

`olcSecurity: simple_bind=1` on `olcDatabase={0}config` makes slapd require a
connection with a non-zero security strength factor for a simple bind to a DN
that database holds, which is `cn=admin,cn=config` and nothing else: `ldaps`
and `ldapi` pass, a plaintext bind is refused with confidentialityRequired (13).

The factor follows the pod's TLS state, so it is set here, at every pod start,
before slapd runs: present when LDAP_TLS_ENABLED is true, absent when it is
false. Written live by the operator it would outlive a switch to TLS off, and
the operator, then dialling plaintext, could not remove it. The operator never
writes the attribute.

Every other security factor on the entry is kept. slapd stores an entry's
factors as one value; the value written here is the kept factors followed by
`simple_bind=1`. A `simple_bind` factor already at 1 or more is left as it is.

Usage: config_security.py <slapd.d>   (reads LDAP_TLS_ENABLED)
"""

import os
import subprocess
import sys

import offline_config as oc


ATTRIBUTE = "olcSecurity"
CONFIG_DB = "olcdatabase={0}config,cn=config"
FACTOR = "simple_bind"


def tls_enabled(value):
    """LDAP_TLS_ENABLED as the operator writes it (strconv.FormatBool)."""
    return value.strip().lower() == "true"


def _simple_bind(factor):
    """The factor's strength if it is a simple_bind factor, else None."""
    name, _, value = factor.partition("=")
    if name.lower() != FACTOR:
        return None
    try:
        return int(value)
    except ValueError:
        return 0


def plan(entries, tls):
    """(modifications, refusals) for a parsed `slapcat -n 0` dump. Pure."""
    config = [e for e in entries if oc.normalize_dn(e.dn) == CONFIG_DB]
    if len(config) != 1:
        return [], ["found %d %s entries, not 1" % (len(config), CONFIG_DB)]
    entry = config[0]

    factors = [f for v in entry.values(ATTRIBUTE) for f in v.split()]
    others = [f for f in factors if _simple_bind(f) is None]
    strengths = [s for s in (_simple_bind(f) for f in factors) if s is not None]

    if tls:
        if strengths and min(strengths) >= 1:
            return [], []
        want = others + ["%s=1" % FACTOR]
    else:
        if not strengths:
            return [], []
        want = others

    value = " ".join(want) if want else None
    return [oc.Modification(entry.dn, ATTRIBUTE, value)], []


def plan_from_disk(config_dir, tls):
    return plan(oc.parse_ldif(oc.slapcat_config(config_dir)), tls)


def main(argv):
    if len(argv) != 2:
        print("usage: config_security.py <slapd.d>")
        return 2
    config_dir = argv[1]
    tls = tls_enabled(os.environ.get("LDAP_TLS_ENABLED", ""))

    mods, refusals = plan_from_disk(config_dir, tls)
    for refusal in refusals:
        print("Config security: REFUSED, left as it is: %s" % refusal)
    if not mods:
        print("Config security: %s already as TLS %s requires"
              % (ATTRIBUTE, "on" if tls else "off"))
        return 0
    for mod in mods:
        print("Config security: %s" % mod)
    try:
        oc.slapmodify(config_dir, oc.render_modify_ldif(mods))
    except subprocess.CalledProcessError as exc:
        print("ERROR: slapmodify exited %d; %s was not written" % (exc.returncode, ATTRIBUTE))
        return 1

    left, _ = plan_from_disk(config_dir, tls)
    if left:
        print("ERROR: %s did not take: %s" % (ATTRIBUTE, left))
        return 1
    print("Config security: written")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
