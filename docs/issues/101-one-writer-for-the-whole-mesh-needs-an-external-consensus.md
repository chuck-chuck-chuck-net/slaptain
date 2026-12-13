---
id: 101
title: "One writer for the whole mesh needs an external consensus store (post-1.0)"
state: open
labels: []
created: 2026-12-08
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #101 One writer for the whole mesh needs an external consensus store (post-1.0)

ADR-055 gives each site one writer. One writer across every site of a mesh is
a different problem: some component has to decide, for all sites at once, which
pod holds the write role, and every other site has to agree, including while a
site is partitioned. That is distributed consensus, and slaptain does not
implement its own: no leader election between operators, no lease kept in a CR
replicated by hand, no quorum of our own invention. **No cross-site
orchestration starts without an external consensus store.**

The shape that would do it is the one Patroni uses for PostgreSQL:

- An external etcd (or another store with leases and linearizable writes),
  reachable from every site, holds one **lease** for the writer role per mesh.
- The site whose candidate holds the lease publishes the writer; every other
  site's write endpoint publishes nothing of its own. Across sites, clients
  reach the writer through a global service (Cilium Cluster Mesh or an
  equivalent), so one name resolves to the one writer wherever the client is.
- **Fencing:** a writer that loses its lease stops taking writes before the
  lease can be granted elsewhere. `olcReadOnly` is the lever that exists, and
  ADR-036 already makes the operator its only writer, so fencing would be a
  second input to that one predicate, not a second writer of the attribute.

What it changes in the model: delta-syncrepl still replicates every way, so a
fencing failure degrades to today's multi-writer merge (ADR-038), not to split
brain. Fencing buys the absence of conflicting writes. Correctness of the data
never depended on it.

Open before anyone builds it: what a site does while it cannot reach the store
(stop accepting writes, or keep its last answer for one lease term); how a lease
term relates to ADR-030's readiness delay and to client connection lifetimes;
whether the store's own placement (sites, quorum) is ours to document or the
user's. Not before 1.0.
