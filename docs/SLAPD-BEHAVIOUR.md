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

## A `cn=config` write can stop the whole server for minutes

**What you see.** A pod stops answering every LDAP operation, including its
own readiness probe, for 10 to 30 minutes, then recovers by itself. It
happens right after the operator writes that pod's configuration (a stanza
change, a password rotation, a new index), and it happens when a replication
consumer of that pod disappeared shortly before.

**Why.** Every `cn=config` write makes slapd pause: it stops taking new work
and waits until every running operation has finished. A thread that is
sending changes to a consumer that disappeared without its connection being
closed (its node lost power, a network partition dropped the close) waits
for the socket with no limit, because slapd's `olcWriteTimeout` defaults to
0. The pause waits for that thread, and the thread waits until TCP gives up
on the connection, which takes 13 to 30 minutes with Linux defaults.

**What slaptain does.** Documented. `olcWriteTimeout` stays at slapd's
default: any value would also cut a live consumer that stops reading for a
while (for example while it purges its own accesslog), so it would have to be
sized per deployment.

**Experimental mitigation:** `SlapdCluster.spec.configWriteGuard.enabled`.
Before writing a pod's configuration, the operator reads that pod's
`cn=Monitor`; while a replication connection waits to write to an address no
current peer has, it holds the write and reports `ConfigWritesHeld` on the
SlapdDatabase. It does not catch a partition, where the peer's address still
exists. See ADR-002 (amendment of 2026-12-05).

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

**Why.** A live modify of `olcDbMaxSize` or `olcDbEnvFlags` crashes slapd, and
a live write of `olcSpSessionlogSource` frees memory twice (ADR-024, ADR-034).

**What slaptain does.** Configured around: those values are set when a
database is created, or converged offline by the init container at pod start
(ADR-034), and a divergence is reported as `RestartRequired` rather than
written live.

## `contextCSN` can be stale after an unclean stop

**What you see.** After a pod is killed, its advertised `contextCSN` is behind
its data, or regenerated ahead of it.

**Why.** slapd writes a database's `contextCSN` to disk only at a syncprov
checkpoint or a clean shutdown, and back-mdb skips the startup scan that
would repair it (ADR-045).

**What slaptain does.** Configured: every replicated data database's syncprov
checkpoint defaults to `100 10` (ADR-045). A database that does not replicate
gets none.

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
