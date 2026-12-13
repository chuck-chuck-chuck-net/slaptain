---
id: 49
title: "A pod rebuilt while a peer site is unreachable gets no syncrepl stanzas"
state: open
labels: []
created: 2026-12-06
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #49 A pod rebuilt while a peer site is unreachable gets no syncrepl stanzas

**What:** while an external peer of a cluster cannot be resolved, the operator
withholds a database's whole `olcSyncRepl` set, the in-cluster stanzas
included (`PeerProvidersUndiscovered`, ADR-031 decision 6): the set is written
with one atomic `Replace`, so a set without that peer's links would delete
them from every pod. Pods that have stanzas keep them. A pod rebuilt during
the outage has none to keep, and gets none.

**Measured** on a three-site mesh, 2026-12-06, with one site's links cut and
one of its read-write pods rebuilt inside the cut: the operator logged the
withhold on every pass (162 lines in under eight minutes), the rebuilt pod's
data databases carried `olcReadOnly: TRUE` and no `olcSyncRepl` while its
neighbour carried four stanzas per database, and its first `olcSyncRepl`
modify came 11 s after the links returned. For the whole cut the pod was
empty and held by the authorship gate as `Behind` (ADR-036), which is the
gate reading the situation correctly.

**What it costs:** a site that is cut off from its peers and then loses a pod
does not restore its own redundancy until the partition ends. The pod is
Ready, answers searches from an empty database, and refuses writes.

**Not decided.** The withhold protects stanzas a pod has; a pod with no
stanzas has nothing a short set could delete, so an in-cluster-only set for
such a pod is the obvious candidate. It needs its own root-cause pass first:
what the later full `Replace` does to the in-cluster sessions, how a pod with
"no stanzas" is told from one whose read failed, and what ADR-036's witnesses
see while only part of the set is in place.

---
