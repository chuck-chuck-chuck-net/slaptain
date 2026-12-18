# Reconcile & Replication Fixes

Log of bugs found and fixed in the operator's reconciliation loop and replication setup.
Kept to prevent running in circles when debugging similar issues in the future.

---

## 2026-12-17: conditions that outlived their evidence

**Symptom:** a one-pod replicated cluster never had `PodsResponsive` (#122,
measured with the v0.7.0 images). Read from the code, not reproduced: a
replicated cluster scaled from three pods to one keeps `PodsResponsive=True`
and `ReplicationConverged=True` from its last three-pod pass, and a backup
taken then records `SourceConverged=True/ClusterConverged`.

**Root cause:** the status is applied whole from what the pass read, so a
condition whose writer a pass skips stands at its last value, with a
`lastTransitionTime` that says nothing about when it was last checked. Three
instances:

1. `PodsResponsive` was written inside the CSN check, which ran only under
   `replication.enabled && ready >= 2 && len(dbInfos) > 0`. Its evaluator
   handled "no readings" correctly (`Unknown/NoPodsQueried`); it was never
   called.
2. `ReplicationConverged`, same gate; and its evaluator returned `Silent` on no
   readings, which suppressed the write. With one pod it would have been worse:
   a database with one reading was skipped, so the verdict was a vacuous
   `True/CSNsMatch`.
3. The TLS gate wrote neither, so both stood for as long as the gate held.

**Why no test saw it:** every fixture is replicated with at least two pods and
TLS on, and none drops below two Ready pods while it is observed.

**Fix:** one total evaluate function per condition, called on every pass that
reaches observation (`setCSNConditions`); a gate decides what evidence is
gathered, never whether the condition is written. The readings gate is
`csnReadingsGate`: `ready >= min(2, replicas)` replaces `ready >= 2`, which
admits a one-pod cluster and changes nothing for a multi-pod one. Nil readings
give both conditions `Unknown/NoPodsQueried`, the message saying why;
`ReplicationConverged` gains `Unknown/TooFewPods` for a one-pod cluster and
loses `Silent`; with replication off both are removed. The TLS gate calls the
same function with no readings. `sourceConvergedCondition` checks for a
non-participant before it mirrors the condition, so a one-pod cluster without
a peer keeps recording `True/NotReplicated` now that it carries `TooFewPods`.
ADR-030 and ADR-008 amendments 2026-12-17.

**Where the rule does not reach, on purpose:**

- Passes that return before observation freeze both conditions: a restore in
  progress and a failed mesh resolution. Their own conditions and the phase
  say why, and `monitoring/prometheus-rules.yaml` documents the frozen
  observation for both.
- `ControlChannelEncrypted` is written only when `ready > 0`, and a standing
  certificate rejection is kept until a dial shows otherwise (ADR-058). That is
  a latch by design: a rejection is not disproved by the absence of a dial.

**Evidence:** the envtest *CSN-derived conditions follow their evidence (#122)*
runs a whole `Reconcile` on a three-pod replicated cluster with a database,
both conditions standing `True`, and the StatefulSet at one Ready pod: red
before the change (`PodsResponsive: True/FromAnEarlierPass`), after it both
`Unknown/NoPodsQueried` naming "1 of 3". Its second case turns replication off
and expects both removed; with the removal mutated away it fails on
`PodsResponsive` still present. `TestCSNReadingsGate` red on "one desired, one
Ready" against `ready >= 2`; `TestEvaluateLocalConvergence` red on no readings
(`Silent`, nothing written) and on one pod (`True/CSNsMatch`);
`TestSetTLSBlockedStatus` red on every row (`True/FromAnEarlierPass` stood);
`TestSourceConvergedCondition` red on the one-pod no-peer cluster carrying
`TooFewPods` (`Unknown/ConvergenceUnknown`).

**Lesson:** a condition derived from readings has to be written when there are
none, or it reports the last time there were.

---

## 2026-12-17: a cluster that lost every pod reported it was starting up

**Symptom:** a one-pod cluster that had run for months, given an image that
does not start, read `phase: Bootstrapping` with `Ready=False 0/1` (#122,
measured with the v0.7.0 images). `Bootstrapping` advises patience; the
cluster was down.

**Root cause:** `setReadyPhase` derived the phase from the ready count alone:
zero Ready read-write pods was `Bootstrapping`, whatever the cluster's past.
The cluster used to know its past: `status.bootstrapComplete` recorded that the
operator had seeded it. ADR-004 moved seeding to each `SlapdDatabase` and
dropped the field without a successor, so nothing recorded that a cluster had
ever been whole, and `slctl inspect` inferred "bootstrap complete" from
`phase == Running`. A second, independent rule disagreed: the TLS gate set
`Degraded` for a short cluster with a StatefulSet, even at zero Ready, and
`Bootstrapping` when the StatefulSet was missing, against the raw
`spec.replicas`, and never wrote `Ready`.

**Why the previous phase cannot stand in for the record:** other paths
overwrite it (`Error` on a failed mesh resolution, `Running` then `Restoring`
in a restore), so a phase read back is not history (ADR-061 option 1).

**Fix (ADR-061):** `status.formedAt`, set once on the first normal pass that
sees every desired read-write pod Ready. It is written by `markFormed` after an
uncached read, as a status apply that carries only that field, under the field
manager `slaptain-formation`; `applyStatus` blanks it from the main apply, so
a main apply built from a read older than the formation write removes nothing.
The phase is `clusterPhase(formed, ready, desired)`, and both the normal pass
and the TLS gate reach it through `setReadyPhase` (ADR-029 amendment
2026-12-17). Nothing else reads the record. `slctl inspect` reports it as a
`Formation:` line instead of a `bootstrap` check.

**Evidence:** `TestClusterPhase` red on "formed, 0 ready" (`Bootstrapping`)
before the change; `TestSetTLSBlockedStatus` red on the missing `Ready` and
both changed gate cases. The envtest *Formation record (ADR-061)* applies
`formedAt` under the formation manager, then a main apply from a read that
predates it: the field survives. Mutated to write under the main manager, the
same test fails with the field removed; mutated to stop blanking it in
`applyStatus`, the main manager takes co-ownership.

**Lesson:** a status field that records an event cannot be carried by an apply
that re-sends what the pass read: give it its own field manager. And the phase
is decided in one place.

---

## 2026-09-14: `cleanupPolicy: Delete` could not delete the databases it exists for

**Symptom:** none — and that is the point. `kubectl delete slapddatabase <x>`
with `spec.cleanupPolicy: Delete` returned promptly, the CR disappeared, and the
database kept being served by every pod with no CR left to manage it. Neither of
the two policies the user can choose between. Found by code audit on 2026-09-14
while root-causing the dangling-logdb defect (ADR-026), recorded in
`docs/BACKLOG.md` as **argued from code, never observed**, and deliberately not
folded into that change.

**Verification of the recorded claim (it was true):**

- *Observed live*, t3e, 3-replica replicated cluster, OpenLDAP 2.7.1: the data
  database `olcDatabase={1}mdb,cn=config` carries two children,
  `olcOverlay={0}syncprov` and `olcOverlay={1}accesslog`. Its journal
  `cn=accesslog-example-db` sits **above** it at `{2}`.
- *Source-confirmed* at the shipped version: `servers/slapd/bconfig.c:6931`,
  `else if ( ce->ce_kids ) rs->sr_err = LDAP_NOT_ALLOWED_ON_NONLEAF;` — slapd
  does not cascade. The branch is live because `servers/slapd/slap.h:73` defines
  `SLAP_CONFIG_DELETE` unconditionally in the tree our `.deb`s are built from
  (ADR-021); without it the whole delete path would answer
  `unwillingToPerform`, which would have made *every* policy-Delete fail, not
  just the replicated ones.
- Still *argued*, not measured: the `66` on the wire. Confirming it needs a
  destructive write, which is what the new e2e does.

**Root cause:** `deleteDatabaseFromPod` resolved the data DB's
`olcDatabase={N}` DN and issued a bare `conn.Del` on it. A replicated data
database is never a leaf, so the delete could only ever fail — on precisely the
databases the policy matters for. `removeAccesslogDBAt` had deleted
children-first since ADR-019 for exactly this reason; the teardown path never
learned it.

Three defects sat on top of that one:

1. **The failure was swallowed.** `deleteFromAllPods` logged "best effort" and
   `handleDeletion` removed the finalizer regardless, so a teardown that
   achieved nothing looked identical to one that worked. ADR-005 already said
   the opposite: "The finalizer is not removed until all reachable pods have
   been processed [...] An admin can manually remove the finalizer to force
   deletion."
2. **The accesslog DB was never reaped.** `cn=accesslog-<db>` and its
   `/accesslog/<db>` LMDB survived with nothing referencing them.
3. **RO pods were skipped.** The loop walked `spec.replicas` only, while an RO
   replica carries its own copy of the data database (`cn=config` is node-local,
   ADR-002). Even the non-replicated case — the one that did work — left the
   database served on the RO fleet.

**Why it was hard to spot:** no e2e ever deleted a `SlapdDatabase` with
`cleanupPolicy: Delete`. Both fixture databases are `Retain`, and ADR-013 defers
hot database add/remove, so the whole path had no coverage at all. Nothing logs
above `Info`, and the CR vanishing looks exactly like success.

**Fix:**

- A pure planner, `planSubtreeDeletion`, orders one subtree search's DNs
  deepest-first, so children (and any grandchildren) go before their parent.
- The data database is taken **first**, then the accesslog DB. Order is
  load-bearing in that direction only: the data DB's accesslog overlay carries
  the `olcAccessLogDB` that names the log, so removing the log first would leave
  a dangling reference — silently written, fatal at the pod's next startup, the
  exact ADR-026 state. Taken this way round, an interrupted teardown leaves an
  unreferenced log DB, which is inert and reaped on the retry.
- ADR-026 R1 is honoured by construction, not by care: the data-DB delete
  renumbers everything above it (`bconfig.c`'s "renumber siblings" loop — on
  t3e the log would slide `{2}` → `{1}`), and `removeAccesslogDB` re-resolves
  the log by `olcSuffix` with its own search. No DN crosses the delete. The
  backlog's "re-resolve nothing afterwards, the connection is closed
  immediately" holds for the *caller* but does not license pre-resolving both
  DNs up front.
- ADR-026 R2 is satisfied: with one log per data DB (ADR-019) the log has
  exactly one referent and it is the CR being finalized. The authorisation is
  the operator's own naming convention, not a reference count over other
  databases' overlays — which is what made the withdrawn R8 migration an R2
  violation.
- Teardown failures now keep the finalizer and retry with backoff, with the
  manual-override instruction in the error. Every pod is still attempted before
  returning, so one unreachable pod does not hide the rest.
- `databasePodHosts` enumerates RW **and** RO pods from the cluster CR.

**Regresses:** nothing on the steady-state path — none of this code runs outside
a `SlapdDatabase` deletion with `cleanupPolicy: Delete`. `Retain` is untouched
(it never enters the branch). `findDataDBDN` keeps its contract; the teardown
uses a new `findDataDBDNOptional` so "already gone" stays distinguishable from
"could not look".

**Newly reachable:** the teardown itself, which could not previously complete on
a replicated database. And the finalizer can now genuinely block a CR deletion —
intended by ADR-005, unreachable until now.

**Not covered:** syncrepl stanzas on *external peers* that name a torn-down
database. Out of scope: a peer's stanzas follow its own CRs, and ADR-013 defers
hot database add/remove. In-cluster stanzas need nothing — they live on the data
DB entry and die with it.

**Coverage:** unit, red-first, on both seams (`planSubtreeDeletion`,
`databasePodHosts`) against stubs encoding the old behaviour. e2e
`tests/e2e/cleanup_policy_test.go` (`Label("cleanup-policy")`): replicated +
`Delete`, non-replicated + `Delete` (positive control — this one always worked),
`Retain` (positive control — must leave everything), then re-adoption per ADR-005
so the fixture is left as found. Red by construction against the pre-fix build on
two counts: the replicated database's suffix survives in `cn=config`, and so does
`cn=accesslog-cleanup-del-db`.

**Lesson:** an opt-in destructive policy with no e2e is a policy nobody has ever
run. The bug was three lines from a correct implementation of the same rule
(`removeAccesslogDBAt`) in the same file — proximity is not propagation.

---

## 2026-09-14: the R8 accesslog migration stranded an olcAccessLogDB and made a pod permanently unbootable

**Symptom:** a full e2e run with `E2E_ACCESSLOG_MIGRATION=1` left `slapd-2` on
one site in CrashLoopBackOff; 16 specs failed, all downstream of that one
unreachable pod.

```
accesslog: "logdb <suffix>" missing or invalid.
backend_startup_one (type=mdb, suffix="dc=second,dc=example,dc=net"): bi_db_open failed! (1)
slapd stopped.
```

Its persisted `cn=config`, read off the config PVC: `olcDatabase={1}mdb` (db2's
data) carried `olcAccessLogDB: cn=accesslog` — **a database that was no longer in
the config**. Its own log `cn=accesslog-example-db2` existed at `{4}`, orphaned
and unreferenced. db1's data at `{2}` was correct. The pod had served normally
for ~45 minutes before the restart that killed it.

**Root cause — two defects stacked, both now named as classes (ADR-026):**

1. **C1 — a refcount over state you do not own is a TOCTOU.** R8's delete of the
   shared log was reference-counted over the accesslog overlays of *other*
   databases (ADR-019 R8 amendment 2). `planAccesslogMigration` took one
   observation; `migrateLegacyAccesslog` then ran `removeDataDBOverlay` and only
   afterwards `removeAccesslogDBAt`. In that gap another writer re-created a
   reference. Reconcile serialization is irrelevant and was verified so:
   `MaxConcurrentReconciles` is unset, so every `SlapdDatabase` reconcile is
   already serialised — **the competing writer was not a reconcile.** Here it was
   the R8 e2e's own pre-state manufacture (`makeLegacyAccesslogLayout` deletes
   both overlays, inserts the legacy log, then re-adds both); in production it is
   a hand edit, which ADR-002 sanctions.
2. **C2 — the repair is keyed on the artifact you delete.** `DropOverlay` fired
   only when the legacy *database* was found, so the moment the delete succeeded
   the plan was empty by construction — and `ensureAccesslogOverlay` deliberately
   never converges `olcAccessLogDB` on an existing overlay. "Overlay names a
   database that does not exist" was an **absorbing state**: nothing observed it,
   reported it, or repaired it, ever.

**The interleaving, forced by the surviving `{N}` ordering** (the operator log
from the original fresh setup on that pod gives the creation order, and slapd
appends new databases at the end):

| step | resulting `olcDatabase={N}` order |
|---|---|
| fresh setup | `{1}`db2 data, `{2}`db2 log, `{3}`db1 data, `{4}`db1 log |
| manufacture drops both per-DB logs | `{1}`db2 data, `{2}`db1 data |
| manufacture inserts legacy at the lowest data index | `{1}`**legacy**, `{2}`db2 data, `{3}`db1 data |
| db1 reconcile: `ensureAccesslogDB` appends db1's log | … `{4}`db1 log |
| db1 reconcile: `migrateLegacyAccesslog` — refcount reads 0 because db2's overlay is absent *right now* — deletes `{1}` | `{1}`db2 data, `{2}`db1 data, `{3}`db1 log |
| db1 reconcile: re-adds its own overlay → `cn=accesslog-example-db` ✓ | |
| manufacture re-adds db2's overlay → `cn=accesslog` (legacy still existed at this instant — see below) | |
| db2 reconcile: appends its log; the fast-path search finds no `cn=accesslog`, so the plan is never formed; `ensureAccesslogOverlay` sees an overlay present and no-ops | `{4}`db2 log — **dangling, permanently** |

The final numbering — db1's log *below* db2's, despite db2 having been created
first — matches this and only this ordering.

**Why the timing is pinned rather than guessed:** slapd validates `logdb` twice,
differently. Online (an LDAP add/modify) `accesslog_cf_gen` calls
`select_backend` and **rejects** a suffix with no backend —
`CONFIG_ONLINE_ADD(ca)` is `!(ca->lineno)` and `bconfig.c` fakes `lineno = 0`
exactly when the write arrives as an LDAP operation. Offline (reading `slapd.d`
at startup, `lineno = 1`) it only stashes the suffix, and `accesslog_db_open`
resolves it — NULL backend → the message above → return 1 → `bi_db_open failed`
→ exit. So the manufacture's re-add **must** have happened while the legacy
database still existed, which places the operator's delete after it. You cannot
create a dangling reference over the wire; you can strand one by deleting its
target, and nothing notices until the restart it then prevents.

**Why it was hard to spot:** every layer read healthy. The write that caused the
damage was a *delete on another database's behalf*, not a write to the broken
one. The running server kept serving off its already-resolved `li_db` for 45
minutes. `slctl inspect` classified the surviving legacy-naming `olcAccessLogDB`
as an informational "legacy" note (legitimate mid-migration) and, worse,
suppressed its own "log database absent from cn=config" issue precisely when that
note fired — both halves muted. And the R8 unit tests are a pure predicate over
observed state, so they cannot see either a DN lifetime or an evidence lifetime.

**Fix: R8 is withdrawn** (ADR-019 amendment 2026-09-14), and the rule is written
down as ADR-026 (R1 positional DNs — already implemented; R2 no destruction on
unowned evidence; R3 trigger the repair on the condition it repairs). Removed:
`migrateLegacyAccesslog`, `planAccesslogMigration` and their helpers, the unit
test, the gated e2e and its `E2E_ACCESSLOG_MIGRATION` plumbing. Kept, with
rewritten rationale: `removeAccesslogDB`/`removeAccesslogDBAt` (the ADR-010
demotion reap, still the live renumbering path) and `unwantedLogDBChildren` (the
mis-attached-overlay reaper, now cited against the renumbering class rather than
against R8). Added: `slctl inspect` reports an `olcAccessLogDB` naming a database
the pod does not have as an **issue** naming the consequence, instead of a note.

**Red-first record.** Two reds, both observed before any implementation.
The first is the defect itself — a temporary assertion on the pure seam, deleted
with the function it indicts:

```
--- FAIL: TestPlanAccesslogMigration_DanglingOverlayIsUnrepairable (0.00s)
    accesslog_migration_test.go:166: planAccesslogMigration = {DropOverlay:false DeleteLegacyDN:}, want DropOverlay=true: the overlay names cn=accesslog, which is not a database on this pod — slapd will refuse to start
```

The second survives as committed coverage, and is the replacement for the
withdrawn automation:

```
--- FAIL: TestCheckAccesslogConsistency/an_olcAccessLogDB_naming_a_database_absent_from_the_pod_fails (0.00s)
    accesslog_test.go:484: status = "warn", want "fail" (detail: slapd-0/dbA: olcAccessLogDB still names the legacy cluster-shared log cn=accesslog)
    accesslog_test.go:488: detail "slapd-0/dbA: olcAccessLogDB still names the legacy cluster-shared log cn=accesslog" does not contain "not a database"
```

**Regresses / not covered:** nothing automatically converges a pre-ADR-019
cluster any more — the migration is a manual runbook (ADR-019 amendment) run with
the operator scaled to zero, and `slctl inspect` diagnoses the layout. The
interleaving table above is reconstructed from the persisted `cn=config` plus the
setup-time operator log, not from a logged `deleteLegacyDB=` line; the lab was
torn down before that could be pulled. Two defects found in passing are recorded
in `docs/BACKLOG.md` and deliberately not fixed here: `deleteDatabaseFromPod`
issues a childless `conn.Del`, so `cleanupPolicy: Delete` should fail
`notAllowedOnNonLeaf` on any replicated database (argued from code, never
observed); and the pre-existing `cn=replication` two-store item is unchanged.

**Lesson:** idempotence across your own repeated passes is necessary and not
sufficient — a second *writer* is not a second pass, and `cn=config` is a shared,
hand-editable, non-transactional store where any refcount you compute is already
stale when you act on it. And when a migration deletes the thing that triggers
its own repair, a partial migration stops being retryable and becomes permanent.

---

## 2026-09-14: `ReplicationConverged` compared CSN sets ACROSS databases — a shipped condition that was ~always False

**Symptom:** on any cluster with two `SlapdDatabase` CRs — the standard `example`
fixture, single-site included — `ReplicationConverged` reads
`False/CSNsDiverged` regardless of health, and every backup mirrors it as
`SourceConverged=False/ClusterDiverged` (ADR-014 amendment 2026-09-12 consumes
the condition verbatim). Measured live 2026-09-14 on a healthy three-pod mesh:
`local CSN divergence: 0.0s lag across 3 pods` — *diverged with zero lag* —
while db1's five-CSN vector and db2's three-CSN vector were each byte-identical
on all three pods. Earlier captures: `372.8s lag ... (2 query errors)` on a
completed backup, and `578.7s lag` on a freshly set-up mesh.

**Root cause:** `checkLocalCSNConvergence` appended every `(pod × database)`
vector into one flat list and `csnConverged` demanded pairwise identity across
the whole list — so it additionally required db1's vector to equal db2's, which
is false *by construction*: independent write histories, disjoint serverID
activity, last writes at unrelated times. The reported "lag" was
newest-across-all-databases minus oldest-across-all-databases, i.e. the age gap
between two different databases' last writes, not replication lag. Not a
regression: the function was born this shape (2026-04-28, `b564bf5`) with a
single-database mental model and was correct while exactly one database existed;
the two-database fixture landed 2026-08-25 and nothing asserted on the condition,
so it stayed false for 19 days until the db2 investigation tripped over it.

Two more instances of the same family lived in the same functions:

- The local verdict *decorated* its message with a query-error count but never
  changed on one, and a pass with fewer than two readable sets returned early,
  leaving the previous verdict standing untouched.
- `checkPeerCSNConvergence` silently `continue`d a database whose remote query
  failed and computed Synced/Lagging from whichever database answered — the
  db2 breakage read `Synced` off db1 while db2's remote binds failed err=49 on
  the same hosts. URI mode was worse: it returned on the *first* database that
  produced a CSN, and fell through to `Synced` when none did.

**Fix:** both verdicts move into pure seams (`csn_convergence.go`:
`evaluateLocalConvergence`, `evaluatePeerConvergence`) that group readings by
suffix. A database is converged when its own readable pods agree; the condition
is the AND over databases, `False/CSNsDiverged` naming the database(s) and their
per-database lag. Unreadable `(pod, database)` pairs cap the local verdict at
`Unknown/CSNQueriesIncomplete` and are named — positive evidence only — while an
observed divergence still wins as False. Peer-side, lag is computed within a
suffix, and a peer with an unverifiable database gets the new
`replicationState: PartiallyVerified` (severity: Unreachable and Lagging outrank
it; `lastError` names the databases) rather than borrowing the verdict of
whichever database answered. `csnConverged` itself is reused per group, not
re-derived. `connected` is untouched. See the ADR-008 amendment of the same date.

**Why it was hard to spot:** the condition is informational, so nothing broke
loudly; no e2e read it (the suite proves replication functionally, by
write-here-read-there); and the message *looked* like a real measurement —
"372.8s lag across 3 pods" reads as a diagnosis, not as a category error. The
live tell was absurd rather than alarming: `0.0s lag` on a cluster reported
diverged.

**Red-first record:** unit reds on both seams before the fix — the incident row
(`two healthy databases with different vectors are converged`) failed with
`Status = "False", want "True" ... "local CSN divergence: 96.5s lag across 3
pods"`; the strictness rows failed `Status = "True", want "Unknown"`; the peer
rows failed `State = "Synced", want "PartiallyVerified"` and, for the
cross-database row, `State = "Lagging" (lag "96.5"), want "PartiallyVerified"` —
lag fabricated out of two healthy databases. Live e2e red against the running
pre-fix operator: `ReplicationConverged=False (CSNsDiverged): local CSN
divergence: 0.0s lag across 3 pods`. The one row that was green from birth
(empty remote database → Lagging) was mutation-checked by running: breaking the
branch flipped it to `State = "Synced", want "Lagging"`; mutation reverted.
`tests/e2e/replication_converged_test.go` is the permanent guard (ungated).

**Lesson:** a health verdict must be computed on the axis its evidence lives on.
`contextCSN` is per database, exactly as `logbase` and the syncrepl bind identity
are (ADR-019 R9; 2026-09-13) — this is the third finding in a month where one
structure answered a per-database question on a cluster-wide axis. And a
condition nobody asserts on is a condition that can report a falsehood for
weeks: if a status field is worth shipping, it is worth one e2e.

---

## 2026-10-06: a database we could not read on OUR side reported the PEER `Synced` — and when every database failed, the peer was never asked at all

Same family as the 2026-09-14 entry above, and the mirror image of it: that one
computed a peer's verdict from whichever database answered *there*, this one
from a database that answered nowhere *here*. Two halves, one cause — missing
evidence converted into a positive claim about health.

**Symptom, half one (the pure verdict).** A peer reads
`replicationState: Synced` with an empty `lastError` for a database whose every
*local* contextCSN read failed. Reproduced by execution against the pre-fix tree
with the local baseline for one of two databases removed: `state="Synced"
lag="" lastError=""`. Live on any cluster where one database's local reads fail
while another's succeed — a per-database bind rejection, a database the
operator's identity cannot read yet, an accesslog that outgrew its limits.

**Symptom, half two (the caller).** When *every* local read fails, the site
publishes `connected: false` for every external peer, with an empty
`replicationState` and no `lastChecked` — a verdict on peers it never dialled.
Measured on the three-site lab on 2026-10-06 during a 2.5-minute inbound
blackout of one site (`monitoring/demo/blackout.yaml`): the cut site reported
both healthy peers down, while the two healthy peers correctly reported the cut
site `Unreachable`. The alert that fires off this is the one that names the
wrong site, which is why `SlaptainPeerUnverified` had to exist at all.

**Root cause.** `localNewest` is built in `evaluateLocalConvergence` from
readings that *parsed* — a failed read is skipped, so the database has no entry
in the map at all. In `evaluatePeerConvergence` that absence then walked
straight through every guard:

1. `localNewest[suffix]` on a missing key is the zero `time.Time`;
2. `lag := localNewest[suffix].Sub(remote)` is therefore hugely negative;
3. the remote-ahead/clock-skew clamp (`if lag < 0 { lag = 0 }`) turns that into
   **zero lag** — the clamp is right for what it was written for, a peer that
   received a write first, and it cannot tell that case from this one;
4. `verified[suffix]` is true, because the *remote* did answer, so the database
   is not counted as unverified either;
5. verdict: `Synced`, `lastError` empty.

Half two is the same absence one level up: `if len(dbInfos) > 0 && len(localNewest) > 0`
skipped the peer check entirely, and `Connected` was then derived from an unset
`ReplicationState` — `"" != Unreachable` is false, so `connected: false`. The
gate was presumably written as "do not compare against nothing", which is the
right instinct and the wrong place: the comparison is per database, so the
verdict belongs to the pure function that knows which databases it could not
read.

**Fix.** One rule, applied in `evaluatePeerConvergence`: a suffix whose
**local** baseline is zero or absent has no comparison basis. It is unverified —
named in `lastError`, contributing to `PartiallyVerified` — and never
contributes to `Synced` or to a lag figure. The check is on the *value*
(`IsZero()`), not on the key, because absent and zero are the same absence and a
later refactor that pre-seeds a key per database must not reopen the hole. It is
placed **before** the `remote.IsZero()` branch: checked after it, a database
empty on both sides would land in that branch, fall through as "nothing to
compare", and still be counted verified. Caller side, the `len(localNewest) > 0`
condition is deleted, so the peer is actually contacted and the blame lands on
the side that earned it. The zero-*database* case still skips — there is no
suffix to ask about, so a dial would yield `Unreachable` for a peer nobody asked
anything — but it now writes a `lastError` saying so, rather than leaving a bare
`connected: false`.

**The asymmetry is load-bearing.** The rule is one-sided on purpose:

- zero **local** baseline, remote readable → unverified (new);
- zero **remote** value, local baseline known → **`Lagging`** (unchanged).

The second is not missing evidence. We read both sides and theirs is empty while
ours has data: that is a peer that has not received the database, the single
most actionable cross-site fault there is, and `PartiallyVerified` would lose
it. "Zero on either side is unverified" is the natural wrong generalisation, and
a mutation run of exactly that turned both `Lagging` cases red.

**Why it was hard to spot.** Every ingredient was individually correct. The map
is built from successful reads *because* a failed read has no timestamp to
record; the clamp exists for a real case and is right for it; `verified` means
"the remote answered" and did so accurately. The defect is only visible where
the three meet, and it presents as the quietest possible output: `Synced`, no
lag, no error — a health claim with nothing in it to contradict. The caller-side
half was worse, because it was *loud* and pointed the wrong way: a site under a
network fault blaming two healthy peers reads as a three-way outage, and the
natural next step is to go and look at the peers.

**Coverage.** Four rows in `csn_convergence_test.go`, red first against this
tree (`State = "Synced", want "PartiallyVerified"` three times): the absent-key
case, the explicit-zero-value case, the empty-on-both-sides case, and the
asymmetry guard that restates the remote-zero row with the rule named, so an
implementation that collapses the two directions fails with a message saying
what it broke. The caller-side half has **no unit test and no injection seam** —
`checkPeerCSNConvergence` calls package-level `queryContextCSN` directly — and
building one was ruled out of scope. Its acceptance test is a re-run of
`monitoring/demo/blackout.yaml` against a deployed build, where the cut site
must report its peers with a filled-in verdict instead of a bare
`connected: false`.

**Lesson:** a clamp is an assumption about which of two readings is wrong. This
one assumed "the remote is ahead" and was given "we have no reading at all"; it
answered the question it was asked and the answer was health. Before clamping a
difference, check that both operands are evidence. And the caller-side half
repeats the 2026-09-14 lesson with the sign flipped — a verdict skipped is still
a verdict published, because something downstream derives a boolean from the
field you left unset.

---

## 2026-09-14: following ADR-025 D1 switched OFF ADR-025 D5 — `DataPresent` never engaged on a never-seeded database

**Symptom (measured, not argued).** On a healthy three-site mesh, read-only
right after a fully green suite (86 passed / 0 failed), founder-only seeding in
effect:

| site | databases | `DataPresent` | `seedApplied` |
|---|---|---|---|
| founder | `example-db`, `example-db2` | True/`RootEntryVisible` | true |
| peer 2 | `example-db`, `example-db2` | **Unknown/`NotSeeded`** | unset |
| peer 3 | `example-db`, `example-db2` | **Unknown/`NotSeeded`** | unset |

**4 of 6 databases on a fully replicated, fully healthy mesh had the ADR-025
Decision-5 detector disabled — because they had followed ADR-025 Decision 1.**
Peer sites omit `spec.seed` (that is the founder-only rule, and `tests/e2e.sh`
strips the block for every context after the first), `Status.SeedApplied`
therefore never latches, and `evaluateDataPresent` returned early on
`!SeedApplied` before probing any pod. A hidden glue suffix on a peer site would
have produced no operator-side signal at all — on the sites where a foreign-SID
DIT makes the anomaly most plausible.

**Root cause.** A guard scoped narrower than the invariant it protects — the
same class as the incident it was built for, one level down. `SeedApplied`
answers *"did WE write the initial data"*; the condition needed *"is data
expected here"*. Those were the same question only while the operator's own seed
was the sole way data could arrive, and ADR-011 (migration), ADR-010
(consumer-only), ADR-014 (`bootstrapFrom`) and finally ADR-025 D1 each broke
that equivalence without the gate being revisited. It was written that way
honestly: the original commit (`b73e7ec`, 2026-05-13) defined the condition as
"seeded once, root entry now gone" — for which `SeedApplied` was the correct
trigger. The gap was raised once before, on 2026-05-14 as open question #4 of
`docs/BUG-ANALYSIS-database-dirs-rolling-restart.md`, and never decided; its
suggested fix (drop the gate entirely) would have been wrong by itself — under
ADR-025's all-pods rule it makes every legitimately-empty peer site report
`False/DataMissing` on first bring-up.

**Affected shapes** (every never-seeded database, not just migration): each
non-founder site of a mesh; hot-migration clusters (ADR-011); consumer-only
clusters (ADR-010); `bootstrapFrom`-restored databases (ADR-014) — a database
the operator had *itself* just loaded with a full DIT reported "has not been
seeded yet" forever, since `markRestored` sets only `restoreApplied`.

**Fix (ADR-025 amendment 2026-09-14).** The probe runs on every reconcile of
every database. Seed state informs exactly one branch: what an *all-empty*
reading means. `False/DataMissing` needs `seedApplied || restoreApplied ||
dataObserved`; without any of those the verdict is `Unknown/NoDataYet` — a peer
waiting for its first refresh is not a data-loss alert. `dataObserved` is a new
one-way latch set only by seeing the root entry (a glue does not set it; an
unreadable pod does not either). Split visibility needs no latch at all, and a
ManageDsaIT-confirmed glue now reports `False/GlueSuffix` on its own — which
also covers a whole site that initial-synced from a glued provider. **No timer
anywhere:** emptiness becomes alarming through evidence that data once existed,
never through elapsed time.

The three ADR-025 probes had drifted into two divergent copies; they are now one
(`internal/suffixprobe`). slctl gains the distinction between "probe failed" and
"entry absent" — a failed read used to be tallied as *hidden*, which could
manufacture a per-pod-divergence FAIL out of a denied search (evidence that
degrades to empty on a read failure: the class the 2026-09-13 db2 finding named).
The backup probe is behaviour-identical bar an entryUUID now carried in the
healthy message.

**ADR-012 boundary.** `DataObserved` is memory of data's *presence*, the input
that could resurrect the reverted `verifySeedExists` (re-create on *absence*).
Nothing on the write path reads it; `seedNeeded` is extracted and unit-pinned in
both directions — observing data must not trigger a seed, and must not suppress
a founder's first seed either.

**Red-first record.** Unit reds on the new `aggregateDataPresent` contract
(seedless-and-empty must be `NoDataYet`, not `DataMissing`; glue must report
`GlueSuffix` in three shapes) — pasted in the commit. Honest note: the
*seedless split-visibility* row could not go red at unit level, because the
aggregation already handled it — the gate sat one layer up in
`evaluateDataPresent`, which is I/O-bound; that row's red is the e2e. The e2e
reds are red-by-construction on the two seedless lanes: `migration_test.go`
(`slaptain-db` carries no `spec.seed`) and `restore_test.go` (bootstrapFrom),
both asserting `DataPresent=True` where pre-fix code reports `Unknown/NotSeeded`
— plus a cross-site check in `tests/e2e.sh` asserting every site's databases
report True, which is the measured table above turned into a gate. Tests that
were green from birth (`seedNeeded`, the latch, the classifier) were
mutation-checked by running; each mutation's failure is pasted in the commit.

**Not covered:** RO pods are still outside `DataPresent` (slctl and the per-pod
e2e spec do cover them) — recorded in `docs/BACKLOG.md`. *Closed the same day:
the probe now visits the read-only fleet too, reporting an RO-only divergence
under its own reason `DataMissingOnReadOnlyPods` (ADR-025 amendment
"Decision 5's all-pods rule includes the read-only fleet"). No ledger entry of
its own: it extends an observability signal's reach, it did not fix a
reconcile-path defect.*

**Lesson:** when a decision changes *how data gets in* (founder-only seeding,
migration, restore), re-read every guard that keys on *how data got in*. And a
detector whose precondition is switched off by the very convention it was
written to support is worse than no detector, because the dashboard is green.

---

## 2026-09-13: multi-site seed race leaves one pod a permanent hidden GLUE suffix — and every backup from it unrestorable

**Symptom (two, apparently unrelated):** every restore Job in a multi-site e2e
run failed with `slapadd: dn="<suffix>" (line=1): (65) attribute 'dc' not
allowed` (clusters held at 0 replicas by the ADR-014 failure posture), and one
base-structure spec failed because a base search of the suffix returned
nothing. Meanwhile: phase `Running`, all peers `Synced`, `DataPresent=True`,
backups `Completed`.

**Root cause:** every site's `SlapdDatabase` carried the same `spec.seed`, so
each site independently created the same DNs with fresh `entryUUID`s —
ADR-012's multi-pod seed race one level up (a per-site latch answering a
per-mesh question). syncrepl resolves same-DN/different-UUID conflicts in ways
that can demote one pod's suffix entry to a **glue** (`syncrepl.c:5112-5151`
non-leaf non-present delete; `:5195-5333` bare glue ancestors — the captured
artifact matches the second: objectClass top+glue only, no `dc`, fresh local
UUID). Permanent because the glue's entryCSN equals the winner's (measured):
delta-syncrepl never re-ships a CSN the cookie already covers and
`dn_callback` no-ops on an identical CSN (`:6127`) — CSN-based health is
structurally blind to it. slapd hides glue from ordinary searches (frontend,
not ACL; only ManageDSAIT reveals it) → the pod is silently broken;
`slapcat` dumps it faithfully → the DN-line-only restore preflight passed the
poisoned artifact and the failure surfaced only after scale-to-0. The site's
RO pod carried the same glue+UUID — a consumer initial-syncing from a glued
provider replicates the glue.

**Fix (ADR-025):** founder-only seeding (docs + `tests/e2e.sh` strips
`spec.seed` for every context after the first); an operator withhold belt
(seed withheld wholesale when pod-0's suffix entry carries a foreign-sid
entryCSN — withhold-on-presence, the OPPOSITE of the reverted
`verifySeedExists`'s re-create-on-absence; ADR-012 amendment); restore
preflight rejects a glue/RDN-less suffix entry before anything scales down
(ADR-014 amendment); backups record `SourceSuffixHealthy`; `DataPresent`
requires the root entry on EVERY reached RW pod (`DataMissingOnPods` names the
hidden ones); `slctl inspect` gains `suffix-visibility` +
`suffix-uuid-agreement`. No auto-heal — manual runbook in ADR-025.

**Why it was hard to spot:** the glue is invisible to every ordinary search,
carried the winner's CSN (so every CSN signal read healthy), `DataPresent`
accepted any one visible pod, the artifact's DN line looked right, and the
same code had gone fully green on a fresh bring-up hours earlier — the race is
nondeterministic at seed time. `slctl inspect`'s only red was
`csn-convergence: … report no contextCSN at all (never synced?)` — a
misleading message (the pod had synced; its suffix entry was hidden, taking
`contextCSN` with it).

**Red-first record:** unit reds on `validateSuffixEntry` (glue-class LDIFs vs
the DN-line-only check), `seedCreatorIsForeign` (vs a never-withhold stub),
`aggregateDataPresent` (mixed visible/hidden vs any-pod semantics),
`sourceSuffixHealthyCondition`, and the two `slctl` checks (vs always-pass
stubs); live e2e red for the per-pod base-DN spec against the preserved broken
cluster; the preflight-reject e2e is red by construction against pre-fix code
(that exact failure was observed live) but was not executed pre-fix.

**Lesson:** a one-shot guard is only as wide as the invariant it protects —
"one seed writer per cluster" does not give "one creator per mesh". And an
entry that exists is not an entry that is *there*: a DN line in an artifact, a
root entry visible on some pod, a converged CSN — each was a plausible lie.
When slapd hides something from you, ask again with ManageDSAIT.

---

## 2026-09-13: stanza `timeout=300` turns every cn=config write into a ~300 s server-wide freeze

**Symptom:** `./tests/e2e.sh setup` against a three-site mesh times out
reproducibly. One pod is kubelet-Ready (TCP accepts) yet every LDAP operation
against it times out; the SlapdDatabase sits `Degraded`. Its log shows three
**total-silence gaps of 299.85 s / 299.35 s / 297.13 s**, each opening on an
operator cn=config MOD reaching `slap_queue_csn` (`olcSyncRepl`, `olcAccess`,
`olcDbIndex` — three different attributes, so the trigger is *any* external
config write) and closing with that MOD's `RESULT err=0 etime≈300`. The
cluster self-heals in ~15 minutes as the operator's convergence MOD queue
drains one freeze at a time.

**Root cause:** the same-day syncrepl stanza hardening (`df3a7f7`, finding 11)
added `timeout=300` to every stanza. That keyword is `sb_timeout_api` →
`LDAP_OPT_TIMEOUT`, and in OpenLDAP it flips the refresh-phase waiting
discipline from a non-blocking peek to a blocking wait: `do_syncrep2` uses
`tout={0,0}` (poll, task yields) only in the persist phase, and in the
**refresh phase blocks a threadpool thread inside `ldap_result` for up to
300 s** (`servers/slapd/syncrepl.c:1357-1362`, 2.7.1). The task's
pause-cooperation check sits *between* messages (`syncrepl.c:2128`), so a
blocked thread can never reach it — while every external cn=config MOD sets
`do_pause=1` and `slap_pause_server()` waits for **all** pool tasks with
listeners suspended (`bconfig.c:6417-6517`). One refresh-phase consumer ⇒
every config write freezes the whole server for the remainder of its wait.
Sites froze each other in cascade: a paused provider is silent mid-refresh,
which keeps its consumers' pods' pauses waiting in turn (one gap ended the
exact instant an external consumer finally received its `REFRESH_DELETE`).
Why it used to work: until that morning no stanza carried `timeout=`, so
`sb_timeout_api` was 0 and refresh-phase waits were polls.

**Why it was hard to spot at landing:** the analysis source-verified the
feared failure — "will `timeout=` abort the persistent search?" (correctly:
no, persist phase polls) — and never asked the load-bearing question, "may a
syncrepl pool task block at all?" The expiry is not even a failure detector:
`ldap_result` returning 0 maps to `SYNC_TIMEOUT` → "nothing to read, listen
for more" (`syncrepl.c:2352`) — no abort, no retry. So the blocking wait
bought zero protection at any value; dead-provider detection was already
covered by `network-timeout=10` (connect + TLS handshake, observed bounding a
bind against a frozen peer at ~10 s) and the keepalive triple (established
flows, ≤ ~330 s — the same order as `timeout=300`, without the freeze).

**Fix:** drop ` timeout=300` from `syncreplTimeoutOpts`
(`scale_tunables.go`) — stick to slapd's unconfigured default and leave
failure detection to the socket-level mechanisms. One constant feeds all three
stanza builders (in-cluster RW, external, read-only), and `syncreplMatch`
full-Replaces `olcSyncRepl` on any divergence, so existing clusters have the
keyword actively **removed** on the first reconcile after the operator
upgrade — with one last freeze of up to ~300 s per pod possible during that
removal MOD, impossible thereafter. Accepted residual, documented: the
synchronous syncrepl bind (`ldap_sasl_bind_s`) is unbounded against a provider
that completes the TLS handshake and then hangs — the lifelong pre-regression
status quo; every observed hang state stalls the handshake itself, which
`network-timeout` bounds.

**Coverage:** the unit assertion in
`TestBuildDatabaseSyncRepl_StanzaTimeouts` and the e2e assertion in
`tunables_test.go` both flipped to require ` timeout=` **absent** (leading
space so `network-timeout=` cannot satisfy it); both observed red before the
constant changed — the unit red on all three stanza kinds, the e2e red
verified read-only against a live cluster still carrying `timeout=300`.
`timelimit=` stays asserted absent.

**Lesson:** ADR-024's live-modifiability test is two-sided — a value that
changes slapd's *runtime execution behaviour* must be vetted for what the
running server does with it, not just for whether the write survives. Under
slapd's cooperative-pause regime, a blocking wait inside a threadpool task is
a config-write freeze of that wait's length. The operator converges cn=config
(compare first, write only on divergence — ADR-002), so steady state issues no
MODs and no pauses; but a bring-up, upgrade, or spec change issues a queue of
legitimate writes at exactly the moment consumers are refreshing, which is the
worst case. See the ADR-024 amendment of the same date.
---

## 2026-09-13: the second database's cross-site replication was silently dead — the external bind identity lived on the wrong axis

**Symptom:** `example-db2`'s cross-site replication never worked, from the day the
two-database fixture landed (2026-08-25) until found — 19 days, across every
multi-site run. On the live three-site mesh: the second database's external
consumers looped `SYNC RESULT err=32 … rc -101 retrying` every ~10 s on every
pod, remote binds as `cn=replication,<db2 suffix>` failed with err=49, and a
marker written into db2 on siteA never appeared on siteB while a db1 control
marker replicated within 90 s. Meanwhile `status.externalPeerStatuses` read
`Synced`/`Lagging` off the *first* database and `status.phase` stayed `Running`.

**Root cause — two stacked causes, both necessary to fix:**

1. **Operator: the external stanza's bind identity is a cluster-level value
   applied to every database.** External stanzas bound as `ExternalPeer.bindDN`
   + `bindPasswordSecretName` — one identity for ALL SlapdDatabases — while
   in-cluster stanzas correctly derive `cn=replication,<suffix>` + the per-DB
   secret. e2e.sh set the peer bindDN to db1's identity, so db2's external
   stanzas bound as `cn=replication,<db1 suffix>`. The bind *succeeds* (db1's
   password is shared), the data-DB refresh even works — but ADR-020's log ACL
   rightly denies that DN on db2's accesslog, an unreadable search base reads
   as `noSuchObject`, and per ADR-019's corrected Consequences a failed logbase
   search **halts** delta-syncrepl outright (err=32 → rc -101, retried forever,
   no fallback). Captured on the provider: `BIND dn="cn=replication,<db1>"
   err=0` → `SRCH base="cn=accesslog-example-db2"` → `err=32 nentries=0`.
   This is ADR-019 R9's class — *one value on the cluster axis answering a
   per-database question* — for the bind identity; R9 fixed only `logbase`.
2. **Test infra: db2's credentials Secret was never pre-created shared.**
   `setup_foundation` pre-created the shared Secret only for db1;
   `DB2_CREDENTIALS_SECRET` was computed but never created, so each site's
   SlapdDatabase controller minted its own random pair (measured: three
   different `replication-password` values on three sites, while db1's was
   identical everywhere). `cn=replication,<suffix>` is an entry INSIDE the
   replicated DIT, so exactly one password can match mesh-wide — ADR-008's
   uniform-password assumption says the Secret is copied between clusters
   before the CR is deployed; the e2e violated its own documented model for
   the second database.

**Downstream tangle (measured, consequence not cause):** the entry itself
replicates, so the mesh converged it to per-link winners while the Secrets
stayed divergent — including a **passwordless** copy (the wrong-identity
session matched db2's `userPassword … by * none` ACL, the 2026-04-17
strip class re-reached through cause 1) that landed on one of siteA's own
pods and broke part of siteA's *in-cluster* db2 replication (the RO pod's
binds to that pod fail err=49). Nothing self-heals: `ensureReplicationUser`
is create-if-missing and never converges the password — the healing channel
is the broken channel.

**Why it hid for 19 days:** no e2e asserted db2 cross-site
(`external_replication_test.go` exercised only db1; `accesslog_test.go` is
in-cluster); per ADR-008 an idle broken link reads `Synced`; the peer CSN
check silently `continue`s a failing database's queries and computes its
verdict from whichever database answers — evidence that degrades to empty on a
read failure; and multi-site runs were deferred during the 2.7 migration
(ADR-021).

**Fix:** (1) the external bind identity is derived **per database** —
`externalBindIdentity` in `slapddatabase_controller.go` returns
`cn=replication,<suffix>` + the database's own replication password when the
peer-level fields are unset; set fields win verbatim (the ADR-011 override for
foreign sources). A bindPasswordSecretName that was named but unreadable keeps
its empty credential rather than borrowing the per-DB one — "could not read
it" is not "not set". (2) e2e.sh pre-creates `DB2_CREDENTIALS_SECRET` shared
across sites with a distinct pair, and stops setting `bindDN`/
`bindPasswordSecretName` on peers so the derived default is what multi-site
e2e exercises (`e2e-migration.sh` keeps its explicit override — that is the
override's real use case). Unit red-first on `externalBindIdentity`; e2e
red captured live pre-fix (marker + bind, above); the generalized spec —
"external replication of every database", `external_replication_test.go` —
keeps db1 in the iteration as the built-in positive control.

**Recorded, not fixed here** (see `docs/BACKLOG.md`): `ReplicationConverged`
flattens every (pod × database) CSN set into one comparison, so it is
structurally ~always False on any multi-database cluster; and the class
"a credential living in two stores — per-site Secret and replicated DIT —
with no reconciliation between them" (rotation unsupported, a stale or
passwordless entry is permanent until DIT wipe).

**Lesson:** anything a syncrepl stanza names is per-database semantics — the
bind identity exactly as much as `logbase` (ADR-019 R9) — and a cluster-level
field that feeds a per-database stanza can be right for at most one database.
And: a health check that skips a failing database's evidence reports the
health of the databases that answered, which is not the health of the cluster.

---

## 2026-08-26: filtering the SlapdCluster watch stopped per-pod convergence — the churn was the resync

**Not a shipped bug** — caught by the e2e suite during an optimisation attempt and
reverted (`5dd5e3f`). Recorded because the trap is well disguised and the next person
to profile this code will walk into it.

**What was attempted:** the `SlapdDatabase` controller watches `SlapdCluster` with no
predicate, so every `SlapdCluster` status write re-reconciles every database in the
namespace, and each of those dials and binds LDAP on every pod. Since
`checkPeerCSNConvergence` stamps `lastChecked` on every pass, that happens every 60 s
whether or not anything the database controller consumes has changed. It reads as
pure waste. The fix looked obvious: filter the watch to the fields the controller
actually reads.

**Symptom:** four specs failed —

```
[FAIL] legacy shared accesslog migration converges a hand-made legacy shared accesslog
       Timed out after 300.003s ... pod slapd-0 still carries the legacy shared log
[FAIL] resilience cluster recovers after slapd-1 is restarted
[FAIL] data loss recovery via replication a pod that loses its PVCs recovers the full DIT
[FAIL] readpw ACL enforcement a readpw user cannot read userPassword from ou=People
```

**Root cause:** the `SlapdDatabase` controller returns `ctrl.Result{}` with **no
requeue** on its success path, so it has no periodic resync of its own. The 60 s
status churn was not merely *delivering* the four fields it reads — it was the **only
thing that periodically re-examined per-pod `cn=config` at all**. Everything that
converges without a CR change depends on it: hand edits, drift, the ADR-019 R8 legacy
accesslog migration, re-applied ACLs. Filter the churn and convergence stops.

**Why it was hard to spot:** the enumeration of what the controller *reads* from the
`SlapdCluster` was correct and complete — exactly three `sc.Status.` sites
(`phase`, `externalPeerStatuses[].{name,discoveredAddresses}`,
`replicationNetworkIPs`), verified twice. The predicate was faithful to it. The
question that mattered was a different one: **what wakes this controller at all?** A
watch event stream can carry a second, undocumented job — being a clock — and
nothing about the field-level analysis reveals that.

**Corollary, unfixed:** the same reasoning shows a cluster with
`replication.enabled: false` has **no periodic resync whatsoever**, because the
`SlapdCluster` controller only requeues periodically when replication is enabled. No
e2e covers it. See the ADR-002 amendment of the same date and `docs/BACKLOG.md`.

**Fix, when someone takes it:** make the resync explicit — give the `SlapdDatabase`
and `SlapdSchema` controllers their own periodic requeue sized for drift correction —
*then* filter the watch. Prerequisite, not alternative.

**Lesson:** before filtering a watch, ask what else that event stream was doing. An
enumeration of the fields a reconciler reads is necessary and not sufficient; the
event's *timing* can be the contract.

---

## 2026-08-25: a cached olcDatabase={N} DN attaches an accesslog overlay to the wrong database

**Symptom:** after an in-place upgrade of a legacy shared-accesslog cluster to
ADR-019 code, every pod carried an accesslog overlay on an *accesslog* database:

```
dn: olcOverlay={1}accesslog,olcDatabase={3}mdb,cn=config   # {3} is cn=accesslog-<dbA>
olcAccessLogDB: cn=accesslog-<dbB>
```

One journal journalling into another. Writes to DB-A appeared as foreign entries
in DB-B's journal, and the cluster went straight back to the Fact 2 signature it
had just been migrated away from — 2466 `delta-sync lost sync … switching to
REFRESH` lines, permanently, with nothing ever removing the overlay. On another
run the same staleness produced the milder form: the data DB left with no
accesslog overlay at all.

**Root cause:** `reconcilePodDatabase` resolved the data DB's DN once, then ran
the R8 migration — which *deletes* the legacy log database — and reused the
cached DN afterwards. **slapd renumbers every `olcDatabase={N}` ordered after a
deleted one**, so the cached DN then named whatever slid into that slot.

**Why it is the normal case, not an edge case:** in a legacy cluster the shared
log is created on the *first* replicated database's reconcile, so a second
database added later sits at a **higher** index than the log and slides down when
the log is reaped. That is ordinary history. It reproduced on all three pods,
every time.

**Why it was hard to spot:** the migration's own unit tests are on a pure
predicate over observed state and cannot see DN lifetimes; the code reviews
checked the migration's *ordering* (overlay before DB, which was correct) and not
the *lifetime of the DN handed to the step after it*. Nothing fails loudly — the
overlay add succeeds, against the wrong parent.

**Fix:** every step that can delete a cn=config database reports whether it did
(`migrateLegacyAccesslog`, `removeAccesslogDB` → `(bool, error)`), and the caller
re-resolves the data DN on the spot. Fixed at the root rather than at the one
known call site, because `ensureReadOnly` downstream had the same exposure (in
consumer-only mode it would have set an accesslog DB read-only). The latent
variant on the ADR-010 demotion path is fixed too — it had survived only on
creation-order luck. Because the mis-attached overlay is not self-correcting,
`ensureAccesslogDB` also reaps an accesslog overlay found on an accesslog DB,
narrowly: only what is positively attributable to this bug (ADR-002 — cn=config
is node-local and hand-editable, so a reaper that removes what it does not
recognise is a footgun).

**Coverage:** a gated e2e (`E2E_ACCESSLOG_MIGRATION=1`) manufactures the legacy
shape on a current cluster — no old images needed — by inserting `cn=accesslog`
**at the lowest data DB's `{N}` index** so the renumbering actually happens;
appending it, the natural `ldapadd` result, renumbers nothing and the scenario
proves nothing. The spec asserts that precondition explicitly so it cannot
silently degrade into a weaker test. Red against the pre-fix build, green after,
plus idempotence across a multi-reconcile window.

**Lesson:** in `cn=config`, a DN is a positional handle, not an identity. Any
delete invalidates every DN ordered after it, so a DN must not outlive a
mutation — and "the step I audited was correctly ordered" says nothing about the
arguments the next step receives.

---

## 2026-08-25: syncrepl stanzas written to a pod whose accesslog DB does not exist halt replication

**Symptom:** during an upgrade of a legacy cluster whose pods had not yet rolled,
replication stopped entirely — not degraded, stopped:

```
do_syncrep1: rid=101 starting refresh (sending cookie=...)
do_syncrep2: rid=101 LDAP_RES_SEARCH_RESULT (32) No such object
do_syncrepl: rid=101 rc -101 retrying
```

An entry written on pod-0 was still absent on the other two pods minutes later,
and only replicated once the pods rolled. Unbounded window when `spec.images` is
pinned.

**Root cause:** the syncrepl stanza rewrite (`reconcileReplication`) is
per-database and sits *outside* the per-pod loop — its inputs (replication
password, `ridBase`, resolved external peers) are per-database, which is why the
split exists. It never consulted whether the per-pod database reconcile had
succeeded. On these pods `/accesslog/<dbname>` did not exist yet, so
`ensureAccesslogDB` failed and retried (correctly, non-destructively) — but the
stanzas had already been repointed at `logbase="cn=accesslog-<db>"`, a base the
provider did not have.

**Why it was hard to spot:** ADR-019 predicted this exact situation degrades to
full-refresh syncrepl. It does not. A missing `logbase` is a missing *search
base*: the search returns `noSuchObject` and the session aborts before any
fallback. `SYNCLOG_FALLBACK` is reached only from the `logerr` switch, when the
log search *succeeds* and applying an entry fails. The ADR text and slctl's
wording were both corrected.

**Fix:** defer per pod rather than degrade. A pod whose database reconcile did
not complete keeps the stanzas it has — nothing is removed — and is retried, the
same semantics as every other step of that reconcile. This is the order ADR-010
already prescribes for consumer-only → peer promotion (accesslog DB and overlays
before in-cluster stanzas), and ADR-003 is untouched: the operator remains the
sole author of every stanza. A "fall back to plain syncrepl" alternative was
rejected — it would flap delta↔plain across a mesh and make a topology decision
ADR-011 reserves for humans. Cost: an unrelated per-pod failure also defers that
pod's external stanza updates by one reconcile.

**Verified live:** with the same legacy pods, `logbase` stayed on the legacy log
for the whole window, a probe entry replicated to both peers *during* the
migration, and `No such object` / `rc -101` counts were 0 on all three pods.

**Not automatically covered.** A regression test needs pods whose init container
predates the per-database directory creation, and the missing thing is a
*directory on a PVC the operator cannot touch* (ADR-018) — not manufacturable
from `cn=config`. Proven by two hand-run live scenarios; a permanent guard would
need an e2e that pins an old init image, a fixture capability the suite does not
have. Worth filing.

**Lesson:** when a per-database step writes configuration that references
per-pod state, it must consult whether that pod's own reconcile succeeded.
"Failed pods are recorded for status" is not the same as "failed pods are
excluded from writes".

---

## 2026-08-25: one accesslog shared by two replicated databases destroys delta-syncrepl

**Symptom (latent — found by reading, not by a field report):** with two
`SlapdDatabase` CRs both at `deltaSync: true` on a multi-replica cluster, every
pod logs

```
do_syncrep2: rid=NNN delta-sync lost sync on (<dn>), switching to REFRESH
```

on writes to the *other* database, and both databases sit in permanent
full-refresh syncrepl. `status.phase` stays `Running`, contextCSNs converge, and
`slctl inspect` is clean. Invisible unless you read `-d sync` logs or notice the
DIT-reload traffic.

**Root cause:** the operator provisioned one cluster-shared `cn=accesslog` at
`/accesslog` and pointed every data DB's `olcAccessLogDB` and every consumer
stanza's `logbase` at it. A consumer's log-mode search (`syncrepl.c:741-770`) is
`base=logbase`, subtree, `logfilter` verbatim — **no DN scoping** — so it
receives the other database's entries; `syncrepl_message_to_op` (`:3229`) submits
that `reqDN` to *its own* backend, and the resulting `NO_SUCH_OBJECT` is one of
five codes in the `logerr` switch (`:1574-1592`) that set `SYNCLOG_FALLBACK`.
Two further failure classes ride along: the refresh-completion cookie is the
*log DB's* contextCSN (`syncprov.c:3081`), the maximum across all feeding
databases, so a consumer can ratchet its own contextCSN past foreign CSNs and
then discard legitimate later writes as "CSN too old"; and `olcAccessLogPurge`
is configured on the overlay but purges the whole log, so the shortest per-CR
retention wins cluster-wide.

**Why it was hard to spot:** no fixture ever declared a second `SlapdDatabase`,
the cluster reports itself healthy, and the failure is self-healing per cycle —
it oscillates rather than sticking, so **data still converges, just by whole-DIT
reload**. A convergence-only e2e assertion stays green. Upstream's regression
suite does not exercise a shared log either.

**Fix:** one accesslog DB per replicated data DB — `cn=accesslog-<dbname>` at
`/accesslog/<dbname>`, one PVC with one directory each (ADR-019). Suffix, backing
directory and `logbase` all derive from a single helper
(`operator/internal/controller/accesslog.go`) so they cannot drift; external-peer
stanzas use `externalLogBase(sd)` because `logbase` is evaluated on the
*provider* (ADR-019 R9), overridable per database via
`spec.replication.externalAccesslogSuffix`. Each log also gets
`to * by dn.exact="cn=replication,<data suffix>" read by * none` (ADR-020) — a
log with no `olcAccess` inherits the frontend default *read*, so `reqMod` leaked
exactly the attributes the data DB's ACLs deny.

**Verification:** proven end to end on a three-pod cluster. Against images built
before the fix, with two replicated databases, the behavioural e2e went red with
2640 lines of the signature above — while the **data-convergence assertion passed
on that same run**, both databases settling in ~2 s each. That is the invisibility,
measured: a convergence-only suite signs this cluster off as healthy. All four
assertions green after the fix; full suite 46/46.

**Lesson:** delta-syncrepl's change journal is per-target-DIT infrastructure, not
a cluster-level singleton. Anything a syncrepl stanza names is provider-side
semantics — derive it once, and never let a cross-CR shared object into the
replication path just because one CR is the only shape the fixtures exercise.

---

## 2026-08-23: finished backup/restore Job pods pin slapd PVCs, blocking pod re-roll

**Symptom:** A multi-site e2e run left the primary cluster wedged at `2/3` with
`phase: Degraded`, `Ready=False (NotReady)`, for as long as it was watched.
`slapd-1` was simply absent. Its three PVCs sat in `Terminating` with
`kubernetes.io/pvc-protection` still attached, and the StatefulSet controller
logged, on a widening backoff and forever:

```
Error syncing StatefulSet, requeuing  err="[pvc config-slapd-1 is being deleted,
  pvc data-slapd-1 is being deleted, pvc accesslog-slapd-1 is being deleted]"
```

Nothing was wrong storage-side: no VolumeAttachments remained, replication was
`Synced` to both external peers, and the surviving pods had identical contextCSN.

**Root cause:** A pod object that names a PVC blocks that PVC's deletion for as
long as the object exists — **regardless of pod phase**. `Completed` and `Failed`
pods hold it exactly as firmly as `Running` ones. Upstream
`pvcprotection.podUsesPVCForDeletion` tests only `pod.Spec.NodeName != ""` plus a
claim-name match; there is no phase check on the PVC branch. (`podIsShutDown`
guards only the *ephemeral*-volume branch, and the `IsPodTerminated` skip one
expects lives in `podUsesPVCForUnusedSince`, a different feature.)

An in-place `SlapdRestore` had run minutes earlier, creating one Job per pod, each
mounting *that pod's* config/data/accesslog PVCs. The Jobs completed but nothing
reaped them: restore Jobs relied solely on `TTLSecondsAfterFinished: 3600`, and
their owner is the SlapdCluster, so deleting the SlapdRestore CR did not GC them.
When the ADR-012 case-2 spec then deleted `slapd-1` + its PVCs, the Completed
restore Job pod for ordinal 1 kept the finalizer, and the STS could never
recreate the pod. Backup Jobs were worse: no TTL at all, GC'd only with their
`SlapdBackup` CR, always pinning pod-0 — so a *retained* backup record (the whole
point of a backup) pinned pod-0's PVCs indefinitely.

**Fix:** The operator now reaps every Job it creates, on success and on failure
alike, from an already-persisted terminal phase so a re-entrant reconcile can
never recreate a destructive Job. `job_reap.go` provides `reapJob` (backup) and
`reapJobsByLabel` (restore's per-pod fan-out, selected by the shared restore-id
label), both forcing background propagation — a Job deleted without an explicit
policy can orphan its pods, and the pod is what holds the lease, so an orphaning
delete would report success while releasing nothing. `TTLSecondsAfterFinished`
is demoted to a crash backstop (restore 3600 → 600; backup gains 600).
`jobFailureSummary` records the Job's failure condition and the failing
container's exit code into the owning CR's status *before* the reap. See ADR-018
for the rule and its derived constraints on future co-located Jobs.

**Why it was hard to spot:** Every layer pointed somewhere else. The visible
error was a StatefulSet event, so it read as a storage or scheduling problem; the
PVC was `Terminating`, so it read as a stuck CSI driver — but no VolumeAttachment
was left, exonerating storage. The pod holding the lease was `Completed` and had
belonged to an unrelated, *successful* restore that finished minutes earlier, in a
different spec. And it self-heals at the 1 h TTL, so re-running the suite later
often passes: the two specs merely have to land inside the same hour. The
strongest false lead is intuition — "a finished Job can't be holding anything" is
what the upstream code looks like it should do, and the `IsPodTerminated` check
that would implement it does exist in that very file, just in another function.

**Lesson:** Co-mounting and PVC *lifecycle* are two different questions, and
answering the first does not answer the second. ADR-014 correctly established
that RWO is per-node so a co-located Job may co-mount volumes slapd holds — and
that reasoning is untouched. What it missed is that the Job's pod remains a lease
on those PVCs after it exits. Any pod the operator creates that mounts a slapd
PVC is a lock on that PVC's lifecycle, held until the pod *object* is gone, so
the operator must own reaping it. When a wait-for-deletion loop times out, report
which pods still reference the object — a bare "timed out after 3 minutes" cost
real debugging time here and would have been a one-line answer.

---

## 2026-07-27: in-place SlapdRestore under replication undone by stale accesslog replay

**Symptom:** On a replicated cluster (multi-master delta-syncrepl), an in-place
`SlapdRestore` (or a `bootstrapFrom` into a non-empty accesslog) reports
`Completed`, yet entries that were *deleted between the backup and the restore*
stay deleted — the restore is silently, partially undone. Entries with no
competing post-backup delta survive, so it looks like a partial restore. Evidence
from a live 3-way HA cluster: the restored entry reappears, then the accesslog
shows a *second* delete of it a few seconds after the restore completed, and the
main DB's contextCSN is pinned at the pre-restore delete's CSN, not the backup's.

**Root cause:** `restore_job.go` wiped only the main DB
(`rm -f /data/$DATADIR/{data,lock}.mdb`) before the offline `slapadd`. Under
replication each RW pod also has an accesslog DB (`olcDbDirectory /accesslog`, its
own PVC), which the restore Job mounts **only** so `slapadd -F` doesn't abort at
config-load — its `/accesslog/*.mdb` was never cleared. After `slapadd` reloads
the entry and the cluster scales up, delta-syncrepl reads the surviving accesslog,
finds the delete at a CSN newer than the restored contextCSN, and re-applies it
across the mesh. The design comment "RW pods … no syncrepl refresh, so no
ITS#9580" held for the offline load but overlooked that the *persistent accesslog
replays through the normal syncrepl mesh once pods are back up*.

**Fix:** Extend the RW-pod wipe to also drop `/accesslog/{data,lock}.mdb` whenever
the accesslog PVC is mounted (`restore_job.go`, guarded on `t.accesslogPVC != ""`).
Safe because the accesslog is a transient journal: slapd recreates it empty on
start, and after a full identical reload there are no pending changes to ship.
This mirrors the RO-pod rationale ("dropping the data and its contextCSN forces a
clean state") and the promotion-path hazard already noted in
`slapddatabase_controller.go` ("wipe /accesslog manually before promoting").

**Why it was hard to spot:** the CR reports success, and entries with no competing
delta survive, so the restore looks like it worked. Only a delete/modify made
between backup and restore reverts. The single-replica in-place restore e2e never
had an accesslog, and the replicated restore e2e reuses the source TLS cert so its
syncrepl mesh deliberately does not converge — neither exercised the replay.

**Lesson:** a restore under replication must reset *every* CSN-bearing store the
pod owns, not just the main DB. A surviving change journal is a time bomb: it is
inert offline and replays the instant the syncrepl mesh comes back up. Regression:
`tests/e2e/restore_replay_test.go` (delete-between-backup-and-restore on the
replicated primary, with a syncrepl settle window) + unit coverage in
`restore_job_test.go`.

---

## 2026-07-15: standalone → HA transition leaves pre-existing pods without modules, schema, and serverID

**Symptom:** A cluster deployed standalone (replicas=1, replication off) and later
flipped to HA (replicas=3, readReplicas=1, `replication.enabled=true` — the demo's
Act-6 walk) never converges. `slctl inspect` shows `naming-contexts FAIL: slapd-0:
missing cn=accesslog` while everything else looks green — pod-0 has syncrepl
stanzas and `multiProvider: TRUE`. Operator logs show, every 10s:

```
ensure syncprov overlay at slapd-0...: add syncprov overlay:
LDAP Result Code 21 "Invalid Attribute Syntax": objectClass: value #1 invalid per syntax
```

Consumers additionally log `syncrepl_message_to_entry: rid=101 mods check
(objectClass: value #0 invalid per syntax)` / `do_syncrepl: rid=101 rc 21 retrying`
for entries that use a custom schema, and pod-0's contextCSN carries sid `#000#`.

**Root cause — three instances of one mechanism:** bootstrap.sh's entire config
generation is guarded by `if [[ ! -d "$CONFIG_DIR/slapd.d/cn=config" ]]` and the
config dir lives on a PVC — so it runs exactly once per volume lifetime. Anything
replication-related that only that block writes is a function of the cluster's
shape *at first boot*, and cn=config is node-local (ADR-002), so no peer supplies
it later. Pod-0 (bootstrapped standalone) was restarted at scale-up — the init
container ran again and skipped everything. Concretely missing on pod-0:

1. **Modules** (`moduleload accesslog/syncprov` gated on replication-at-boot):
   without them slapd doesn't know `olcSyncProvConfig`/`olcAccessLogConfig`, every
   overlay add fails with error 21, `reconcilePodDatabase` aborts before
   `ensureAccesslogDB` → pod-0 never becomes a provider → writes on pod-0 don't
   replicate out, consumers can't initial-sync.
2. **Custom schemas**: the SlapdSchema controller only watched its own CR — schema
   reached `Applied` when the cluster had one pod, and nothing re-triggered it when
   pods 1/2/RO appeared. Entries using the custom objectClass then failed syncrepl
   on the consumers (rc 21).
3. **olcServerID** (`serverID` directives gated on replicas>1 at boot): pod-0
   stamped CSNs as sid 0, outside the ADR-011 scheme (peers believed pod-0 was
   sid 1). Also implied: plain N→M scale-out leaves every pre-existing pod with a
   stale N-entry list.

**Fix (ADR-003 amendment):** the operator owns all replication-related cn=config
state at runtime, per-pod: `ensureModulesLoaded` (additive, desired-minimum — live
`ldapmodify` on `cn=module{0}`, no restart; surplus modules are never removed since
slapd cannot unload live), `ensureServerIDs` (exact-match Replace of the full list;
**sid-1-per-default**: every RW pod carries `serverID <base+ordinal+1> <url>` from
birth, even standalone, so no transition ever changes a pod's own sid), and a
`Watches(SlapdCluster)` on the SlapdSchema controller (same map-func pattern as the
2026-04-20 SlapdDatabase fix). bootstrap.sh keeps writing all of it at fresh
bootstrap as a fast path; values are byte-compatible so healthy clusters reconcile
to a no-op. e2e: `tests/e2e/scaleup_test.go` (gated `E2E_SCALEUP=1`) walks the full
transition with a custom-schema entry written pre-scale-up.

**Why it was hard to spot:** the pod looks healthy from every angle that doesn't
compare against topology-derived desired state: 1/1 Running, stanzas present
(applied by a later step that doesn't depend on the failed one), multiProvider
TRUE, and `slctl inspect`'s csn-convergence check passed on "all **1** pods report
identical CSN" — the two pods with no contextCSN at all simply weren't counted.
Every prior e2e deployed with replication enabled from the start; the demo was the
first thing to walk the upgrade path.

**Lesson:** bootstrap.sh is a one-shot seeding mechanism, not a reconciled
artifact — any cn=config state it writes conditionally WILL go stale across a
lifecycle transition that changes the condition. When adding replication-related
cn=config state, add it to the operator's per-pod runtime reconcile first and to
bootstrap.sh second (fast path only). And: controllers whose applied state depends
on cluster topology must watch SlapdCluster, not just their own CR — this is the
second controller caught by that (SlapdDatabase/externalPeers was 2026-04-20).

---

## 2026-07-05: hardcoded `cluster.local` breaks every pod FQDN on non-default-domain clusters

**Symptom:** On a fresh multi-replica cluster whose Kubernetes DNS domain is *not* `cluster.local` (e.g. `k8s.example`), every slapd pod crashloops at startup:

```
read_config: no serverID / URL match found. Check slapd -h arguments.
slapd stopped.
```

StatefulSet never reaches ready; `e2e.sh setup` times out. The hardcoded domain is long-standing — it stays invisible on `cluster.local` clusters and only surfaces on a non-default domain, so it is not a recent regression.

**Root cause:** `bootstrap.sh` and 14 operator call sites built pod FQDNs with a literal `svc.cluster.local`. That is only the *default* cluster DNS domain. `bootstrap.sh` writes `olcServerID <id> ldaps://<pod>.<headless>.<ns>.svc.cluster.local:1025`; at startup slapd self-matches that URL against its listeners. The match normally succeeds off `/etc/hosts` alone (kubelet writes the pod's own FQDN there, so no DNS/readiness is needed) — but here `/etc/hosts` holds `…svc.k8s.example`, and CoreDNS is authoritative for `k8s.example` (forwards `cluster.local` upstream → NXDOMAIN). No match → exit. The operator's per-pod LDAP connections and syncrepl provider URIs had the same bug, so even past serverID nothing would have worked; TLS SANs (minted for the real domain by `gencert.sh`) wouldn't have matched a `cluster.local` name either.

**Fix (ADR-015):** Resolve the domain once at operator startup — `CLUSTER_DOMAIN` env → `svc.<domain>` from `/etc/resolv.conf` → `cluster.local` — inject it into all three reconcilers, and pass `LDAP_CLUSTER_DOMAIN` to the init container. `bootstrap.sh` defaults `${LDAP_CLUSTER_DOMAIN:-cluster.local}`. Never hardcode the domain again; use `r.ClusterDomain`.

**Why it hid so long:** every prior multi-replica e2e ran on a default-domain cluster (all the Multus multi-site runs), where the hardcoded value was accidentally correct. The single-cluster/no-Multus path on a non-default domain was the first to exercise the assumption. The Multus "we used plain IPs" recollection was real but tangential — that substitution only affects syncrepl provider URIs, never serverID.

**Lesson:** Kubernetes clusters do not all use `cluster.local`. Any FQDN the operator emits must use the resolved cluster domain. When debugging a slapd startup crash, check `/etc/hosts` and `/etc/resolv.conf` in the pod first — the self-FQDN and search domain reveal a domain mismatch immediately, and rule out readiness/DNS-publishing theories (self-match needs neither).

**Follow-up (ADR-017, 2026-07-17):** the `serverID … <url>` self-match — the *first* thing this bug crashed — no longer exists. `olcServerID` is now a bare integer derived from the pod ordinal, so serverID depends on no FQDN or domain. The domain still matters for the syncrepl provider URIs and per-pod LDAP connections, so the lesson stands for those; serverID is simply no longer one of them.

---

## 2026-04-16: go-ldap attribute name case sensitivity

**Symptom:** `syncreplChanged: true` and `mirrorModeChanged: true` on every reconcile cycle, causing the operator to rewrite identical syncrepl stanzas every 10 seconds.

**Root cause:** go-ldap v3.4.12's `GetAttributeValues()` uses **exact string comparison** (`attr.Name == attribute`), not case-insensitive matching. OpenLDAP returns attributes under their canonical schema names:

| We requested | OpenLDAP returned | Match? |
|---|---|---|
| `olcSyncRepl` | `olcSyncrepl` | no (capital R vs lowercase r) |
| `olcMirrorMode` | `olcMultiProvider` | no (completely different name, OL 2.5+ rename) |

Both reads returned empty, so the operator always saw a diff and replaced.

**Fix:** Switched all `GetAttributeValues()` calls to `GetEqualFoldAttributeValues()` (case-insensitive). Changed `olcMirrorMode` reads/writes to `olcMultiProvider` (the canonical name in OpenLDAP 2.5+).

**Why it was invisible:** The init container (`bootstrap.sh`) sets up working syncrepl independently of the operator. The operator's constant rewrite was functionally a no-op (same values). The e2e replication tests verify data propagation (write pod-0, read pod-1), not cn=config idempotency.

**Lesson:** When reading cn=config attributes via go-ldap, always use `GetEqualFoldAttributeValues()`. LDAP attribute names are case-insensitive per RFC 4512, but go-ldap's default getter is not.

---

## 2026-04-16: Operator stops reconciling before all pods are configured

**Symptom:** Pod-2 (and sometimes pod-1) never gets ACLs, schemas, or syncrepl configured. The replication user `cn=replication` doesn't exist on unconfigured pods, causing `rc 49` (invalid credentials) errors from pods trying to sync from them.

**Root cause:** `reconcileACLs()`, `reconcileSchemas()`, and `reconcileReplication()` silently swallowed per-pod errors (logged and skipped unreachable pods, returned `nil`). The main `Reconcile()` function then checked StatefulSet readiness (3/3 pods Running), reached `PhaseRunning`, and returned `ctrl.Result{}` — no more requeues. Pods that were unreachable during early startup (DNS not yet propagated for the headless service) were never retried.

**Fix:** Changed the three functions to return `(skipped bool, err error)`. The main loop now requeues after 10s if any pod was skipped, regardless of phase.

**Why it was hard to spot:** The operator logs said "will retry on next reconcile" but there was no next reconcile — `PhaseRunning` suppressed the requeue. The slapd pods appeared healthy (Running, Ready) because the init container handled the base setup; only the operator-managed layers (ACLs, schemas, syncrepl stanzas) were missing.

**Lesson:** Any reconcile step that skips work due to transient errors must propagate that fact to the requeue decision. "Log and skip" without forcing a retry is a silent failure mode.

---

## 2026-04-17: User ACLs block userPassword replication

**Symptom:** Readpw users exist on all pods but `userPassword` is empty on pods 1 and 2.
Only pod-0 (where the bootstrap job ran) has the password hashes. Bind attempts against
pods 1/2 fail with error 49 (Invalid Credentials). `slctl inspect` shows no replication lag
(CSNs match) — the entries replicated, just without the password attribute.

**Root cause:** The user-specified ACL rule:
```
to attrs=userPassword by self write by anonymous auth by * none
```
The syncrepl consumer binds as `cn=replication,<domain>`, which matches `by * none`. The
provider's ACL evaluation strips `userPassword` from the search results sent to the consumer.
The entry replicates, but the password attribute is silently excluded. This affects any
attribute that user ACLs deny to `*`.

**Why it was hard to spot:**
- CSN convergence showed no lag — replication was working perfectly, it was faithfully
  replicating what the consumer could *see*, which excluded `userPassword`.
- The entries existed on all pods, so `ldapExists()` checks passed.
- With `kubectl port-forward`, all test connections went through one tunnel to one pod
  (the bootstrap pod that had the data). The issue only manifested with NodePort routing,
  where each connection could hit a different pod.
- Error 49 (Invalid Credentials) is indistinguishable from "user doesn't exist" vs "wrong
  password" vs "password attribute missing" — OpenLDAP returns the same error for all three.

**Fix:** When replication is enabled, `reconcileACLs` now automatically prepends an ACL rule
granting the replication bind DN unconditional read access:
```
to * by dn.exact="cn=replication,<domain>" read by * break
```
The `by * break` passes control to the next rule for all other users, so user-specified ACLs
are unaffected. Users never need to include the replication user in their ACLs — the operator
handles it transparently.

**Lesson:** The replication user must have read access to ALL attributes, including those that
user ACLs deny to `*`. Any attribute invisible to the replication bind DN will not replicate.
This is a property of syncrepl itself — the provider's ACLs apply to the consumer's bind DN.
The rootDN bypasses ACLs, but the replication user is not the rootDN (by design — it has a
narrower role). The operator must ensure the replication user's access is not constrained by
user-specified ACLs.

---

## 2026-04-18: No LDAP operation timeout — hung slapd blocks operator permanently

**Symptom:** Operator stops reconciling entirely. Operator logs end mid-operation (e.g.
"Adding schema" with no follow-up). `slctl inspect` shows some pods fully configured, others
with 0 syncrepl stanzas and no custom schemas. The operator pod is running but produces no
further log output. Restarting the operator temporarily unblocks it until the same pod hangs
again.

**Root cause:** All four LDAP-speaking reconcile steps (`reconcileBootstrap`,
`applyACLsToPod`, `applySchemaToPod`, `applyReplicationToPod`) used a 5-second **dial
timeout** (`net.Dialer{Timeout: 5s}`) but set no **request timeout** on the LDAP connection.
Once connected, operations like `conn.Add()`, `conn.Modify()`, or `conn.Search()` blocked
indefinitely waiting for slapd's response. If slapd deadlocked or hung for any reason, the
calling goroutine — the operator's single reconcile worker (ADR-001) — blocked forever. No
further reconcile runs for any `SlapdCluster` in any namespace.

**Trigger observed:** A duplicate schema ADD (`cn=ox,cn=schema,cn=config`) while active
syncrepl threads were running caused slapd to deadlock (confirmed via `/proc/PID/task/*/stack`
showing all threads in `futex_do_wait`, zero strace output over 5 seconds, and `ldapsearch`
hanging indefinitely). The operator's `conn.Add()` never returned.

**Fix:** Added `conn.SetTimeout(ldapRequestTimeout)` (10 seconds) after every `ldap.DialURL`
call. go-ldap's `SetTimeout` applies to all subsequent operations on the connection (Bind,
Search, Add, Modify). If any operation exceeds 10 seconds, go-ldap returns a timeout error.
The reconcile step logs the error, skips the pod, and continues — the next reconcile retries.

**Why 10 seconds:** Normal LDAP operations against cn=config complete in single-digit
milliseconds. 10 seconds is generous enough to never false-positive, but short enough that
a deadlocked pod only costs one 10-second stall per reconcile cycle instead of permanent
blockage.

**Lesson:** Dial timeouts only protect against unreachable hosts. A connected-but-hung server
is equally dangerous to an operator with a single reconcile worker. Every network client in a
controller needs request-level timeouts, not just connection-level ones.

---

## 2026-04-18: Schema existence check never worked — duplicate ADD deadlocks slapd

**Symptom:** On the second reconcile after initial deployment, the operator tries to add
`cn=ox,cn=schema,cn=config` to slapd-0 even though it was successfully added 5 seconds
earlier. slapd deadlocks (all threads in `futex_do_wait`, zero syscall activity, LDAP
completely unresponsive). With the timeout fix above, the operator would eventually recover,
but slapd stays deadlocked until the pod is restarted.

**Root cause:** The `schemaExistsByCN` function searched `cn=schema,cn=config` with filter
`(cn=ox)` to check if the schema already existed. The code comment stated that "OpenLDAP's
config backend strips the {N} ordering prefix for filter evaluation." This is **wrong** for
OpenLDAP 2.6.10 — verified empirically:

```
ldapsearch -b "cn=schema,cn=config" -s one "(cn=core)"        → 0 results
ldapsearch -b "cn=schema,cn=config" -s one "(cn={0}core)"     → 1 result
```

The `{N}` prefix is part of the cn attribute value and is not stripped during filter
evaluation. The search `(cn=ox)` never matches `cn={4}ox`. This means the existence check
returned "not found" on every reconcile, causing a duplicate ADD every 10 seconds.

The first reconcile succeeded because the schema genuinely didn't exist yet — the search
correctly returned 0 entries, and the ADD created it. On the second reconcile, the search
again returned 0 (filter bug), and the ADD of the already-existing schema triggered a
deadlock inside slapd when syncrepl threads were concurrently active (likely a lock ordering
conflict between the cn=config write path and the syncrepl retry threads).

**Fix:** Replaced the broken filter-based existence check with `listSchemaCNs`: a one-level
search of `cn=schema,cn=config` with `(objectClass=*)` that retrieves all schema entries,
reads their `cn` attribute values, and strips the `{N}` ordering prefix ourselves
(`stripOrderingPrefix`). This builds a `map[string]bool` of existing schema names. Only
schemas not in this set are ADDed.

The existence check is critical — not just an optimisation. A duplicate ADD while syncrepl
threads are active deadlocks slapd permanently (confirmed on two independent clusters with
different hardware and OS). slapd never returns an error — it hangs before it can respond.
Error 68 (`EntryAlreadyExists`) and error 80 (`Duplicate`) handlers are retained as defence
in depth but cannot be the primary idempotency mechanism because they would never fire in
the deadlock scenario. The LDAP request timeout (10 seconds) protects the operator from
blocking, but slapd itself would remain deadlocked until the pod is restarted.

**Why not just ADD and handle errors?** Because the error never arrives. The slapd deadlock
occurs inside the ADD processing, before any LDAP result is sent back. Relying on error
handling alone would deadlock slapd on every fresh deployment: the first ADD succeeds
(no syncrepl threads yet), syncrepl stanzas are applied, and the next reconcile's ADD
deadlocks slapd. The existence check prevents the duplicate ADD from ever being issued.

**Lesson:** When a server-side bug causes a hang (not an error), error handling cannot be the
primary defence. You must avoid triggering the bug in the first place. Error handling and
timeouts are defence in depth, not substitutes for correct pre-conditions.

---

## 2026-04-19: PhaseRunning set before root entry replicated to all pods

**Symptom:** The slapd-test bootstrap Job starts after the CR reaches `PhaseRunning` /
`Ready=True`, but hits a pod that doesn't have the root entry yet. The Job fails with
"No such object" because the ClusterIP service routes to a pod where replication hasn't
converged. Workaround: an `until` poll loop in `charts/slapd-test/files/bootstrap.sh`
that waits for the root entry before proceeding.

**Root cause:** `reconcileBootstrap` set `bootstrapComplete = true` as soon as it
successfully seeded the root entry on **pod-0 only**. For multi-replica clusters, the
root entry still needed to replicate to pods 1..N-1 via delta-syncrepl. The phase/Ready
logic gated on `bootstrapComplete` and `podsSkipped`, but the bootstrap step itself
never reported "skipped" — it returned a plain `error`, not `(bool, error)`. So even
though pods 1..N-1 didn't have the root entry yet, `bootstrapComplete` was already true,
and if ACLs/schemas/replication were also done, the CR went straight to `PhaseRunning`.

In operator logs this was ~14 seconds of convergence time (3 replicas + 1 read-only),
during which the CR was already advertising readiness.

**Fix:** Changed `reconcileBootstrap` signature from `error` to `(bool, error)`. After
seeding (or confirming) the root entry on pod-0, the function now queries each peer pod
(1..N-1) via headless DNS for the root entry. If any peer is unreachable or doesn't have
it yet, returns `(true, nil)` — feeding into `podsSkipped`, keeping the CR in
`PhaseBootstrapping` with `Ready=False`. Once all pods confirm the root entry,
`bootstrapComplete` is set and the function short-circuits on all future reconciles.

For single-replica clusters the convergence check is skipped entirely (pod-0 having the
entry is sufficient). Pod-0 seeding still uses the pod IP (already available from the
k8s API, avoids depending on DNS at a point where it may not have converged yet). The
convergence check uses headless DNS — consistent with how all other per-pod reconcile
steps (ACLs, schemas, replication) address pods.

Removed the `until` poll loop from `charts/slapd-test/files/bootstrap.sh`. Downstream
consumers can now `kubectl wait --for=condition=Ready` on the CR.

**Why it was hard to spot:** The race window was ~14 seconds on a 3-replica cluster.
In production (long-lived clusters) this only matters once at initial deployment. It
manifested reliably in CI/e2e where teardown/setup cycles are frequent and the bootstrap
Job is deployed immediately after the CR.

**Lesson:** `bootstrapComplete` must mean "bootstrap is complete on the **cluster**, not
on one pod." Any status flag that downstream consumers depend on must reflect the state
of the entire system, not just the first node that was touched.

---

## ADR-004 Refactor: Audit of Fix Preservation (2026-04-19)

The multi-resource CRD refactor (ADR-004) split the single SlapdCluster controller into
three controllers: SlapdCluster (infrastructure), SlapdSchema, and SlapdDatabase. This
section documents how each previously fixed bug is preserved in the new architecture.

| Fix | New Controller | How Preserved |
|---|---|---|
| **go-ldap case sensitivity** | SlapdDatabase, SlapdSchema | All attribute reads use `GetEqualFoldAttributeValues()`. All syncrepl/mirrormode references use `olcMultiProvider` (not `olcMirrorMode`). |
| **Skipped pods suppress requeue** | SlapdDatabase | `pendingWork` flag tracks any incomplete step (failed pods, seed not applied, replication skipped). Phase stays Degraded until all work completes, forcing requeue. |
| **Skipped pods suppress requeue** | SlapdSchema | `allApplied` flag — requeues after 10s when any pod failed. |
| **Replication ACL prepend** | SlapdDatabase | `applyACLs` prepends `cn=replication` read ACL when replication or external peers are enabled, identical to the original fix. |
| **No LDAP request timeout** | All three | Every `ldap.DialURL` is followed by `conn.SetTimeout(ldapRequestTimeout)`. |
| **Schema deadlock on duplicate ADD** | SlapdSchema | Uses `Modify` (LDAP_MOD_ADD on existing `cn=schema,cn=config`) instead of `Add` (create new sub-entry). This avoids the deadlock entirely — no new schema entry is ever created, only attributes are added to the existing entry. Existence check reads all `olcAttributeTypes`/`olcObjectClasses` values and matches by NAME (case-insensitive, `{N}` prefix stripped). |
| **PhaseRunning before convergence** | SlapdDatabase | `seedApplied` is set after successful seed on one pod. Replication convergence to other pods is handled by syncrepl (not polled). The database phase gates on all per-pod operations completing, not just seed. |

---

## 2026-04-19: Missing `cn=replication` bind entry after ADR-004 split

**Symptom:** Fresh multi-replica deployment comes up with all pods Running, syncrepl
stanzas configured, but replication never converges. Consumer pod logs show repeated
`rc=49 (Invalid Credentials)` errors from every peer. `slctl inspect` reports CSN
divergence that never resolves.

**Root cause:** Pre-refactor, the slapd-init container created the
`cn=replication,<suffix>` bind entry in the data tree on first bootstrap. The ADR-004
split moved data-tree bootstrapping (root entry, indices, seed) to the SlapdDatabase
controller, but the replication bind entry was not migrated. The controller happily
wrote syncrepl stanzas referencing `cn=replication,<suffix>` even though the entry
itself never existed on any pod.

**Fix:** Added `ensureReplicationUser` step to the SlapdDatabase reconcile loop
(`slapddatabase_controller.go` — step 9, before syncrepl stanza reconciliation). It
binds to any reachable RW pod as the data rootDN, checks whether
`cn=replication,<suffix>` exists, and if not, adds it as a
`simpleSecurityObject`/`organizationalRole` with an SSHA-hashed password from the
database's `replication-password` Secret key. Idempotent; handles
`EntryAlreadyExists` as success.

**Why it was invisible initially:** Single-replica clusters work fine — no syncrepl
means no bind attempts. ACL-only tests also pass — the data tree looks healthy. The
failure only manifests when two or more RW pods try to sync from each other, and it
produces the same `rc=49` as a wrong password or a non-existent user, which makes it
easy to chase the wrong hypothesis.

**Lesson:** When moving bootstrap responsibilities between components, audit every
piece of state each component was creating. "The controller adds syncrepl stanzas" is
only useful if something else also adds the identities those stanzas bind as. The
refactor checklist missed that `cn=replication` lives in the data tree, not in
`cn=config`, and so belongs to the SlapdDatabase controller's domain, not the
init container's.

---

## 2026-04-19: Missing `overlay accesslog`/`overlay syncprov` on data DB after ADR-004 split

**Symptom:** With replication enabled, writes to the provider pod never propagate
to consumers. The accesslog DB (`cn=accesslog`) exists but stays empty — no entries
are ever written to it. `contextCSN` on consumers never advances past their initial
value. `slctl inspect` shows persistent CSN divergence.

**Root cause:** Delta-syncrepl requires two overlays on the **data** database (not the
accesslog DB): `overlay accesslog` to log writes into the accesslog DB, and
`overlay syncprov` to expose the data DB as a syncrepl provider. Pre-refactor, the
init container added these to `slapd.conf` when `LDAP_REPLICATION_ENABLED=true`.
Post-ADR-004, the init container no longer touches data databases at all (they're
created by the SlapdDatabase controller). The overlay setup was never ported.

**Fix:** Added `ensureReplicationOverlays` to the per-pod database reconcile path.
When `sd.Spec.Replication.DeltaSync == true` and the pod is not a read-only replica,
the controller searches for existing overlays under the data DB's `cn=config` entry,
and adds `olcOverlay=accesslog,<dataDN>` and `olcOverlay=syncprov,<dataDN>` if
missing. `olcAccessLogDB=cn=accesslog`, `olcAccessLogOps=writes`,
`olcAccessLogSuccess=TRUE`, plus optional `olcAccessLogPurge` and
`olcSpCheckpoint` from the CR spec. Idempotent via pre-check and
`EntryAlreadyExists` tolerance.

**Why it was hard to spot:** The accesslog DB itself exists (init container creates
it) and `overlay syncprov` *on the accesslog DB* is set up by the init container
too — so cursory inspection shows a healthy accesslog infrastructure. Only a careful
`ldapsearch -b "olcDatabase={N}mdb,cn=config" -s one "(objectClass=olcOverlayConfig)"`
on the **data** database reveals the missing overlays. `slctl inspect` didn't check
for these.

**Lesson:** Delta-syncrepl needs overlays on both databases — accesslog overlay on
the data DB (producer side) and syncprov on both (provider-side exposure of both the
data DB for initial sync and the accesslog DB for incremental updates). Splitting
"init container owns cn=config" from "controller owns data DB" needs to account for
overlays that logically belong to the data DB even though they're registered as
`cn=config` sub-entries.

---

## 2026-04-19: Seed data lost on rolling restart, not re-applied

**Symptom:** After editing a SlapdCluster or SlapdDatabase field that triggers a
StatefulSet rolling restart, pods come back up with empty data databases —
`ldapsearch` returns "No such object" for the root DN. The SlapdDatabase CR still
shows `status.seedApplied: true`, so the controller never retries seeding. The
cluster appears healthy (Running, Ready=True) but has no data.

**Root cause:** The SlapdDatabase controller sets `status.seedApplied = true` the
first time `applySeedData` succeeds and short-circuits on all future reconciles.
`seedApplied` is a one-way latch: set once, never re-evaluated. Any scenario that
leaves the CR intact but empties the data DB — pod replacement onto a fresh data
PVC, `forceRebootstrap=true`, manual PVC intervention, or a StatefulSet rollout
that happens to recreate LMDB state — produces a Running cluster with no data, and
the controller never re-seeds because the status flag says the work is already
done.

**Fix:** When `status.seedApplied == true`, call `verifySeedExists` before
short-circuiting. It binds to each RW pod as the data rootDN and checks whether the
first seed entry's DN exists. If it's missing on all reachable pods, set
`needsSeed = true` and reapply. Returns true early when the seed spec has no
entries (nothing to verify). On failure to reach any pod, assume missing
(conservative — retry on next reconcile).

**Why it was hard to spot:** Day-to-day operation doesn't trigger it — rolling
restarts are rare and seed data is usually idempotent at the LDAP level. The CR
status looks correct (`seedApplied: true`). The only failing signal is that
directory queries return no data. Initial deployment works because
`seedApplied` starts false.

**Lesson:** Status fields that gate idempotency checks (`seedApplied`,
`bootstrapComplete`, etc.) must be validated against current cluster reality on
every reconcile, not just set-and-forget. "We already did X" is only valid if the
effect of X is still visible.

> **Postscript 2026-05-14 — this fix was conceptually wrong and has been reverted.
> See ADR-012.** The lesson generalised correctly for operator-owned declarative
> state (cn=config — ACLs, schemas, syncrepl stanzas) but should never have been
> applied to seed data. Seed entries are the user's one-time initial-conditions
> sketch, not operator-owned state. After first apply, the directory's actual
> contents are the users' accumulated data — millions of entries the operator
> never knew about. Re-applying seed on "data missing" creates two failure modes
> that are strictly worse than not re-applying:
>
> 1. **Multi-pod write race during initial bootstrap.** Each reconcile after a
>    pod-readiness change re-evaluated `verifySeedExists` against the first
>    reachable pod, which during startup is a moving target (replication hasn't
>    propagated yet). `applySeedData` then wrote the seed to a *different* pod
>    each time. Three independent same-DN adds with three different `olcServerID`s
>    created a CSN-conflict storm; entries 4-6 of the example seed routinely
>    went missing in the resolution race. Observed in the 2026-05-13 multi-site
>    e2e run with `seedApplied=true` but `ou=Mail` and `ou=ServiceAccounts` gone
>    from the directory.
>
> 2. **False recovery masking data loss.** A single-pod cluster losing its PVC
>    would trigger `verifySeedExists=false`, the operator would re-seed, and the
>    cluster would report `seedApplied=true` and `Ready=True` again — while
>    thousands of user entries accumulated over the cluster's lifetime were gone.
>    Strictly worse than failing loudly.
>
> The replacement: `Status.SeedApplied` is now a one-way latch (set on first
> verified success, never re-evaluated). `applySeedData` targets pod-0
> deterministically with per-entry post-add verification. Recovery from data
> loss is replication's job (multi-pod) or backup-restore-or-redeploy
> (single-pod / total). A `DataPresent` informational condition on SlapdDatabase
> surfaces the situation for monitoring but does **not** drive operator action.
> See ADR-012 for the full reasoning and the alternatives considered.
>
> **Do not re-introduce `verifySeedExists` or anything functionally equivalent.**
> If a future scenario seems to need "the operator should re-apply seed because
> X," the answer is almost always either "X is genuine data loss and needs a
> human" or "the operator should fix the underlying declarative state via a
> separate, non-seed code path."

---

## 2026-04-20: SlapdDatabase controller missed externalPeers changes on SlapdCluster

**Symptom:** Editing `spec.replication.externalPeers` on a SlapdCluster (adding or
removing a cross-cluster peer) had no effect on syncrepl stanzas until a SlapdDatabase
CR was also modified. Removing a peer left its stanza in place; adding a peer didn't
create one. `slctl inspect` kept showing stale external peer topology. Tests in
`external_replication_test.go` that relied on prompt convergence were flaky.

**Root cause:** The SlapdDatabase controller owns all syncrepl stanzas, including
external peer stanzas (per ADR-003), but its `SetupWithManager` only called
`For(&SlapdDatabase{})`. Changes to a SlapdCluster CR never enqueued the
SlapdDatabases that reference it. Reconciliation only happened when the
SlapdDatabase itself changed, or on the controller's periodic requeue (which only
fires while there is pending work — a fully-converged database sits idle).

**Fix:** Added a `Watches(&SlapdCluster{}, EnqueueRequestsFromMapFunc(...))` to
`SetupWithManager`. The mapper lists all SlapdDatabases in the SlapdCluster's
namespace and enqueues every one whose `spec.clusterRef` matches. Corresponding RBAC:
`+kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdclusters,verbs=get;list;watch`.

**Why it was hard to spot:** A reconcile fires on every CR update *by the user*, but
when the SlapdCluster changes, the *SlapdDatabase* is unchanged — so its controller
sees no event. External peer changes are rare, and the usual debugging reflex (save
the CR again, watch the controller log) accidentally triggers a SlapdDatabase
reconcile that fixes the state, masking the root cause.

**Lesson:** When controller A owns state derived from multiple CRs, it needs a
Watch on every CR kind it reads from — not just the one it lists under `For(...)`.
A cross-CR dependency without a cross-CR Watch is a silent liveness bug: it looks
like it works because every manual poke causes a reconcile.

---

## 2026-09-15: a refused tunable skipped the auth database, and ADR-027 made it fatal

**Symptom:** After the ADR-027 cutover, two multi-site e2e specs failed while the
cutover itself was green everywhere (all stanzas on the node-local identity, all
six peer links Synced, all three sites `CSNsMatch`). The scale-up spec timed out
after 300 s waiting for a pre-scale-up entry to reach pod-1; the replicated-restore
spec failed the same way. The operator logged
`syncrepl configuration withheld: the node-local replication identity is not yet on
every read-write pod (ADR-027); will retry` 242 times.

**The hypothesis that was wrong, and why it mattered:** that a withheld database
stays phase `Running` and therefore inherits the new 5-minute resync floor instead
of the fast retry. Disproved in code and in the logs — the withhold sets
`pendingWork`, `pendingWork` forces `Degraded`, and `Degraded` requeues at 10 s. The
38 withheld messages for one database over ~380 s *are* that fast retry. The gate
was retrying correctly the whole time; it had nothing to open on. Counting the
retries is what ruled the latency theory out.

**Root cause:** `reconcilePodInfrastructure` ran `ensureGlobalTunables` and returned
on its error, so `ensureAuthDB` — listed after it — never ran at all on any cluster
whose global tunables slapd refused. The affected clusters are the ones built with
`spec.ldap.tls.enabled=false`: slapd then rejects `olcTLSProtocolMin` outright with
`LDAP Result Code 53 "Unwilling To Perform"`, on every reconcile, forever. So the
node-local auth database was never created, the identity deferred
(`auth identity deferred: auth database not created yet`, ×34 per pod), and the
ADR-027 gate correctly withheld syncrepl for the life of the cluster.

Both short-circuits — that one and the attribute loop inside `ensureGlobalTunables`
— predate the milestone. They were harmless while the auth database was unused
(ADR-027 milestone 1 was deliberately additive). The cutover made one fatal by
turning that database into a hard precondition for replication.

**Fix:** `runConvergenceSteps` (`operator/internal/controller/podinfra.go`) runs
every per-pod step even when an earlier one fails and joins the errors; applied at
both levels that had the trap. Plus `tlsTunablesWritable`: TLS attributes are
omitted from the desired list entirely on a TLS-less cluster rather than given
`write=false`, because that branch *deletes* the attribute and the same server
refuses the delete for the same reason.

**Why it was hard to spot:** the failing clusters were throwaway fixtures with an
unusual property (TLS off) that nothing else in the suite depends on, and the
symptom surfaced two steps downstream, in a component — replication — that had
nothing to do with the attribute that failed. The log line that named the real
cause (`per-pod infrastructure convergence skipped for pod`) reported only the TLS
error, so it read as a TLS problem; the consequence that actually mattered, a
database that was never created, appeared nowhere. Both the visible error and the
visible symptom pointed away from the mechanism.

**Lesson:** the moment something becomes a precondition, every path that can
silently skip it becomes a potential deadlock — and "best-effort, will retry" is no
protection for a step that is never reached. Independent convergence steps must be
independent: run them all, report them all. A fail-fast loop over unrelated work
quietly makes the first item a gate on every item after it, and the error it
reports names the wrong thing.

---

## 2026-09-15: a plain modify of userPassword stores cleartext, and only backups notice

Not a reconcile bug — a test-helper bug — but it belongs here because the
failure mode is one the operator's own code could reproduce at any time, and
because the verification that missed it was the obvious one.

**Symptom:** two restore e2e specs failed with the preflight refusing a
perfectly ordinary backup:

```
could not verify the replication-password against backup
s3://…/example-db/20260915T143943Z.ldif.gz
(password mismatch, or unsupported hash scheme)
```

The password was not wrong. Binding as `cn=replication,<suffix>` with exactly
that Secret value succeeded, on every pod, every time it was checked.

**Root cause:** a helper repaired the entry with a plain
`ldapmodify` of `userPassword`. **`olcPasswordHash` governs the RFC 3062
Password Modify extended operation only.** A plain modify stores the bytes it is
given, verbatim — so the repair wrote the password in cleartext. Reading the
attribute back showed `resync-p…` where the operator-written node-local
projection correctly held `{SSHA}3C…`.

**Why it was hard to spot:** slapd authenticates a cleartext `userPassword`
without complaint, so the damage was invisible to every direct check. The
verification used at the time was a successful bind, and *a bind cannot
distinguish a correctly hashed password from a cleartext one* — it confirms the
property you were thinking about and is silent on the one that matters. The
consequence appeared two steps downstream and in a different component: the
cleartext value flowed into every subsequent backup artifact, and only the
restore preflight — the one consumer that parses the hash rather than
authenticating with it — rejected it.

**Fix:** `ldap.NewPasswordModifyRequest` / `ldappasswd`, which is what a human
operator would use and what slapd hashes.

**Lesson:** when writing a credential, verify the *stored representation*, not
just that authentication still works. Authentication is the weaker check by
construction: it succeeds for both the correct encoding and several incorrect
ones. Anything that later parses the stored value — a backup, a preflight, a
migration — sees the difference that the bind hid.

---

## 2026-09-15: a backup's source record was triggered by the Job, so one lost status write lost it forever

**Symptom:** On a multi-site run, `tests/e2e/backup_test.go` failed its weakest
assertion — "a backup must always carry a SourceConverged condition, whatever it
says" — on a `SlapdBackup` in phase `Completed`. The condition was nil. A sibling
backup in the same namespace carried it, with a sensible reason and message.

**Root cause:** `recordSource` (`operator/internal/controller/slapdbackup_controller.go`)
writes the whole source record that ADR-014's 2026-09-12 amendment says is written
*unconditionally*: `status.sourcePod`, `status.sourceContextCSN`, and the
`SourceConverged` (ADR-014) and `SourceSuffixHealthy` (ADR-025) conditions. It was
called from exactly one place: inside `case apierrors.IsNotFound(err):` on the
**backup Job's** `Get` — the branch taken only before the Job exists.

That is ADR-026 R3 verbatim: the trigger was a sibling artifact, not the condition
being repaired, and it made the state absorbing. Three live ways to lose the record
and never get it back, all needing nothing more than one unlucky pass:

1. `patchStatus` **logs** its `Apply` error and returns — a conflict or a transient
   API failure on the one apply that carries the record loses it silently, and the
   Job it just created is there forever after;
2. an operator restart between `Create(job)` and that apply;
3. the deliberately tolerated `IsAlreadyExists` on `Create`, which continues past
   a Job that already existed.

The condition builders were not at fault, and that is what made the sibling backup
look like a contradiction rather than a clue: `sourceConvergedCondition` sets a
`Type` on every path including a `NoConvergenceSignal` fallback, so the difference
between the two backups was never in the shape of the data — it was in whether the
one pass that could write it succeeded.

**Fix:** `shouldRecordSourceCircumstances(status)` — record iff the record is
absent (either condition missing). The recording is deliberately *not* free
(bind, ADR-025 suffix probe, `contextCSN` read), and it does not repeat: the
record is written and persisted as one status apply, `patchStatus` sends the whole
status read at the top of the reconcile, so once the apply lands the predicate is
false for the rest of the backup's life. It fires a second time only when the
first record never reached the API server.

`status.sourcePod` keeps its own unconditional write in `Reconcile` (it is a pure
function of the cluster and needs no I/O) and is no longer written twice.

**The guarantee that changes, stated rather than weakened:** recorded before the
Job is created, `status.sourceContextCSN` is a **lower bound** — everything in the
vector is certainly in the dump. Recorded on the repair path, the source kept
replicating while `slapcat` ran, so the vector is the source's position *at
recording time* and may name changes the artifact does not contain. The
`SourceConverged` message says exactly that when the record is late
(`lateRecordingCaveat`); the status and reason vocabulary is unchanged, because it
is a published contract.

**Why it was hard to spot:** the failure is state-dependent, not input-dependent.
Two backups of the same database, same operator, same cluster, one green and one
red — so the instinct is to look for the input that differed, and there is none.
Nothing errors on the path that loses the record: `patchStatus` is best-effort by
design (a backup must never fail because its bookkeeping did), which is correct,
and is also what makes the loss silent. And the trigger read as a *correctness*
measure — "record it before the artifact is produced, so the CSN is a lower bound"
— which is a true and useful property; it just is not a reason to make it the only
opportunity.

**Regresses / not covered:** a backup that has *already* reached `Completed` or
`Failed` with the record lost keeps it lost. The terminal early return (ADR-018
Job reap) precedes the recording, deliberately: the source pod has moved on, so a
record written then would describe a state the artifact never had. The self-heal
window is the backup's non-terminal lifetime, and the 10 s requeue while the Job
runs gives it several passes. `SlapdScheduledBackup` was audited for the same
shape and does not have it: its create is triggered by `status.lastScheduleTime`
(its own state, not an artifact), and a lost write there makes it re-fire, which
the name-idempotent `Create` absorbs — the opposite of absorbing.

**Measured on t3e 2026-09-15** (single-site, backup gate on; this is status
bookkeeping, not the replication path, so no mesh cycle): full suite 74/74 green
with the e2e assertion now covering both conditions, and the repair path itself
exercised live — the record was deleted from a `SlapdBackup` whose Job existed,
and the operator re-recorded it within a second, logging `recording backup
source circumstances late` and stamping the caveat into the condition message.

One benign side effect seen in the same run: a stale-cache double reconcile (the
second pass reads a `SlapdBackup` older than the first pass's status apply, ADR-001)
can make the operator record once more and mark the record late even though
nothing was lost. It costs one extra LDAP probe, and the caveat it writes is
*true* — the Job does exist by then, so the vector is no longer a strict lower
bound. Deciding from a live (uncached) read would avoid the extra probe; not done,
because the cost is one probe and the recorded statement is honest either way.

**Lesson:** "record this unconditionally" is a convergence requirement, and a
convergence step must be keyed on its own absence. The moment a record's only
writer sits behind a one-shot branch, best-effort error handling on the write turns
into permanent data loss — and the branch that looked like it was protecting a
property (the CSN lower bound) was the thing that made the record unreachable. When
a step may only run once, say what happens if that once fails.

---

## 2026-09-16: one operator `cn=config` write froze a whole slapd for 874 s — mechanism confirmed, trigger NOT reproduced

**Status: recorded, not fixed.** The freeze is measured and its mechanism is
source-confirmed, but four targeted attempts failed to reproduce it. Read the
"What does NOT arm it" section before theorising — it is the most reusable part
of this entry.

**Symptom:** a three-site e2e run went red in
`resilience [It] data persists after simultaneous restart of all pods`, which
deletes every RW pod at the local site and then waits up to 480 s for a peer
site to repoint its syncrepl stanzas at the new pod IPs (ADR-016 names pod IPs,
so a replacement invalidates every peer's stanzas). The probe entry never
arrived. What made it confusing: the site that failed to repoint was **not** the
site whose pods were replaced, and nothing there looked wrong — its
`SlapdCluster` read `phase=Running`, `3/3` ready, throughout.

**What was actually happening.** One pod at each of the two *observing* sites
had stopped serving LDAP entirely:

| pod | frozen for | while |
|---|---|---|
| site B, ordinal 0 | **874.016345 s** | `Ready`, 0 restarts, pod IP unchanged |
| site C, ordinal 0 | **864.310254 s** | idem |

It is one operation. On waking, the pod's first log line is the completion of
the operator's own stanza rewrite, with the duration sitting in plain sight:

    conn=NNNN op=3 MOD dn="olcDatabase={N}mdb,cn=config"  attr=olcSyncRepl
    conn=NNNN op=3 RESULT tag=103 err=0 qtime=0.000019 etime=874.016345

For the 14 minutes in between, the container emitted **zero** log lines — then
3823 lines stamped inside a single second when it resumed. slapd's own
timestamps on those lines are the resume instant, not the stall, so they were
never buffered: the server was simply not running anything.

**Root cause (the mechanism, source-confirmed at 2.7.1).** A write to
`cn=config` pauses the entire server until every other threadpool task is idle:

- `config_back_modify` → `slap_pause_server()` (`servers/slapd/daemon.c:3503`)
- → `ldap_pvt_thread_pool_pause()`, whose own contract is the point
  (`libraries/libldap/tpool.c:1304-1307`):
  *"Pause the pool. The calling task must be active, not idle. Return when all
  other tasks are paused or idle."*

So any `cn=config` write inherits the worst-case blocking time of whatever
threadpool task happens to be stuck, as a **whole-server freeze**. This is the
same mechanism as the `timeout=300` entry of 2026-09-13; that entry fixed the
thing that made *every* config write block, and this one is what remains when a
task blocks for its own reasons.

The pairing is not bad luck. Under ADR-016 the stanzas name pod IPs, so the
operator writes `cn=config` **precisely when a peer has just become
unreachable** — the write and the blocked-peer condition are correlated by
construction, not independent events that occasionally coincide.

**Why nothing noticed.** The slapd container has no `readinessProbe` and no
`livenessProbe`, so "Ready" means only that the process exists. A frozen pod
stays in the Service endpoints, keeps `readyReplicas` at full, and leaves
`status.phase=Running`. The only party that saw it was the site's own operator,
which logged 106 consecutive bind timeouts against that pod — and those went
nowhere, because a skipped per-pod convergence is an INFO line.

**Blast radius — why one wedged pod cost the whole site its replication.** The
ADR-027 ordering gate (`slapddatabase_controller.go:302-320`) withholds syncrepl
configuration while *any* RW pod is missing its node-local identity entry. A
frozen pod cannot answer the identity probe, so the gate withheld **every
stanza for every database on every pod at that site** for as long as the freeze
lasted. That is why the peer never repointed and the spec failed: not the freeze
itself, but the gate's all-or-nothing scope multiplying it.

**What does NOT arm it — four negative reproductions (2026-09-16, three-site lab).**
All four left the config write completing in milliseconds:

| trigger | result |
|---|---|
| delete all RW pods of a peer site, let them be recreated | stanza rewrite, `etime=0.007` |
| remove a peer pod permanently (`spec.replicas` 3 → 2) | no freeze, 6 min observation |
| blackhole cross-site ingress (NetworkPolicy, no RST), then force a config write | `etime=0.610943` and `etime=0.000970` |
| same, but cut *during* a 6000-entry refresh so a transfer was in flight | no freeze; longest silence 50 s, which is the retry cycle |

The common factor in all four is that the consumers were **idle**, and an idle
consumer in persist phase polls with `tout={0,0}` and yields — it holds no
threadpool task, so `pool_pause` has nothing to wait for. Ordinary peer loss,
including the routine pod replacement of ADR-016, therefore does **not** arm
this. The state that does arm it is a consumer blocked *mid-operation* when its
peer goes silent — mid-refresh with a response in flight, or the documented
residual of the `timeout=` entry (`ldap_sasl_bind_s` past a completed
handshake). Naming that state is as far as the evidence goes; producing it
deliberately is unsolved.

**Two measurements taken along the way, both worth keeping:**

- *We are not causing this by writing `cn=config` too often.* A steady site
  logged **4** config MODs in 47 minutes (32 239 log lines), every one of them
  attributable to a deliberate spec change made during the investigation.
  Convergence is compare-then-write (`syncreplMatch`, then `Replace` only on
  divergence), so a quiet cluster issues none at all.
- *The bound that matters is the keepalive triple, and the fixture disagrees
  with the product.* `idle:probes:interval` maps to `TCP_KEEPIDLE`/`KEEPCNT`/
  `KEEPINTVL`, so the worst case a consumer can stay stuck on a silent
  established flow is `idle + probes × interval`: the operator default
  `240:3:30` gives **330 s**, while `tests/values.slapd-persistent.yaml` has
  overridden it to `300:10:60` = **900 s** since the file was created. The
  observed 874 s and 864 s sit just under the fixture's bound and well over the
  product's. Suggestive, and the reason the fixture is being aligned — but with
  the trigger unreproduced this remains arithmetic, not a demonstrated
  relationship.

**Fix — what is being changed, and what is deliberately not:**

1. `tests/values.slapd-persistent.yaml`: drop the `300:10:60` override. Justified
   on its own terms — it contradicts `docs/TUNING.md`, which keeps the idle time
   under the five-minute mark that firewalls and load balancers cut at.
2. A `readinessProbe` on the slapd container (a real rootDSE query, generous
   `failureThreshold` so a normal sub-second pause never flaps endpoints, and
   **no** liveness probe — restarting a pod mid-freeze would invalidate every
   peer's addresses again under ADR-016).
3. Narrow the ADR-027 gate to withhold only the stanzas *naming* an unconverged
   pod, rather than every stanza at the site. Needs an ADR-027 amendment.
4. The liveness assertion class `docs/BACKLOG.md` already asks for: parse `etime`
   and all-pods-silence during convergence, so the next occurrence is captured
   with the evidence this investigation lacked.

**Deliberately NOT changed: the shipped `keepalive` default.** Shortening it to
e.g. `60:3:10` (90 s) was proposed and withdrawn. Its entire justification was
the 900 s ↔ 874 s arithmetic above, and four attempts failed to demonstrate that
relationship. Changing a shipped replication default on unreproduced arithmetic
is the "plausible-sounding theory" this project's Fix Discipline exists to
refuse. Revisit when the trigger is reproducible.

**Not covered:** the triggering state is named but not reproducible, so there is
no regression test for the freeze itself. Items 2 and 3 above are testable on
their own terms and do not depend on it.

**Lesson.** The measurement was `etime`, and it was sitting in the logs the whole
time — exactly as it was for the `timeout=300` freeze three days earlier, where a
human noticing silence found what generous `Eventually` budgets could not. A
suite that only asserts end states cannot see a self-resolving freeze; it sees a
slow success. Second lesson, from the investigation rather than the defect: three
of the four reproductions failed because the *instrument* was wrong, not the
theory — `kubectl logs --since` silently reads only the current file on a pod
that rotates every 90 s, and an `ipBlock`-only NetworkPolicy denies in-cluster
pod traffic, because Cilium matches pod sources by identity and not by CIDR. Both
produced confident, wrong readings before being caught.

---

## 2026-09-28: every scale-up rolled the whole fleet — a vestigial env var kept the replica count in the pod template

**Symptom:** `replicas: 3 → 4` on a live cluster restarted *all four* pods, not
just the new one. Observed on the demo cluster; pod ages immediately after the
edit read 28 s / 31 s / 34 s / 38 s for ordinals 0/1/2/3 — descending, which is
the StatefulSet `RollingUpdate` signature (highest ordinal first), not a
scale-up. Nothing in the CR asked for a restart.

**Root cause:** `LDAP_REPLICAS` was injected into the init container's env with
`strconv.Itoa(int(sc.Spec.Replicas))` as its value. That is a **pod-template**
field, and the template hash is what the StatefulSet controller rolls on, so the
count could not change without replacing every pod. Its only consumer anywhere
in the repo was a *presence* test — `bootstrap.sh`, `[[ -n "${LDAP_REPLICAS:-}" ]]`.
The number was never read.

**It used to be right, which is the interesting part.** `bootstrap.sh` once
wrote the peer list itself:

```bash
for ((i=0; i<LDAP_REPLICAS; i++)); do
    echo "serverID ${sid} ${url}" >> "$TMP_CONF"
```

It needed the count because it was emitting N lines. `fee7137` (2026-07-17,
ADR-017) replaced that loop with a single `$HOSTNAME`-derived integer, and
ADR-003's runtime reconcile moved stanza generation into the operator. **The
last numeric consumer died there; the parameter did not.** The value stopped
meaning anything and never stopped costing a fleet restart.

Second finding, from reading the surviving gate: it was redundant too.
`LDAP_REPLICAS` is set iff `!readOnly` and `LDAP_READONLY_REPLICA=true` is set
iff `readOnly`, so `[[ "$READONLY_REPLICA" != "true" ]] && [[ -n "${LDAP_REPLICAS:-}" ]]`
tested one fact twice. The variable conveyed neither a value nor a bit.

**Fix:** delete the env var from `buildStatefulSetSpec` and drop the redundant
clause from `bootstrap.sh`, leaving `if [[ "$READONLY_REPLICA" != "true" ]]`.
`LDAP_SERVER_ID_BASE` stays — it is a constant per cluster, not per replica
count. The comment at the injection site now records *why* there is no count
there, so the next person does not helpfully add one back.

**Version-skew note, accepted deliberately:** an **old** `slapd-init` image
against a **new** operator loses the `-n` clause's subject, so a freshly
bootstrapped pod emits no `serverID` and stamps CSNs as sid 0 until
`ensureServerIDs` converges it — and a sid-0 CSN that reaches `contextCSN` is a
dormant SID forever (ITS#9580 food, ADR-021). By default both images track the
operator's own tag, so this only reaches someone who pinned `spec.images.init`
independently. Ship both images together.

**Why it was hard to spot:** nothing was broken, only expensive, and the expense
is invisible from one site — a rolled pod comes back healthy and the cluster
reconverges. The cost lands on the *peers*: under ADR-016 every replaced pod
invalidates the syncrepl addresses each remote site holds for it (130-268 s
measured). A single-site lab shows a scale-up that works; a mesh shows a
scale-up that works and costs every peer a rediscovery window per pod. The env
var also reads entirely plausible — an init container that knows the replica
count is unremarkable, and the grep that would have shown it unread is one
nobody runs on a variable that "obviously" does something.

**Coverage:** `internal/controller/statefulset_replica_churn_test.go` builds the
pod template at 3 vs 4, 2 vs 5 and 4 vs 3 and requires deep equality, naming the
offending env var on failure. Observed red before the fix, on all three pairs,
identifying `LDAP_REPLICAS` as the sole offender — which is also what proves no
*other* field varies with the count. The 1 ↔ 2 boundary is deliberately excluded:
`NeedsAccesslogVolume()` flips there and the roll is legitimate.

The integration half is `tests/e2e/scale_topology_test.go` (ungated, Label
`scale-topology`): it scales the fixture up and back down and asserts both
halves of the claim, because either alone is weak — the StatefulSet's revision
hash and every surviving pod's UID unchanged (nothing was rolled), *and* each
surviving pod's `olcSyncRepl` count moving by exactly one in each direction
(the reconfiguration actually happened). It restores the original replica count
in `DeferCleanup` so the rest of the suite does not inherit a resized cluster.

**Verified live, 2026-09-28** (scm-s1, `slaptain-demo`, 3 RW + 1 RO, both
images rebuilt): with the operator settled, `replicas: 3 -> 4` left
`slapd-0/1/2` at their prior ages and `slapd-readonly-0` untouched; only
`slapd-3` was new. `replicas: 4 -> 3` removed `slapd-3` and restarted nothing.
`slctl inspect` reported 13 passed / 0 failed at both counts, with identical
`contextCSN` across all 5 and then all 4 pods — the new pod refreshed and
converged.

The reconfiguration the restart used to pay for is visible in the same output
and is the actual point: at 4, every RW pod carried **3** in-cluster stanzas
instead of 2 (`slapd-0` gained `rid=104`) and the RO pod went 3 -> 4; at 3,
`rid=104` was gone from every pod. `olcSyncRepl` rewritten on every pod, RO
fleet included, with no pod replaced.

**Not verified:** the confound that produced the first, misleading run. Scaling
immediately after an operator redeploy rolls everything regardless — unpinned
`spec.images` default to the operator's own tag (`defaultDataPlaneRepo` +
`DefaultImageTag`), so a new operator tag rewrites both data-plane image strings
in both pod templates. The giveaway was that `slapd-readonly-0` rolled too,
which `LDAP_REPLICAS` could not explain since it was never set on RO pods. Any
future test of this must let the operator settle first.

**Lesson:** when work moves out of the init container, its inputs must move with
it, or they become invisible restart triggers. A pod-template value that is read
only for its presence is a latent full-fleet roll — the grep that matters is not
"who sets this?" but "who reads the *value*?". And the generalisation worth
keeping: anything that varies with `spec.Replicas` belongs on the StatefulSet,
never inside its pod template.

---

## 2026-09-28: and the last one — adding a database rolled the fleet for a `mkdir`

**Symptom:** applying a `SlapdDatabase` to a Running cluster replaced every pod,
same signature as the entry above. Unlike that one it was *known* — ADR-013
accepted it in May 2026 — so this is a deferral coming due, not a discovery.

**Root cause:** the same shape. `DATABASE_DIRS` carried the database list into
the init container's env, a pod-template field, so the template hash moved with
the database set. The list existed for one reason: back-mdb does not create
`olcDbDirectory`, and the init container was the only thing able to create a
directory on a pod's PVC. slapd itself needs no restart to gain or lose a
database — it is a live `ldap-add` against `cn=config`.

**Why the deferral was right then and wrong now.** ADR-013 costed three fixes
(a helper binary + `pods/exec`, an mTLS sidecar, a ConfigMap + sidecar) and
declined all three: each bought a permanent cost — a new RBAC verb, a container
in every pod — to remove a wart exercised maybe once per cluster lifetime. It
also named its own reconsider trigger: *if the operator gains a sidecar for
other reasons, adding mkdir to it is nearly free.* It never gained a sidecar. It
gained something better, in August: ADR-018's co-located Job, which mounts a
**running** pod's RWO PVCs by pinning itself to that pod's node.

**Fix, in two halves that are worth keeping separate:**

1. The list moves to a `<cluster>-database-dirs` ConfigMap, mounted into the
   init container **by name**. The pod template stops depending on the database
   set, so *deletes* stop rolling outright — a removed database leaves an
   orphaned directory, which is disk, not a defect.
2. Adds also need the directory to appear on pods that are already running. The
   `SlapdDatabase` controller runs a Job pinned to the target pod's node, mounts
   that pod's data and accesslog PVCs, `mkdir -p`s, and exits. Gated on the
   database being **absent** from that pod, so in steady state it never runs;
   named deterministically from (pod, path set), so concurrent reconciles
   collapse onto one Job; reaped from an observed terminal state per ADR-018,
   because the Job's pod is a lease on the PVCs it names.

Waiting costs a requeue, not a blocked worker: the per-pod caller already treats
an error as "skip this pod, retry", so the pending state rides that path.

**Latent defect found while doing it:** the list was built from `db.Name`, but a
database's data directory is `spec.dataDirectory` when set. A CR using that
field had the wrong directory created and its `ldap-add` failed with LDAP 80.
`dataDirName` is now the one definition, and the data and accesslog lists are
kept separate — they were never the same list, since an accesslog directory is
always keyed on the CR name (ADR-019 R1).

**Coverage:** `internal/controller/statefulset_database_churn_test.go` was red
first, naming the env var; it now guards the way back in (a re-added env var, or
a ConfigMap projected by content instead of by name). `database_dirs_test.go`
covers the `dataDirectory` divergence. `tests/e2e/database_hotadd_test.go`
asserts on a live cluster that adding and removing a database leaves the
StatefulSet revision and every pod's UID untouched — the same assertion shape
`scale_topology_test.go` uses for scaling.

**Lesson:** a deferral records a cost, and a cost has a date on it. ADR-013's
reasoning was sound and its arithmetic was right; what changed is that a
capability built for something else made one of its rejected options cheap. The
reconsider trigger it wrote down is what made that visible — so write the
trigger, and check the deferrals when a new mechanism lands, not only when the
symptom hurts.

---

## 2026-10-07: going standalone → HA replaced pod-0, and the cluster reported `Running` first

**Symptom:** `replicas: 1 → 3` on a live demo cluster. `kubectl get sc -w`:

```
slapd   Degraded   1   1
slapd   Degraded   1   2
slapd   Degraded   2   3
slapd   Running    3   3     ← all three Ready
slapd   Degraded   2   3     ← same second
slapd   Running    3   3
```

A cluster that reaches `Running` and then falls back to `Degraded` for no stated
reason. On the demo cluster the second `Degraded` lasted noticeably longer, which
is what made it worth chasing.

**Why the obvious evidence says nothing.** `restartCount: 0` on all three pods,
`lastState.terminated` empty. The first hypothesis — slapd crashed or was
OOM-killed during the convergence write-burst that follows a new pod going Ready
— predicts a non-zero restart counter, and it was wrong.

**The signature is the pod ages**, and it is the opposite of the one in the
2026-09-28 entry below. There, a full fleet roll showed *descending* ages
(28/31/34/38 s for ordinals 0/1/2/3 — `RollingUpdate` goes highest-ordinal
first). Here only ONE pod was stale, so:

```
slapd-0   1/1  Running  0  71m   ← YOUNGER than its siblings
slapd-1   1/1  Running  0  72m
slapd-2   1/1  Running  0  72m
```

Under `OrderedReady` pod-0 is created first and must be the oldest. An inverted
age means pod-0 was replaced. Confirmed by two `ControllerRevision`s on the
StatefulSet, the second created at the scale-up.

**Root cause:** two pod-template fields gated on replication posture, both
flipping on the same apply.

| Gate | Pod-template effect |
|---|---|
| `sc.NeedsAccesslogVolume()` = `replication.enabled && (replicas > 1 \|\| externalPeers > 0)` | the `/accesslog` volumeMount on the init and slapd containers |
| `sc.Spec.Replication.Enabled` | `LDAP_REPLICATION_ENABLED=true` on the init container |

Going from a standalone cluster to an HA one raises `spec.replicas` **and** sets
`replication.enabled` in one edit, so both flip at once. Pods 1 and 2 are created
at the new revision; pod-0 is left at the old one and gets rolled.

**Why `Running` comes before `Degraded`.** This is the part that makes the trace
unreadable, and it is not a status bug. With `OrderedReady`, the StatefulSet
brings each *new* pod to Ready before it proceeds, and only then updates the
stale one. So there is a real interval in which `readyReplicas == spec.replicas`
with a pod replacement still queued — the operator reports `Running` correctly,
reflecting a StatefulSet that has not finished. Reading the phase as a
monotonic progress bar is what misleads; it is a sample of `readyReplicas`
(`slapdcluster_controller.go`, `ready < desired → Degraded`).

**Fix:** carry both effects unconditionally on every RW pod. The mount now
follows the accesslog *volume*, which has been unconditional since
`volumeClaimTemplates` immutability forced it; the env costs two `moduleload`
lines in the bootstrap `slapd.conf`. Modules can only be loaded at slapd
startup, which is exactly why gating the env was wrong — it read the condition at
the one moment the answer was still "no". `NeedsAccesslogVolume()` stays for the
ephemeral backup/restore/mkdir Jobs, where it answers "does this database have a
journal" and rolls nothing. ADR-013 amendment of 2026-10-07.

**Why it was hard to spot:** the 1↔2 boundary was *written down as an exemption*.
`statefulset_replica_churn_test.go` existed, was correct, and carried a comment
saying it deliberately does not assert across 1↔2 because `NeedsAccesslogVolume()`
"legitimately" changes the mounts there. `scale_topology_test.go` asserts the same
invariant on a live cluster and skips below two replicas for an unrelated reason
("need at least two pre-existing pods to tell a rewrite from a rebuild"). And
`scaleup_test.go` performed this exact transition on every run — it just asserted
convergence, which a replaced pod-0 satisfies perfectly, because it re-bootstraps
with replication already on.

**Lesson:** an exemption in a guard test is a defect with a comment on it. The
2026-09-28 amendment declared the count of sanctioned pod-template roll triggers
to be zero; it was two, and the test that would have said so had been told not
to look. When a guard documents a boundary it does not cover, the boundary is
the thing to go and check — not to take the comment's word that it is fine.

## 2026-12-09: a pod left with no session log at all, after the source was cleared and the pods restarted

**Symptom.** A mesh e2e cycle cleared `spec.replication.syncprovSessionlogSource`
on a database whose session log came from its journal, restarted the pods, and
found one pod whose data database's syncprov overlay carried neither
`olcSpSessionlogSource` nor `olcSpSessionlog`. Nothing reported it:
`StartupConfigConverged` judged the declared table, and the table was satisfied.

**Root cause.** Two halves of ADR-034's machinery each assumed the other would
finish the move:

- the **reverse handover** (journal back to in-memory) dropped the journal
  source offline at the restart and left the in-memory log to a later live
  write by the operator, because `olcSpSessionlog` is the one half slapd
  accepts on a running server;
- `planSessionlog`'s **"leave" cell** kept a database with no session log as it
  was once `Accesslog` was declared again, because the source cannot be written
  live and the next restart would set it.

When the declaration flipped back before the operator's live write landed, the
first half had removed one log and the second half refused to add the other.
The database sat with no session log until its next restart, which the operator
never takes.

**Fix.** Not a repair of either half. ADR-056 removes the transitions: a
delta-syncrepl database takes its session log from its own journal and nothing
else, the init container derives the source from `slapd.d` at every pod start,
and the operator writes neither attribute. There is no handover, no stand-in
and no decision table left for a state to fall between.

**Why it was hard to spot.** Each cell of the decision table was right on its
own, and each handover was right in the order the specs drove it. The hole is
in the interleaving of an offline write at restart with a live write by the
operator, and only a declaration that changes twice inside one restart window
reaches it.

**Lesson.** Machinery built around a value slapd cannot change on a running
server breeds states nobody declared. When the reason for a mechanism is that a
value must not change live, the cheaper fix is usually to stop offering the
change.

---

## 2026-12-17: every SlapdUser deletion logged a reconcile error

**Symptom:** after each `kubectl delete slapduser`, the operator logged
`Reconciler error … apply SlapdUser status: slapdusers… not found`. Harmless,
but it is an error line on a normal operation, and it retried with backoff.

**Root cause:** `Reconcile` reads the SlapdUser through the cache, which can
still return the copy from before the deletion. The pass runs on that copy, and
its final server-side apply of the status subresource cannot create the object,
so it fails with NotFound, which `Reconcile` returned.

**Fix:** a NotFound from the status apply ends the pass with no error and no
requeue: the object is gone, so there is nothing to report. Any other status
error is still returned. The sibling controllers log every status error and
never return it; this one stays narrower so a real status failure is retried.

**Test:** envtest "ends a pass quietly when the SlapdUser is gone by the time
its status is applied", reconciling through a client that returns the
pre-deletion copy. Red before the fix with the logged message.
