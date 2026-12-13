---
id: 38
title: "Cross-site recovery after a pod-IP change: the bottleneck is downstream of discovery"
state: open
labels: []
created: 2026-08-26
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #38 Cross-site recovery after a pod-IP change: the bottleneck is downstream of discovery

## 2026-09-28: it is also the dominant term in e2e wall-clock, and it varies 50x

Two full three-site runs an hour apart, same code, same gates, same 98/99:
**953 s and 1352 s**. The 42 % swing is almost entirely this entry. Per-spec:

| spec | run A | run B |
|---|---|---|
| resilience, simultaneous restart of all pods | 5 s | **4m20s** |
| resilience, one pod restarted | 5 s | **45 s** |

4m20s is inside the 130-268 s band this entry already records. The *5 s* readings
are the anomaly: they mean Kubernetes happened to give the pods back their
previous IPs, so no peer had anything to rediscover. Nothing in the fixture
controls that, so any single measurement of "how long does a restart cost" is a
coin flip between ~5 s and ~5 min.

Two consequences worth keeping:

- **A runtime regression hunt should start here.** The obvious suspects for a
  suite that got 400 s slower — a new probe, a new condition, an added wait —
  were all wrong; the answer was IPAM luck in one spec. Comparing per-spec
  `• [N seconds]` lines finds it in a minute, where comparing totals does not.
- **A live demo should not restart a pod and expect cross-site convergence.**
  On the unlucky side of that coin it is five minutes of nothing happening.

A third, smaller confound from the same comparison, unrelated to this entry:
Ginkgo's seed changes the spec order, and `job-lease`'s "no terminated pod holds
a slapd PVC" check landed straight after the `replicated restore` specs in one
run (90 s waiting for their Job pods to be reaped) and after a quiet spec in the
other (0.02 s). Both pass; the budget is doing its job. It is a reminder that
this suite's specs share one cluster and its timings are not independent.


Supersedes the earlier item "Peer address discovery has no vote in the requeue
decision", whose premise **measurement refuted**.

Under ADR-016 pod-routed transport, replacing a pod invalidates every peer's syncrepl
addresses and recovery takes minutes. The theory was that peer address discovery rides
on the 60 s `csnCheckInterval` and cannot ask for anything faster. That was
implemented — a 15 s discovery cadence decoupled from CSN monitoring, plus a 3 s
settle-tightening while the observed address set is still changing — and measured on
three pod-routed sites:

| build | full site restart | single pod |
|---|---|---|
| baseline | 146 s, 353 s, 308 s | 31 s, 6 s |
| decoupled cadence | 189 s, 360 s, 145 s | 75 s, 34 s |

Indistinguishable, with the mechanism verifiably firing (15 s reconcile spacing,
discovery-only passes logged). Reverted (`e692190`); implementation preserved in
`11dc2c4` if it is ever wanted as a component of a real fix.

A decomposition trace of one full-restart recovery:

    t+7s    siteA Ready with new pod IPs
    t+148s  siteB's status carries all the new IPs
    t+289s  a siteA write is visible on siteB
    t+432s  siteB's syncrepl stanzas name the new IPs

**The dominant term is downstream of discovery and is still unidentified** —
stanza-rewrite scheduling, or slapd's own consumer reconnect. The trace is also
internally inconsistent (stanzas appearing to be rewritten *after* the write was
already replicating), and the probe that produced the stanza timing was unreliable:
siteB names one provider per peer, so an "all IPs present" check can never pass.

**Next step for whoever takes this: instrument the stanza-rewrite path, do not tune
another interval.** Specifically, timestamp (a) the `SlapdCluster` status write
carrying new addresses, (b) the `SlapdDatabase` reconcile that consumes it, (c) the
`olcSyncRepl` modify landing on each pod, and (d) the consumer's first successful
connection. Note the baseline spans 146-353 s, so any claim of improvement needs
distributions rather than single samples.

Worth checking early, because it would explain the gap: the `SlapdDatabase`
controller's requeue is 10 s only on *unmet preconditions*, and a pod whose database
reconcile fails is skipped for stanza writes entirely (the ADR-019 R8 stanza-deferral
fix). During a mass pod replacement, pods legitimately fail that reconcile for a
while — so stanza rewrites may be deferred for reasons unrelated to discovery.

---
