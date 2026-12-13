---
id: 48
title: "The slapd container has no `readinessProbe` — `readyReplicas` can lie"
state: closed
closed: 2026-09-28
resolution: "DONE (2026-09-28, ADR-030)"
labels: []
created: 2026-09-28
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #48 The slapd container has no `readinessProbe` — `readyReplicas` can lie

*Promoted 2026-09-27 out of a subsection of "`kubectl rollout status` returns
before readiness", where it was easy to miss. The finding itself is 2026-09-16.*

The slapd container defines **no `readinessProbe` and no `livenessProbe`**, so
"Ready" means only that the process exists. A slapd frozen for 874 s — accepting
TCP, answering nothing, logging nothing — held `readyReplicas: 3`,
`phase=Running` and its place in the Service endpoints for the entire freeze
(see "The `cn=config` pause freeze" below). Every wait built on `readyReplicas`,
in the demo and in e2e, inherits that blindness.

**Why it was never urgent, which is the reusable part.** ADR-013 (2026-05-14)
asked the *hard* question — should readiness mean "slapd has converged data"? —
and deferred it for reasons that still hold (what "converged" means; the
implementation surface). The easy question — "does slapd answer LDAP at all?" —
has none of those problems and was never asked separately. It rode along in the
deferral of the ambitious one. That is how a trivial guard goes missing for four
months: not by being rejected, but by being bundled.

**Wanted:** a `readinessProbe` doing a real rootDSE query, with a
`failureThreshold` sized well above a normal sub-second `cn=config` pause so
legitimate config writes never flap pods out of the Service, and **no**
liveness probe — restarting a pod mid-freeze would invalidate every peer's
syncrepl addresses again under ADR-016, turning a recoverable stall into a
topology event. Sizing that threshold is the whole design question and wants
measured pause durations, not a guess.

**Four constraints to design against:**

1. **`publishNotReadyAddresses` is not set on the headless Service** (verified in
   `reconcileHeadlessService`; it defaults false). Every per-pod operation the
   operator performs resolves `<name>-<ordinal>.<name>-headless…`. A NotReady pod
   leaves that DNS, so the operator cannot dial it, cannot converge it, and
   ADR-027's gate then withholds syncrepl site-wide. ADR-013 already named the
   fix and it never shipped, because the probe it was written for never shipped.
   Land it **on its own, before the probe**: today nothing is ever NotReady, so
   it is a literal no-op, and shipping it in the same commit as the probe is how
   the deadlock gets discovered the hard way.
2. **`OrderedReady` turns a wrong probe into "no cluster at all."** Ready is
   trivially true today, so the StatefulSet always proceeds. With a probe, a
   pod-0 that never goes Ready means pod-1 is never *created* — and the operator
   cannot help, because there is no pod to converge.
3. **Distroless has no exec probe.** kubelet offers HTTPGet, TCPSocket, Exec.
   slapd speaks no HTTP; TCPSocket is what we have and is *proven* insufficient
   (the frozen pod accepted TCP throughout); Exec needs a binary in the image —
   the cost of ADR-013's option C', resurfacing, and the second item in the class
   `BUG-ANALYSIS-database-dirs-rolling-restart.md` opened. `spec.readinessGates`
   driven by the operator avoids touching the image and reuses an observation it
   already makes every 60 s, but an unset gate defaults False, which is
   constraint 2 wearing a different hat. Rule it out on the record, not by
   omission.
4. **Any LDAP answer is success**, `err=50` / `err=32` included: anonymous access
   to the rootDSE may legitimately be denied by ACLs (ADR-025 treats uniform
   invisibility as normal, not as divergence). Only timeout and
   connection-refused are failures. What is measured is "the server answers",
   never "the server answers *me*".

**Free first step, independent of all four.** The operator already makes this
observation and throws it away: 106 consecutive bind timeouts against the frozen
pod, logged at INFO, reaching nobody. Promoting that to a status condition does
not fix Service endpoints, but it makes the failure *visible* — most of what was
missing — at zero risk to bootstrap.

**Treat the probe as a replication-path change** and run one multi-site cycle
before merging. Specs waiting on `readyReplicas` will start genuinely waiting
instead of passing spuriously; that is the point, and it will surface latent
timing assumptions.

## 2026-09-28: shipped as ADR-030, and the hard constraint dissolved

All four constraints survived contact, and constraint 3 — "distroless has no
exec probe" — turned out to be cheaper than written: the slapd image's build
stage **already installs `ldap-utils`** from the vendored fork (ADR-021), so a
version-matched LDAP client was one `cp` away. No Go stage, no repo-root build
context, no resurrection of ADR-013's option C'.

`ldapwhoami`, not `ldapsearch`, and that turns constraint 4 from a requirement
into a non-problem: WhoAmI is an extended operation that reads no entry, so the
probe cannot be broken by a user's ACLs at all. There is nothing to special-case
about `err=50` / `err=32` because they cannot arise. (`ldapsearch` would also
have needed exit-code post-processing that a shell-free image cannot do.)

Constraint 1 landed **alone and first**, as this entry insisted, while it was
still a literal no-op. Constraint 2 is answered by a 300 s `startupProbe`, so a
slow LMDB open is waited out rather than turned into a cluster that never forms.
`readinessGates` are ruled out on the record in ADR-030 rather than by omission.

Thresholds: startup 300 s, readiness 60 s. The 60 s is reasoned from both ends
(well above a routine sub-second `cn=config` pause, far below the 874 s freeze).
The 300 s is a **guess** — see the big-DIT entry below, whose fourth consumer
this now is.

**The "free first step" shipped too**, as the `PodsResponsive` condition on
SlapdCluster. Same readings the 60 s CSN tick already takes, so no extra
queries; the same answer/silence rule as the probe, so a bind rejection is not
mistaken for a dead pod; and a pod unreadable on one database but answering on
another stays responsive, because that case already has a reporter
(`CSNQueriesIncomplete`). The condition's `lastTransitionTime` is the duration
the 106 log lines never gave anyone.

---
