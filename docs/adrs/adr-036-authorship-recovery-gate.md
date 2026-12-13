# ADR-036: A pod that has not recovered its own authorship is read-only

**Status:** Accepted (2026-12-03; proposed 2026-10-16)
**Date:** 2026-10-16

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **Born read-only, in three places.** A data database with no history on its
  read-write pod starts `olcReadOnly: TRUE`: in the operator's ADD that creates
  it; by the init container, offline, when its `cn=config` entry exists and its
  directory holds no `data.mdb` (a lost data volume); and by the restore Job,
  between the wipe and the load.
- **Released by the operator**, which writes `FALSE` on the connection that
  read the pod's own `contextCSN`, once every witness has answered and none
  reports a value under the pod's serverID above the pod's own. Release is
  one-way: `FALSE` is never re-gated. Consumer-only mode (ADR-010) holds
  `TRUE` by the same predicate.
- **Witnesses** are the other read-write ordinals below `spec.replicas` whose
  data PVC exists, each of which must answer; every declared remote site, of
  which one pod must answer; and the read-only pods, which can hold a release
  but never block it by silence. A witness is first asked anonymously for
  `namingContexts`: one that does not serve the suffix has answered and holds
  nothing.
- **Reported on the `SlapdDatabase`**: the condition `AuthorshipRecovered`, and
  `status.authorshipHolds` with one entry per held pod carrying its serverID
  and a reason, `Behind` (with the value awaited and who reported it) or
  `WitnessesMissing` (with who could not be asked).
- **A held pod** answers searches and binds, replicates, and refuses writes;
  the rotating and single-writer endpoints (ADR-037, ADR-055) skip it. Its
  data database also refuses every replication identity (first `olcAccess`
  clause `to * by dn.children="cn=slaptain-auth" none by * break`), so no peer
  takes a full refresh from a partial copy, and runs with `olcDbNoSync` off.
  Both are written wherever `TRUE` is born and lifted in the modify that
  releases (amendment of 2026-12-11).
- **An interrupted refill restarts from empty.** The init container marks
  every listed data directory without `data.mdb`; at a later start a marked
  database still held has its data and journal wiped, and a released one loses
  the marker. Off for consumer-only clusters, which the operator states in the
  database-dirs ConfigMap (amendment of 2026-12-11).
- **The undecidable case is released by hand**: `olcReadOnly: FALSE` written
  to the database's entry in that pod's `cn=config`. The operator reads it as
  released and does not write over it. Runbook: `docs/MULTI-SITE.md`,
  "Databases start read-only".
- **Rejected:** entry counts as the gate (confounded by deletes, blind to stale
  entries); `olmSRSyncPhase` (neither sufficient nor necessary); a
  data-convergence readiness probe (wrong blast radius, blocks `OrderedReady`);
  a fresh serverID per rebuild (no spare slots, dormant sids); the
  `SlapdForceWritable` kind (removed 2026-12-06 in favour of the hand release).
  The ADR-014 restore stays the outage-path alternative.
- **Status:** implemented: the operator's gate, both offline stamps, witness
  rules, the refill marker and hold clause. e2e covers the rebuild and the
  interrupted refill, red first; the init stamp was measured red first on a
  three-site mesh; no e2e is dedicated to the hand release (`TestReadOnlyWrite`
  pins that `FALSE` is never written over).
- **Open:** a remote site lagging on the pod's serverID bounds what release can
  lose to that lag; whole-site loss plus partition is left to a human; a held
  remote witness reads as empty; a backup from a held pod reports
  `SuffixMissing`; flushing under `noSync` at release is unverified; a pod
  killed in every refill never finishes.
- **Related:** ADR-008, ADR-010, ADR-012, ADR-013, ADR-014, ADR-023, ADR-024,
  ADR-025, ADR-026, ADR-027, ADR-028, ADR-030, ADR-037, ADR-045, ADR-055,
  ADR-056.

## Context

A pod that loses its volumes and is rebuilt under the same `olcServerID` never
gets back **the entries it wrote itself** — if anything writes to it before it
has caught up. Everything authored by its peers arrives normally. The gap is
invisible to every signal slaptain publishes.

Measured on a three-pod single-site lab, 2026-10-16, two rebuilds of the same
pod differing in one write:

| | rebuild kept **write-free** | rebuild **written to** on first answer |
|---|---|---|
| own-sid entries recovered | **50 of 50** | **0 of 50** |
| its `contextCSN` for its own sid | back at the **pre-crash** value | stands at the **trigger write** |

The written-to rebuild ended **1260 entries short** of its peers — its whole
authorship history — while `ReplicationConverged` read `True/CSNsMatch` and
`slctl inspect` reported 15 passed, 0 failed.

### The mechanism, confirmed in the 2.7.1 sources

Three lines, in order:

1. **A consumer's sync cookie is its own database's `contextCSN`**
   (`syncrepl.c:1051-1075`, reading `si_contextdn`, which is the backend's own
   suffix — `syncrepl.c:2282`). A local write stamps `contextCSN[own sid]`.
2. **A delta-syncrepl consumer falls back to a full refresh of the main
   database only when its cookie has zero CSNs** (`syncrepl.c:734-736`):
   `si_logstate == SYNCLOG_LOGGING && !si->si_syncCookie.numcsns`. Zero writes
   → full refresh → the whole DIT, own authorship included. **One** write →
   non-zero → it stays in log mode and asks only for a delta. This boolean is
   the entire difference between the two columns above; the window is not a
   race, it closes permanently the moment anything writes.
3. **The provider then suppresses, per sid** (`syncprov.c:3043-3056`,
   `/* Don't send old entries twice */`): any entry whose `entryCSN` carries a
   sid present in the consumer's cookie, with a value `<=` the cookie's value
   for that sid, is dropped from the response and never sent.

The consumer-side counterpart (`do_syncrep2: … CSN too old, ignoring`,
`syncrepl.c:1282`) logged **zero** times during the incident, which is the
measurement that places the loss at step 3 rather than at delivery: the entries
are not offered and refused, they are never sent.

**The class: a watermark used as a receipt.** `contextCSN[s]` means "I have seen
everything from `s` up to this point" — true for a consumer that has only ever
*received* `s`'s writes, false for a consumer that *is* `s` and has lost its
disk. Suppression reads the cookie, not the contents.

### Why no CSN-based check can see it

After the refresh the rebuilt pod's `contextCSN` is **genuinely identical** to
its peers': the suppressed entries are below the watermark by construction, and
the own-sid value is the trigger write, which the peers replicated *from* the
pod. The vectors are not merely equal-looking, they are correct. So
`ReplicationConverged`, `slctl inspect`'s `csn-convergence`, peer `Synced` and
`DataPresent` are structurally blind to this — not under-tuned, blind. It is the
ADR-025 lesson again, with a different corpse.

### Why this is not a corner case

- **ADR-012 case 2 is overstated as written.** "Lose one pod's data, syncrepl
  recovers it" holds for everything except that pod's own authorship — on a
  multi-provider cluster taking writes everywhere, a share of the directory
  proportional to that pod's traffic.
- **ADR-013's deferral rests on a premise this refutes.** It deferred the
  convergence probe because the class it protects against is "a UX wart during
  rolling updates (brief stale-or-empty reads), not data correctness". It is
  data correctness, and it is permanent.
- **ADR-023 would do it on purpose, once per ordinal.** Its per-step gate is
  `ReplicationConverged` — the blind signal — so rolling replacement would
  declare each rebuilt pod converged while it is short its own history.
- **Whole-site recovery is the worst instance, not a footnote.** A rebuilt site
  reuses its `serverIDIndex` and therefore its sids (ADR-028), and remote sites
  still carry `contextCSN` entries for them — nothing ever prunes a sid from a
  vector. One write on the returning site's first pod tells every remote site
  "I am current for `011`", and that site's entire history becomes unsendable,
  mesh-wide.
- **The operator pulls the trigger itself.** `ensureReplicationUser` creates
  `cn=replication,<suffix>` — a write into the *replicated data tree* — on the
  first RW pod that answers, which on a rebuilt pod-0 is the blank one, in the
  reconcile step before the syncrepl stanzas are written. That is removed
  separately under the ADR-027 amendment of this date; this ADR assumes it gone
  and does not depend on it.

### The shape of the problem, for readers who have run Galera

Readers who have operated Galera will recognise the shape of
`safe_to_bootstrap` / `galera_new_cluster`: **authority cannot be inferred while
the network that holds the answer is missing**, so a human supplies it. The
difference is what happens while we wait — Galera refuses to *start*; a slaptain
pod starts, serves reads and keeps replicating, withholding only writes. The
names are deliberately not reused (below).

## Options considered

### A. Per-pod content comparison (entry counts) — rejected

`cn=monitor`'s `olmMDBEntries` is an O(1) `mdb_stat` of the backend's `id2entry`
(`back-mdb/monitor.c:251-256`), so comparing entry counts across pods is cheap
and sees contents rather than watermarks. Rejected as a **check**:

- Under deletion churn the sign flips. A pod behind on applied deletes holds
  *more* entries than its peers while missing own-sid adds; the two errors
  cancel, and a poisoned pod can read equal — or high — indefinitely. The count
  is a confounded measure of two independent lags.
- A count sees missing entries, never **stale** ones: a suppressed modify leaves
  the entry present and the count equal.
- Decisively: this is a defect class *defined by* every signal reading clean.
  Shipping a heuristic verdict into it manufactures one more guard whose
  evidence can be a plausible lie — this project's own named failure (ADR-025),
  authored by us.

It survives as an **observation** in `debug-dump`, for a human to interpret, with
no verdict attached.

### B. `olmSRSyncPhase` as the release gate — rejected

slapd publishes the consumer's phase per syncrepl instance — `Refresh`,
`Fallback Refresh`, `Persist` (`syncrepl.c:7286`, `:7446-7460`), present in both
2.7.1 and 2.6.14 so neither image lacks it — and `Fallback Refresh` is the
server naming the very state at `syncrepl.c:734` that this defect turns on.
Tempting, and wrong in both directions:

- **Not sufficient.** A poisoned pod reaches `Persist` quickly. The refresh did
  not fail; it completed, correctly, having been told there was nothing to send.
  `Persist` is a true statement about the *exchange* and says nothing about the
  *contents*.
- **Not necessary.** A pod can satisfy the real condition mid-refresh, and can
  sit in `Persist` without ever satisfying it.

Kept as **diagnostics**: phase plus `olmSRLastCookieRcvd` / `olmSRLastContact`
is what a human wants when asking why a pod is still held.

### C. A data-convergence readiness probe — rejected

ADR-013 deferred it and ADR-030 left it deferred. It stays rejected, on sharper
grounds than "expensive":

- **A kubelet-local probe cannot decide this.** The only purely local signal —
  "my `contextCSN` is empty" — is equally true of pod-0 on a brand-new cluster,
  and under `OrderedReady` a pod-0 that never goes Ready means pod-1 is never
  *created*. That is ADR-030's own reason for rejecting `readinessGates`, and it
  applies unchanged.
- **Readiness is the wrong blast radius anyway.** It removes a pod from the
  ClusterIP Service only. A direct pod IP, a per-pod NodePort, the toolkit,
  `slctl ldapmodify --pod` and the operator itself all still write — and ADR-030
  decision 3 (headless publishes NotReady addresses) *guarantees* the operator
  keeps its path.

### D. A fresh serverID for a rebuilt pod — rejected

Then its peers' entries are foreign to it and arrive normally. But ADR-017 makes
identity a function of the fixed ordinal, write-once-at-boot; ADR-028's hex
stride caps `podsPerSite` at 15, so there are no spare slots to burn per
rebuild; and every retired sid lingers in every peer's `contextCSN` forever —
the "dormant serverID" tax that upstream's own TODO (`syncprov.c`, the
`FIND_CSN` comment) names as a cause of expensive refreshes.

### E. Rebuild from data, not from replication — not an answer, but kept

ADR-014's restore path (`slapcat` a peer, `slapadd` the new pod) consults no
cookie and has no own-sid blind spot. It is correct and it remains the
documented alternative — but it is an outage path and does nothing for the
unplanned PVC loss this ADR is about.

### F. The data database is read-only until it has recovered its own authorship — chosen

## Decision

### 1. A data database is created read-only

`olcReadOnly: TRUE` goes into the ADD by which the operator creates the data
database on a pod. There is no window before it: before that ADD the backend
does not exist, so nothing can write to it. The invariant — *no local write
before the pod's own history is back* — holds from the database's first instant
rather than from whenever a controller gets round to it.

This is a total belt, our own writes included: `olcReadOnly` sets
`be_restrictops |= SLAP_RESTRICT_READONLY` (`bconfig.c:2086-2088`), enforced by
`backend_check_restrictions`, which is called **only from the frontend operation
handlers** (`add.c:286`, `delete.c:149`, `modify.c`, `bind.c`, `compare.c`,
`extended.c`) and exempts **no identity, rootDN included**
(`backend.c:1385-1397`). Syncrepl applies entries by calling `op->o_bd->be_add` /
`be_modify` directly on the backend (`syncrepl.c:4502`, `:4838`, `:3374`),
bypassing the frontend entirely — which is why a read-only database keeps
filling, and why ADR-010's consumer-only mode works at all.

### 2. The release condition: own-sid dominance, per database

> For a pod with serverID `s`, and **per database**: release when every peer's
> `contextCSN[s]` is `<=` this pod's `contextCSN[s]`.

Per database, because `contextCSN` is per database and `olcReadOnly` is per
database — a pod may legitimately have one database released and another held.

Three properties earn this its place over everything in the Options:

- **It measures the quantity actually at risk** — the pod's own authorship —
  rather than a proxy for it.
- **It cannot be satisfied by cheating, because decision 1 forbids the cheat.**
  `contextCSN[s]` advances only by writing locally (blocked) or by *receiving*
  entries authored under `s`. Satisfaction is therefore proof of recovery, not
  evidence of it.
- **Green-field falls out of it.** No peer holds a value for `s` ⇒ vacuously
  satisfied ⇒ released. No latch, no flag, no special branch.

The 2026-10-16 A/B run is this condition measured on both sides: the write-free
rebuild's own-sid `contextCSN` "came back at the pre-crash value" (satisfied by
recovery); the written-to rebuild's "stands at the trigger write" (satisfied by
the cheat decision 1 removes).

### 3. Evidence must be complete, and the unit is the declared peer

Absence of evidence is never evidence — the rule already load-bearing in
`CSNQueriesIncomplete` and `PartiallyVerified`. A declared peer we could not ask
is not a peer that said no. So:

> Release when **every declared peer answered** and none reports a
> `contextCSN[s]` above this pod's. Any unreachable declared peer ⇒ incomplete
> ⇒ hold.

**Declared peers, not `meshRef`.** `meshRef` is a derivation mechanism, not a
fact about the topology — ADR-028's whole point is that `externalPeers` is what
the operator derives *from* a mesh. By the time this gate runs, a hand-wired
`externalPeers` list and a mesh-derived one have produced the same thing: an
inventory of peers that may remember this pod's sid. Gating on how it was
spelled would be ADR-028's own mistake inverted. Single-site is the degenerate
case — zero declared external peers — not a special branch.

**The completeness unit is the peer *site* for remote peers, and every expected
RW pod for the local cluster.** Per-pod completeness across sites is airtight but
makes a recovering site hostage to any single remote pod restart, which is
routine in a three-site mesh. The residual is stated in Consequences and it is
bounded, not catastrophic.

### 4. Release is one-way per database incarnation

Once released, a database is not re-gated. After release the pod's cookie is
honest and its own-sid history is legitimately its own, so re-applying read-only
would cost availability for nothing. A rebuilt volume means a new ADD under
decision 1, so the gate returns exactly when the database is new again — the
incarnation, not the pod, is the unit.

### 5. The undecidable case gets a human, and an auditable one

Whole-site loss **plus** partition from every other site is **undecidable from
inside the site**: the pods are empty and the only witnesses to whether they have
a past are the sites that cannot be reached. There is no local fact to consult —
the volume that might have held one is the thing that was lost, which is why we
have strictly less to work with than Galera's persisted hint, and why the human
assertion is the whole of the answer rather than a fallback.

It is narrow. One pod rebuilt with in-cluster peers up: decidable. A site
rebuilt with any other site reachable: decidable. Only "my site is gone *and* I
cannot reach anyone who remembers it" needs a person — already a
declare-a-disaster moment.

```
SlapdForceWritable (sfw)          # imperative, one-shot, spec immutable
  spec.clusterRef
  spec.databases[]                # optional; default all
  spec.assertion                  # NoPriorHistory | AcceptHistoryLoss
  spec.reason                     # free text → event + status
  status.phase                    # Pending|Honoured|Refused
  status.evidence                 # which declared peers were unreachable, and
                                  #   every contextCSN[s] read, AT HONOUR TIME
```

- **`NoPriorHistory`** — mesh genesis. **Checkable, and checked:** if any
  reachable peer reports a `contextCSN[s]` for a pod being released, the
  assertion is contradicted by positive evidence and the request is **refused**.
  The common path carries a belt.
- **`AcceptHistoryLoss`** — the disaster case. Uncheckable by nature, which is
  precisely why it exists as its own spelling.

`status.evidence` is recorded at honour time either way, because after an
`AcceptHistoryLoss` nothing else will hold a record of what was discarded.

A **standing spec field was rejected**, on ADR-023's stated grounds and with
more force: a field whose blast radius is "silently discard a site's history",
read months later in a spec nobody re-reads before a patch bump, is a loaded
gun. Replacement of lost authority is an event, not a policy.

### 6. The names are not taken from Galera

The analogy belongs in Context, where its edges can be stated; the API names our
own mechanic. Two reasons, the second decisive:

- The semantics differ in the dangerous direction. `galera_new_cluster` is
  required on **every** cluster's first start; this is required only in the
  undecidable case. An almost-right name imports expectations silently, and
  nobody re-reads the doc to find the clause where the analogy breaks.
- **"Bootstrap" is already taken four times in slaptain** — `docs/BOOTSTRAP.md`,
  the init container's `bootstrap.sh`, `status.phase=Bootstrapping`, and
  `SlapdDatabase.spec.bootstrapFrom` — all of them about bringing a thing into
  existence, which is exactly the wrong connotation for a gate that releases
  writes on a running pod.

The kind names the effect (what you grep a cluster for); `spec.assertion` names
the stake (what you must write out by hand to mean it).

### 7. A held pod says so, and says why

A condition on the cluster naming the pod, the database, its serverID, the
`contextCSN[s]` it is waiting to reach, and — when evidence is incomplete —
exactly which declared peers could not be asked. A frozen cluster must be
legible, not mute; the whole defect being fixed here is one that said nothing.

## Consequences

- **A bounded, stated residual from per-site completeness.** A remote pod that is
  itself behind on `s` under-reports, so the max over what we reach is a *lower
  bound*. Releasing at bound `B` when the truth is `T` loses entries authored by
  `s` in `(B, T]` — the remote site's own convergence lag — rather than the whole
  history. That is a real silent loss and is recorded as one. It is also strictly
  better than today, which has no gate at all.
- **A cluster that lost every pod's data freezes read-only** *(corrected
  2026-12-02: true for a whole mesh, not for a single site, which releases
  vacuously — see that amendment)*, because no pod can
  ever reach dominance. That is the correct outcome — the data is gone and a
  human must restore from backup (ADR-012's "inaction with surfaced
  observability") — and decision 7 is what keeps it from being a mystery.
- **Multi-site genesis gains one ceremony**; single-site gains none. A new mesh's
  founder applies one `SlapdForceWritable` with `NoPriorHistory` as step 0 of
  `docs/MULTI-SITE.md`. Single-site clusters and the whole single-site e2e suite
  declare no external peers and are unaffected by construction. The multi-site
  e2e lane pays the one object.
- **`olcReadOnly` gains a second driver and must keep one writer.** ADR-010 sets
  it from cluster mode (consumer-only); this ADR sets it from pod state. They
  compose as a max — consumer-only ⇒ always read-only; peer ⇒ read-only while
  held — and that must be **one predicate in one place**, never two writers of
  one attribute (ADR-026 R2's shape, applied to our own state).
- **Seeding is ordered behind release.** Read-only exempts no identity, so a
  seed cannot land on a held database. On a green-field cluster nothing holds it
  (decision 2, vacuous), so the ordinary path is unchanged; on a mesh the
  founder's genesis assertion precedes its seed, which is the correct order
  anyway.
- **`status.dataObserved` is deliberately NOT an input.** It was the obvious
  "is there anything to catch up" oracle and it is unsound for the case that
  matters most: a site rebuilt along with its Kubernetes state has a fresh CR,
  reads `dataObserved: false`, and would be released immediately — answering
  "go ahead" in exactly the situation that destroys a site's history. Decision 2
  derives the same branch from the peers, who remember what local state cannot.
  This is also why the gate is not a return of `verifySeedExists` (ADR-012): it
  **withholds writes on absent evidence**, it never **creates on absent
  evidence**. The directions are opposite and that distinction is the whole of
  ADR-025's withhold belt.
- **ADR-013's deferral premise is withdrawn**, and ADR-012 case 2 needs its
  qualifier. Both are amended alongside this ADR. Per ADR-035 the collision is
  decided on the merits: ADR-013 deferred a *readiness probe* on a cost argument
  that still holds — this ADR does not build one (option C stays rejected) — but
  its "UX wart, not data correctness" premise is refuted by measurement and
  cannot survive.
- **ADR-023 must adopt this gate.** Its per-ordinal "`ReplicationConverged`
  holds" step is the blind signal; it becomes "the replaced pod's databases have
  been released". ADR-023 is Proposed and unimplemented, so this costs an
  amendment now rather than a redesign later.
- **ADR-030's convergence question is answered, but not where it looked.** Ready
  still means "slapd answers LDAP" — unchanged, and option C keeps it that way.
  Data convergence is answered by a different lever, on a different object, with
  a different failure mode: a held pod serves reads and refuses writes, loudly,
  instead of vanishing from a Service.
- **A held pod is a legible operational state, not an outage.** It answers
  searches, it binds, it replicates, it appears in Service endpoints. Writes get
  `unwillingToPerform` with a condition that says why. The failure direction is
  deliberate: a loud stall over a silent destruction.
- **What does not change:** `cn=config` is still node-local and operator-owned;
  the RID scheme, serverID derivation, accesslog design, syncrepl stanza shape,
  credential model, PVC layout, pod template, RBAC and reconcile cadence are all
  untouched. No image change. Nothing in the steady-state write path of a
  released database is different from today.

### Test discipline

Red before green, per tier:

1. **The defect's own repro, as a committed e2e** — destroy **pod-0**'s volumes
   (today's `dataloss_recovery_test.go` deliberately targets `slapd-1`), write
   to it the instant it answers, and assert that entries authored by the
   destroyed pod **under its own sid** come back. No spec in the suite asserts
   that today. It must be shown red against current code first; it is the
   2026-10-16 measurement turned into a test.
2. **The release predicate as a pure function** — a table over (own sid, local
   `contextCSN`, per-peer `contextCSN`, which peers answered) returning
   hold/release/undecidable. Assertions written from this ADR before the
   implementation, including the positive control that must still **release**,
   so a hold-everything implementation cannot pass vacuously.
3. **The genesis and disaster assertions** — `NoPriorHistory` refused against a
   peer that reports a `contextCSN[s]`; `AcceptHistoryLoss` honoured with
   `status.evidence` populated.

Replication-path change: this gets a multi-site cycle before merge, or the
commit says plainly that multi-site is unvalidated.

## Related

- ADR-008 — per-database CSN comparison; this ADR consumes the same per-sid
  `contextCSN` readings and inherits its "unreadable evidence never counts"
  rule.
- ADR-010 — `olcReadOnly` as consumer-only's lever; the second driver this ADR
  must compose with.
- ADR-012 — seed is one-shot; case 2's "replication recovers it" is the claim
  this ADR qualifies, and `verifySeedExists` is the shape decision 5 is
  explicitly not.
- ADR-013 — deferred the convergence probe; its premise is refuted here, its
  cost argument against a probe is upheld.
- ADR-017 / ADR-028 — serverID is a function of the fixed ordinal and the
  declared site index; why option D is not available, and why a rebuilt site
  returns on the same sids.
- ADR-023 — rolling replacement; its per-ordinal gate must become this one.
- ADR-025 — the glue-suffix class: CSN health reading clean while data diverges,
  and the withhold-on-positive-evidence belt decision 5 copies.
- ADR-026 — R2; why `olcReadOnly` must have one writer, and why the operator
  does not repair the data tree.
- ADR-027 — the node-local replication identity, whose placement keeps three of
  the four operator write paths out of the data tree; its amendment of this date
  removes the fourth.
- ADR-030 — Ready means slapd answers LDAP; unchanged, and why readiness is the
  wrong lever here.
- ADR-035 — how the ADR-013 collision above is decided.
- `docs/BACKLOG.md` — "A pod that loses its disk never gets back the entries IT
  wrote, and every health signal says it did": the measurement, the A/B table
  and the evidence chain.

## Amendment (2026-12-01): the operator's own trigger is now actually gone

The Context above says the operator's `cn=replication,<suffix>` write was
"removed separately under the ADR-027 amendment of this date". No ADR-027
amendment of 2026-10-16 exists, and the write stayed: the cutover (2026-09-15)
moved the identity but kept `ensureReplicationUser` for the migration window, so
until ADR-027 step 4 (2026-12-01) the operator still
wrote into the replicated data tree on the first RW pod that answered, a rebuilt
blank pod-0 included, before its stanzas existed. Step 4 deletes that write. The
operator no longer writes into the data tree for replication at all; the
remaining writes that can trigger this ADR's defect are a seed (ADR-012, one-shot
and founder-only, ADR-025) and client writes, which are what the gate exists for.
This ADR's design never depended on the removal, as stated; what changes is that
the statement is now true.


## Amendment (2026-12-02): the gate, read against the code

Reading this ADR against the controllers it touches found one hole that misses
the likeliest case, one wrong Consequence, a second hole in the restore path,
and a completeness rule that needs refining. The decisions stand; this
amendment says where each one lands and corrects what does not survive.
`docs/AUTHORSHIP-GATE-PLAN.md` is the implementation breakdown.

### A lost data volume alone bypasses decision 1

Decision 1 stamps `olcReadOnly: TRUE` into the ADD that creates the data
database. That ADD happens only when the **config** volume is lost too, as in
the 2026-10-16 run, which deleted all three. Lose only `data-<cluster>-<k>` and
`cn=config` still carries the database entry with `olcReadOnly: FALSE`; slapd
opens a fresh, empty `data.mdb`, and the pod is writable from its first
instant. No ADD, no gate.

So a database incarnation is born read-only in **two** places:

- the operator's ADD (decision 1, unchanged);
- the **init container**, offline, before slapd starts: on a read-write pod,
  every database on the `data-dirs` list whose `cn=config` entry exists and
  whose directory holds no `data.mdb` gets `olcReadOnly: TRUE` by
  `slapmodify -n 0`. The machinery is ADR-034's (`startup_config.py`), and
  ADR-041 already makes the init container the component that reads
  `data.mdb`. It fails closed, ADR-034's rule for a write it made: a stamp that
  does not read back fails the pod.

Read-only pods are out of scope: nothing binds to them and nothing writes to
them.

### Restore has the same hole

The restore Job (ADR-014, `bootstrapFrom` and `SlapdRestore`) wipes and
`slapadd`s offline but keeps `cn=config`, so the database comes back
`olcReadOnly: FALSE` with the artifact's `contextCSN`. On a mesh, the other
sites hold own-sid entries newer than the artifact; one local write after the
restore makes them unsendable. The restore Job stamps `olcReadOnly: TRUE` in
the same offline step, on every pod it loads. On a single site every pod is
restored from the same artifact, the witnesses agree, and the gate releases at
once.

### "A cluster that lost every pod's data freezes read-only" is wrong for a single site

With no witness holding a value for any pod's serverID, decision 2 releases
vacuously. That is the right outcome and the Consequence is corrected, not the
predicate: the data is gone, no witness will ever appear to release it, and a
freeze would only add a hand edit before the restore. What the cluster reports
is ADR-025's `DataPresent=False/DataMissing` (the CR's `seedApplied`,
`restoreApplied` or `dataObserved` remembers that data existed), the seed does
not re-run (ADR-012), and the way out is a restore from backup. A cluster whose
CRs were lost too is re-seeded and is indistinguishable from a new one, which
is also correct: nothing remembers otherwise.

A **mesh** that lost every pod at every site freezes, as stated; that is
whole-mesh loss, and the human answer is a restore.

### Who counts as a witness (refines decision 3)

A witness is a copy of the data the gate must read before releasing, because
it may remember entries this pod authored under its serverID.

- **Local:** ordinal `k ≠ own`, `k < spec.replicas`, whose
  `data-<cluster>-<k>` PVC exists. A PVC that does not exist holds no history:
  one created later is a new, empty volume. This replaces "every expected RW
  pod", which held a green-field pod-0, and its seed, until the whole
  StatefulSet existed (under `OrderedReady`, pod-1 is created only after pod-0
  is Ready), and let a pod whose PVC was lost with its node hold every other
  rebuild hostage while holding nothing. A witness PVC whose pod is down still
  holds the release, which is correct: that volume may remember.
- **Remote:** per declared site, at least one answering pod, compared on the
  maximum over the pods that answered (decision 3 and its bounded residual).
  A pod answering `noSuchObject` for the database has answered, and holds
  nothing. Failed discovery or a failed read is missing, and missing holds.
- **Read-only pods** are positive evidence only: one reporting a higher
  `contextCSN[s]` holds the release; an unreachable one never does. A single
  RW pod with read replicas has no other witness.

Two residuals, stated:

- **Data without a PVC object.** A PVC deleted while its PV has
  `reclaimPolicy: Retain` leaves the data on a `Released` PV that a human may
  bind again. The operator does not see PVs. Re-attached after this pod was
  released, entries authored under its serverID that only that volume held are
  lost. It takes a manual storage operation in exactly that order.
- **Scaled-away volumes are excluded.** The operator sets no
  `persistentVolumeClaimRetentionPolicy`, so a scale-down leaves the removed
  ordinals' PVCs behind. Counting them would hold every later rebuild forever,
  waiting on pods that do not exist; their history was replicated while they
  ran. A reused one is an ordinary witness on scale-up.

### `olcReadOnly` is the state

One predicate, in one place (the Consequence on ADR-010 composition):

```
desired TRUE  ⇔  consumerOnly  ∨  (current = TRUE  ∧  ¬released(pod, db))
```

- Born `TRUE` in the two places above; released in exactly one, by the
  operator writing `FALSE`. Release is one-way (decision 4), so `FALSE` means
  released: no status latch, nothing stale across an operator restart, and an
  upgrade changes nothing, since every existing database is already `FALSE`.
- Today's `ensureReadOnly` writes `FALSE` on every peer-mode pass. It must stop
  doing so, or it releases every held database on the next reconcile.
- ADR-010 promotion composes: a promoted consumer-only cluster stays `TRUE`
  until its pods' own serverIDs, which never wrote, release vacuously.
- **A release is bound to the incarnation it observed.** The local
  `olcReadOnly` and `contextCSN[s]` are read, and the `FALSE` modify sent, on
  the same LDAP connection. A rebuilt pod is a new slapd process, so its
  connection breaks and the modify fails rather than releasing a database
  nobody read.
- The gate is evaluated in the same pass as the ADD, so a standalone or
  green-field database releases with no added latency and the seed path is
  unchanged.

### The condition lives on the SlapdDatabase (revises decision 7)

The decision is per database, so the condition is too:
`AuthorshipRecovered=False/Held`, naming the pod, its serverID, the
`contextCSN[s]` it is waiting to reach and any missing witnesses. The cluster
controller reads the held pods from there to keep them out of the rotating
write endpoint (ADR-037; the hook is `eligibleForWrites`, waiting for this).

### `SlapdForceWritable` comes last

Decision 5 stands and is implemented last. Until then a mesh whose declared
site never answers holds every rebuilt pod, and a new mesh's founder, until it
does: genesis waits for every declared site to answer, even empty. The e2e lane
installs every site and never hits it. The interim escape is writing
`olcReadOnly: FALSE` by hand, which the operator reads as released; it works
and leaves no audit trail, which is what `SlapdForceWritable` adds.

## Amendment (2026-12-03): what the repro has to build

Test discipline item 1 asks for a write "the instant it answers". That alone
does not reproduce the defect, measured on a three-pod single site: a write
that landed in the middle of the rebuilt pod's first refresh lost nothing,
because that refresh had started with an empty cookie and delivered everything
its provider held. Only the refreshes started after the write carried a cookie
with the write's CSN under the pod's own serverID, and from then on no provider
sent an older entry under it.

So an entry is lost when the provider that served the first refresh did not
yet have it: the pod died while its latest writes had reached some peers and
not others. That is ordinary replication lag, and it matches the 2026-10-16
measurement, whose missing entries were written "shortly before its disk was
destroyed", under load.

The e2e builds that lag with NetworkPolicies on three RW pods. The pod to be
rebuilt writes while one peer is cut off, its last writes reach the other peer
only, and after the rebuild its only reachable provider is the peer that lacks
them. The cut is proven on the path it blocks, with a canary entry, before the
spec relies on it: a policy governs new connections only, and on the lab a
label change took over 15 s to reach a pod's identity on one node.

## Amendment (2026-12-03): a witness that does not serve the database

The 2026-12-02 rule says a pod answering `noSuchObject` holds nothing. A pod
that has no such database never gets that far: the read binds as the
database's replication identity, which is created with the database, so the
bind fails with `invalidCredentials` and the witness counts as missing. Found
on the first mesh cycle: a database added at one site held there until the
other sites had it too, its seed was refused, and it never reached `Running`.
Adding a database to a mesh is applied site by site, so a deployment would
hit the same.

A witness is therefore asked first, anonymously, which suffixes it serves
(`namingContexts` on the rootDSE). One that does not serve the database's
suffix has answered and holds nothing. Only one that serves it is bound to and
read, and any failure there is missing, as before. A wrong password still
holds; a rootDSE that cannot be read holds too. The same applies to local
witnesses, where it shortens the hold while a sibling pod has not yet created
the database.

## Amendment (2026-12-03): the two stamps, and how `SlapdForceWritable` is honoured

**The init container stamps a lost data volume.** On a read-write pod, before
slapd starts, every database on the `data-dirs` list whose `cn=config` entry
exists and whose directory holds no `data.mdb` gets `olcReadOnly: TRUE` through
`slapmodify -n 0`. The rule reads the volume, not a marker: a database whose
data is gone has no history on this pod, whatever happened to it. The stamp is
read back and fails the pod when it did not take, unlike ADR-034's table,
which may refuse and still boot, because an unstamped empty database is the
defect itself. Measured red first on a three-site mesh: with only pod-0's data
volume lost and its last writes held by one cut-off peer, the rebuilt pod
accepted a write at once and the operator reported nothing held.

**The restore Job reuses that rule.** It runs the same script between the wipe
and `slapadd`, when the database has no data, with this database's directory
as the whole list, so there is one rule for "this volume's history is gone"
and not two. An init image older than the script logs a warning and restores
anyway: refusing would leave the cluster scaled to zero over a version skew.

**`SlapdForceWritable` has its own reconciler, and it writes `olcReadOnly`.**
This is a second writer of the attribute, against the 2026-12-02 rule of one.
`NoPriorHistory` is all-or-nothing: the request is refused if any held pod's
history is contradicted, so every held pod of every named database is read
before anything is released, which a per-database reconcile cannot do. The
conflict the one-writer rule guards against does not arise: the request
writes only `FALSE`, which is also the gate's release value, and the gate
writes `TRUE` only in consumer-only mode, which the request refuses. The
release is written on the connection that read the pod's local value, as the
gate's is.

How it is honoured, beyond decision 5:

- **Honour time** is the first pass in which every named database exists on
  every read-write pod that answers. Until then the request is `Pending` and
  says why, which lets it be applied together with a new mesh's founder. A
  pod that does not answer, or whose object does not exist, is not waited
  for: it is not assessed, not released, and named in the decision. Waiting
  for it would block the request in the cases it exists for, a lost node or
  a partition; the first mesh run did exactly that, with the request
  `Pending` behind the very pod whose silence caused the hold.
- **Nothing held at honour time refuses the request** (`NothingHeld`). It is
  one-shot: a request that waited for a hold would be the standing
  permission decision 5 rejects.
- **`NoPriorHistory` is contradicted** by any answering copy, the pod's own
  included, that carries a `contextCSN` under the serverID of a pod being
  released. A restored pod therefore cannot be released with it.
- **The evidence** is one record per released pod and database: the serverID,
  the hold's reason, the local value, and every witness asked, answered or
  not, with its value under that serverID.

## Amendment (2026-12-06): the hand release is the release

Decision 5 keeps its substance and loses its vehicle. The undecidable case
still gets a human, because nothing inside the site can decide it. The
`SlapdForceWritable` kind, its reconciler and its RBAC are removed. What
releases a pod the gate cannot is the hand-written `olcReadOnly: FALSE` that
the 2026-12-02 amendment described as the interim escape: one LDAP modify per
held pod and database, as the config admin. The kind was in no release.

Why:

- **The genesis ceremony is gone.** The `namingContexts` amendment
  (2026-12-03) lets a site that does not serve a database yet answer for it,
  and hold nothing. A mesh installed site by site, and a database added to a
  running one, release on evidence. What still holds without end is a declared
  site that does not answer at all, and that is a declared disaster, or a site
  declared before it is installed. A kind was justified by the first step of
  every new mesh; it is not justified by this.
- **The gate already honours the hand release.** `readOnlyWrite` writes `TRUE`
  only in consumer-only mode and never writes over `FALSE` in peer mode, so a
  database released by hand reads as released on the next pass and stays so.
- **One writer again.** The kind needed a second writer of `olcReadOnly`,
  against this ADR's own rule, and an argument for why the two could not
  disagree. The operator's single predicate is the only writer again. The
  other hand on the attribute is the human's, which ADR-002 sanctions for
  `cn=config`.
- **`NoPriorHistory` could check only the copies that answered**, and the
  hold reports that same distinction before anyone asks: `Behind` means a
  reachable copy is ahead, so the answer is to wait and never to release;
  `WitnessesMissing` names who could not be asked, which is the question only
  a human can answer.
- **It is an event, not desired state.** Declarative management gains nothing
  from a kind that is spent on its first reconcile. Unlike `SlapdBackup` and
  `SlapdRestore`, it also needs nothing run inside the cluster next to a
  volume.

What is given up, stated plainly:

- **The evidence record.** `status.evidence` kept, in the cluster, every
  witness asked and its value at the moment of release. Nothing records that
  now unless the human does: the runbook has them save the `SlapdDatabase`
  status first, which carries each hold's reason, serverID and missing
  witnesses, but not a value per witness. Nor is there an event carrying the
  reason for the release.
- **The checked assertion.** A `NoPriorHistory` request was refused when a
  reachable copy contradicted it. A hand release on a `Behind` hold is refused
  by nothing; the runbook says not to, and the entries then lost are the ones
  this ADR exists to keep.

One writer of `olcReadOnly` (the operator), plus the human: that is the model.
The pass that finds `FALSE` does not evaluate the gate for that database, so
the hold leaves `status.authorshipHolds` and the write endpoint takes the pod
back.

Superseded by this amendment, and left as written above: decision 5's API
block and its two assertions; decision 6's closing sentence on what the kind
and `spec.assertion` name; the Consequences "Multi-site genesis gains one
ceremony" and the genesis assertion in "Seeding is ordered behind release";
item 3 of the test discipline; "`SlapdForceWritable` comes last" in the
2026-12-02 amendment; and everything on how the request is honoured in the
last 2026-12-03 amendment, whose two paragraphs on the stamps stand.

No e2e spec is dedicated to the hand release. To the operator a hand release
is its own release: both leave `olcReadOnly: FALSE`, and `readOnlyWrite` never
writes over it in peer mode. `TestReadOnlyWrite` pins that, and goes red under
a mutation that re-gates a released database; every spec that writes to a
released database depends on the same rule.

A mesh spec that rebuilt one pod while its site was cut off could not build a
`WitnessesMissing` hold, measured on a three-site mesh: while a peer site is
unresolved the operator withholds a database's whole stanza set (ADR-031
decision 6, amendment of 2026-12-06), so the rebuilt pod has no stanzas, does
not refill from its local peers, and is held `Behind` for the length of the
cut. That is the hold the runbook says never to release, and it is the right
answer there: the local peers are ahead.

**Two corrections to "What does not change".** That Consequence says "No image
change" and lists RBAC as untouched. Neither survived the implementation. The
init image gained the stamp script (`authorship_stamp.py`), which the init
container and the restore Job both run, so the stamps need an init image that
carries it. And the operator gained `get` on `persistentvolumeclaims`, read
directly from the API server, because a local witness is an ordinal whose
data PVC exists.

## Amendment (2026-12-11): an interrupted refill, and what a refilling pod serves

Decision 2 says the release condition "cannot be satisfied by cheating,
because decision 1 forbids the cheat": `contextCSN[s]` moves only by a local
write, which read-only blocks, or by receiving entries authored under `s`.
There is a third way, and read-only does not block it, because it is not an
operation. **slapd writes the value itself at startup.**

### What slapd does when a refill is interrupted

`syncprov_db_open` (2.7.2 `syncprov.c:4115-4146`): when the suffix entry
exists and no `contextCSN` is stored, it generates one, under the pod's own
serverID, at the current time. A genuinely empty database (no suffix entry)
gets none. A pod refilling into an empty database passes from the second state
to the first within seconds of the first entry arriving, and nothing writes a
`contextCSN` until its refresh completes. Stopped in that window, by SIGTERM
or SIGKILL alike, it restarts with a value ahead of all its content:

- **The pod loses its own history.** Its cookie now claims serverID `s` up to
  the restart, so every provider suppresses the entries under `s` it has not
  received yet (`syncprov.c:3043`). The gate compares the generated value
  against the witnesses, finds none ahead, and releases. Found by the e2e
  suite (`dataloss_recovery_test.go` and `authorship_gate_test.go` red in one
  run, after the operator restarted a held pod mid-refill under ADR-056
  decision 8; earlier green runs were timing).
- **The peers can lose it too.** If the pod's journal is in the same state,
  slapd generates its `contextCSN` the same way. A peer's delta consumer then
  gets "refresh required" from that journal, falls back to a full refresh of
  the half-filled data database, and `syncrepl_del_nonpresent` deletes every
  entry under `s` at or below the generated cookie that the pod did not list
  (`nonpresent_callback`, bounded per serverID by the provider's cookie). The
  deletes replicate.

Reproduced without Kubernetes or the operator: plain upstream 2.7.2, three
multi-provider nodes, 10,000 entries authored by the node that is rebuilt, the
rebuilt node stopped once it held about 2,000:

| arm | runs | rebuilt node | peers |
|---|---|---|---|
| as built (journal checkpoint `1 1`), SIGTERM or SIGKILL | 4 | 3,002-3,004 of 11,002, witness entry missing, after release too | intact |
| journal without a checkpoint, SIGKILL | 2 | 3,002-3,003 | about 8,000 deletes each; every node at 3,002-3,003 |
| journal without a checkpoint, SIGKILL, hold ACL (below) | 2 | 3,001-3,003 | intact; the fallback got `noSuchObject` |
| refill marker and hold ACL (below), SIGTERM or SIGKILL | 5 | complete, witness present | intact |

ADR-024's journal checkpoint `1 1` kept the peers intact in the first arm, by
accident: the journal stored the **maximum of the refilled entries** under `s`
(a partial maximum, not a watermark), every peer's cookie was newer, and the
journal refused them (`consumer state is newer than provider`). It depends on a
checkpoint having been written before the stop. Upstream's default has none.

### Decision

**1. An interrupted refill is restarted from empty.** On a read-write pod the
init container writes a marker into every data directory on the `data-dirs`
list that holds no `data.mdb`, before slapd starts. The list comes from the
ConfigMap, not from `cn=config`, so the marker is in place even when the
database does not exist yet and the operator ADDs it later. At every start:

| marker | the database's `olcReadOnly` in `slapd.d` | action |
|---|---|---|
| present | `TRUE`, or no entry | wipe data and journal, keep the marker |
| present | `FALSE`, data present | delete the marker |
| present | `FALSE`, no data | keep it: a new refill begins |
| absent | anything, no data | write the marker |
| absent | anything, data present | nothing |

The marker is on only when the operator has said the cluster is not
consumer-only (`consumer-only: false` in the same ConfigMap): a consumer-only
database is held for good, and an operator that predates the key gets the old
behaviour. The release (`olcReadOnly: FALSE`, by the gate or by hand) is the commit: one
`cn=config` write, and only a verified copy reaches it. A wiped database is
empty again, slapd generates nothing, and the refill starts with an empty
cookie. The journal goes with the data: it holds no authorship while the pod
is held, and a journal describing a discarded copy is exactly the generated
state above. Wiping both is the state a lost pod starts from.

A restore writes no marker and removes one it finds: its copy is complete and
its `contextCSN` comes from the artifact.

**2. A held pod does not serve a full refresh.** While held, the data
database's first `olcAccess` clause denies the replication identity; the
journal keeps its grant. A peer's delta consumer still reads the journal; its
fallback to the data database gets an error (`noSuchObject`), deletes nothing,
does not move its cookie, and retries, served meanwhile by its other providers.
An error and never an empty answer: a successful empty refresh is what a
consumer reads as "the provider holds nothing". The clause is constant,
`to * by dn.children="cn=slaptain-auth" none by * break`: it denies every
node-local replication identity (each database's is a child of that suffix,
ADR-027) and passes every other identity on, and being constant, the offline
stamp can write it from the database's `cn=config` entry alone. A database with
no declared ACLs carries it followed by `to * by * read`, slapd's default
restated, because any `olcAccess` value replaces that default (`acl.c`); the
release deletes the attribute again. The clause goes in wherever
`olcReadOnly: TRUE` does (the ADD, the init stamp, the restore stamp) and comes
out in the modify that releases.

**3. A held database is synced.** `olcDbNoSync` converges to the declared value
and not held, so a refill commits durably and "released" implies "on disk".
Live, `olcDbNoSync` applies to the open environment at once.

**4. Not restarting a held pod is a courtesy, not a guard.** It saves a refill;
correctness no longer depends on it, because pods are killed at inconvenient
times by things the operator does not control.

**Decision 2's sentence is corrected, not its predicate.** The predicate still
measures the right quantity. What makes it honest is that a refill never
reopens: decision 1 above.

### Residuals

- **Livelock.** A pod killed during every refill never finishes. It fails
  visibly and safely: held, refilling, `AuthorshipRecovered=False`.
- **`noSync` at the release.** Relies on an LMDB sync flushing commits made
  under `noSync` before it was turned off, and on that live modify being safe.
  Both to be verified; until then a stated residual for `noSync` deployments.
- **Peers refused by a held pod** keep retrying it until release. After release,
  its journal's partial maximum can keep refusing them until the pod writes
  (ADR-045 case 1).
- **Read-only pods** run no syncprov and generate nothing. Reasoned, not measured.
- **A held remote witness answers as empty.** The remote read binds as the
  replication identity, so a held pod refuses it with `noSuchObject`, which the
  gate reads as "holds nothing", the same as a database not yet filled. A
  complete-but-held remote copy no longer shows the `contextCSN` it holds. This
  is the cross-site question decision 5 leaves to a human; it is not answered
  here.
- **A backup taken from a held pod** reports `SourceSuffixHealthy=False`
  (`SuffixMissing`): the probe reads the refusal as a missing suffix. The copy
  is partial, so the warning is right in substance and wrong in its reason.
- **Upgrade window.** A database already held when the operator is upgraded
  gets the clause on the operator's next pass, not before; the init stamp skips
  databases already `TRUE`.
- **`envFlags`** with `nosync`, `mapasync` or `nometasync` weaken decision 3.
  They are create-only (ADR-024) and outside it.

### Test discipline

The repro is the podman harness above, committed as the upstream-facing
reproduction. The e2e spec stops a rebuilt pod mid-refill (`--grace-period=0`)
and asserts that it comes back complete and that no peer lost an entry, red on
the code before this amendment. The marker's rule table and the held-state
predicates are pure functions, tested red-first. The journal-without-checkpoint
arm cannot be built in the suite (ADR-024 converges the checkpoint); the harness
carries it.
