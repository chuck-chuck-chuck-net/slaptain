---
id: 109
title: "Backup and restore fit only static keys, path-style addressing and multipart upload"
state: closed
closed: 2026-12-16
resolution: "merged at 444bdbc (PR #87); ADR-014 amendment 2026-12-14 accepted; keyless sources tier 2"
labels: [kind::design, area::backup]
milestone: "first production deployment"
created: 2026-12-13
source: "an adoption review of v0.6.0"
---

# #109 Backup and restore fit only static keys, path-style addressing and multipart upload

Three properties of the S3 path decide whether a deployment's object storage can
take slaptain's backups, and each is fixed today. Read from the code, not measured
against any store.

- **Credentials: static keys only, by the API.** `S3StorageSpec.credentialsSecretName`
  is `+required`, and the Job sets `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`
  from that Secret (`backup_job.go`). The client itself is not the obstacle:
  `internal/backup/s3.go` `newClient` installs the static provider only when both
  keys are set and otherwise calls `awsconfig.LoadDefaultConfig`, whose default
  chain already reads a web-identity token (`AWS_WEB_IDENTITY_TOKEN_FILE`,
  `AWS_ROLE_ARN`). What is missing is an API that lets the Secret be absent and
  lets the Job run under a service account the user names, so a projected token
  can reach the pod. The field's own comment calls workload identity "a future
  addition".
- **Addressing: path-style whenever an endpoint is set.** `newClient` sets
  `UsePathStyle = true` for every custom endpoint ("most S3-compatible stores need
  path-style addressing"). A store that serves only virtual-hosted-style requests
  cannot be used. Wanted: a field, defaulting to today's behaviour.
- **Upload: multipart above the SDK's part size.** Upload and download go through
  `transfermanager` (`UploadObject`, `GetObject`), which splits a large dump into
  parts. A store or a backup pipeline that accepts only single-request uploads,
  or a bucket policy that forbids multipart, fails on large dumps and works on
  small ones, which is the worst way to find out. Wanted: bounded parts (requirement 4
  below), so no object depends on the dump's size.

Also worth stating: the object layout (`<prefix>/<cluster>/<database>/<timestamp>.ldif.gz`)
is a contract once something other than slaptain reads the bucket (a retention
job, a restore drill run by other tooling). `docs/BACKUP.md` should say so.

## Requirements from a target platform (2026-12-13)

The facts a first production target gave, stated as requirements. They answer
the "before designing" questions this issue started with.

1. **Credentials from a process, not only from keys.** The platform injects a
   pod identity that is not AWS web identity: a pod opted in by a label, bound
   to a ServiceAccount, gets a local credentials endpoint returning temporary
   keys with a session token. The AWS SDK cannot read that endpoint directly;
   the platform bridges it with the standard shared-config `credential_process`
   (a helper that prints AWS-format JSON). So slaptain should accept an AWS
   shared config or profile (`credential_process` included) or temporary
   credentials with a session token, and the backup Job needs a user-named
   ServiceAccount and user-supplied pod labels so the injection happens. The
   credentials endpoint answers HTTP 500 and throttles at times: the client
   retries with backoff and caches until expiry.
2. **Virtual-hosted addressing.** The store refuses path-style requests on its
   regional endpoint with a `403` whose text ("Virtual host domain is required
   while accessing a specific bucket") reads like a credentials error and is
   not one. Today's forced path-style cannot work there.
3. **Configurable server-side encryption.** The bucket encrypts with a
   per-bucket KMS key by default. Whether a writer must also send
   `x-amz-server-side-encryption: aws:kms` (and a key id) is untested, so both
   should be settable. A reader may need the same setting to avoid `BadDigest`.
4. **Split the dump into bounded parts; never depend on one object fitting.**
   The single-PUT limit is 5 GB (decimal). Multipart is allowed but needs an
   extra KMS permission per part, and does not remove the limit end to end: the
   platform's copier writes every object into the recovery account as one
   request of at most 5 GB. Two comparable production directories measured
   3.58 GB of LDIF / 0.79 GB gzipped, and 4.79 GB of LDIF / 1.03 GB gzipped for
   about 6.0 million entries (about 800 bytes of LDIF per entry, gzip 4.5-4.7:1).
   One object would fit today, with no guarantee for the largest directory after
   growth, and the failure would show only there.
   Decided 2026-12-13:
   - the backup writes `…/<timestamp>/part-NNNN.ldif.gz`, each part at most a
     configurable size (default about 1 GiB), each uploaded as one request;
   - each part is a complete gzip stream, so the concatenated parts are a valid
     gzip file of the whole LDIF (`cat part-* | gunzip`) with no special tools;
   - a manifest is written last: part count, sizes, sha256 per part, entry
     count, and the databases the cluster had when the backup ran, so a
     database left out of a backup shows in the backup record itself, not only
     when someone counts suffixes in a dump. A restore refuses a set with no manifest or a checksum mismatch,
     which also catches a backup interrupted halfway (today that is one
     truncated object, indistinguishable from a complete one);
   - dump and upload stay sequential, so staging holds the whole compressed
     dump (about 1 GB at the largest size measured), bounded by an optional
     size limit (decided 2026-12-14; uploading while dumping would need two
     concurrently running containers);
   - **the split form is the default**, a dump that fits in one part included:
     a one-part set costs one manifest object, and it brings what no backup
     has today. A backup records only its path and `sizeBytes` in its status:
     no checksum, no manifest, no entry count, so an interrupted backup is one
     truncated object that looks complete until a restore fails;
   - **a restore keeps reading today's single-object backups**, as the
     migration path for every backup taken before the change. A single object
     carries no manifest, so its restore is as unverified as today's, and the
     restore says so.
   The ADR-014 amendment records both, and `docs/UPGRADING.md` says that the
   object layout changes for anything else reading the bucket.
5. **The object layout is read by others.** The platform's backup writer copies
   every object younger than a cut-off into a recovery account, selecting by
   age, not name, so `<prefix>/<cluster>/<database>/<timestamp>.ldif.gz` works
   for it. The platform's recovery drill does not read slaptain's layout: it
   expects `<node>/<stamp>/<database>.ldif.gz` with a `%Y%m%dT%H%M%SZ` stamp
   directory, and it restores through the previous deployment's own tooling, so
   it needs a new restore step for slaptain whatever layout slaptain writes
   (the drill's work, not slaptain's). A configurable key layout that can
   produce that shape would let the drill reuse its listing logic: a
   convenience, not a requirement.
6. **Egress.** With default-deny egress, the Job needs 443 to the store and the
   pod-identity endpoint. Unknown whether the target namespaces deny egress by
   default.

Not needed: pruning (the bucket expires objects itself), object tags,
versioning or object lock handling.

Sizing basis (2026-12-14): the two directories above. No better figure will
come before the first production deployment, and with the split layout the size
sets the part count and the staging space, not whether a backup works.

Done when: a backup and a restore run against a store with credentials from a
`credential_process` (or temporary credentials with a session token),
virtual-hosted addressing and the split layout with its manifest; a restore
refuses a set with a missing manifest or a damaged part, red first; a restore of
a single-object backup still works and reports itself as unverified; e2e covers the addressing switch and the
split layout against versitygw; `docs/BACKUP.md` describes all of it and the
layout contract.

## Decided 2026-12-14: the ADR-014 amendment

The amendment "backup sets, credential sources, preflight in a Job" (proposed)
turns the requirements above into a design. Beyond them it decides:

- **Credential sources**, one field: `secret` (static keys, the default; also
  how OCI's S3-compatible API is used, since it accepts only customer secret
  keys), `aws` (the SDK's default chain: IRSA, EKS Pod Identity) and
  `huawei-cce-pod-identity` (a built-in provider for that endpoint's dialect,
  which the stock SDK cannot read). Keyless OCI would need OCI's native API on
  enhanced clusters: open.
- **The restore preflight runs in a Job**, not in the operator pod, so only the
  backup and restore Jobs need the store's credentials and network path.
- **Addressing** stays path-style by default: one store refuses path-style,
  another's certificate does not cover bucket subdomains, so it is a setting.


## Progress

- **Milestone 1 (2026-12-15): backup sets.** A backup is a set of parts of at
  most `storage.partSize` plus `manifest.json`, each uploaded with one
  `PutObject` (requirement 4); a restore verifies the set before scaling down
  and refuses a missing manifest or a damaged part by name; a single-object
  backup still restores, reported unverified; retention deletes sets manifest
  first; `storage.stagingSizeLimit` bounds staging. (The preflight moved into a
  Job in milestone 2.)
- **Milestone 2 (2026-12-15): every store operation in a Job.** The restore
  preflight, a backup's size report and retention deletes run in Jobs; the
  operator pod never talks to the store, enforced by a source scan.
- **Milestone 3 (2026-12-15): credentials, identity, addressing, encryption.**
  `credentialsSource` `secret|aws|huawei-cce-pod-identity` (requirement 1),
  the Jobs' ServiceAccount, labels and annotations, `addressing`
  (requirement 2), `serverSideEncryption` KMS (requirement 3). Validated on the
  lab with static keys; `aws` and `huawei-cce-pod-identity` by unit tests and a
  fake endpoint only.
- **Real platforms (2026-12-15).** `aws` ran on EKS with Pod Identity (IRSA: a
  backup only), `huawei-cce-pod-identity` on CCE, each with a two-pod cluster: a
  multi-part KMS-encrypted set, its verified restore (`ManifestVerified`, entry
  counts equal), retention pruning sets whole, the principal logged, and a pod
  without its identity binding failing at Job start. The runs changed the
  code: the manifest's `sourceContextCSN` is computed from the dump (the stored
  value trailed it), requests carry checksums only where required (the SDK's
  default CRC is refused by stores that do not implement it), and `mode: kms`
  requires `kmsKeyID` (a bare `aws:kms` got the platform's key on both stores,
  not the bucket's). Found on the way: #115 to #120.
- **Tier (decided 2026-12-15):** the keyless sources stay tier 2. ADR-039
  asks e2e of tier 1, and CI reaches neither platform; they move to tier 1
  once an e2e runs against each platform regularly.
