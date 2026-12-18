# Changelog

Release notes for each tagged version. The publish workflow prepends the
section matching the tag to the generated release notes, so **a release with no
section here ships without one** — write it before you tag.

Headings are the git tag verbatim (`## v0.4.0`), with the `v`. Everything
downstream of the tag — images, chart `version`, chart `appVersion` — carries
the bare version; see `docs/VERSIONING.md`.

## This file versus `docs/UPGRADING.md`

They answer different questions and the line between them is worth keeping,
because the same change naturally wants writing up in both and then the two
copies drift.

| | this file | `docs/UPGRADING.md` |
|---|---|---|
| answers | what changed, and why | what it does to a mesh you already run |
| audience | everyone, including fresh installs | only someone crossing versions |
| read it | to decide whether to upgrade | before you actually do |

So a change is described **here** — what it is, why it was made, what it costs,
what is and is not established — and the **procedure** lives there: when it
lands, which conditions go False while it does, the exact opt-out, and the
order to do things in.

One deliberate exception: for a BREAKING change this file still carries the
single line that keeps today's behaviour, because a release note that makes a
reader go somewhere else to learn what to set is a release note that failed.

## v0.8.0

### One rolling restart, the last one an upgrade forces, and what to check before it

An upgrade replaces every slapd Pod once, read-write and read-only, of each
cluster without a `spec.images` tag: this release raises the data-plane epoch
to 1, because ADR-058's enforcement lives in the `slapd-init` image. Clusters
with `spec.monitoring.enabled` take the `slapd-exporter` 0.0.2 sidecar in the
same roll. From here on an operator upgrade restarts no pod unless its release
raises the epoch and says so (ADR-059, below).

**BREAKING** for three setups, each with what keeps it working:

- **A tool that binds as `cn=admin,cn=config` over plain `ldap://` on a TLS
  cluster** gets `confidentialityRequired` (13): move it to `ldaps://`, StartTLS
  (`-ZZ`) or, inside the pod, `ldapi` (ADR-058).
- **A TLS certificate shared by clusters of different names**: the operator
  verifies each pod against `<name>.<ns>.svc.<domain>` and no longer configures
  a cluster its certificate does not name. Give each cluster a certificate for
  that name and `*.<name>-headless.<ns>.svc.<domain>` (ADR-058).
- **Anything that reads the backup bucket as one `*.ldif.gz` per backup**: a
  backup is now a directory of parts and a `manifest.json`; `cat part-*.ldif.gz
  | gunzip` reads it. Retention lists the prefix, so grant `s3:ListBucket` on
  it (ADR-014).

The procedure, in order, is in [`docs/UPGRADING.md`](docs/UPGRADING.md).

### slapd-exporter 0.0.2

The exporter rebuilt on Go 1.27.5 and current dependencies; its metric
families and flags are unchanged. The operator's sidecar default moves to it.
Releases now publish the exporter at its version whenever the release commit
also carries an `exporter/vX.Y.Z` tag.

### The operator configures its pods over verified TLS, and slapd insists (ADR-058)

With `spec.ldap.tls.enabled`, every operator connection to its own pods is
`ldaps://` on 1025, verified against the cluster's certificate by the client
Service name `<name>.<ns>.svc.<domain>`: `cn=config` convergence, seeding,
schemas, CSN monitoring of own pods, local authorship witnesses and the backup
source read. A failed verification fails that step; nothing falls back to
`ldap://`. With TLS off the operator stays on plaintext `ldap://` on 1024, and a
new condition says which it is: `ControlChannelEncrypted=True/VerifiedTLS` or
`False/TLSDisabled`.

A certificate the operator rejects is reported on the same condition:
`False/CertificateRejected`, naming the first pod that failed, the name
verified and the x509 reason (a certificate that does not name the client
Service, one that does not chain to `ca.crt`, or one that has expired). The
operator retries at least once a minute while it stands, and the condition
returns to `True/VerifiedTLS` on the first connection that verifies. What to
do about each cause: [`docs/TLS.md`](docs/TLS.md).

On a TLS cluster slapd now refuses a plaintext bind as `cn=admin,cn=config`
with `confidentialityRequired` (13). The init container sets
`olcSecurity: simple_bind=1` on `olcDatabase={0}config` at every pod start when
TLS is on and removes it when TLS is off; the operator never writes it, and any
other security factor on that entry is kept. `ldaps`, StartTLS and `ldapi` are
accepted; data-database, replication and anonymous binds are unaffected. It
catches a client sending the admin password in clear; it does not stop that
password from being sent. `slctl --as config` switches to `ldaps` by itself on a
TLS cluster, and `slctl inspect` and `debug` negotiate StartTLS before their
`cn=config` reads.

**BREAKING** for scripts that bind as the config admin over `ldap://` on a TLS
cluster: move them to `ldaps`, StartTLS (`-ZZ`) or `ldapi`. Procedure in
[`docs/UPGRADING.md`](docs/UPGRADING.md).

### A backup is a set of bounded parts and a manifest, and a restore verifies it (ADR-014)

A backup was one gzip object per database, uploaded by the SDK's multipart
transfer above its part size. An interrupted backup was one truncated object that
looked complete until a restore failed, and an object's size depended on the
dump's. A backup is now a set:
`<prefix>/<cluster>/<database>/<timestamp>/part-NNNN.ldif.gz`, each part a
complete gzip stream of at most `storage.partSize` (default `1Gi`) uploaded with
one `PutObject`, and `manifest.json` written last, with each part's size and
sha256, the entry count, the LDIF size, the source pod, the dump's own
`contextCSN` and the cluster's databases. `cat part-* | gunzip` is the dump.
`status.path` names the manifest. Nothing uses multipart upload any more.

A restore downloads the manifest and every part and checks them before anything
is scaled down, and each restore Job checks them again; a set without a manifest
or with a missing or damaged part is refused with the part named. A single-object
backup taken before this release still restores, and says it was not verified:
`Verified=False/SingleObject` on a `SlapdRestore`, `RestoreVerified` on a
database restored through `bootstrapFrom`. Retention deletes a set whole,
manifest first, which needs `s3:ListBucket` on the prefix.
`storage.stagingSizeLimit` bounds the staging `emptyDir` of the backup and
restore Jobs. Layout and verification: [`docs/BACKUP.md`](docs/BACKUP.md).

The operator pod makes no S3 call any more; every store operation runs in a
Job on the operator image with the storage settings and credentials of the
backup or restore, so only those Jobs need a path to the store. The restore
preflight runs in a Job, `<database>-preflight-<restore id>-<hash>`, and reports
its verdict through its termination message, so no reconcile worker waits on a
download; a refused source is checked again by a new Job every 30 seconds, and
a Job that cannot start is reported while it waits and fails after an hour. A
backup Job reports what it uploaded (manifest key, size, parts, entries) the
same way, which is where `status.sizeBytes` comes from. Retention deletes each
expired backup in a Job, `<backup>-prune`, and deletes the `SlapdBackup` once
it succeeded.

**BREAKING** for anything else that reads the bucket: the object layout changed.
See [`docs/UPGRADING.md`](docs/UPGRADING.md).

### Backups take credentials from a pod identity, and addressing and encryption are settings (ADR-014)

`storage.credentialsSource` chooses where the backup and restore Jobs get their
credentials: `secret` (the default, static keys from `credentialsSecretName`,
as before), `aws` (the AWS SDK's default chain, for IRSA and EKS Pod Identity)
or `huawei-cce-pod-identity` (a built-in provider for that platform's
pod-identity endpoint, which the SDK cannot read). `credentialsSecretName` is
required only for `secret`, and refused for the others. `serviceAccountName`,
`podLabels` and `podAnnotations` reach every Job that talks to the store, which
is what pod-identity schemes bind to; the operator's own label keys are
refused. Every such Job logs the principal it obtained before it touches the
store: the source, the access key id's first four characters and the expiry,
and for `aws` the role STS names.

`storage.addressing` (`path` or `virtual`) replaces the path-style addressing
forced on every custom endpoint; unset keeps it. `storage.serverSideEncryption`
(`mode: kms`, optional `kmsKeyID`) sends the KMS headers with every upload;
unset sends none, as before. Unset, all of it renders the Jobs of the previous
release byte for byte.

`aws` and `huawei-cce-pod-identity` are tested against fakes only and have not
run on their platforms yet; [`docs/BACKUP.md`](docs/BACKUP.md) says what is
validated and what is not. `slctl aws` works only with `secret`.

### Service accounts: SlapdUser (ADR-060)

A new kind, `SlapdUser`, declares one service account: an entry under a
`SlapdDatabase`'s suffix, in the same namespace. The spec owns what it lists:
listed object classes are added if missing, listed attributes are converged to
the listed values, and nothing else in the entry is touched. An entry already at
the DN is adopted, so accounts that arrive with a migrated dump are taken over
by declaring them. `ensure: absent` deletes the entry; deleting the resource
leaves it.

The password is a projection of a Secret: `password.secretRef.key` holds the
current one, and an optional `previousKey`, in the same Secret, holds the old
one during a rotation, while both bind. The operator writes salted `{SSHA}`
hashes and generates no password. There is no Secret watch, so a rotation is
picked up within the five-minute resync, or at once by any change to the
`SlapdUser`. With the ppolicy overlay on the database `userPassword` is
single-valued: a `previousKey` holding a value is refused
(`OverlapUnavailable`), and so is a policy with `pwdMustChange: TRUE`
(`MustChangePolicy`). A hard cut-over works. Two `SlapdUser`s naming the same
entry are both refused (`DuplicateDN`). ACLs stay on `SlapdDatabase.spec.acls`.

On a mesh every site converges the account on its own; the contract is the same
`SlapdUser` and the same Secret at every site, delivered by your own tooling. A
site defers to another site's password write for an hour
(`ForeignWriteRecent`), then converges to its own Secret
(`OverwroteForeignWrite`). Validated on a single site; the multi-site cases
are not yet measured. `charts/slapd` and `charts/slapd-mesh` render
`slapdUsers:` (empty by default). Guide:
[`docs/SERVICE-ACCOUNTS.md`](docs/SERVICE-ACCOUNTS.md). The new CRD must be
applied before the operator is upgraded:
[`docs/UPGRADING.md`](docs/UPGRADING.md).

### A cluster records that it formed; a formed cluster at zero pods is Degraded (ADR-061)

A cluster with no Ready read-write pod reported `Bootstrapping` whatever its
past, so a one-pod cluster on an image that does not start looked like one
starting up (#122). A `SlapdCluster` now records `status.formedAt`, the first
time every desired read-write pod was Ready, written once and never cleared.
The phase reads it: `Bootstrapping` only before formation; after it, a cluster
short of Ready pods is `Degraded`, also at zero. Nothing else reads the record:
no seed, restore or write decision depends on it, and the controllers that wait
for `Running` wait exactly as before.

A pass held by the TLS gate (ADR-029) now sets phase and `Ready` the same way,
from the defaulted replica count; it used to leave `Ready` at its last value.
`slctl inspect` drops its `bootstrap` check, which inferred the bootstrap from
the phase, and prints a `Formation:` line instead (`formedAt` in `--json`).
The CRD gains the field: [`docs/UPGRADING.md`](docs/UPGRADING.md).

`PodsResponsive` and `ReplicationConverged` are now written on every pass that
reaches observation, so neither outlives its evidence. Below the readings gate
they read `Unknown/NoPodsQueried`, where they used to keep the last verdict: a
replicated cluster scaled to one Ready pod of three kept `True`, and a backup
taken then recorded `ClusterConverged`. The gate is now `min(2, replicas)`
Ready pods, so a one-pod replicated cluster is read: it gains `PodsResponsive`,
and `ReplicationConverged` reads `Unknown/TooFewPods` there (one pod has nothing
to compare against) instead of a vacuous match. A pass held by the TLS gate
writes both `Unknown`; with replication off both are absent. A backup of a
one-pod cluster without a peer still records `NotReplicated`
(ADR-030, ADR-008 amendments).

## v0.7.0

### One rolling restart, and what to check before it

An upgrade replaces every slapd Pod once, read-write and read-only: the pod
template loses `<cluster>-startup-config` (ADR-056), and the data-plane images
move with the operator unless `spec.images` pins them. The roll is a restart,
so check first that every read-write pod's journal shows `minCSN` (ADR-056,
below). Nothing else in this release rolls a pod.

**BREAKING** for three setups, each with what keeps it working:

- **A mesh with a site on v0.1.0 or earlier, or an `externalPeers[].bindDN`
  that pins `cn=replication,<suffix>` of a slaptain peer**: upgrade every site
  to v0.1.1 or later and remove the pin first (ADR-027 step 4).
- **A stored `syncprovSessionlogSource: InMemory` or any `syncprovSessionlog`**:
  clear them before applying the CRDs (ADR-056).
- **A hand-kept copy of the operator's RBAC**: replace it with the generated
  role (ADR-053).

The procedure, in order, is in [`docs/UPGRADING.md`](docs/UPGRADING.md).

### Go 1.27.5

The operator, the exporter and their builder images move to Go 1.27.5, and the
operator to `golang.org/x/net` v0.64.0, out of GO-2026-7037, -7038, -7039,
-7049, -7051 and -7052 (`net/http`, HTTP/2, `encoding/json`,
`mime/multipart`).

### The operator can be confined to a list of namespaces (`watchNamespaces`, ADR-053)

`watchNamespaces` on the operator chart confines the operator to the namespaces
listed. The chart binds the same ClusterRole by one RoleBinding in each of them
instead of a ClusterRoleBinding, and the operator watches only those
namespaces. Nothing changes unless you set it: empty, the default, watches every
namespace as before.

The namespace is the boundary, not the role. The operator creates pods, and
anything that creates pods can mount any Secret of its namespace, so inside a
watched namespace it can read every Secret. Give the directory a namespace of
its own. A SlapdCluster in a namespace not listed is ignored without any status;
each namespace must exist before the install; changing the list is a
`helm upgrade` and restarts the operator. Everything else to know is in
`charts/operator/README.md`.

### The operator's role grants only what its code uses (ADR-053)

The chart's ClusterRole is now rendered from the operator's RBAC markers, which
are the one place a verb is granted; `make verify-generated` fails when the
chart's copy differs from them. It used to restate the rules by hand, and had
drifted. Secrets lose `delete` and
`update`; `slapdmeshes` and `slapdrestores` lose `create`, `update`, `patch` and
`delete`; `slapdmeshes/status` is added. Nothing to do for a chart install; a
hand-kept copy of the operator's RBAC needs replacing (`docs/UPGRADING.md`).

### Published images carry a signature, an SBOM and provenance (ADR-054)

Every image CI publishes is now an OCI image index with an SPDX SBOM and SLSA
provenance beside the image, and its digest is signed keylessly with cosign by
the workflow that pushed it: releases, `main` and branch images alike.
`docs/VERIFYING-IMAGES.md` shows how to check a pulled image: `cosign verify`
(cosign 3 or later) with the workflow's identity, reading the SBOM and the
provenance, and pinning by digest.

The slapd runtime image now records every package it takes files from in
`/var/lib/dpkg/status.d/`, as distroless does, so its SBOM, and any scanner run
against it, lists `slapd`, `libldap2` and the libraries at the versions built.
Before, a scan of that image found only the distroless base. A build gate
requires a scan to find `slapd` at the version just built.

A tool that expected a single manifest from a pulled slaptain image now gets an
index. Images built locally keep the single manifest and carry no signature.

### A single writer endpoint (`spec.singleWriter`, ADR-055)

`spec.singleWriter.enabled` publishes `<cluster>-write`, a Service selecting
exactly one read-write pod. The writer is sticky: it keeps the role while it is
Ready, not terminating and not held by ADR-036, and otherwise the lowest
eligible ordinal takes over; it does not move back. No eligible pod leaves the
Service where it was. `SingleWriterSelected` names the writer, or why each pod
was passed over. It needs no patched slapd, and both `charts/slapd` and
`charts/slapd-mesh` offer it.

Off by default; an upgrade adds nothing. The writer is per site, and clients
have to re-dial to follow a move. Combined with a rotation that moves the write
endpoint (`PurgeAndWrite`, `WriteOnly`) it is refused as
`WriteEndpointDeclaredTwice`; with `PurgeOnly` it composes. Validated on a
single site; multi-site is not yet validated. User guide:
`docs/WRITE-ENDPOINT.md`.

### The journal is the session log, set at pod start (ADR-056)

**BREAKING for a `SlapdDatabase` that sets
`spec.replication.syncprovSessionlogSource: InMemory` or any
`spec.replication.syncprovSessionlog`:** both are now refused at admission.
Clear them before you upgrade (`docs/UPGRADING.md`).

Every delta-syncrepl database takes its syncprov session log from its own
journal, and nothing else. The init container sets the source at every pod
start, derived from the pod's own configuration, and removes an in-memory log
beside it in the same offline write; the operator writes neither attribute.
slapd cannot change the source on a running server (a live write frees memory
twice, measured on 2.6.10, 2.6.16 and 2.7.2), and the machinery that let a user
change it anyway, a startup-only table in `<cluster>-startup-config`, a guard,
two handovers and the `StartupConfigConverged` condition, is removed. A mesh
cycle had found it leaving a database with no session log at all.

A database added to a running pod has no session log until that pod restarts.
That costs a present phase on a consumer's fallback, never data; nothing
reports it, and the operator does not restart the pod. After adding a database,
or enabling replication on a running cluster, restart the read-write pods one at
a time, per site, once every read-write pod's journal shows `minCSN`; one write
after all sites have synced ordinarily does it.

Both steps follow from how slapd behaves today, on any delta-syncrepl
deployment of OpenLDAP 2.6 and 2.7: the source cannot be set on a running
server, and a provider restarted while its journal has no `minCSN` can crash at
every start until a write is logged. `docs/SLAPD-BEHAVIOUR.md` has the
mechanism and the check, ADR-056 decision 8 the reasoning. The operator leaves
the restart to the administrator for now (ADR-056 amendment of 2026-12-13). The
in-memory log and the sizes return when slapd can change the session log on a
running server.

The operator upgrade rolls each cluster once: the pod template loses the
ConfigMap's volume.

### slapd's write timeout can be set (`spec.tuning.writeTimeout`)

`SlapdCluster.spec.tuning.writeTimeout` sets `olcWriteTimeout`: how long a write
to a client may wait before slapd closes that connection. Nothing changes
unless you set it; unset is slapd's default, which never closes one.

It bounds a behaviour of slapd. A `cn=config` change pauses slapd until every
running operation has finished, and a thread waiting to send to a consumer that
no longer reads does not finish. Measured on a three-site mesh with one site
cut off: without a timeout a `cn=config` change froze a pod for 314 s; with
`60s` the blocked write failed after 60.05 s and a change made 14.5 s into the
block froze the pod for 45.5 s. One run per arm.

The timeout is global: it closes any connection whose pending write waits
longer, an ordinary slow client included. Size it longer than the longest time
a live consumer of yours stops reading. There is no default and no recommended
value; what is and is not measured is in `docs/SLAPD-BEHAVIOUR.md`.

It converges live on every pod, read-write and read-only, with no restart. The
live-modify hang once recorded for this attribute did not reproduce in 688 live
modifies and was most likely the pause freeze above (ADR-024 amendment of
2026-12-10). A change made while a pod is already frozen waits behind the
freeze; set it before you need it.

### A pod that has not recovered its own writes is read-only (ADR-036)

A pod rebuilt under its old serverID never got back the entries it had written
itself if anything wrote to it before it had caught up: one local write makes
its sync cookie claim it is current for its own serverID, and every provider
then withholds exactly those entries. Measured: 0 of 50 recovered, 1260 entries
short, with `ReplicationConverged` true and `slctl inspect` clean.

A data database with no history on its pod now starts `olcReadOnly: TRUE`
(created so by the operator, stamped so by the init container when the data
volume is gone, and by the restore Job) and is released once every copy that
may remember the pod's writes has answered and none is ahead. A new cluster
releases at once. A held pod serves reads, replicates and refuses writes;
`AuthorshipRecovered` and `status.authorshipHolds` on the `SlapdDatabase` name
it. Existing databases are unaffected. Procedure: `docs/UPGRADING.md`.

### An interrupted refill restarts from empty (ADR-036)

A held pod stopped while it refilled from its peers used to come back missing
entries for good, with every CSN check green: at startup slapd generates a
`contextCSN` for a database with entries and none stored, so the partial copy
read as current and was released. The init container now marks a data
directory it finds empty, and at a later start wipes a marked database that is
still held, data and journal, so the refill starts again from empty. While
held, the data database refuses every replication identity, so it serves no
full refresh of a partial copy, and runs with `olcDbNoSync` off; the release
lifts both. Upgrade the operator and the init image together
(`docs/UPGRADING.md`).

### The legacy replication identity is retired (ADR-027 step 4)

**BREAKING for a mesh with a site on v0.1.0 or earlier**, or with an
`externalPeers[].bindDN` that pins `cn=replication,<suffix>` of a slaptain peer:
upgrade every site to v0.1.1 or later and remove the pin first
(`docs/UPGRADING.md`).

The operator no longer creates `cn=replication,<suffix>` in the data tree and no
longer grants it read or unlimited `olcLimits` on the data database and its
journal. Replication, the operator's CSN monitoring and `slctl --as replication`
use only the node-local `cn=repl-<db>,cn=slaptain-auth`. The legacy entry was
create-only, so rotating the Secret never changed its password: while it was
granted, a leaked replication password stayed a working read credential over the
whole tree and its journal. An existing entry is left in place and is inert;
deleting it is a manual, optional step.

CSN monitoring of an external peer now binds as the identity this cluster's
stanza for that peer presents, including `bindDN` and `bindPasswordSecretName`
when set. It used to try the node-local DN and then guess `cn=replication`,
always with the local password, so it could read a foreign source only when that
source's password happened to equal ours.

The restore preflight's replication-password check is removed, together with
the backup Job's `cn=replication` dump and the `replication-pw-hash` object
metadata (ADR-014 amendment 2026-12-01). `skipReplicationPasswordCheck` is a
deprecated no-op.

## v0.6.0

### One rolling restart, for two reasons

Two changes here touch the slapd Pod template — the default spread constraint
that arrives with `spec.placement`, and the cache labels the operator now
stamps on everything it creates. They land in the same release, so an upgrade
replaces every slapd Pod **once**, not twice. Both fleets roll: read-write,
and read-only where `readReplicas > 0`.

Nothing moves. Every pod comes back on the node it was already on, because its
PVC is `ReadWriteOnce` on local storage and the PV's node affinity admits
exactly one node. ADR-035 permits an operator upgrade to change the pod
template once; this is the release doing it on purpose, and
[`docs/UPGRADING.md`](docs/UPGRADING.md) is the procedure.

### New: `spec.placement`, and pods spread across nodes by default (ADR-043)

`spec.placement` passes `nodeSelector`, `affinity`, `tolerations` and
`topologySpreadConstraints` to both pod templates verbatim, and adds exactly
one thing of its own: when `topologySpreadConstraints` is unset, the operator
writes a single constraint per fleet — `maxSkew: 1` over
`kubernetes.io/hostname`, `whenUnsatisfiable: ScheduleAnyway`, selecting that
fleet of that cluster alone. Writers spread among writers, readers among
readers; one combined group would let every writer share a node while the
per-node totals still looked even.

**Unset means one constraint, not none.** A list you supply replaces the
generated one entirely and is never merged with it: Kubernetes rejects two
constraints on one pod sharing a `{topologyKey, whenUnsatisfiable}` pair and
ignores `labelSelector` when deciding that, so a merge would make your own
hostname constraint unschedulable from a value you cannot see. An explicit
empty list (`[]`) asks for no constraint at all.

**`ScheduleAnyway` is deliberate.** The first scheduling decision is the only
one this workload gets — with `WaitForFirstConsumer` local storage the volume
binds where the pod first lands and pins it there for the life of the PVC. A
hard constraint can strand a pod permanently, because the only node it may use
is the one being refused. So the default protects the *next* pod created from
scratch — a scale-up, a rebuild, a fresh cluster. It does not rebalance an
existing cluster and cannot.

Full guide: [`docs/PLACEMENT.md`](docs/PLACEMENT.md).

### The operator caches only what it labelled (ADR-044)

The operator used to cache every Secret, ConfigMap, Service, StatefulSet, Job and Pod in the cluster.
On a cluster with 84 namespaces that came to 553Mi against the chart's 128Mi limit,
and the operator was OOM-killed before it reconciled anything.

Everything the operator creates now carries `app.kubernetes.io/managed-by: slaptain`
and `ldap.chuck-chuck-chuck.net/cluster: <SlapdCluster name>`,
and the cache holds those six kinds only when they carry the second label.
A Secret you bring is read from the API server instead, and the operator never labels it.
Label it `ldap.chuck-chuck-chuck.net/cluster: <cluster name>` yourself if you want it cached,
or `multi_cluster` if several clusters use it.

The operator's memory with the filtered cache is not measured yet.

### The data database gets a syncprov checkpoint — and the reason is not ITS#9398 (ADR-045)

`olcSpCheckpoint: 100 10` is now written to every replicated **data** database's
syncprov overlay unless the `SlapdDatabase` declares its own value, and
converged onto overlays that already exist. v0.5.0 did the same for the
*accesslog* database at `1 1`; that value is unchanged and this is a different
attribute on a different overlay.

**Why the absent state was not "OpenLDAP's behaviour".** It was OpenLDAP's
behaviour minus the startup repair upstream assumes is there. The Admin Guide
says a database is scanned at startup for `entryCSN` values greater than the
stored `contextCSN`, and names shortening that scan as a reason to configure a
checkpoint. That scan is `FIND_MAXCSN`, gated `!SLAP_DBCLEAN(be)`, and
`back-mdb` sets that flag unconditionally — `/* mdb is always clean */`,
identical in 2.6.10 and 2.7.1. On the only backend slaptain ships the scan never
runs. So the documented *cost* of omitting a checkpoint is one we never pay, and
the undocumented *consequence* — a stale, unrepaired advertised `contextCSN` —
is one we always do.

**Measured** (single node, `slapd 2.7.2-0+pure1`, back-mdb, `SIGKILL`, restart):
with no checkpoint `contextCSN` was absent on disk and **regenerated ahead of
all content**; with a checkpoint the stale on-disk value was served unrepaired
with entries beyond it. On a two-node mesh the stale own-serverID value
self-healed on the first outbound refresh — the staleness is itself what makes
the peer believe it has changes to send. A **non-replicated** cluster has no
such path at all, and a pod that came back with a regenerated `contextCSN` will
discard its own entries when a peer later replays them.

**Why `100 10` and not `1 1`.** `1 1` closes the window on the operation itself,
which is exactly why the accesslog database takes it — there the window is a
permanent correctness cliff. On the data database it doubles writes into the
data environment on the hot path, unmeasured; the accesslog's value was bought
with a load-harness arm and this one would not be. `100 10` is what the
ecosystem converged on (Symas, Ubuntu, Bitnami). Our own charts and fixtures
shipped `500 15`, which is the man page's *example* and has no provenance beyond
that — they no longer set it, so the default is the shape the suite runs.

**Cost:** one suffix-entry modify in the data environment per 100 writes. None
in the accesslog environment: `syncprov_checkpoint` sets `o_dont_replicate` and
`accesslog_response` skips such operations, so ADR-037's scarce write path is
untouched. It is a converged `cn=config` attribute, so it rolls no pod.

**The window narrows, it does not close.** A checkpoint is only tested after a
successful write, so the last write before an idle period is never flushed at
any setting. What the default removes outright is the
regeneration-ahead-of-content case, because a checkpointed database always has a
`contextCSN` on disk to load.

**To decline it:** `syncprovCheckpoint: none`. See
[`docs/UPGRADING.md`](docs/UPGRADING.md) for what it does to a mesh you already
run, and ADR-045 for the full reasoning.

### slapd's open-file limit no longer comes from the node (ADR-048)

The slapd images gain an entrypoint, a small C launcher, that **sets**
`RLIMIT_NOFILE` to `min(hard limit, 65,536)` before exec'ing slapd — up or
down, not only down.

slapd reads the soft limit once, at startup, and uses it for two things at
once: its descriptor allowance, and the length of its connection table
(`ch_calloc(dtblsize, sizeof(Connection))`, indexed by descriptor number). The
`FD_SETSIZE` clamp applies only to the `select(2)` build, so on Linux nothing
bounds it. That single conflation produces both failure modes, which is why one
value fixes both: an inherited 2²⁰ costs roughly 720 MiB of connection table
before the first client connects, and systemd's default `1024:524288` leaves
slapd 1024 descriptors in total — both listeners, every client, every syncrepl
connection to every peer and the LMDB files.

Raising the soft limit toward the hard limit needs no privilege, so this works
as UID 1024 with every capability dropped. The launcher passes its arguments
through unchanged, so nothing about how the operator starts slapd changes — but
it is an `ENTRYPOINT`, and a pod spec that sets `command:` would skip it. The
operator sets `args:` only, and a unit test now holds it to that.

### Also in this release

- **Go 1.26.11** in all three modules and both builder images, closing
  GO-2026-6859 in `net/http` — the one vulnerability our code actually reached.
- **`golang.org/x/net` 0.62.0 and `cel-go` 0.30.0**, the module findings that
  have a released fix. Nothing here calls either; `x/crypto/openpgp`'s advisory
  has no release to move to and stays open deliberately.
- **e2e runs in CI**: a smoke tier on every push to a pull request labelled
  `dev images`, and a slow tier behind a second label, both on a kind cluster
  against that commit's branch-tagged images.
- **Getting a BuildKit worker** in [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md):
  the three kinds of worker, the rootless `buildkitd` systemd user service, and
  the three ways it bites.
- `docs/BACKLOG.md` records that the accesslog checkpoint's convergence does not
  retrofit onto an overlay that already exists — it constructs the overlay DN
  while slapd stores the indexed one it assigned.

## v0.5.0

Three defaults move in this release. Two of them change which binary your pods
run, and one of them is the answer to v0.4.0's known issue.

**This page is what changed and why.**
[`docs/UPGRADING.md`](docs/UPGRADING.md) is what it does to a mesh you are
already running — when each change lands, which conditions go False while it
does, and the exact opt-out for each. Read it before upgrading an existing
deployment; a fresh install does not need it.

### The accesslog database gets a syncprov checkpoint — ITS#9398

`olcSpCheckpoint: 1 1` is now written to every accesslog database's syncprov
overlay, and **converged onto overlays that already exist** — which is all of
them, because the attribute has never been written before.

This addresses the precondition for the stale-cookie storm listed as a known
issue in v0.4.0. A log database's `contextCSN` is written only by a checkpoint
or a clean shutdown, while its `minCSN` is durable from the first write
carrying a serverID the log has not seen; an unclean stop in between leaves
`minCSN` naming a serverID `contextCSN` has never heard of, and that pod then
refuses **every** consumer of that log, permanently.

**What is established, and what is not.** The controls are unambiguous — with
`100 5` a `SIGKILL` produced a 1473/s storm, with `1 1` it produced none. Two
consecutive three-site mesh cycles have now run clean, against six prior
reproductions. That is a series starting, not a proof; the failure is a race
and a run that does not hit it proves nothing on its own.

**`1 1` is not a dial.** The checkpoint has to fire on the log entry's own
operation, so that `contextCSN` reaches disk before `minCSN` gains the new
serverID. Any larger value reopens the window between two adjacent operations,
which is exactly what `100 5` measured.

**Cost**, measured on a load harness as its own arm: no throughput or latency
penalty — 270,277 ops/s at p99 16.9 ms. Replication stays current to
255,903 ops/s, where the same setup without the checkpoint stays current to
roughly 7 % higher before lag reaches one second. A ceiling moving at a quarter
of a million operations per second, on bare metal with fast local storage.
Slower or shared storage is not measured, which is what the opt-out is for.

### Breaking: the default slapd image is now the PURE build

The unsuffixed `slapd`/`slapd-init` tags used to carry slaptain's behaviour
patches. They now carry the pure build — the same upstream OpenLDAP 2.7.1, from
the same packaging fork, with none of our patches. The patched pair moves to
`<tag>-ol2.7.1-slaptain`.

**The tag string does not change, so an unpinned cluster rolls onto a different
binary on operator upgrade without its pod template looking any different.**

Only clusters using `spec.rotation` with a phase-staggering mode are affected:
the per-pod purge phase is a third field of `olcAccessLogPurge` that upstream
slapd rejects. The journal stays bounded, the pods purge in step instead of on
the grid, and the operator says so with
`AccesslogPurgeConverged=False/PurgePhaseUnsupported`. To keep today's
behaviour, ask for the flavour by name:

```yaml
spec:
  images:
    select:
      flavour: slaptain
```

Nobody should have to run a patched slapd in production without having chosen
to, and until now everybody did without being told.

### New: `spec.images.select` — pick a build by what it governs

```yaml
spec:
  images:
    select:
      storageFormat: lmdb1.0   # what can open your volumes — lmdb1.0 | lmdb0.9
      flavour: pure            # whether you run our patches — pure | slaptain
```

Four slapd/slapd-init pairs, selected by two axes named for what they decide
rather than by a tag you have to decode. It drives **both** images from one
declaration, so ADR-021's "pin both or neither" stops being a rule you can
violate. An explicit `spec.images.slapd.tag` still wins and is used verbatim.

Keyed on the storage format rather than a version, deliberately: newer slapd
builds keep shipping under the same selection, and the only thing that can
strand a volume is the axis you pinned yourself.

**What the two formats actually are.** `lmdb0.9` is OpenLDAP **2.6**, `lmdb1.0`
is OpenLDAP **2.7**. They are named for the on-disk format because that is the
property that decides whether a given build can open your volumes — the two are
mutually unreadable, which is why crossing them is a dump-and-reload rather
than an upgrade.

**And they are built very differently**, which is worth knowing before you pick
one:

| selection | where the slapd binary comes from |
|---|---|
| `lmdb0.9` + `pure` | **Debian's own `slapd` package**, installed from the archive at a pinned version. Not built by us at all. |
| `lmdb0.9` + `slaptain` | Debian's own **source** package, rebuilt with our patches applied on top. |
| `lmdb1.0` + `pure` | **Our build**, from pristine upstream 2.7.1 with Debian's packaging forward-ported onto it. No patches of ours. |
| `lmdb1.0` + `slaptain` | The same build, with our patches. |

So on the 2.6 line you can have the distribution's own binary, byte for byte,
and that is the most conservative thing slaptain can offer. The 2.7 line has no
such option: **no distribution packages OpenLDAP 2.7 yet.** It is released and
supported upstream, but it is recent and not widely deployed, so shipping it at
all means maintaining a forward-ported packaging fork — which is what
`images/openldap-deb/` is.

**Why carry that cost, if 2.6 is what the world runs?** Two reasons, and the
second is the one that made it the default:

1. This project leans forward. Anyone running a young operator for multi-master
   OpenLDAP is not waiting on a distribution to package 2.7.
2. **It avoids a silent default flip later.** The two formats cannot read each
   other, so whichever line is the default, every cluster that said nothing is
   eventually billed a dump-and-reload when that default moves. Defaulting to
   2.7 now — while 2.7 is where the format line is going anyway — means
   **whoever takes the default never migrates**, and anyone on 2.6 is there
   because they chose it and can plan the move. The alternative was to default
   to 2.6 and change our minds later, on everyone else's maintenance window.

`slapd -VV` now discriminates the flavours — a patched build reports a version
ending in `+slaptain<N>`, a pure one `+pure<N>`. Before this release both
reported the same string, which made the `PurgePhaseUnsupported` message's own
advice unfollowable.

### The session log is sourced from the journal by default

`SlapdDatabase.spec.replication.syncprovSessionlogSource` unset now means
`Accesslog` where it meant `InMemory`. The in-memory session log does not
survive a restart, so a consumer reconnecting after one falls outside the
window and takes a full-DIT refresh it did not need; the journal is already on
disk and already written.

The attribute is startup-only, so this **lands at each pod's next restart
rather than at upgrade**, and every database reports
`StartupConfigConverged=False/RestartRequired` until then. That is expected
rather than an error, and `docs/UPGRADING.md` says what to do about it (mostly:
nothing).

`syncprovSessionlogSource: InMemory` keeps the old behaviour.

### New: `spec.rotation.mode`

The purge rotation's two halves — staggering each pod's purge, and moving the
write endpoint off the pod that is purging — are separately settable:
`PurgeAndWrite` (unset, and the only shape measured end to end), `PurgeOnly`,
and `WriteOnly`, which needs no patched image because repointing a Service is
not something slapd has to understand. The latter two are tier 2 and carry less
evidence; [`docs/PURGE-ROTATION.md`](docs/PURGE-ROTATION.md) states which
quantity was measured for each.

### Also in this release

- **ADR-039** (two tiers of support): "supported" was doing two jobs — *have we
  validated this* and *will the operator produce a valid cluster if you set it*.
  Conflating them withholds a knob rather than labelling it. Tier-2 surfaces are
  now labelled where they are offered, and the evidence travels with the knob.
- **ADR-040** (data-plane image identity) and **ADR-041** (a pod says what
  format its volume is). ADR-041 is designed, not built: a wrong
  `storageFormat` still crashloops with slapd's own `MDB_INVALID: File is not
  an LMDB file … Restore from backup!`, which is wrong and destructive advice
  on a healthy volume, and the stuck pod then blocks its own replacement.
  `docs/OPENLDAP-VERSIONS.md` says so plainly and gives the manual recovery.
- **ITS#9398, corrected**: the purge is not what opens the window. A sweep that
  matches nothing writes nothing; `accesslog_response` advances `minCSN` on the
  first logged write carrying a new serverID, with no sweep involved. The
  upstream-facing reproduction document is corrected throughout.
- The README explains the four images, the selector and the purge rotation, and
  no longer justifies OpenLDAP 2.7 with a reason that had been retracted.

## v0.4.0

### Breaking: `accesslogPurge` becomes an object

`SlapdDatabase.spec.replication.accesslogPurge` was a string; it is now an
object, and **the purge schedule moves to the cluster**. This affects you even
if you never touch the new feature.

A *stored* string value fails the typed LIST for the whole result set, so the
`SlapdDatabase` controller stops reconciling **cluster-wide, in every
namespace** — not just for the database holding it. Clear the field on every
`SlapdDatabase` at every site **before** upgrading the CRDs; under the old CRD
the field is still typed `string`, so patching in the object form is rejected.

`docs/UPGRADING.md` has the exact order, the commands, and what to do if you
upgraded first.

### New, and EXPERIMENTAL: the accesslog purge rotation (ADR-037)

Off by default. The accesslog purge stalls writes on the provider running it;
this gives each pod its own purge *phase* on an absolute grid and moves a
`<cluster>-write` Service endpoint ahead of the grid by a declared `leadTime`,
so the pod taking writes is never the pod purging.

**This is a tier-2 surface (ADR-039): configurable, honestly reported, and not
yet asserted fit for production.** What is missing is operating experience, not
code. Three things make it unlike a conventional slapd deployment:

- **It needs a slapd carrying our `accesslog-purge-phase` patch.** The per-pod
  phase is a third value of `olcAccessLogPurge` that upstream OpenLDAP does not
  have. A stock build refuses it, the operator falls back to the two-value form
  and reports `AccesslogPurgeConverged=False/PurgePhaseUnsupported` naming the
  version you need — nothing breaks, but nothing rotates.
- **It couples your write endpoint to each provider's internal purge
  schedule.** Rotating the write target of a multi-provider cluster is ordinary
  OpenLDAP; doing it in step with the purge is not something conventional
  deployments do, and field experience is thin everywhere.
- **Its benefit is conditional on your clients.** A deployment whose write
  connections outlive `leadTime` measures *worse* with this on than off.

Known use cases are narrow: migrations, and bulk provisioning with short-lived
write clients. **Feedback wanted, positive or negative** — what you ran and what
you measured. ADR-037's seventeenth amendment lists the arms nobody has run.

User guide: `docs/PURGE-ROTATION.md`. Design record: ADR-037 (still `Proposed`,
deliberately).

### Note on the default slapd image

The default `slapd` image carries our `accesslog-purge-phase` patch on top of
OpenLDAP 2.7.1, built from the vendored packaging fork in
`images/openldap-deb/` and versioned `2.7.1-0+slaptain3` (`slapd -VV`). It is a
behaviour patch, not packaging, and `debian/changelog` records what it changes
and why — including one deliberate change to stock behaviour it could not avoid.

### Known issue: ITS#9398 after a pod loses its disk

A pod that is rebuilt from replication (ADR-012 case 2) can come back with a
`minCSN` on its accesslog database naming a serverID its `contextCSN` does not
track. That pod then answers **every** consumer of that log with `sync cookie
is stale`, permanently, while CSN convergence and every other health signal
read green. Measured again on a three-site mesh on 2026-10-22: 9358
stale-cookie lines on one pod.

This is **ITS#9398**, filed upstream in 2020 and fixed in no release including
master — the contemplated fix is blocked behind an explicitly postponed
enhancement (ITS#9225). It is not new in 0.4.0 and not caused by the purge
rotation.

**Detect it**: `slctl inspect` reports it as `accesslog-mincsn`, and
`tests/e2e.sh` runs that check at every site after the suite. **Clear it**: one
write to the affected suffix from a pod carrying each missing serverID — note
that serverID often lives at *another site*. `docs/its9398/its9398.sh heal`
does this; measured taking a storming pod to zero in under 20 s. Rebuilding the
pod also clears it. Background: `docs/ITS-9398-STORM-SIGNATURE.md` (the
detector), `docs/ITS-9398-REPRODUCTION.md` (the mechanism),
`docs/ITS-9398-HANDLING.md` (the options).

### Also in this release

- The ITS#9398 investigation: `docs/ITS-9398-REPRODUCTION.md` (the bug in pure
  slapd terms, for upstream) and `docs/ITS-9398-HANDLING.md` (how the ecosystem
  copes, and the mitigation options). ADR-021's stated reason for defaulting to
  OpenLDAP 2.7 is **retracted**: the storm is ITS#9398, open since 2020 and
  fixed in no release including master — not ITS#9580. The packaging and LMDB
  reasons for 2.7 stand on their own.
- ADR-039 (two tiers of support) and ADR-040 (data-plane image identity), both
  `Proposed`.
