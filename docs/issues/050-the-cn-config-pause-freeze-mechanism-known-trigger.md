---
id: 50
title: "The `cn=config` pause freeze: mechanism known, trigger unreproduced"
state: open
labels: []
created: 2026-09-16
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #50 The `cn=config` pause freeze: mechanism known, trigger unreproduced

**Status, 2026-12-06: reproduced, and bounded by a setting.** The state that
arms it is the one the last paragraph of "What is NOT known" guessed at: a
provider thread waiting to send to a consumer that no longer reads
(`slapd_wait_writer`, `daemon.c`), which waits without limit while
`olcWriteTimeout` is 0. Reproduced on a three-site mesh by cutting one site's
links: 314 s frozen at timeout 0, 45.5 s with 60 s in force.
`SlapdCluster.spec.tuning.writeTimeout` sets the timeout, converged live since
ADR-056, no default (ADR-002, amendment of 2026-12-06;
`docs/SLAPD-BEHAVIOUR.md`). What stays open here:

- the liveness assertion class below is still unbuilt;
- a consumer stalled by its own accesslog purge, a slow ordinary client and
  values other than 60 s are unmeasured;
- a pod vanishing with its node is unmeasured. A pod replacement alone leaves
  no half-open session (ten replacements, 0 of 160 sockets left on any peer);
  the 337 s freeze on the operator's stanza rewrite needed sessions orphaned
  by a link cut first (ADR-002, amendment of 2026-12-06);
- the stanza rewrite after a cross-site pod replacement pauses the rewritten
  pod for up to the stanza's `network-timeout` (10 s) when it lands during a
  connect attempt to the old address: 4 of 28 rewrites in a quiet mesh (2.5 to
  9.8 s), and 69 of 201 under the e2e suite's pod churn (2.1 to 10.0 s, 47
  over 9 s), never above the 10 s. The
  value is the operator's own; whether to shorten it for cross-site stanzas,
  or to order the rewrite differently, is undecided;
- the upstream report (ADR-052 decision 6).

The entry below is kept as written.

**What:** any write to `cn=config` pauses the whole server until every other
threadpool task is idle (`slap_pause_server` → `ldap_pvt_thread_pool_pause`,
`libraries/libldap/tpool.c:1304-1307`). A task blocked on a silent peer
therefore freezes the entire slapd for its own duration, and the operator
issues those writes *precisely* when a peer has become unreachable, because
ADR-016 stanzas name pod IPs. Measured once, on two sites in the same window:
**874.016 s** and **864.310 s**, each ending with the completion of the
operator's own `MOD olcSyncRepl`.

**What is NOT known:** what held a task that long. Four targeted reproductions
on a three-site lab all completed their config write in milliseconds — graceful
mass pod delete, permanent peer removal, a no-RST cross-site blackhole, and the
same blackhole applied mid-refresh with a 6000-entry transfer in flight. They
share one property: the consumers were idle, and an idle persist-phase consumer
polls with `tout={0,0}` and yields, holding no task. So routine pod churn does
not arm this. The state that does is a consumer blocked *mid-operation* when its
peer goes silent; producing that deliberately is the open problem.

**Why it matters anyway:** while it lasts, the pod serves nothing, Kubernetes
cannot see it (no probes), and the ADR-027 gate turns it into a site-wide
replication stall (next entry).

**How to pick it up — instrument before theorising.** Land the liveness
assertion class first ("e2e needs a liveness assertion class" above): parse
`etime` from slapd stats logs and assert no all-pods-silent gap during
convergence. The next occurrence then arrives with evidence instead of
inference. Two instrument traps cost three wrong readings during the original
investigation and will cost them again: `kubectl logs --since` reads **only the
current file**, and these pods rotate every ~90 s under `logLevel: 16640`
(use the node's `/var/log/pods/.../0.log*`); and an `ipBlock`-only NetworkPolicy
denies **in-cluster** pod traffic too, because Cilium matches pod sources by
identity rather than CIDR (add a `namespaceSelector: {}` allow rule).

**Explicitly rejected until it is reproducible:** shortening the shipped
`keepalive` default from `240:3:30`. The 874 s observation sits just under the
e2e fixture's non-default `300:10:60` bound (900 s), which is suggestive
arithmetic and nothing more. Full reasoning in the ledger entry.

---
