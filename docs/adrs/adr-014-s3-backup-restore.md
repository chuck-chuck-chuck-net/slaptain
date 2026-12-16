# ADR-014: S3 backup and restore

**Status:** Accepted (impl + e2e green on t3e 2026-06-09)
**Date:** 2026-06-08

## Decision as it stands (2026-12-14)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **A backup is a logical `slapcat` LDIF of one database's data DIT, gzipped to S3.** Never
  `cn=config`, which the CRs rebuild. `SlapdBackup` (on demand) and `SlapdScheduledBackup`
  (cron, `retention{maxCount,maxAge}`) share one `storage.s3` struct.
- **A backup is a set, not an object** (amendment 2026-12-14, accepted 2026-12-16):
  `<prefix>/<cluster>/<database>/<timestamp>/part-NNNN.ldif.gz`, each part a complete gzip
  stream of at most `partSize` (default 1Gi) uploaded in one request, and `manifest.json`
  written last (parts with size and sha256, entry count, LDIF bytes, source pod and
  `contextCSN`, the cluster's databases). A restore refuses a set without a manifest or with a
  damaged part; a single-object backup from before still restores, reported unverified.
- **Credentials have a source** (`credentialsSource`, amendment 2026-12-14): `secret` (default,
  today's static keys; covers any S3 store, OCI's customer secret keys included), `aws` (the AWS
  SDK default chain: IRSA, EKS Pod Identity), `huawei-cce-pod-identity` (a built-in provider
  for that endpoint's POST dialect). `credentialsSecretName` is required only for `secret`. The
  Jobs take a user-named ServiceAccount and extra pod labels and annotations. `addressing`
  (`path` default, `virtual`) and server-side encryption (`kms` with a key id) are fields.
  Requests carry checksums only where an operation requires them (the SDK's pre-2025
  behaviour); integrity is the manifest's sha256 per part.
- **The executor is a co-located Job** (required PodAffinity to the source pod, `podAffinity`
  escape hatch): `slapcat` in an init container to an `emptyDir`, upload by the operator
  image. Every Job is reaped (ADR-018).
- **A backup always takes a backup** and records its circumstances: `sourcePod`,
  `sourceContextCSN`, `SourceConverged` (mirrors the cluster's `ReplicationConverged`) and
  `SourceSuffixHealthy`. The trigger is the record's own absence; a late record says so; a
  terminal backup is not re-recorded.
- **Restore has two triggers and one machine:** `SlapdDatabase.spec.bootstrapFrom` (one-shot,
  exclusive with `seed`) and the imperative `SlapdRestore`, driven by the SlapdCluster
  controller. Preflight first with the cluster up (artifact reachable, decompresses, suffix
  entry restorable, no glue, and since 2026-12-14 the manifest and every checksum), run in a
  Job, never in the operator pod, so the operator needs no access to the bucket; then scale to 0, wipe and offline `slapadd` into every RW and RO
  pod, scale back up. The scale-to-0 is a deliberate cluster-wide interruption.
- **On a mesh member, `SlapdRestore` is a local re-seed, not a rollback:** peers replay newer
  changes. A replicated rollback is a mesh-wide human runbook (`docs/BACKUP.md`); the operator
  neither warns nor refuses.
- **No replication-password check** (2026-12-01, after ADR-027); `skipReplicationPasswordCheck`
  is a documented no-op until the next API version.
- **Rejected:** an `ldapsearch` dump; a backup sidecar; slapadd in the init container; PVC
  access mode as the exclusion; a CSN-dominance gate; stripping or bumping CSNs; online
  diff-apply; refusing restore with external peers.
- **Status:** implemented; e2e green (single site, standalone `SlapdRestore` rollback); the
  replicated single-site rollback is verified manually only.
- **Open:** opt-in `requireConverged` (designed, deferred); online `ldapadd` restore;
  VolumeSnapshot, PITR, GCS/Azure; keyless OCI (workload identity works only with OCI's native
  API on enhanced clusters: a second backend); cross-site restore orchestration (undecided). The 2026-12-14 amendment is
  accepted (2026-12-16); all six Decisions are built, e2e green on the slow tier; `aws` (EKS Pod Identity; IRSA backup only) and
  `huawei-cce-pod-identity` ran on their real platforms on 2026-12-15 (backup set, verified
  restore, prune); they stay tier 2 (ADR-039) until an e2e runs against each platform regularly.
- **Related:** ADR-002, ADR-004, ADR-008, ADR-011, ADR-012, ADR-013, ADR-018, ADR-025,
  ADR-026, ADR-027.

## Context

A slaptain consumer asked for a backup (and restore) capability targeting S3.
This is also a production-readiness item for the prod migration (see
`docs/MIGRATION-PLAN.md`): the legacy on-VM OpenLDAP it replaces is backed up
daily, and slaptain must not regress that guarantee.

Three facts shape the design.

### 1. What the legacy setup does today

The conventional legacy OpenLDAP backup is a scheduled cron job
Its LDAP path is, in effect:

```
slapcat | gzip > dump.ldif.gz   # then upload to an S3-compatible store
```

So the legacy setup takes a **logical `slapcat` LDIF**, gzips it, and ships it to an
S3-compatible store. It runs `slapcat` against the **live** slapd (no stop).
There is **no restore automation** — recovery is a manual `slapadd`.

The artifact format matters: if slaptain emits the *same* gzipped-slapcat-LDIF
to the *same* kind of store, legacy backups and slaptain backups become mutually
restorable. That directly de-risks the cutover.

### 2. slaptain's backup surface is small

Almost everything in a slaptain cluster is already declarative and
reconstructable by the operator from CRs:

- **`cn=config`** (schemas, ACLs, replication topology, overlays, TLS) is
  node-local (ADR-002) and rebuilt on every reconcile from `SlapdCluster`,
  `SlapdSchema`, and `SlapdDatabase` CRs (ADR-004). It does **not** need backing
  up.
- **N-way multi-master** (Phase 2) means every RW pod converges to the same
  DIT, so a backup taken from **any one pod** is representative.

That leaves exactly one irreplaceable artifact: the **data DIT** under each
`SlapdDatabase` suffix. Everything else comes back from the CRs.

### 3. The mechanical obstacle: getting `slapcat` to the data

`slapcat` reads the LMDB environment directly. Two slaptain facts collide with
that:

- The **runtime image is distroless** (`gcr.io/distroless/base-debian13`) — it
  ships `/usr/sbin/slapd` and nothing else. No `slapcat`, no shell.
- The **data PVC is `ReadWriteOnce`** and is held by the live slapd pod.

The slapd-init image (`debian:trixie-slim`) does carry the OpenLDAP tools,
including `slapcat`/`slapadd`. The PVC question is subtler than it first looks
(see "RWO is per-node, not per-pod" below).

## What this ADR decides

| Dimension | Decision |
|---|---|
| **Backup method** | Logical `slapcat -F /config -b <suffix>` → gzip → S3. Prod-parity artifact. |
| **Backup scope** | The data DIT only, per `SlapdDatabase`. Never `cn=config`. |
| **Executor** | A one-shot Kubernetes **Job** (slapd-init image) co-located with the target pod via *required* PodAffinity, mounting that pod's `config-` and `data-` PVCs. An init container produces the dump into an `emptyDir` staging volume; a second container (operator image) uploads to S3. |
| **Restore model** | `SlapdDatabase.spec.bootstrapFrom.backupRef` — populate a **newly created** database via offline `slapadd`, driven by a cluster-coordinated scale-to-0 → restore Job → scale-up state machine, then peers initial-sync. Costs a deliberate cluster-wide downtime (inherent to offline `slapadd`). One-shot, mutually exclusive with `seed`. A future online `ldapadd` mode covers the small-DB / no-downtime case. Never an in-place overwrite of a populated DB. |
| **API** | `SlapdBackup` (on-demand) + `SlapdScheduledBackup` (cron + retention) + a shared `storage.s3` struct + the `bootstrapFrom` field above. |

The decisions are grounded in two references: the conventional slapcat/gzip/S3 backup approach (method +
artifact format) and mariadb-operator's `PhysicalBackup` (executor mechanics).

## Backup method

### Chosen: logical `slapcat` LDIF

`slapcat` produces a complete, `slapadd`-restorable LDIF including operational
attributes (`entryUUID`, `entryCSN`, `structuralObjectClass`, …). It streams,
so it scales to the millions-of-entries prod target. It is what the legacy setup already
does, giving artifact parity.

`slapcat` on a live back-mdb database is **safe**: LMDB is multi-process MVCC,
`slapcat` opens a read transaction and sees a consistent point-in-time snapshot
without blocking slapd's writers. Prod relies on exactly this (`slapcat`,
no stop). The one nuance — the dump reflects the instant the read txn opened,
not a frozen whole-run snapshot — is the same semantics the legacy setup already accepts.

### Rejected: network `ldapsearch` dump

An operator that already speaks go-ldap could dump the subtree over the wire.
Rejected because:

- It cannot faithfully reproduce a `slapcat` LDIF (operational-attribute and
  ordering fidelity), so the artifact is **not** prod-compatible and not a
  clean `slapadd` source.
- It is slow and memory-heavy at millions of entries — precisely where the prod
  target lives.

### Rejected (deferred): physical file copy / VolumeSnapshot

A raw copy of the LMDB files, or a CSI VolumeSnapshot of the data PVC, would be
fast and complete. Deferred because:

- Snapshots live in the storage backend, not S3 — reaching S3 needs a mover
  (Velero/VolSync). That is a *different feature* from the "to S3" request and
  carries a CSI-capability dependency.
- A raw LMDB copy is not portable across slapd versions/page sizes and is not
  the prod artifact.

VolumeSnapshot remains a sensible **opt-in alternative method** later (it is
exactly how mariadb-operator structures the choice), but it is not the baseline.

## Executor

The backup must run `slapcat` with filesystem access to the target pod's
`/config` and `/data`. We create a one-shot **Job** to do it.

### RWO is per-node, not per-pod

`ReadWriteOnce` binds a volume to a single **node**; multiple pods on that node
may co-mount it. The single-pod restriction is the separate, opt-in
`ReadWriteOncePod` mode, which slaptain does not use. So a backup Job that
lands on the **same node** as the target slapd pod can mount its `data-` and
`config-` PVCs while slapd holds them. This removes the main objection to a
Job-based executor.

### Chosen: co-located one-shot Job (mariadb-operator pattern)

mariadb-operator's `PhysicalBackup` does exactly this, and the pattern is
battle-tested. We copy it:

- **Co-location** via `PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution`,
  `topologyKey: kubernetes.io/hostname`, matching the target pod's
  `app.kubernetes.io/instance` and `statefulset.kubernetes.io/pod-name` labels
  (both already present on slaptain pods; the latter is set automatically by the
  StatefulSet controller). `Required` (not `nodeName`) so the Job follows the
  pod if it reschedules. mariadb-operator's own comment on this term reads
  *"Required for ReadWriteOnce storage"* — our exact case.
- **Escape hatch**: a `podAffinity *bool` (default `true`) on the backup spec,
  mirroring mariadb-operator, for operators who would rather not co-schedule.
- **Two-step Job**: an **init container** (slapd-init image) runs
  `slapcat -F /config -b <suffix>`, gzips, and writes to an `emptyDir`
  **staging** volume; the **main container** (operator image) uploads the
  staged file to S3 and the Job exits. Staging defaults to `emptyDir` (on the
  node); it is cleaned up with the Job.
- **Target pod**: pod-0 by default (deterministic, matches the seed target of
  ADR-012). Backing up any ready RW pod is equally valid under multi-master;
  selecting a healthy pod when pod-0 is down is a future refinement, not MVP.
- **Mounts**: `config-<c>-<i>` and `data-<c>-<i>`, RW (matching the precedent —
  `slapcat` is read-only at the data level but LMDB registers a reader slot in
  the lock file, so a read-only filesystem mount is avoided).

**Extended by ADR-018.** The PVC analysis above covers *mount concurrency* and
is correct: a co-located Job may co-mount RWO volumes that slapd holds. It does
not cover *PVC lifecycle*. A pod object that names a PVC blocks that PVC's
deletion for as long as the object exists — finished pods included — so every
co-located Job is also a lease on PVC lifecycle. ADR-018 records the mechanism
and the reaping rules that follow.

### Rejected: backup sidecar in every slapd pod

A permanent sidecar sharing `/data` would avoid co-location entirely. Rejected
for MVP: an always-on idle container per pod is ongoing overhead, and triggering
it from the operator without `pods/exec` needs an awkward signalling channel.
(This mirrors the reasoning in ADR-013 against management sidecars.) It stays a
fallback if the cluster forbids co-scheduling Jobs onto data nodes.

### Rejected: backup inline in the reconcile loop

Backups are long-running and must not block reconciliation. All three reference
operators run backups as Jobs/Pods, not inline. We follow suit.

### Note: first Job usage in the operator

Today the operator only creates StatefulSets, Services, and Secrets. This is the
first time it creates `batch/v1` Jobs, which requires new RBAC
(`jobs: create/get/list/watch/delete`).

## Restore

Restore is modelled as a **bootstrap source**, never a mutation of a running
database — the CNPG pattern. A new `SlapdDatabase` carries
`spec.bootstrapFrom.backupRef` (a `SlapdBackup` name) or a direct S3 path.

### The OpenLDAP constraint that drives everything

`slapadd` is the matching restore tool for a `slapcat` dump, and it is
**offline-only**: it opens the LMDB environment exclusively, so it must run with
slapd **stopped**. Running it against a live slapd risks corruption. There is no
"online slapadd". This single fact rules out doing the restore inside a live pod
and dictates the whole mechanism below.

### Chosen: offline `slapadd` via a cluster-coordinated scale-to-0 state machine

The cluster is a StatefulSet owned by the SlapdCluster controller, which
SSA-patches `replicas` from `spec.replicas` every reconcile. So restore cannot
be a side actor poking the STS — the controller would immediately revert any
scale change, and the two would fight forever. Instead, **restore is a
first-class cluster phase**: while `status.phase == Restoring`, the SlapdCluster
controller's desired replica count *is* 0.

The sequence reuses the existing empty-DB creation so `slapadd` has its config
target (DB definition + data dir) with no new `cn=config` logic anywhere:

```
Pending      wait until the empty data DB is defined in cn=config
             (the normal SlapdDatabase controller flow does this)
ScalingDown  STS.replicas := 0; wait until pods are gone and the PVC is released
Restoring    node-pinned Job mounting config-/data- of pod-0:
             download LDIF from S3 → wipe target DB files → slapadd → exit;
             operator watches the Job to completion
ScalingUp    on success: status.restoreApplied=true; phase clears;
             STS.replicas := originalReplicas
Completed    peers come up empty → initial syncrepl refresh from pod-0
```

**Downtime is inherent, deliberate, and documented — not gated on "no users".**
`slapadd` is offline-only, so any `slapadd`-based restore *necessarily* means a
slapd downtime. Because the restore takes the whole StatefulSet to 0, it is a
**cluster-wide service interruption** — it affects every database in the cluster
and any LDAP clients, not just the database being restored. We treat this as a
deliberate operation a human chooses and that we document: it is the same
interruption as today's manual `slapcat`/`slapadd` recovery, with less
visibility and more surprise factor, which the docs must offset. It is **not** a
precondition that the cluster be idle or clientless. (For the small-DB /
no-downtime case, see the online `ldapadd` mode below.)

**The real correctness constraint is about the *database*, not the cluster.**
Why peers do "the right thing": pod-0 comes up with the restored DIT and its
restored `contextCSN`; the peers' copies of *that database* come up **empty**,
see pod-0's `contextCSN` greater than their own (absent), and pull a full
initial refresh. This is the normal cold-start path — distinct from the
post-dataloss *re-refresh* of an already-initialized peer that triggers
ITS#9580. It is correct **only because the peers' copy of the restored database
is empty**. `bootstrapFrom` therefore populates a **newly created** database
only — the cluster may already hold other, populated databases and serve clients
— and is **one-shot** (the same lifecycle discipline as the seed, ADR-012) and
**mutually exclusive with `seed`** (a restore replaces seeding). Overwriting a
database that already holds data on the peers is the deferred in-place-restore
case below, which would additionally have to wipe every peer's copy to avoid a
divergent multi-master re-sync.

Robustness properties that keep the machine from getting stuck:

- **Persist `originalReplicas` + phase *before* scaling down**, so a crashed
  operator resumes from status instead of scaling up into the wrong count.
- **Every transition gates on observed state and is re-entrant.**
- **Idempotent Job**: wipe-then-`slapadd`, so a retried Job is clean (a
  half-loaded DB would otherwise fail `slapadd` on duplicate DNs).
  `restoreApplied` flips only on verified success.
- **Failure policy**: on Job failure, set `RestoreFailed` and leave the STS at
  0 with a loud status. The operation is already a deliberate interruption, so
  halting visibly for human inspection beats scaling up a half-restored DIT into
  a multi-master mesh.
- **Optional**: gate the pre-restore scale at `replicas=1` so peers never come
  up until after restore (cleanest sync); restore all `bootstrapFrom` databases
  in one cluster in a **single** scale-down window, not one bounce per DB.

### Rejected: enforce slapadd-vs-slapd exclusion via the PVC access mode

The tempting shortcut is to create the restore Job and let Kubernetes serialize
it against slapd through volume mounting. It does not work: `ReadWriteOnce`
binds to a *node*, not a *pod*, and explicitly permits same-node co-mount — the
exact property the backup Job relies on. So an RWO restore Job could mount
`data-` *while slapd holds it* and `slapadd` into a live env. `ReadWriteOncePod`
would enforce single-pod, but it breaks the backup co-mount, is a breaking
change to existing PVCs, and still wouldn't stop the controller-ownership fight.
The exclusion belongs in the operator's sequencing, not the volume layer.

### Rejected: offline `slapadd` in the init container

An earlier draft put `slapadd` in pod-0's init container, before slapd starts.
It fails on ordering: the init container only builds `cn=config`
**infrastructure**; the data DB definition is created **live by the
SlapdDatabase controller after slapd is up**. At init time the DB is not defined
in `slapd.d`, so `slapadd -b <suffix>` has no target. Pre-defining it in the
init container would duplicate the controller's cn=config logic into bash and
violate "the operator owns `cn=config`" (ADR-002/003).

### Future complementary mode: online `ldapadd` restore (no downtime)

The two restore methods are complementary, not competing, because they trade off
along the axis that matters: **downtime vs. scale.**

- **Offline `slapadd` (scale-to-0)** — the MVP. Fast and complete at the
  millions-of-entries scale, prod-artifact-compatible, but costs a cluster-wide
  interruption.
- **Online `ldapadd`** — loads the backup over the network into a live cluster,
  entries flowing through the accesslog like the seed path (ADR-012,
  BOOTSTRAP.md). **Zero downtime**, but slow and memory-heavy on large DITs.

The online mode is the right tool for a **small** database, or whenever a
cluster-wide interruption is unacceptable — e.g. adding a modest new database to
a busy cluster. It is deferred (the offline mode covers the load-bearing
migration/DR cases first), but explicitly *not rejected*. When added it would
surface as a mode selector on `bootstrapFrom` (e.g. `mode: offline|online`),
reusing the seed controller's live-`ldapadd` machinery for the online path.

### Rejected (deferred): in-place `SlapdRestore` CRD

A standalone CRD that overwrites a running database's DIT (the
mariadb-operator/Medusa model) is more flexible but destructive against live
data and needs careful guarding. Out of MVP scope; revisit if a real
"roll back this live cluster" need appears.

## API shape

At ADR altitude (full Go types live in `operator/api/v1alpha1/`):

```
SlapdBackup (sb)                       # on-demand; immutable once Completed
  spec.databaseRef.name
  spec.storage.s3 { bucket, prefix, endpoint, region,
                    accessKeyIdSecretKeyRef{name,key},
                    secretAccessKeySecretKeyRef{name,key}, insecureTLS }
  spec.compression: gzip               # only value in MVP
  spec.podAffinity: true               # co-location escape hatch
  status: phase | startedAt | completedAt | path | sizeBytes | error

SlapdScheduledBackup (ssb)             # emits SlapdBackup objects
  spec.databaseRef.name
  spec.schedule: "0 2 * * *"
  spec.suspend / spec.immediate
  spec.storage.s3 { ... }              # same shared struct
  spec.retention { maxCount, maxAge }  # keep-N and/or keep-duration
  status: lastScheduleTime | nextScheduleTime | lastBackupRef

SlapdDatabase.spec.bootstrapFrom       # restore = create-from-backup
  backupRef.name                       # a SlapdBackup, or:
  s3 { ... path ... }                  # direct S3 source
```

The `storage.s3` struct is shared across backup, scheduled backup, and
`bootstrapFrom`. Credentials are always Secret references, never inline — the
universal pattern across CNPG/mariadb/Medusa and consistent with slaptain's
existing Secret conventions.

## Non-goals (MVP)

Deferred to later phases, each a candidate for its own follow-up:

- **PITR.** OpenLDAP has no WAL/binlog stream. The accesslog could approximate
  time-targeted recovery later, but it is out of scope now.
- **VolumeSnapshot / physical method** (see above).
- **GCS / Azure Blob providers.** S3 and S3-compatible (MinIO) only.
- **IRSA / workload-identity credentials.** Static key-based creds only; an
  `inheritFromIAMRole`-style flag is a natural later addition.
- **Online `ldapadd` restore mode** — the no-downtime path for small DBs;
  deferred but explicitly planned (see "Future complementary mode" above), not
  rejected.
- **In-place `SlapdRestore` CRD** (overwrite a populated DB) — see above.
- **`cn=config` backup** — reconstructed from CRs by design.

## Consequences

### Required implementation work

- **CRD types** (`operator/api/v1alpha1/`): `SlapdBackup`,
  `SlapdScheduledBackup`, the shared `S3StorageSpec`, and the `bootstrapFrom`
  field on `SlapdDatabaseSpec`. Regenerate deepcopy + CRD YAML and sync to
  `charts/operator/crds/` (`make operator-generate operator-manifests`).
- **Controllers**: a `SlapdBackup` controller (build + create the Job, observe
  it, surface status) and a `SlapdScheduledBackup` controller (cron evaluation,
  emit `SlapdBackup` objects, enforce retention by deleting old objects/objects'
  S3 artifacts).
- **Job builder**: the co-located two-container Job (PodAffinity, staging
  emptyDir, slapcat init container, operator-image uploader).
- **S3 client**: add a Go S3 client (`aws-sdk-go-v2`, not minio-go) and a backup/restore
  subcommand to the operator/`slctl` binary that runs in the uploader container.
- **Restore state machine**: a `Restoring` phase on `SlapdCluster` that the
  cluster controller honors (desired `replicas := 0` while restoring), plus the
  scale-down → restore-Job → scale-up sequencing with persisted
  `originalReplicas`. The restore Job (slapd-init image, node-pinned to pod-0's
  PVCs) downloads from S3, wipes the target DB files, runs `slapadd`, and exits.
  One-shot completion tracked in `SlapdDatabase.status.restoreApplied`. Admission
  guard: `bootstrapFrom` and `seed` are mutually exclusive.
- **RBAC**: grant the operator `batch/v1` `jobs` verbs
  (`create/get/list/watch/delete`) — new for the operator. (Scaling the STS
  needs no new RBAC; the operator already patches StatefulSets.)
- **e2e**: a backup→object-store→restore-into-fresh-cluster round-trip test,
  ideally asserting artifact compatibility with a prod-style `slapcat` dump.
- **Docs**: a backup/restore section (likely `docs/BACKUP.md`), CLAUDE.md
  updates (new CRDs, new Job usage, new RBAC), and a `slctl` backup/restore
  helper if warranted.

### Behavioural notes for users

- A backup Job schedules onto the **same node** as the target slapd pod; on a
  cordoned/full node it may stay Pending until co-location is possible (tunable
  via `podAffinity: false`, at the cost of needing a node that can mount the
  PVC).
- Restore populates a **newly created** database; it never overwrites a
  populated one. It runs as a cluster-coordinated **scale-to-0 → restore →
  scale-up** cycle, which is a **deliberate, cluster-wide service interruption**
  (inherent to `slapadd` being offline-only) — documented and human-initiated,
  the same downtime as today's manual recovery. It does **not** require the
  cluster to be idle. `bootstrapFrom` and `seed` cannot both be set on a
  `SlapdDatabase`.
- Backups capture the data DIT only. Schema, ACLs, and topology are restored by
  re-applying the corresponding CRs, not from the backup.

## Related

- ADR-002 — `cn=config` is node-local and operator-managed (why we don't back it
  up).
- ADR-004 — multi-resource CRD architecture (where `SlapdBackup` /
  `SlapdScheduledBackup` fit, and why schema/ACL/topology are CR-reconstructable).
- ADR-012 — seed is one-shot; the `bootstrapFrom` restore reuses the same
  one-shot lifecycle discipline and pod-0 target.
- ADR-013 — persistent storage is required (a precondition for any
  backup/restore story) and the precedent for declining a permanent sidecar.
- `docs/MIGRATION-PLAN.md` — backup parity with legacy prod is a migration
  readiness item.

## Revision history

- **2026-06-08 (same-day, pre-acceptance):** reworked the restore decision.
  The initial draft proposed offline `slapadd` in pod-0's **init container**;
  that fails because the data DB is not defined in `cn=config` at init time (the
  SlapdDatabase controller defines it live, after slapd starts). The corrected
  decision drives offline `slapadd` from a **cluster-coordinated scale-to-0
  state machine** so slapd is genuinely stopped and the controllers don't fight
  over `replicas`. The discarded init-container approach and the rejected
  PVC-access-mode shortcut are retained above as rejected options.

## Amendment (2026-06-09): in-place restore (`SlapdRestore`) + slapadd-all-pods machine

**Status:** Accepted. Reverses the MVP's "in-place restore — deferred/rejected"
decision and reworks the restore data path. The original sections above are
preserved for history; this amendment supersedes two specific points, called out
inline below.

### Context

The MVP shipped `bootstrapFrom` (restore into a *fresh* database) and deferred
in-place restore (rollback into a *populated* cluster — "someone broke a database,
roll back to yesterday"). Reviewing it on a live cluster surfaced three things:

1. **delete+recreate is a footgun at N≥2.** Deleting a `SlapdDatabase` and
   recreating it with `bootstrapFrom` *appears* to roll back — and does on a
   single replica, because the restore Job wipes pod-0's data before `slapadd`.
   But on a multi-replica cluster the Job only touches pod-0; peers keep the old
   data, and on scale-up multi-master syncrepl resurrects it / diverges. That is
   the exact reason in-place was deferred, and it is the dangerous kind of
   "works in test (N=1), corrupts in prod (N>1)."
2. **Destroy-last.** A restore must not wipe data before it is confident the
   restore can succeed; finding out the backup is unreachable/corrupt *after*
   wiping is unacceptable.
3. **Relying on syncrepl to repopulate peers is the wrong data path.** The
   original "slapadd pod-0, let peers initial-sync" approach transfers the whole
   dataset N−1 times over a per-entry online refresh (slow at millions of
   entries) and — critically — drives peers through the syncrepl **refresh**
   path, which is exactly what triggers upstream **ITS#9580** (refresh fills the
   accesslog with out-of-order CSNs). Restore should not depend on the buggiest
   path in the stack.

### Decisions

**1. Add a `SlapdRestore` CRD for explicit in-place restore.** A restore is an
event/command, not desired state, so it is its own object rather than a field on
`SlapdDatabase` (a spec field for a one-shot imperative action forces clunky
trigger-token patterns, and mutating the DB CR to roll it back is the opposite of
the intent). Precedent: mariadb-operator `Restore`, Medusa `MedusaRestoreJob`.

```
SlapdRestore (sr)                     # imperative, immutable once terminal
  spec.databaseRef                    # an existing (possibly populated) SlapdDatabase
  spec.source.backupRef               # a SlapdBackup, or:
  spec.source.s3 { storage, key }     # a direct object (e.g. a legacy slapcat dump)
  status: phase (Pending|Preflight|Restoring|Completed|Failed) | startedAt | completedAt | message
```

Non-destructive to the CR (metadata preserved), auditable (one object per
restore), guardable (refuse a second concurrent restore). Per the
cluster-owns-the-StatefulSet decision (Architecture A above), the **SlapdCluster
controller** watches `SlapdRestore` — like it already watches `SlapdDatabase` —
and drives the machine; the `SlapdRestore` is just the request.

**2. Rework the restore machine to `slapadd` into *every* pod** (supersedes the
"slapadd pod-0 + peers initial-sync" step of the original Restore section). All
RW *and* RO pods load the same artifact directly and offline, then come up
already-converged — replication moves no bulk data.

- **Efficient:** parallel offline LMDB bulk loads from a local artifact + N cheap
  S3 downloads, instead of N−1 full online syncrepl refreshes.
- **Robust:** no pod takes the syncrepl refresh path, so the restore cannot
  trigger ITS#9580. (See the ITS#9580 write-up; restore deliberately bypasses
  refresh.)
- **Correct:** `slapadd` preserves `entryCSN`/`contextCSN` from the slapcat LDIF,
  so loading the *same* artifact into every pod yields an identical starting
  state → multi-master sees no diffs → instant convergence. Requires `serverID`
  hygiene (ADR-011) so loaded source-CSNs and the restore cluster's new writes
  don't collide.

**3. Preflight before any destruction; peers as the safety net** (this is the
"destroy-last" guarantee).

```
Preflight (cluster still UP — nothing wiped, no downtime):
  download artifact + validate (S3 reachable, creds OK, object present, gunzip
  clean, non-empty LDIF whose first DN == target suffix; optional trial slapadd
  into a scratch dir). Fail here → abort with neither downtime nor data loss.
  Replication-password check: the backup Job stamps the {SSHA} of the source's
  cn=replication userPassword onto the object's `replication-pw-hash` metadata
  (a targeted `slapcat -a '(cn=replication)'`, not a body scan). When the target
  DB replicates, preflight SSHA-verifies the cluster's replication-password
  against that metadata. Default-deny: a mismatch OR a non-{SSHA} scheme fails —
  the restored DB keeps the backup's password (we never rewrite it; that would
  be a hidden rotation), so the target's credentials Secret must carry the
  source's replication-password. A foreign/legacy dump has no such metadata and
  is not checked. `spec.bootstrapFrom.skipReplicationPasswordCheck: true` bypasses
  the check for a deliberate mismatch or unverifiable scheme — the operator logs
  the bypass and the user owns repairing cn=replication if syncrepl then fails.
ScaleDown:  STS (+ RO STS) → 0; wait for pods gone / PVCs released.
Restore:    pod-0 first — wipe the target DB's data dir, then slapadd; confirm.
            Then, in parallel, every other RW + RO pod: wipe target DB dir +
            slapadd the same artifact. The per-pod wipe is the step immediately
            before that pod's own load — never "wipe all, then start loading."
ScaleUp:    STS → original counts. Cluster is already converged.
Abort/fallback:
  - preflight failure: no scale-down, no data touched.
  - pod-0 load failure (despite preflight): peers still hold the old data →
    scale back up on it and mark Failed; no total loss.
  - a peer's direct load failure: that pod alone falls back to syncrepl refresh
    on scale-up (the only residual, single-pod ITS#9580 exposure), or the
    machine aborts and retries.
```

The wipe is scoped to the *target database's* `/data/<dir>` on each pod, so other
databases on the cluster are untouched.

### Consequences

- **`bootstrapFrom` becomes peer-state-agnostic** (free, from decision 2): every
  pod gets a direct load, so a `bootstrapFrom` restore is correct whether the
  cluster is fresh *or* a delete-and-recreated rollback. The N≥2 footgun is gone;
  delete+recreate "is gonna be fine."
- Two triggers, one machine: `SlapdDatabase.spec.bootstrapFrom` (create-time,
  declarative) and `SlapdRestore` (imperative, on a live DB) both feed the same
  preflight → slapadd-all-pods machine.
- Restore is deterministic and observable (discrete per-pod Jobs with clear
  success/failure) rather than waiting on opaque syncrepl convergence.
- New RBAC: `SlapdRestore` + status. The machine still creates only `batch/v1`
  Jobs.
- Supersedes: the original "Restore → Chosen" step "(slapadd pod-0) … peers
  perform their normal initial syncrepl refresh from pod-0"; and the original
  "Rejected (deferred): in-place `SlapdRestore` CRD".
- Still out of scope: PITR, online `ldapadd` mode, GCS/Azure, IRSA.

### Implementation order

1. Rework the machine to preflight + slapadd-all-pods (this alone makes
   `bootstrapFrom` safe at N≥2 and is the foundation).
2. Add the `SlapdRestore` CRD + controller wiring on top (same machine).
3. e2e on a multi-replica cluster: rollback via `SlapdRestore`, and
   delete+recreate `bootstrapFrom`, both asserting no divergence and no refresh.

## Amendment (2026-08-24): restore semantics under cross-cluster replication; rollback is mesh-wide

**Status:** Accepted. Does not reverse the 2026-06-09 amendment — the machine it
built is unchanged and still correct. What changes is what `SlapdRestore` is
allowed to *promise*, and the addition of a mesh-wide rollback procedure that
the operator does not (and for now will not) orchestrate.

### Context

The 2026-06-09 amendment made in-place restore safe at N≥2 *within one cluster*
by loading every pod directly instead of letting syncrepl repopulate peers, and
a later fix (`fix(restore): wipe the accesslog LMDB on restore under
replication`) removed the local accesslog as a source of stale deltas. Both hold.

A multi-site e2e run then failed the accesslog-replay spec: an in-place restore
reported `Completed`, and the restored entry never appeared. The investigation
produced this chain:

1. The artifact was correct — the entry was present in the backup LDIF.
2. The restore loaded it — after `slapadd` the entry existed on the pods.
3. Every local pod then recorded a *delete* of it, staggered in StatefulSet
   scale-up order (~1.5–2 s apart), i.e. as each pod rejoined the mesh.
4. The remote sites still held the original `add` and `delete` in *their*
   accesslogs, which no local wipe ever touched.
5. The restored entry carried its original `entryCSN` from the artifact, some
   seconds *older* than the peers' delete.

**The mechanism, stated generally:** offline `slapadd` replays *historical* CSNs
— that is precisely the property that makes a restored replica able to resume
delta-syncrepl rather than force a full refresh. The restored `contextCSN` is
therefore the backup's high-water mark, so peers ship every delta recorded since,
and per-entry resolution takes the newest CSN. A restored entry is by
construction older than any post-backup change that survives anywhere else in the
mesh. **A single-site restore cannot win that comparison, ever.** This is not a
race, a missed wipe, or a bug in the restore machine; it is the data model.

It also cuts both ways: an entry *deleted* after the backup fails to come back
(demonstrated), and an entry *added* after the backup is not removed (same
mechanism; not separately demonstrated).

This was invisible until now because a single-site deployment has no peers
holding post-backup deltas — which is also why the earlier single-site runs of
this spec were green.

### The three recovery operations

Conflating these is what produced the wrong expectation. They are distinct, and
only the third is a rollback:

| Operation | Tool | Semantics |
|---|---|---|
| Replace one pod / node | delete pod + its PVCs; syncrepl refills (ADR-012 case 2) | Local loss, healed from peers. `bootstrapFrom` is the *wrong* tool: it seeds stale data the mesh then heals anyway. |
| Seed a site or database | `SlapdDatabase.spec.bootstrapFrom` | Loads an artifact into a *fresh* database. On a cluster with live peers it converges to the **mesh's** state — a fast seed that avoids a large initial sync, not a rollback. |
| Roll back in time | mesh-wide destroy, then `bootstrapFrom` everywhere | The only true rollback. Works because no survivor is left holding a newer delta. |

### Decisions

1. **`SlapdRestore` is retained, with its promise restated per topology.** On a
   cluster with no external peers it is a point-in-time rollback (verified green
   on a standalone cluster — `replicas: 1`, replication disabled — 2026-08-24).
   On a mesh member it is a **local re-seed**: the data is loaded locally and
   peers then replay their newer changes as each pod rejoins, so the cluster
   converges back to the mesh's current state. On a *healthy* mesh member that is
   close to a no-op; its value is re-seeding a damaged site from a local artifact
   so syncrepl need only carry the delta, instead of paying a full WAN sync.
2. **Neither refuse nor warn — document.** An earlier draft of this amendment
   had the operator emit a warning when the target cluster has
   `spec.replication.externalPeers`. Dropped. The mesh-member behaviour is the
   *defined contract* — a local re-seed that the mesh then repairs — not a
   degraded outcome, and warning on correct usage is noise that teaches people to
   ignore warnings. Restoring a replica in Postgres, Galera or MongoDB raises no
   warning that it will subsequently follow the cluster, for exactly this reason.
   The distinction is carried by `docs/BACKUP.md`, which is where someone
   reaching for a rollback is looking. Refusing was rejected separately (below).
3. **Rollback of a replicated deployment is a mesh-wide operation, performed by
   a human runbook.** Quiesce or destroy *every* site first, then `bootstrapFrom`
   the same artifact. The sequencing is the load-bearing part: no site may still
   be serving post-backup data while another returns with restored data, or the
   survivor re-propagates its deltas into it. The per-site wipes are already
   handled (the restore Job clears `/data` and `/accesslog` on every RW pod), so
   what the runbook must guarantee is the *global* ordering, not the local
   cleaning. Documented in `docs/BACKUP.md`.
4. **Cross-site orchestration is explicitly not decided here.** See below.

### Options considered

**Online diff-apply (`ldapadd`).** Compute the difference between the live DIT
and the artifact and apply it as ordinary LDAP writes, which carry *fresh* CSNs
and therefore win. Rejected: guaranteeing the consistency of that diff is a large
burden of its own, and it is not what a competent human operator would do. This
operator's job is to automate the sane manual procedure, not to invent a new one.

**Restore one site, force the other sites to re-initialise.** Rejected: it makes
the restored site a single point of failure during recovery, extends downtime by
a full resync per site, and exercises rarely-used paths at precisely the moment
one can least afford to discover defects in them.

**Strip or bump CSNs before `slapadd`.** Rejected, and more firmly than first
proposed. CSN stability is a *feature* of a `slapcat`/`slapadd` restore: with
`entryUUID` and `entryCSN` preserved, a restored replica resumes delta-syncrepl
instead of forcing a full refresh. Moreover the value that actually decides
whether a peer's delta is applied is `contextCSN`, so stripping `entryCSN` would
not even fix the symptom; bumping `contextCSN` past the mesh maximum would make
the restored site silently *ignore* every peer change below it. That is not half
a rollback, it is a rollback plus silent divergence.

**Refuse in-place restore when `externalPeers` is configured.** Rejected. It
would remove the feature from the topology this project exists to serve, and the
behaviour it guards against is unremarkable for a replicated database: restoring
one member of a replicated set does not roll the set back — the set heals the
member. Postgres streaming replication, Galera SST/IST, MongoDB replica-set
initial sync and Cassandra repair all behave this way, and all document the
whole-cluster rollback as a separate fenced procedure. The defect was in our
documentation promising otherwise, not in the behaviour.

**Remove or park `SlapdRestore` entirely.** Considered seriously, and rejected on
two grounds: it is verified working on a standalone cluster, and as an
open-source project most users will not have a multi-cluster deployment at all,
so the feature serves the majority case even though it does not serve this
project's own primary one.

### Not decided: hub-and-spoke orchestration

Automating operation 3 means one actor driving *other* clusters: quiescing them,
running restores there, and sequencing the result. Today the operator reaches
across clusters only to **read** — discovering peer pod addresses through a
remote kubeconfig (ADR-007 amendment, ADR-016). Driving another site is
categorically different: it introduces a control plane, and with it hub failure,
partition behaviour, and arbitration.

That is in direct tension with this project's second architectural requirement,
that each site be autonomous. It is therefore a fundamentals question and gets
its own ADR if it is ever pursued — not a paragraph here. Until then, the
mesh-wide rollback runbook is human-operated, which is a legitimate answer and
is how comparable systems document the same operation.

### Consequences

- `docs/BACKUP.md` is restructured around the three operations above, including
  the rollback runbook and its sequencing requirement. The section presenting
  in-place restore as a rollback is replaced.
- No operator code change follows from this amendment (decision 2): the
  behaviour is already correct, only its documented meaning changes.
- The accesslog-replay e2e spec asserts rollback semantics, which are no longer
  promised on a mesh member, so on the shared multi-site fixture it fails
  deterministically. Relocating it onto its own cluster with no external peers —
  where it correctly guards the accesslog wipe, and where it would also stop
  being the most destructive spec on the shared fixture — is **deferred to the
  backlog**, blocked on an e2e framework refactor: today the suite's primary
  fixture is provisioned by external shell scripting, and each spec needing a
  different topology hand-rolls its own cluster. See `docs/BACKLOG.md`.
- Verified status, to be kept honest as it changes: rollback via `SlapdRestore`
  is green on a standalone cluster (`replicas: 1`, replication disabled,
  2026-08-24, automated). The replicated *single-site* path (N≥2, no external
  peers) — the topology where the accesslog wipe actually matters — was verified
  manually and is not under automated coverage; it is a backlog item pending the
  e2e framework refactor.
- `docs/BACKLOG.md` carries hub-and-spoke cross-site orchestration as an
  explicitly undecided item.

### Related

- ADR-012 — seed is one-shot; case 2 is operation 1 in the table above.
- ADR-007 (amendment) / ADR-016 — the operator's existing *read-only* reach into
  remote clusters, and the baseline that hub-and-spoke would change.
- ADR-018 — co-located Job PVC leases; the lease bug was silently blocking
  operation 1.

## Amendment (2026-09-12): a backup records its circumstances

**Status:** Accepted. Adds status surface and documentation; changes no backup
behaviour. A backup still always takes a backup.

### Context

A multi-site e2e run failed the accesslog-replay spec again, with a new cause.
The spec adds a marker entry through the cluster Service, backs the database up,
deletes the marker, restores, and expects the marker back. This time the marker
was never in the artifact at all.

The chain, fully demonstrated:

1. The write was ACKed — through the ClusterIP Service, which routed it to
   `slapd-2`.
2. Seconds later the backup ran. A `SlapdBackup` always `slapcat`s **pod-0**
   (the Job co-locates with pod-0 to mount its RWO PVCs).
3. The cluster was freshly created, and pod-0's syncrepl consumer sessions were
   still inside their boot retry window, so pod-0 had not yet pulled the write.
4. `slapcat` dumped pod-0 faithfully: no marker.
5. The restore then restored that artifact faithfully: still no marker, and the
   spec failed on a premise it had never actually established.

None of steps 2–5 is a defect. Backing up one replica of a replicating set means
the artifact is that replica's view at that moment, and under multi-master a
write ACKed elsewhere need not have arrived yet. This ADR already said as much —
"a backup taken from **any one pod** is representative" — which is true of a
converged cluster and quietly false of a lagging one.

**The defect is that this was silent.** A completed `SlapdBackup` recorded the
object key and its size and nothing about where the bytes came from or what
state that source was in. Months later, during a restore, there is no way to ask.

### Decisions

1. **A backup always takes a backup.** No freshness gate, no refusal, by default
   and forever-default. A backup that declines to run is a backup you do not
   have, and "the cluster looked unhealthy" is the moment you most want an
   artifact. This is the load-bearing decision; everything below is bookkeeping
   around it.

2. **A backup records its circumstances, unconditionally.** New on
   `SlapdBackup.status`, written when the backup Job is created:

   | Field | Meaning |
   |---|---|
   | `sourcePod` | The pod the artifact was read from (today always `<cluster>-0`). |
   | `sourceContextCSN` | That pod's `contextCSN` vector for the database's suffix — the artifact's position in the replication timeline. |
   | condition `SourceConverged` | Whether the cluster reported its replicas converged at backup time. |

   This is honesty, not policy. Nothing here can delay, refuse or fail a backup:
   a failed CSN read logs and leaves the field unset, and the backup proceeds.

   The `slapcat` artifact **already embeds** the same vector (`contextCSN` is an
   operational attribute of the suffix entry and is dumped with it). Status is
   the *queryable* copy — visible in `kubectl get slapdbackup -o yaml` without
   fetching and decompressing a multi-gigabyte object from S3, and visible even
   after the object is aged out by retention.

3. **`SourceConverged` consumes the cluster's verdict; it does not compute one.**
   The SlapdCluster controller already judges local convergence on its CSN
   monitoring tick and publishes it as the `ReplicationConverged` condition
   (ADR-008). The backup controller mirrors that condition and carries its
   message and timestamp. Regular operations judge health; a backup consumes the
   signal. A second, backup-local notion of "converged" would be a second
   authority that can disagree with the first, and disagreeing authorities on
   replication health is precisely what ADR-003 exists to avoid elsewhere.

   Three shapes, all recorded:

   - cluster has the condition → mirror it (`ClusterConverged` /
     `ClusterDiverged` / `ConvergenceUnknown`);
   - cluster is not a replication participant (replication disabled, or a single
     replica with no external peers) → `True` / `NotReplicated`. Chosen over
     `Unknown`: there is nothing to be current *with*, so the source is by
     construction the whole truth, and an `Unknown` here would train readers to
     ignore the field on the majority of deployments;
   - cluster is a participant but has published no such condition yet →
     `Unknown` / `NoConvergenceSignal`. Silence is not evidence of convergence.

   The verdict is only as fresh as the cluster's last CSN tick (60 s), and
   ADR-008's amendment bounds what CSN comparison can see at all — an idle
   database reads converged across a broken link. The condition message carries
   the source condition's timestamp so the staleness is visible rather than
   implied.

4. **Rejected: gate the backup on CSN dominance.** The tempting strict version —
   refuse (or wait) unless the source pod's CSN vector dominates every peer's —
   is wrong on two counts. A replica of a heavily-written provider legitimately
   never dominates, so the gate would refuse backups indefinitely on exactly the
   busiest cluster. And under multi-master two vectors can be mutually
   incomparable (each carrying a serverID entry the other lacks), so "dominates"
   is not even a total order to test against. A predicate that is both unusable
   and ill-defined is not a safety feature.

5. **Deferred, designed: an opt-in `spec.requireConverged` with a bounded wait.**
   The shape, should demand appear: `requireConverged: true` plus a
   `convergenceTimeout`; the controller holds the backup in `Pending` while the
   cluster reports `ReplicationConverged != True`, and on timeout **takes the
   backup anyway**, recording that it did. Opt-in, never default, and never
   able to turn into "no backup exists". Not built now: no user has asked, the
   recording above already makes the condition visible, and the freshness the
   gate would buy is bounded by the 60 s monitoring tick it would read. Carried
   in `docs/BACKLOG.md`.

6. **Not done: stamping the source onto the S3 object.** Putting `sourcePod` and
   the converged flag into the object's metadata (alongside the existing
   replication-password hash) would let a restore years later surface them
   without the CR. `backup.Upload` already takes a metadata map, but the Job's
   uploader has no flag to carry arbitrary pairs, so it needs a new
   `manager backup-upload --meta k=v` surface. Left for whoever needs it; status
   is the load-bearing part and the artifact embeds the CSN vector regardless.

### Consequences

- Every `SlapdBackup` — including those a `SlapdScheduledBackup` emits, which go
  through the same controller — carries `sourcePod`, `sourceContextCSN` and
  `SourceConverged` with no configuration. `kubectl get slapdbackup -o wide`
  shows the source pod.
- The backup controller now reads `contextCSN` from the source pod over LDAP,
  binding as `cn=replication,<suffix>` with the database's replication password
  (the ADR-008 identity and path, reused). It is best-effort and cannot fail a
  backup.
- The accesslog-replay e2e no longer writes its marker through the Service. It
  writes to pod-0 — the pod the backup actually reads — so the spec tests
  replay-undo protection rather than replication freshness, and then asserts the
  premise it used to assume: the marker reaches every RW pod, and the marker is
  **in the artifact** (the object is grepped out of the S3 backend). Both status
  fields are asserted there too.
- `docs/BACKUP.md` states plainly what an artifact is: one pod's view, taken at
  one moment, with its circumstances recorded next to it.

### Related

- ADR-008 (amendment) — what CSN comparison can and cannot observe; the source of
  the signal this consumes and the bound on how much it is worth.
- ADR-018 — the co-located Job that makes pod-0 the source in the first place.

## Amendment (2026-09-13): preflight rejects an unrestorable suffix entry; a backup records its source's suffix health

**Status:** Accepted. Strengthens the existing preflight along its own
destroy-last axis and extends the 2026-09-12 source-honesty surface. Nothing
gates or refuses a backup; "a backup always takes a backup" stands.

### Context

A multi-site seed race (ADR-025) left one pod's suffix entry demoted to a
hidden **glue** entry — `objectClass: top`+`glue`, no RDN attribute. `slapcat`
dumps it faithfully, so the artifact's first line is a correct-looking
`dn: <suffix>`; the DN-line-only preflight passed it; the restore machine
scaled the cluster to 0; and `slapadd` then rejected the artifact with
`(65) attribute 'dc' not allowed` — the exact outcome preflight exists to
prevent, discovered after the downtime had already been paid. The backup that
produced the artifact had completed "successfully" with nothing on the
`SlapdBackup` saying its source pod was broken.

### Decisions

1. **Preflight validates the suffix *entry*, not just its DN line**
   (`backup.Preflight` → `validateSuffixEntry`). Three independent signals,
   any one rejecting: `objectClass` contains `glue`; `structuralObjectClass`
   is `glue`; the suffix's RDN attribute (e.g. `dc`) is absent from the entry
   body. All three describe artifacts `slapadd` cannot load as the real suffix
   entry. Both restore triggers (`bootstrapFrom` and `SlapdRestore`) share
   this preflight, so both are covered; failure keeps the cluster serving —
   destroy-last, as originally promised.

2. **A backup records `SourceSuffixHealthy`**, next to `sourcePod`/
   `sourceContextCSN`/`SourceConverged`: `True/SuffixEntryVisible`,
   `False/GlueSuffix` (this artifact will fail restore preflight),
   `False/SuffixMissing`, `Unknown/CheckFailed`. Probed just before the Job is
   created: an ordinary base search as `cn=replication` (ADR-008), then a
   ManageDSAIT base search (RFC 3296) when hidden — slapd hides glue entries
   at the frontend, not via ACLs, so the control (not credentials) is what
   reveals them. Record-only and best-effort: a failed probe records
   `Unknown`, never blocks the backup.

### Consequences

- A restore pointed at a glue-suffix artifact now fails in `Preflight` with
  the glue named in `status.restore.message`, cluster untouched.
- `kubectl get slapdbackup -o yaml` answers "was this artifact restorable?"
  without downloading it — even after retention aged the object out.
- e2e: a gated spec plants a hand-crafted glue artifact and asserts the
  machine stays in Preflight and never scales down.

### Related (amendment)

- ADR-025 — the seed-race class that produces the glue, the full evidence
  chain, and the prevention/detection decisions this amendment is the
  backup/restore slice of.

## Amendment (2026-09-15): the record's trigger is its own absence, and what a late record means

**Status:** Accepted. Fixes an implementation that did not deliver decision 2 of
the 2026-09-12 amendment ("a backup records its circumstances,
unconditionally"). No API change; no change to what is read or to the reason
vocabulary. "A backup always takes a backup" stands, untouched.

### Context

Decision 2 says the record is "written when the backup Job is created", and the
implementation read that as its trigger: `recordSource` ran only on the pass
that found no Job. That makes the Job — a sibling artifact — the trigger, which
ADR-026 R3 forbids, and it made the record unreachable after a single unlucky
pass: the status apply that carries it is best-effort by design (it must never
fail a backup), so a lost write, an operator restart between `Create` and the
apply, or the tolerated `AlreadyExists` left the Job in place and the record
permanently blank. Measured 2026-09-15: a `Completed` `SlapdBackup` with a nil
`SourceConverged` condition on a live mesh.

### Decisions

1. **The trigger is the record's own absence, not the Job's.** The controller
   records when `SourceConverged` or `SourceSuffixHealthy` is missing from
   status. Recording stays exactly as costly and as best-effort as before, and
   still happens at most once per backup in the normal case: the record is
   written and persisted as one status apply, so once it lands the trigger is
   false for the rest of the backup's life. A second probe means the first
   record never reached the API server.

2. **A late record says so, because it cannot promise the same thing.** Recorded
   before the Job exists, `status.sourceContextCSN` is a **lower bound** on the
   artifact: everything in the vector is certainly in the dump. Recorded on the
   repair path the source kept replicating while `slapcat` ran, so the vector is
   the source's position *at recording time* and may name changes the artifact
   does not contain. It is still recorded — it bounds the artifact's timeline
   from the other side, and an unset field answers nothing — and the
   `SourceConverged` message carries an explicit retraction of the lower-bound
   reading. Status and reason are unchanged: they are a published contract, and
   this is a statement about the CSN field, not about convergence.

3. **A terminal backup is not re-recorded.** Once a `SlapdBackup` is `Completed`
   or `Failed`, the source has moved on and a record written then would describe
   a state the artifact never had; the ADR-018 Job reap on that early return
   also stays ahead of everything else. So the self-heal window is the backup's
   non-terminal lifetime (several passes, at the 10 s requeue). A backup that
   was already finished when its record was lost keeps it lost — the honest
   reading of a missing record on a terminal backup is "unknown", which is what
   an absent condition already says.

### Consequences

- `docs/BACKUP.md`'s table says `status.sourceContextCSN` is "that pod's
  `contextCSN` vector when the Job was created". That is right for every timely
  record and wrong for a repaired one; the condition message states the
  difference on the object itself, and the guide needs a sentence to match.
- The decision lives in one pure predicate (`shouldRecordSourceCircumstances`),
  table-tested, so the trigger cannot silently drift back onto an artifact.
- Ledger: `docs/reconcile-loop-fixes.md`, 2026-09-15. Rule: ADR-026 R3, whose
  "forward-looking" corollary this violation corrects.

## Amendment (2026-12-01): the replication-password check is removed

The preflight's replication-password check (decision 3, and the
`skipReplicationPasswordCheck` escape hatch on `bootstrapFrom` and
`SlapdRestore`) existed because a restored replicated database replicated as
`cn=replication,<suffix>`, an entry in the restored data: the dump decided the
password, so a target whose Secret disagreed would restore cleanly and then
fail every syncrepl bind.

ADR-027 moved the replication identity out of the data tree into a per-pod,
never-replicated auth database converged from the target's own Secret, and its
migration step 4 stops creating the legacy entry. That removes the premise
twice over. The password a restored pod replicates with is the target's,
whatever the dump holds; and a backup of a cluster created after step 4 holds no
`cn=replication` at all, so the stamp would be absent and the check vacuous on
every new backup while still refusing restores of old ones over a mismatch that
no longer matters.

Removed: the backup Job's targeted `slapcat -a '(cn=replication)'`, the
`replication-pw-hash` object metadata, and the preflight comparison. The
preflight keeps everything else (reachable, decompresses, restorable suffix
entry — the 2026-09-13 amendment). Existing objects' metadata is ignored.

`skipReplicationPasswordCheck` stays in both schemas as a documented no-op; it
goes at the next API version. Dropping it now would not break a stored object
(the API server prunes an undeclared field and the typed client ignores it), but
it would break the manifest that wrote it: server-side apply refuses a field the
schema does not declare, so a GitOps source that still sets it would stop
applying on an operator upgrade.

The e2e spec that asserted the default-deny is replaced by its inverse: a
backup restores onto a replicated target with a different
`replication-password`, and each restored pod accepts the node-local identity
with the target's password.

## Amendment 2026-12-13: corrections

- Amendment 2026-09-12, "The backup controller now reads `contextCSN` from the source pod
  over LDAP, binding as `cn=replication,<suffix>`", and amendment 2026-09-13, the
  `SourceSuffixHealthy` probe "as `cn=replication` (ADR-008)": both bind as the node-local
  `cn=repl-<db>,cn=slaptain-auth` with the database's replication password since ADR-027
  step 4 (`operator/internal/controller/slapdbackup_controller.go:360-370`, bind DNs from
  `replidentity.go:90`). The legacy entry is neither created nor granted.
- Amendment 2026-06-09, the replication-password check on `cn=replication`: removed by the
  2026-12-01 amendment above; that text is history.

## Amendment 2026-12-14: backup sets, credential sources, preflight in a Job

Proposed; nothing built. docs/issues/109 holds the requirements and their sources.

**Accepted 2026-12-16.** All six Decisions are built and as-built below; the slow e2e tier is
green with every backup and restore spec, and `aws` and `huawei-cce-pod-identity` ran on
their real platforms (both tier 2, ADR-039). docs/issues/109 is closed.

**Why.** A first production target and two other platforms showed four limits of the decision
above: credentials only as static keys from a Secret; path-style addressing forced; the SDK's
multipart upload, which a KMS-encrypted bucket accepts only with an extra decrypt permission per
part and which a downstream copier writing single requests of at most 5 GB cannot pass on; and
one gzip object per database, which leaves an interrupted backup indistinguishable from a
complete one. Two comparable production directories measured 0.79 and 1.03 GB gzipped, the
larger about 6.0 million entries in 4.79 GB of LDIF.

**Decision 1: a backup is a set of bounded parts and a manifest, by default.** The init
container runs `slapcat | gzip` as today, but cuts the stream into parts: each part a complete
gzip member of at most `storage.s3.partSize` (default `1Gi`), so the concatenated parts are a
valid gzip file of the whole LDIF. The main container uploads each part with one `PutObject`,
then `manifest.json`: format version, cluster, database, suffix, timestamp, source pod,
`sourceContextCSN`, the cluster's databases at the time, entry count, LDIF bytes, and per part
its name, size and sha256. Written last, the manifest marks the set complete; the status records
its key. A one-part set costs one extra object. The order stays sequential (dump, then upload),
so the staging `emptyDir` holds the whole compressed dump, about 1 GB at the largest size
measured; `storage.s3.stagingSizeLimit` bounds it when set. Uploading while dumping would save
that space at the cost of two concurrently running containers; rejected.

**Decision 2: restore verifies.** The preflight downloads the manifest and every part and checks
sizes and checksums before anything is scaled down; each `slapadd` Job checks them again as it
reads. A set without a manifest, or with a part missing or damaged, is refused with the part
named. A single-object backup (the layout before this amendment) restores as before and the
restore's status says it was not verified.

**Decision 3: the preflight runs in a Job.** It ran in the operator pod, which therefore needed
the store's credentials and network path. A short Job with the restore's storage settings, its
ServiceAccount and pod labels runs it instead, and reports through its termination message. The
operator talks to the store nowhere.

**Decision 4: credentials have a source.**
- `secret` (default): static keys from `credentialsSecretName`, today's behaviour. This is also
  how OCI's S3-compatible API is used: it accepts only customer secret keys.
- `aws`: the AWS SDK's default chain, which covers IRSA and EKS Pod Identity. No Secret.
- `huawei-cce-pod-identity`: a built-in `aws.CredentialsProvider` that sends `POST {}` to
  `HC_CONTAINER_CREDENTIALS_FULL_URI` with `Authorization: <token file content>` and maps
  `credentials.{accessKeyId,secretAccessKey,securityToken,expiration}`; wrapped in the SDK's
  `aws.CredentialsCache`, with retry and backoff on HTTP 5xx and throttling. The stock SDK's
  container provider cannot read that endpoint (it sends `GET` and expects AWS's field names).
Every source logs the principal it obtained at Job start (access key id prefix and expiry, never
a secret), so a wrong identity, such as a node-level grant answering first, is visible.
`storage.s3.serviceAccountName`, `podLabels` and `podAnnotations` reach every Job that talks to
the store (backup, preflight, restore), which is what pod-identity schemes bind to.

**Decision 5: addressing and encryption are settings.** `addressing: path` (default, today) or
`virtual`; some stores require one, some refuse the other (a regional endpoint refusing
path-style with a `403` that reads like a credentials error; an S3-compatible endpoint whose
certificate does not cover bucket subdomains). `serverSideEncryption: {mode: kms, kmsKeyID}`
sends the KMS headers; unset sends none, as today.

**Decision 6: retention deletes whole sets, manifest first**, so a half-deleted set can never
pass as complete. A bucket lifecycle rule expiring objects by age needs nothing from slaptain:
the manifest, written last, expires last, and a set that lost parts fails verification.

**Defaults and compatibility.** The layout change is the default; everything else is opt-in and
unset is byte-identical to today. Readers of the bucket other than slaptain see the new layout;
`docs/UPGRADING.md` says so.

**Verification.** Unit, red first: the part cutter (every part within `partSize`; the concatenated
parts decompress to the original LDIF), the manifest, verification refusing a
missing manifest and a damaged part, the provider against a fake endpoint (POST, header, field
mapping, retry on 500, expiry parsing). e2e against versitygw: a multi-part backup (a small
`partSize`), its restore, a damaged part refused, a single-object backup still restored, virtual
addressing.

### As built, 2026-12-15: Decisions 1, 2 and 6

- **The cutter is the operator binary.** An init container copies `/manager`
  into the backup Job and the dump runs `slapcat | manager backup-cut`; the
  slapd images are unchanged. Each part is gzip, flushed per chunk, and a new
  part starts when the next chunk's worst-case deflate size would cross
  `partSize`, so every part is at most `partSize`. A chunk is
  `(partSize − 128) / 2` (at most 1 MiB): with a small `partSize` parts are
  about half full, at 1Gi nearly full. `partSize` has no CRD default (the code
  defaults to 1Gi) and a minimum of 1Ki checked in code (`Failed/InvalidPartSize`).
- **The manifest's `sourceContextCSN` is computed**: per serverID, the newest of
  the suffix entry's `contextCSN`, the newest `entryCSN` dumped, and
  `status.sourceContextCSN`, which the operator reads live from the source pod
  before the Job exists and hands the cutter as a floor (`--floor-csn`). The
  suffix entry's value alone is what slapd last stored at a syncprov checkpoint
  or clean shutdown; measured on a freshly seeded database it trailed the dumped
  entries by 0.66 s of writes, and so did the copy this amendment's 2026-09-12
  text says the dump "already embeds". The entries alone would drop a serverID
  whose entries were all deleted, and neither shows a delete since the last
  checkpoint: the slow e2e caught a manifest 1 min 54 s behind status after
  the fixture deleted an entry before the backup (2026-12-16), which the floor
  closes. Without a recorded read there is no floor. The result is never behind
  `status.sourceContextCSN`, which the e2e asserts.
- **No multipart upload**: one `PutObject` per part, manifest last; the SDK's
  transfer manager is gone.
- **Status**: `status.path` holds the manifest key, `sizeBytes` the sum of the
  parts; no new fields. Restore reports `Verified` (SlapdRestore) and
  `RestoreVerified` (SlapdDatabase `bootstrapFrom`): `True/ManifestVerified`, or
  `False/SingleObject` for a backup taken before sets.
- **Preflight** also checks that the manifest's suffix is the target's, and
  refuses a part key given as the source. (Run in the operator pod in this first
  build; Decision 3 below moved it into a Job.)
- **`stagingSizeLimit`** bounds the restore Jobs' staging too.
- **Retention** lists the set's prefix, so it needs `s3:ListBucket` on it; it
  deletes only under a key that is a manifest, at least three levels deep.
- A backup Job created by an older operator completes under its old
  single-object key.
- Verified: unit seams red first (cutter, manifest, set verification, deletion
  order) and mutations of the cutter's bound and the checksum; e2e on versitygw:
  a 15-part set restored and verified, a damaged part refused in preflight
  before any scale-down, a single-object backup restored and reported
  unverified.

### As built, 2026-12-15: Decision 3, and further than it said

The operator pod makes no call to the store at all, not only on the restore
path; a source scan of the controller package (`TestOperatorMakesNoStoreCall`,
no allowed sites) enforces it.

- **Preflight** is a Job per database and restore attempt, on the operator image
  (`manager restore-preflight`), with the restore's storage flags and
  credentials and no volume. Its name carries a hash of the source, so a Job
  for another source is never trusted. It reports
  `{verdict, reason, part, entries, verified}` through its termination message;
  the operator trusts a pass only from a pod the Job owns, of a Job that
  completed. A refusal is retried 30 s after the Job finished. Phases are
  unchanged: nothing scales down until every database's Job passed.
- **A backup's size** comes from the upload container's termination message
  (`{manifestKey, sizeBytes, parts, entries}`), accepted only from the Job's own
  pod and for the recorded key; without it `sizeBytes` stays unset.
- **Retention** decides what expired from the SlapdBackups the operator knows;
  a `<backup>-prune` Job deletes each expired backup (a set whole, manifest
  first, listing its prefix itself; a single object as before), then the
  SlapdBackup goes and the Job is reaped. A failed prune keeps the backup and
  retries.
- So the operator's namespace needs no path to the store, and only the Jobs need
  credentials: the premise for Decision 4's pod-bound identities.
- Verified: the scan red against the previous tree (three call sites); seams red
  against stubs, with mutations of the owner and key checks and the prune
  decision; e2e on versitygw, 8 specs: preflight refusal through a Job's
  termination message, retention pruning a set record and objects.

### As built, 2026-12-15: Decisions 4 and 5

- **Fields on `storage.s3`** (shared by SlapdBackup, SlapdScheduledBackup and
  restore sources): `credentialsSource` `secret|aws|huawei-cce-pod-identity`;
  `credentialsSecretName` required for `secret` and refused for the others
  (ADR-024: it would be ignored); `serviceAccountName`, `podLabels` (the
  operator's own label keys refused; the operator's labels win), `podAnnotations`
  on every Job that talks to the store; `addressing` `path|virtual`;
  `serverSideEncryption{mode: kms, kmsKeyID}`.
- **No CRD defaults** for the source or the addressing: the code defaults them,
  as with `partSize`, so stored objects (and the preflight Job's source hash) do
  not change on upgrade.
- **Unset addressing keeps what it did before**: path-style for a configured
  endpoint, the SDK's virtual-hosted style for AWS S3. Decision 5's "path
  default" holds for custom endpoints; `path` set explicitly forces it everywhere.
- **`kmsKeyID` is required with `mode: kms`** (decided 2026-12-15, after both
  stores were measured): without it `aws:kms` is sent bare and the store picks
  the key. AWS S3 picked its managed `aws/s3` and Huawei OBS its platform key,
  in both cases not the bucket's default customer managed key, which a request
  with no encryption header got. A bare header therefore never means "the bucket's
  default"; that is `serverSideEncryption` unset. On OBS the bare upload failed
  with `403` under a policy granting only the bucket's key. Only `PutObject` carries the headers.
- **Checksums only where required** (decided 2026-12-15): the client sets the SDK's
  request checksum calculation and response checksum validation to "when required".
  Since early 2025 the SDK otherwise adds a CRC32 to every upload, as a header or as an
  `aws-chunked` body with a trailer, and asks for validation on every download; an
  S3-compatible store that does not implement that refuses the upload with
  `XAmzContentSHA256Mismatch`. A field was rejected: its only useful default is this one,
  and the per-request CRC adds nothing the manifest's sha256 per part does not check end
  to end, before any restore.
- **`secret` reads both keys explicitly** and fails naming them when one is
  missing, instead of falling through to the SDK chain.
- **The pod-identity provider**: `POST {}` with the token file's content as
  `Authorization`, the response mapped to static credentials with expiry, five
  attempts with 1 to 8 s backoff on connection errors, 5xx and 429, 10 s per
  request, wrapped in the SDK's credentials cache with a 5 min expiry window.
- **The principal line**: every store Job obtains credentials at start and logs
  the source, the access key id's first four characters and the expiry; `aws`
  adds one STS `GetCallerIdentity` (one attempt, 5 s, never fatal).
  Credentials that cannot be obtained fail the Job at start, naming the source.
- **The read-only pods' wipe-only restore Job takes no identity**: it never
  talks to the store.
- **Unset is unchanged**: goldens of every store Job, rendered before the change
  from a storage with every older field set, stay byte-identical.
- **Not validated**: virtual addressing on the lab (the fixture is reached by
  Service DNS, which bucket subdomains cannot resolve); the request shape is
  unit-tested. `aws` and the pod-identity provider await a real platform.

**Run on real platforms, 2026-12-15.** `aws` on EKS with Pod Identity (IRSA: the backup
only) and `huawei-cce-pod-identity` on CCE, two RW pods each: a multi-part set under the
bucket's KMS key, a `bootstrapFrom` restore reporting `ManifestVerified` with
equal entry counts, retention pruning sets whole, every Job logging the
platform's role or temporary key, and a pod without its identity binding
failing at Job start with no node-level identity answering instead. Three
changes came out of the runs and are recorded above: the computed manifest
CSN, checksums only where required, and the required `kmsKeyID`.
