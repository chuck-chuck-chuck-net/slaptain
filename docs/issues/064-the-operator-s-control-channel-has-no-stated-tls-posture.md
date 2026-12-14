---
id: 64
title: "The operator's control channel has no stated TLS posture"
state: closed
closed: 2026-12-14
resolution: "built: ADR-058 and its amendments of 2026-12-13 and 2026-12-14"
labels: []
milestone: "first production deployment"
created: 2026-09-28
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #64 The operator's control channel has no stated TLS posture

Every connection the operator makes to configure a pod is **plain `ldap://` on
port 1024**. Verified across all nine `cn=config` call sites —
`slapdcluster_tunables.go:119`, `slapddatabase_controller.go:552/1993/2099/2243/2905/3116`,
`slapddatabase_authdb.go:164`, `slapdschema_controller.go:182` — each a bare
`ldap.DialURL("ldap://"+addr)`, no StartTLS. Only the replication path (1025) and
the schemed readers in `csn.go` / `slapdbackup_controller.go` ever use `ldaps://`.

So the `<name>-config-password` Secret **authenticates** the operator; it does not
**encrypt** anything. What crosses the pod network in the clear, on every pod, on
every convergence pass:

- the `cn=admin,cn=config` password itself, in a SIMPLE bind;
- every `olcSyncRepl` value written by `applySyncreplToPod` — and a stanza carries
  `credentials=<replication password>` in plaintext by construction (ADR-027
  Consequences: "inherent to simple bind");
- whatever a seed carries, on the one pod-0 pass that applies it.

Nothing restricts who may reach that port, either: the only NetworkPolicy in the
repo is `charts/operator/templates/networkpolicy.yaml`, which gates **metrics
ingress to the operator** and says nothing about slapd. Port 1024 on every pod is
reachable by anything the CNI's default allows.

**This is not a bug report.** In-cluster control traffic over a trusted pod network
is what most database operators do, and it may well be the right call here. The
gap is that it was never *decided* in writing. The posture appears exactly once in
the repo, as an annotation inside a log walkthrough
(`docs/BOOTSTRAP.md:350`, "← plaintext LDAP, port 1024"), and nowhere as a
statement anyone could agree or disagree with. ADR-029 argues TLS should be on by
default for client traffic and does not mention the control channel at all; ADR-027
option C counts "no plaintext secret anywhere in `cn=config`" as a benefit mTLS
would buy, without noting that the write which puts it there is itself plaintext.
A reader auditing slaptain's TLS story today has to read Go to find this out.

**Wanted:** a stated posture, in `docs/TLS.md` and as an ADR if the answer is
anything other than "yes, deliberately, forever". The three candidate answers, with
their real costs:

1. **Keep it, and say so.** Cheapest and possibly correct. Then say what it assumes
   (a trusted pod network) and what would make it false (shared/multi-tenant
   clusters, CNIs without encryption), and pair it with a shipped NetworkPolicy for
   1024 so the assumption has something enforcing it.
2. **`ldaps://` on 1025.** slapd already listens there. The operator would have to
   verify a certificate whose SAN covers the pod's headless FQDN — which
   `tests/gencert.sh` mints but a user-supplied Secret need not — and it can only
   apply when `spec.ldap.tls.enabled`, so the plaintext posture survives for
   precisely the clusters that opted out of TLS. That conditionality is the design
   question, not the dialling.
3. **StartTLS on 1024.** Same certificate question, no second port, and a graceful
   downgrade path. Probably the smallest step that changes the answer.

Whichever wins, note that it does not remove the plaintext `credentials=` from
`cn=config` on disk — that is ADR-027 option C's territory, deferred separately —
and it does not touch the diagnostics leak recorded there (`slctl debug-dump`
collects stanzas verbatim).

---

## Decision proposed (2026-12-13)

ADR-058 (Proposed): with `spec.ldap.tls.enabled`, every operator connection to
its own pods becomes `ldaps://` on 1025, verified against the cluster's CA with
the pod's headless FQDN, the name the certificate already carries for
in-cluster replication; `InsecureSkipVerify` goes from the same-cluster call
sites. With TLS off the channel stays plaintext and a condition says so. A
NetworkPolicy was rejected as the answer: clients use the same port as the
operator, and a policy limits who connects, not who reads. Operator-issued
certificates, which would make the channel always encrypted, remain ADR-029's
deferred work.


## Built (2026-12-13), and what is left

M1 (operator over verified TLS, condition), M1b (slapd refuses plaintext
config-admin binds; slctl and the e2e suite follow) and the e2e spec
`tests/e2e/control_channel_test.go` are on main. Left:

- **An e2e for a certificate without the client Service name.** It needs a
  second SlapdCluster with its own Secret (about 100 lines, 2-4 minutes of
  bring-up), and first a decision on which condition carries the operator's TLS
  verification error: today it surfaces wherever the step that dialled reports.
  The unit handshake test covers the verification meanwhile.

## Closed (2026-12-14)

The operator's TLS verification error has one home: the SlapdCluster
controller's own dials to every pod feed `ControlChannelEncrypted`, which reads
`False/CertificateRejected` with the pod, the name verified and the x509 reason,
and returns to `True/VerifiedTLS` on the first pass whose connection verifies.
The e2e spec `tests/e2e/control_channel_cert_test.go` gives a second cluster a
certificate without its client Service name, asserts the condition, that the
status is not rewritten while nothing changes and that slapd logged no
plaintext `cn=config` admin bind, then replaces the certificate, restarts the
pod and asserts the return to `True/VerifiedTLS`.
