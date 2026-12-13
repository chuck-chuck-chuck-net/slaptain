---
id: 62
title: "PRIORITY RAISED: the big-DIT initial-sync e2e"
state: open
labels: []
created: 2026-09-14
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #62 PRIORITY RAISED: the big-DIT initial-sync e2e

Deferred twice; the tax keeps arriving. A >500-entry (now: multi-second
refresh-window) initial full sync exercises exactly the long refresh phases
where the timeout= freeze had its collision window, on top of its original
purpose (the sizelimit class). E2E_SCALE seeds entries into a LIVE mesh (small
deltas); this lane must instead create a FRESH consumer against a populated
provider — pod-recreate or bootstrapFrom against a big artifact. It is also the
lane that would calibrate the restore specs' `workingStall` budget, which is
currently ~19 µs/entry extrapolated rather than measured against a DIT big
enough to matter (see the liveness entry above). Next e2e
investment, before further replication-path changes.

**Second consumer, 2026-09-14 — an unmeasured number is now user-visible.**
`DataPresent` was extended to the read-only fleet (ADR-025 D5 amendment), so an
RO pod doing a legitimate initial sync makes the condition read
`False/DataMissingOnReadOnlyPods` until that sync completes. On fixture-sized
data that is seconds; **on a production-sized DIT nobody has measured it**, and
the answer decides whether the reason needs a documented "expected during RO
bring-up" caveat, an alerting-delay recommendation, or nothing at all. This lane
is what produces the number: stand up a populated provider, add an RO replica,
and time the window from the condition's own transitions. The same run answers
the older question — how long a fresh consumer's refresh phase actually is —
against the same fixture.

**Third consumer, 2026-09-15 — the number is now a budget in `tests/e2e.sh`.**
The post-suite `check_data_present_every_site` gate got reason-aware budgets:
60 s for every reason that is never legitimately transient after a completed
suite (`GlueSuffix`, `DataMissingOnPods`, `DataMissing`, `NoDataYet`,
`NoReachablePod`, an absent or unrecognised one), 600 s for
`DataMissingOnReadOnlyPods`, overridable as `E2E_DATAPRESENT_TIMEOUT` /
`E2E_DATAPRESENT_RO_TIMEOUT`. **The 600 s is a guess and is labelled as one in
the script**, for exactly the reason this entry exists: fixture-sized numbers
are all anybody has. Measured on a single-site lab on 2026-09-15, forcing the
shape by wiping the RO pod's data PVC behind an egress NetworkPolicy that
denied its syncrepl: the condition read `False/DataMissingOnReadOnlyPods`
within 5 s of the pod coming up empty, stayed False for as long as the block
stood (78 s, bounded only by when it was lifted — a broken replica does not
self-heal, so the fuse does end in a failure), and returned to
`True/RootEntryVisible` **18 s** after the block was removed. 600 s is ~33x
that, on a DIT of a few dozen entries. This lane replaces the guess with a
number; until then, raise the env var rather than trusting the default on a
fixture that has grown.

**Fourth consumer, 2026-09-28 — a probe threshold now depends on it.** ADR-030
gives the slapd container a `startupProbe` with a 300 s budget, sized to "far
beyond any fixture" because that is all the evidence there is: every e2e pod
opens a few-dozen-entry LMDB, and `E2E_SCALE` seeds into a LIVE mesh rather than
opening a big one cold. How long slapd takes to answer its first LDAP request on
a production-sized LMDB is unmeasured, and the consequence of guessing low is
sharper than for the other three consumers: under `OrderedReady` a pod-0 that
never reaches Ready means pod-1 is never created, so the cluster does not form
at all. Fixture-sized measurement for scale: 3-5 s from container start to Ready
across all twelve pods of the three-site lab, i.e. ~60-100x headroom on a DIT of
a few dozen entries. This lane produces the number that matters.

A second finding from the same session, worth more than the budget: the gate
now **pokes** each pending `SlapdDatabase` with an annotation every 30 s,
because `DataPresent` is phase-neutral observability and a healthy database
reconciles on the 5-minute `databaseResyncInterval` floor. Without that, a
`False` that had already healed could sit in status for up to five minutes with
nothing wrong anywhere — so any budget shorter than five minutes would have
been measuring condition staleness, not cluster state. Anything else that
gates on a `SlapdDatabase` condition from outside the operator inherits the
same problem.

---
