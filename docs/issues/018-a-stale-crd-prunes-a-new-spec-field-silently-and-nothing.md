---
id: 18
title: "A stale CRD prunes a new spec field silently, and nothing notices"
state: open
labels: []
created: 2026-10-15
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #18 A stale CRD prunes a new spec field silently, and nothing notices

A cluster whose CRD predates a field accepts a `kubectl apply`/`patch` naming
it and **drops the field on the way in**: the API server prunes what the schema
does not know, the write reports success, and the only evidence is the
behaviour never changing. Every downstream reading says "the feature does
nothing" rather than "the field never arrived", which is a long way from the
cause.

Seen twice, on two clusters, a month apart:

- 2026-09, the measurement cluster: its CRD predated
  `spec.syncprovSessionlog` and `spec.syncprovCheckpoint`, and a `kubectl patch`
  naming either was accepted and pruned — found only by reading `cn=config`
  back and seeing the old attribute still there.
- 2026-10-15, on a single-site lab cluster: `spec.replication.syncprovSessionlogSource` did not reach
  the cluster through `e2e.sh setup`, for the reason in the entry below.

The entry below is one *instance* of this — Helm not re-applying `crds/` on an
upgrade — and fixing it fixes nothing on a cluster upgraded by any other route.
What is missing here is the general answer: how a CRD/operator version skew
gets *noticed*. Candidates, none decided: the operator comparing the served CRD
schema against the version it was built with and reporting the gap; the charts
refusing to install an operator newer than the CRD; `slctl inspect` carrying the
check, since it is the thing people run when a feature appears to do nothing.
