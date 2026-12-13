---
id: 55
title: "ReplicationConverged compares CSN sets ACROSS databases — structurally ~always False on a multi-DB cluster"
state: closed
closed: 2026-09-14
resolution: "DONE (2026-09-14)"
labels: []
created: 2026-09-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #55 ReplicationConverged compares CSN sets ACROSS databases — structurally ~always False on a multi-DB cluster

Fixed per database, together with the two sibling instances in the same
functions (query errors that only decorated the message; the peer verdict
computed from whichever database answered). New `replicationState:
PartiallyVerified` for a peer whose evidence is incomplete. Unit red-first on
both seams plus a live e2e red; see `docs/reconcile-loop-fixes.md` (2026-09-14)
and the ADR-008 amendment of the same date. The original entry follows for its
evidence.

**What:** `checkLocalCSNConvergence` (`slapdcluster_controller.go`) appends every
(pod × database) contextCSN set into one flat list and `csnConverged` compares
them all pairwise. Two databases have different CSN sets *by construction*
(independent write histories), so on any cluster with two replicated
SlapdDatabases the condition compares db1's CSNs against db2's and reads
`CSNsDiverged` with a meaningless "lag" — the age difference between two
different databases' last writes. Single-site included; the two-database
`example` fixture triggers it everywhere.

**Evidence (2026-09-13, while root-causing the db2 cross-site breakage):** a
run's backup spec recorded `SourceConverged=False (ClusterDiverged: …
CSNsDiverged … local CSN divergence: 372.8s lag across 3 pods (2 query
errors))`; the live lab showed `8.8s lag across 3 pods (1 query errors)` while
db1 was genuinely converged on all pods. 372.8 s and 8.8 s are db1-newest minus
db2-newest, not replication lag. The same flattening feeds
`checkPeerCSNConvergence`'s `localNewestTime`, so peer lag can also mix
databases; and a failing database's queries are silently `continue`d, so the
peer verdict is computed from whichever database answers.

**Impact:** every backup on a multi-database cluster records
`SourceConverged=False` regardless of health (ADR-014 amendment 2026-09-12
consumes this condition), and the designed-but-deferred `requireConverged` gate
would wait forever. The condition is a shipped status field reporting a falsehood.

**How:** converge per database — group CSN sets by database, a database is
converged when its own sets match across pods, the condition is the AND with a
per-database message. Red-first unit on the grouping (two healthy DBs' distinct
sets must read converged; one DB diverged across pods must not). Class: one
structure answering two questions — a per-database verdict flattened into a
per-cluster list. Separate fix by decision (2026-09-13): it visibly changes
backup `SourceConverged` semantics and deserves its own red-first pass.

---
