---
id: 113
title: "Adding a replicated database to a cluster with one read-write pod and read replicas wedges"
state: open
labels: [kind::bug, area::operator]
created: 2026-12-14
source: "an e2e run of the operator-upgrade spec, 2026-12-14"
---

# #113 Adding a replicated database to a cluster with one read-write pod and read replicas wedges

Observed once, not yet root-caused (docs/reconcile-loop-fixes.md applies when it is).

A SlapdCluster with `replicas: 1`, read replicas and `replication.enabled` ran;
a SlapdDatabase added afterwards never reached Running (8 min). The operator
logged:

    add accesslog DB cn=accesslog-<db>: LDAP Result Code 80 "Other":
      olcDbDirectory: value #0: invalid path: No such file or directory
    seed entry 0 ... 53 "Unwilling To Perform": operation restricted

The lead, read from the code: with one RW pod `NeedsAccesslogVolume()` is
false, so `databaseDirPaths` (operator/internal/controller/dirjob.go) creates no
accesslog directory, while the SlapdDatabase controller still adds an accesslog
database for the replicated database. The two disagree on whether a one-pod
site with read replicas replicates; the second error follows from the first.

Not established: whether the same shape fails when the database exists at
creation rather than added later, and which side is right (read replicas
consume from the RW pod, so an accesslog is plausibly needed).

Done: the mechanism demonstrated, the two sides agreeing, and an e2e adding a
database to that shape.
