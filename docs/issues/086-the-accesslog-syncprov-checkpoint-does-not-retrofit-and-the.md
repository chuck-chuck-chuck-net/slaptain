---
id: 86
title: "The accesslog syncprov checkpoint does not retrofit, and the data DB has no default at all"
state: open
labels: []
created: 2026-10-31
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #86 The accesslog syncprov checkpoint does not retrofit, and the data DB has no default at all

Two findings from one observation, 2026-10-31, pointing in opposite directions.
Both have since been answered: the first is a diagnosed defect waiting for its
fix, the second a design question ADR-045 decided.

**Observed.** Two clusters on one lab Kubernetes cluster, same operator build,
same `SlapdDatabase` shape — one created 2026-10-13 under a pre-0.5.0
operator, one created 2026-10-31 under 0.5.0. Read from `cn=config` on both:

| | data DB (`dc=example,dc=org`) | accesslog DB (`cn=accesslog-<db>`) |
|---|---|---|
| older cluster | `olcSpCheckpoint: 500 15` (set in the CR) | **absent** |
| newer cluster | absent | `olcSpCheckpoint: 1 1` |

Exactly inverted, and neither CR sets `accesslogSyncprovCheckpoint`.

## 1. Defect, diagnosed 2026-11-07: the checkpoint never converges onto an accesslog overlay that already exists

**Fix this next.** Not urgent to the hour — the one measurement harness that
trips over it carries a workaround — but every accesslog overlay created before
the `1 1` default shipped still has no checkpoint, and nothing the operator does
will ever give it one. That is the ITS#9398 exposure the default exists to
close, left open on exactly the population the convergence code was written for.

**Mechanism, source-confirmed.** `ensureAccesslogSyncprovCheckpoint`
(`slapddatabase_controller.go:2285`) builds the overlay DN as
`"olcOverlay=syncprov," + dbDN` and base-searches it. slapd assigns an ordering
index on the ADD and stores the entry as `olcOverlay={0}syncprov,<dbDN>`; it
accepts the unindexed form as an ADD target and refuses it as a search base,
answering `No such object (32)` with `matchedDN: <dbDN>`. The handler reads that
code as *"the overlay is not there yet, the next pass creates it with the
checkpoint in the ADD"* and returns nil. The function therefore returns success,
writes nothing and logs nothing, on every accesslog overlay that exists.

**Measured, 2026-11-07**, on a 2.6 cluster with two providers and four
consumers. `accesslogSyncprovCheckpoint: "none"` was applied; the CR read back
`none`, the operator log carried neither `converging accesslog syncprov
checkpoint` nor `removing accesslog syncprov checkpoint` across the whole
reconcile window, and the live attribute was unchanged on both providers before
and after a rolling restart. In the same reconcile the **data** database
converged and said so (`removing overlay attribute dn=olcOverlay={0}syncprov,…
attr=olcSpCheckpoint`). Two attributes, two overlays, one reconcile: one
converged and one silently skipped — which is what pointed at the DN rather than
at the plumbing. Confirmed directly by two base searches against the same pod:
the constructed DN refuses, the indexed DN returns the entry.

The rest of the chain is sound and never reached: `noneSentinel` and
`desiredAccesslogSyncprovCheckpoint` resolve `"none"` to `""`, and
`planOverlayAttr` maps `want == ""` with a live value to `overlayAttrRemove`.

**Why it stayed invisible.** The ADD at `:2258` uses the same constructed DN and
works, so a freshly created overlay takes its checkpoint from the creation
request and looks entirely correct. Only the path for overlays that already
exist is dead. A reader of the CR cannot tell the difference — the field reads
as the default, and the default is not in force — and nothing reports it:
`csn-convergence` stays green, and the storm predicate (`minCSN` above
`contextCSN`) only becomes visible after an unclean death. The cluster in the
table above carried `1 1` because its overlay was created afterwards; the bug
was hidden by the cluster being new. How much of the installed base is affected
is **not established**: it depends entirely on whether a given overlay predates
the default.

### Shape of a fix

Resolve the DN, never construct it — which the data path next door already does
(`ensureSyncprovTunables`, `:1424-1434`: one-level search for
`(objectClass=olcSyncProvConfig)`, then `overlayDN := sr.Entries[0].DN`, with a
comment saying in so many words that the `{N}` prefix is slapd's to assign).

Cheaper here than there: `reconcileAccesslogDB` **already** reads the log DB's
children one level down (`:2220-2237`) and walks their object classes to compute
`hasSyncprov`, so the real DN is in hand. Capture it in that loop and pass it in,
and `ensureAccesslogSyncprovCheckpoint` loses its search, its DN construction and
its `NoSuchObject` branch together — keeping the "one search, at most one write"
its own doc comment promises, which a second search would quietly break. The
empty case becomes "no syncprov child", which is a different fact from "the
server did not recognise the name I built"; today they are the same code.

Leave the ADD at `:2258` alone. It works, and it is the only reason any cluster
has a checkpoint at all — but it is the source of the asymmetry that made this
hard to see, and a comment there naming it is cheap.

**The CRD field doc asserts the thing that does not happen**, and the fix owns
correcting it. `accesslogSyncprovCheckpoint`'s comment
(`slapddatabase_types.go:186-189`) reads *"Converged on every reconcile, so the
default reaches accesslog overlays that already exist — which is every one of
them, since the attribute has never been written before."* Every clause of that
is what the field was designed to do and none of it is in force. It is a public
API doc, and `kubectl explain` is what people read (ADR-039), so it is also one
more reason the defect reads as healthy: a reader who checks the documentation
is told the retrofit happened.

**Red first, and a mock will not do it.** A mocked connection answers whatever
DN it is asked for. The spec has to run against a real slapd whose overlay
**already exists**: create the overlay, *then* change the desired value, *then*
assert the live attribute moved. `tests/e2e/sessionlog_test.go:174` already
asserts every log DB carries an `olcSpCheckpoint` whose ops half is 1 — green,
and toothless here, because the fixture's overlays were created by the ADD path
that works. It is the create-and-assert-in-one-pass case, which is exactly the
case that cannot fail.

**How it was found**, for whoever writes that spec: not by reading the operator.
A measurement harness put a cluster into a declared posture and verified it by
two routes that fail differently — the CR read back, and the live `cn=config` on
every provider. The first passed, the second refused. A CR read-back proves the
API server took the value and says nothing about whether slapd has it.

**Workaround in force, to be removed by the fix.** The slapload harness writes
the attribute itself, resolving the overlay DN by search and reading it back off
every provider. It deliberately leaves the data DB checkpoint and the sessionlog
alone, which the operator does converge and where a second writer would race it.
Recorded on that side as a workaround rather than as a design, so that this fix
deletes it instead of someone finding it years later and wondering why a load
harness writes server configuration.

**Repairing an already-deployed overlay by hand is not automatically benign.**
Rewriting `olcAccessLogPurge` on a running server has produced a SIGSEGV in this
environment (its own entry above), so treat a live `cn=config` write on a
provider as a hazard: one pod at a time, readiness checked between. With that
said, writing `olcSpCheckpoint` to the overlay's real DN as the config identity
was observed once on two providers under load, accepted, with neither pod
restarting. One observation, not a safety claim.

## 2. Design question — answered by ADR-045, 2026-11-07

`syncprovCheckpoint` — the **data** database's — has **no default**, and slapd's
own default is no checkpointing at all. The question was whether slaptain should
have an opinion here at all. **It should: ADR-045 defaults it to `100 10`.**

Two of the three objections raised here did not survive the research and are
corrected rather than left standing:

- the write amplification is not ADR-037's. `syncprov_checkpoint` sets
  `o_dont_replicate = 1` and `accesslog_response` skips such operations
  (`accesslog.c:1659-1661`), so a data-database checkpoint never reaches the
  accesslog environment at all;
- changing the default later is not ADR-040 decision 8's forced migration. The
  attribute is converged per pod (ADR-024 R4), so a move rewrites one value on
  one entry per pod.

The third — the unexplained asymmetry with the accesslog database's `1 1` — has
an answer, and it is the ADR's central one: `contextCSN` reaches disk by a third
path the log database structurally lacks, so the two failures differ in kind.

**ADR-045 R1 is not blocked by finding 1.** That defect is the accesslog path
constructing a DN slapd refuses to search; the data database's checkpoint
resolves its overlay DN from the server and converges on every reconcile, so a
`100 10` default reaches existing overlays on existing clusters. The two fixes
are independent and want separate commits.
