---
id: 74
title: "ITS#9398 stale-cookie storm on OpenLDAP 2.7.1 (filed upstream in 2020, still open)"
state: open
labels: []
created: 2026-10-04
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #74 ITS#9398 stale-cookie storm on OpenLDAP 2.7.1 (filed upstream in 2020, still open)

ADR-021 adopted 2.7.1 specifically because ITS#9580 is fixed in no 2.6.x
release. On 2026-10-03 the `dataloss_recovery` spec's no-storm assertion fired
on **2.7.1**, on a three-site mesh: 5991 `sync cookie is stale` lines on
`slapd-0`, 0 on the other two, against a limit of 50.

Mechanism, from the provider's own log:

```
syncprov_op_search: got a persistent search with a
  cookie=rid=001,sid=066,csn=…#065…;…#066…;20261003140300…#067#…;20261003135937…#0c9#…
syncprov_op_search: consumer not within recorded mincsn
  for DB's mincsn=20261003144533.051273Z#000000#065#000000
SEARCH RESULT tag=101 err=4096 … text=sync cookie is stale
```

The spec wipes `slapd-0`'s PVCs, so its accesslog refills from scratch and its
`mincsn` starts at the recovery moment. The consumers' cookies still carry SIDs
`067` and `0c9`, last written ~50 minutes earlier — **dormant SIDs**. Provider
answers stale, consumer full-refreshes, loop.

This is the dormancy shape ADR-008's 2026-09-11 amendment describes and that
ADR-021 expected 2.7 to resolve. Two facts bound it: the identical spec
**passed** on the same code and images in an earlier run the same day, and the
failing run was a *second* destructive pass over a mesh that had been standing
for ~50 minutes — outside the one-pass-per-setup envelope the suite assumes.

So the open question is not whether slaptain is wrong but whether ADR-021's
premise is complete: is ITS#9580 fixed in 2.7.1 for the dormant-SID case, or
only for the case the upstream ticket describes? Found during ADR-031 Phase 8
validation and deliberately **not** acted on there — weakening an ADR-021 guard
on a single observation would be exactly the wrong move. It belongs to ADR-021
and ADR-008.

**Second observation, 2026-10-03, and it refutes the bounding above.** It fired
again on 2.7.1 on a **fresh** mesh — first run after setup, not a second
destructive pass, no accumulated dormancy. 3911 lines, and still producing
~20/s **25 minutes** after the event, connection ids past 324 000: a persistent
hot loop, not a settling transient. Provider-side on the recovered pod,
answering remote consumers binding as `cn=repl-<db>,cn=slaptain-auth` from the
other two sites.

So the "outside the suite's one-pass envelope" explanation does not survive. The
open question sharpens to: **is the 2.7.1 fix for ITS#9580 simply absent for the
PVC-loss-on-a-mesh case?** The spec's own text says 2.7.1 "should be ~0
everywhere", and on this evidence it is not.

**ANSWERED, and the question was built on a wrong attribution.** There is no
2.7.1 fix to be absent: this failure is ITS#9398, not ITS#9580, and it is fixed
in no release of either line. 2.7 was never going to make it "~0 everywhere".
What addresses it is the accesslog `syncprov-checkpoint` that 0.5.0 turns on by
default, on both version lines.

Ruled out as a cause, with evidence: the ADR-031 RID ledger. The consumers' RIDs
for the recovered site never changed — sites 2 and 3 both held
`external/site-1/0 = 1` from start to finish — and the renumbering happened only
in the recovered site's *outbound* direction, which is not the side issuing
these cookies.

**Root cause found, and it is upstream's ITS#9398 — see
`docs/ITS-9398-REPRODUCTION.md`.** Filed by a maintainer in 2020, still
UNCONFIRMED, its intended fix blocked behind the suspended ITS#9225. We spent
weeks citing ITS#9580, which is a different ticket; the FIXME comments we were
reading sit in code *that* ticket added. Upstream documents nowhere that the log
DB needs a `syncprov-checkpoint`, and its own regression fixtures omit it.
Impact is resource exhaustion, not data loss: measured on a live mesh, entries
still reach all nine pods because the consumer's fallback full refresh succeeds
— it is the delta optimisation that is gone, at ~1400 full-DIT refreshes per
second per consumer. It is
not a dormancy artefact, not data loss, and not ours. On a delta-syncrepl log
DB, `minCSN` is written to disk eagerly while `contextCSN` is written **only by
a syncprov checkpoint** — and no delta-syncrepl guide tells you to configure one
on the log DB, so slaptain does not. The on-disk invariant is therefore violated
from the first write onward on a perfectly healthy node, invisibly, and **any
unclean stop makes it permanent**: `write, write, SIGKILL, start` reproduces it
on two servers with no fault injection. `SIGTERM` is safe, because
`syncprov_db_close` checkpoints — which is why routine restarts never show it
and why it looked random.

**For slaptain, three options, none yet taken** (see also the heartbeat note
below):

1. `syncprov-checkpoint 1 1` on every accesslog DB. Proven to close it, but
   `100 5` was proven *not* to — a batched checkpoint is a lottery — so the
   sound setting costs a `contextCSN` write per operation on a write-heavy
   database.
2. Detect and cure: the operator can read the invariant per log DB per pod, and
   the cure is one write from the server whose serverID is missing. Cheap to
   detect; the cure needs that *specific* node to write, which the operator
   cannot arrange cross-site (ADR-026 R2 forbids the fan-out).
3. **Make every serverID write periodically.** That is ADR-008's deferred
   heartbeat, and its deferral rested on ITS#9580 being fixed in 2.7 — a premise
   this work refutes. The case should be reopened on the new evidence.

**Earlier characterisation, superseded in its causal account but not in its
observations:** The
invariant is now known and is nothing to do with data loss, dormancy or
Kubernetes: *on a delta-syncrepl provider, the log DB's `minCSN` names a
serverID its `contextCSN` does not contain*. Every consumer is then told the
cookie is stale on every connection, forever, and retries with no backoff.
Proven by removal: three sites unnecessary, losing `/data` or `/config`
unnecessary, dormancy unnecessary. Proven sufficient: two LDAP adds that
restored the missing SIDs ended a 22-minute storm within 90 s. Mechanism traced
to `syncprov.c:3320` (trim the cookie against `contextCSN`) versus `:3480`
(validate it against `minCSN`), with the two sets permitted to differ — and all
line references verified against the 2.7.1 tree.

**Still unproven:** that it predates ADR-031. Nobody has run the PVC-loss
scenario on a multi-site mesh under the pre-ADR-031 scheme, so "pre-existing" is
the reasonable reading rather than a demonstrated one. **A baseline run on
`v0.2.2` would settle it in one pass** and is the cheapest next step.

**Then:** reproduce deliberately and control the dormancy variable, rather than
taking it as a side effect of whichever spec happens to wipe a PVC.
