---
id: 84
title: "OpenLDAP 2.7.1 segfaults reliably under load testing — ITS#10597, almost certainly, and shipped fixed in 2.7.2"
state: open
labels: []
created: 2026-10-29
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #84 OpenLDAP 2.7.1 segfaults reliably under load testing — ITS#10597, almost certainly, and shipped fixed in 2.7.2

**Update 2026-10-29.** This has a name, and the default moved to 2.7.2, which
carries its fix. The identification is strong but **not confirmed**: the arms
have not been re-run on 2.7.2 and no stack was ever captured.

ITS#10597, "slapo-accesslog handling of per-op info state": the overlay freed a
shared `entryUUID` from a path **non-write** operations reach via `goto skip`
before taking `li_op_rmutex`, while writes take it properly. Concurrent
searches against a provider carrying an accesslog double-free it. The reporter
measured 10 SIGSEGVs in 30 minutes unpatched and 0 after. Present in 2.7.0,
2.7.1, 2.6.14 and 2.6.15; fixed in 2.7.2 and 2.6.16.

Everything matches: the right versions, the accesslog overlay present, a
read-dominated workload (0.3 % writes), a reliable crash under sustained load.

**And we had already written it down.** ADR-037's option-A section says purge
pacing is *"blocked on upstream: measuring it needs read-heavy load against
2.7.x, which frees a shared entryUUID from an unlocked path (ITS#10597)"*. The
explanation was in this repository while this entry called the crashes
unexplained — two records, one fact, no link between them.

**Three consequences:**

1. **The bearing on ADR-040 decision 8 is gone.** The amendment held 2.7 as
   the default on the argument that ITS#10597 was *"temporary and
   self-resolving (2.7.2, inside the same format line, no migration)"*. 2.7.2
   released 2026-10-21, five days before v0.5.0. The trade was called
   correctly and this entry no longer weighs against it.
2. **ADR-037 option A is unblocked.** The pacing measurement was parked
   *"until a release carries the fix"*. It does now, on a stock build rather
   than a custom one nobody deploys.
3. **The 2.6 scale-down SIGSEGV below is NOT this bug** — that image is 2.6.10,
   which predates ITS#10597's introduction in 2.6.14.

**What is left of this entry:** re-run the load arm on 2.7.2. If it is clean,
the identification holds and this closes. If it is not, there is a second
crash and the material below still applies.

---

## The original entry, as written 2026-10-26


Observed 2026-10-25 during load-tooling work: 2.7.1 segfaults quite reliably
under test load, and the measurement arms moved back to the `-ol26` 2.6.10 pair
as a result. **Not investigated** — deliberately deferred, because that session
was building load tooling rather than debugging slapd. No core, no stack, no
isolated arm, no statement of which operation mix triggers it.

Recorded because the detail is perishable and because it is **material to
ADR-040 decision 8**, which holds OpenLDAP 2.7 as the default on the argument
that ITS#10597 is temporary and self-resolving (fixed in 2.7.2, inside the same
storage-format line, no migration) while a move to 2.6 would be a permanent
migration — the wrong trade, since whoever takes the default never migrates.

A reproducible segfault under load is a different fact from a known upstream
bug with a fix in flight, and it was not in that pricing. It does not reverse
the decision on its own — an uncharacterised crash is not a comparable to a
read ITS — but the decision was taken on a balance that now has an unweighed
term on one side.

**And it may not be a 2.7-specific fact.** The entry below records a SIGSEGV on
**2.6** (`-ol26src`) with a demonstrated trigger: `olcAccessLogPurge` rewritten
while that database's purge was running. Before weighing this against ADR-040
decision 8, check whether the 2.7.1 crashes correlate with purges, with
rotation being on, or with scale events — if they do, these are one defect with
two version labels, and this entry's bearing on the default-version decision
evaporates.

## Shape of a fix (not written)

- Capture one under the `-asan` image before the detail erodes
  (`docs/DEBUG-IMAGES.md`): libasan names an invalid free or use-after-free at
  the moment it happens, and the in-process symbolizer works in the distroless
  image.
- Record the operation mix, the offered rate and whether the pod was purging —
  the three things that would let anyone else reproduce it.
- Then, and only then, revisit ADR-040 decision 8 with it weighed.
