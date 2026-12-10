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
| Give a database added to a running pod an in-memory log until the next start | Brings back the stand-in and the swap, the state this decision removes. The gap it closes costs performance on rare fallbacks, never data (Consequences). |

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
   decision 2 goes; the CEL rules widen to `InMemory` and to sizes again; and
   both values are live-converged with no handover. That is a new decision
   against new evidence, not a reversal of this one.

## Consequences

- **A database added to a running pod has no session log until that pod
  restarts.** Its overlay is created live, and the live path is the defect. What
  that costs: a delta-syncrepl consumer reads the journal and reaches the data
  database's session log only on fallback (a cookie older than the journal's
  retention, a stale-cookie refusal, a plain-syncrepl consumer). On such a
  fallback the provider runs a present phase, a walk of the database per
  reconnecting consumer, and takes the minCSN path that a session-log replay
  would have bypassed (ADR-022). It costs work, never data, and it ends at the
  pod's next restart: `kubectl rollout restart` per site at the next maintenance.
  An operator-driven rolling restart remains ADR-023's subject.
  Measured 2026-12-10 on a three-pod cluster: a database added live got its
  syncprov overlay with neither attribute on every pod; after one pod
  restarted, that pod carried the source and the others still had none.
- **A pod restart is how the source reaches a pod that lacks it**, and the
  operator still never restarts a provider (ADR-034 R3, which survives the ADR).
  Nothing reports the gap: the condition that did is removed, and the gap is
  bounded and harmless enough not to earn one.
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
  in-memory log.
- **Two states the upgrade leaves alone.** A cluster that pins
  pre-ADR-056 data-plane images (`spec.images`) rolls on the operator upgrade
  with the old init image, which finds no table and changes nothing: it keeps
  ADR-034's in-memory stand-in and gets no source until its images move,
  which is a second roll. And an existing `deltaSync: false` database keeps
  the `olcSpSessionlog` an older operator wrote; that log is live and
  harmless, and nothing touches it.
- **The e2e changes.** The startup-config specs, which flip between the two
  values and restart the fleet twice, are deleted. In their place: every RW pod
  carries the source after start and no in-memory log beside it; a refused
  value is rejected at admission; `writeTimeout` changes live and reads back on
  every pod without a restart.
- **ADR-024's amendment of 2026-09-13 is corrected:** `olcWriteTimeout` and
  `olcIdleTimeout` do not hang slapd when written live. `olcIdleTimeout` stays
  without a field until somebody needs it.
- **What does not change:** ADR-022's rule that no accesslog database carries a
  session log; the journals and their purge; the init container's other steps;
  everything on the replication path.

## Related

- ADR-022: the session log and where it belongs; its in-memory default is
  replaced by the journal for delta-syncrepl databases.
- ADR-023: where an operator-driven rolling restart belongs.
- ADR-024: placement classes; R1 now holds `olcWriteTimeout`, and the fourth
  class goes.
- ADR-034: superseded; its R3 (the operator does not restart providers)
  survives here.
- ADR-035: why an API restriction before 1.0 is taken on the merits.
- ADR-038: delta-syncrepl, and the unmeasured present-phase cost.
- ADR-039: the restricted values are not a tier, they are unavailable.
- ADR-040: decision 6, why no capability branch for a patched flavour.
- ADR-052: why a slapd defect is not slaptain's to work around.
