---
id: 109
title: "Backup and restore fit only static keys, path-style addressing and multipart upload"
state: open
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
  small ones, which is the worst way to find out. Wanted: a way to force a single
  `PutObject`, with the store's single-request limit as the stated bound, and a
  clear error when a dump exceeds it.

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
4. **Single-request upload is enough.** The single-PUT limit is 5 GB (decimal);
   multipart is allowed but needs an extra KMS permission per part. Gzipped
   dumps are expected far below 5 GB. A dump above the limit must fail with an
   error naming the limit.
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

Still unknown: the production dump size per database.

Done when: a backup and a restore run against a store with credentials from a
`credential_process` (or temporary credentials with a session token),
virtual-hosted addressing and single-request upload, each an opt-in field whose
unset value is byte-identical to today; e2e covers at least the addressing and
upload switches against versitygw; `docs/BACKUP.md` describes all three and the
layout contract.
