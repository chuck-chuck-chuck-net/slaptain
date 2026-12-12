# What slaptain inherits from slapd

slaptain runs OpenLDAP and configures it. It does not change how slapd
behaves. The behaviours below come from slapd itself; a slaptain cluster
shows them because any OpenLDAP deployment shows them. Each entry says what
you see, why it happens in slapd, and what slaptain does about it.

Three kinds of answer appear (ADR-052):

- **Configured**: a setting of unmodified slapd avoids or bounds the
  behaviour, and slaptain sets it by default. This is part of the
  conservative flavour.
- **Documented**: nothing in slapd's configuration avoids it, so slaptain
  states it here and leaves it alone.
- **Experimental mitigation**: opt-in, off by default, best-effort (ADR-039
  tier 2). It reduces the impact; the cause stays in slapd.

## A `cn=config` change can stop the whole server for minutes

**What you see.** A pod stops answering every LDAP operation, its own
readiness probe included, for minutes, and then recovers by itself. It happens
right after something changes that pod's `cn=config` while one of its
replication consumers has stopped reading: the consumer's site is cut off, or
the consumer went away without its connection being closed.

**Why.** Two things have to coincide on one pod.

1. *A `cn=config` change.* For every one, slapd pauses: it takes no new work
   and waits until every running operation has finished
   (`slap_pause_server`).
2. *A thread waiting to send to a peer that no longer reads.* Once the
   connection's buffers are full the thread waits for the socket
   (`slapd_wait_writer`, `daemon.c`), and with `olcWriteTimeout` at slapd's
   default of 0 it waits without limit.

The pause waits for that thread, and the server answers nothing until the peer
reads again or the connection is torn down. The change is the trigger; the
unbounded wait is the cause. Neither alone does harm: a blocked thread without
a `cn=config` change costs nothing visible, and a `cn=config` change on a
healthy pod pauses it for well under a second.

Measured on a three-site mesh with one site's links cut, the write timeout at
0: a write to the cut-off site's consumer blocked after about 125 kB had been
sent. A `cn=config` modify on that pod then froze it for 314 s, until 15 s
after the link returned. Every read-write pod at the two connected sites held
such a blocked thread for the whole cut; only the pod that received a
`cn=config` change froze. Where the connection never comes back, the wait
lasts until TCP gives up, 13 to 30 minutes with Linux defaults.

**What slaptain does.** Configured, when you ask for it:
`SlapdCluster.spec.tuning.writeTimeout` sets slapd's `olcWriteTimeout`. A
pending write that has waited that long fails and slapd closes the connection
(`result.c`), so the pause ends. Unset is slapd's default, 0; slaptain sets no
default and recommends no value.

Measured on the same mesh with `writeTimeout: 60s` in force from process start:
the blocked write failed 60.05 s after it blocked. A `cn=config` change made
14.5 s into the block froze the pod for 45.5 s, the rest of the timeout; one
made after the timeout had fired paused it for 3.9 s. After the link returned,
replication recovered the same way with and without the timeout: the consumer
reconnected and replayed the changes it had missed, with no stale cookie and
no full refresh.

What to know before setting it:

- **It is global.** slapd closes any connection whose pending write has waited
  that long: a replication consumer, and equally an ordinary client that is
  slow to read its search results. It applies to read-write and read-only pods
  alike.
- **Sizing: longer than the longest time a live consumer stops reading**,
  measured or estimated on your deployment. A consumer that is busy is alive
  and must not be cut. Under a write burst we saw live consumers that were
  slower than the provider wait to be written to for up to 57 s at a stretch;
  they were not cut at 60 s.
- **It takes effect without a restart.** The operator writes it to every
  running pod (ADR-056). A change made while a pod is already frozen waits
  behind the freeze like any `cn=config` change, so set it before you need it.
- **No log line names the timeout.** slapd logs
  `send_search_entry: conn N  ber write failed.` when it gives up on the
  write, and nothing that says `writetimeout`.

Not measured: a consumer stalled by its own accesslog purge (see the next
entry; a purge can last longer than a timeout you would otherwise choose), a
slow ordinary client, any value other than 60 s, and what it costs when slapd
cuts a consumer that is alive. In the runs above the consumers' own keepalive
had already dropped the connections in both arms.

With the field unset, one piece of advice holds: avoid `cn=config` changes on
a cluster while one of its sites is unreachable. The operator itself wrote no
`cn=config` during the measured partition, because it withholds syncrepl
stanzas while a peer is unresolved. A change of your own (a new index, an ACL,
a schema, a password rotation) is such a write on every pod.

See ADR-052, ADR-056 and ADR-002 (amendment of 2026-12-06).

## A provider's accesslog purge stalls its writes

**What you see.** Periodically, writes to one provider stall for seconds to
minutes while reads keep flowing at reduced capacity.

**Why.** The accesslog overlay deletes expired journal entries in one loop
while holding the accesslog's single LMDB write lock (`accesslog_purge()`).
Every write to that provider also appends to the same journal, so it waits.
The stall grows with the write rate and the purge interval.

**What slaptain does.** Documented; the purge runs on slaptain's default
interval (24 hours) on every pod.

**Experimental mitigation:** `SlapdCluster.spec.rotation` staggers the purges
and moves the write endpoint away from the purging pod. It needs the patched
slapd image, which upstream does not ship. See ADR-037 and
`docs/PURGE-ROTATION.md`. slapd's own pacing option (`olcAccessLogPurgeBatch`)
is not set, because exercising it under read load meets ITS#10597 in 2.7.x.

## A consumer can loop on "sync cookie is stale"

**What you see.** A consumer repeatedly asks a provider for a full refresh and
logs `sync cookie is stale`, while every CSN check reads healthy.

**Why.** The provider's accesslog database advertises a `minCSN` for a
serverID that its `contextCSN` does not contain, and it then refuses every
consumer of that log (ITS#9398, unfixed in every release).

**What slaptain does.** Documented and detected: `slctl inspect` reports it as
`accesslog-mincsn`. See `docs/ITS-9398-REPRODUCTION.md` and
`docs/ITS-9398-STORM-SIGNATURE.md`.

## A long-idle serverID makes the next reconnect expensive

**What you see.** After a period without writes from one pod, its peers'
next reconnect triggers a full refresh instead of a replay.

**Why.** A serverID that writes nothing for long enough lets its `minCSN`
fall behind (ITS#9580).

**What slaptain does.** Documented. Write heartbeats are not implemented (ADR-008
amendment). The experimental rotation keeps every provider's serverID writing,
which is one reason it exists (ADR-037).

## Some attributes cannot be changed on a running slapd

**What you see.** Nothing, because slaptain does not attempt it.

**Why.** A live modify of `olcDbMaxSize` or `olcDbEnvFlags` crashes slapd
(ADR-024), and a live write of `olcSpSessionlogSource` frees memory twice
(ADR-056).

**What slaptain does.** Configured around: the map size and environment flags
are set when a database is created, and a divergence is reported as
`RecreateRequired` rather than written live. The session log source is set by
the init container at every pod start and is not configurable, so it never
changes on a running server (ADR-056). A database added to a running pod has
no session log until that pod restarts; restarting it is the administrator's
step, once each pod's journal shows `minCSN` (next section but one).

## slapd 2.7.2 can crash while its replication configuration is changed

**What you see.** A slapd container restarts on its own (exit code 139,
SIGSEGV) about a second after its replication configuration was written —
in the cases seen so far, while a database was being set up during cluster
bring-up. The pod comes back by itself. What usually follows is the next
section: the pods disagree on that database's `contextCSN`.

**Why.** Not known. It is a segmentation fault inside slapd; the crash site
has not been captured yet. Seen twice in the project's CI (kind on a shared
runner), each time on the pod whose syncrepl stanzas had just been replaced;
not reproduced in about a dozen bring-ups on a dedicated lab cluster. Only the
default OpenLDAP 2.7.2 build has been observed; whether 2.6 does the same is
untested.

**What slaptain does.** Documented, and made visible: the e2e suite fails as
soon as any slapd container has restarted and keeps the crashed container's
log, so an occurrence is reported as a crash rather than minutes later as a
replication symptom. Capturing a backtrace and reporting it upstream is the
next step (`docs/BACKLOG.md`).

## slapd crashes at every start while a journal has no `minCSN`

**What you see.** A read-write pod's slapd exits on its own (exit code 139,
SIGSEGV; on the Debian 2.6.10 build that `-ol26` ships, after glibc's
`double free or corruption (out)`) about a second after a peer reconnects, and
does it again at every start. The last lines of its log are a persistent search
with a sync cookie on a change journal (`cn=accesslog-<database>`).

**When.** Three things together:

1. **A journal whose database holds data the journal never logged**, so the
   journal's root entry has no `minCSN`;
2. a restart of that pod, at which slapd generates the journal's `contextCSN`;
3. a peer reconnecting to that journal with a cookie.

The routes into the first state:

| route | why the journal never logged the data | evidence |
|---|---|---|
| a standalone cluster switched to HA | the journal is attached to a database that already holds entries | measured |
| a database added, or replication enabled, and the pod restarted before the database's first write | nothing written yet | measured |
| a non-founder site of a mesh, after its initial sync | its data arrived by a full refresh, which the journal does not log | measured: on a three-site mesh, two non-founder sites crashed when restarted after setup, one with exit 139 and one with exit 135, each log ending in a persistent search with a cookie on a journal. The exit 135 is consistent with this defect; there is no core for it |
| a pod rebuilt after losing its volumes | it refills by refresh | inferred |
| a restore | the data is loaded offline with `slapadd`, and nothing is logged | inferred |

**Why.** In the minCSN branch of `syncprov_op_search` (`syncprov.c:3459` and
`:3503` in 2.7.2; the same code in 2.6.10 and 2.6.16), `Entry *e` is declared
without a value and released if it is not NULL. When the journal's root entry
has no `minCSN`, the lookup fails and leaves `e` unset, so slapd frees whatever
that stack slot holds. The branch is reached only once the journal has a
`contextCSN`, and only by a consumer that sends a cookie. Whether a build
crashes depends on how it was compiled, not on its version. Measured: our pure
2.7.2 build crashed in 4 of 4 starts in the state and Debian's 2.6.10 build
(`-ol26`) in 5 of 5. Plain upstream builds of 2.6.10, 2.6.16 and 2.7.2 reached
the line with NULL in the slot and crashed in 0 of 9.

**What clears it.** Any write that the journal logs gives its root a `minCSN`,
**including a write that arrives by replication**. Measured within one cluster:
a write on pod-1 gave pod-0's journal `minCSN …#002#`, and pod-0's next restart
did not crash. Across sites, measured on a three-site mesh: one write at the
first site put a `minCSN` on every journal at every site within about 10 s, and
every e2e setup measures it again (`tests/README.md`). So with
a dedicated writer, one ordinary write made after every site has synced clears
every pod of every site.

**What slaptain does.** Documented; the operator does not restart pods for this
(ADR-056, rejected option (i)). The rule for anyone who restarts a read-write
pod deliberately, whatever led to the state (a database added, replication
enabled, a rebuild, a restore): **restart a pod once its journal shows
`minCSN`**, one pod at a time, per site.

```bash
slctl ldapsearch --as config --pod <ordinal> -b cn=accesslog-<database> -s base minCSN
```

A pod already crashing recovers once any peer takes a write that replicates to
it. Reporting the defect upstream is tracked in `docs/BACKLOG.md`.

## `contextCSN` can be wrong when slapd did not shut down cleanly

**What you see.** After slapd ended without its normal shutdown — it crashed
(previous section), the kernel killed it for memory, or the node failed — the
pod advertises a `contextCSN` that is behind its data, or one that is ahead of
all of it. In a replicated cluster the pods then disagree on that database's
`contextCSN`, `ReplicationConverged` reads `CSNsDiverged`, and the
disagreement lasts until the next write to that database or until a pod is
rebuilt; restarting the pods does not clear it.

**Why.** slapd writes a database's `contextCSN` to disk only at a syncprov
checkpoint or at a clean shutdown, and back-mdb skips the startup scan that
would repair it (ADR-045). A database that has no stored `contextCSN` yet —
one created moments ago, before its first checkpoint — gets a new one at the
next start, stamped with that pod's own serverID (`syncprov_db_open`, logged
as `generated a new ctxcsn`). That value belongs to no write and is in no
change journal, so replication never carries it to the other pods.

**What slaptain does.** Configured, as far as configuration reaches: every
replicated data database's syncprov checkpoint defaults to `100 10`
(ADR-045), which bounds how far a stored `contextCSN` can fall behind. It
cannot cover a database that has not reached its first checkpoint, and a
database that does not replicate gets none. When slaptain restarts or rolls a
pod, slapd gets the normal termination signal and shuts down cleanly — unless
it has not finished within the pod's termination grace period (Kubernetes'
default of 30 s, which slaptain does not change), for example while it is
stuck in the pause described in the first section; then the runtime kills it.

## A pod stopped while it refills from its peers loses entries for good

**What you see.** A pod that lost its data and refilled from its peers ends
up missing entries, permanently, while every `contextCSN` check reads green.
The missing entries are the ones the pod itself wrote before it lost its
data. If the pod's journal was in the same state, its peers lose those
entries too, and the whole cluster ends up short.

**What triggers it.** Any stop of the pod while it is still refilling: a
restart, an eviction, a node failure, an out-of-memory kill. SIGTERM and
SIGKILL behave the same (measured, both).

**Why.** Three slapd behaviours combine.

1. *slapd invents a `contextCSN` at startup.* When a database has entries but
   no stored `contextCSN`, `syncprov_db_open` (`syncprov.c:4106-4146`, 2.7.2)
   generates one with the pod's own serverID and the current time. A
   refilling database is in exactly that state: entries arrive at once, and
   nothing writes a `contextCSN` until the refresh completes. After the
   restart the pod claims to be current for its own serverID up to the moment
   of the restart.
2. *Providers trust that claim.* A provider never sends a consumer entries at
   or below the consumer's cookie for their serverID (`syncprov.c:3043`), so
   the pod's own missing entries are never sent again. A full refresh from
   scratch happens only with an empty cookie.
3. *Peers delete by a short list.* If the pod's journal also got a generated
   `contextCSN` (no journal checkpoint was written before the stop), a peer's
   delta consumer gets "refresh required", falls back to a full refresh of the
   half-filled database, and deletes every entry under that serverID which
   the pod did not list (`nonpresent_callback`, `syncrepl.c:6236`). The
   deletes replicate.

Measured on plain upstream 2.7.2, three multi-provider nodes, 10,000 entries
written by the node that is rebuilt and stopped at about 2,000:

- with a journal checkpoint: the rebuilt node kept about 3,000 of 11,002
  entries in 5 of 5 runs, and its peers stayed intact (its journal refused
  them, `err=53`);
- without a journal checkpoint (slapd's default): 3 of 3 runs ended with
  every node at about 3,000 of 11,002, each peer having deleted about 8,000
  entries.

On a three-site slaptain mesh without the fix, the same stop left the pod with
7 of 5,001 entries (measured). That a slaptain cluster can also lose the
entries on its peers is inferred from the harness, not measured on a mesh.

The reproduction, with every arm and its numbers: `docs/adr036-refill/`. The
mechanism and the decision: ADR-036, amendment of 2026-12-11.

**What slaptain does.** Configured, with unmodified slapd (ADR-036):

- A data directory found empty at pod start gets a marker. At a later start, a
  marked database that is still held read-only is wiped, data and journal,
  and refilled from empty; the marker goes once the database is released.
  Measured on a three-site mesh: a pod killed mid-refill came back complete,
  four runs out of four.
- While held, the data database refuses the replication identities, so a
  peer's fallback full refresh gets an error (`noSuchObject`) instead of a
  short list, and deletes nothing. Measured: in the harness 3 of 3 runs, peers
  intact; on the mesh, peers were refused and deleted nothing.
- While held, the database runs synced (`olcDbNoSync` off), so a released copy
  is on disk.

**What to avoid where slaptain cannot help.**

- *Releasing a held pod by hand while it is still refilling* (the
  `olcReadOnly: FALSE` runbook). The release is what tells slaptain the copy
  is complete; after it, a stop no longer wipes. Release by hand only when the
  hold reason says witnesses are missing, never on `Behind`, and only once the
  pod's entry count matches its peers.
- *Running without the fix.* An operator or init image that predates it has
  no marker and no hold ACL. Avoid stopping a pod that carries an
  authorship hold until it is released.
- *A journal without a checkpoint* is what turns one pod's loss into the
  whole cluster's. slaptain's hold ACL covers it; a hand-built deployment of
  slapd does not.

This meets the previous sections: the restart that comes after a refill is
also a route into
[slapd crashes at every start while a journal has no `minCSN`](#slapd-crashes-at-every-start-while-a-journal-has-no-mincsn),
and the startup generation is the one described in
[`contextCSN` can be wrong when slapd did not shut down cleanly](#contextcsn-can-be-wrong-when-slapd-did-not-shut-down-cleanly).

## A volume written by another OpenLDAP version is reported as corrupt

**What you see.** A 2.6 slapd on a volume written by 2.7 crashloops with
`MDB_INVALID ... Restore from backup!`, though the volume is healthy.

**Why.** LMDB 1.0 changed the on-disk format; the older reader stops before
it can report a version mismatch.

**What slaptain does.** Documented. The image selector keeps the image pair
matched to the volume's format (ADR-040), and the migration path between
formats is a dump and reload (`docs/OPENLDAP-VERSIONS.md`). A check before
slapd starts that names the format instead of slapd's message is decided
(ADR-041) and not built yet.
