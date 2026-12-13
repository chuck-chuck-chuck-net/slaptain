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

**Before designing:** which identity mechanism the target stores use (a projected
service-account token for a cloud IAM role, or something else), whether they
require virtual-hosted addressing, and their single-request upload limit against
real dump sizes. None of these is known yet.

Done when: a backup and a restore run against a store with workload identity,
virtual-hosted addressing and single-request upload, each an opt-in field whose
unset value is byte-identical to today; e2e covers at least the addressing and
upload switches against versitygw; `docs/BACKUP.md` describes all three and the
layout contract.
