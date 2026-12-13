# ADR-055: A single writer, held by one pod until that pod cannot take writes

**Status:** Accepted 2026-12-13 (was Proposed): shipped in v0.7.0; e2e `single_writer_test.go` green in the v0.7.0 three-site run (132/0). One writer per site; a mesh-wide writer stays open.
**Date:** 2026-12-08

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **`spec.singleWriter.enabled`** (`*bool`, unset = off) publishes
  `<name>-write` selecting exactly one read-write pod. Per site; tier 1.
- **The writer is sticky.** It stays while eligible (`eligibleForWrites`:
  Ready, not terminating, no ADR-036 hold, ordinal below `spec.replicas`);
  else the lowest eligible ordinal, with no return. The selector is the record.
- **A move is routing, not promotion:** nothing is fenced, writes on a held
  connection stay legal. No eligible pod leaves the selector where it is.
- **Reported** as `SingleWriterSelected` (`True/Selected`,
  `False/NoEligibleWriter`); each move logged once.
- **Composes with `PurgeOnly`; with `PurgeAndWrite` or `WriteOnly` it is
  refused** as `WriteEndpointDeclaredTwice`, judged on the declaration.
- **Off widens `<name>-write` to the fleet**; never deleted, never created
  unasked.
- **Rejected:** a hand-written Service (outage when pod-0 goes, blind to the
  hold); a `Pinned` rotation mode; holding on the declared pod; return-to-home;
  a mesh-wide writer (needs an external consensus store).
- **Status:** Accepted 2026-12-13 (was Proposed): shipped in v0.7.0; e2e `single_writer_test.go` green in the v0.7.0 three-site run (132/0). One writer per site; a mesh-wide writer stays open.
- **Open:** a mesh-wide writer; the same-count NotReady case is reasoned only.
- **Related:** ADR-013, ADR-026, ADR-028, ADR-030, ADR-035 to ADR-039.

## Context

A slaptain cluster is multi-master: every read-write pod accepts writes, and
delta-syncrepl merges what they accept (ADR-038). That is the replication
model. It is not a recommendation to write everywhere.

The deployment we recommend is **one writer**. Three things favour it:

- **No conflicting writes.** Two pods that modify one entry within a
  replication round trip are merged per attribute by deltaMPR (ADR-038): where
  both changed the same attribute, one change survives and the other is gone,
  and nothing reports it. One writer has nothing to merge.
- **ADR-036's exposure shrinks to one pod.** A rebuilt pod that has not
  recovered its own authorship is short exactly the entries it wrote. A pod that
  never took a write has nothing of its own to lose, so only the writer's
  rebuild depends on the gate.
- **It is the arm the purge was measured against.** ADR-037's baseline is a
  pinned writer. The cost of a purge on the write path is known for this shape
  and for no other.

What the operator offers today does not express it:

| Endpoint | Selects | As a write endpoint |
|---|---|---|
| `<name>` | every ready read-write pod | Spreads connections over the fleet: multi-writer |
| `<name>-headless` | every pod, ready or not (ADR-030) | Per-pod DNS for the operator. Not readiness-gated, so a frozen pod keeps its address |
| `<name>-write` | one pod, **only while `spec.rotation` moves it** (ADR-037) | A rotating writer: experimental, and two of its three modes need the patched image |

`spec.rotation.mode: WriteOnly` runs on a pure build, but it moves the writer
at every slot boundary, which is the opposite of what is wanted here.
`PurgeOnly` keeps the endpoint still only by widening it to the whole fleet.

A user can write their own Service selecting
`statefulset.kubernetes.io/pod-name: <name>-0`. It is readiness-gated, but when
pod-0 is gone it selects nothing, and a Service that selects nothing is a total
write outage. Nothing reports it and nothing moves it.

## Options considered

| Option | Why not |
|---|---|
| Document the hand-written Service | Ships the outage with the recipe. And it ignores ADR-036: the authorship gate's hold makes a pod refuse writes, and a hand-written selector keeps pointing at it. |
| A fourth `spec.rotation.mode` (`Pinned`) | Rotation is about the purge schedule, and its other fields (`slotLength`, `slotsFromWriteToPurge`, `leadTime`) mean nothing for a writer that does not move. A cluster that wants one writer would have to turn on a feature named for the purge, which is tier 2, to get a feature that is not. |
| Hold the selector on the declared pod and report when it is gone | Turns every loss of that pod into a write outage until a human acts. In a single-master system that is the price of fencing. Here it buys nothing (decision 3). |
| Move back to the lowest ordinal when it returns | A second move for every failure, at a moment chosen by the returning pod's readiness, and it brings writes back to a pod that has only just recovered. |
| A mesh-wide single writer | Needs every site to agree on one writer, including while a site is partitioned. That is distributed consensus, and slaptain does not build its own: operator fan-out to peer clusters is already rejected (ADR-028, ADR-026 R2), and no cross-site orchestration starts without an external consensus store with leases and fencing (`docs/BACKLOG.md`, post-1.0). Until then the writer across sites is chosen by whatever clients use to pick a site: DNS, a load balancer. Each site's operator provides the per-site writer that choice points at. |

## Decision

1. **`spec.singleWriter.enabled`** (a `*bool`, unset means off) publishes
   `<name>-write` selecting exactly one read-write pod. The name stays: clients
   that followed the rotating endpoint keep the same Service, and there is one
   write endpoint per cluster whichever policy drives it.

2. **The writer is sticky.** Each pass reads the pod the Service currently
   selects. If that pod is eligible it stays. If not, the writer becomes the
   lowest-ordinal eligible pod. A new endpoint starts on the lowest-ordinal
   eligible pod. A writer at or beyond `spec.replicas` (after a scale-down) is
   not eligible. The Service's own selector is the record; there is no status
   field to keep in step with it.

   Eligibility is the rotation's, unchanged (`eligibleForWrites`): Ready, not
   terminating, and holding none of the cluster's databases under ADR-036's
   authorship gate. A pod missing from the readiness reading is not eligible.

3. **A move is a routing change, not a promotion.** Every read-write pod is a
   provider in every mode; nothing is promoted and nothing has to be fenced. A
   connection established to the old writer keeps writing there until it
   closes (a Service does not re-wire an established flow, ADR-037 seventh
   amendment), and those writes are legal and replicate like any other. For the
   overlap the cluster is briefly multi-writer, which is what it always is.
   That is why moving is safe here when it would not be for a single-master
   database.

4. **No eligible pod leaves the selector where it is.** Same rule as the
   rotation: a Service selecting nothing is a total write outage, while one
   selecting an unready pod has no endpoints and starts working the moment the
   pod comes back.

5. **It is reported** as the condition `SingleWriterSelected` on the
   SlapdCluster: `True/Selected` naming the pod, `False/NoEligibleWriter`
   naming why each pod was passed over. Every move is logged once, naming the
   pod it left and why.

6. **It composes with the purge, not with the rotating endpoint.** With
   `spec.rotation.mode: PurgeOnly` the purges are staggered and the single
   writer stays put, which is ADR-037's pinned-writer arm. With `PurgeAndWrite`
   or `WriteOnly` two policies would drive one Service; that is refused as
   `WriteEndpointDeclaredTwice` on both `SingleWriterSelected` and
   `WriteEndpointRotating`, and neither moves the endpoint, the same treatment
   as `ScheduleDeclaredTwice`. The rotation's purge half keeps running
   (`RotationConfigured` stays True). The conflict is judged on what is
   **declared** (`spec.rotation.enabled` with a mode other than `PurgeOnly`),
   not on whether the rotation is currently in force: a rotation refused for
   another fault would otherwise hand the endpoint to the single writer and
   take it back the moment the fault is fixed.

7. **Turning it off widens `<name>-write` to the fleet**, as the rotation
   does. It is never deleted (clients were told to follow it) and never created
   for a cluster that did not ask (an operator upgrade adds nothing, ADR-035's
   reading of ADR-013).

8. **Tier 1 (ADR-039).** It needs no patch, so it is available on the pure
   build and on `-ol26`. The charts offer it, `slapd-mesh` included, and the
   e2e covers it before it is called validated.

## Consequences

- **Failover time is readiness time.** A move follows the pod's Ready
  condition, so a frozen writer is replaced after the readiness probe's 60 s
  (ADR-030), and a deleted one as soon as it is terminating. No new watch or
  timer is needed. Every case changes something the controller already
  watches: a terminating pod leaves the StatefulSet's `currentReplicas` and
  `updatedReplicas` at once, a NotReady pod lowers `readyReplicas`, and an
  authorship hold changes a SlapdDatabase's status. Measured on a single site:
  a deleted writer was replaced in about 1 s, while the pod still read Ready; a
  frozen one 3 s after `readyReplicas` dropped. The one case with an unchanged
  count, the writer going NotReady while another pod becomes Ready in the same
  StatefulSet sync, leaves the cluster below its desired ready count, so the
  10 s requeue of a Degraded cluster bounds it (reasoned, not reproduced).
- **The condition can trail the selector by one pass.** The Service is applied
  during the pass and the condition written at its end; a frozen writer showed
  the new selector about 20 s before `SingleWriterSelected` named it. The
  selector is the truth.
- **Clients must re-dial** to follow a move, the precondition ADR-037 already
  states for the rotation. A pooled connection to a writer that went away
  fails and reconnects to the new one. A connection to a writer that is alive
  but unready keeps writing to it until it closes; that is the overlap
  decision 3 accepts.
- **One writer is per site.** On a mesh each site has its own `<name>-write`.
  One writer for the whole mesh is the clients' choice of site today, and an
  external consensus store later, never one of our own.
- **The rebuilt writer comes back read-only and is not chosen.** ADR-036 holds
  it, eligibility skips it, and stickiness keeps the writer where it moved to
  after the hold is released.
- **The rotation's code is reused, not forked:** readiness reading,
  eligibility, the Service shape and its retirement. What is new is the
  selection rule (sticky, lowest ordinal) and the condition.
- **e2e**, red first: the endpoint selects exactly one pod; deleting the writer
  moves it to the lowest eligible ordinal; a pod held by the authorship gate is
  skipped; the returning pod does not get the writer back; `PurgeOnly` keeps
  the writer still; `WriteOnly` together with this is refused; turning it off
  widens rather than deletes.
- **`<name>-write` does not say "single".** It is kept because the rotating
  endpoint already published the name to clients.

## Related

- ADR-013, ADR-035: an operator upgrade adds no endpoint to a cluster that did
  not ask for one.
- ADR-026, ADR-028: no site decides for another.
- ADR-030: readiness means slapd answers, and the 60 s it takes to say it
  does not.
- ADR-036: the authorship gate, which decides eligibility and limits what a
  rebuild can lose to the writer.
- ADR-037: the rotating write endpoint, whose Service, eligibility and
  retirement this reuses; its pinned-writer arm is this ADR's purge baseline.
- ADR-038: delta-syncrepl merges conflicting writes per attribute, which is
  what a single writer avoids.
- ADR-039: the tier this is offered at.
