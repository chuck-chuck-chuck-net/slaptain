# ADR-057: Each pod purges its accesslog on its own slot of an absolute grid, and the write endpoint moves ahead of the purge

**Status:** Proposed — as ADR-037 was: implemented, measured and released as an
ADR-039 tier-2 surface. A consolidation does not decide acceptance.
**Date:** 2026-12-13
**Supersedes:** ADR-037

## Decision as it stands (2026-12-13)

ADR-037 keeps the history and the reasoning; this record is the decision.

- **Each read-write pod purges at its own phase `k·t`** on an epoch grid of
  period `T = n·t` (`n = spec.replicas`, declared; `t = slotLength`, required,
  no default), and `<name>-write` selects a pod that is not purging.
- **The phase is our patch's third `olcAccessLogPurge` value**: it needs
  `select.flavour: slaptain`; a pure build gets the two-field value and
  `PurgePhaseUnsupported`.
- **`leadTime` moves the endpoint `d` before each boundary**, a lookahead only.
  Feasible band `τ ≤ d ≤ (n−1)·t − P`, closing as the write rate rises; the
  operator enforces only `0 ≤ d < (n−1)·t`. No default.
- **Clients must re-dial**; the endpoint is a recommendation, and off widens it.
- **The schedule is the cluster's**, form A `accesslogPurge.interval` (`24h`) or
  form B `rotation`, never both; a database declares only `retention` (`168h`).
- **Modes** `PurgeAndWrite` (unset, the only one measured end to end),
  `PurgeOnly`, `WriteOnly` (no patch). All ADR-039 tier 2; composes with ADR-055
  only in `PurgeOnly`.
- **Every unusable setting is reported, never ignored**; journals always stay
  bounded. `olcReadOnly` stays ADR-036's; the purge is unconditional.
- **Rejected:** a shorter interval, staggering as a writer fix, `olcReadOnly` as
  lever, quiescence gating, delete-and-re-set phase, the per-database interval,
  the ascending walk. Pacing is parked on ITS#10597.
- **Status:** built; unit and single-site e2e; consolidated API run on a
  three-site mesh; load figures `n = 2` only, `leadTime` on one site only.
- **Open:** `n ≥ 3`; `PurgeOnly` read capacity; `WriteOnly` as an arm; `r` at
  production purge sizes; any 2.7 load arm.
- **Related:** ADR-013, ADR-024, ADR-036, ADR-037, ADR-039, ADR-040, ADR-052, ADR-055.

## Context

`accesslog_purge()` collects every expired journal entry with one uncapped
search and deletes them in an unpaced loop, each delete its own transaction.
Each delete takes the accesslog environment's single LMDB writer, and every
client write appends its own log entry to that same environment. So **a
provider's purge blocks that provider's writes**, while its reads keep flowing
at ~75 %.

The fraction of wall clock a provider spends purging is
`duty = write rate / delete rate`. The interval does not appear: halving it
halves each batch and doubles the frequency. Scheduling alone therefore cannot
remove the stall from a provider that takes writes; the lever is moving the
purge off the write path.

Every provider logs every write, including the ones it receives by syncrepl,
while only the inactive ones may purge. With `n` providers in an even rotation
the capacity condition is `w ≤ r·(n−1)/n`, for write rate `w` and delete rate
`r` measured on the deployment's own storage. Above it the journals grow
without bound however the purges are scheduled.

A second, independent reason for moving the writer: a provider that never takes
a local write never advances its own sid in `contextCSN` (ADR-036; the ITS#9580
dormancy class of ADR-008's amendment). Rotating the endpoint keeps every sid
advancing. That argument does not depend on the purge and has never been
measured as its own arm.

The purge schedule is **not** a lever on ITS#9398. `accesslog_purge()` cannot
write `minCSN` without deleting (`accesslog.c:679-691`, `:752`), and what moves
`minCSN` past the durable `contextCSN` is `accesslog_response` on the first
logged write of a serverID (`:2113-2159`), with no sweep. The purge half of this
feature is a write-stall mechanism and nothing else.

**Which binary.** ADR-037's original measurements ran on the `-ol26` pair
(`slapd 2.6.10+dfsg-1`). The two purge loops differ where this question lives:
with pacing unconfigured 2.7 calls `ldap_pvt_thread_yield()` after every delete
and 2.6.10 never does. ADR-037 reads as if the 2026-10-20 arms ran on the patched 2.6 build
(`2.6.10+dfsg-1+slaptainphase1`, with the 2.7 purge-timing log line backported),
but does not state it, and the record cannot settle it now. Treat the binary of
those arms as unrecorded. The same holds for the client connection lifetime `τ`
of the eleventh amendment's arms: ADR-037 gives 20 s, `docs/PURGE-ROTATION-PLAN.md`
and the `slotsFromWriteToPurge` CRD comment give 60 s, which is the twelfth
amendment's value. Where a decision depends on either, it is re-measured, not
inferred. ADR-037 records no load figure measured on a 2.7 build; the mechanism
carries across, the numbers are not known to be 2.7's.

## Decision

### 1. The grid

- `n = spec.replicas`, **declared, never observed**. `n` fixes `T`, and `T` is
  written into every pod's `cn=config`; deriving it from readiness would rewrite
  the fleet's configuration on one transient restart (ADR-013). Readiness
  belongs in writer selection, which persists nothing.
- `t` is declared and `T = n·t` is derived. Scaling then leaves every existing
  phase alone and gives the new pod `n·t`; only the interval moves, and changing
  an interval does not move a phase.
- Pod `k` purges at phase `k·t`, counted from the Unix epoch. Nothing drifts:
  dispatch latency does not accumulate, an overrun lands on the next grid slot,
  and a restarted pod rejoins its own slot.
- **Databases align.** A pod purges all of its journals at its own phase, so its
  disturbance is one window in the slot where it is not writing.
- The value written is `olcAccessLogPurge: <retention> <interval> <phase>`, the
  per-(pod, database) composition of three owners (ADR-024 R6): the database's
  retention, the cluster's interval, the derived phase. Times are emitted as
  `hh:mm:ss` or `ddd+hh:mm:ss`.
- A phase is written over LDAP to a running slapd only. `slaptest` conversion
  drops the third value (`li_phased` is set only under `SLAP_SERVER_MODE`), so
  nothing may persist a phase through an offline conversion.

### 2. The write endpoint

- `<name>-write` selects one read-write pod by
  `statefulset.kubernetes.io/pod-name`, on the same ports and `spec.service.type`
  as `<name>`, applied by SSA. Reads stay on `<name>` or `<name>-readonly`.
- At writer slot `s` the target is the pod that purges `v` slots later,
  `(s+v) mod n`, where `v` is `spec.rotation.slotsFromWriteToPurge`: a signed
  displacement taken mod `n`, default `+1` ("purge the slot after writing").
  `-1` is the same pod as `n−1` and survives a scale event. The rule is
  `v mod n ≠ 0`.
- **Eligibility** (`eligibleForWrites`): the pod is Ready, read per pod from a
  Pod list (absent is not ready), and not held read-only by ADR-036. Decision 4's
  further promotion terms in ADR-037 (purge backlog, replication lag, recent
  absence) are not built; the predicate is the seam where they would go, and
  nothing derived from client behaviour may join it.
- **Fallback walk** (`writeTarget`): candidates `(v + k·sign(v)) mod n` for
  increasing `k`, skipping `≡ 0`, until every non-zero offset has been offered.
  Only if none is eligible is the purging pod taken ("writes continuing badly
  beats writes not continuing", the `n = 2`, one-pod-down case). If nothing is
  eligible the selector is left where it is: a Service selecting nothing is a
  total write outage.
  **As wired**, the rotation gate hands `writeTarget` `v` already normalised
  into `[1, n−1]`, so the sign is gone before the walk reads it and a negative
  `v` degrades in ascending order like its positive spelling. At `n = 2` the two
  are identical.
- The requeue is the next **writer move** (`nextWriterMove`, one lead before the
  next boundary), merged with the controller's own cadence at the end of the
  pass (`requeueAfterFor`). Returned inside the `spec.replication.enabled` branch
  it would silently never rotate a non-replicated cluster.
- Rotation turned off **widens** `<name>-write` to the read-write fleet. Deleting
  it would be a write outage at every client that followed the advice; freezing
  it would pin writes to a pod whose purge nothing phases any more. A cluster
  whose write endpoint was never on never gets the Service.
- Writes elsewhere stay legal: every read-write pod is a provider. Ignoring the
  endpoint costs the stall this feature removes, nothing else. The grid is per
  site, over that site's own read-write pods.

### 3. The client contract

A Kubernetes Service steers new connections and never re-wires an established
one. This is how the mechanism works, not an open question: the feature is for
clients that open short-lived connections or cap their connection lifetime `τ`.
Success is defined as a fresh connection opened after a move reaching the new
writer; a held connection staying on the old pod is the precondition observed.
A deployment that turns the rotation on without bounded `τ` measures worse than
one that leaves it off.

### 4. `leadTime`

`spec.rotation.leadTime` (`d`) moves the endpoint `d` before each slot boundary:
`writerSlot` reads the grid at `now + d`. With no lead the pod that stops taking
writes starts purging at the instant connections that have not aged out are
still delivering to it, every slot. With `d ≥ τ`, none is.

- A lookahead only. The purge grid is untouched, so setting or clearing a lead
  never rewrites `olcAccessLogPurge` and never rolls a pod. `0` (unset) is
  byte-identical to the behaviour before the field existed, in `cn=config` and
  in the condition text.
- The feasible band, with `P = w·n·t / r`:

      τ  ≤  d  ≤  (n−1)·t − P        feasible iff  r > n·w/(n−1)

  The upper bound is the incoming writer's previous purge, which began
  `(n−1)·t` before its slot. At `n = 2` it reduces to `t − P`. The band is
  decision 1's capacity condition rearranged, and it is a floor on the slot
  length: `t ≥ τ / ((n−1) − n·w/r)`.
- The band **closes as the write rate rises**. A lead sized once and grown into
  loses the protection silently, and the symptom is the unleaded failure
  returning.
- The operator checks one bound, evaluable from `n` and `t`: `0 ≤ d < (n−1)·t`
  (`LeadTimeOutOfRange`). It checks neither feasibility bound: `τ` is the
  client's, `w` and `r` are the deployment's.
- A lead moves the cost, it does not remove it: the purging pod's syncrepl
  replay stalls while it deletes, so the residue is replication lag. Retention
  must exceed the purge duration by a comfortable margin.

### 5. Who owns the schedule

```yaml
# SlapdDatabase — what to keep
spec.replication.accesslogPurge: {enabled, retention}   # retention default 168h
# SlapdCluster — when to purge, exactly one form
spec.accesslogPurge: {interval}                         # form A, default 24h
spec.rotation: {enabled, mode, slotLength, slotsFromWriteToPurge, leadTime}  # form B
```

- No database declares an interval, so nothing is withheld and no database ends
  up with no purge value. `enabled: false` sits beside the action and means
  "never purge".
- Both forms declared is refused as `ScheduleDeclaredTwice`, never resolved by
  precedence, and the default `24h` stays in force meanwhile. `WriteOnly`
  declares no schedule, so form A is its companion, not a conflict.
- The old two-token string is refused, never reinterpreted (ADR-035). The field
  changed type, so the API server refuses a new apply; an already stored string
  does not decode and must be cleared before upgrading.
- `enabled` and the duration fields are pointers: an explicit `false` stays
  distinct from unset, and an unset `metav1.Duration` does not serialise as `0s`.
  controller-gen drops field markers on `metav1.Duration`, so the duration
  grammar is a struct-level CEL rule, and the grammar is all it checks.

### 6. Modes

`spec.rotation.mode` (`PurgeAndWrite` | `PurgeOnly` | `WriteOnly`, unset =
`PurgeAndWrite`, byte-identical to the version without the field):

| mode | runs | image | evidence |
|---|---|---|---|
| `PurgeAndWrite` | phases and endpoint | patched | measured end to end at `n = 2` |
| `PurgeOnly` | phases; endpoint stays | patched | inert for writer throughput; fleet read capacity unmeasured |
| `WriteOnly` | endpoint; interval from form A or default | pure works | never measured as its own arm |

`slotsFromWriteToPurge` and `leadTime` have no referent outside `PurgeAndWrite`;
setting either there is reported as `FieldHasNoReferentInMode`. A mode enum
rather than two booleans, because two of the fields lose their meaning.

### 7. What the operator checks, and how it reports

Admission checks duration grammar only. Everything else is reported, never
refused; a faulty rotation block withholds the rotation and nothing else, and
every pod keeps a purge value.

- `RotationConfigured` (SlapdCluster): `RotationActive`, `RotationDisabled`,
  `SlotLengthMissing`, `SlotLengthNotPositive` (`t = 0` would put every phase at
  zero, the synchronised purge), `SlotLengthNotWholeSeconds`,
  `WriteSlotCollidesWithPurge` (names the slot `v` resolved to),
  `LeadTimeOutOfRange`, `ScheduleDeclaredTwice`, `PurgeIntervalNotUsable`,
  `FieldHasNoReferentInMode`.
- `WriteEndpointRotating` (SlapdCluster, observation only, present while the
  rotation moves the endpoint): `WriterSelected` naming the pod and the next
  move, `NoEligibleWriter` (selector untouched, no pod named),
  `WriteEndpointDeclaredTwice`.
- `AccesslogPurgeConverged` (each SlapdDatabase): `Converged`,
  `RotationDisabled`, `RotationNotInForce`, `RetentionNotUsable` (reported, the
  `168h` default written anyway), `PurgeDisabled`, `PurgePhaseUnsupported`,
  `NoReachablePod` (`Unknown`; an unread pod never counts against the verdict).
- **Attempt, then report.** A stock slapd refuses the three-field value at
  config-parse time and takes the whole `olcOverlay=accesslog` ADD with it, so
  both the ADD and the convergence path retry with the two-field value. The
  fallback is written, not left: on a fresh cluster there is nothing to leave.
- The SlapdDatabase controller re-derives the grid from the SlapdCluster CR
  (`evaluateRotation`), so the two controllers cannot disagree about it.

### 8. Ownership rules carried over

- `olcReadOnly` belongs to ADR-036. The rotation never writes it.
- The purge is unconditional. No client behaviour defers it; gates are
  operator-owned state only.
- Sizing is the user's: the operator neither refuses a rotation whose phases are
  too long for the write rate nor shortens one. No `slotLength` floor is
  enforced; short slots are measurement geometry. ADR-037 expects
  production-shaped deployments at 6 or 12 hours.
- Operator downtime degrades to the unrotated case: purges keep firing from
  `cn=config`, the writer stops moving.

### 9. Tier and binary

Every mode is **ADR-039 tier 2**: off by default, labelled in the CRD field
documentation and in the chart values, with its evidence beside the knob.
`PurgeAndWrite` is the shape the chart examples show. Under ADR-052 the purge
half is experimental because it needs a patched binary; it becomes a candidate
for the conservative flavour when upstream slapd can express a phase. Since
v0.5.0 the default slapd is the pure build (ADR-040), so a phase needs
`spec.images.slapd.select.flavour: slaptain`. `WriteOnly` runs on a pure build.

### 10. With ADR-055's single writer

Both drive `<name>-write`. With `PurgeOnly` they compose: purges are staggered,
the single writer holds the endpoint (ADR-037's pinned-writer arm). With
`PurgeAndWrite` or `WriteOnly` the pair is refused as
`WriteEndpointDeclaredTwice` on both `SingleWriterSelected` and
`WriteEndpointRotating`, judged on the declaration; the Service keeps the
selector it has, and the purge half keeps running.

## Options considered

- **Pace the purge inside slapd (`olcAccessLogPurgeBatch`)** — parked, not
  rejected. It attacks the stall at its cause and could make the purge argument
  for rotation moot. 2.7-only and never set by the operator. Measuring it needs
  read-heavy load on 2.7, which reaches an unlocked free of the shared
  `li_uuid` from a search's `skip:` path (ITS#10597, fixed only in master).
  `logold` is no way around: it would drop `reqEntryUUID`, which the
  accesslog-sourced session log needs. It also needs a fresh 2.7 control arm.
- **Purge more often, in smaller batches** — refuted by measurement: 15 s
  against 5 min cost 18× disk reads and a p99 two orders worse, and dropped
  2.2 % of the load for no throughput gain. Unexplained, and recorded so.
- **Stagger the purges, writes pinned (option C)** — withdrawn as a writer fix:
  the staggered arms land on the synchronised arm. What that showed is
  **writer throughput at n = 2 and 100k ops/s**, nothing more; fleet read
  capacity is unmeasured, which is why `PurgeOnly` exists as tier 2.
- **`olcReadOnly` on the inactive providers** — rejected: it has an owner
  (ADR-036) with the opposite lifetime (ADR-026 R2), an off-plan write is legal,
  and it turns a QoS policy into client-visible `unwillingToPerform`.
- **Gate the purge on observed write quiescence** — rejected: a client that
  keeps writing defers the purge without limit, and the grown journal is the
  oversized purge that takes a provider out.
- **Control phase by delete-and-re-set, re-asserted once per rotation (5a)** —
  retired by the patch. Stock slapd schedules from dispatch, so phase drifts
  three ways and cannot be read back; every re-assertion costs two server
  pauses. An absolute grid removes all three drift sources.
- **Refuse writes at the old endpoint** — ruled out: a multi-provider mesh
  accepts a write anywhere, and that stays a choice.
- **The interval on the database, refused or withheld under rotation** —
  replaced: one field with two meanings chosen by another resource's mode left
  a database on a rotation-enabled cluster with no `olcAccessLogPurge` at all,
  every pod, every site.
- **Derive `n` from readiness, or hold `T` fixed and derive `t`** — rejected:
  the first rewrites the fleet on one restart, the second re-phases it on every
  scale event.
- **Spread a pod's databases over separate slots** — rejected: it disturbs
  every pod throughout the period.
- **`writerOffset`, default `n−1`, clamped to `[1, n−1]`** — replaced by the
  signed `slotsFromWriteToPurge`, default `+1`: a bare count means `n−1` only
  until somebody adds a pod.
- **Ascending fallback walk `v … n−1`** — withdrawn: at `v = −1` it had one
  candidate, handing writes to the purging pod with `n−2` pods unexamined.
- **Default `v = −1`** — declined: it trades a client-lifetime problem for a
  replication-freshness one and inverts write-then-purge; the lead attacks the
  cause.
- **Derive or default the lead** — impossible: it needs `τ`, `w` and `r`, none
  of which the operator has.
- **Two booleans instead of a mode** — rejected: two of four fields have no
  referent outside the coupled form.
- **Readiness from EndpointSlices** — rejected: new RBAC and a watch, and a hop
  through `targetRef` to recover an ordinal; the Pod list is already cached.
- **A read Service of the read-only replicas plus the current writer** — not
  built. A freshness argument with no measurement, costing read capacity
  inversely to `readReplicas`.

## Consequences

- The disturbance moves to the inactive provider's replication lag, on the slot
  rhythm, recovering unaided each cycle. Retention must stay well above `P`.
- Once off the write path the purge stops setting the throughput ceiling (the
  ramp in Evidence); before, it capped the directory at roughly 128k ops/s.
- `<name>-write` is new client surface; adopting it means re-pointing writers.
- The lead window is a standing obligation: it is sized against `w` and `r` and
  must be re-derived when the write rate or the write share moves.
- The phase depends on a local patch; a pure build degrades to a synchronised
  purge with bounded journals, reported per database.
- A pooling client with no connection lifetime bound gains nothing and, with
  the endpoint moving, loses.
- At `n = 2` the displacement has no degree of freedom (`+1` and `−1` select the
  same pod), so everything about `v` beyond the default is arithmetic, not
  measurement.

## Evidence

All arms `n = 2` (2+2), `search:997,modify:3` (0.3 % writes) unless stated.
Numbers as ADR-037 records them.

| quantity | configuration | load | binary | result | ADR-037 |
|---|---|---|---|---|---|
| write stall per cycle | purge on write target / on peer only | 100k ops/s, 1 h per arm | 2.6.10 | 30 s / **0 s**; dropped per cycle 969,786 / **0**; peak p99 3,384 ms / **1.3 ms**; peak lag 40.8 s / 34.8 s | Context |
| interval | 5 min / 15 s | same load | 2.6.10 | 120,002/s / 116,806/s; disk read 0.33 / 6.12 MB/s (18×); disk write 626 / 1,050 MB/s (+68 %); p99 2.1 ms / 143–230 ms; dropped 0 / ~2,600/s (2.2 %) | option B |
| oversized purge | ~250,000 entries at a one-minute cycle | — | 2.6.10 | both providers restarted, 255 s replication lag | decision 6 |
| stagger, writes pinned | sync / stagger / stagger repeat / peer-only | 100k, 60-min plateaus | patched 2.6.10 | achieved 96,286 / 96,780 / 97,206 / 99,838; stall 30 / 30 / 30 / **0** s; dropped per cycle 944,359 / 949,123 / 958,468 / **0**; peak p99 2,369 / 2,904 / 2,963 / 1 ms; peak CSN 19.6 / 34.7 / 39.2 / 34.8 s | 3rd |
| pinned vs following | base / rotation, writes pinned / base / rotation, writes follow | 15.4M fixture, matched hours, `τ` 20 s (unconfirmed) | unrecorded (likely patched 2.6) | 97,879 / 97,650 / 97,727 / 95,049 ops/s; dropped 8.99M / 9.71M / 9.57M / 18.89M; 99.9 % of the loss in the first 30 s after a boundary, 69 % inside `τ` | 11th |
| lead | `t = 600s`, retention 15m, `v = 1`, `τ` 60 s (48–60 s), `leadTime` 0 / 180s | 100k, `w = 300`, 75 min, 15.2M fixture | same binary, one variable | 93,686 / **99,245**/s; dropped 16,044,943 / **57,167**; worst write latency 137,626 / **2,314** ms; modify p99 1.9–2.9 ms; `contextCSN` spread 0.01 s ↔ 96–150 s | 12th |
| ceiling | purge off (previous build) / rotated, 90 s lead / unrotated | ramp to saturation | cross-binary | 268,819–275,347 / **275,703** / ~128,000 ops/s; knee at `w = 827`, `modify` p50 1.45 → 30 ms | 13th |
| delete rate `r` | purge of 4,400 / 187,264 / 353,532 entries | under load | patched 2.6 build | 2,364–3,102 / 2,570 /s (server `etime`/`nentries`, exact); 353,532: bounded 1,683–2,357/s (entry-count decline, 30 s scrape) | 15th |
| `P` proxy | `contextCSN` spread peak vs prediction from `r` | lead arm | — | 139 s observed, 136 s predicted | 12th |
| endpoint propagation | fresh dial after selector patch | — | — | 16 ms after the patch still reached the old pod | 8th |
| runqueue-lock fix | three- to two-field transitions | — | fixed build | 0 restarts in six, against one crash in four unfixed | 12th |

**Lead window at `t = 600s`** (sixteenth amendment; `n = 2`):

| offered | `w` | max `d`, assumed `r = 2,000` | max `d`, measured `r = 2,500` |
|---|---|---|---|
| 100k | 300 | 420 s | 456 s |
| 200k | 600 | 240 s | 312 s |
| 250k | 750 | 150 s | 240 s |
| 280k | 840 | 96 s | 197 s |
| 300k | 900 | none (60 s = `τ`) | 168 s |

`d = 180s` is correct at 100k and infeasible above about 220k at the assumed
rate. The capacity ceiling moves from 333,000 to 417,000 ops/s with the
corrected `r`, 51 % above the measured knee. A 25 % error in `r` is the
difference between a workable lead and an impossible one.

**Corrections the record made to itself.**

- `r` was carried as ~1,000/s. It divided by the disturbance window instead of
  the stall: ~2,500/s under load, ~2,800/s idle (third amendment).
- A fall of `r` with purge size (twelfth) is withdrawn (fifteenth): only the
  coarse instrument suggested it, and its range overlaps the exact readings.
  The honest figure is **~2,400–2,600/s by the exact instrument**, and whether
  `r` falls at production purge sizes is unmeasured. **Never quote a delete
  rate**; measure `r` at your own purge size, by both routes.
- Correcting `r` moved every derived number (sixteenth); the assumed figures
  stay beside the measured ones, because the gap is the sensitivity.
- The ramp ran at `d = 90s`, sized at the assumed rate; it is consistent with
  both rates and discriminates neither, and is not retrofitted.
- "Staggering does nothing" (third) covers writer throughput at `n = 2` and
  100k ops/s. It was over-read as grounds not to expose the configuration
  (seventeenth); fleet read capacity was never isolated.
- The purge-off ceiling comparison is cross-binary; the clean comparison is the
  `d = 0` / `d = 180s` pair.

**Unmeasured.**

1. Anything at `n ≥ 3`: the general upper bound `(n−1)·t − P`, `v = −1` against
   `+1`, the cooldown `v = 2`.
2. Whether the two `r` instruments agree at one purge size, and `r` at
   production purge sizes (a 6h slot implies far larger purges).
3. Fleet read capacity under `PurgeOnly`.
4. `WriteOnly` as its own arm.
5. Any load figure on a 2.7 build, and pacing (`olcAccessLogPurgeBatch`).
6. `leadTime` across a mesh.
7. Why the field report showed full unresponsiveness where the controlled runs
   showed writes stalling and reads continuing.
8. The share of a real client population that follows a move; it belongs to
   each deployment's sizing.

## Related

- ADR-037 — superseded by this record; the full history, the source reads
  (`accesslog.c`, `daemon.c`, `rq.c`), every amendment and its reasoning.
- ADR-013 — why `n` is declared; why unset fields stay byte-identical.
- ADR-019, ADR-020 — one journal per replicated database; its ACL.
- ADR-021, ADR-040 — the 2.7 default, the pure default flavour, the
  `select.flavour` selector.
- ADR-024 — R6, the three owners of `olcAccessLogPurge`; R4, report or refuse,
  never ignore.
- ADR-026 — R2, why `olcReadOnly` is not touched.
- ADR-028 — the refuse-both shape `ScheduleDeclaredTwice` follows.
- ADR-035 — the clean design wins before 1.0 (the two-token refusal).
- ADR-036 — owns `olcReadOnly`; the authorship hold in writer eligibility; the
  own-sid argument for moving the writer.
- ADR-038 — delta-syncrepl, whose journal this purges.
- ADR-039 — tier 2, and the rule that a refutation names what it tested.
- ADR-052 — experimental because of the patched binary.
- ADR-055 — the single writer, composing only with `PurgeOnly`.
- `docs/PURGE-ROTATION.md` — user guide, client contract first.
  `docs/PURGE-ROTATION-PLAN.md` — the implementation record.
