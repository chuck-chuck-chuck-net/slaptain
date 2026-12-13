#!/usr/bin/python3
"""Read and write a pod's `cn=config` offline, before slapd starts.

The init container's offline steps share this: `slapcat -n 0` to read the
configuration directory and `slapmodify -n 0` to write it. The latter reaches
back-ldif's tool modify and never runs the configuration parser, which is what
makes a write safe for an attribute slapd cannot take on a running server, and
also what keeps the `# CRC32` header each entry file carries correct.

The steps themselves live beside it: sessionlog_source.py (ADR-056),
config_security.py (ADR-058) and authorship_stamp.py (ADR-036).
"""

import base64
import os
import subprocess
import tempfile


# ── LDIF ──────────────────────────────────────────────────────────────────────

class Entry:
    """One LDIF entry: a DN and its attributes, keyed case-insensitively."""

    def __init__(self, dn, attrs):
        self.dn = dn
        self.attrs = attrs  # lowercased name -> list of values

    def values(self, name):
        return self.attrs.get(name.lower(), [])

    def first(self, name):
        vals = self.values(name)
        return vals[0] if vals else None

    def has_class(self, name):
        return name.lower() in [v.lower() for v in self.values("objectClass")]


def _decode(raw, is_base64):
    if not is_base64:
        return raw
    return base64.b64decode(raw).decode("utf-8", "replace")


def parse_ldif(text):
    """Parse LDIF into entries, rejoining folded lines and decoding base64.

    Both shapes come out of a real `slapcat -n 0`: it folds at 78 columns and
    base64-encodes any value that is not plain ASCII.
    """
    entries = []
    attrs = None
    pending = None  # (name, raw, is_base64) still open for continuation lines

    def close_attribute():
        if pending is None:
            return
        name, raw, is_b64 = pending
        value = _decode(raw, is_b64)
        if name == "dn":
            # set by the caller below; kept here so folding works for DNs too
            attrs["__dn__"] = [value]
        else:
            attrs.setdefault(name, []).append(value)

    def close_entry():
        nonlocal attrs, pending
        close_attribute()
        pending = None
        if attrs is not None and "__dn__" in attrs:
            entries.append(Entry(attrs.pop("__dn__")[0], attrs))
        attrs = None

    for line in text.split("\n"):
        if line.startswith(" ") and pending is not None:
            name, raw, is_b64 = pending
            pending = (name, raw + line[1:], is_b64)
            continue
        close_attribute()
        pending = None
        if not line.strip():
            close_entry()
            continue
        if line.startswith("#"):
            continue
        if ":" not in line:
            continue
        name, rest = line.split(":", 1)
        name = name.strip().lower()
        is_b64 = rest.startswith(":")
        if is_b64:
            rest = rest[1:]
        if rest.startswith("<"):
            continue  # a URL-valued attribute; slapcat never emits one here
        raw = rest[1:] if rest.startswith(" ") else rest
        if name == "dn":
            close_entry()
            attrs = {}
        if attrs is None:
            attrs = {}
        pending = (name, raw, is_b64)
    close_entry()
    return entries


def _needs_base64(value):
    try:
        value.encode("ascii")
    except UnicodeEncodeError:
        return True
    return (value.startswith((" ", ":", "<")) or value.endswith(" ")
            or any(ord(c) < 32 for c in value))


def _ldif_line(name, value):
    if _needs_base64(value):
        return "%s:: %s" % (name, base64.b64encode(value.encode("utf-8")).decode("ascii"))
    return "%s: %s" % (name, value)


def render_modify_ldif(mods):
    """The modify records handed to `slapmodify -l`."""
    out = []
    for mod in mods:
        out.append(_ldif_line("dn", mod.dn))
        out.append("changetype: modify")
        if mod.value is None:
            out.append("delete: %s" % mod.attribute)
        else:
            out.append("replace: %s" % mod.attribute)
            out.append(_ldif_line(mod.attribute, mod.value))
        out.append("-")
        # Inside the SAME record. back-ldif rewrites the whole entry file per
        # record, so a second record would put a file carrying both attributes
        # on disk between the two — briefly, but durably if the process dies
        # there, and slapd calls that pair a wasteful operation.
        for attribute in mod.delete_also:
            out.append("delete: %s" % attribute)
            out.append("-")
        out.append("")
    return "\n".join(out) + "\n" if out else ""


# ── Modifications ─────────────────────────────────────────────────────────────

class Modification:
    """Set `attribute` on `dn` to `value`, or delete it when value is None.

    `delete_also` names further attributes removed from the same entry in the
    same record. The caller lists only attributes actually present in the dump:
    `slapmodify` fails outright on a delete of an attribute that is not set.

    One record, not two, so there is no moment at which the file on disk carries
    the new attribute and the one it replaces.
    """

    def __init__(self, dn, attribute, value, delete_also=()):
        self.dn = dn
        self.attribute = attribute
        self.value = value
        self.delete_also = tuple(delete_also)

    def __repr__(self):
        verb = "delete" if self.value is None else "replace with %r" % self.value
        if self.delete_also:
            verb += " (and delete %s)" % ", ".join(self.delete_also)
        return "<%s %s: %s>" % (self.dn, self.attribute, verb)


def strip_index(value):
    """`{0}syncprov` → `syncprov`. slapd orders siblings with a `{N}` prefix."""
    if value.startswith("{"):
        end = value.find("}")
        if end != -1:
            return value[end + 1:]
    return value


def normalize_dn(dn):
    """Fold a DN for comparison: lowercase, no space around the separators.

    Not a full RFC 4514 normalisation: it is the comparison between two values
    slapd itself wrote into the same configuration, `olcSuffix` and
    `olcAccessLogDB`.
    """
    return ",".join(part.strip() for part in dn.split(",")).lower()


# ── The IO around it ──────────────────────────────────────────────────────────

def slapcat_config(config_dir):
    return subprocess.run(
        ["slapcat", "-F", config_dir, "-n", "0"],
        check=True, stdout=subprocess.PIPE, universal_newlines=True).stdout


def slapmodify(config_dir, ldif):
    with tempfile.NamedTemporaryFile(
            "w", suffix=".ldif", encoding="utf-8", delete=False) as fh:
        fh.write(ldif)
        path = fh.name
    try:
        subprocess.run(
            ["slapmodify", "-F", config_dir, "-n", "0", "-l", path], check=True)
    finally:
        os.unlink(path)
