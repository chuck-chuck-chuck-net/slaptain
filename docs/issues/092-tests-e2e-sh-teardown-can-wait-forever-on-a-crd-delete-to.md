---
id: 92
title: "`tests/e2e.sh teardown` can wait forever on a CRD delete — to investigate"
state: open
labels: []
created: 2026-12-03
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #92 `tests/e2e.sh teardown` can wait forever on a CRD delete — to investigate

Teardown uninstalls the operator, then deletes every slaptain CRD, with no
`--timeout`. A CR of those kinds anywhere on the cluster that still carries
the `database-cleanup` finalizer is then never released, and
`kubectl delete crd` waits on it indefinitely. Seen 2026-12-03 on a site that
held the two migration fixtures from the entry above: the cycle sat for
1 h 45 min until the finalizers were removed by hand.

The routine order works on a site that holds only the suite's own fixture —
those CRs go with the mesh release while the operator is still running. What
needs deciding is whether teardown should bound the wait (a timeout feeding
`teardown_stuck`, as the namespace delete already does) or refuse to delete
CRDs that still have instances outside its own namespace.
