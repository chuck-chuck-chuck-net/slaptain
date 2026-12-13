---
id: 91
title: "e2e-migration.sh's teardown deletes every slaptain CRD on the cluster"
state: open
labels: []
created: 2026-12-02
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #91 e2e-migration.sh's teardown deletes every slaptain CRD on the cluster

`teardown_all` (and therefore `all`) deletes the `slapdclusters`,
`slapddatabases` and `slapdschemas` CRDs, which deletes every resource of
those kinds in every namespace. It also installs the operator as release
`slaptain` in `slaptain-system`, the release `tests/e2e.sh` uses for the
mesh fixture, with no site name. So running it on a site that holds anything
else either destroys that or replaces the site's operator.

Harmless only while it runs on an otherwise empty cluster. It has to be
scoped (own namespaces only, no CRD deletion, and a shared operator or one of
its own) before it can run as part of a routine suite on a mesh site.

Seen 2026-12-03: the run it made on 2026-12-02 left both of its fixtures on
the site, `SlapdDatabase`s with their finalizers, PVCs, Secrets and a NodePort
Service each. The next `tests/e2e.sh` cycle there hung in teardown (entry
below) and then failed setup because `slaptain-external` still held NodePort
30389.
