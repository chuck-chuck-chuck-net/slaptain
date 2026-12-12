# ADR-056: The journal is the session log, set at pod start; the startup-only class is retired

**Status:** Proposed
**Date:** 2026-12-10
**Supersedes:** ADR-034
**Amends:** ADR-022, ADR-024 (amendment of 2026-09-13)

## Context

A syncprov session log lets a provider answer a reconnecting consumer by
replaying recent writes instead of walking the whole database in a present
phase (ADR-022). slapd offers two: an in-memory log (`olcSpSessionlog`), lost at
every restart, and the database's own change journal
(`olcSpSessionlogSource`), which is already written for delta-syncrepl and
survives a restart. slaptain's position is that a delta-syncrepl database takes
its session log from its journal. It costs no write the journal does not
already make, it is the configuration slapd's own test of the directive is
built around (`tests/scripts/test078-persistent-sessionlog`), and it removes the
present phase that follows every restart. This is a position, not a
measurement: the cost of the present phase at production scale is unmeasured
(ADR-038).

**slapd cannot change the source on a running server.** In syncprov's config
handler (`sp_cf_gen`, `case SP_LOGDB`), the online branch frees the normalised
DN and then stores the freed buffer (`syncprov.c:3963/3965` in 2.7.2). One live
set, by modify or by an LDAP Add of an overlay entry carrying the attribute,
leaves a dangling pointer, and the next touch fails: a delete or replace is a
double free, a clean shutdown is a double free in `syncprov_db_destroy`, and a
refresh with an older cookie reads freed memory and aborts slapd. Measured under
AddressSanitizer on pristine 2.6.10, 2.6.16 and 2.7.2 (50 of 50 under write
load); the handler is byte-identical in all three, and 2.7.2's `syncprov.c`
matches master as of 2026-12-09. The startup path, reading `slapd.d`, is not
affected. A two-line fix exists and was measured clean, with the feature
working live afterwards; it is reported upstream and not carried here (ADR-052).

ADR-034 built a class of configuration around that defect. The init container
converged a table of attributes offline at every pod start, the operator
rendered the table into a ConfigMap, a guard refused those attributes on the
wire, and `StartupConfigConverged` reported pods still waiting for a restart.
Its two members:

- **`olcSpSessionlogSource`**, behind the field
  `SlapdDatabase.spec.replication.syncprovSessionlogSource`. Because the field
  allowed `InMemory` and `Accesslog`, the class also had to move a database
  between them without leaving it with no session log or two: a handover in
  each direction, an in-memory stand-in at overlay creation, and a four-cell
  decision table in the operator. A mesh e2e cycle on 2026-12-09 found the
  reverse handover dropping one log and relying on a later live write for the
  other, and the decision table then keeping the database with **no** session
  log until a restart. Every part of that apparatus exists only because the
  value can change.
- **`olcWriteTimeout`**, behind `SlapdCluster.spec.tuning.writeTimeout`, placed
  there because "a live modify hangs slapd 2.7" (ADR-024 amendment of
  2026-09-13). **Re-measured 2026-12-10, it does not.** 411 live modifies of
  `olcWriteTimeout` and 277 of `olcIdleTimeout` on 2.7.1, 2.7.2 and 2.6.16, idle
  and under write load with a live consumer: 0 hangs, latency identical to
  control attributes. A live-set value is in force on new and existing
  connections (a stuck reader closed after 5.007 s at `olcWriteTimeout: 5`).
  What hangs is slapd's pause freeze: every `cn=config` modify waits for running
  operations, and a thread blocked on a consumer that stopped reading holds it,
  whatever attribute is written. With the `timeout=300` syncrepl stanzas that
  were present on 2026-09-13 (removed the same evening), a control attribute
  reproduces all three recorded symptoms: the modify's CSN queued and never
  graduating, no answer to a rootDSE read, `SIGTERM` waiting for operations.
  Strongly indicated, not proven: the clusters of that day no longer exist.

So the class has one real member, and that member is a slapd defect. Under
ADR-052, slaptain operates unmodified slapd the way a well-run deployment
would. An administrator who knows the live write crashes slapd sets the source
offline and restarts. That is a configuration step, not a mechanism, and it
needs none of the apparatus above as long as the value never changes.

## Options considered

| Option | Why not |
|---|---|
| Keep ADR-034 and fix the handover | Repairs one of several moving parts that exist only to change a value slapd cannot change live. The next defect would be in the same apparatus. |
| In-memory session log only, no startup path | Loses the log at every restart, the case the session log exists for. Every cluster carries the journal source today (the default since 2026-10-23), so all of them would migrate back. And it gives up the configuration slaptain considers right, for operator code that is only slightly smaller. |
| Remove `syncprovSessionlogSource` and `syncprovSessionlog` from the API | A stored explicit value is pruned without a word, which drops a user's declaration (ADR-024 R4). And when slapd is fixed, both come back: two API changes instead of a widened rule. |
| Carry the fix as a slaptain patch and converge the source live on that flavour | A patched binary is experimental (ADR-052), the default image is pure, and the operator would branch on what the running binary can do (ADR-040 decision 6). It closes nothing a restart does not close, and the upstream fix closes it for everyone. |
| Give a database added to a running pod an in-memory log until the next start | Brings back the stand-in and the swap, the state this decision removes. Worse, it delays a restart that is required anyway for an unknown time, and in the meantime the pod behaves differently in a way nobody can see: "the database ran on the in-memory log for months" would be the first line of a future root-cause analysis. The difference is hidden behaviour, not a performance trade. |
| Restart a pod as soon as one of its databases qualifies, and accept several restarts while a pod's databases arrive one by one | The number of restarts per pod becomes the number of databases, unbounded, and each restart is a topology event at every peer (ADR-016). A pod rebuilt after losing its volumes was restarted twice inside its recovery window. Waiting until every declared database exists costs nothing but the wait. |
| Leave the restart to a runbook (`kubectl rollout restart` after adding a database) | Nobody does it. A step that only a careful reader of the upgrade notes performs leaves most clusters, every new one included, without a session log, and nothing reports it. |

## Decision

1. **Every delta-syncrepl data database takes its session log from its own
   journal, and nothing else.** No option chooses another.

2. **The init container sets it at every pod start, derived from the pod's own
   configuration.** For each data database carrying an accesslog overlay, the
   init container reads the journal's suffix from that overlay's
   `olcAccessLogDB`. The database is already correct when its syncprov overlay
   carries exactly one `olcSpSessionlogSource`, naming that suffix (compared
   as a normalised DN), and **no** `olcSpSessionlog` beside it: the pair is
   the property, so a correct source with an in-memory log beside it is
   corrected too. Otherwise the init container sets the source and removes an
   `olcSpSessionlog` from the same entry, in one offline `slapmodify` record
   (the swap ADR-034's amendment of 2026-10-15 measured). It reads no
   ConfigMap and no CR. A database without a journal (`deltaSync: false`) gets
   no session log.

   It refuses on doubt: a data database with more than one accesslog overlay,
   an accesslog overlay without `olcAccessLogDB`, a journal suffix that no
   configured database serves, or a data database without exactly one
   syncprov overlay is logged and left as it is, and the pod starts. A write
   it made that does not read back fails the init container, as ADR-034's
   converger did.

3. **The operator writes neither attribute** on a delta-syncrepl database, and
   creates its syncprov overlay without either. On a database without a journal
   it writes neither.

4. **`syncprovSessionlogSource` and `syncprovSessionlog` stay in the API,
   restricted.** CEL admits `syncprovSessionlogSource` unset or `Accesslog`, and
   `syncprovSessionlog` unset only, each with a message saying the other values
   return when slapd can change the session log on a running server (this ADR).
   The doc comments say the same. The rules sit on the fields, not on the
   spec struct, so CRD validation ratcheting judges each field alone: an
   update that leaves a stored refused value unchanged passes. The enum keeps
   `InMemory`, so a stored value still decodes. A stored object that already carries a value
   now refused is reported on the SlapdDatabase's existing
   `TunablesConverged` condition, reason `SessionlogSourceUnavailable`, naming
   the field and value; the database gets the journal regardless, because the init
   container does not read the CR.

5. **`olcWriteTimeout` is converged live**, like any operator-managed tunable
   (ADR-024 R1). `spec.tuning.writeTimeout` keeps its grammar and its absence of
   a default; a change takes effect without a restart, on read-write and
   read-only pods alike. Unset converges to the attribute's absence; a lone
   `0` (what `slaptest` writes into a bootstrapped configuration) is the same
   state and is left alone. A value that got past admission but cannot be
   written is logged and the pod is not written, as for the other global
   tunables; ADR-034's `WriteTimeoutNotUsable` reason goes with its condition.
   A change that arrives
   while a writer is already blocked waits behind it, as every `cn=config`
   change does (ADR-052).

6. **The startup-only class is retired.** Removed: the `<cluster>-startup-config`
   ConfigMap and its rendering, the table-driven converger, the guard that
   refuses these attributes on the wire, `StartupConfigConverged` on SlapdCluster
   and SlapdDatabase, `planSessionlog` and the stand-in at overlay creation.
   ADR-034 is superseded. The operator deletes a leftover
   `<cluster>-startup-config` only when that SlapdCluster controls it, and
   both controllers remove a stale `StartupConfigConverged` from status
   (status is applied from the object in memory, so a condition nobody sets
   would otherwise stay).

7. **The way back is named.** When an OpenLDAP release that slaptain's default
   image is built from sets `olcSpSessionlogSource` live without fault, the
   source becomes an ordinary converged attribute, created with the overlay;
   decisions 2 and 8 go; the CEL rules widen to `InMemory` and to sizes again;
   and both values are live-converged with no handover. That is a new decision
   against new evidence, not a reversal of this one.

8. **The operator restarts a read-write pod whose database postdates its init
   container.** The operator creates every data database on a running pod,
   which is every database of a new cluster, so the init container has not
   seen it, and slapd cannot take the source live. The SlapdCluster controller,
   which owns the pods, reads each read-write pod's journal-backed databases
   on the connection its tunables pass already holds. A pod qualifies when a
   database's syncprov overlay does not carry `olcSpSessionlogSource` naming
   its journal **and** that overlay was created (`createTimestamp`) after the
   pod's init container finished, **and** every journal-backed SlapdDatabase
   of the cluster is already in the pod's `cn=config` (the list the controller
   publishes as `<name>-database-dirs`, read in the same pass). The last part
   makes a pod born without its databases (a new cluster, a PVC-loss rebuild,
   a restore) restart once, after the last of them exists, rather than once
   per database as they arrive; while one is missing the pod is named as
   waiting for it, and a database that is never created leaves it waiting and
   named. The time half keeps a restart from
   repeating when it cannot help: an overlay the init container saw and left
   without a source was refused on doubt, or the init image predates this ADR.
   Databases the init container would refuse are not read as qualifying at
   all. Read-only pods never qualify; they carry no journal.

   The operator **deletes** the pod; the StatefulSet recreates it on the same
   volumes and the init container sets the source. No pod-template change and
   no rollout trigger: ADR-013's zero-trigger rule stays true for the
   template. **One pod at a time**, and only while every declared read-write
   pod exists, is Ready and is not terminating, no restore is in progress and
   the StatefulSet is not rolling out a revision (whose own controller deletes
   pods); otherwise a later pass decides again. **A pod that carries an
   ADR-036 authorship hold on any database** is skipped and named as waiting
   for the release; it restarts after it. The hold is read two ways: a
   SlapdDatabase's `status.authorshipHolds`, and `olcReadOnly: TRUE` on the
   database in the pod's own `cn=config`, read by the search that already
   reads the overlays. ADR-036 makes `olcReadOnly` the hold itself, and the
   status lags it: measured, a rebuilt pod was restarted while one of its
   databases was still held and its status did not list it yet. That
   term is a courtesy, not a safety guard: a held pod is still refilling from
   its peers, and a restart then costs it that refill. Readiness alone is not
   enough for that, as first written here ("the pod keeps its volumes"): a
   rebuilt pod's volumes are still being filled. Restarting one mid-refill
   exposed a defect that belongs to ADR-036, not to this decision: slapd's
   syncprov generates an own-serverID `contextCSN` at startup when the suffix
   exists and none is stored (`syncprov_db_open`, `syncprov.c:4115-4146` in
   2.7.2), so the pod's own value comes back ahead of its peers and of its own
   content, and the hold is released on it. Measured on a three-pod cluster: a rebuilt pod
   restarted at 23:44:14Z read `contextCSN` 23:44:17Z for its own serverID
   (its peers 23:43:39Z), was released three seconds later, and stayed
   without one entry its peers held. The defect reproduces on plain slapd
   with no operator; ADR-036 fixes it. Each restart is logged
   with the pod and the reason, and the pods still waiting are named on the
   SlapdCluster's `Ready` condition. A pod the time half excludes, a database
   without the source whose overlay predates the pod's init container, is
   named there too, with its own text: it lacks the source, its init container
   did not set it (a pinned pre-ADR-056 image, or a refusal on doubt), and it
   is not restarted. Nothing is stored; every pass derives it.

   **It collides with two rules, decided here on the merits (ADR-035).**
   ADR-034 R3, which this ADR had kept, says the operator never restarts a
   provider; and ADR-013, as ADR-035 clarified it, forbids rolling a fleet
   because a database was added. Both exist to keep a provider restart, a
   topology event at every peer (ADR-016), from happening behind a user's
   back as a side effect. Here the restart is the only way the configuration
   the user declared reaches the pod, the alternatives are a hidden
   behaviour difference or a step nobody performs, and adding a database is
   rare. So: the restart, one pod at a time, gated on a Ready fleet, and gone
   again with the way back (decision 7). ADR-013 and ADR-035 carry a pointer
   to this decision.

## Consequences

- **What a restart costs, and how many.** A read-write pod born without its
  databases (every pod of a new cluster, a pod rebuilt after losing its
  volumes, a restored cluster) restarts **once**, after all of them exist.
  **Adding a database to a running cluster restarts each read-write pod
  once**, one at a time. **Enabling replication on a running cluster** does the
  same, by the same mechanism: each journal is added on the running pod, so
  every read-write pod restarts once, the existing ones once the new ones are
  up. Nothing else restarts a pod for this. The first
  implementation restarted a pod once per database as each arrived: five
  restarts for three pods at a two-database bring-up, and two restarts of a
  rebuilt pod inside the recovery window, which the PVC-loss e2e caught.
  Measured before decision 8 on a three-pod cluster: a database
  the operator created had its syncprov overlay with neither attribute on
  every pod, and a pod carried the source after its next start. On a mesh,
  each site does it independently, through its own operator. Peers see each
  restart as a topology event: on `pod-routed`, a pod's address changes and
  peers rediscover it in 130–268 s (ADR-016). Removing a database restarts
  nothing.
- **A pod under an authorship hold restarts after the release.** Skipping it
  saves a refill; it is not what makes the restart safe. ADR-036 owns the
  interrupted-refill defect (a held pod restarted mid-refill is released on a
  generated `contextCSN`), which this decision's restarts made frequent but
  did not cause.
- **A pod that cannot take the source is not restarted again.** An init
  container that refuses (decision 2) or predates this ADR leaves the overlay
  without a source; its creation time is then before the init container's, so
  the pod no longer qualifies. It is named on the `Ready` condition as not
  restarted, and the init container's log says why.
- **Upgrade.** Clusters already carry the source on disk; nothing moves. The
  `<cluster>-startup-config` ConfigMap is left behind by the old operator and
  removed by the new one. `StartupConfigConverged` disappears from both kinds.
  An explicit `InMemory` or `syncprovSessionlog` value is reported, not applied.
  CRD validation ratcheting (on by default since Kubernetes 1.30) lets an update
  that leaves such a field unchanged pass; without it every update of that
  object is refused, the operator's own finalizer write included. So the
  `UPGRADING.md` entry tells users to clear those fields first. The new pod
  template drops the ConfigMap's volume, so the operator upgrade rolls each
  cluster once (ADR-035); measured on a 3+1 cluster, one revision per
  StatefulSet, after which every read-write pod carried the source and no
  in-memory log. That roll is the restart decision 8 would otherwise make: the
  overlays then predate the new init container, so no pod qualifies and
  nothing more happens.
- **Two states the upgrade leaves alone.** A cluster that pins
  pre-ADR-056 data-plane images (`spec.images`) rolls on the operator upgrade
  with the old init image, which finds no table and changes nothing: it keeps
  ADR-034's in-memory stand-in and gets no source until its images move,
  which is a second roll. And an existing `deltaSync: false` database keeps
  the `olcSpSessionlog` an older operator wrote; that log is live and
  harmless, and nothing touches it.
- **The e2e changes.** The startup-config specs, which flip between the two
  values and restart the fleet twice, are deleted. In their place: every RW pod
  carries the source and no in-memory log beside it once the restarts of
  decision 8 have run; adding a database restarts each read-write pod exactly
  once, one at a time, and no read-only pod; the PVC-loss and bootstrapFrom
  restore specs re-dial per check, so the one restart of the rebuilt pod
  does not read as a failed recovery; a refused value is rejected at
  admission; `writeTimeout` changes live and reads back on every pod without a
  restart.
- **ADR-024's amendment of 2026-09-13 is corrected:** `olcWriteTimeout` and
  `olcIdleTimeout` do not hang slapd when written live. `olcIdleTimeout` stays
  without a field until somebody needs it.
- **What does not change:** ADR-022's rule that no accesslog database carries a
  session log; the journals and their purge; the init container's other steps;
  everything on the replication path.

## Related

- ADR-022: the session log and where it belongs; its in-memory default is
  replaced by the journal for delta-syncrepl databases.
- ADR-013, ADR-035: the template-roll rule and its clarification, which
  decision 8 meets on the merits.
- ADR-016: what a pod restart costs a peer.
- ADR-023: where an operator-driven rolling restart of the whole fleet
  belongs; decision 8 restarts only pods that need it.
- ADR-024: placement classes; R1 now holds `olcWriteTimeout`, and the fourth
  class goes.
- ADR-034: superseded; its R3 (the operator does not restart providers)
  survived here until decision 8 took the restart on the merits.
- ADR-035: why an API restriction before 1.0 is taken on the merits.
- ADR-038: delta-syncrepl, and the unmeasured present-phase cost.
- ADR-039: the restricted values are not a tier, they are unavailable.
- ADR-040: decision 6, why no capability branch for a patched flavour.
- ADR-052: why a slapd defect is not slaptain's to work around.
