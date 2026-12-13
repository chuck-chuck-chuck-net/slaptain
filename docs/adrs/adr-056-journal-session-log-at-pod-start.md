# ADR-056: The journal is the session log, set at pod start; the startup-only class is retired

**Status:** Accepted 2026-12-12
**Date:** 2026-12-10
**Supersedes:** ADR-034
**Amends:** ADR-022, ADR-024 (amendment of 2026-09-13)

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **Every delta-syncrepl data database takes its session log from its own journal**, and
  nothing else. A database without a journal (`deltaSync: false`) gets none.
- **The init container sets it at every pod start**, from the pod's own `slapd.d`: the
  journal suffix from `olcAccessLogDB`, one `olcSpSessionlogSource` and no `olcSpSessionlog`,
  in one offline `slapmodify` record. It refuses on doubt (logs, pod starts) and fails the pod
  if its write does not read back.
- **The operator writes neither attribute** and creates syncprov overlays without them.
- **The fields stay, restricted.** Field-level CEL admits `syncprovSessionlogSource` unset or
  `Accesslog` and `syncprovSessionlog` unset only; a stored refused value is reported as
  `TunablesConverged=False/SessionlogSourceUnavailable`.
- **`olcWriteTimeout` converges live** (ADR-024 R1) on RW and RO pods, no restart, no default.
- **The startup-only class is retired**; ADR-034 is superseded. The `<cluster>-startup-config`
  ConfigMap is deleted when controlled, and `StartupConfigConverged` is removed from status.
- **A database created on a running pod has no session log until that pod restarts.** The
  runbook: restart the RW pods one at a time, per site, once every RW pod's journal shows
  `minCSN`. The operator neither restarts nor reports the gap (ADR-034 R3, ADR-013).
- **Way back:** when slapd sets the source live, both fields widen and converge live.
- **Rejected:** fixing ADR-034's handover; in-memory log only; removing the fields; a patched
  binary; an interim in-memory log; (i) an operator restart (interrupted refill, a syncprov
  crash, the gate race) — **deferred, not excluded** (2026-12-13); (ii) restart before
  replication starts (cost against a temporary mechanism).
- **Status:** accepted and implemented; single site 77/0, three-site mesh 128/0/9 with no
  slapd restart, `minCSN` at every site about 10 s after one write.
- **Open:** the unbounded session-log gap after a live database add; an automatic restart
  (needs a gated one-at-a-time machine, ADR-023, and cross-site ordering); the present-phase
  cost at scale (ADR-038).
- **Related:** ADR-013, ADR-016, ADR-022, ADR-023, ADR-024, ADR-034, ADR-035, ADR-036,
  ADR-038, ADR-039, ADR-040, ADR-052, ADR-055.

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
working live afterwards; slaptain does not carry it (ADR-052).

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
| (i) The operator restarts a read-write pod once its databases exist (built, measured, abandoned 2026-12-12) | Built as decision 8 of this ADR's first version, and measured at commit `5256f6a`, where the code can be found: the SlapdCluster controller deleted, one at a time, each read-write pod whose database was created after its init container ran, gated on a Ready fleet, no restore, no rollout and no ADR-036 hold. Three findings ended it. **Interrupted refill:** a rebuilt pod restarted mid-refill loses entries for good, because `syncprov_db_open` generates an own-serverID `contextCSN` at startup when the suffix exists and none is stored (`syncprov.c:4115-4146` in 2.7.2), so the pod reads as current and ADR-036's hold is released on it. Measured on a three-pod cluster: restarted at 23:44:14Z, own `contextCSN` 23:44:17Z against its peers' 23:43:39Z, released three seconds later, one entry short for good. **A crash in slapd's syncprov:** in the minCSN branch of `syncprov_op_search`, `Entry *e` is declared without a value (`syncprov.c:3459` in 2.7.2) and released if non-NULL (`:3503`). When the journal's root entry has no `minCSN`, the get fails, leaves `e` unset, and slapd frees whatever the slot holds. That state is a journal attached to a database that already held entries (the standalone-to-HA switch) with no write logged since. It is harmless until a restart generates the journal's `contextCSN`, and then the first consumer with a cookie crashes the pod, at every start, until one write is logged. The code is the same in 2.6.10 and 2.6.16. Measured crashing on the pure 2.7.2 build (9 of 9 cores at that line, through the operator's restart and through a plain pod delete with no operator restart) and on the Debian 2.6.10 build that `-ol26` ships (5 of 5 starts). Plain upstream builds reached the line with the slot holding NULL and survived, so whether a build crashes depends on how it was compiled, not on its version. **The gate race:** Ready is not "survived the reconnect". The restarted pod passed its readiness probe, the gate restarted the next pod, and the first then crashed on its peer's reconnect, leaving two pods down together. The first two are slapd's. An operator that restarts on its own schedule makes both routine, and no gate it can evaluate tells a safe restart from an unsafe one. |
| (ii) Restart each read-write pod before replication starts on it | It removes our trigger for both slapd defects: a pod restarted before it has peers has nothing to refill and no consumer with a cookie. It is also the only option that meets the hands-off requirement. But it needs a cross-controller ordering rule (the SlapdDatabase controller withholds its stanzas until the SlapdCluster controller has restarted the pod), a restart-before-scale-up ordering on the standalone-to-HA switch, and all of decision 8's surface besides, for a mechanism that is temporary by design (decision 7). Rejected on cost against temporariness, not on substance. Reopen if the upstream fix stalls. |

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
   decision 2 and the runbook step of decision 8 go; the CEL rules widen to
   `InMemory` and to sizes again; and both values are live-converged with no
   handover. That is a new decision
   against new evidence, not a reversal of this one.

8. **Whoever creates a database restarts the cluster's read-write pods, one
   at a time, once every read-write pod's journal shows `minCSN`; until then the database
   has no session log.** The operator creates every data database
   on a running pod, which covers every database of a new cluster, so no init
   container has seen it, and slapd cannot take the source live. The source
   reaches a pod at its next start. This is a runbook step, not operator
   behaviour: restart the read-write pods **one at a time, per site**
   (`kubectl rollout restart statefulset/<name>` does this), **once every
   read-write pod's journal shows `minCSN`**, which ordinarily follows from one
   write made after all sites have synced. The same applies when replication is
   enabled on a running cluster, whose journals are then added to databases
   that already hold entries.

   **Why `minCSN` first.** A journal whose database holds data it never logged
   has no `minCSN` on its root entry. Restarted, it hits the syncprov defect
   described under rejected option (i): slapd generates the journal's
   `contextCSN` at startup, and the first consumer that reconnects with a
   cookie crashes the pod, at every start, until a write is logged. A
   replicated write counts: it is logged in the journal of every pod it
   reaches (measured within one cluster, and on a three-site mesh: one write
   at the first site, `minCSN` on every journal at every site within about
   10 s; every e2e setup measures it again). The routes into the state, and which
   are measured, are in `docs/SLAPD-BEHAVIOUR.md`. Check before restarting:
   `slctl ldapsearch --as config -b cn=accesslog-<database> -s base minCSN`
   on each read-write pod. A read-only pod carries no journal and needs no
   restart.

   The operator does not restart a pod for this and does not report the gap.
   ADR-034 R3 (the operator does not restart providers) and ADR-013's
   zero-trigger rule both hold without exception.


**Validation (2026-12-12).** Single site: the focused specs (session log,
authorship gate, data loss, scale-up) and the smoke tier, 77/0. Three-site
mesh, from a fresh setup that runs the decision 8 runbook on the fixture:
128 passed, 0 failed, 9 skipped (gated); no slapd restart on any pod, watched
from before setup; `minCSN` on every journal at every site about 10 s after
one write at the first site; the nine read-write pods then restarted one at a
time without a crash.

## Consequences

- **A database added to a running pod has no session log until that pod
  restarts, and nothing bounds that.** Its overlay is created live, and the
  live path is the defect. What it costs: a delta-syncrepl consumer reads the
  journal and reaches the data database's session log only on fallback (a
  cookie older than the journal's retention, a stale-cookie refusal, a
  plain-syncrepl consumer). On such a fallback the provider runs a present
  phase, a walk of the database per reconnecting consumer, and takes the
  minCSN path that a session-log replay would have bypassed (ADR-022). It
  costs work, never data. It lasts until somebody follows the runbook (decision
  8), which conflicts with the requirement that a declared configuration reach
  the pods without a hand step (the GitOps case). That conflict is inherited
  from slapd, and a fix in slapd (decision 7) removes it. Measured
  2026-12-10 on a three-pod cluster: a database added live got its syncprov
  overlay with neither attribute on every pod; after one pod restarted, that
  pod carried the source and the others still had none.
- **The restart is a topology event at every peer.** On `pod-routed`, a pod's
  address changes and peers rediscover it in 130–268 s (ADR-016). That is why
  the runbook restarts one pod at a time, per site.
- **The same rule applies to any deliberate restart of a read-write pod**
  whose journal may lack `minCSN`: after a rebuild (the pod refills by
  refresh, which the journal does not log), after a restore (offline
  `slapadd`), and on a mesh site whose data arrived by its initial sync.
  Restart a pod once its journal shows `minCSN`.
- **Nothing reports the gap.** The condition that did (ADR-034's
  `StartupConfigConverged`) is removed, and the operator's own restart, which
  would have closed the gap, was rejected (option (i)). A pod's state is visible
  in its `cn=config`: an overlay without `olcSpSessionlogSource`.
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
  in-memory log. That roll is the restart the runbook asks for, so an upgraded
  cluster needs no further step.
- **Two states the upgrade leaves alone.** A cluster that pins
  pre-ADR-056 data-plane images (`spec.images`) rolls on the operator upgrade
  with the old init image, which finds no table and changes nothing: it keeps
  ADR-034's in-memory stand-in and gets no source until its images move,
  which is a second roll. And an existing `deltaSync: false` database keeps
  the `olcSpSessionlog` an older operator wrote; that log is live and
  harmless, and nothing touches it.
- **The e2e changes.** The startup-config specs, which flip between the two
  values and restart the fleet twice, are deleted. In their place: every
  read-write pod whose init container started after its database's overlay
  existed carries the source and no in-memory log beside it, and a pod that
  predates its database is named, not failed (on a fresh fixture, where every
  pod predates it, those pods are asserted to carry neither); adding a database
  and switching a standalone cluster to HA still replace no pod; a refused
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
- ADR-013, ADR-035: the template-roll rule and its clarification, which hold
  without exception: the restart of decision 8 is a runbook step.
- ADR-016: what a pod restart costs a peer.
- ADR-023: where an operator-driven rolling restart of the whole fleet
  belongs.
- ADR-024: placement classes; R1 now holds `olcWriteTimeout`, and the fourth
  class goes.
- ADR-034: superseded; its R3 (the operator does not restart providers)
  survives.
- ADR-035: why an API restriction before 1.0 is taken on the merits.
- ADR-038: delta-syncrepl, and the unmeasured present-phase cost.
- ADR-039: the restricted values are not a tier, they are unavailable.
- ADR-040: decision 6, why no capability branch for a patched flavour.
- ADR-052: why a slapd defect is not slaptain's to work around.

## Amendment 2026-12-13: an automatic restart is deferred, not excluded

Option (i) was rejected for what it would cost now, not for all time. An
operator that restarts the read-write pods itself, a bounded time after a
database is added and only once every read-write pod's journal shows `minCSN`,
stays open as a later decision. It is not built because its cost is out of
proportion to the case: a database is added rarely in a directory's life, and
decision 8's runbook step covers it.

Three things would make it cheaper, and one would make it unnecessary:

- **Two of option (i)'s three findings have answers now.** The interrupted
  refill restarts from empty (ADR-036 amendment of 2026-12-11), and the crash
  is avoided by restarting only once the journal shows `minCSN`, which the
  operator can read. The gate race remains: Ready does not mean the pod
  survived its peers' reconnect, and a gate has to wait for that.
- **A machine that works through pods one at a time with a gate between
  them.** ADR-023 proposes one for rolling volume replacement; it is not built.
- **On a mesh, an order across sites.** The runbook restarts one pod at a
  time, per site, and slaptain has no coordination across sites to run that
  hands-off (ADR-055 defers a mesh-wide writer for the same reason).
- **A slapd that sets the source live** removes the restart altogether
  (decision 7).

