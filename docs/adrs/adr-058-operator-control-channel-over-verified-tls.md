# ADR-058: The operator configures slapd over verified TLS whenever the cluster has a certificate

**Status:** Proposed
**Date:** 2026-12-13

## Decision as it stands (2026-12-14)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **With `spec.ldap.tls.enabled`, every operator connection to its own pods is
  `ldaps://` on 1025 and verified**: against the Secret's `ca.crt` when present,
  else the system trust store. The operator dials the pod's headless FQDN and
  verifies the **client Service name** `<name>.<ns>.svc.<domain>`, on every pod,
  read-write and read-only (amendment 2026-12-13): every pod presents the same
  certificate, so what is verified is that the peer holds this cluster's
  certificate, not which pod answered. That name is already a required SAN, so
  no new certificate requirement appears. `InsecureSkipVerify` goes from every
  same-cluster pod read (CSN monitoring of own pods, the backup source read);
  local authorship-witness reads (ADR-036) move from plaintext to the same path.
- **With TLS off, the control channel stays plaintext `ldap://` on 1024**, and
  says so: a condition on the SlapdCluster names it, and `docs/TLS.md` states
  what that assumes (a pod network nobody untrusted can read). It is the same
  network every client of a TLS-less cluster already sends passwords over.
- **No separate control listener and no NetworkPolicy as the answer.** A policy
  limits who connects, not who reads; the client Service maps 389 to the same
  port the operator uses, so a policy cannot single out the operator's traffic.
- **Cross-site reads keep their current posture** (ADR-007's `allow` for
  IP-addressed peers); this ADR covers the operator's connections to pods of the
  cluster it manages.
- **Rejected:** keeping plaintext and only documenting it; a control listener
  restricted by NetworkPolicy; StartTLS on 1024; making the control channel
  always encrypted with operator-issued certificates now (that is ADR-029's
  deferred issuing work, and it would make this decision unconditional later).
- **slapd enforces it on TLS clusters** (amendment 2026-12-13, enforcement):
  `olcSecurity: simple_bind=1` on `olcDatabase={0}config`, so a plaintext bind
  as `cn=admin,cn=config` is refused with `confidentialityRequired` (13), while
  `ldaps`, `ldapi`, the data databases and anonymous binds are unaffected. The
  init container sets it at every pod start when TLS is on and removes it when
  TLS is off; the operator never writes it. On TLS clusters `slctl --as config`
  reaches `cn=config` over `ldaps`; `slctl inspect`/`debug` use StartTLS on
  1024, required by the cluster's spec and never continued in plaintext when it
  fails. The e2e suite binds as the config admin over `ldaps` on 1025, like the
  operator, through an `ldaps` port on every per-pod NodePort Service
  (amendment 2026-12-15); one spec keeps the StartTLS route covered.
- **A rejected certificate is reported on `ControlChannelEncrypted`**
  (amendment 2026-12-14): `False`, reason `CertificateRejected`, the pod, the
  server name and the x509 reason in the message; back to `True/VerifiedTLS` on
  the next verified dial. Only the SlapdCluster controller's own dials feed it;
  other controllers report a failed dial where they always did.
- **Status:** Proposed. Built: dial helper, condition, call sites, enforcement,
  the rejection report; e2e green for the verified channel, the refused
  plaintext bind, and a certificate without the client Service name.
- **Open:** the plaintext `credentials=` stored in
  `cn=config` (ADR-027 option C) is untouched.
- **Related:** ADR-007, ADR-027, ADR-029, ADR-002, docs/issues/064.

## Context

The operator configures each pod's `cn=config` over the network with a simple
bind as `cn=admin,cn=config` (ADR-002, and the credential design in
`operator/CLAUDE.md`). Every such connection is plain `ldap://` to the pod's
headless name on port 1024: nine call sites, each a bare
`ldap.DialURL("ldap://"+addr)` with no StartTLS (docs/issues/064). What crosses
the pod network in clear text on every convergence pass:

- the `cn=config` admin password, in the bind;
- every `olcSyncRepl` value the operator writes, and each carries the
  replication password as `credentials=` (ADR-027: inherent to simple bind);
- a seed, on the one pass that applies it.

Where the operator does use TLS today (CSN monitoring of its own pods, the
backup source read, a connectivity check) it sets `InsecureSkipVerify`, so
those connections are encrypted and authenticate nobody.

The posture was never decided; it appears once in the repository, as an
annotation in `docs/BOOTSTRAP.md`. An adoption review asked for "TLS or a
network policy, decided in writing". This is that decision.

Two facts decide most of it:

1. **The operator shares its port with every client.** slapd listens on
   `ldap://:1024`, `ldaps://:1025` and `ldapi://` (`slapdcluster_controller.go`,
   the `-h` argument), and the client Service maps 389 to 1024 and 636 to 1025.
   There is no port only the operator uses.
2. **A TLS-enabled cluster already has a certificate for each pod's own name.**
   In-cluster syncrepl connects to `ldaps://<pod>.<name>-headless.<ns>.svc.<domain>:1025`
   with `tls_reqcert=demand`, so the certificate must carry
   `*.<name>-headless.<ns>.svc.<domain>` (`docs/TLS.md`, "SANs the certificate
   needs"). The operator connects to exactly those names.

slapd has one TLS context per server (`olcTLSCertificateFile` and friends are
global), so a listener cannot carry a different certificate from the others.

## Options considered

### 1. Keep plaintext, and say so

Document the assumption (a trusted pod network, or a CNI that encrypts pod
traffic) and stop. Cheapest, and true of many database operators. Rejected as
the whole answer: on a cluster that has a certificate it leaves the most
sensitive credential in clear text for no reason, and it leaves the existing
TLS connections unverified. It survives as the posture of TLS-less clusters,
where nothing better is available without new machinery.

### 2. A separate control listener behind a NetworkPolicy

A fourth listener (say 1026) only the operator may reach. It answers "who may
connect" and not "who may read": the traffic is as readable as before unless it
is also TLS, and with TLS it needs the same certificate as option 3, because
slapd has one TLS context. It costs a listener argument (a pod-template change,
one roll per cluster) and a NetworkPolicy whose correctness depends on the CNI
enforcing it and on the operator's pod labels. A NetworkPolicy on 1024 instead
is not possible at all: clients use that port. Rejected.

### 3. Verified TLS to the pods, when the cluster has a certificate (chosen)

`ldaps://` on 1025 to the pod's headless FQDN, verified against the cluster's
CA. No new certificate requirement (fact 2), no pod-template change, no new
listener. TLS-less clusters keep plaintext, reported.

### 4. StartTLS on 1024

Same certificate and verification as option 3 on one port. It adds an extended
operation per connection and a downgrade path that has to be refused in code
(a connection whose StartTLS fails must not continue in clear). `ldaps://` on
1025 is what in-cluster syncrepl already does and has been verified on every
TLS-enabled run. Rejected in favour of 3.

### 5. Always encrypted: operator-issued certificates

The operator issues a certificate when the user provides none, so every cluster
has TLS and the control channel is never plaintext. Correct, and the end state;
it is ADR-029's deferred "default flip", whose blocker is exactly that the
operator cannot issue certificates yet. Deferred to that work. When it lands,
option 3 becomes unconditional with no change of its own.

## Decision

1. **With `spec.ldap.tls.enabled`, the operator connects to its own cluster's
   pods with `ldaps://<pod>.<name>-headless.<ns>.svc.<domain>:1025`** for every
   connection that today dials `ldap://` (the nine configuration call sites,
   the authentication database, schemas) and for the ones that today dial
   `ldaps://` with `InsecureSkipVerify` (CSN monitoring of own pods, the backup
   source read, the connectivity check).
2. **Verification:** the root CAs are the TLS Secret's `ca.crt` when present,
   otherwise the system pool (the public-CA case ADR-029 already supports); the
   server name is the pod's headless FQDN. A failed verification is an error
   reported on the condition the call site already reports to, never a silent
   fallback to `ldap://`.
3. **One dial helper** decides scheme, port and TLS configuration from the
   SlapdCluster, so a call site cannot choose plaintext on its own. A unit test
   pins that, with TLS enabled, no call path produces an `ldap://` URL.
4. **With TLS off**, the operator keeps `ldap://` on 1024, and the SlapdCluster
   carries a condition saying the control channel is unencrypted, so the state
   is visible where the cluster is described. `docs/TLS.md` states the
   assumption and that a CNI with pod-traffic encryption removes it.
5. **Out of scope:** cross-site reads keep ADR-007's posture; `slctl` and the
   e2e suite keep theirs; the plaintext `credentials=` stored in `cn=config` is
   ADR-027 option C's question.

## Consequences

- **A certificate that does not carry the pod names now stops configuration, not
  only replication.** Today such a certificate breaks in-cluster syncrepl
  (`demand`) and the operator does not notice, because it verifies nothing; after
  this, the operator's own connection fails too, which is louder and earlier.
  `docs/TLS.md` already lists the SAN as required.
- **No roll.** Nothing in the pod template changes; slapd already listens on 1025
  with the certificate.
- **Certificate rotation:** the operator reads `ca.crt` per connection or per
  reconcile, so a rotated CA is picked up without a restart. A rotation that
  replaces the CA before the pods serve a certificate it signed breaks the
  connection until the pods restart; the same is true of in-cluster syncrepl
  today.
- **Cost per connection:** a TLS handshake on each operator connection, a few
  milliseconds against a pass that already opens one connection per pod.
- **TLS-less clusters are as before**, and now say so.

## Verification

- Unit: the dial helper, red first, against a SlapdCluster with TLS on (no
  `ldap://`, `ServerName` = pod FQDN, `RootCAs` from `ca.crt`) and off.
- e2e, red first against today's operator: on a TLS-enabled fixture, every bind
  as `cn=admin,cn=config` that slapd logs from the operator pod's address comes
  on a connection slapd logged as TLS-established. slapd's `stats` log
  (the fixture's default `logLevel`) records both per connection.
- e2e: a certificate without the pod names makes the operator report a
  verification failure on a condition, rather than converging silently.

## Related

- ADR-002 — the operator converges `cn=config` per pod over the network.
- ADR-007 — the cross-site TLS posture, unchanged here.
- ADR-027 — the replication identity; option C (SASL EXTERNAL) is the route to no
  password in `cn=config` at all.
- ADR-029 — the certificate gate, and the deferred default flip that would make
  this decision unconditional.
- docs/issues/064 — the issue this decides.

## Amendment 2026-12-13: what the operator verifies, and the scope as built

Building milestone 1 showed three things the decision above did not foresee.

**Read-only pods do not carry the per-pod name.** They sit behind
`<name>-readonly-headless`, which the documented wildcard
`*.<name>-headless.<ns>.svc.<domain>` does not match; nothing verified them
before, because syncrepl never connects to a consumer-only pod. Verifying each
pod by its own name would have added a second wildcard to every TLS cluster with
read replicas, and broken those clusters on upgrade until their certificates
were reissued.

The decision instead: the operator dials the pod and verifies the client Service
name `<name>.<ns>.svc.<domain>` (`tls.Config.ServerName`), uniformly for every
pod. This proves exactly what per-pod names proved: all pods of a cluster present
the same certificate from one Secret, so a per-pod name never established which
pod answered, only that the peer holds this cluster's certificate. Both reject a
certificate from the same CA issued for anything else, which is what the name
check is for. Per-pod verification becomes meaningful only with per-pod
certificates (ADR-029's issuing work); it is then a change of `ServerName` alone.
Considered and rejected: a required `*.<name>-readonly-headless` SAN (same
assurance, a new requirement and an upgrade break).

**The connectivity check is not a same-cluster call site.** It dials only
external peers' URIs and keeps ADR-007's posture; the list in the Context section
above was wrong to name it.

**Local authorship-witness reads (ADR-036) were plaintext binds as the data
rootDN with its password.** They were not listed in the issue; they now use the
same verified path. Remote witnesses keep the cross-site posture.

The TLS Secret is read per connection (no cache): a missing Secret or a `ca.crt`
without a certificate fails the dial with a named error and never falls back to
plaintext.

## Amendment 2026-12-13: slapd refuses plaintext config binds on TLS clusters

The decision left open whether slapd could refuse a plaintext bind as the
`cn=config` admin. It can, and on TLS clusters it does.

**Mechanism, from the source and measured.** For a simple bind slapd selects
the database that holds the bind DN (`servers/slapd/bind.c`, `select_backend`)
and checks that database's security factors before the password
(`backend_check_restrictions`, `servers/slapd/backend.c`). So
`olcSecurity: simple_bind=1` on `olcDatabase={0}config` requires a connection
with a non-zero security strength factor for binds as `cn=admin,cn=config`, and
for nothing else. Measured on slaptain's own 2.7.2 image with a test CA: without
the setting a plaintext admin bind succeeds (the control); with it, the
plaintext bind is refused with `confidentialityRequired` (13), a wrong password
on plaintext gets 13 as well (the factor is checked first, so a plaintext
connection cannot test a password), and `ldaps` on 1025, `ldapi` (local strength
factor 71 by default), a plaintext bind as the data database's rootDN and an
anonymous bind (the readiness probe) all succeed. The setting can be added live
and survives a restart. slapd logs each refusal as
`RESULT tag=97 err=13 … text=confidentiality required`.

**Placement: the init container, at every pod start.** The setting must follow
the pod's TLS state. Written live by the operator, it would stay in the pod's
`cn=config` after TLS was turned off, and the operator, now dialling
plaintext, would be refused and unable to remove it. TLS on or off changes the
pod template, so the pod restarts, and the init container already knows the
state (`LDAP_TLS_ENABLED`): it adds the value when TLS is on and removes it when
TLS is off, before slapd starts. The operator never writes the attribute (as
with ADR-056's session log).

**What it does and does not do.** It turns a client that sends the admin
password in clear from "works" into "fails, logged", so a regression in the
operator, `slctl` or a user's script is found at once on every TLS cluster,
not only in a test. It does not keep that password secret: slapd refuses after
the client has sent it. Two measures would stop the password from crossing at
all, each with its own cost and outside this decision: a TLS-only cluster with
no plaintext listener (breaks plaintext and StartTLS clients; the readiness
probe would move to `ldapi`), and binds that carry no password (SASL EXTERNAL
with client certificates, ADR-027 option C).

**Consequences.** `slctl --as config` and the e2e suite's direct `cn=config`
binds use `ldaps` on TLS clusters. A user script that binds as the config admin
in plaintext fails on a TLS cluster after the upgrade; `docs/UPGRADING.md` says
so. The e2e for this ADR asserts the enforcement (a plaintext admin bind is
refused with 13) and full convergence on the same cluster, which together show
the operator uses TLS, without reading slapd's log.

Built (2026-12-13): `slctl --as config` switches to `ldaps` on 1025 when the
cluster has TLS on. `slctl inspect` and `debug`, which tunnel one port-forward
to 1024 per pod, and the e2e suite, whose per-pod NodePorts expose 1024 only,
use StartTLS there instead. Option 4 was rejected for the operator because a
StartTLS that fails must not continue in clear; these clients decide from the
cluster's `spec.ldap.tls.enabled`, not from what the server advertises, and a
failed StartTLS fails the bind. They verify no certificate either way
(`docs/TLS.md`), so `ldaps` would add nothing over StartTLS for them.

## Amendment 2026-12-14: a rejected certificate has one place to be seen

Decision point 2 said a failed verification is reported "on the condition the
call site already reports to". In practice that was whichever step dialled
first, and `ControlChannelEncrypted` kept reading `True/VerifiedTLS`, a posture
claim, while every dial was being rejected: the e2e spec for a certificate
without the client Service name saw exactly that against the code before this
amendment.

**Decision.** The condition named for the channel reports it. A dial that fails
certificate verification (`tls.CertificateVerificationError`, classified with
`errors.As`, never by message text) sets `ControlChannelEncrypted=False`, reason
`CertificateRejected`, with the pod, the server name and the x509 reason. A
rejection in a pass wins over another pod that verified; a pass that dialled
nothing keeps a rejection already reported; the next verified dial restores
`True/VerifiedTLS`. The message is stable across passes (an expiry's
time-dependent x509 text is replaced by the certificate's validity window), so
a rejected cluster writes its status once, not every pass. While rejected, a
standalone cluster is requeued on the regular 60 s tick, because the TLS Secret
is not watched and a corrected `ca.crt` would otherwise go unnoticed.

**Scope.** Only the SlapdCluster controller's own dials (the per-pod tunables
convergence) feed the condition. SlapdDatabase, SlapdSchema and backup dials
report where they did before. Before the first dial the condition still reads
`True/VerifiedTLS`, the posture; a third "not yet dialled" state was not worth
its cost.

**Recovery.** slapd reads its certificate at start: after correcting the
Secret, the pods restart one at a time (`docs/TLS.md`), and the condition
follows on the next pass.

**Verification.** Unit: the verdict and the classification against real TLS
handshakes (wrong name, unknown CA, expired), red against a stub; the message's
stability proven by a mutation. e2e `control-channel-cert`: red against the
previous operator (the condition never left `VerifiedTLS`); green on a lab
cluster: rejected within seconds, no status write for 75 s while rejected, no
plaintext config bind in slapd's log, recovered after a correct certificate and
a pod restart.

## Amendment 2026-12-15: the e2e suite reaches cn=config over ldaps

The enforcement amendment had the e2e suite upgrade its plaintext per-pod
connections with StartTLS before a config-admin bind, because the per-pod
NodePort Services carried only port 1024. Some of those connections had already
been used: the read-only pods' dial helper binds as the data admin and searches
the rootDSE before returning the connection, and the config-admin bind then
sent StartTLS on it. slapd refuses StartTLS while it still counts an operation
outstanding on the connection, and twice in CI the bind on `slapd-readonly-0`
failed with `Operations Error: cannot start TLS when operations are outstanding`
(the `write-timeout` spec, 83 of 84 specs green in each run). The read-write
pods' config binds dialled afresh and never failed.

Rather than order the operations so that the upgrade comes first, the suite now
does what the operator does: TLS from the first byte. Every per-pod NodePort
Service carries `ldaps` (636 → 1025) beside `ldap`, on the bases
`NODEPORT_POD_TLS_BASE` (30420) and `NODEPORT_RO_POD_TLS_BASE` (30430); the
Services a spec creates itself carry it too. A config-admin bind on a TLS
cluster dials `ldaps://`, unverified as everywhere in the suite, and the bind
helper refuses a config-admin bind on a connection that is not TLS, so a missed
call site fails instead of sending the password in clear. StartTLS on 1024
stays a supported route (`slctl inspect`/`debug` take it), and the
control-channel spec still binds over it on a fresh connection, StartTLS as
the first operation.
