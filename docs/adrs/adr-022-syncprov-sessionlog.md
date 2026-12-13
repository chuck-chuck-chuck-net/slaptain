# ADR-022: The syncprov sessionlog belongs on the data database, and is on by default

**Status:** Accepted
**Date:** 2026-09-11

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **No accesslog database ever carries a session log (R1).** A log on a journal's syncprov
  would displace the minCSN guard for that journal's delta-sync consumers and trade a loud
  `REFRESH_REQUIRED` for silent under-replication. The e2e asserts the absence. This is our
  own conclusion from source reading and red-first evidence, not upstream's.
- **A delta-syncrepl data database takes its session log from its own journal, and nothing
  else** (ADR-056): `olcSpSessionlogSource` naming its accesslog, no `olcSpSessionlog`.
- **The init container sets it at every pod start** from the pod's own `slapd.d`, removing an
  in-memory `olcSpSessionlog` beside it in the same offline write. The operator writes neither
  attribute; slapd cannot change the source on a running server.
- **The CRD admits only the journal:** `syncprovSessionlogSource` only `Accesslog`,
  `syncprovSessionlog` only unset. The original tristate with its 5000-operation default (R2,
  R4) and the live convergence of R3 are withdrawn.
- **A database without a journal (`deltaSync: false`) gets no session log.**
- **The replay window is the journal's retention**, not an operation count; size the purge
  window with that in mind. A restarted pod can replay from the on-disk journal; a cookie that
  predates the purge still takes a full refresh.
- **Read-only replicas carry no syncprov and are untouched (R5).**
- **Rejected:** leaving the session log unset; an opt-in default-off field; a session log on
  the accesslog database's syncprov.
- **Status:** implemented with ADR-056; R1 asserted in e2e.
- **Open:** the in-memory log and its sizes return (ADR-056 decision 7) once the default
  image's OpenLDAP sets `olcSpSessionlogSource` live without fault.
- **Related:** ADR-001, ADR-003, ADR-008, ADR-019, ADR-021, ADR-034 (superseded), ADR-056.

## Context

Because an RFC 4533 refresh falls back to a present phase whenever the provider
cannot place the consumer's cookie, every such reconnect costs a walk of the whole
database — O(DB size), once per reconnecting consumer.

syncprov can skip that walk. With `olcSpSessionlog: <ops>` the overlay keeps the
last `<ops>` writes in memory — a CSN, an `entryUUID` and an operation tag each —
and replays them to a consumer whose cookie still sits inside the window. Cheap to
keep, cheap to serve.

We configure it nowhere, and OpenLDAP does not enable it by default. So every
provider we run takes the present-phase path for every reconnect whose cookie it
cannot place — and per the ADR-008 amendment of 2026-09-11 and ADR-021, that class
of reconnects is larger than it looks.

Two properties of the 2.6.13 implementation decide both the shape of this change
and where we must not apply it.

**The sessionlog bypasses the mincsn check entirely.** In `syncprov_op_search`
the branch chain is sessionlog-source → in-memory sessionlog → minCSN check →
`findcsn`, as mutually exclusive `else if`s (verified in 2.6.13, `syncprov.c`
~3395-3495). A successful replay therefore returns before either "sync cookie is
stale" emitter runs — the ITS#9059 (2020) fix. That is the benefit, and equally
the hazard: a replay that succeeds and hands over nothing useful looks, from the
consumer, exactly like being up to date.

**Its per-SID viability check does not under-approximate.**
`syncprov_play_sessionlog` (~2035-2051) treats an SID absent from the log as new
enough — correct, because an SID that wrote nothing inside the window has nothing
to replay. The mincsn path's equivalent decision lacks that property (ITS#9580,
and see ADR-021).
→ the sessionlog path is the better-behaved of the two, not merely the faster one.

## Options considered

**Leave it unset (OpenLDAP's default).** Rejected. Every unplaceable reconnect
pays a full present phase for nothing. The log costs a few hundred kilobytes of
provider memory; not having it costs an O(DB) scan per reconnect, on a mesh whose
reconnects are correlated — a rolling restart moves every consumer at once.

**Expose the field, default it off.** Rejected. The project is alpha (v0.0.x) and
our policy is best-config-by-default: a knob whose right value is "on, at a sane
size" for every deployment we can name does not earn an opt-in. Whoever wants
OpenLDAP's bare behaviour asks for it with `0`.

**`syncprov-sessionlog-source` (the accesslog-backed, persistent variant).**
Rejected for now. On paper it fixes the limitation below, because it survives a
restart. But it reads the change journal — the one artifact that is contaminated
or purged in exactly the scenarios where a persistent log would earn its keep (a
pod that has just been refreshed, a log that has just been purged). Revisit once
the accesslog's trustworthiness across those transitions is settled, not before.

**A sessionlog on the accesslog database's syncprov too.** Rejected — see R1. Part
of the decision, not an omission.

## Decision

**Every data database that gets a syncprov overlay gets an in-memory sessionlog,
default 5000 operations, sized by `spec.replication.syncprovSessionlog`. No
accesslog database ever gets one.**

- **R1 — Placement: the data DB's syncprov only. Never an accesslog DB's.** The
  load-bearing half of this ADR. Because the branch chain in
  `syncprov_op_search` is mutually exclusive, a sessionlog on a log DB's syncprov
  displaces the minCSN guard branch that protects that log's delta-sync consumers
  today. And a log DB's syncprov runs with `nopres` + `usehint` (ADR-019) against
  a database whose traffic is almost entirely overlay-written Adds plus purge
  Deletes, so a replay from it succeeds and carries nearly nothing — trading a
  loud `REFRESH_REQUIRED` for silent under-replication. The absence of the
  attribute there is a requirement, asserted in the e2e, not an oversight to tidy
  up later.

- **R2 — Tristate, no CRD default.** `spec.replication.syncprovSessionlog` is
  `*int32`: unset means the operator's default of 5000, `0` disables it (no
  attribute, and we remove an existing one), `>0` is that count verbatim. The
  default lives in the operator, not in a kubebuilder marker, so measurement can
  move it without a CRD migration — same reasoning as ADR-019 R10.

- **R3 — Converged on every reconcile.** We read `olcSpSessionlog` back from the
  overlay's own `{N}`-prefixed DN and write only on a difference: set at the
  overlay's creation, Replace on a change, Delete on disable. An overlay created
  by an operator predating this ADR must converge without being recreated —
  recreating a syncprov overlay is not free, and ADR-019's DN-reuse rule says
  don't churn a `cn=config` entry where an attribute write will do.

- **R4 — Default 5000 operations.** One entry is a CSN, an entryUUID and a tag;
  5000 of them stay well under a megabyte resident per provider database. Large
  enough to cover a rolling restart's reconnect window, small enough that nobody
  has to think about it. Unmeasured against a production write rate — if it is the
  wrong order of magnitude, R2 is why changing it is cheap.

- **R5 — Read-only replicas stay untouched.** RO consumer pods carry no syncprov
  overlay at all (`wantsSyncProv` requires `!readOnly`), so there is nothing to
  configure and no code path reaching them. Stated so nobody adds one for
  symmetry.

## Consequences

- A provider answers a reconnect whose cookie falls inside the window from
  memory: no present phase, no O(DB) scan, and — because the replay path returns
  before the mincsn branch — no exposure to ITS#9580's under-approximation for
  those reconnects.

- **It buys nothing after a provider restart.** The log lives in memory and
  starts empty, so a restarted pod answers its consumers' first reconnects from
  the present-phase path exactly as before — and a pod restart is the common
  Kubernetes reconnect cause. Partial hardening for an idle mesh's reconnects,
  then, not a fix for the dataloss-recovery storm. Do not read a green sessionlog
  assertion as coverage of that scenario.

- **The log wipes itself on refresh-phase traffic.** `syncprov_add_slog`
  (~1670-1685) discards the whole sessionlog on any operation carrying no CSN —
  deliberate contamination protection, since a CSN-less write cannot be replayed
  as a delta. Consequence: a pod that has just been fully refreshed cannot serve
  its own consumers from the sessionlog either. The benefit concentrates where the
  mesh is quiet and evaporates where it churns.

- No new Secret, no new RBAC, one optional CRD field. We write the attribute in
  the pass that already owns the overlay (`ensureSyncProvOverlay`), so no extra
  per-pod round trip.

- `slapo-syncprov(5)` still documents `sessionlog` as recording "all write
  operations (except Adds)" — stale since ITS#6503 (2011); 2.6.13 records every
  write carrying a CSN, Adds included. Noted because the man page would otherwise
  argue against sizing the log for an Add-heavy workload.

## Related

- ADR-003 — the operator owns all syncrepl configuration; this is one more
  attribute it owns rather than leaves to the image.
- ADR-008 (amended 2026-09-11) — what CSN comparison can and cannot observe. The
  reconnect classes this ADR cheapens are the ones that amendment explains are
  invisible from the provider side.
- ADR-019 — one accesslog per data database, and the `nopres`/`usehint` syncprov
  on each log. R1 is a direct consequence of that topology.
- ADR-021 — the mincsn under-approximation this path sidesteps.
- ADR-001 — idempotent convergence; R3 is the usual read-compare-write.

## References

- `slapo-syncprov(5)` — `olcSpSessionlog` / `sessionlog` and
  `sessionlog-source`:
  <https://www.openldap.org/software/man.cgi?query=slapo-syncprov>
  and its source at
  <https://git.openldap.org/openldap/openldap/-/raw/OPENLDAP_REL_ENG_2_6_13/doc/man/man5/slapo-syncprov.5>
- syncprov sources, `OPENLDAP_REL_ENG_2_6_13`:
  <https://git.openldap.org/openldap/openldap/-/raw/OPENLDAP_REL_ENG_2_6_13/servers/slapd/overlays/syncprov.c>
  - `syncprov_op_search` ~3395-3495 — the mutually exclusive
    sessionlog-source / sessionlog / minCSN / `findcsn` chain (R1)
  - `syncprov_play_sessionlog` ~2035-2051 — "SID not present == new enough"
  - `syncprov_add_slog` ~1670-1685 — the whole-log wipe on a CSN-less operation
- ITS#9059 — a successful sessionlog replay skips the mincsn/`findcsn` check:
  <https://bugs.openldap.org/show_bug.cgi?id=9059>
- ITS#9580 — the mincsn under-approximation:
  <https://bugs.openldap.org/show_bug.cgi?id=9580>
- ITS#6503 — sessionlog began recording Adds; the man page was not updated:
  <https://bugs.openldap.org/show_bug.cgi?id=6503>
- RFC 4533 — the LDAP Content Synchronization Operation; present and delete
  phases: <https://www.rfc-editor.org/rfc/rfc4533>

---

## Amendment (2026-10-04): this conclusion is ours, not upstream's

A documentation search on 2026-10-04 found **no upstream text stating that a
sessionlog on an accesslog DB is harmful**. What upstream actually documents is
a narrower, different rule: `syncprov-sessionlog` and
`syncprov-sessionlog-source` are mutually exclusive (`slapo-syncprov(5)`).

The decision here stands — it rests on this project's own source reading and
red-first evidence, which is recorded above. Only the provenance needs
correcting: wherever this reads as though upstream says so, it does not. We say
so, and we should defend it on our own evidence.

## Amendment, 2026-10-15: the session log may come from the accesslog — opt-in, startup-only

The Options rejected `syncprov-sessionlog-source` "for now", on the grounds that
the journal it reads is the artifact that is purged or contaminated in exactly
the scenarios a persistent log would pay for. That reservation stands as a
reason not to default it; it is no longer a reason to make it unreachable.
ADR-034 ships it as `spec.replication.syncprovSessionlogSource: Accesslog` on
`SlapdDatabase`.

**What does not change.** R1 is untouched: no accesslog database ever gets a
session log of its own, and the e2e still asserts the attribute's absence
there. Being the *source* of the data database's log is a different attribute
(`olcSpSessionlogSource`, not `olcSpSessionlog`) on a different database (the
data DB's syncprov overlay, not the journal's) — a configuration that makes
syncprov read the journal, not one that gives the journal a log. A session log
on the journal would still displace the minCSN guard for the journal's own
delta-sync consumers, which is what R1 forbids and why these two readings must
not be allowed to blur.

**What is new.**

- The data database's session log has two possible homes, and they are
  **exclusive**: `Accesslog` requires `syncprovSessionlog` unset or `0`, refused
  by a CRD validation rule. slapd calls the combination "wasteful operation" in
  its own parser, and the operator never constructs it — the converger exchanges
  the two in a single offline write (ADR-034's handover amendment), so no pod
  ever reads a configuration carrying both.
- The default is unchanged. Unset still means the in-memory log at 5000
  operations (R2, R4); the source is asked for, never inherited.
- It is **startup-only**. `olcSpSessionlogSource` cannot be written to a running
  slapd at all — the double free in ADR-034's Context — so R3's
  "converged on every reconcile" does not extend to it. The init container
  converges it offline at pod start, the operator reports divergence as
  `StartupConfigConverged`, and an edit takes effect at the pod's next restart.
  Between the edit and that restart the in-memory log stays exactly where it is:
  the database always has exactly one session log, never none.

**The consequence a user has to understand: the replay window changes units.**
The in-memory log's window is an operation count — the last 5000 writes,
whatever span of time that happens to be. A sourced log's window is the
journal's retention, i.e. `spec.replication.accesslogPurge`, seven days by
default. Which of the two is larger is a property of the write rate and nothing
else: a quiet database gains enormously, a busy one may find seven days of
journal covering fewer operations than 5000 — or vastly more. Size the purge
window deliberately before relying on it, and read `docs/TUNING.md`'s journal
arithmetic as sizing the replay window too, not only the volume.

This also retires, for a database that opts in, the Consequence above that the
log "buys nothing after a provider restart": the journal is on disk and a
restarted pod can replay from it immediately. That is the whole reason the
feature was wanted — and the reason the original reservation survives as a
reservation rather than a prohibition: the journal is still purged, and a
consumer whose cookie predates the purge still takes a full refresh.

## Amendment, 2026-12-10: a delta-syncrepl database takes its journal, and nothing else

ADR-056 replaces the choice. Every delta-syncrepl data database takes its
session log from its own journal (`olcSpSessionlogSource`); the init container
sets it at every pod start from the pod's own `slapd.d` and removes an
in-memory `olcSpSessionlog` beside it in the same offline write, and the
operator writes neither attribute. `syncprovSessionlogSource` admits only
`Accesslog` and `syncprovSessionlog` only unset, because slapd cannot change
the source on a running server and every mechanism for changing it was a
source of states nobody declared (ADR-056 Context). A database without a
journal (`deltaSync: false`) gets no session log.

The in-memory log, and the sizes, return with ADR-056 decision 7: when the
OpenLDAP release slaptain's default image is built from sets
`olcSpSessionlogSource` live without fault, both values become ordinary
converged attributes again.

**What does not change:** R1. No accesslog database carries a session log, and
the e2e still asserts it. The amendment of 2026-10-15's point about the replay
window changing units holds for every delta-syncrepl database now, not only
for one that opted in.
