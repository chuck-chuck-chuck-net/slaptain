---
id: 24
title: "Preserve an unresolved peer's stanzas instead of withholding the whole pass"
state: open
labels: []
created: 2026-10-05
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #24 Preserve an unresolved peer's stanzas instead of withholding the whole pass

ADR-031 M4b withholds a database's entire stanza convergence when any external
peer fails to resolve, in-cluster stanzas included, because a set omitting that
peer is a deletion under the atomic `Replace`.

The coordinate makes something better possible: `ridcoord.Decode` recovers the
peer site from any stanza's rid, so the operator could read the pod's current
`olcSyncRepl`, keep the stanzas whose rid decodes to the unresolved peer's
remote slot, and `Replace` with the union — converging everything else while
deleting nothing. A permanently broken peer would then stop costing in-cluster
replication.

**Not taken in M4b** because it introduces a dependency on decoding live
`cn=config` state, and M4b lands immediately before the design's first contact
with a real slapd. Revisit after M5.

---
