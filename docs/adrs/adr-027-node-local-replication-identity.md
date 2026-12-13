# ADR-027: The replication identity is node-local, not an entry in the replicated tree

**Status:** Accepted (2026-09-15); step 4 validated on a three-site mesh 2026-12-01 (122/1) and in the migration scenario (7/7). Mixed-version mesh behaviour stays reasoned, not measured.
**Date:** 2026-09-14

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **The replication identity lives in a per-pod, never-replicated database**,
  `cn=slaptain-auth` (no `syncprov`, `syncrepl` or accesslog; `olcRootDN:
  cn=admin,cn=config`; minimal ACLs), at `/data/_slaptain-auth` on the existing
  `data` PVC, created by the init container, never in the database directory
  list.
- **One identity per database**, `cn=repl-<db>,cn=slaptain-auth`, on RW and RO
  pods. The SlapdCluster controller owns the database and its suffix entry; the
  SlapdDatabase controller owns only its own entry.
- **The Secret is the single source of truth**; the entry is converged to it
  on every reconcile, with a 5-minute resync floor, so rotation works.
- **It is the only replication identity.** Every stanza, the data and journal
  grants, `olcLimits` and CSN monitoring name it. Syncrepl stanzas are withheld
  until every RW pod carries the entry (`authIdentityReadyForStanzas`);
  convergence steps run independently (`runConvergenceSteps`).
- **The legacy `cn=replication,<suffix>` is retired** (step 4): not created,
  not granted, not used for monitoring or `slctl --as replication`. An existing
  entry is left in place, inert (ADR-026 R2); deleting it is a manual cleanup.
- **Rejected:** binding as the data rootDN (bypasses ACLs, breaks ADR-020);
  converging the entry in the replicated tree (needs a single-writer rule);
  SASL EXTERNAL over mTLS (deferred: certificate expiry and authz mapping
  outweigh its gain once the identity is node-local).
- **Status:** Accepted (2026-09-15); step 4 validated on a three-site mesh 2026-12-01 (122/1) and in the migration scenario (7/7). Mixed-version mesh behaviour stays reasoned, not measured.
- **Open:** a peer on v0.1.0 or earlier, or a `bindDN` pinned to a slaptain
  peer's legacy DN, stops replicating quietly; the operator cannot detect it.
- **Related:** ADR-002, ADR-008, ADR-011, ADR-013, ADR-014, ADR-018, ADR-019,
  ADR-020, ADR-026.

## Context

A syncrepl consumer authenticates to its provider with a simple bind as
`cn=replication,<suffix>`. That one secret is therefore stored twice, in two
different forms, because the protocol requires both:

- the **consumer** must *present* it, so the syncrepl stanza carries it in
  plaintext (`credentials=…` in `cn=config`), sourced from the per-site
  Kubernetes Secret `<dbname>-credentials`;
- the **provider** must *verify* it, so it exists as an SSHA hash in the
  `userPassword` of an LDAP entry.

Today that entry lives **inside the replicated data tree** (`slapddatabase_controller.go:1900`,
`replDN := "cn=replication," + sd.Spec.Suffix`). That single placement decision
is the source of a defect class:

- **The two stores propagate in opposite ways.** The entry replicates mesh-wide
  and the mesh converges on one winner; the Secrets do not replicate at all and
  each site generates its own. Nothing enforces that they agree.
- **Measured, 2026-09-13:** three sites, three independently generated Secrets,
  one converged entry — two sites held credentials matching nothing and their
  replication had been dead for nineteen days without a single failing health
  signal.
- **`ensureReplicationUser` is create-if-missing.** It checks existence and
  returns; it never compares the password. So rotation is silently unsupported,
  and a **passwordless** entry — measured live, a copy that arrived with
  `userPassword` stripped by an ACL — satisfies the existence check forever
  while locking every consumer out.
- **It cannot self-heal.** A corrective write into the replicated tree reaches
  the other sites *via syncrepl*, which is precisely what is broken. And under
  multi-master, every site converging the attribute to its own Secret is a
  permanent write storm.
- **ADR-026 R2 forbids the obvious repair.** The entry is shared state whose
  competing writers include every other site and any human with `ldapmodify`
  (ADR-002 sanctions hand edits). A corrective write therefore needs an explicit
  single-writer rule — which site, which pod, on what authority — before it can
  be safe. That is a design pass, deferred repeatedly.

**The reframe this ADR rests on:** the problem was never "two stores". It is
that *one of the two stores is shared, replicated, multi-writer state*. The
duplication is unavoidable; its placement is not.

The industry analogy holds and then breaks in an instructive place. MySQL and
Galera have the identical split — `mysql.user` replicates, each replica's
connection config is local — so the shape is conventional. But `mysql.user` is a
system table only an administrator writes, whereas ours sits in the *customer's*
data tree under *customer-defined* ACLs. That disanalogy is exactly how we
produced a password-stripped copy, and it is an argument for getting the
credential out of the data tree independent of everything else.

## Options considered

### A. A node-local authentication database (chosen)

Move the identity into a small database that is **never replicated**:
per-pod, operator-populated from the Secret, converged on every reconcile like
any other node-local state (ADR-002's model for `cn=config`, ACLs and schemas).

- The Secret becomes the single source of truth; the LDAP copy becomes a
  *projection* the operator solely owns.
- Reconciliation stops being a design problem: there is no competing writer, so
  ADR-026 R2 does not bite, and no single-writer rule is required.
- **Rotation becomes an ordinary operation** — change the Secret, the operator
  rewrites the entry and the stanzas on every pod, all node-local, all
  idempotent. This is the single largest gain and it needs no new machinery.

### B. Bind as the data database's rootDN — rejected

`olcRootPW` already lives node-local in `cn=config`, so this needs no new
database at all. Rejected on two counts: the rootDN **bypasses every ACL**, so a
leaked consumer credential is full read/write of that database; and it breaks
ADR-020, which deliberately relies on the accesslog database having a *different*
rootDN than the data database it journals.

### C. SASL EXTERNAL over mTLS — deferred, recorded with its real value

No password anywhere: per-pod client certificates, `bindmethod=sasl
saslmech=EXTERNAL`, an `olcAuthzRegexp` mapping the certificate subject to an
authorization identity, ACLs rewritten against it.

Deferred, and the honest accounting is *why* — because option A already removes
the class, C's marginal value is much smaller than it first appears:

- **What it still buys:** no plaintext secret anywhere in `cn=config` (see the
  diagnostics leak below); and per-pod identity, so a single compromised pod can
  be revoked without touching the others — where today every consumer in the
  mesh binds as the same identity.
- **What it costs:** certificate expiry becomes a *new* scheduled failure mode —
  passwords do not expire, certificates do, and a silently failed rotation stops
  replication at a moment nobody is watching. Plus the authz mapping, every ACL
  rewritten (ADR-020's grant included), `olcTLSVerifyClient` on every pod, and
  materially worse diagnosability (`err=49` is a gift next to a handshake that
  failed for one of six reasons).
- **Current state, verified 2026-09-14:** `olcTLSVerifyClient` is never set, so
  slapd **never requests a client certificate**. The operator does mount and
  present `tls_cert`/`tls_key`, but only on external-peer stanzas and to a server
  that does not verify them — so today's "mTLS peer auth" is server-side TLS with
  CA verification, relaxed further to `tls_reqcert=allow` for IP-addressed peers.
  The CLAUDE.md claim is inaccurate and is corrected separately.
- CLAUDE.md states security hardening is a **secondary** driver, pursued where it
  does not compromise functionality, performance and scale. C does not clear that
  bar today; A does.

### D. Keep the entry where it is and converge it — rejected

The status-quo repair. Requires the single-writer rule ADR-026 R2 demands, still
cannot rotate without a mesh-wide coordinated window, and leaves the credential
in the customer's data tree under customer ACLs — the placement that produced the
password-stripped copy. Rejected as solving the symptom while preserving the
cause.

## Decision

**1. A per-pod, non-replicated authentication database holds the replication
identities.** Suffix `cn=slaptain-auth`; no `syncprov`, no `syncrepl`, no
accesslog; `olcRootDN: cn=admin,cn=config` (the same pattern ADR-020 already uses
for accesslog databases, so the operator can write it with a credential it
already holds).

**2. Identities stay per-database.** `cn=repl-<dbname>,cn=slaptain-auth`, one per
`SlapdDatabase`, preserving the isolation ADR-020 depends on — one database's
replication identity must not be able to read another database's journal.

**3. It is fixed infrastructure, not a user database.** Its directory
(`/data/_slaptain-auth`) is created **unconditionally by the init container at
bootstrap**, and it never appears in `DATABASE_DIRS`. Therefore it adds nothing
to the ADR-013 rolling-restart wart: the roll exists because `DATABASE_DIRS` is a
pod-template env var that changes when user databases come and go, and this
database is not one of them.

The reserved name cannot collide with a user database: `DATABASE_DIRS` entries
are `SlapdDatabase` CR names, and a Kubernetes object name cannot begin with an
underscore (RFC 1123). The guarantee is structural, not a convention.

**4. It lives on the existing `data` PVC.** No new volume, no new mount, no new
PVC-deletion-lease surface (ADR-018). `/config` keeps meaning "slapd.d and
nothing else"; the data volume keeps meaning "LMDB environments".

**5. ACLs on the auth database are minimal:** `to attrs=userPassword by anonymous
auth by * none`, `to * by * none`. It exists to answer binds, nothing else.

**6. The Secret remains the single source of truth**, and the entry is converged
to it on every reconcile — replacing today's create-if-missing. This is what makes
rotation work, and it is safe precisely because the target is node-local.

**7. Ownership split: the cluster controller owns the container, the database
controller owns its entry.** The auth database is shared by every database on a
pod, so letting each `SlapdDatabase` reconcile create-if-missing would make it
exactly the shared-state-with-competing-writers shape ADR-026 exists to prevent
(and `olcDatabase={N}` renumbering, R1, would apply on every create). Therefore:

- the **SlapdCluster** controller creates and converges the auth *database* on
  every pod, alongside the per-pod infrastructure it already owns (modules, TLS,
  global tunables) — one creator, no contention;
- the **SlapdDatabase** controller writes and converges only *its own entry*
  (`cn=repl-<dbname>,cn=slaptain-auth`) inside it, and defers with a retry when
  the database is not there yet.

The entries are per-database and singly-owned; the container is per-pod and
singly-owned. No reconcile ever needs evidence about another database.

## Amendment (2026-09-14): refinements from Milestone 1 (additive implementation)

Six design calls made during the first implementation milestone, all accepted
and verified live on a single-site lab (three RW pods + one RO pod, two
databases):

1. **The `cn=slaptain-auth` suffix entry is created by the SlapdCluster
   controller**, with the database. The ADR named the database and the
   identities but not their parent; LDAP rejects an add whose parent is absent,
   so without it every identity write fails forever. It belongs to the container
   under decision 7's single-creator rule.
2. **Identity entries are written on read-only pods too.** Decision 6 gave RO
   pods the database for uniformity and noted only RW pods verify binds; it was
   silent on the entries. Populating both leaves no pod half-provisioned and
   means a later promotion needs no backfill.
3. **The identity step is best-effort and separate from the per-pod database
   reconcile.** An error inside `reconcilePodDatabase` marks the pod unhealthy
   and withholds its syncrepl stanzas — far too much reach for a step nothing
   depends on yet. **Forward-looking caveat for the cutover milestone:** once
   stanzas bind as this identity, a missing or stale entry *does* break
   replication, so its failure semantics must be revisited at that point — the
   best-effort posture is correct only while the identity is unused.
4. **`restorePending` does not gate this step** (it gates the legacy
   `cn=replication,<suffix>` write). That guard exists because the legacy entry
   needs the data tree's suffix entry to exist; this entry's parent is
   operator-created infrastructure that is always present.
5. **`olcDbMaxSize` is deliberately left unset** on the auth database. ADR-024
   R4 makes it create-only — a live modify segfaults slapd — so a wrong value
   could never be corrected without recreating the database, and back-mdb's
   default is orders of magnitude more than a handful of tiny entries need.
6. **Naming constants live in `api/v1alpha1`**, mirroring the accesslog
   precedent that suffix derivation is observable contract rather than
   controller-internal. No CRD change; manifest generation produces no drift.

**Verified live at this milestone** (independently reproduced by the reviewer):
a simple bind as `cn=repl-<db>,cn=slaptain-auth` with the Secret's password
succeeds on every pod; the pre-existing `cn=replication,<suffix>` identity still
binds (additivity); a *wrong* password is rejected with 49, so the bind is
really verifying; the identity cannot read its own `userPassword`; and the auth
database has no children, i.e. no syncprov, no syncrepl, no accesslog. The
convergence path was proven by stripping the projection's `userPassword` on one
pod and watching the operator repair it within one reconcile, then leave it
untouched on the next — the rotation capability the previous design could not
offer at all.

## Consequences

- **ADR-008 needs amendment.** Its "create-only, never rotates" model and its
  "copy the Secret between clusters before deploying the CR" instruction both
  change: the Secret must still be uniform mesh-wide (every consumer presents it
  to every provider), but the *entry* is no longer a mesh-converged object, and
  rotation becomes supported.
- **ADR-020's grant identity changes** from `cn=replication,<suffix>` to
  `cn=repl-<dbname>,cn=slaptain-auth` on both the data database and its journal.
  The rule is unchanged; the DN it names is not.
- **The operator's CSN monitoring bind** (ADR-008) switches to the new DN.
- **This is a breaking change to an existing mesh.** The graceful path is
  additive-then-subtractive across two releases: (1) create the auth database and
  entries on every pod; (2) add ACL grants for the new DN *alongside* the old;
  (3) switch stanzas; (4) remove the old grants only once every site is upgraded.
  Steps 1-3 leave the old identity working, so a partially upgraded mesh keeps
  replicating. At alpha a coordinated break or a wipe-and-recreate (ADR-012) is
  also acceptable and much simpler; the phased path is documented so the choice
  is deliberate.
- **The old `cn=replication,<suffix>` entry is left in place.** Deleting it is a
  write into the replicated tree — exactly the shared-state action ADR-026 R2
  says needs ownership we do not have. Removing its *ACL grants* is `cn=config`,
  node-local and ours, so the entry becomes inert; the entry itself is a
  documented manual cleanup.
- **It does not help the ADR-011 foreign-provider case.** Consuming from a legacy
  provider means authenticating however that provider supports, against an entry
  in *its* DIT, created and owned by its administrator. Out of scope by nature.
- **RO pods** get the database too, for uniformity; only RW pods actually verify
  incoming binds against it.
- **What does not change:** the stanza still carries a plaintext `credentials=`
  (that is inherent to simple bind), the Secret layout, the RID scheme, the
  accesslog design, `cn=config` being node-local, and every replication-path byte
  other than the `binddn`.

## Related

- ADR-002 — `cn=config` is node-local and operator-converged per pod; this ADR
  extends that model to the replication identity.
- ADR-008 — the credential model this amends; its uniform-password assumption is
  what the current placement fails to enforce.
- ADR-011 — hot migration; the foreign-provider case this does not address.
- ADR-013 — the `DATABASE_DIRS` rolling-restart wart, and why decision 3 does not
  add to it. See also `docs/BUG-ANALYSIS-database-dirs-rolling-restart.md`, whose
  open question 2 (sacrifice distroless for a controller-side `mkdir`) is answered
  "no" and remains so.
- ADR-018 — PVC deletion leases; decision 4 adds no new volume.
- ADR-019 / ADR-020 — the per-database journal and its access rule, whose granted
  identity this renames.
- ADR-026 — R2 is the rule that makes the status-quo repair unsafe and this
  placement safe.

## Follow-ups recorded separately

- **Diagnostics leak the credential in plaintext.** `slctl debug-dump` collects
  syncrepl stanzas and e2e prints them on failure, so the replication password
  appears in artifacts people share (verified: it is in a captured `fails.log`).
  Redact `credentials=` in diagnostic output. Independent of this ADR and worth
  doing regardless of which option is taken.
- **Correct the "mTLS peer auth" claim in CLAUDE.md** — client certificates are
  presented but never verified (`olcTLSVerifyClient` unset), so nobody builds a
  security argument on a property we do not have.

## Amendment (2026-09-15): the cutover (milestone 2), and what it taught

Migration steps 2 and 3 implemented and verified live on a single-site lab
(three RW pods + one RO pod, two databases). Stanzas, ACLs, `olcLimits` and the
operator's own monitoring now name `cn=repl-<db>,cn=slaptain-auth`. Four design
calls beyond what the ADR had settled:

**1. The granted identity is doubled inside one rule, not added as a second
rule.** Both the data database's grant and the journal's (ADR-020 R1) carry two
`by dn.exact=… read` clauses, node-local first. The clauses select disjoint DNs
so their order is cosmetic, but a single rule keeps the trailing `by * break` /
`by * none` — the part that is load-bearing and easy to get wrong — in one place
instead of two chained ones. Removing the legacy clause at step 4 is a deletion,
not a restructure.

**2. `olcLimits` doubles with it.** This was nearly missed, and it is the
expensive kind of miss: an `olcLimits` value carries exactly one selector, so an
identity that is granted read without its own exemption caps at slapd's default
`sizelimit` of 500 — the ADR-020 2026-09-12 defect, invisible in any
fixture-sized directory. The DN, the ACL and the limits are one contract, and
all three now derive from one file (`internal/controller/replidentity.go`), so
step 4 is a deletion in one place rather than a hunt.

**3. Deviation 3 of the previous amendment came due, and the answer is an
ordering gate rather than a stronger error.** While nothing bound as the
identity, a failed write was harmless and the step was deliberately best-effort.
Now a provider without the entry rejects every consumer binding as it, so the
write must be *ordered* before the stanza. In an in-cluster mesh every RW pod is
provider and consumer at once, which collapses the ordering requirement to one
fleet-wide predicate: **write no syncrepl stanzas at all until every RW pod
carries the entry** (`authIdentityReadyForStanzas`). Withholding is safe in both
directions — an upgrading cluster keeps the stanzas it already has, which name
the still-granted legacy identity and still work; a fresh cluster has none yet
and pays only a requeue.

The **read-only fleet is excluded from the gate on purpose**. Nothing ever binds
*to* an RO pod, so its entry is provisioning uniformity (amendment 2 above), not
anyone's precondition; including it would let one unreachable read replica
withhold the whole mesh's replication configuration. Its failures still request
a requeue, they just cannot gate.

What the gate does **not** cover, and cannot: an external peer. The operator has
no authority over a remote site's auth database and no way to observe it, so a
cross-site stanza is retry-only.

**4. The migration window is asymmetric, and only one direction was ever
protected.** The ADR's Consequences said steps 1-3 "leave the old identity
working, so a partially upgraded mesh keeps replicating". That is true for an
**old consumer against a new provider** — the grants are additive, so it holds.
It is *not* true in reverse: a stanza carries exactly one `binddn`, so a **new
consumer against an old provider** binds as an identity that does not exist
there and gets `err=49` until that site upgrades. This cannot be fixed in code;
the handle is `externalPeers[].bindDN`, which still wins verbatim, so an
operator mid-migration pins the cross-site stanza to
`cn=replication,<remote suffix>` and unpins it when the peer upgrades. The
in-cluster case has no such window: one operator writes both ends and decision 3
above orders them.

**5. Do not rotate the Secret during the migration window.** Found by running
the rotation, not by reasoning about it. `cn=replication,<suffix>` is still
written create-only — deliberately, because converging it is exactly the
shared-state write ADR-026 R2 forbids — so a rotation updates the node-local
projection and leaves the legacy entry holding the **old** password. Measured:
after rotating, the legacy bind failed with `err=49` while the node-local bind
succeeded and the mesh replicated normally. Already-upgraded consumers are
unaffected; a not-yet-upgraded one is locked out until the legacy entry is
repaired by hand. So rotation belongs to a mesh that has finished step 3
everywhere — which is also when the capability is actually wanted. Recorded on
ADR-008 as well, since that is where the credential model lives.

### Verified live, 2026-09-15 (single-site: 3 RW + 1 RO, two databases)

- **All 18 syncrepl stanzas** — 12 on the RW pods, 6 on the RO pod, across both
  databases — name `cn=repl-<db>,cn=slaptain-auth`; none names the
  replicated-tree identity.
- **Grants and limits doubled on every pod**, on the data database and on the
  journal, with the node-local identity first and the legacy one retained.
- **Replication works**: a write on pod-0 appeared on both peers and on the
  read-only consumer, i.e. the new `binddn` really authenticates a syncrepl
  session, not merely a hand-run `ldapwhoami`.
- **`ReplicationConverged=True` / `CSNsMatch`** with the operator's monitoring
  binding as the node-local identity; `slctl inspect` 11 passed, 0 failed.
- **Rotation**: patching the Secret converged the projection on all four pods in
  **52 s**; the old password was then rejected with `err=49`; a write through
  the rotated mesh reached every pod. The legacy entry did *not* follow — see
  decision 5 above.
- **The gate fires**: with one RW pod deleted, the operator logged
  `syncrepl configuration withheld: the node-local replication identity is not
  yet on every read-write pod (ADR-027); will retry` on every pass, and the
  cluster returned to 11/11 green once the pod came back.

**Not validated here:** a multi-site mesh. Everything about the asymmetric
window in decision 4 is reasoned from the protocol, not measured — a stanza
takes one `binddn`, and a pre-ADR-027 provider has no such entry. That run is
the mesh session's.

**Status is therefore Accepted** for what a single site can show: the placement,
the convergence, the cutover and the rotation are all demonstrated. The
mixed-version mesh behaviour is the one claim still resting on reasoning.

### Follow-on found by running the rotation (2026-09-15)

Rotation was implemented correctly and **never fired**. Changing the Secret
produced no reconcile at all: the SlapdDatabase controller watches SlapdDatabase
and SlapdCluster and nothing else, and its healthy path returned a bare
`ctrl.Result{}`. Measured: last reconcile 12:34:45, Secret rewritten ~12:38, and
at 12:40:03 the projection still held the previous password with the phase
reading `Running`.

ADR-002's 2026-08-26 amendment already named the shape ("its only periodic
trigger is incidental… a non-replicated cluster has no periodic resync at all").
This ADR promotes it from latent to load-bearing, because decision 6 makes the
Secret the single source of truth and "converged on every reconcile" is worth
nothing when no reconcile is scheduled. The convergence code was right; it was
never called.

Fixed with a **5-minute resync floor** on the healthy SlapdDatabase path.
Unhealthy keeps its 10s retry, and anything that changes a watched object still
reconciles immediately — the floor only catches changes that produce no event.
A Secret watch was the alternative, and the floor was preferred for simplicity
rather than because a watch is unworkable. The objection as first written — that
it caches every Secret in every watched namespace to observe one key per
database — is true only of a *naive* watch; a label- or field-scoped cache
avoids it, at the cost of a selector the operator must then own and keep
correct on every Secret it cares about. Against that, the floor is four lines
and one LDAP sweep per database per five minutes. Worth revisiting if the
five-minute worst case ever becomes the thing standing between an operator and
a credential rotation.

Verified on the same cluster: idle reconciles at 12:46:13, 12:51:13, 12:56:13 —
the floor on the dot — and a Secret rotated from a verifiably quiescent operator
(no reconcile for 90 s, nothing else touched) reached all four pods 21 s later,
on the pending tick. The floor is therefore the worst case a rotation can take,
which is what `authConvergenceBudget` in the e2e is sized against.

### The gate's first real cost, and what it exposed (2026-09-15, mesh validation)

The first mesh run of the cutover was 86 passed / 2 failed, with the cutover
itself green throughout: every stanza on the node-local identity across three
sites, all six peer links `Synced`, all three sites `CSNsMatch`, additivity
confirmed on the wire. Both failures were the ordering gate firing on clusters
that could never satisfy it.

Not a flaw in the gate. `reconcilePodInfrastructure` short-circuited on the
first failing step, so on a cluster with `spec.ldap.tls.enabled=false` — where
slapd rejects `olcTLSProtocolMin` with err=53 forever — `ensureAuthDB` never ran
at all, and the auth database this ADR depends on simply did not exist. The gate
then did exactly what it is for: it refused to point stanzas at an identity no
provider carried, and it refused for the life of the cluster.

That short-circuit predates this ADR and was harmless throughout milestone 1,
which is the point worth recording: **milestone 1's additive posture hid it.**
While the auth database was unused, a path that silently skipped creating it cost
nothing and produced no signal. The cutover converted a dormant gap into a
permanent replication outage, on exactly the clusters (TLS-less throwaway
fixtures) that nothing else in the suite exercises.

The generalisable rule, now implemented as `runConvergenceSteps`: once anything
becomes a precondition, every path that can silently skip it is a deadlock, and
"best-effort, will retry" does not save a step that is never *reached*.
Independent convergence steps run independently and report independently. Full
mechanism and the wrong-hypothesis-first debugging path in
`docs/reconcile-loop-fixes.md` (2026-09-15).

Verified: the scale-up spec, which timed out at 300 s before the fix, passes in
34 s after it.

## Amendment (2026-12-01): step 4 — the legacy identity is retired

Migration step 4 landed. The operator no longer creates `cn=replication,<suffix>`
(the create-only `ensureReplicationUser` step is deleted) and no longer grants it
anything: the data database's rule is `to * by dn.exact="cn=repl-<db>,cn=slaptain-auth"
read by * break`, the journal's ends `by * none`, and each carries one `olcLimits`
exemption. The doubled clause of the 2026-09-15 amendment was built so that this
would be a deletion in one place, and it was. On an upgraded pod the stored
two-clause rule and the stored second limits value converge away through the
ordinary compare-and-replace; a unit case pins the limits half.

**Why now, and not after a mixed-version mesh measurement.** The grant was a
credential that rotation could not revoke. The entry is create-only, so its
password stayed whatever it was created with: after a leak and a rotation, the
leaked value still bound as `cn=replication,<suffix>` and still read the whole
tree and its journal. That was the BACKLOG item "rotation ≠ revocation", and
step 4 is its only fix that does not converge state in the replicated tree.

**What was left behind, deliberately.** The entry itself. Deleting it is a write
into replicated data the operator does not own (ADR-026 R2). Ungranted, it reads
nothing from the journal, which is `by * none` for every identity not named; on
the data tree it gets what the user's own `spec.acls` give any authenticated
identity, and nothing more. `docs/UPGRADING.md` documents deleting it by hand.

**Three things went with it, each of which existed only for the legacy entry:**

- **The CSN-monitoring fallback** (ADR-008, 2026-09-15 amendment). Own pods are
  read as the node-local identity only. An external peer is read as exactly the
  identity this cluster's stanza for it presents (`peerCSNIdentity`, delegating
  to `externalBindIdentity`), so `bindDN` and `bindPasswordSecretName` now apply
  to monitoring too. Before, the monitor guessed the legacy DN with the LOCAL
  password, which read a foreign source (ADR-011) only when the two passwords
  happened to agree.
- **`slctl --as replication`**, which still bound as the legacy DN.
- **The restore preflight's replication-password check** (ADR-014 amendment of
  this date). It verified the target's Secret against a hash of the legacy entry
  stamped onto the backup object, because a restored pod used to replicate as
  restored data. Since the cutover it replicates as the node-local identity,
  converged from the target's Secret.

**The precondition is the one the cutover amendment named.** A peer still on a
pre-cutover operator (v0.1.0 or earlier) binds as the legacy DN, and against a
step-4 provider that bind succeeds and then reads nothing, so its replication
stops quietly. Equally, an `externalPeers[].bindDN` pinned to a slaptain peer's
legacy DN during the migration window now does the same. Both are stated as
upgrade preconditions in `docs/UPGRADING.md`; the operator does not detect them,
because it cannot observe which version a remote site runs.

**Test discipline.** The unit assertions were written against the new behaviour
behind the new signatures while the legacy content was still emitted, and went
red on exactly that content (eight assertions, plus `slctl`'s bind resolution and
the backup Job's dump) before the implementation. The raw-write allow-list guard
caught the deleted write independently. The e2e side asserts the grant set on
the data and journal databases, and a new spec plants a pre-step-4 entry the way
an upgraded cluster holds one and requires that it binds and reads nothing from
the journal. The e2e-migration fixture now seeds its own `cn=replication` on the
fake legacy source, which is where a real legacy source keeps it. Mesh-validated
2026-12-01 on three sites with `E2E_BACKUP`, `E2E_SCALE`, `E2E_SCALEUP` and
`E2E_RESILIENCE` set: 122/1. The one failure is the orphaned mkdir Job of a
scaled-away pod (`docs/BACKLOG.md`), which predates this work and sits in code
it does not touch. The migration scenario (`e2e-migration.sh`) passed 7/7 on
2026-12-02, after its fixture was brought up to date.
