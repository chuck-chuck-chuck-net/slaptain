---
id: 95
title: "The slapd images ship `libsasldb.so` without the `libdb` it needs"
state: open
labels: []
created: 2026-12-07
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #95 The slapd images ship `libsasldb.so` without the `libdb` it needs

`/usr/lib/<arch>/sasl2/libsasldb.so` is copied into the slapd runtime images with the other
Cyrus SASL plugins, but its `libdb-5.3.so` is not: run through the image's own loader it fails
with `libdb-5.3.so: cannot open shared object file`. Cyrus SASL skips a plugin that does not
load, so nothing fails visibly; a deployment that configures the `sasldb` auxprop gets no
sasldb. Found by the ADR-054 loader gate, which is scoped to programs and slapd modules for
that reason. Present before ADR-054. Either stage the plugins' dependencies (adds
`libdb5.3t64`) and widen the gate to the plugin directory, or stop shipping `libsasldb.so`.
