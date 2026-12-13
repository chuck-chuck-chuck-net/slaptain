# ADR-002: cn=config Is Node-Local; the Operator Manages It

**Status:** Accepted
**Date:** 2026-03-01

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **`cn=config` is node-local and the operator converges it per pod:** dial
  each pod by headless DNS, bind as `cn=admin,cn=config`, compare, modify only
  on a difference (ADR-001). An unreachable pod is retried on a later pass.
- **Desired state lives on `SlapdDatabase.spec.acls` and `SlapdSchema` CRs**
  (amendment 2026-04-19, ADR-004), not on the `SlapdCluster`.
- **Convergence is event-driven.** Neither controller requeues on success; the
  periodic resync is incidental, the 60 s `lastChecked` write on the
  `SlapdCluster` status. Filtering that watch stops convergence, and a cluster
  with `replication.enabled: false` has no periodic resync at all.
- **A `cn=config` write pauses slapd** until running operations finish, so a
  thread blocked writing to a consumer that no longer reads freezes the pod.
  slapd's `olcWriteTimeout` bounds that wait, offered as
  `spec.tuning.writeTimeout` with no default, converged live since ADR-056.
- **Rejected:** replicating `cn=config` (one pod becomes special); applying
  from a bootstrap Job (reaches one pod, runs once); `spec.configWriteGuard`
  (withdrawn 2026-12-06, in no release: only the operator's writes, missed
  partitions).
- **Status:** implemented. Write timeout measured on a three-site mesh, one
  site cut, one run per arm: 0 froze a pod 314 s, 60 s failed the write at
  60.05 s.
- **Open:** an explicit periodic resync, prerequisite for filtering the watch
  (`docs/BACKLOG.md`); a purge-stalled consumer, a slow client and other
  timeout values are unmeasured.
- **Related:** ADR-001, ADR-004, ADR-006, ADR-024, ADR-052, ADR-056.

## Context

OpenLDAP's runtime configuration database (`cn=config`) is stored on the local filesystem of
each pod in `/ldap-config`. Unlike the main data database, **cn=config is not replicated by
default** — each pod's configuration is entirely independent.

This creates a consistency problem in a multi-pod deployment. Any change to ACLs, schemas, or
overlays made on one pod (e.g. via `ldapmodify` against pod-0's `cn=config`) leaves every other
pod's `cn=config` unchanged. After a pod is replaced by Kubernetes, the new pod re-runs the
init container and starts with only the defaults from `slapd.conf`, losing any earlier
`ldapmodify` changes.

The original slapd-test bootstrap job worked around this by connecting to the ClusterIP Service
and issuing `ldapmodify` calls to apply ACLs. Because the ClusterIP load-balances across pods,
this could only guarantee that *one* pod (chosen at random) received the change. In a 3-replica
cluster this reliably left two pods with incorrect ACLs, causing intermittent `err=50`
(Insufficient Access) errors on anonymous searches.

## Options Considered

### A — Replicate cn=config

OpenLDAP supports replicating cn=config itself using `syncprov` on the `cn=config` database.
A designated "provider" pod pushes its cn=config to all "consumer" pods.

**Rejected because:**
- Requires designating one pod as the cn=config provider. This breaks the N-way multi-master
  symmetry: pod-0 becomes special again, which is exactly what we chose mirrormode to avoid.
- Consumer pods do not accept direct `ldapmodify` writes to `cn=config` while they are acting
  as consumers — all changes must go through the provider, or replication breaks.
- A cn=config provider pod becoming unavailable blocks all ACL and schema changes cluster-wide.
- Adds operational complexity (bootstrap order, provider designation, failover) that conflicts
  with the operator's goal of keeping all pods symmetric and self-healing.

### B — Apply ACLs from the slapd-test bootstrap Job (status quo)

The test job connects via ClusterIP and runs `ldapmodify` to replace ACLs.

**Rejected because:**
- ClusterIP load-balances randomly across pods; applying once reaches exactly one pod.
- Mixes concerns: a testing tool manages production `cn=config` state.
- Pod replacement (e.g. node failure, rollout) regenerates the pod from slapd.conf, erasing
  any `ldapmodify` changes. The test job is a one-shot Job; it does not re-run on pod restart.
- Cannot guarantee consistency across replicas.

### C — Per-Pod ACL Application from the Bootstrap Job

Extend the test job to connect to each pod individually via headless service DNS
(`slapd-0.slapd-headless`, etc.) and apply ACLs to every pod.

**Rejected because:**
- Still mixes concerns (test chart managing production state) and runs only once (not
  self-healing on pod replacement).
- The bootstrap job would need to know the replica count, headless service name, and config
  admin credentials — coupling test tooling to the operator's internal resource naming.

### D — Operator-Managed cn=config (chosen)

Declare desired ACL rules in `spec.ldap.acls` on the `SlapdCluster` CR. The operator applies
them to every pod's `cn=config` individually, using the headless service DNS
(`<name>-<ordinal>.<name>-headless.<ns>.svc.cluster.local`) to address each pod directly.

**Accepted because:**
- The operator knows the replica count, headless service name, and config admin credentials.
  It is the only component that can reliably reach *all* pods with the correct credentials.
- Self-healing: on every reconcile loop, the operator checks whether each pod's `olcAccess`
  values match the desired rules and patches them if not. Pod replacement or init-container
  re-run is automatically corrected on the next reconcile (≤10 seconds later).
- Single source of truth: ACL rules live in the CR spec alongside all other configuration.
  `kubectl describe slapdcluster slapd` shows the intended ACLs; diff against a pod's live
  cn=config is the authoritative view of drift.
- No new concepts needed: the operator already uses go-ldap to connect to slapd for bootstrap.
  The `reconcileACLs` step reuses the same dial/bind/modify pattern.
- Consistent with the Kubernetes operator model: declare desired state in a CR, controller
  continuously reconciles actual state toward it.

## Decision

Implement `spec.ldap.acls` as an ordered list of slapd.conf `access to ...` rules (without
the `{N}` ordinal prefix). The operator applies them atomically via a single `Modify` with
`Replace: olcAccess` on the data database's `cn=config` entry.

**Idempotency:** Before issuing a modify, the operator reads the current `olcAccess` values and
strips the `{N}` prefix that slapd adds internally. If the stripped values match the desired
rules in order, no modify is issued.

**Failure handling:** A pod that is not yet ready (init container still running, TCP not
accepting) causes the `reconcileACLs` call to log a warning and continue. The ACL will be
applied on the next reconcile once the pod is reachable. This prevents a single unhealthy pod
from blocking the reconcile loop.

**When `spec.ldap.acls` is empty (the default):** The operator does not touch `cn=config`. The
default ACLs from the init container's `slapd.conf` template remain in effect:
```
access to attrs=userPassword
  by self write
  by anonymous auth
  by * none

access to *
  by dn.exact="cn=replication,<domain>" read
  by * read
```

## Implementation

Added in `operator/api/v1alpha1/slapdcluster_types.go`:
```go
// ACLs is the list of OpenLDAP ACL rules (olcAccess entries) to apply to the
// data database on every pod. Rules are in standard slapd.conf "access to ..."
// format, without the {N} index prefix.
// +optional
ACLs []string `json:"acls,omitempty"`
```

Reconcile step 7 in `operator/internal/controller/slapdcluster_controller.go`:
- `reconcileACLs` — iterates over pod ordinals 0..replicas-1, dials each pod via headless DNS,
  binds as `cn=admin,cn=config` using `<name>-config-password` / `root-password`, finds the
  data DB entry via `(olcSuffix=<domain>)` search, compares current `olcAccess` values, and
  replaces if different.

## Consequences

- The slapd-test bootstrap chart no longer manages cn=config ACLs. The `readpwAclJson` value
  and the corresponding configmap key have been removed from `charts/slapd-test`.
- The config admin password (`<name>-config-password`) is now actively used from the first
  deployment (Phase 2), not deferred to Phase 3.
- Schema extensions (`spec.ldap.schemas`) require the same treatment: the operator must apply
  custom schemas to each pod's `cn=config` individually. This is tracked as a Phase 3 backlog
  item; in the interim, the slapd-test chart's `customSchemaJson` path continues to apply
  schemas to one pod (limited to single-pod or same-pod scenarios only).
- Any developer adding a reconcile step that modifies `cn=config` must read ADR-001 (double
  reconciliation is harmless) and implement idempotency as described here.

## Amendment (2026-04-19): Desired State Relocates to SlapdDatabase and SlapdSchema

The core decision (cn=config is node-local; the operator manages it per-pod via headless DNS)
is unchanged. What changes with ADR-004 is **where** the desired state is declared:

| Before (single CRD) | After (multi-resource) |
|---|---|
| `SlapdCluster.spec.ldap.acls` | `SlapdDatabase.spec.acls` (per-database) |
| `SlapdCluster.spec.ldap.schemas` | `SlapdSchema` CR (separate resource) |

The per-pod application pattern remains identical: each controller connects to each pod
individually via headless DNS, binds as `cn=admin,cn=config`, and applies the desired state.
The only difference is that the desired state comes from multiple CRs instead of one.

The `SlapdDatabase` controller applies ACLs to the specific `olcDatabase` entry matching its
suffix (found via `findDataDBDN()`). The `SlapdSchema` controller applies schemas to
`cn=schema,cn=config`. Both follow the idempotency pattern established in this ADR.

See ADR-004 for the full architecture and ADR-006 for schema-specific lifecycle semantics.

## Amendment (2026-08-26): per-pod convergence is event-driven, and its only periodic trigger is incidental

Discovered while attempting an unrelated optimisation, which it broke. Recording it
because it is load-bearing, undesigned, and invisible.

The per-pod `cn=config` convergence this ADR establishes is driven **entirely by
controller events**. The `SlapdDatabase` and `SlapdSchema` controllers return
`ctrl.Result{}` with **no requeue** on their success paths, so neither re-examines a
pod's `cn=config` on any schedule of its own. Nothing periodically asks "does this
pod still match desired state?"

What has been supplying that resync is an accident. `checkPeerCSNConvergence` stamps
`status.externalPeerStatuses[].lastChecked` on every pass, so the `SlapdCluster`
status changes every `csnCheckInterval` (60 s); the `SlapdDatabase` controller
watches `SlapdCluster` with no predicate, so that write re-reconciles every database
in the namespace, against every pod. **The re-convergence of hand edits, drift, a
legacy shared accesslog (ADR-019 R8) and re-applied ACLs all depend on a timestamp
written for an unrelated purpose.**

*(Amended 2026-09-14: ADR-019 R8 is withdrawn, so the legacy-accesslog example is
gone from that list. The finding is unchanged — the reverted `5dd5e3f` failed four
specs, only one of which was the R8 migration — and the watch filter stays
blocked on the same prerequisite.)*

Two consequences:

1. **It is a landmine for optimisation.** That churn reads as pure waste when
   profiling — every database dialling every pod every 60 s with nothing to do — and
   filtering it is the obvious fix. Filtering it stops convergence. This was
   attempted: a watch predicate keyed on exactly the fields the controller reads
   (verified complete: `status.phase`, `status.externalPeerStatuses[].{name,
   discoveredAddresses}`, `status.replicationNetworkIPs`) failed four e2e specs —
   the (since-withdrawn) ADR-019 R8 migration never converged and ACL enforcement
   drifted. The
   enumeration of *reads* was correct and complete; the load-bearing question was
   *what wakes this controller at all*. Reverted in `5dd5e3f`.
2. **A cluster with `replication.enabled: false` gets no periodic resync at all.**
   The `SlapdCluster` controller only requeues periodically when replication is
   enabled; otherwise it returns with no requeue. So on a standalone cluster, per-pod
   `cn=config` drift is corrected only when some other event happens to fire. No
   e2e covers this, and the behaviour is nobody's stated intent.

The fix, when someone takes it, is to make the resync **explicit**: give the
`SlapdDatabase` and `SlapdSchema` controllers their own periodic requeue, sized for
drift correction rather than inherited from CSN monitoring. That is a prerequisite
for filtering the watch, not an alternative to it. Tracked in `docs/BACKLOG.md`.

## Related

- ADR-001: Double reconciliation runs are harmless — explains why concurrent/repeated
  `reconcileACLs` calls are safe.
- ADR-004: Multi-resource CRD architecture — relocates ACLs and schemas to dedicated CRDs.
- ADR-006: Schema lifecycle — additive-only model for schema management.
- `docs/ONBOARDING.md` — see "ACLs" section and "The Operator Model" section for the
  user-facing explanation.

## Amendment (2026-12-05): an experimental guard holds a pod's writes while one of its writers is stuck

Every `cn=config` write the operator makes pauses that pod's slapd until all
running operations have finished (`slap_pause_server`). A thread sending
changes to a consumer that vanished without its connection closing waits for
the socket with no limit, and the pause waits for it: the pod answers nothing
until TCP gives up, 13 to 30 minutes later. Caught live on a mesh on
2026-12-04, thread by thread; the trigger was a stanza rewrite after a
replication-password rotation. This is slapd's behaviour, and under ADR-052
it is documented, not owned; what follows is an opt-in mitigation.

With `SlapdCluster.spec.configWriteGuard.enabled`, every per-pod pass that
writes `cn=config` (the database pass, the stanza rewrite, a database's
removal, the schema pass, the cluster tunables) first reads that pod's
`cn=Connections,cn=Monitor` on the connection it already holds. If a
connection bound as a node-local replication identity
(`cn=repl-<db>,cn=slaptain-auth`) shows `w` in `monitorConnectionMask` and its
peer address belongs to no current pod of the cluster, no replication-network
IP and no discovered or declared external provider, the pass writes nothing on
that pod and is retried like any other skipped pod. `ConfigWritesHeld` on the
SlapdDatabase names the pod and the address.

Why the address and not the `w` alone, measured on the lab: during a 20 MB
write burst the provider's connections to two live remote sites showed `w`
for minutes, as did a consumer held still with gdb. A pause waits only for the
one change being sent, because syncprov sends one change at a time and frees
its thread (`syncprov_qplay`), so a live but slower peer costs a pause seconds,
while a dead one costs the TCP timeout. The per-connection counters
(`monitorConnectionWrite`, `monitorConnectionOpsDeferWritewait`) stayed at 0
for held and draining connections alike, so they cannot tell the two apart;
whether the address still belongs to a peer can, and needs no number.

Limits, stated: a peer that still exists but cannot be reached (a partition)
keeps a live address and is not caught; a peer that is purging its accesslog
holds a pause for the purge's duration and is not caught either (ADR-037's
phase grid could, on the patched path). The guard fails open: a `cn=Monitor`
or pod list it cannot read never holds a write.

Validated 2026-12-05 by `tests/e2e/config_write_guard_test.go` on the
three-site lab: the spec builds the dead connection on purpose (slapd-1 cut
off, a 20 MB write, slapd-2 deleted behind the cut) and proves it before the
trigger, a size limit unique to the run. Red on an operator without the guard:
slapd-1 stopped answering 18 s after the write. Green with it: slapd-1 kept
answering for the whole three minutes, the guard held its writes on every pass
while the dead connection lasted, and the other pods took the write at once.

Two consequences of holding the whole per-pod pass rather than single
modifies: everything else that pass would do on the held pod waits too,
including ADR-036's evaluation and release; and the hold is logged on every
pass while it lasts.

## Amendment (2026-12-06): the guard is withdrawn; slapd's write timeout covers the cause

The amendment of 2026-12-05 stays above as written. The guard it describes is
removed: `spec.configWriteGuard`, the `ConfigWritesHeld` condition and the
check before each per-pod pass. It was in no release.

A freeze needs two things on one pod: a `cn=config` change, for which slapd
pauses until every running operation has finished, and a thread waiting to send
to a consumer that no longer reads, which waits without limit while
`olcWriteTimeout` is 0 (`slapd_wait_writer`, `daemon.c`). The change is the
trigger and the unbounded wait is the root. The guard avoided the trigger by
guessing at the root from `cn=Monitor`. Three reasons to drop it:

- **It covers only the operator's writes.** Any other `cn=config` change on
  that pod (an administrator's `ldapmodify`, another tool) meets the same
  blocked thread and freezes the pod.
- **Its criterion misses the common causes.** "Waiting to write to an address
  no current peer has" is false during a partition and false for a peer whose
  pod object still exists, and those are the cases in which a consumer stops
  reading. The 2026-12-05 text states the first limit; the second is the same
  limit for a peer inside the cluster.
- **slapd has a setting for the root.** With `olcWriteTimeout` set, the blocked
  write fails after that long and slapd closes the connection (`result.c`),
  whatever the cause and whoever makes the `cn=config` change. Under ADR-052 a
  flaw of slapd is fixed in slapd, by its configuration where a setting exists.

The setting is offered as `SlapdCluster.spec.tuning.writeTimeout`, startup-only
(ADR-034, amendment of the same date), with no default.

> Since ADR-056 (2026-12-10) `writeTimeout` converges live, with no restart: the
> live-modify hang was the pause freeze (ADR-024 amendment of 2026-12-10).

**Measured on a three-site mesh with a real cut of one site's links,
2026-12-06, one run per arm.**

- *Timeout 0.* A write to the cut-off site's consumer blocked after about
  125 kB. A `cn=config` modify on that pod then froze it for 314 s, until 15 s
  after the link returned. Every read-write pod at the two connected sites held
  a blocked thread for the whole cut; only the one that received a `cn=config`
  change froze. The operator itself wrote no `cn=config` during the partition:
  it withholds syncrepl stanzas while a peer is unresolved.
- *Timeout 60 s, in force from process start.* The blocked write failed
  60.05 s after it blocked. A `cn=config` change made 14.5 s into the block
  froze the pod for 45.5 s; one made after the timeout had fired paused it for
  3.9 s.
- Recovery after the link returned was the same in both arms: reconnect, delta
  replay, no stale cookie, no present phase. The consumers' own keepalive had
  dropped the connections in both arms, so this run does not isolate what it
  costs when slapd cuts a consumer that is alive.
- slapd logs no `writetimeout` text. The line is
  `send_search_entry: conn N  ber write failed.`
- Under a write burst, live consumers that were slower than the provider
  showed "waiting to write" in `cn=Monitor` for up to 57 s of consecutive
  samples, and were not cut at 60 s.

Not measured: a consumer stalled by its own accesslog purge, a slow ordinary
client, and any value other than 60 s.

**A freeze the operator triggered itself, and what it takes.** In the same
session, after a pod was replaced, a pod at another site kept half-open
sessions to the replaced pod's old addresses. A write blocked on one of them,
and the operator's own stanza rewrite for the new address froze that pod for
337 s. The guard was built for this case. The timeout should bound it as well,
since the blocked write is the same wait; that is reasoned, not measured.

A pod replacement alone does not produce it. Measured the same day with no
link cut: over ten replacements (graceful, forced, and slapd ended in place)
every session to the old address was gone from every peer within 0.5 s, 0 of
160 sockets remained, no write blocked and no pod froze. The half-open
sessions came from the cut: a session whose far end closed while the link was
down stays established at the near end, and once the far pod is replaced its
address answers nothing. So this freeze needs a peer that went away without
its close arriving (a cut, and by expectation a lost node, which was not run),
then that peer's replacement, then a write, then the rewrite.

**The rewrite has a bounded pause of its own.** Until its stanza is rewritten,
a cross-site consumer of the replaced pod keeps trying the old address, which
answers nothing, so each attempt lasts the stanza's `network-timeout` (10 s).
An `olcSyncRepl` modify that arrives during an attempt waits for it: 4 of 28
rewrites took 2.5 to 9.8 s in a quiet mesh, the others 2 to 95 ms. Under the
e2e suite, which replaces pods at one site many times over, 69 of 201 rewrites
at the other two sites took 2.1 to 10.0 s, 47 of them over 9 s; none exceeded
the 10 s. It is bounded by a value
the operator writes, well below the readiness probe's 60 s, and recorded in
`docs/BACKLOG.md`.

What remains true of the 2026-12-05 amendment: the description of the pause,
the observation that `w` in `monitorConnectionMask` does not separate a dead
peer from a slow one, and the `syncprov_qplay` reason why a live but slower
peer costs a pause only one change.

## Amendment 2026-12-13: corrections

- Decision, the default ACL "from the init container's `slapd.conf` template",
  `access to * by dn.exact="cn=replication,<domain>" read`: the init container writes no
  data-database ACL today (`images/openldap/init/bootstrap.sh` has none), and
  `cn=replication,<suffix>` was retired at ADR-027 step 4 (its 2026-12-01 amendment). The
  operator prepends `to * by dn.exact="cn=repl-<db>,cn=slaptain-auth" read by * break` to
  every replicated data database (`operator/internal/controller/replidentity.go:60-62`);
  the identity is node-local and converged from the database's Secret.
