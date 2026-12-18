---
id: 122
title: "A cluster with no Ready pod reports Bootstrapping, even after it ran"
state: closed
closed: 2026-12-18
resolution: "DONE (2026-12-18, ADR-061)"
labels: [kind::bug, area::operator]
created: 2026-12-17
source: "the #110 measurement, 2026-12-17"
---

# #122 A cluster with no Ready pod reports Bootstrapping, even after it ran

**Measured** (2026-12-17, v0.7.0, one-pod cluster): after an image change left
the only pod crashlooping, the SlapdCluster read `phase: Bootstrapping` and
`Ready=False NotReady: 0/1 replicas ready`, with no `PodsResponsive` condition.
The cluster had been Running for minutes before.

**Read from the code** (main, `slapdcluster_controller.go`):

- `setReadyPhase` maps `ready == 0` to `Bootstrapping` whatever happened
  before, and only `0 < ready < desired` to `Degraded`. So any cluster whose
  every read-write pod is down — a one-pod cluster with a bad image, or a
  whole fleet — announces itself as starting up.
- `PodsResponsive` (and `ReplicationConverged`) are evaluated only when
  `spec.replication.enabled` and `ready >= 2`. Below that the condition is not
  written at all: absent on a cluster that never reached two Ready pods, and on
  one that did, left at its last verdict (not measured).

#45 decided that a stuck pod is reported through standard signals, and the
phase is the first one a user reads. `Bootstrapping` points at patience, which
is the wrong advice.

**Proposed:** `Bootstrapping` only until the cluster has been Running once —
the evidence must come from an object the operator can read back: the
StatefulSet's `status.observedGeneration` and `currentRevision`, or a status
field the operator sets once. Thereafter zero Ready is `Degraded`. And decide
whether `PodsResponsive` below two Ready pods is removed or reported as not
assessed, instead of left standing.

**Done when:** a unit test on the phase decision goes red first for "ran once,
now zero ready"; an e2e takes a one-pod cluster to a non-pulling tag and sees
`Degraded`.

**Resolved (2026-12-18), ADR-061:** a write-once `status.formedAt` replaces the
StatefulSet-based evidence proposed above, which records no readiness history.
The phase reads it; `PodsResponsive` and `ReplicationConverged` are written on
every pass that reaches observation (ADR-030 and ADR-008 amendments). The
`formation` e2e failed on unchanged main for its stated reasons and passes with
the change.
