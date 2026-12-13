---
id: 33
title: "A one-replica replicated cluster never gets its accesslog directory"
state: open
labels: []
created: 2026-10-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #33 A one-replica replicated cluster never gets its accesslog directory

Observed once, on a throwaway cluster on the three-site lab (2026-10-08, data plane
0.3.0, operator sha-69e1981): `replicas: 1`, `readReplicas: 1`,
`replication.enabled: true`, one SlapdDatabase with `replication.deltaSync: true`.
The data database came up on both pods. The accesslog database never did. Every
ADD of `cn=accesslog-<db>` on the RW pod failed with

    LDAP Result Code 80 "Other": olcDbDirectory: value #0: invalid path: No such file or directory

and the operator went round a loop: "creating per-database directories", a mkdir
Job that completes, the ADD, the same error. About 20 rounds in seven minutes, with
the SlapdDatabase stuck at `Degraded`, `Ready=False/PartiallyApplied` ("applied to
1 pods, 1 failed or pending"). `/accesslog/<db>` evidently never exists where slapd
looks. The same shape with `replicas: 2` came up clean, accesslog included.

*Cause unconfirmed.* Not investigated. The candidates are whether the accesslog
volume is mounted at all when replication is configured but inactive
(`replicas: 1`), and what the mkdir Job writes into in that case. Nor is it settled
which side is wrong: should a one-replica cluster want an accesslog database, or
should it get the directory?
