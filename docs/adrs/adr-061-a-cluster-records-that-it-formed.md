# ADR-061: A cluster records once that it formed, and nothing acts on the record

**Status:** Accepted (2026-12-18; built, e2e red on main and green on the change, in CI and on a three-site mesh)
**Date:** 2026-12-17

## Decision as it stands (2026-12-18)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **`status.formedAt` records the first time every desired read-write pod of
  the cluster was Ready.** Written once, under its own field manager, after an
  uncached read confirms it is unset; the main status apply never carries it, so
  it cannot drop it. A cluster that has never had all its pods Ready at once has
  not formed, however long it served short.
- **It is a record of an event, not derived state.** Whether a cluster has ever
  formed cannot be recomputed from live objects. Precedent: a `SlapdDatabase`'s
  `status.dataObserved` latch (ADR-012 amendment 2026-09-14), memory of
  presence that is never an input to any write.
- **The phase reads it.** `Bootstrapping` only while `formedAt` is unset; after
  that, a cluster short of Ready pods is `Degraded`, also at zero. `Running` is
  unchanged. Every path that sets the phase from the ready count — the normal
  pass and the TLS gate (ADR-029 amendment of the same date) — goes through
  `setReadyPhase`, which writes phase and `Ready` together.
- **Nothing acts on it.** No reconcile decision, no write to slapd, no seed,
  restore or authorship decision branches on `formedAt`. Its readers are the
  phase, `slctl inspect` and people. The phase does gate — four controllers wait
  for `Running` — but none tells `Bootstrapping` from `Degraded`, so moving a
  cluster between those two moves no gate.
- **Per site.** On a mesh each site records its own formation; there is no
  mesh-wide record (ADR-028: a mesh has no single writer).
- **Rejected:** inferring formation from the previous `status.phase` (other paths
  overwrite it: `Error`, `Restoring`); a condition that only ever turns `True`
  (a condition is meant to change); evidence from other objects, including the
  databases' `dataObserved` (per database, absent without a database, a
  cross-object read for the phase); carrying the field in the main status apply
  (a stale read drops it).
- **Status:** accepted 2026-12-18; built in #122.
- **Related:** ADR-001, ADR-004, ADR-008, ADR-012, ADR-025, ADR-028, ADR-029,
  ADR-030, ADR-031, ADR-036; #122.

## Context

`setReadyPhase` decides the phase from the ready count alone: no Ready
read-write pod is `Bootstrapping`, some is `Degraded`, all is `Running`. A
cluster that ran for months and then lost every read-write pod — a one-pod
cluster on an image that does not start, or a fleet taken down together —
therefore reports that it is starting up. Measured 2026-12-17 with the v0.7.0
images: a one-pod cluster crashlooping after an image change read
`phase: Bootstrapping` (#122). After #45 decided that a stuck pod is reported
through standard signals and not healed, the phase is the first of those
signals, and `Bootstrapping` advises patience.

The cluster used to know. Until ADR-004 (2026-04-19) `SlapdCluster` carried
`status.bootstrapComplete`, which recorded that the operator had seeded the
directory. ADR-004 moved the seed to each `SlapdDatabase` (`seedApplied`,
`restoreApplied`) and dropped the cluster-level field without a successor;
`slctl inspect` has since inferred "bootstrap complete" from `phase == Running`,
so a formed cluster that is short of pods reports a bootstrap warning.

The TLS gate already decides differently: while TLS blocks reconciliation, a
cluster whose StatefulSet exists is `Degraded` when short, never
`Bootstrapping`. The code disagrees with itself.

## Options considered

1. **The previous `status.phase` as the record.** No API change: once `Running`
   or `Degraded`, stay out of `Bootstrapping`. Rejected: the phase is a summary
   of the present and three other paths overwrite it — a failed mesh resolution
   writes `Error`, a restore writes `Running` and then `Restoring`. A cluster
   that ran, lost its mesh resolution and came back with no Ready pod reads
   `Error` as its history, which cannot say whether it ever formed; a new
   cluster that hit `Error` before its first Ready pod reads the same. History
   inferred from something that is not history is wrong in exactly the
   transitions that matter.
2. **A condition that turns `True` once** (`Formed`, `Initialized`). Rejected:
   a condition describes a state that can change, with a `lastTransitionTime`
   for when it did. One that can never turn `False` is a timestamp spelled as a
   condition; a reader cannot tell "formed" from "this condition is a record",
   and tools that treat `False`/`Unknown` as the interesting values learn
   nothing from it.
3. **Evidence from other objects.** StatefulSet status carries counts and
   revisions, not history; PVCs record that storage exists, not that a pod
   served from it; a `SlapdDatabase`'s `seedApplied` is per database and set
   only at the founder site (ADR-025). The nearest is `dataObserved`, set once a
   database's root entry was seen on any pod: it is per database, a cluster
   without a database has none, and the phase would read across objects to use
   it. It also answers a different question — data was seen — than whether the
   fleet was ever whole. Rejected.
4. **A write-once timestamp in status, carried by the main apply.** Rejected:
   `applyStatus` applies the status read in the pass, and a read older than the
   write that set the field omits it, so server-side apply removes it — "never
   cleared" would be false.
5. **A write-once timestamp under its own field manager.** Chosen.

## Decision

1. **`status.formedAt` (`metav1.Time`)** is set on the first pass in which the
   operator observes `readyReplicas >= spec.replicas` on the read-write
   StatefulSet. Read-only replicas do not count: formation is about the
   read-write fleet the phase already counts. Named gap: a three-pod cluster
   that served on two for months and never had its third has not formed, and
   reads `Bootstrapping` if it falls to zero. Formation means the fleet was
   whole once; serving short is not that.

   **How it is written.** When a pass would set it, the operator re-reads the
   object uncached; if `formedAt` is still unset, it applies a status patch that
   contains `formedAt` and nothing else, under a field manager of its own
   (`slaptain-formation`). The main status apply blanks the field, so the main
   manager never owns it and its omission removes nothing: server-side apply
   removes a field only for the manager that owned it. One uncached read and one
   write in a cluster's life. The pass that writes it also sets it in memory. A
   later pass whose cache read predates the write sees it unset; at zero Ready
   that pass reads `Bootstrapping` once, and the next corrects it. The stamp is
   taken on the normal pass only, not in the TLS gate. The formation apply needs
   no forced ownership: it writes only after the uncached read shows no owner.
   A failed write is logged and retried on the next pass; it never blocks the
   main status apply.
2. **Why status may hold it.** Status describes what the operator observed
   (ADR-031 §7). Most of it is re-observed every pass and must not be kept as
   memory: a stale read would carry an old answer forward. An event that
   cannot be re-observed — "every pod was Ready at T" — is different in kind,
   and recording it is the only way to know it later.
3. **The phase** is `clusterPhase(formed, ready, desired)`:

   | formed | ready | phase |
   |---|---|---|
   | no | 0 | `Bootstrapping` |
   | no | 0 < ready < desired | `Degraded` (as today) |
   | yes | 0 | `Degraded` (was `Bootstrapping`) |
   | yes | 0 < ready < desired | `Degraded` |
   | any | ≥ desired | `Running` |

   Both the normal path and the TLS gate call `setReadyPhase`, which writes
   phase and the `Ready` condition from the defaulted desired count — the TLS
   gate in both its branches, with zero Ready when the StatefulSet is absent.
   That changes ADR-029's gate in two cases — a never-formed cluster with a
   StatefulSet reads `Bootstrapping` at zero Ready, not `Degraded`; a formed
   cluster whose StatefulSet is gone reads `Degraded`, not `Bootstrapping` —
   and makes it write `Ready`, which it left standing; ADR-029 is amended
   accordingly. The restore machine
   and a failed mesh resolution keep setting their own phases (`Restoring`,
   `Running` during preflight, `Error`).
4. **Nothing acts on it.** This is the constraint that makes the record safe.
   A record of the past gates nothing that writes. A rebuilt site's fresh CR
   must not be able to answer "go ahead" from its own memory (ADR-036 rejected
   `status.dataObserved` as an input for this reason), and a one-shot flag that
   gates an action leaves no path back when its premise breaks. The seed stays
   with `spec.seed.site` and `seedApplied` (ADR-012, ADR-025), writability with
   the ADR-036 hold, idempotency with ADR-001's records. The phase does
   gate: the database, schema and backup controllers and the write rotation
   wait for `Running`. None distinguishes `Bootstrapping` from `Degraded`, so
   this decision moves no gate.
5. **Losing the record is harmless.** A CR recreated or restored without its
   status (a wipe under ADR-012 deletes CR and PVCs together; a backup tool may
   drop status) has no `formedAt` and reads `Bootstrapping` until its next full
   readiness sets it again — which is what every cluster reads today. A stale
   CRD prunes the field: the same, permanently, until the CRD is applied —
   and every fully Ready pass repeats the uncached read and the formation
   apply, because the pruned field always reads unset.
6. **`slctl inspect`'s bootstrap check reads `formedAt`** instead of the phase.

## Consequences

- A formed cluster with no Ready read-write pod reports `Degraded`. Its users
  see one cluster phase they could mistake for start-up go away; scripts that
  waited for `Bootstrapping` to end see `Degraded` instead in that case.
- The status gains a field users can read: when the cluster first formed.
- The API gains a status field: `make operator-manifests`, the CRD and its chart
  copies in one commit, and `operator-crd-apply` on upgrade (already in the
  procedure). No pod template changes, no data-plane epoch.
- The field has two writers by design: the formation apply sets it, the main
  apply never carries it. A future status writer under the main manager cannot
  drop it; one under the formation manager must not exist.
- One-pod restarts and the scale-up after a restore of a formed cluster now
  pass through `Degraded` instead of `Bootstrapping`. Intended.
- Clusters that exist at upgrade get `formedAt` on their first fully Ready pass
  after the upgrade, stamped with that time, not their real formation.

## Related

- ADR-001 — records in status that make a step idempotent; `formedAt` is not
  one of them and gates nothing.
- ADR-008 — decision 2: a verdict without evidence does not stand; #122's
  companion fix applies it to the conditions the CSN gate left standing
  (ADR-008 and ADR-030 amendments 2026-12-17).
- ADR-004 — removed `status.bootstrapComplete`; this restores a cluster-level
  record with a narrower meaning.
- ADR-012, ADR-025 — the seed's records, which this does not touch.
- ADR-028 — no mesh-wide writer; the record is per site.
- ADR-029 — the TLS gate's phase, amended to go through `setReadyPhase`.
- ADR-030 — what Ready means; its amendment of the same date settles
  `PodsResponsive` below two Ready pods.
- ADR-031 §7 — status is observation; a whole-status apply drops what the
  applier does not carry.
- ADR-036 — `status.dataObserved` rejected as an input; the same reason keeps
  `formedAt` out of every decision.
