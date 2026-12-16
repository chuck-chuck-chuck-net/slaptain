# Backup and Restore

slaptain backs up each database's **data tree (DIT)** to S3 and restores it into
a freshly created database, or into an existing one. The design rationale and rejected alternatives are
in [ADR-014](adrs/adr-014-s3-backup-restore.md); this document is the user-facing
how-to.

## At a glance

| You want to… | Use | Notes |
|---|---|---|
| Back up a database now | `SlapdBackup` | one-shot; `slapcat`→gzip→S3 |
| Back up on a schedule | `SlapdScheduledBackup` | cron + retention (`maxCount`/`maxAge`) |
| Restore into a **new** database | `SlapdDatabase.spec.bootstrapFrom` | one-shot, mutually exclusive with `seed` |
| Roll back an **existing** database | `SlapdRestore` | imperative, in-place, repeatable — **a true rollback only without external peers**, see below |
| Replace a lost pod | *no backup needed* | delete the pod + its PVCs; syncrepl refills it from peers |
| Roll back a **replicated deployment** | mesh-wide runbook | every site, in the right order — the operator does not orchestrate it |

All four use the same S3 `storage` block (bucket / endpoint / region /
credentials; see [S3 credentials](#s3-credentials-and-the-jobs-identity)). A backup is a **set**: the gzipped `slapcat` LDIF cut
into parts of bounded size, plus a manifest written last; the concatenated parts
are one gzip file, interchangeable with stock `slapcat`/`slapadd`. Restores are
*destroy-last* (the set is verified before any data is touched) and load every
pod directly, so a multi-replica restore needs no syncrepl refresh. Requires the
operator running with `OPERATOR_IMAGE` set (it is, in the shipped Helm chart).

## Which operation do you actually need?

Three different situations are easy to confuse, and reaching for the wrong one is
the most common way to be surprised. Only the third is a rollback.

**1. A pod lost its data** (disk failure, deleted PVCs). Delete the pod and its
PVCs and let the StatefulSet recreate them; syncrepl refills the pod from its
peers. No backup is involved. `bootstrapFrom` is the *wrong* tool here — it would
seed stale data that the mesh then heals anyway. See ADR-012.

**2. You need a database populated from an artifact** — a new site, a new
database, a migration, or re-seeding a damaged site quickly. That is
`bootstrapFrom` (or `SlapdRestore` on an existing database). On a cluster with
live external peers the result converges to **the mesh's current state**, not the
artifact's: the load is local and fast, and syncrepl then carries only the delta,
which is exactly what you want when the alternative is a full initial sync across
a WAN. It is not a rollback.

**3. You need the directory as it was at a point in time.** That is a rollback,
and on a replicated deployment it is a **mesh-wide** operation — see
[Rolling back a replicated deployment](#rolling-back-a-replicated-deployment)
below. Restoring a single site does not roll the deployment back.

If your deployment is a single cluster with no external peers, 2 and 3 are the
same thing and `SlapdRestore` does what you expect.

## What is and isn't backed up

Only the **data DIT** under each `SlapdDatabase` suffix is backed up. Everything
else — schemas, ACLs, replication topology, overlays, TLS — lives in `cn=config`
and is reconstructed by the operator from the `SlapdCluster` / `SlapdSchema` /
`SlapdDatabase` CRs. So a restore is: recreate the CRs, then load the DIT from a
backup.

The artifact is a **gzipped `slapcat` LDIF**, stored as a set of parts (see
[The backup set](#the-backup-set-layout-manifest-verification)). Concatenated,
the parts are the same format the legacy on-VM backup produces, so artifacts are
mutually restorable with stock `slapcat`/`slapadd`.

## S3 credentials and the Jobs' identity

The operator pod never talks to the store. Every operation that does runs in a
Job: the backup upload, the restore preflight, the restore download on the
read-write pods, and the retention prune. `storage.credentialsSource` says
where those Jobs get their credentials:

| `credentialsSource` | Credentials | Validated |
|---|---|---|
| `secret` (default) | static keys from the Secret `credentialsSecretName` names | e2e against versitygw |
| `aws` | the AWS SDK's default chain: IRSA (web identity), EKS Pod Identity | unit tests; run on EKS with Pod Identity, and a backup with IRSA (2026-12-15) |
| `huawei-cce-pod-identity` | the pod-identity endpoint that platform injects into the pod | unit tests against a fake endpoint; run on CCE (2026-12-15) |

`credentialsSecretName` is required for `secret` and refused for the other two,
so a Secret that would be ignored cannot be set.

**`aws` and `huawei-cce-pod-identity` have run on their real platforms**
(2026-12-15), `aws` with EKS Pod Identity (and a backup with IRSA), each with
a two-pod cluster: a multi-part backup set encrypted
with the bucket's KMS key, its verified restore into a second cluster,
retention pruning sets whole, and the Job logging the platform's role or
temporary key. A pod without its identity binding failed at Job start, naming
the source, and no node-level identity answered in its place. These were manual
runs: the e2e covers the same Jobs, ServiceAccount, labels and principal line
under `secret`, not the platform's identity binding itself. Both sources are
therefore tier 2 (ADR-039: valid, documented, off unless set), and become
tier 1 once an e2e runs against each platform regularly.

### `secret`

A Secret with two plaintext keys, in the namespace of the backup or restore:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: my-s3-creds
type: Opaque
stringData:
  access-key-id: AKIA...
  secret-access-key: ...
```

This works against AWS S3 and any S3-compatible store (Ceph RGW, versitygw,
OCI's S3-compatible API with customer secret keys, …).

### Which identity a Job runs as

Pod-identity schemes bind an identity to a ServiceAccount, and some also select
pods by a label. Three fields reach the pod of every Job that talks to the
store:

```yaml
storage:
  serviceAccountName: ldap-backup     # unset: the namespace's default
  podLabels: {...}                    # the operator's own label keys are refused
  podAnnotations: {...}
```

`podLabels` may not set `app.kubernetes.io/{name,instance,component,managed-by}`
or any key under `ldap.chuck-chuck-chuck.net/`: the operator selects and reaps
its Jobs by those. The read-only pods' restore Job only deletes files and takes
none of the three.

### `aws`: IRSA or EKS Pod Identity

The Job sets no key; the SDK finds the identity the platform gave the pod.
With **EKS Pod Identity**, associate the role with the ServiceAccount
(`aws eks create-pod-identity-association --cluster-name <cluster> --namespace
<ns> --service-account ldap-backup --role-arn <role-arn>`), then:

```yaml
storage:
  bucket: my-ldap-backups
  region: eu-central-1
  credentialsSource: aws
  serviceAccountName: ldap-backup
```

With **IRSA**, the role goes on the ServiceAccount itself:

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: ldap-backup
  annotations:
    eks.amazonaws.com/role-arn: <role-arn>
```

### `huawei-cce-pod-identity`

The platform injects `HC_CONTAINER_CREDENTIALS_FULL_URI` and
`HC_CONTAINER_AUTHORIZATION_TOKEN_FILE` into a pod whose ServiceAccount has a
pod-identity association and which carries the platform's injection label. The
Job's built-in provider sends `POST {}` to that URI with the token file's
content as the `Authorization` header, reads `accessKeyId`, `secretAccessKey`,
`securityToken` and `expiration` from the `credentials` object of the answer,
retries connection errors, HTTP 5xx and 429 five times with 1 to 8 s between
attempts, and refreshes the credentials five minutes before they expire. (The
SDK's own container provider cannot read this endpoint: it sends `GET` and
expects other field names.)

```yaml
storage:
  bucket: my-ldap-backups
  endpoint: https://<the platform's regional object storage endpoint>
  region: <region>
  addressing: virtual
  credentialsSource: huawei-cce-pod-identity
  serviceAccountName: ldap-backup
  podLabels:
    <the platform's injection label>: "on"
```

A Job allowed egress only to the store also needs the pod-identity endpoint the
injected URI names.

A pod without the injection label fails at once (`HC_CONTAINER_CREDENTIALS_FULL_URI
is not set`). A pod whose ServiceAccount has no pod-identity association gets the
variables, but the endpoint answers every request with `HTTP 500`, so the Job
fails only after its five attempts, with a message that reads like an outage:
check the association first.

### Each Job logs the principal it obtained

Before it touches the store, every store Job obtains its credentials and logs
one line, never a secret:

```
credentials: source=secret accessKeyID=AKIA… expires=never
```

the access key id cut to its first four characters, and the expiry of
temporary credentials. With `aws` it also asks STS `GetCallerIdentity` once,
within 5 s, and logs the role it answered with, or that it could not
(`caller identity: not available (...)`); STS failing is never a Job failure.
A node-level grant answering before the pod's own identity shows up here.
Credentials that cannot be obtained fail the Job at this point, naming the
source.

### Addressing

`storage.addressing` is `path` (the bucket in the URL path) or `virtual` (the
bucket in the host name). Unset keeps the behaviour from before the field
existed: path-style for a custom `endpoint`, which most S3-compatible stores
need, and virtual-hosted style for AWS S3. Set it when the store refuses one: a
store that requires virtual-hosted requests may answer path-style ones with a
`403` that reads like a credentials error, and a store whose certificate does
not cover bucket subdomains fails virtual-hosted requests at the TLS handshake.
`virtual` also needs the bucket's host name to resolve from the Job's pod.

### Checksums

The Jobs ask the AWS SDK for request checksums only where an operation requires
them, as the SDK did before 2025. Its newer default adds a CRC32 to every
upload, which a store that does not implement it refuses with
`XAmzContentSHA256Mismatch`. Integrity does not depend on it: the manifest
records a sha256 per part, and a restore checks every part before it scales
anything down.

### Server-side encryption

```yaml
storage:
  serverSideEncryption:
    mode: kms
    kmsKeyID: <key id or ARN>   # required; sent as given
```

sends `x-amz-server-side-encryption: aws:kms` and the key id with every upload.
Unset `serverSideEncryption` sends no encryption header and the bucket's
default applies:

| You want | Set |
|---|---|
| the bucket's default encryption | no `serverSideEncryption` |
| a specific key, whatever the bucket's default | `mode: kms` and `kmsKeyID` |

`mode: kms` without `kmsKeyID` is refused. Without a key id the store picks the
key, and that is not the bucket's default: AWS S3 picks the account's
AWS-managed key `aws/s3`, and Huawei OBS its platform key. The objects would be
encrypted, but under a key whose policy you do not control, and a policy that
grants the Job only the bucket's key gets `403` on the upload.

Reads need nothing: the store decrypts. A bucket that encrypts with
KMS needs the Job's identity to be allowed to generate data keys with that key;
every object is one request, so no per-part decrypt permission is needed.

## On-demand backup — `SlapdBackup`

```yaml
apiVersion: ldap.chuck-chuck-chuck.net/v1alpha1
kind: SlapdBackup
metadata:
  name: nightly-2026-06-08
spec:
  databaseRef: my-database        # the SlapdDatabase to back up (same namespace)
  storage:
    bucket: my-ldap-backups
    prefix: prod                  # optional; the set is <prefix>/<cluster>/<db>/<ts>/
    endpoint: ""                  # empty for AWS S3; set for S3-compatible stores
                                  # (resolved from the backup/restore Jobs'
                                  # namespace; for an in-cluster S3 service
                                  # use an FQDN like svc.namespace.svc)
    region: eu-central-1
    credentialsSecretName: my-s3-creds
    # partSize: 1Gi               # largest part; default 1Gi, minimum 1Ki
    # stagingSizeLimit: 2Gi       # bound the Job's staging emptyDir; default none
  # compression: gzip             # only value supported
  # podAffinity: true             # see "Scheduling" below
```

The operator creates a co-located Job that runs `slapcat` against pod-0's data
PVC, cuts the gzipped dump into parts, and uploads them to S3. Watch it:

```bash
kubectl get slapdbackup nightly-2026-06-08 -o wide
# PHASE: Pending → Running → Completed   (status.path holds the set's manifest key)
```

A completed `SlapdBackup` is an immutable record. Failed backups stay `Failed`
for inspection (check the `<name>-backup` Job's logs).

### The backup set: layout, manifest, verification

A backup is a set of objects under one prefix:

```
<prefix>/<cluster>/<database>/<timestamp>/part-0001.ldif.gz
                                         /part-0002.ldif.gz
                                         …
                                         /manifest.json
```

`<timestamp>` is the `SlapdBackup`'s creation time, `%Y%m%dT%H%M%SZ` in UTC.
This layout is a contract for anything else that reads the bucket.

- **Each part is a complete gzip stream** of at most `storage.partSize` bytes
  (default `1Gi`), so the parts concatenated in name order are one valid gzip
  file of the whole LDIF: `cat part-* | gunzip` needs no special tool. The bound
  is on the compressed bytes. A part other than the last holds at least
  `partSize` minus the worst case of the next chunk of the dump (at most 1 MiB of
  LDIF), so with the default every part but the last is nearly full; with a very
  small `partSize` parts come out at about half of it.
- **Every object is uploaded with one `PutObject`**, never as a multipart upload,
  so no object depends on the dump's size, and a bucket policy without the
  multipart permissions suffices.
- **`manifest.json` is written last** and marks the set complete. A set without
  one is incomplete, an interrupted backup for instance, and is never restored.
- **Staging holds the whole compressed dump.** The Job dumps, then uploads, from
  an `emptyDir`; size the node's ephemeral storage for the compressed dump (about
  a fifth of the LDIF) or bound it with `storage.stagingSizeLimit`. The restore
  Jobs stage the same amount, and honour the same limit from the source's
  `storage`.

The manifest records the set and the circumstances of the backup:

```json
{
  "formatVersion": 1,
  "cluster": "slapd",
  "database": "db",
  "suffix": "dc=example,dc=org",
  "timestamp": "2026-12-15T10:00:00Z",
  "sourcePod": "slapd-0",
  "sourceContextCSN": ["20261215100000.000000Z#000000#001#000000"],
  "databases": ["db", "other"],
  "entryCount": 3001,
  "ldifBytes": 191767,
  "parts": [
    {"name": "part-0001.ldif.gz", "size": 2069, "sha256": "…"},
    …
  ]
}
```

`sourceContextCSN` is the artifact's place in the replication timeline: per
serverID, the newest of three values. The suffix entry's `contextCSN` is what
slapd last stored, at a syncprov checkpoint or a clean shutdown, and trails the
writes since. The newest `entryCSN` among the dumped entries covers the writes
since, but cannot show a serverID whose entries were all deleted, and no
entry shows a delete. The third value covers deletes: `status.sourceContextCSN`,
the source pod's live `contextCSN`, read before the backup Job exists, so the
dump holds everything up to it. The manifest is therefore never behind
`status.sourceContextCSN`. It is empty for a database without replication.
When that read failed (logged; `status.sourceContextCSN` then stays unset), the
manifest has only the dump's two values and may trail a delete made since
slapd's last checkpoint. `databases` lists the cluster's databases when the backup ran, so a
database that was not backed up shows in the backup record itself.
`status.sizeBytes` on the `SlapdBackup` is the sum of the parts, as the backup
Job reports it through its upload container's termination message.

**A restore verifies the set.** Before anything is scaled down, the preflight
downloads the manifest and every part and checks each part's size and sha256;
then each restore Job checks them again as it downloads. A set without a
manifest, or with a part missing, shorter, longer or altered, is refused with
the part named, and the cluster keeps serving:

```
preflight failed for my-database: backup set prod/slapd/db/20261215T100000Z/:
part part-0002.ldif.gz has sha256 …, the manifest records …
```

The preflight runs in a Job, `<database>-preflight-<restore id>-<hash>`, on the
operator image with the restore's storage settings and credentials, like every
store operation: the operator pod does not talk to the store. The Job reads the
whole set, so it takes as long as downloading the compressed dump once, and
reports its verdict (pass or refusal, the part refused, the manifest's entry
count, whether the source was verified) through its termination message, which
the operator copies into the restore's status:

- a refused source is checked again by a new Job 30 seconds later, so the same
  restore goes through once the set is repaired;
- a Job that cannot start (an image it cannot pull, a missing credentials
  Secret) is reported in `status.restore.message` while it waits, and fails
  after an hour, the Job's deadline;
- a Job deleted by hand is created again; only a verdict read from the Job the
  operator created for this restore and this source counts.

Nothing is scaled down until every database's Job has reported a pass. Restore
from a set by naming its `manifest.json` (a `backupRef` does that for you);
naming one part is refused.

### What an artifact actually is — and what the record tells you

An artifact is **one pod's view of the DIT at one moment**: the Job always
`slapcat`s pod-0. On a converged cluster that is the whole truth. On a
replicating cluster that is momentarily behind, it is not — a write ACKed
through the ClusterIP Service may have landed on another pod and not yet reached
pod-0, in which case it is legitimately absent from the artifact. This is
inherent to backing up one replica of a replicating set, not a fault, and it is
most likely on a freshly created or freshly restarted cluster, where consumer
sessions can still be inside their retry window. It happened to us on
2026-09-12; see the ADR-014 amendment of that date.

A backup therefore always runs — it is never gated, delayed or refused on
replication health — and records the circumstances it ran under:

```bash
kubectl get slapdbackup nightly-2026-06-08 \
  -o jsonpath='{.status.sourcePod}{"\n"}{.status.sourceContextCSN}{"\n"}'
kubectl get slapdbackup nightly-2026-06-08 -o yaml | grep -A5 SourceConverged
```

| Field | What it tells you |
|---|---|
| `status.sourcePod` | Which pod the bytes came from. |
| `status.sourceContextCSN` | That pod's `contextCSN` vector, normally recorded just before the Job is created — so everything in it is certainly in the dump (a lower bound on the artifact's place in the replication timeline). If the record was lost to a failed status write and repaired on a later pass, it is instead the source's position *at recording time* and may name changes the artifact does not contain; the `SourceConverged` message says so explicitly when that happened (ADR-014 amendment 2026-09-15). The LDIF embeds the vector from the dump itself; this is the copy you can query without downloading the object. |
| condition `SourceConverged` | What the `SlapdCluster` said about replica convergence at the time (it mirrors the cluster's own `ReplicationConverged` condition, with its message and timestamp). `NotReplicated` means there was nothing to be current with. |

`SourceConverged=False` does not mean the artifact is bad — it means the source
was known to be behind some peer, and a write accepted elsewhere in the seconds
before the backup may not be in it. Treat it as the first thing to check when a
restored tree is missing something you are sure was written. The verdict is only
as fresh as the cluster's CSN monitoring tick (60 s), and an idle database reads
converged even across a broken link (ADR-008 amendment) — it is a recorded
observation, not a guarantee.

### Looking at the object — `slctl aws`

The CR says what it did; the bucket says what is there. `slctl aws` runs your
**local** `aws` CLI with the endpoint and credentials taken from a slaptain
resource, so inspecting a backup needs no in-cluster client pod:

```bash
slctl aws --from slapdbackup/nightly-2026-06-08 \
  s3 ls s3://slaptain-backups/ --recursive --human-readable

KEY=$(kubectl get slapdbackup nightly-2026-06-08 -o jsonpath='{.status.path}')
slctl aws --from slapdbackup/nightly-2026-06-08 s3 cp "s3://slaptain-backups/$KEY" -
slctl aws --from slapdbackup/nightly-2026-06-08 \
  s3 cp --recursive "s3://slaptain-backups/${KEY%manifest.json}" ./set/
cat ./set/part-*.ldif.gz | gzip -dc | head
```

Everything slctl does not recognise is handed to `aws` verbatim, so `s3api`,
`--profile`-free one-offs and shell pipelines all work normally.

Two properties worth knowing:

- **The source is always named.** `SlapdBackup`, `SlapdScheduledBackup`,
  `SlapdDatabase` (`spec.bootstrapFrom.s3`) and `SlapdRestore`
  (`spec.source.s3`) all carry an `S3StorageSpec`, and on a real cluster they
  disagree — a nightly writing one bucket, a restore reading another. So
  `--from <kind>/<name>` is required; the short names `sb`/`ssb`/`sd`/`sr`
  work. slctl discovers *connection details*, it does not guess *intent*.
- **A cluster-internal endpoint is port-forwarded.** `spec.storage.endpoint` is
  written for the pods that use it, so it is usually a Service DNS name that
  does not resolve on your machine; slctl forwards to the Service's pod and
  rewrites the endpoint to `localhost`. An external endpoint is used as-is, and
  an empty one means real AWS S3. Credentials go into the `aws` process's
  environment, never its command line; only `credentialsSource: secret` has
  credentials slctl can read, and it refuses the other sources. `--verbose` prints the port-forward and
  the full invocation, with the secret access key masked.

### Scheduling

The backup Job is pinned (required PodAffinity) to the node running pod-0 so it
can mount that pod's `ReadWriteOnce` data PVC. On a cordoned/full node the Job
may stay `Pending` until co-location is possible. Set `spec.podAffinity: false`
to drop the pin (a node able to mount the PVC must then be available).

## Scheduled backups — `SlapdScheduledBackup`

```yaml
apiVersion: ldap.chuck-chuck-chuck.net/v1alpha1
kind: SlapdScheduledBackup
metadata:
  name: nightly
spec:
  databaseRef: my-database
  schedule: "0 2 * * *"           # standard 5-field cron
  # suspend: false
  # immediate: false              # also fire once on creation
  storage:
    bucket: my-ldap-backups
    region: eu-central-1
    credentialsSecretName: my-s3-creds
  retention:
    maxCount: 14                  # keep the 14 most recent successful backups
    maxAge: "720h"                # and/or delete anything older than 30 days
```

Each tick creates an owned `SlapdBackup`. Retention prunes **completed** backups
beyond `maxCount` or older than `maxAge`, deleting the S3 objects first, then the
`SlapdBackup` object. Running/pending/failed backups are never pruned. The
objects are deleted by a Job per expired backup, `<backup>-prune`, on the
operator image with the backup's storage settings and credentials; the
`SlapdBackup` goes once that Job succeeded, and a failed one is retried on a
later pass.

A set is deleted whole, **manifest first**, so a set whose deletion is
interrupted can never pass as complete. The prune Job finds the set's objects by
listing its prefix, so pruning needs `s3:ListBucket` on the prefix besides
`s3:DeleteObject`; a retry after a partial deletion finds the parts the manifest
no longer names. A single-object backup from before sets is deleted as before.
A bucket lifecycle rule that expires objects by age needs nothing from slaptain:
the manifest, written last, expires last, and a set that lost parts fails
verification.

## Restore — `SlapdDatabase.spec.bootstrapFrom`

Restore is modelled as a **bootstrap source**: a *newly created* database loads
its DIT from a backup instead of being seeded. It is one-shot and mutually
exclusive with `spec.seed`.

```yaml
apiVersion: ldap.chuck-chuck-chuck.net/v1alpha1
kind: SlapdDatabase
metadata:
  name: my-database
spec:
  clusterRef: my-cluster
  suffix: dc=example,dc=org
  replication: { enabled: true, ridSegment: 0 }
  bootstrapFrom:
    backupRef: nightly-2026-06-08     # a SlapdBackup in this namespace
    # — or restore directly from the bucket: a set's manifest, or a single
    # object such as a legacy slapcat dump or a backup taken before sets:
    # s3:
    #   storage: { bucket: my-ldap-backups, region: eu-central-1, credentialsSecretName: my-s3-creds }
    #   key: prod/slapd/my-database/20261215T020000Z/manifest.json
    #   key: prod/legacy/2026-06-01.ldif.gz
```

A single object carries no manifest, so it is restored **unverified**, as every
restore was before sets. The database says which it was in its
`RestoreVerified` condition: `True`/`ManifestVerified`, or `False`/`SingleObject`.

### What restore does (and the downtime it costs)

`slapadd` is offline-only, so a restore is a **deliberate, cluster-wide service
interruption** — the same downtime as a manual `slapcat`/`slapadd` recovery,
just driven by the operator. The cluster, while restoring, reports
`status.phase: Restoring` and `status.restore`:

1. The empty database is created normally (in `cn=config`).
2. A preflight Job checks the source while the cluster still serves (see "A
   restore verifies the set" above); a refusal stops here.
3. The operator scales the StatefulSet(s) to **0** and waits for the data PVC to
   be released.
4. A per-database restore Job downloads the set, checking every part against
   the manifest again, wipes the (empty) target DB files, and runs offline
   `slapadd` into pod-0's data PVC.
5. On success the operator marks the database restored and scales back up. The
   artifact is loaded into **every** pod directly, so all replicas come up
   identical and no syncrepl refresh is needed.
6. If a restore Job fails, the cluster is **held at 0 replicas** with a loud
   status for inspection rather than scaling up a half-restored directory.

**A restored database comes back read-only** on every pod
([ADR-036](adrs/adr-036-authorship-recovery-gate.md)). The restored pods keep
their serverIDs, and the artifact may be older than entries they wrote that
other copies still hold; a write accepted before those are back would lose
them. The operator releases each pod once every copy that may remember its
writes has answered and none is ahead. On a single site that is as soon as all
pods are up, since they were loaded from one artifact. On a mesh member it is
once every declared site has answered and the pods have received what the
other sites hold. Until then the pods serve reads and refuse writes, and
`AuthorshipRecovered` on the `SlapdDatabase` names who is held and why.

`bootstrapFrom` populates a *new* database only — it never overwrites a
populated one. To roll back an **existing** database to a backup, use a
`SlapdRestore` (below). A no-downtime online (`ldapadd`-based) restore mode for
small databases is planned (see ADR-014).

### The replication password is the target's, not the backup's

A restored pod replicates as its node-local identity,
`cn=repl-<db>,cn=slaptain-auth`, which lives outside the data tree and which
the operator converges from the **target's** `<db>-credentials` Secret on every
pod (ADR-027). Nothing in the backup decides it, so a restore needs no matching
`replication-password` and preflight does not compare one. Restoring a backup
into a cluster with a different `replication-password` is an ordinary restore.

`skipReplicationPasswordCheck` (on `bootstrapFrom` and on `SlapdRestore`) is
deprecated and has no effect; it remains accepted so that manifests which set
it keep applying, and goes at the next API version.

A dump taken before ADR-027 step 4 may contain a `cn=replication,<suffix>`
entry. It is restored as ordinary data and grants nothing; see
`docs/UPGRADING.md`.

## In-place restore — `SlapdRestore`

A `SlapdRestore` loads a backup into an **existing, populated** database. It is
imperative and immutable — a command, not desired state — so to restore again you
create another `SlapdRestore`.

**What it means depends on your topology, and this is the part to get right:**

- **No external peers** (a single cluster, replicated or not): it is a true
  rollback. "Someone broke the directory; restore yesterday's backup" does
  exactly what you expect.
- **A member of a cross-cluster mesh** (`spec.replication.externalPeers` is set):
  it is a **local re-seed, not a rollback**. The data is loaded locally, and as
  each pod rejoins the mesh its peers replay every change made since the backup,
  so the cluster converges back to the mesh's current state. On a healthy mesh
  member that is close to a no-op. Its value is re-seeding a *damaged* site from
  a local artifact so syncrepl need only carry the delta instead of a full sync
  across the WAN. The operator emits a warning event and records this in
  `status.message` when the target has external peers.

The reason is not a defect and not fixable by trying harder: `slapadd` restores
each entry with its **original CSN** — the property that lets a restored replica
resume delta-syncrepl instead of forcing a full refresh — so restored entries are
by construction *older* than any post-backup change that still exists elsewhere in
the mesh, and syncrepl resolves per entry in favour of the newest. Restoring one
member of a replicated set does not roll the set back; the set heals the member.
This is how replicated databases generally behave. To actually go back in time,
see the mesh-wide runbook below. Full reasoning: ADR-014, amendment 2026-08-24.

```yaml
apiVersion: ldap.chuck-chuck-chuck.net/v1alpha1
kind: SlapdRestore
metadata:
  name: rollback-2026-06-09
spec:
  databaseRef: my-database          # an existing SlapdDatabase in this namespace
  source:
    backupRef: nightly-2026-06-08   # a SlapdBackup, or:
    # s3:                           # a set's manifest.json, or a single object
    #   storage: { bucket: my-ldap-backups, region: eu-central-1, credentialsSecretName: my-s3-creds }
    #   key: prod/legacy/2026-06-08.ldif.gz
```

Its `Verified` condition says whether the source was checked:
`True`/`ManifestVerified` for a set, `False`/`SingleObject` for a single object,
which carries nothing to check against.

The SlapdCluster controller picks it up and drives the **same machine** as
`bootstrapFrom`: preflight (cluster stays up) → scale the cluster to 0 → offline
`slapadd` of the artifact into **every** pod (so all replicas come up identical,
no syncrepl refresh) → scale back up. Watch `status.phase`
(`Pending`→`Preflight`→`Restoring`→`Completed`, or `Failed`).

- It is the **same cluster-wide downtime** as a `bootstrapFrom` restore —
  `slapadd` is offline.
- Only **one restore runs per cluster at a time**; additional `SlapdRestore`s (or
  a `bootstrapFrom`) queue behind the active one.
- On `Failed` (a `slapadd` Job failed) the cluster is **held at 0 replicas** for
  inspection rather than scaling up a half-restored directory.

## Rolling back a replicated deployment

A point-in-time rollback of a cross-cluster deployment is a **mesh-wide**
operation, performed by hand. The operator deliberately does not orchestrate it:
driving other clusters would require a control plane, which is in tension with
this project's requirement that each site be autonomous. See the ADR-014
amendment for that reasoning; if it is ever built it gets its own ADR.

**The invariant that makes it work, and the only thing you must not get wrong:**

> No site that still holds post-backup data may be reachable by a site that has
> already been restored.

Break that and the surviving site replays its newer changes into the restored one
and undoes the rollback — quietly, because every CR still reports success. The
per-site cleaning is already handled for you (each restore wipes `/data` and
`/accesslog` on every RW pod); what the runbook has to guarantee is the *global
ordering*.

1. **Stop every site first.** Delete the `SlapdCluster` on every site, and its
   PVCs. `cn=config` is node-local and fully reconstructed by the operator from
   the CRs (ADR-002/ADR-004), so nothing of value is lost — the directory data
   comes from the artifact.
2. **Verify no slapd pod is running anywhere**, across all sites, before
   continuing. This is the step that enforces the invariant.
3. **Keep `<db>-credentials`.** That Secret carries the `replication-password`
   and deliberately has no owner reference, so it survives CR deletion. Every
   site replicates with it, so it must stay identical at every site
   ([`MULTI-SITE.md`](MULTI-SITE.md)); if you *do* delete it, re-create it with
   the same password everywhere before recreating the database. The restore
   itself does not read it: each pod's replication identity is converged from
   the Secret, not taken from the artifact. (`<name>-config-password` is owned
   and will simply be regenerated — that one is fine to lose.)
4. **Recreate `SlapdCluster` + `SlapdDatabase` with `bootstrapFrom`** pointing at
   the same artifact, on every site.
5. **Verify convergence**: `slctl inspect -n <ns> <cluster>` on each site, and
   check that `contextCSN` matches across sites.

For a large directory, loading the artifact locally at every site is usually
faster than restoring one site and letting the others take a full initial sync
across the WAN. Both end in the same state.

A note on confidence: the individual operations here (backup, `bootstrapFrom`,
per-site restore) are covered by e2e. The **mesh-wide sequencing is not** — it is
derived from the replication mechanics described above and from operational
practice. Treat step 2 as the checkpoint that matters.

## Testing locally

The e2e backup tests use **versitygw** (`ghcr.io/versity/versitygw`, Apache-2.0)
as a lean in-cluster S3 target — not MinIO. Deploy it and run the gated specs:

```bash
kubectl apply -n slaptain-testing -f tests/resources/versitygw.yaml
E2E_BACKUP=1 ./tests/e2e.sh all <kube-context>
# or, against an already-deployed cluster:
kubectl apply -n slaptain-testing -f tests/resources/versitygw.yaml
E2E_BACKUP=1 make e2e-run
```

`tests/resources/versitygw.yaml` is ephemeral (emptyDir) and pre-creates the
`slaptain-backups` bucket. Point `SlapdBackup.spec.storage` at
`http://versitygw:7480` with the `versitygw-creds` Secret.
