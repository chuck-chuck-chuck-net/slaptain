---
id: 77
title: "The rotation-aware read Service — deferred a third time, now on topology rather than on numbers"
state: open
labels: []
created: 2026-10-25
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #77 The rotation-aware read Service — deferred a third time, now on topology rather than on numbers

ADR-037's second amendment designs it (`adr-037`, "The reads") and
`docs/PURGE-ROTATION-PLAN.md` put it out of scope deliberately: reads go to the
read-only replicas **plus the current writer**. Nothing in the rotation work
built it, and reads still go to `<cluster>` (the whole read-write fleet) and
`<cluster>-readonly`, with no Service spanning both.

**Deferred again on 2026-10-25, and this time for a different reason.** The two
numbers the earlier entry waited on are no longer what blocks it; a topology
decision does.

## What changed: the contradiction is resolved

The earlier entry said to resolve this before sizing anything — slapload's
record says *"a purge stall blocks reads, not just writes"*, ADR-037 says reads
flow at ~75 % while writes block. Both measured.

They are **not in conflict**, and ADR-037 had already recorded the hole they
fall into (`adr-037`, Context): *"the controlled runs show writes stalling while
reads continue, the field reports full unresponsiveness. That discrepancy is
unresolved and it matters."* slapload is the third data point and the first
instrumented one, on the field side. Its record (`docs/FINDINGS.md`, and the
rules in its `CLAUDE.md`) adds the mechanism: a purge does not make reads
**fail**, it makes them **wait**, so the signal is dropped iterations, not
errors.

Mean capacity and tail behaviour are different quantities, and both readings
can be true at once: a pod can average ~75 % of its read throughput across a
purge window while containing multi-second intervals in which it serves
nothing.

## An arithmetic check nobody has closed

ADR-037 states *"Reads keep flowing at ~75 %"* bare in Context, with no run
cited and no scope declared. 75 % is exactly 3/4, which is also what a four-pod
fleet reports when one pod serves nothing — so the figure cannot be told apart
from a fleet aggregate by reading the ADR.

slapload's provider-vs-consumer pair is an independent route at it. Three
read-write providers served 220k ops/s; three read-only consumers served 224k —
98.2 %. For a three-pod fleet with staggered purges, expected fleet capacity is
`1 − (n·P/T)·(1−f)/n` where `f` is the purging pod's retained fraction. At
`t = 600 s`, `P ≈ 140 s`, `T = n·t`: `f = 0` predicts 92.2 % and `f = 0.75`
predicts 98.1 %.

If slapload's slot length and purge duration in that ramp were near those
values, the ~75 % is a **per-pod** property measured twice by instruments that
fail differently, and the two records never disagreed. **This needs that run's
`t` and `P` to close, and until it does neither side should quote 75 % as the
purging pod's read capacity.** All figures here come from one platform and are
not transferable; slapload's are its own.

## Why it is deferred anyway

The feature harvests read capacity from providers while dodging the purge. The
intended topology does not want it:

- **`n` stays small.** N-way multi-master grids want to be small, and the
  deployment shape is two read-write pods per site across three sites. Read
  scale-out is by **consumers**, not by adding providers.
- **Providers scale only for write capacity** — to satisfy `P < (n−1)·t` during
  bulk provisioning. Steady-state write rates are low; bulk windows run against
  an agreed write-rate ceiling, so a wider provider grid is an exception, not a
  growth path.

At `n = 2` the read-specific mathematics collapses onto the write mathematics:

- the band where writes are healthy and reads are structurally squeezed,
  `t < P < (n−1)·t`, is **empty**, because `(n−1)·t = t`;
- the recovery asymmetry scales as `n−1`, so it is a factor of one. Writes get
  `(n−1)·t − P = t − P`; reads get `t − d − P`. They differ only by the lead.

And the capacity it would harvest is **anti-correlated with write load**: `P`
grows with the write rate, so during the bulk windows that are the only reason
to widen the provider grid, the purge is longest and the one non-purging
provider is also the write target. A read path resting on that capacity loses
it exactly when it is needed.

Under "reads go to consumers", purge exposure on the read path is already zero
and `<cluster>-readonly` **is** the read Service. There is nothing left for the
hybrid to buy at this topology.

## Reopen on any of

- **Three or more read-write pods per site.** The empty band opens, the
  asymmetry becomes a factor of `n−1`, and the question is live again.
- **`readReplicas: 0` becoming a shape worth supporting for reads.** Then
  providers carry reads by necessity and exposure is `P/T` per pod with no
  alternative.
- **Consumers failing to carry the read load** for a reason other than their
  own thread pool — which is its own entry below and must be ruled out first,
  since per-pod read capacity is currently a config default rather than a
  hardware property.

## If it is ever built

It is **one parameter, not two designs.** Exclude the purging pod for `m` slots:

- `m >= ceil((d+P)/t)` is forced — a pod still purging cannot be re-admitted;
- `m = 1` is "every pod that is not purging", maximum read capacity;
- `m = n−1` is ADR-037's stated default, RO replicas plus the current writer.

Two further notes for whoever picks it up. A Service selector is label
*equality*, so "not pod-k" is not expressible — it needs an operator-written
pod label driven by the grid (a write to Pod objects, not to the pod template,
so it rolls nothing; whether the StatefulSet controller reconciles such a label
away is unverified). And the read lead wants to sit **just above** the client
connection TTL rather than comfortably above it, the opposite of the write
lead, because every second of lead comes out of the trailing margin
`t − d − P`, which is what absorbs the just-purged pod's replication catch-up.

## Also parked with it

- `slotsFromWriteToPurge: 2`, the cooldown slot — only meaningful at `n >= 3`,
  and every measured arm so far has been 2+2. Unknown rather than guessed.
- Upstreaming the `logpurge` phase patch. It is ours and local; the packaging
  fork carries it.
- **Documentation, which survives the deferral.** `docs/PURGE-ROTATION.md`
  tells a client *"Reads stay on `<cluster>` (or `<cluster>-readonly`)"* — two
  names and no guidance. Under the topology above the answer is
  `<cluster>-readonly` whenever `readReplicas > 0`, and a load generator that
  defaulted to the read-write Service read from providers while consumers sat
  idle for a full day of runs before a dashboard showed it. Say which name, and
  say why.
