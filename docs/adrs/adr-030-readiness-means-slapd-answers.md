# ADR-030: Ready means slapd answers LDAP; nothing restarts a frozen pod

**Status:** Accepted
**Date:** 2026-09-28

## Decision as it stands (2026-12-17)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **Ready means slapd answers LDAP.** An exec probe runs `ldapwhoami -x -H
  ldap://localhost:1024`: anonymous, reads no entry, so no ACL can fail it. The binary comes
  from the same vendored package build as slapd, and both slapd images (including `-ol26`)
  carry it.
- **`startupProbe` 300 s** (5 s × 60), so a slow LMDB open cannot prevent a cluster forming
  under `OrderedReady`; **`readinessProbe` 60 s** (10 s × 6), well above a routine `cn=config`
  pause and far below the 874 s freeze.
- **No liveness probe.** Restarting a frozen pod is an ADR-016 topology event at every peer; a
  frozen pod leaves the Service, not the cluster.
- **Headless Services publish NotReady addresses**, so the operator can still converge a
  NotReady pod's `cn=config`; the client-facing ClusterIP Services do not.
- **`PodsResponsive`** names any RW pod that answered no LDAP at all in a pass, from the
  readings the CSN tick already takes; its `lastTransitionTime` says how long. It is judged
  from readings of every RW pod on every pass that takes them (at least `min(2, replicas)`
  Ready), `Unknown/NoPodsQueried` on every other pass that reaches observation, and absent
  when replication is off (amendment 2026-12-17).
- **Ready never means "has the data"**: that stays with `DataPresent` (ADR-025) and
  `ReplicationConverged` (ADR-008), and the convergence probe stays deferred (ADR-013).
- **Rejected:** a TCPSocket probe (the frozen pod accepted TCP throughout);
  operator-driven `readinessGates` (an unset gate blocks cluster formation); a Go probe
  binary (unnecessary); `ldapsearch` on the rootDSE (ACLs can fail it).
- **Status:** implemented; mesh-validated 2026-09-28 (three sites, 98/0/1, pods Ready in
  3-5 s). Behaviour against a genuinely frozen slapd is reasoned, not measured.
- **Open:** the 300 s startup budget is unmeasured beyond fixture size; a `spec.probes.enabled`
  escape hatch is designed and deferred.
- **Related:** ADR-002, ADR-008, ADR-013, ADR-016, ADR-021, ADR-025, ADR-027.

## Context

The slapd container carried **no probes at all**, so "Ready" meant only that the
process existed. On 2026-09-16 a slapd froze for 874 s — accepting TCP
connections, answering nothing, logging nothing — and held `readyReplicas: 3`,
`phase=Running` and its place in the Service endpoints for the entire freeze.
Every wait built on `readyReplicas`, in the demo and throughout the e2e suite,
inherited that blindness.

ADR-013 (2026-05-14) asked the *hard* question in passing — should readiness
mean "slapd has converged data"? — and deferred it for reasons that still hold:
what "converged" means is genuinely unclear (base-scope on the suffix?
`contextCSN` within some delta? entry count?), and the implementation surface
was the same one that made its option C' expensive.

The easy question — *does slapd answer LDAP at all?* — has none of those
problems and was never asked separately. It rode along in the deferral of the
ambitious one. That is how a trivial guard goes missing for four months: not by
being rejected, but by being bundled with something hard.

## Options considered

### TCPSocket on port 1024 — rejected, disproven

The cheapest probe, and the incident that motivates this ADR is precisely a pod
that **accepted TCP throughout** while answering nothing. It would have reported
the frozen pod healthy for all 874 s.

### `spec.readinessGates` driven by the operator — rejected

Attractive on paper: no image change, and it reuses an observation the operator
already makes every 60 s (it logged 106 consecutive bind timeouts against the
frozen pod, at INFO, reaching nobody).

Rejected because an unset gate condition defaults to **False**. Under the
default `OrderedReady` policy a pod-0 that never reaches Ready means pod-1 is
never *created*, so a fresh cluster would depend on the operator being up,
reconciling, and able to reach a pod that is not yet in DNS, before it can have
a second pod at all. It moves a kubelet-local question into a control-plane
round trip and makes cluster formation depend on the answer. It would also be
exotic to a reader: someone auditing the pod spec looks for `readinessProbe`.

### A purpose-built Go probe binary in the slapd image — rejected as unnecessary

Fully code-controlled exit semantics ("any LDAP result means the server is up,
only timeout and connection failure are failures"). It costs a Go build stage in
the slapd image and a repo-root build context — ADR-013's option C' resurfacing,
and the second entry in the class `BUG-ANALYSIS-database-dirs-rolling-restart.md`
opened. Not worth it once `ldapwhoami` removes the problem the exit semantics
were for (below).

### Exec `ldapsearch` against the rootDSE — rejected

The obvious "is it answering" query, and what the e2e suite's `BeforeSuite`
already does. But `ldapsearch` exits with the LDAP result code, and there is no
shell in a distroless image to post-process it — so a user whose ACLs deny the
anonymous read would have a cluster whose pods are all NotReady. The probe must
not be able to fail because of what an identity may *read*.

## Decision

**1. An exec probe running `ldapwhoami -x -H ldap://localhost:1024`.**

WhoAmI is an extended operation that reads no entry, so no ACL can turn it into
a failure: "does the server answer" stays independent of "may this identity read
anything" — the same distinction ADR-025 makes when it treats uniform
invisibility as normal rather than as divergence. Anonymous, so the probe
carries no credential. Over the plain LDAP listener on loopback, so it exercises
the same path the ClusterIP Service routes to rather than a side channel.

The binary comes from the same vendored package build as slapd itself
(ADR-021), so client and server can never drift. The runtime image carries
exactly this one client and stays distroless, rootless and shell-free;
debugging still belongs to `slapd-toolkit` (`slctl debug`).

**2. A startup probe and a readiness probe; no liveness probe.**

| | period | timeout | failures | budget |
|---|---|---|---|---|
| `startupProbe` | 5 s | 5 s | 60 | 300 s |
| `readinessProbe` | 10 s | 5 s | 6 | 60 s |

The startup probe exists so the readiness threshold does not have to be
generous. It is deliberately over-provisioned: under `OrderedReady`, a pod-0
that never reaches Ready means pod-1 is never created, so a probe that is too
tight does not degrade a cluster, it prevents one — and the operator cannot
help, because there is no pod to converge.

The readiness threshold is the real design question. It must sit **well above**
a normal `cn=config` write, which pauses slapd for sub-second periods and which
the operator performs routinely (ACLs, schemas, syncrepl stanzas, per-pod
identity convergence); a threshold near those pauses would have the operator
evicting healthy pods as a side effect of configuring them. It must sit **far
below** the 874 s freeze this exists to catch. A minute is comfortably between,
chosen on that evidence rather than for symmetry.

**No liveness probe**, and that is a decision rather than an omission.
Restarting a pod mid-freeze invalidates every peer's syncrepl addresses under
ADR-016 — 130-268 s measured, per pod, per site — turning a recoverable stall
into a topology event across the mesh. **A frozen pod should leave the Service,
not the cluster.**

**3. Headless Services publish NotReady addresses** (landed separately, and
first, while it was still a no-op).

Everything the operator does per pod resolves
`<name>-<ordinal>.<name>-headless.<ns>.svc`, and a NotReady pod drops out of a
headless Service's DNS by default. Without this, the first unhealthy pod becomes
an *unreachable* pod: the operator cannot converge its node-local `cn=config`
(ADR-002), and ADR-027's identity gate then withholds syncrepl for the whole
site. The cluster's answer to one sick pod must not be to stop configuring all
of them. The client-facing ClusterIP Services deliberately do **not** set it —
stopping traffic at an unready pod is the entire point of the probe.

## Consequences

- **`readyReplicas` becomes meaningful.** Waits in the demo, the e2e suite and
  `tests/e2e.sh` that were passing spuriously will start genuinely waiting. That
  is the point, and it will surface latent timing assumptions.
- **Both slapd images must carry `ldapwhoami`.** The `-ol26` interop image
  (ADR-021, hot migration under ADR-011) gets the same binary, because the probe
  is in the pod template unconditionally and a 2.6 pod without it would simply
  never go Ready.
- **Version skew is a hard failure, not a degradation.** A new operator against
  an old `slapd` image pins pods that can never pass their probe. Both images
  default to the operator's own tag, so this only reaches someone who pinned
  `spec.images.slapd` independently — the same hazard, and the same mitigation,
  as the `LDAP_REPLICAS` removal recorded in `docs/reconcile-loop-fixes.md`:
  **ship the images together.** A `spec.probes.enabled` escape hatch is designed
  and deferred; it would be the right answer if this ever bites someone.
- **The startup budget is a guess above fixture size, and is labelled as one.**
  Measured on the three-site lab, 2026-09-28: every pod reaches Ready **3-5 s**
  after its container starts — one or two startup-probe periods — across all
  twelve pods of three sites, read-only replicas included. So the 300 s budget
  carries roughly 60-100x headroom *on fixture-sized data*, which is the only
  data anybody has: every fixture opens a few-dozen-entry LMDB, and `E2E_SCALE`
  seeds into a LIVE mesh rather than opening a big one cold. How that scales to
  a production LMDB is unmeasured; the big-DIT e2e lane that would produce the
  number (`docs/BACKLOG.md`) is still unbuilt, and this is now its fourth
  waiting consumer. 300 s is chosen to fail safe; raising it later is a
  pod-template change and therefore a roll.
- **The convergence question stays deferred**, exactly as ADR-013 left it.
  Ready means "answers LDAP", never "has the data". A pod that answers while
  still filling from its peers is Ready and will serve incomplete reads — which
  is what `DataPresent` (ADR-025) and `ReplicationConverged` (ADR-008) are for,
  and they remain the place that question is answered.
- **A frozen pod now says so on the CR.** The probe removes it from Service
  endpoints; the `PodsResponsive` condition names *which* pod and what the
  operator saw. It reuses the readings the 60 s CSN tick already takes, so it
  costs no extra queries, and it applies the same rule as the probe: an LDAP
  result code is an answer, only a dial timeout or refusal is silence. A pod
  unreadable on one database but answering on another stays responsive — that
  is `ReplicationConverged`'s `CSNQueriesIncomplete`, and duplicating it here
  would make the condition fire for reasons unrelated to the pod. Because
  `setCondition` preserves `lastTransitionTime` while the status holds, the
  condition's own age answers "how long" — the question those 106 consecutive
  V(1) log lines could not.

## Validated on a three-site mesh, 2026-09-28

Full suite at scm-s1/s2/s3 (pod-routed, `E2E_RESILIENCE` / `E2E_SCALEUP` /
`E2E_BACKUP` / `E2E_SCALE` on): **98 passed, 0 failed, 1 skipped**, 953 s,
`DataPresent=True` at every site afterwards. The comparable run immediately
before this work was 96/1/2 — the difference is `scale-topology`'s two specs,
which had been failing on an unrelated nil pointer.

The result worth stating is the negative one: **nothing turned red.** The
specs that wait on `readyReplicas` — resilience restarts, the restore machine's
scale-to-0-and-back, the standalone-to-HA scale-up — were previously waiting on
a metric that could not fail, and now wait on one that can. They still pass, and
the suite cost ~22 s more than before (953 s vs 931 s, ~2 %): the waits were
real, they were just already being satisfied.

Two behaviours observed live rather than argued:

- Every pod reaches Ready 3-5 s after container start, across all twelve pods of
  three sites, read-only replicas included.
- A pod mid-restart read `Ready=False` and returned to `Ready=True` 5 s later —
  the first time a slaptain pod has been *able* to be NotReady. Because decision
  3 shipped first, the operator never lost its DNS path to it, so nothing
  cascaded into the ADR-027 gate.

What this did NOT exercise: a genuinely frozen slapd. The 874 s incident has
never been reproduced on demand (`docs/BACKLOG.md`, "The `cn=config` pause
freeze"), so the probe is verified to pass when it should and to fail while a
pod is restarting, but its behaviour in the incident it was built for remains
reasoned, not measured.

## Related

- ADR-013 — deferred the convergence probe and named `publishNotReadyAddresses`;
  this ADR splits the easy question out of that deferral and answers it
- ADR-016 — why there is no liveness probe: a replaced pod costs every peer an
  address rediscovery window
- ADR-002 — `cn=config` is node-local and converged per pod over headless DNS,
  which is why decision 3 is a prerequisite rather than a nicety
- ADR-027 — the identity gate that would turn one unreachable pod into a
  site-wide syncrepl withholding
- ADR-021 — the vendored package build that makes `ldapwhoami` version-matched
- ADR-025 / ADR-008 — where "has the data" is actually answered

## Amendment (2026-12-17): `PodsResponsive` is written on every pass that reaches observation

The condition's write sat inside the CSN check, which ran only for a replicated
cluster with at least two Ready pods and a database. Below that gate it was
never written, or stood at its last value: a one-pod cluster never had it, and
a three-pod cluster that dropped to one Ready pod kept `True/AllPodsAnswering`
with a `lastTransitionTime` that said nothing about when it was last checked
(#122). The code comment claimed "every replica count".

- **Judged from readings of every RW pod, on every pass that takes them.** The
  check dials every pod of `spec.replicas`, which is how it names the silent
  ones. Readings are taken once `min(2, replicas)` pods are Ready: a one-pod
  cluster reads its pod, a multi-pod one waits for two as before.
- **`Unknown/NoPodsQueried` on every other pass that reaches observation**,
  the message saying why (too few Ready pods, no database, the TLS gate).
  Passes that return before observation (a restore in progress, a failed mesh
  resolution) leave it as it was; their own conditions say so.
- **Absent when replication is off.** The readings it is judged from exist
  only for a replicated cluster.
- **A scale-up from one pod passes through `Unknown`.** At one of three Ready
  the pass takes no readings, so `True` becomes `Unknown`, and its
  `lastTransitionTime` resets when it returns. No alert selects `Unknown`:
  kube-state-metrics exports `Unknown` as an absent series, and
  `SlaptainPodSilent` selects `== 0`, which is `False`.

The rule behind it, for every condition derived from readings, is in
`docs/reconcile-loop-fixes.md` (2026-12-17): one total evaluate function per
condition, called on every pass that reaches observation; a gate decides what
evidence is gathered, never whether the condition is written.
