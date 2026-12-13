# ADR-034: Startup-only configuration has a change path — the init container converges `cn=config` offline

**Status:** Superseded by ADR-056
**Date:** 2026-10-14

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **Superseded by ADR-056 (2026-12-10).** ADR-056 retires the startup-only
  class. Its one real member, `olcSpSessionlogSource`, is set by the init
  container at every pod start, derived from the pod's own `slapd.d`, with no
  table, ConfigMap, guard or condition; `olcWriteTimeout` converges live
  (ADR-024 R1). R3, the operator does not restart a provider, survives in
  ADR-056. The text below is the record of what was built and why.
- **What was built:** a table in `<cluster>-startup-config`
  (`<attribute>\t<suffix-or-cn=config>\t<value>`; absent = unmanaged, empty =
  nothing wanted), converged offline by the init container with
  `slapcat`/`slapmodify -n 0`, refusing on doubt. The operator never wrote a
  table attribute live and never restarted a pod; it reported
  `StartupConfigConverged=False/RestartRequired`.
- **Members:** `olcSpSessionlogSource` (default `Accesslog` from 2026-10-23,
  handed over from the in-memory log in one offline record) and, from
  2026-12-06, `olcWriteTimeout`.
- **Why:** a live write of `olcSpSessionlogSource` is a double free,
  reproduced 60/60 under ASan, in every release from 2.5.20 to master.
- **Rejected:** an immutable field; write online then restart (the write is
  the crash); a co-located Job editing `slapd.d`; hand-written LDIF.
- **Status:** superseded; was built and ran on a mesh (2026-12-06) before
  ADR-056 retired it.
- **Related:** ADR-004, ADR-013, ADR-016, ADR-018, ADR-022, ADR-023, ADR-024,
  ADR-026, ADR-052, ADR-056.

## Context

Most of `cn=config` can be modified on a running `slapd`, and ADR-024 R1 makes
that the default: a tunable converges per pod on every reconcile. A minority
cannot, and this repository has collected that minority the hard way — each
entry below was found by killing or hanging a live server:

- `olcDbMaxSize` and `olcDbEnvFlags` — segfault on live modify (ADR-024
  amendment).
- `olcIdleTimeout`, `olcWriteTimeout` and the monitor ACL MOD — hang slapd
  (same amendment).
- `idlExponent` — governs the on-disk index layout, so it is written at
  bootstrap and never again (ADR-024 R2).

For that class the change path on record is "recreate the database" — a dump
and reload, with the outage that implies — or nothing at all. Yet nearly every
member of the class needs no more than a new configuration file and a restart:
LMDB fixes `mapsize` at environment open, so growing `olcDbMaxSize` is a
restart-scale operation that we document as a recreate because we have no way
to get a new value into `slapd.d` without a running server to write it through.

`olcSpSessionlogSource` is the setting that forces the question. Pointing a data
database's syncprov session log at its accesslog keeps one copy of the history,
on disk, across restarts, instead of a second copy in RAM that does not survive
one. Setting it on a running server is a double free:

```c
case SP_LOGDB:
    if ( CONFIG_ONLINE_ADD( c ) ) {
        if ( !select_backend( &c->value_ndn, 0 ) ) { ...; break; }
        ch_free( c->value_ndn.bv_val );      /* syncprov.c:3905 */
    }
    si->si_logbase = c->value_ndn;           /* 3907 — stores the freed pointer */
```

`si_logbase.bv_val` is dangling from assignment, and the delete path frees it
again at `syncprov.c:3814`. Reproduced 60/60 under AddressSanitizer with both
frees in `sp_cf_gen`; the startup path is clean over 200 writes plus a runtime
delete. It is not a known ITS and the code is byte-identical in 2.5.20, 2.6.0,
2.6.10, 2.6.15, 2.7.1 and master — there is no release to upgrade to. It has
already cost two live providers.

Two facts from the sources bound every option below:

1. `CONFIG_ONLINE_ADD(ca)` is `(!(ca)->lineno)`, and `config_add_internal`
   sets `lineno = 0` for **any** LDAP operation against `cn=config` and `1`
   for the configuration-directory read at startup (`bconfig.c:5497-5505`).
   An LDAP **Add** of the syncprov overlay entry carrying the attribute is
   therefore as fatal as a Modify. Because ADR-004 has the SlapdDatabase
   controller create the data database and its overlays online, there is no
   "create it with the attribute" shortcut: the attribute can only ever enter
   through `slapd.d` as read at startup.
2. `syncprov_db_open` resolves the configured DN with `select_backend` and
   returns `-1` when it is absent (`syncprov.c:4160-4168`). A value that was
   correct when written and whose target has since gone makes the pod
   **unbootable** — the failure shape of the withdrawn ADR-019 R8, which is
   why ADR-026 R2 exists.

So the bug removes our discretion about *how strictly* to treat this attribute.
It does not create the class. The class is slapd's, it predates the bug, and
it has no change path today.

## Options considered

### Option 1: Do not support it; make the field immutable

Reject a change to any startup-only setting after creation.

− Immutable means "recreate the database" for a tunable — strictly more
  expensive than the restart we are trying to avoid, and the status quo we
  want to retire for `olcDbMaxSize`.
− It also hides the real constraint behind an API rule: the setting is not
  immutable, it is unwritable *while slapd runs*.

### Option 2: Write it online, then restart

− The write itself is the crash. There is no window in which the value is set
  and the server is still alive to be restarted.

### Option 3: A co-located Job edits `slapd.d` on a running pod (ADR-018 shape)

Mount the config PVC from a Job pinned to the pod's node, as `backup_job.go`
already does, and write the file under the running server.

− A `cn=config` write by the operator in the meantime rewrites the same entry
  from slapd's in-memory copy and silently discards the edit.
− The edit has no effect until a restart anyway, so the Job buys nothing over
  doing it at the next pod start, when nothing else holds the configuration.

### Option 4: Rewrite the LDIF files directly

− back-ldif verifies the `# CRC32` header when it reads an entry file
  (`ldif.c:460-477`), so a hand-written file must carry a correct checksum.
− `slapmodify -F <dir> -n 0` already does this correctly, and reaches
  `config_tool_entry_modify` (`bconfig.c:8229`), which delegates straight to
  back-ldif's tool modify. The configuration parser never runs, so `sp_cf_gen`
  is never reached and no online path is taken.

### Option 5: The init container converges a declared table offline at every pod start

+ The only moment in a pod's life when the configuration is on disk and
  nothing holds it open.
+ `slapcat`/`slapmodify` are in the init image already, from the same package
  build as the server (ADR-021), so the tools can never drift from the
  configuration they rewrite.
+ One mechanism serves the whole class; a further attribute is a table entry.
− The init container currently never touches an existing configuration. That
  invariant goes, and with it the guarantee that a pod restart cannot change
  anything.
− The value only lands at a restart, so a spec edit and its effect are
  separated by an operation a human performs.

## Decision

Option 5, with the operator confined to observing it.

R1 — **Startup-only attributes are declared in one table**: the attribute, the
`cn=config` entry that carries it, and how its value is derived. The init
container converges exactly that table offline at every pod start, with
`slapcat -n 0` to read and `slapmodify -n 0` to write. Idempotent: an already
correct configuration produces no write.

R2 — **The operator never writes a startup-only attribute to a running slapd.**
A guard refuses such a request before it reaches the wire, so no later change
can reintroduce the path by accident. Observation stays read-only: a reconcile
that finds the live value wrong reports a condition and does not issue an
`ldapmodify`. Putting one of these attributes into a converging reconcile loop
makes the operator a crash loop that fires on the next pass after any edit.

R3 — **The change path is a restart, and the operator does not take it.** A
divergence sets `ConfigRestartRequired` on the owning resource, naming the pods.
Restarting a provider fleet is a topology event at every peer (ADR-016, 130-268 s
of address rediscovery each) and a tunable edit must not trigger one behind the
user's back. An opt-in, operator-driven roll belongs to ADR-023's
`SlapdRollingReplace`, not here.

R4 — **The converger refuses on doubt.** It writes only when the target entry
and every backend the value references are present in the same configuration
dump, and it verifies by reading the configuration back; a failed read-back
fails the init container rather than handing slapd a configuration it will
reject. The error it must never produce is an unbootable pod.

R5 — **One customer per change.** `olcSpSessionlogSource` is the first and, for
now, only table entry. Moving an existing recreate-path tunable onto the vehicle
is a separate decision per tunable, with its own evidence on a live cluster —
`olcDbMaxSize` and `olcDbEnvFlags` are segfaults rather than a double free, and
their "restart is enough" claim is reasoned, not measured.

The desired values reach the init container through a ConfigMap named for what
it is, `<cluster>-startup-config`, mounted by name. ADR-013 bans spec values
that reach the pod template and can change during a cluster's life; a ConfigMap
*volume* is structural, changes once, and rides the roll an operator upgrade
already causes when it re-defaults the data-plane image tags.

## Consequences

- A cluster's first generation of pods does not carry the attribute. The
  controller creates the data database and its overlays online, without it;
  one restart later the converger puts it in place. This follows from the
  context's fact 1 and cannot be designed away short of moving database
  creation into the init container.
- A pod restart can now change `cn=config`. The blast radius is exactly the
  declared table, which is the reason the table is declared rather than
  inferred.
- ADR-024 gains a fourth placement class: converged offline at pod start,
  change path a restart. It sits between R1 (converged per pod, live) and R2
  (bootstrap-time, change path a recreate), and it is where several R2
  tunables should eventually move.
- The guard in R2 is worth having on its own. Three separate attributes have
  killed or hung a live slapd in this project's history; the list is what
  stops the fourth.
- `slctl inspect` gains an honest question to answer: which pods run a
  configuration that differs from the declared one.

## Related

- ADR-004 — the SlapdDatabase controller creates data databases online, which
  is why the attribute cannot be set at creation.
- ADR-013 — no spec value that can change during a cluster's life reaches the
  pod template; the ConfigMap volume is structural, not a value.
- ADR-018 — the co-located Job pattern, rejected here for lack of a safe
  moment rather than for cost.
- ADR-019, ADR-026 — a configuration that validates while running and refuses
  to open at startup is this project's established way to lose a pod.
- ADR-022 — the session log the source replaces; the accesslog database still
  carries none of its own.
- ADR-023 — where an operator-driven rolling restart belongs.
- ADR-024 — the three placement classes this one extends.

---

## Amendment, 2026-10-14: the table's wire format

R1 says the table is declared; it did not say in what. The operator and the
converger are separate programs in separate images, so the format between them
is a contract and belongs in the record.

A ConfigMap `<cluster>-startup-config`, one key `startup-config`, mounted
read-only at `/etc/slaptain/startup-config` on the init container, whose path
also arrives as `STARTUP_CONFIG_PATH`. One record per line, three tab-separated
fields:

```
<attribute>\t<database-suffix>\t<value>
```

A tab separates them because a DN carries spaces freely and neither an
attribute name nor a DN can carry a tab. The database is named by its
`olcSuffix`, matched case-insensitively, never by a `cn=config` DN — an
`olcDatabase={N}` prefix is positional and assigned by slapd (ADR-026 R1).
**Which entry carries the attribute is a property of the attribute**, compiled
into the converger: `olcSpSessionlogSource` lives on the syncprov overlay child
of the named database. The file states what, where and with which value, and
nothing about the shape of `cn=config`.

Two states that look alike and are not, which is the whole reason this is
written down:

- **File absent** — unmanaged. The converger does nothing at all. This is what
  a pre-ADR-034 operator leaves behind, and what the `Optional: true` volume
  projects when the ConfigMap has not been written yet. Treating it as "nothing
  is wanted" would strip a working configuration on an operator upgrade.
- **File present and empty** — managed, nothing wanted. Every managed attribute
  is removed. This is how the last database to drop `Accesslog` gets the
  attribute off the disk.

So an operator that understands the table **always writes the key, even
empty**. Omitting it as a shortcut for "nothing to do" is the one rendering
that silently breaks removal.

---

## Amendment, 2026-10-15: the unbootable pod is latent, and the converger can refuse to start one

Two corrections from building the converger, both narrowing what the Context
claimed and widening what R4 is for.

**`syncprov_db_open` reaches its `select_backend` check only on a NON-EMPTY
database.** An empty one takes an earlier exit and never looks at
`si_logbase` (`syncprov.c` ~4105-4130). Measured both ways in a container: with
the data database empty, a dangling `olcSpSessionlogSource` starts fine; with a
single entry in it, slapd refuses to start. So fact 2 above is right about the
outcome and wrong about the timing — a bad value is **latent**. A cluster can
carry one across restarts, look healthy, and die the first time a pod restarts
after the database has data, which is every production pod and almost no test
one. That makes R4's "prove the backend resolves before writing" more important
than it read when it was written, not less: the window between writing a bad
value and discovering it is unbounded.

**The converger can now stop a pod from starting.** It exits non-zero when
`slapmodify` fails or the read-back does not show what was asked for, and
`bootstrap.sh` runs under `set -e`, so the init container fails and the pod does
not come up. That is the intended trade — a pod that does not start now beats
one that does not start at the next restart for a reason nobody will connect to
this — but it is a new failure mode on a path every pod of every cluster takes,
including a bug in the converger itself. Refusals are deliberately on the other
side of that line: a refusal is loud, leaves the existing configuration alone,
and exits 0.

The bound that makes the trade acceptable: with no table file the converger
reads nothing, writes nothing and returns immediately, so a cluster that does
not use the feature cannot be stopped by it.

---

## Amendment, 2026-10-15: the condition is named positively

R3 called the condition `ConfigRestartRequired`. Every condition this project
publishes states the good case as True — `TunablesConverged`, `DataPresent`,
`PodsResponsive`, `ReplicationConverged`, `TLSReady` — and a reader who has
learned that reads a True as "fine" without checking which way this one points.

So: **`StartupConfigConverged`**, True when every pod this database reaches
carries the table's values, False with reason `RestartRequired` and a message
naming the pods that do not. R3 is otherwise unchanged, including the part that
matters: the operator reports and does not restart anything itself.

A pod that could not be read is not evidence of divergence and never makes the
condition False, following ADR-025's rule for the suffix probe — unreadable
evidence never counts toward a verdict.

---

## Amendment, 2026-10-15: the session log is handed over, never dropped

Found on the first live cluster, and it is a consequence this ADR did not
think through. The two halves of the change land at different moments:
`olcSpSessionlog` is live-writable, `olcSpSessionlogSource` is not and cannot
arrive before the pod's next start. Deciding from the spec alone, the operator
removed the in-memory log the instant the field was set — leaving the database
with **no session log of any kind** until a restart a human schedules and may
never take. Every consumer that falls behind in that window pays a full
present-phase refresh: the storm class ADR-022 exists to avoid, for an
unbounded time, caused by the change meant to improve it.

**The rule: the database always has exactly one session log.** The operator
never constructs the state where it has none, and never the state where it has
two. That is decidable only from the pod's live configuration, not from the
spec, so the in-memory log converges against what the pod actually runs:

| declared | source live on the pod | the in-memory log |
|---|---|---|
| `Accesslog` | no | left exactly as it is — it is the only log there is |
| `Accesslog` | yes | removed; the handover completed here |
| `InMemory` / none | yes | left alone; the sourced log is still serving |
| `InMemory` / none | no | converged as ADR-022 always did |

The swap itself happens offline, in **one** `slapmodify` record: the converger
deletes the attribute the new one replaces in the same write, because
back-ldif rewrites an entry file per record and two records would put a
configuration carrying both on disk between them. So slapd never reads the
pair, and the "wasteful operation" warning its own parser emits for that
combination never fires — measured as absent across a full flip-and-return
cycle on a three-pod cluster.

Two smaller consequences of the same rule. A syncprov overlay created on a
**fresh** pod for a database already declaring `Accesslog` is given the
in-memory default, rather than nothing: a log now, swapped at the restart.
And "already correct" became a property of the pair — a right source value
with a leftover in-memory log beside it is rewritten, because no other pass
looks at that entry offline.

The field's documentation follows: asking for the source does not imply the
in-memory log is absent, it **replaces** it, at the restart.

## Amendment, 2026-10-23: the accesslog source becomes the default

`SlapdDatabase.spec.replication.syncprovSessionlogSource` unset now resolves to
`Accesslog` rather than `InMemory`. Nothing about the mechanism changes — it is
still startup-only, still converged offline by the init container, still never
written to a running slapd — only which value a database that says nothing
gets.

**Why.** The in-memory session log is lost at every restart. A consumer that
reconnects afterwards is outside the window and falls back to a full-DIT
refresh it did not need, which on a large directory is the expensive outcome
this overlay exists to avoid. The journal is already on disk and already
written for delta-syncrepl, so sourcing from it costs no additional write and
survives the restart that loses the alternative.

**Two things the default must not do**, both now pinned by tests:

- **It must not override `syncprovSessionlog: 0`.** That is ADR-022's explicit
  "no session log at all", and a default that reached past it would hand the
  user the thing they switched off. A default fills a silence; it does not
  overrule a statement. An *explicit* `Accesslog` does outrank a 0, because
  naming a source is the louder of the two.
- **It must not override an explicit `InMemory`**, which is now how the old
  behaviour is requested.

**The consequence R5 warned about, now arriving.** This ADR's "one customer per
change" rule kept `olcDbMaxSize` and `olcDbEnvFlags` out of the startup-only
table so that the mechanism would have exactly one user while it was new. The
mechanism is no longer new, and this amendment takes it from "one database in a
lab opted in" to **every database on every cluster**. What that exercises for
the first time at scale is not the converger but the CONDITION: until now
`StartupConfigConverged=False/RestartRequired` was the exception, and after
this release it is what every upgraded cluster reports until its pods restart.

That is the designed behaviour and it is still right — the operator must not
restart a provider fleet behind the user's back (R3), because that is a
topology event at every peer. But a condition that is False on every cluster
for an unbounded period is a new thing for this project, and the honest reading
is that it will be ignored if it stays False long enough. `UPGRADING.md` says
plainly that it is expected; whether the condition wants a distinct reason for
"outstanding because the default moved" rather than "outstanding because you
edited something" is left open, because inventing a second reason before anyone
has been confused by the first is speculation.

**No window with neither log.** A pod that has not restarted keeps running its
in-memory log, exactly as before; `planSessionlog` already holds the in-memory
log in place until the replacement has actually arrived. The swap is one
offline record at the restart, and the measured "wasteful operation" warning
for carrying both stays absent.

## Amendment, 2026-12-06: `olcWriteTimeout`, the second member and the first that is global

`SlapdCluster.spec.tuning.writeTimeout` becomes `olcWriteTimeout` through this
ADR's table. It is the lever ADR-052 names for slapd's pause freeze: a
`cn=config` change pauses slapd until every running operation has finished, a
thread sending to a consumer that no longer reads waits without limit while
`olcWriteTimeout` is 0 (`slapd_wait_writer`, `daemon.c`), and with a timeout
the wait ends and slapd closes the connection (`result.c`). ADR-002's amendment
of the same date has the measurement.

**Why this class.** A live modify of `olcWriteTimeout` hangs slapd 2.7
(ADR-024, amendment of 2026-09-13). Read from `slapd.d` at startup the value is
in force from the first connection: measured on 2.7.2, slapd starts with
`olcWriteTimeout: 60` written by `slapmodify -n 0` and serves it back from
`cn=config`, and starts the same with the attribute deleted. That is R1's
membership criterion. R5 asked for live evidence per member; this is it, and
the mesh run of 2026-12-06 had the value in force from process start.

**The record.** The table's format is unchanged: three tab-separated fields.
A server-global attribute has no database, so its second field is the entry
that carries it, the literal `cn=config`:

```
olcWriteTimeout\tcn=config\t60
```

The value is whole seconds. `cn=config` cannot collide with a database: it is
the suffix of the config backend and no mdb database can hold it. Which
attributes are global is compiled into the converger, like every other
property of an attribute; a global attribute whose second field is anything
else is refused.

**Unset is slapd's default, and it has two spellings on disk.** `slaptest`
writes `olcWriteTimeout: 0` into every configuration it converts, so every pod
this project has bootstrapped carries the literal zero. The converger and the
operator both read `0` and absent as one state. No line in a present table
means unset: a value other than 0 is deleted, a 0 is left as it is. Setting the
field and clearing it again therefore returns a pod to slapd's default at its
next start, by the same rule that removes the last `olcSpSessionlogSource`.

**R4 for a value that names no backend.** A wrong `olcWriteTimeout` cannot make
a pod unbootable the way a dangling log DN can, but `slapmodify` validates the
integer syntax and exits non-zero on anything else, which fails the init
container. So the converger writes only a whole number of 1 or more and refuses
everything else, leaving the existing value alone.

**Version skew.** The operator and the init image are released together, but a
pod restarts on its own schedule and an init image can be pinned, so a
converger can meet a table written by a newer operator. A converger that
predates this member refuses the line (`olcWriteTimeout is not a managed
startup-only attribute`), converges the rest of the table and exits 0: the pod
starts, without the timeout. Tested against the converger of every release that
has one (v0.4.0, v0.5.0, v0.6.0), and once with real tools: the released
converger, the new table, a 2.7.2 `slapd.d`. Keeping three fields is what makes
the refusal about the attribute; a fourth field would have been refused as a
malformed line, which is also survivable but says less. The operator then
reports those pods as not converged, which is true.

The other direction is the rule every member already lives under: a new
converger with a table from an older operator sees no line for
`olcWriteTimeout` and treats it as unset. A value somebody put into `slapd.d`
by hand is removed at that pod's next start. It cannot have arrived any other
way, since the live write hangs.

**The report is on the SlapdCluster.** `StartupConfigConverged` sat on the
SlapdDatabase because its one member was per database. A global attribute has
no database to report on, so the SlapdCluster carries a condition of the same
type, computed by the same function under the same rules: False with reason
`RestartRequired` naming the pods and the live and declared values, True with
`Converged` or `NoStartupOnlyAttributes`, Unknown with `NoReachablePod`, and a
pod that could not be read never counts toward False. The SlapdDatabase's
condition is unchanged and still speaks only for its own database.

**Read-only pods are included.** `olcWriteTimeout` is a property of the server,
not of replication. A read-only pod sends search results to clients, takes
`cn=config` writes from the operator (ACLs, its own syncrepl stanzas), and
pauses for them in the same way. The table is one ConfigMap mounted by both
StatefulSets, so both kinds of pod converge it and the condition reads both.
A field that set the timeout on some pods of a cluster and not on others would
also need its documentation to say which.

**The guard refuses it.** `olcWriteTimeout` joins the deny-list of R2, for
Modify and Add alike. The comment in `ensureGlobalTunables` that explains why
the attribute is not converged live stays where it is.

**No pod template changes** (ADR-013): the value travels in the ConfigMap that
is already mounted by name.

**No default and no recommended value.** The timeout is global: slapd closes
any connection whose pending write has waited that long, an ordinary client
that is slow to read included. The sizing rule is the field's documentation:
longer than the longest time a live consumer stops reading, measured or
estimated per deployment. What we have measured and what we have not is in
`docs/SLAPD-BEHAVIOUR.md`.

`olcIdleTimeout` hangs slapd on a live modify in the same way and is not
offered.
