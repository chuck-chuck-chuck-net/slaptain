# operator/ — working on the operator

Loaded when Claude reads or edits a file under `operator/`. The root `CLAUDE.md` holds the project-wide rules; this file holds what only operator work needs. Decisions live in `docs/adrs/` — read an ADR's "Decision as it stands" block first.

## Feature status

- [x] slapd runtime image: Debian trixie-slim build → `gcr.io/distroless/base-debian13` (`images/slapd/Containerfile`).
- [x] slapd-init image: Debian trixie-slim, full shell environment for bootstrap (`images/slapd-init/Containerfile`).
- [x] Bootstrap logic with `slaptest` conversion (`images/slapd-init/bootstrap.sh`).
- [x] ~~Helm Chart for standalone deployment~~ — **removed in 0.2.0.** The pre-operator `charts/slapd` spoke the pre-ADR-004 init contract (`LDAP_DOMAIN_DC`, `LDAP_ADMIN_PW`, `/ldap-config`, `/ldap-data`, no `DATABASE_DIRS`) and bootstrap.sh reads none of it, so it produced a slapd with `cn=config` and no data database at all. `charts/slapd` is now the SlapdCluster chart (formerly `slapd-cluster`). An operator-free single slapd would be a new feature: a standalone data-DB bootstrap plus e2e coverage.
- [x] **Kubernetes Operator — Phase 1** (`operator/`): standalone single-replica StatefulSet managed by a kubebuilder controller. e2e: 33/33 green.
- [x] **Operator Phase 2**: N-way multi-master delta-syncrepl; operator-orchestrated bootstrap; per-pod `volumeClaimTemplates`; replication credential management. e2e: pending.
- [x] **Operator Phase 3**: cross-cluster replication via `ExternalPeers`. Operator owns all syncrepl configuration (in-cluster + external). See ADR-003. **TLS posture, stated precisely (verified 2026-09-14):** consumers verify the provider against a distributed CA (`tls_cacert`), relaxed to `tls_reqcert=allow` for IP-addressed peers (ADR-007). It is NOT mutual: `olcTLSVerifyClient` is never set, so slapd never requests a client certificate — the `tls_cert`/`tls_key` presented on external-peer stanzas are not verified by anything. Peer *authentication* is the simple bind, not the certificate. Cert-based peer auth (SASL EXTERNAL) is considered and deferred in ADR-027.
- [x] **`cn=Monitor` on every pod** (ADR-033 Surface 3, milestone S3-a, 2026-10-08): operator-converged monitor database with a constant ACL. e2e green on a three-site mesh.
- [x] **Exporter sidecar** (ADR-033 Surface 3, S3-c, 2026-10-09): `spec.monitoring.enabled` (opt-in) adds the `slapd-exporter` sidecar — our own generic slapd exporter, curated and correctly typed `openldap_*` families (counters `_total`, gauges as gauges, `openldap_up`) plus `openldap_mdb_*` LMDB fill (ADR-033 decision 4, revised 2026-10-11: upstream/mixin-compatible names withdrawn) — on every RW and RO pod, SASL EXTERNAL over ldapi, no credential. Its own Go module (`exporter/`), image (`slapd-exporter`) and version line (git tags `exporter/vX.Y.Z`, ADR-033 decision 4 "Packaging", 2026-10-11): the operator defaults `spec.images.exporter` to a compiled-in exporter release (`exporterDefaultVersion`, 0.0.2) with the repository derived like slapd/slapd-init, and passes no command or arguments, so an operator upgrade rolls nothing through the sidecar. Opt-in rolls each StatefulSet exactly once; full mesh suite 87/0 with it on. Scraped site-locally by an opt-in PodMonitor in charts/operator (`slapdPodMonitor.enabled`, S3-d, live on three sites 2026-10-09).
- [x] **S3 backup/restore** (ADR-014): `SlapdBackup` (on-demand) + `SlapdScheduledBackup` (cron + retention) → gzipped `slapcat` LDIF to S3 via co-located Jobs; `SlapdDatabase.spec.bootstrapFrom` restores into a fresh DB via a cluster-coordinated scale-to-0 → offline `slapadd` → scale-up machine. e2e green on a single-site lab cluster (versitygw S3 target). See `docs/BACKUP.md`.


## Operator Details

**Framework:** Go + kubebuilder v4 (`go/v4` plugin), controller-runtime v0.23.1, k8s API v0.35.0.

**Watched namespaces** (ADR-053): `WATCH_NAMESPACE` (comma-separated, set by the operator chart's
`watchNamespaces`) confines the manager's cache to those namespaces via `cache.Options.DefaultNamespaces`;
unset = every namespace. An element that cannot be a namespace name stops the manager at start, naming it. Leader election stays in the
release namespace. Every reference a CR follows resolves in that CR's own namespace — keep new fields so.

**API:**
- Group: `ldap.chuck-chuck-chuck.net`
- Version: `v1alpha1`, Scope: Namespaced
- Kinds: `SlapdCluster` (`sc`), `SlapdDatabase` (`sd`), `SlapdSchema` (`ss`),
  `SlapdBackup` (`sb`), `SlapdScheduledBackup` (`ssb`), `SlapdRestore` (`sr`),
  `SlapdUser` (`su`)
- Authorship gate (ADR-036, `docs/AUTHORSHIP-GATE-PLAN.md`): a data database a
  pod has no history for is `olcReadOnly: TRUE` — created so by the operator,
  stamped so by the init container when its `data.mdb` is gone, and by the
  restore Job between wipe and load — and released once every witness answered
  and none is ahead (`AuthorshipRecovered`, `status.authorshipHolds` on the
  SlapdDatabase; the write endpoint skips held pods). A witness is asked
  anonymously for `namingContexts` first; one that does not serve the suffix
  holds nothing. The operator is the only writer of `olcReadOnly`. A hold whose
  witnesses can never answer is released by hand: `olcReadOnly: FALSE` on the
  database's entry in that pod's `cn=config`, which the operator reads as
  released and never writes over (runbook in `docs/MULTI-SITE.md`). The hold's
  reason says whether that is ever right: `WitnessesMissing` names who could
  not be asked; on `Behind` a reachable copy is ahead, so wait.
- Backup/restore (ADR-014, `docs/BACKUP.md`): `SlapdBackup` runs an on-demand
  `slapcat`→gzip→S3 backup set (parts + `manifest.json`) via a co-located Job; `SlapdScheduledBackup` emits
  them on a cron schedule with `retention{maxCount,maxAge}`; `SlapdDatabase.spec.bootstrapFrom`
  restores a backup into a fresh DB (cluster enters `status.phase=Restoring`,
  scales to 0, runs offline `slapadd`, scales back up). Every store
  operation runs in a Job (backup, restore preflight, restore download, prune);
  the operator pod never talks to the store. Credentials per
  `storage.s3.credentialsSource`: `secret` (default; keys
  `access-key-id`/`secret-access-key`), `aws` (SDK default chain),
  `huawei-cce-pod-identity` (built-in provider); the Jobs take
  `serviceAccountName`/`podLabels`/`podAnnotations`. A backup always takes a backup
  and records its circumstances unconditionally (`status.sourcePod`,
  `status.sourceContextCSN`, condition `SourceConverged` consumed from the
  cluster's `ReplicationConverged`) — 2026-09-12 amendment; a CSN-dominance
  gate was rejected, the opt-in `requireConverged` is designed and deferred.
- In-place restore (ADR-014 amendment): `SlapdRestore` is an imperative,
  immutable-once-created request to restore a backup into an **existing**
  (possibly populated) `SlapdDatabase` — a rollback. The **SlapdCluster
  controller** watches it (no separate reconciler) and drives the *same*
  preflight → scale-to-0 → slapadd-all-pods → scale-up machine as `bootstrapFrom`,
  branching only on source resolution and completion bookkeeping
  (`status.restore.requestRef` names the driving `SlapdRestore`). Spec:
  `databaseRef` + `source.{backupRef|s3}` (`skipReplicationPasswordCheck` is a
  deprecated no-op since ADR-027 step 4 — no replication-password check exists);
  status `phase` (Pending/Preflight/Restoring/Completed/Failed). Concurrent
  requests serialise (one restore per cluster at a time); does NOT set the DB's
  `restoreApplied` (that is the bootstrapFrom one-shot guard).
- Service accounts (ADR-060, `docs/SERVICE-ACCOUNTS.md`): `SlapdUser` declares
  one entry under a `SlapdDatabase`'s suffix (`databaseRef`, `dn`, both
  immutable). Its own reconciler writes to one pod per site (the single
  writer's, else the lowest-ordinal eligible RW pod) as the data rootDN: listed
  object classes added, listed attributes converged, `userPassword` replaced by
  `{SSHA}` hashes of `secretRef.key` (+ `previousKey`) unless they verify. No
  Secret watch: the 5-minute resync picks up a rotation. A mismatch whose
  `entryCSN` serverID lies outside this site's block and is under an hour old
  defers (`ForeignWriteRecent`). Pure seams: `slapduser_decide.go`,
  `slapduser_plan.go`. Single site validated live; the mesh cases are not.

**CRD spec fields** (SlapdCluster manages infrastructure; database-level config lives on SlapdDatabase/SlapdSchema CRs — see ADR-004):

| Field | Type | Notes |
|---|---|---|
| `spec.images.{slapd,init}.{repository,tag,pullPolicy}` | `SlapdImages` | Image config for both containers. **Optional** — when omitted, the operator defaults each image to its own registry/path at its own tag (repository derived from `OPERATOR_IMAGE` by swapping the trailing path segment for `slapd`/`slapd-init`; tag from `OPERATOR_IMAGE_TAG`; canonical upstream fallback when unset), resolved when the cluster's StatefulSet is created. **ADR-059:** from then on the read-write StatefulSet is the record — both StatefulSets and the mkdir/backup/restore Jobs take its images (`clusterDataPlaneImages`, `dataplane_epoch.go`), so an operator upgrade restarts nothing. Resolved again only when the StatefulSet's `ldap.chuck-chuck-chuck.net/data-plane-epoch` annotation is below `dataPlaneEpoch` (a release that raises it rolls each such cluster once) or its `ldap.chuck-chuck-chuck.net/images-input` (normalised select + the repositories as written) differs from spec — both on the StatefulSet object, never the pod template. A repository alone (mirror) does not pin; a **tag** on either image pins and resolves from spec as before, epoch ignored. Pod-template goldens are keyed by epoch (`testdata/podtemplate/epoch-N`): a template change needs an epoch raise. No CRD-baked default. Set fields to override |
| `spec.ldap.cnConfigCredentials.secretName` | string | Optional: reference an existing Secret with `root-password` key for cn=config admin; suppresses auto-generation of `<name>-config-password` |
| `spec.ldap.tls.{enabled,secretName}` | `SlapdTLSConfig` | TLS Secret must contain `tls.crt` and `tls.key`; `ca.crt` optional (public-CA certs skip it and use OpenSSL system trust) |
| `spec.replicas` | int32 | Default 1; replication is only active when `replicas > 1` AND `replication.enabled=true` |
| `spec.readReplicas` | int32 | Default 0; number of read-only consumer replicas. Requires `replication.enabled=true`. Creates a second StatefulSet `<name>-readonly` |
| `spec.logLevel` | *int32 | slapd `-d` flag; default **16640** (stats+sync, ADR-024); explicit `0` = silence |
| `spec.persistence.{config,data,accesslog}` | `SlapdPersistenceConfig` | PVC sizes / storage class / access mode (per ADR-013, persistence is mandatory; the `enabled` field was removed) |
| `spec.service.{type,ldapPort,ldapsPort}` | `SlapdServiceConfig` | ClusterIP service config, defaults 389/636 |
| `spec.resources` | `corev1.ResourceRequirements` | Container resource requests/limits |
| `spec.securityContext` | `*corev1.PodSecurityContext` | Defaults to runAsUser/runAsGroup/fsGroup=1024 |
| `spec.replication.{enabled,externalPeers}` | `SlapdReplicationConfig` | N-way multi-master delta-syncrepl; active when `enabled=true` and `replicas > 1` |
| `spec.tuning.{toolThreads,noSync}` | — | Cluster-level tuning: slapadd/slapindex tool threads; durability default inherited by DBs (ADR-024) |
| `spec.ldap.passwordHash` | string | Default `{SSHA}`, converged (ADR-024) |
| `spec.ldap.tls.{protocolMin,cipherSuite}` | — | TLS floor default `3.3`; cipher policy opt-in, deliberately undefaulted (ADR-024) |
| `spec.backend.idlExponent` | `*int32` | back-mdb IDL exponent — **bootstrap-time** (ADR-024 R2): applied by the init container before any DB exists; no operator default (a later default change would split a cluster); change path is the documented recreate |
| `spec.replication.network.mode` | string | Cross-cluster transport: `pod-routed` (default; primary pod IPs on a natively cross-site-routed pod network, no NAD/operator-NIC, ADR-016) or `multus` (net1 IPs, ADR-007). When unset, defaults to pod-routed unless `multusNetwork` is set (then multus) |
| `spec.replication.network.multusNetwork` | string | NAD reference for dedicated replication network (e.g. `infra/replication-net`). Required for `mode: multus`; omit for `pod-routed`. See ADR-007 |
| `spec.replication.network.useForInCluster` | bool | Use Multus IPs for in-cluster syncrepl too (default false; multus mode only) |
| `spec.replication.keepalive` | string | TCP keepalive for syncrepl connections (e.g. `idle:probes:interval`) |
| `spec.replication.retry` | string | Retry interval for syncrepl connections (e.g. `60 +`) |
| `externalPeers[].discovery` | `*ExternalPeerDiscovery` | Dynamic peer discovery via remote k8s API (ADR-007 amendment). Mutually exclusive with `uri` and `podAddresses` |
| `externalPeers[].discovery.kubeconfigSecret.{name,key}` | `KubeconfigSecretRef` | Secret containing kubeconfig for remote cluster (key default: `kubeconfig`) |
| `externalPeers[].discovery.namespace` | string | Remote SlapdCluster namespace (default: local namespace) |
| `externalPeers[].discovery.clusterName` | string | Remote SlapdCluster name (default: local name) |
| `externalPeers[].replicasPerPeer` | `*int32` | Cross-site fan-out (default 1); values above 1 are refused today (see `spec.replication.replicasPerPeer`). Ignored in `uri` mode |
| `spec.rotation.{enabled,mode,slotLength,slotsFromWriteToPurge,leadTime}` | `SlapdRotationConfig` | ADR-037 purge rotation, restated by **ADR-057**. **Opt-in, experimental in every mode (ADR-039 tier 2).** `mode` (`PurgeAndWrite`, the unset default and the only mode measured end to end; `PurgeOnly`; `WriteOnly`): the purge phases need the PATCHED image (`slapd -VV` ending `+slaptain<N>`; a pure build refuses the third `olcAccessLogPurge` value and the two-field value is written instead), `WriteOnly` needs no patch. `slotLength` = `t`, required, no default; pod `k` purges at phase `k·t` of interval `spec.replicas·t`, epoch-anchored. `slotsFromWriteToPurge` = signed `v`, default 1; the writer fallback walk degrades in the direction of the sign. `leadTime` = `d`, a lookahead only (never rewrites `olcAccessLogPurge`), no default, guard `0 <= d < (replicas−1)·t` (`LeadTimeOutOfRange`). Misconfiguration is reported on `RotationConfigured` (`ScheduleDeclaredTwice`, `WriteSlotCollidesWithPurge`, fields without a referent in the chosen mode), never refused by admission. `<name>-write` moves one `d` before each slot boundary; a Service does not re-wire an established connection, so clients must re-dial. Sizing, the client contract and every measurement: `docs/PURGE-ROTATION.md`, ADR-057 (ADR-037 for the history) |
| `spec.singleWriter.enabled` | `*bool` | ADR-055 single writer endpoint, **opt-in**, tier 1, no patch needed. `<name>-write` selects ONE read-write pod, **sticky**: the current writer (read back from the Service's own `statefulset.kubernetes.io/pod-name` selector, the only record) stays while eligible (Ready, not terminating, no ADR-036 hold, `< spec.replicas`), else the lowest eligible ordinal; no return-to-home; no eligible pod leaves the selector where it is. Condition `SingleWriterSelected` (`Selected` / `NoEligibleWriter` naming why each pod was passed over). Composes with rotation `PurgeOnly`; with `PurgeAndWrite`/`WriteOnly` refused as `WriteEndpointDeclaredTwice`, judged on the declaration. Off widens `<name>-write` to the fleet (`retireWriteService`). Per site. Code `singlewriter.go`, envtest `singlewriter_envtest_test.go`, e2e `single_writer_test.go`; guide `docs/WRITE-ENDPOINT.md` |
| `spec.tuning.writeTimeout` | `*metav1.Duration` | slapd's `olcWriteTimeout`, **converged live** on every pod, RW and RO, no restart (ADR-024 R1, ADR-056 decision 5). Unset = attribute absent (a bootstrapped literal `0` is the same state and left alone); clearing deletes it live. Whole seconds ≥ 1s via struct-level CEL; a value past admission that cannot be written is logged, the pod not written. **No default, no recommended value** (global: closes any connection whose pending write waits longer). The lever for slapd's pause freeze (ADR-052, measurements in ADR-002's 2026-12-06 amendment and `docs/SLAPD-BEHAVIOUR.md`). e2e `write_timeout_test.go`. `olcIdleTimeout` has no field |
| `spec.accesslogPurge.interval` | `*SlapdAccesslogPurgeConfig` | **Form A** of the accesslog purge schedule (ADR-024 R6): one interval, every pod purging together. Unset = the operator's **24h** default, which is what the old two-token `"7+00:00 1+00:00"` spelled. **Mutually exclusive with `spec.rotation`** (form B, which derives the interval as `replicas × slotLength` and staggers the pods) — setting both is REFUSED with `RotationConfigured=False/ScheduleDeclaredTwice`, never silently preferred, and the default interval stays in force meanwhile. `metav1.Duration` with a struct-level CEL grammar rule (controller-gen drops field markers on one) |
| `spec.replication.replicasPerPeer` | `*int32` | Cluster-wide default for `externalPeers[].replicasPerPeer`, and the only form a mesh cluster can reach (`externalPeers` is derived under `meshRef`). **Only 1 is accepted today**: above 1 (here or per peer) the operator withholds the cluster's stanzas as `ReplicasPerPeerUnsupported` (ADR-031 decision 9) until ADR-032 replaces the field; the cross-site link redundancy it was added for (ADR-028 amendment 2026-09-28) is ADR-032's job |

Database-level config (ACLs, schemas, indices, replication per-DB) is declared on `SlapdDatabase` and `SlapdSchema` CRs. Per-DB tunables (`maxSize` — recreate-only, slapd segfaults on live modify; `sizeLimit`/`timeLimit`/`limits` default unlimited; checkpoint, `noSync`, `envFlags`, `accesslogPurge.{enabled,retention}` — **ADR-024 R6: `olcAccessLogPurge` is one directive with THREE owners and is decomposed accordingly.** The database declares only what it KEEPS (`retention`, default `168h`; `enabled: false` is the "never purge, keep forever" opt-out that replaced the `"none"` sentinel and sits beside the ACTION so that false cannot read as "purge everything"). WHEN the purge runs is the CLUSTER's — `spec.accesslogPurge.interval` or `spec.rotation` — so there is no declared interval to refuse, no withhold, and no way for a database to end up unpurged. A two-token legacy string is REFUSED, never reinterpreted — and that refusal covers a NEW apply only: a `SlapdDatabase` **already stored** under the string schema is an upgrade hazard, because the typed LIST fails for the whole result set (cluster-wide) and the operator's cache never syncs, so one un-rewritten CR in any namespace stops `SlapdDatabase` reconciliation everywhere. Clear the field before upgrading; measured and written up in `docs/UPGRADING.md` and `docs/TUNING.md`. An unusable `retention` is reported (`RetentionNotUsable`) and the operator's default written anyway, `syncprovCheckpoint`; `replication.syncprovSessionlogSource` admits only `Accesslog`/unset and `syncprovSessionlog` only unset — **not tunables** (ADR-056): the init container sets the journal source at every pod start, a stored refused value is reported as `TunablesConverged=False/SessionlogSourceUnavailable`) follow ADR-024's placement classes — see `docs/TUNING.md`.

**Status fields:** `phase` (Bootstrapping/Running/Degraded/Error/**Restoring**; `Bootstrapping` only before `formedAt` is set, `Degraded` when short after, also at zero — ADR-061), `formedAt` (the first time every desired RW pod was Ready; written once by `markFormed` under its own field manager `slaptain-formation`, blanked from the main status apply, never an input to any decision — ADR-061), `readyReplicas`, `replicas`, `readOnlyReadyReplicas`, `readOnlyReplicas`, `observedGeneration`, `replicationNetworkIPs` (discovered Multus IPs per pod), `externalPeerStatuses` (per-peer: `replicationState` Synced/Lagging/**PartiallyVerified**/Unreachable, `lagSeconds`, `lastChecked`, `discoveredProviders` — each a remote pod's StatefulSet `ordinal` plus the `address` it currently answers on, ordinal-ordered, ADR-031), `restore` (in-progress bootstrapFrom restore: sub-`phase`, `originalReplicas`, `databases` — ADR-014), `conditions` (including `ReplicationConverged` for local CSN convergence — `Unknown/TooFewPods` at one pod, ADR-008 — and `PodsResponsive`, which names any read-write pod that answered no LDAP at all this pass — pure observability, ADR-030; its `lastTransitionTime` is how long the pod has been silent; both written by `setCSNConditions` on every pass that reaches observation and by the TLS gate, `Unknown/NoPodsQueried` when the pass took no readings (fewer than `min(2, replicas)` Ready, no database), absent with replication off; and `WriteEndpointRotating`, which names the pod `<name>-write` selects and when it moves next — observation only, present only while `spec.rotation` is on, ADR-037; and `SingleWriterSelected`, the pod `<name>-write` selects under `spec.singleWriter` or why no pod was eligible, present only while it is on, ADR-055).

**CSN convergence is judged per database** (ADR-008 amendment 2026-09-14). A `contextCSN`
vector belongs to one database on one pod and is only comparable to the same database's
vector elsewhere; `ReplicationConverged` is the AND over databases (`CSNsMatch` /
`CSNsDiverged` naming the database / `CSNQueriesIncomplete` when a pod×database pair could
not be read — unreadable evidence never counts toward True). `PartiallyVerified` is the
cross-site counterpart: everything comparable is current, but at least one database yielded
no readable contextCSN on one side of the comparison (`lastError` names the databases).
**Either side** — a missing LOCAL baseline is the same absence as a peer that would not
answer, and it used to read `Synced` because a zero baseline made every remote CSN look
ahead and the remote-ahead clamp zeroed the lag (ADR-008 amendment 2026-10-06). The one
asymmetry is deliberate: a peer answering with no CSN while we hold a baseline is a measured
deficit and stays `Lagging`. The peer check is no longer skipped when local reads fail, so a
site can no longer publish `connected: false` for a peer it never contacted.

**Reconcile order (SlapdCluster controller):**
1. Fetch `SlapdCluster` — NotFound → return nil (deleted)
2. `reconcileSecret` — create `<name>-config-password` (plaintext `root-password`, create-only); or read from `spec.ldap.cnConfigCredentials.secretName`
3. `reconcileHeadlessService` — `<name>-headless`, `clusterIP: None` (SSA patch)
4. `reconcileClusterIPService` — `<name>` (bare name), ClusterIP (SSA patch)
4a. `reconcileDatabaseDirsConfigMap` — `<name>-database-dirs`, the per-database LMDB directory lists (`data-dirs` + `accesslog-dirs`) the init container reads at pod start (SSA patch)
4b. `retireStartupConfigMap` — deletes a leftover `<name>-startup-config` (ADR-034's table, retired by ADR-056) when this SlapdCluster controls it; found by a cached List on the cluster label
4c. `reconcileWriteService` — `<name>-write`, driven by ONE of two policies (`writeEndpointDriverFor`): ADR-055's single writer (`reconcileSingleWriter`: read the current selector, `singleWriterTarget`, SSA patch, no requeue), or the rotating write endpoint (ADR-037, below); both declared = `WriteEndpointDeclaredTwice`, the Service untouched; neither = `retireWriteService`. Rotation path: Reads `time.Now()` ONCE for the pass and threads it into the pure grid; lists pods for per-pod readiness; `writerSlot` (= `rotationSlot` read at `now + leadTime`) → `writeTarget` → SSA patch. Returns the time to the next WRITER MOVE (`nextWriterMove` — one `leadTime` before the next slot boundary, which is the boundary itself when no lead is set), merged into the pass's `RequeueAfter` at the END (`requeueAfterFor`) — the steady-state requeue is gated on `spec.replication.enabled`, so a rotation requeue returned inside that branch would silently never fire on a non-replicated cluster
5. `reconcileStatefulSet` — `serviceName: <name>-headless`; mounts the directory-list ConfigMap into the init container **by name**, so the pod template is invariant under the database set; provisions `volumeClaimTemplates` for config/data/accesslog (persistence is mandatory per ADR-013) (SSA patch)
5a. `reconcileReadOnlyHeadlessService` — `<name>-readonly-headless`, `clusterIP: None` (skipped when `readReplicas=0`)
5b. `reconcileReadOnlyService` — `<name>-readonly`, ClusterIP (skipped when `readReplicas=0`)
5c. `reconcileReadOnlyStatefulSet` — second StatefulSet for RO consumers: no accesslog, `LDAP_READONLY_REPLICA=true` (skipped when `readReplicas=0`)
6. Observe StatefulSet → update `status.phase`, `readyReplicas`, `externalPeerStatuses`, conditions (SSA patch on status subresource)
7. One `RequeueAfter` for the pass (`requeueAfterFor`): the sooner of the controller's own cadence — 10s until Running, then the 60s CSN tick, which is **gated on `spec.replication.enabled`** so a Running standalone cluster asks for nothing — and the rotation's next slot boundary. Merged rather than branched: a rotation requeue returned inside the replication gate rotates replicated clusters and silently never rotates the others

**Note:** Bootstrap, ACL management, schema management, and replication configuration have moved to the `SlapdDatabase` and `SlapdSchema` controllers (see ADR-004).

**Service naming (Bitnami convention):**
- Headless: `<name>-headless` — used by StatefulSet for pod DNS (`<name>-0.<name>-headless.ns.svc`)
- ClusterIP: `<name>` — client-facing, maps standard ports 389→1024 and 636→1025
- This ensures `SLAPD_HOST=slapd` resolves the same way for every deployment of the chart
- Write endpoint: `<name>-write` — one pod, driven by `spec.singleWriter` (ADR-055, sticky) or by `spec.rotation` (ADR-037, rotating), never both; present only once one of them has been on. The rotating case: the pod ADR-037 says to send WRITES to, present only once `spec.rotation` has been
  turned on; same ports and `spec.service.type` as `<name>`
- The `slapd` chart is itself named `slapd`, so `helm install slapd ./charts/slapd` → fullname `slapd`

**Owned resources:** StatefulSet, Service (×2, or ×3 once `spec.rotation` or `spec.singleWriter` has been on — `<name>-write`), Secret, ConfigMap (`<name>-database-dirs`), PersistentVolumeClaim — all get `SetControllerReference`. The SlapdDatabase controller additionally owns the short-lived mkdir Jobs (`<pod>-mkdir-<hash>`), reaped per ADR-018.

**Known gotcha:** `kubebuilder init` requires `--skip-go-version-check` on Go 1.26 (version string not recognized). `kubebuilder create api` does not accept this flag and works without it.


## Makefile Targets (operator/)

| Target | Effect |
|---|---|
| `make generate` | Regenerate `zz_generated.deepcopy.go` |
| `make manifests` | Regenerate CRD YAML and RBAC `role.yaml` |
| `make run` | Run operator locally against current kubeconfig |
| `make install` | `kubectl apply` the CRD |
| `make build` | Compile the manager binary |


## Reconcile Loop Debugging

`docs/reconcile-loop-fixes.md` is a log of bugs found and fixed in the operator's reconciliation
loop. When debugging reconcile loop issues, **check this file first** — the issue may match a
previously fixed pattern. After fixing a new reconcile loop bug, **update the log** with the
symptom, root cause, why it was hard to spot, and the lesson learned.


## Credential & Password Architecture

**Design principle:** The operator manages Kubernetes objects. When it needs to interact with
slapd directly (monitoring, topology changes), it connects over the network using go-ldap with
credentials from a Secret — the same pattern as every database operator (Percona, CloudNativePG,
Strimzi). No kubectl-exec, no sidecar indirection.

**Why not SASL EXTERNAL over ldapi socket?** The ldapi socket lives inside the slapd pod's
filesystem namespace. The operator is a separate pod and cannot access it. A sidecar sharing the
socket was considered but rejected: it trades a narrow RBAC permission (read one Secret) for a
broader one (pod exec or an unauthenticated network endpoint), which is strictly worse from a
security perspective.

That rejection is about the *operator*. A sidecar is a different case and ADR-033 Surface 3
adopts it: a container inside the pod reaches the socket through the shared `/run/openldap`
emptyDir and binds SASL EXTERNAL with no credential at all, and `cn=Monitor`'s ACL grants
read to any peercred identity (`dn.children="cn=peercred,cn=external,cn=auth"`).

**OpenLDAP credential types:**

| Credential | What it controls | Stored as |
|---|---|---|
| Config admin (`cn=admin,cn=config`) | `cn=config` database: schemas, ACLs, replication topology, TLS settings | SSHA hash in `cn=config` |
| Data admin (`cn=admin,<suffix>`) | Data tree: full bypass of ACLs on the data database | SSHA hash in data DB config |

These are independent. Config admin access does not inherently grant data access (though it can
change ACLs to open it up).

**Credential requirements per phase:**

| Consumer | What it needs | Format | Phase |
|---|---|---|---|
| slapd-init (init container) | Config admin password | Plaintext (hashed at runtime by `slappasswd`) | 1+ |
| SlapdDatabase controller: bootstrap | Data admin password | Plaintext | Implemented |
| SlapdDatabase controller: ACL management | Config admin password | Plaintext | Implemented |
| SlapdSchema controller: schema management | Config admin password | Plaintext | Implemented |
| SlapdDatabase controller: replication | Config admin password | Plaintext | Implemented |
| Operator: CSN lag monitoring | Read-only access to `contextCSN` / `cn=monitor` | Plaintext (monitoring DN) or anonymous | Future |
| Consumer init: syncrepl bind | Replication bind password | Plaintext | Implemented |

**Secrets layout:**

| Secret | Contents | Created by | Scope |
|---|---|---|---|
| `<name>-config-password` | `root-password` (plaintext, cn=config admin) | SlapdCluster controller (auto-generated) or user (`spec.ldap.cnConfigCredentials.secretName`) | Operator SA: schema, ACL, replication, and topology management on cn=config |
| `<dbname>-credentials` | `root-password` + `replication-password` (plaintext, per-database) | SlapdDatabase controller (auto-generated) | Init container + operator: data DB bootstrap, syncrepl bind |
| `slapd-test-passwords` | `readpw-<user>` (plaintext, one key per readpw account) | Standalone Secret in `tests/resources/` | Testing only; e2e tests bind as readpw users to verify ACLs |

**Production scope:** The operator provides a correctly configured, healthy LDAP endpoint.
Directory content (OUs, users) beyond what SlapdDatabase seeds is the user's responsibility.

**OpenLDAP replication vs Redis — why the operator is simpler:**
- Delta-syncrepl is pull-based: consumers connect to the provider, provider has no consumer registry.
- No built-in leader election or failover protocol (unlike Redis Sentinel).
- Topology is static configuration in `cn=config`, not a dynamic protocol.
- Adding a consumer = configure it on the consumer side; provider needs no changes.
- The operator's role is configuration management and monitoring, not real-time failover coordination.


## Replication architecture (the Phase 2 design record)

Written when N-way multi-master was built; the current rules are in ADR-003, ADR-019, ADR-027, ADR-031 and ADR-038.

### Architecture Decision

**N-way multi-master (mirrormode), not single-provider + dynamic leader election.**

All replicas are symmetric peers: every pod is simultaneously a syncrepl provider AND consumer.
There is no permanent "primary." This design was chosen over "elect pod-0 as provider" because:

1. Pod-0 failure is handled gracefully — no pod is special at runtime.
2. No runtime topology reconfiguration when a pod fails or recovers.
3. StatefulSet's built-in ordered rollout provides bootstrap sequencing for free — no custom
   leader election mechanism needed.
4. OpenLDAP mirrormode is the standard production HA configuration; it handles concurrent writes
   via CSN-based conflict resolution.

"Proper leader election" in the original decision means: *do not hardcode pod-0 as the permanent
provider*. N-way multi-master achieves this without a Kubernetes Lease or sidecar agent.

### Per-Replica Components (when replication enabled)

Each pod has three databases and two overlays:

| Component | Path | Purpose |
|---|---|---|
| Data DB (`olcDatabase={1}mdb`) | `/data` (existing) | LDAP data; unchanged from Phase 1 |
| Accesslog DB, one per replicated data DB (`cn=accesslog-<dbname>`) | `/accesslog/<dbname>` | Delta-syncrepl change journal, indexed `entryCSN,objectClass,reqEnd,reqResult,reqStart,reqDN eq` (converged on every reconcile). **Never shared between databases** — ADR-019 |
| `overlay accesslog` on data DB | — | Writes every change to *that database's own* accesslog DB |
| `overlay syncprov` on each accesslog DB | — | Exposes that change journal to peers |
| `overlay syncprov` on data DB | — | Required for initial full sync |
| `olcMirrorMode: TRUE` on data DB | — | Enables N-way multi-master writes |
| `olcSyncrepl` (N-1 entries) | — | One syncrepl entry per peer pod |

### Bootstrap Sequencing

StatefulSet ordered rollout (`podManagementPolicy: OrderedReady`, the default) provides the
necessary ordering at no extra cost:

- Pod-0 starts first; init container bootstraps standalone config, then adds accesslog, syncprov,
  and syncrepl entries pointing to all peers (pods 1..N-1). Those connections fail until peers
  exist — delta-syncrepl retries silently.
- Pod-1 starts after pod-0 is Ready; connects to pod-0, performs initial full sync, then becomes
  a fully equal replica.
- Pod-N-1 starts after pod-N-2 is Ready; same pattern.

After all pods are up, every pod replicates from every other pod. No pod retains special status.

### PVC Changes (breaking change from Phase 1)

Phase 1 used **shared named PVCs** (`<name>-config`, `<name>-data`) — only works for 1 replica.
Phase 2 switches to **StatefulSet `volumeClaimTemplates`** for per-pod PVCs:

| Template name | Resulting PVC for pod N | Path |
|---|---|---|
| `config` | `config-<name>-<N>` | `/config` |
| `data` | `data-<name>-<N>` | `/data` |
| `accesslog` | `accesslog-<name>-<N>` | `/accesslog` (**new**); per-database journals live in `/accesslog/<dbname>` |

The `reconcilePVCs` controller step is **removed**; PVC lifecycle is managed entirely by the
StatefulSet. Breaking change for Phase 1 deployments (PVC names change). Acceptable at v1alpha1.

### Replication Credentials

The replication bind password is stored in the `<dbname>-credentials` Secret alongside the
data admin password (per-database):

| Secret | Key | Used by |
|---|---|---|
| `<dbname>-credentials` | `replication-password` | Init container: syncrepl bind password; SlapdDatabase controller: converges `cn=repl-<dbname>,cn=slaptain-auth` on every pod |

The SlapdDatabase controller generates a random `replication-password` when creating
`<dbname>-credentials`. It never rewrites it — but since ADR-027 the Secret is the single
source of truth and **you may rotate it**: change the key and the operator converges the
node-local identity entry and every stanza's `credentials=` on every pod (worst case is the SlapdDatabase resync floor of 5 minutes — a Secret is not a
watched object, so nothing reacts to it sooner; measured 21 s on a four-pod lab
where a tick happened to be pending).

**Replication bind DN: `cn=repl-<dbname>,cn=slaptain-auth`** (ADR-027) — an entry in a
per-pod, never-replicated authentication database, written and *converged* by the
SlapdDatabase controller from the Secret. Every syncrepl stanza (in-cluster, external and
read-only), the operator's CSN monitoring, the backup controller's source-CSN read and the
ADR-025 suffix probe bind as it.

It is the **only** replication identity. The pre-ADR-027 `cn=replication,<suffix>` — an entry
in the *replicated data tree*, create-only, so a rotation never changed its password — was
retired at ADR-027 migration step 4: the operator neither creates it nor grants it anything
(`olcAccess`, `olcLimits`), and the restore preflight's replication-password check, which
existed only because that entry was restored data, went with it (ADR-014 amendment
2026-12-01). On a cluster that predates step 4 the entry remains, because deleting it is a
write into replicated state the operator does not own (ADR-026 R2); ungranted, it is inert,
and deleting it by hand is the documented optional cleanup (`docs/UPGRADING.md`). Step 4
requires every peer to run v0.1.1 or later, and no `externalPeers[].bindDN` may pin the
legacy DN of a slaptain peer — such a bind still succeeds and then reads nothing.

### slapd-init Changes for Phase 2

Post-ADR-004, the init container handles **cn=config infrastructure only**. Anything that
lives in the data tree or references a specific data database is the SlapdDatabase
controller's responsibility.

Init container, gated on `LDAP_REPLICATION_ENABLED=true`:
- Load `accesslog` and `syncprov` modules.
- Create the per-database accesslog backing directories `/accesslog/<dbname>` from the mounted
  directory-list ConfigMap (`back-mdb` does not create `olcDbDirectory`). The log **databases** themselves, their syncprov
  overlay and their ACLs are the SlapdDatabase controller's job — see ADR-019 and ADR-020.
- Skip accesslog setup entirely when `LDAP_READONLY_REPLICA=true` (RO pods don't produce changes).

SlapdDatabase controller, per data database, when `spec.replication.deltaSync=true`:
- Add `overlay accesslog` and `overlay syncprov` to the data DB (`ensureReplicationOverlays`).
- Set `olcMultiProvider: TRUE` on the data DB (the OL 2.5+ rename of `olcMirrorMode`).
- Write N-1 in-cluster `olcSyncRepl` stanzas plus external peer stanzas (see ADR-003).
- Converge `cn=repl-<dbname>,cn=slaptain-auth` in the node-local auth database on every pod
  (`reconcileAuthIdentity`, ADR-027) — and **withhold the stanzas above** until every RW pod
  has it, since a provider lacking the entry rejects every consumer that binds as it.
- Prepend one ACL granting that identity read-all (see reconcile-loop-fixes.md:
  "User ACLs block userPassword replication"), plus the matching `olcLimits` exemption — a
  granted identity without its own limits value caps at slapd's default 500 entries
  (ADR-020 amendment). Nothing in the data tree is written for replication (ADR-027 step 4).

Peer URL template: `ldaps://<name>-<ordinal>.<headless-svc>.<ns>.svc.cluster.local:1025`

Pod ordinal is read from the hostname: `${HOSTNAME##*-}` (last segment of StatefulSet pod name).

RID scheme (ADR-031, lives on SlapdDatabase.spec.replication.ridSegment): a RID is a
coordinate, `rid = 1 + segment·(P+S) + offset`, where the segment names the database and
the offset names the provider — a pod ordinal at the local site, or a peer site's declared
index. The segment is DECLARED and unique per cluster; the operator refuses a collision
rather than assigning one, and the charts refuse to render one.

### Read-Only Replicas

When `spec.readReplicas > 0` (requires `replication.enabled=true`), the operator creates a
second StatefulSet `<name>-readonly` with pure consumer pods. These pods:

- Consume from **all RW masters** via delta-syncrepl (no single point of failure).
- Do **not** run `accesslog`, `syncprov`, or `mirrormode` — they never accept writes.
- Have their own headless service (`<name>-readonly-headless`) and ClusterIP service (`<name>-readonly`).
- Use label `app.kubernetes.io/instance: <name>-readonly` to separate from RW pods.
- Have no accesslog volume or PVC (only `config` + `data`).
- The init container receives `LDAP_READONLY_REPLICA=true`; `LDAP_REPLICAS` and `LDAP_CLUSTER_HEADLESS_SVC` point to the **RW** headless service.
- ACLs are applied to RO pods the same way as RW pods (cn=config is node-local).
- Status fields: `readOnlyReadyReplicas`, `readOnlyReplicas` (informational; do not affect phase).


## cn=config Architecture Note

`cn=config` is **node-local** — it is never replicated between pods. Each pod has its own
independent copy stored in the `/config` PVC. This affects anything that lives in
`cn=config`: ACLs (`olcAccess`), schemas, overlays, and syncrepl stanzas.

The operator manages cn=config state by connecting to each pod individually via the headless
service DNS (`<name>-<N>.<name>-headless.<ns>.svc.cluster.local`). ACLs are declared on
`SlapdDatabase` CRs and applied to every pod by the SlapdDatabase controller. Schemas are
declared on `SlapdSchema` CRs and applied by the SlapdSchema controller. Both use the same
per-pod pattern: connect via headless DNS, compare current state, modify if different. See
ADR-002 and ADR-004.
