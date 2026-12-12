# CLAUDE.md

## Project: slaptain (Kubernetes OpenLDAP Operator)

**Repository:** [github.com/chuck-chuck-chuck-net/slaptain](https://github.com/chuck-chuck-chuck-net/slaptain)

### Objective
Create a Kubernetes operator for a multi-master replicating OpenLDAP (slapd) cluster.
Decision drivers: functionality, performance, scalability first. Security hardening (rootless,
distroless, read-only root FS) as secondary goal — pursued where it doesn't compromise the primary drivers.

### Requirements & Constraints
- **Image:** Rootless, distroless. Debian/glibc base (not Alpine/musl — glibc required for
  production performance and compatibility at scale).
- **Architecture:**
    - **Multi-Site:** Setup spans multiple physical sites.
    - **Per-Site HA:** Each site must be autonomous and highly available internally (local K8s cluster).
    - **Cross-Cluster Replication:** Data must replicate between independent K8s clusters.
- **Platform:** Kubernetes (separate clusters per site).
- **Security:** Rootless execution (UID/GID 1024), no privilege escalation, read-only root FS.

---

### Implementation Status

- [x] slapd runtime image: Debian trixie-slim build → `gcr.io/distroless/base-debian13` (`images/slapd/Containerfile`).
- [x] slapd-init image: Debian trixie-slim, full shell environment for bootstrap (`images/slapd-init/Containerfile`).
- [x] Bootstrap logic with `slaptest` conversion (`images/slapd-init/bootstrap.sh`).
- [x] ~~Helm Chart for standalone deployment~~ — **removed in 0.2.0.** The pre-operator `charts/slapd` spoke the pre-ADR-004 init contract (`LDAP_DOMAIN_DC`, `LDAP_ADMIN_PW`, `/ldap-config`, `/ldap-data`, no `DATABASE_DIRS`) and bootstrap.sh reads none of it, so it produced a slapd with `cn=config` and no data database at all. `charts/slapd` is now the SlapdCluster chart (formerly `slapd-cluster`). An operator-free single slapd would be a new feature: a standalone data-DB bootstrap plus e2e coverage.
- [x] **Kubernetes Operator — Phase 1** (`operator/`): standalone single-replica StatefulSet managed by a kubebuilder controller. e2e: 33/33 green.
- [x] **Operator Phase 2**: N-way multi-master delta-syncrepl; operator-orchestrated bootstrap; per-pod `volumeClaimTemplates`; replication credential management. e2e: pending.
- [x] **Operator Phase 3**: cross-cluster replication via `ExternalPeers`. Operator owns all syncrepl configuration (in-cluster + external). See ADR-003. **TLS posture, stated precisely (verified 2026-09-14):** consumers verify the provider against a distributed CA (`tls_cacert`), relaxed to `tls_reqcert=allow` for IP-addressed peers (ADR-007). It is NOT mutual: `olcTLSVerifyClient` is never set, so slapd never requests a client certificate — the `tls_cert`/`tls_key` presented on external-peer stanzas are not verified by anything. Peer *authentication* is the simple bind, not the certificate. Cert-based peer auth (SASL EXTERNAL) is considered and deferred in ADR-027.
- [x] **`cn=Monitor` on every pod** (ADR-033 Surface 3, milestone S3-a, 2026-10-08): operator-converged monitor database with a constant ACL. e2e green on a three-site mesh.
- [x] **Exporter sidecar** (ADR-033 Surface 3, S3-c, 2026-10-09): `spec.monitoring.enabled` (opt-in) adds the `slapd-exporter` sidecar — our own generic slapd exporter, curated and correctly typed `openldap_*` families (counters `_total`, gauges as gauges, `openldap_up`) plus `openldap_mdb_*` LMDB fill (ADR-033 decision 4, revised 2026-10-11: upstream/mixin-compatible names withdrawn) — on every RW and RO pod, SASL EXTERNAL over ldapi, no credential. Its own Go module (`exporter/`), image (`slapd-exporter`) and version line (git tags `exporter/vX.Y.Z`, ADR-033 decision 4 "Packaging", 2026-10-11): the operator defaults `spec.images.exporter` to a compiled-in exporter release (`exporterDefaultVersion`, 0.0.1) with the repository derived like slapd/slapd-init, and passes no command or arguments, so an operator upgrade rolls nothing through the sidecar. Opt-in rolls each StatefulSet exactly once; full mesh suite 87/0 with it on. Scraped site-locally by an opt-in PodMonitor in charts/operator (`slapdPodMonitor.enabled`, S3-d, live on three sites 2026-10-09).
- [x] **S3 backup/restore** (ADR-014): `SlapdBackup` (on-demand) + `SlapdScheduledBackup` (cron + retention) → gzipped `slapcat` LDIF to S3 via co-located Jobs; `SlapdDatabase.spec.bootstrapFrom` restores into a fresh DB via a cluster-coordinated scale-to-0 → offline `slapadd` → scale-up machine. e2e green on t3e (versitygw S3 target). See `docs/BACKUP.md`.

---

### Repository Layout

```
.
├── Makefile                        # Root build targets (see Makefile Targets below)
├── CHANGELOG.md                    # Per-tag release notes; publish.yml prepends the matching `## v<tag>` section. No section = a release with no notes
├── .github/workflows/              # CI: test / lint / codeql / security on every push; publish-main (sha-<hash> images
│                                   # on main) and publish (v* tag → images, charts, slctl binaries, CRD bundle, release);
│                                   # publish-dev / cleanup-dev: branch-tagged images for PRs labelled `dev images` (ADR-046)
├── hack/verify-generated.sh        # The generated-files drift check behind `make verify-generated`
├── lab.yaml.sample                 # Lab config schema for tests/e2e.sh (real lab.yaml is gitignored)
├── CLAUDE.md
├── docs/
│   ├── BOOTSTRAP.md                # Cluster bootstrap internals (init container + operator phases)
│   ├── DEVELOPMENT.md              # Dev guide: prerequisites, builds, operator loop, e2e cycle, debugging
│   ├── ONBOARDING.md               # Team onboarding: LDAP concepts, operator model, credential model
│   ├── demo/                       # Copy-paste walkthrough (deploy, scale-up, backup, restore) + its manifests
│   ├── MIGRATION-PLAN.md           # Phased plan for replacing a legacy OpenLDAP with slaptain
│   ├── MIGRATION-LEGACY-SOURCE.md  # Source-side (legacy slapd) prep for hot migration
│   ├── BACKUP.md                   # S3 backup/restore user guide (ADR-014)
│   ├── SLAPD-BEHAVIOUR.md          # USER guide (ADR-052): what slaptain inherits from slapd — each behaviour, why slapd does it, and whether slaptain configures, documents or (experimentally) mitigates it
│   ├── MONITORING.md               # What slaptain exposes to Prometheus (both surfaces), the measured join keys, and what it still cannot tell you (ADR-033)
│   ├── VERSIONING.md               # Where the `v` goes: git tags only; images/charts/appVersion bare
│   ├── VERIFYING-IMAGES.md         # USER guide (ADR-054): cosign verify with the workflow identity, the SBOM and provenance of a pulled image, pinning by digest
│   ├── ITS-9398-REPRODUCTION.md    # Upstream-facing: the permanent stale-cookie loop on 2.7.1, in pure slapd terms
│   ├── ITS-9398-HANDLING.md        # How the ecosystem copes (it doesn't), and our 8 mitigation options
│   │                               #   its9398/repro.sh = podman 2-node repro (upstream-facing);
│   │                               #   its9398/its9398.sh = diagnose|heal|break against a slaptain mesh
│   ├── its9398/                    # Runnable repro + controls: write, write, SIGKILL, start (podman; no k8s)
│   ├── TLS.md                      # Certificates: where they come from, and how clients come to trust them (ADR-029)
│   ├── TUNING.md                   # Tuning & sizing guide: defaults, placement classes, lab→prod sizing (ADR-024). Owns WHERE each half of olcAccessLogPurge lives and the string→object migration; points at PURGE-ROTATION.md for everything operational
│   ├── WRITE-ENDPOINT.md           # USER guide (ADR-055): the single writer — `spec.singleWriter`, how the writer is chosen and moves, the re-dial contract, per-site scope, composing with the rotation
│   ├── PURGE-ROTATION.md           # USER guide (ADR-037): the client-side precondition FIRST, then how to turn the rotation on, the sizing arithmetic (capacity condition, P = w·n·t/r, the lead window τ < d < t − P and how it closes as the write rate rises), what to observe, and the limits
│   ├── PLACEMENT.md                # USER guide (ADR-043): where a cluster's pods land. The generated per-fleet spread and why `ScheduleAnyway`; the `DoNotSchedule`-plus-bound-local-PV deadlock; absent (generated default) vs `[]` (none) and why that needs a `*[]T`; and why cross-fleet separation is NOT expressible as a spread, with its `N >= n_w + n_r` bound
│   ├── DEBUG-IMAGES.md             # slapd:<tag>-debug / -asan: diagnostic image variants for heap corruption
│   ├── OPENLDAP-VERSIONS.md        # Dual 2.7/2.6 image pairs, tag scheme, 2.6→2.7 migration runbook (ADR-021)
│   ├── BACKUP-PLAN.md              # ADR-014 implementation breakdown (phases)
│   ├── PURGE-ROTATION-PLAN.md      # ADR-037 implementation breakdown: per-pod purge phases + the rotating write endpoint
│   ├── AUTHORSHIP-GATE-PLAN.md     # ADR-036 implementation breakdown: born read-only, witnesses, init/restore stamps, the hand release
│   ├── RELEASE-PLAN.md            # 0.4.0 and the three releases after it: what ships when, what blocks what, and the branches still unmerged (written 2026-10-22, NOT executed)
│   ├── MULTI-SITE.md               # USER guide: the mesh model, the invariants, a multi-site install (ADR-028)
│   ├── MESH-PLAN.md                # ADR-028 implementation breakdown (7 phases, all landed)
│   ├── IMAGE-SUPPLY-CHAIN-PLAN.md  # ADR-054 implementation breakdown: dpkg records + SBOM gate, attestations + signing in CI, the user docs
│   ├── WATCH-NAMESPACES-PLAN.md    # ADR-053 implementation breakdown: watched namespaces, generated chart RBAC
│   ├── BACKLOG.md                  # Cross-cutting tech debt (e.g. lint debt, e2e framework gaps)
│   └── adrs/
│       ├── adr-001-double-reconcile-runs.md
│       ├── adr-002-cn-config-node-local-operator-managed.md
│       ├── adr-003-operator-owns-syncrepl.md
│       ├── adr-004-multi-resource-crd-architecture.md
│       ├── adr-005-slapddatabase-cleanup-policy.md
│       ├── adr-006-schema-lifecycle.md
│       ├── adr-007-multus-replication-network.md
│       ├── adr-008-csn-monitoring-credentials.md
│       ├── adr-009-slapduser-lifecycle.md
│       ├── adr-010-replication-modes.md
│       ├── adr-011-hot-migration-topology.md
│       ├── adr-012-seed-and-lifecycle.md
│       ├── adr-013-defer-hot-database-management.md
│       ├── adr-014-s3-backup-restore.md
│       ├── adr-015-cluster-dns-domain.md
│       ├── adr-016-pod-routed-cross-cluster-replication.md
│       ├── adr-017-bare-integer-serverid.md
│       ├── adr-018-pvc-deletion-leases.md
│       ├── adr-019-per-database-accesslog.md
│       ├── adr-020-accesslog-access-control.md
│       ├── adr-021-openldap-2.7-dual-images.md
│       ├── adr-022-syncprov-sessionlog.md
│       ├── adr-023-rolling-replacement.md
│       ├── adr-024-tunable-placement.md
│       ├── adr-025-single-creator-seed-glue-suffix.md
│       ├── adr-026-shared-cn-config-state.md
│       ├── adr-027-node-local-replication-identity.md
│       ├── adr-028-mesh-scoped-vs-site-scoped.md
│       ├── adr-029-tls-on-by-default-and-legible-certs.md
│       ├── adr-030-readiness-means-slapd-answers.md
│       ├── adr-031-rid-coordinates.md
│       ├── adr-032-cross-site-link-count.md
│       ├── adr-033-three-monitoring-surfaces.md
│       ├── adr-034-startup-only-configuration.md   # superseded by ADR-056
│       ├── adr-035-adrs-conflict.md
│       ├── adr-036-authorship-recovery-gate.md
│       ├── adr-037-purge-off-the-write-path.md
│       ├── adr-038-delta-syncrepl-is-what-we-build.md
│       ├── adr-039-two-tiers-of-support.md
│       ├── adr-040-data-plane-image-identity.md
│       ├── adr-041-startup-volume-format-diagnosis.md
│       ├── adr-043-pod-placement.md
│       ├── adr-044-label-filtered-cache.md
│       ├── adr-045-data-db-syncprov-checkpoint.md
│       ├── adr-046-dev-images-from-branches.md
│       ├── adr-047-ci-architecture.md
│       ├── adr-048-slapd-open-file-limit.md
│       ├── adr-052-conservative-and-experimental-upstream-ownership.md
│       ├── adr-053-watched-namespaces.md
│       ├── adr-054-image-supply-chain.md
│       ├── adr-055-single-writer-endpoint.md
│       └── adr-056-journal-session-log-at-pod-start.md
├── charts/
│   ├── operator/                   # Helm chart for deploying the operator itself
│   │   ├── crds/                   # CRD YAML (synced from operator/config/crd/bases/ via make operator-manifests)
│   │   ├── files/manager-role.yaml # GENERATED copy of operator/config/rbac/role.yaml (make operator-manifests);
│   │   │                           # templates/clusterrole.yaml renders its rules from it (ADR-053)
│   │   └── templates/              # deployment, RBAC, serviceaccount, metrics, networkpolicy;
│   │                               # manager-rolebinding.yaml = one RoleBinding per `watchNamespaces` entry,
│   │                               # rendered INSTEAD of clusterrolebinding.yaml (ADR-053)
│   ├── slapd/                      # Helm chart deploying a SlapdCluster CR (operator required),
│   │                               # plus optional `databases:`/`schemas:` (empty by default)
│   ├── slapd-mesh/                 # Helm chart deploying a whole multi-site mesh: SlapdMesh + SlapdCluster
│   │                               # + databases + schemas, applied IDENTICALLY at every site (ADR-028)
│   └── slapd-toolkit/              # Persistent debug pod (ldap-utils, python3, ldap3) wired to operator-managed Secrets
├── images/
│   ├── openldap-deb/               # Vendored Debian packaging fork → OpenLDAP 2.7.1 .debs (ADR-021)
│   ├── slapd/Containerfile         # slapd runtime image (OpenLDAP 2.7.1; Containerfile.ol26 = legacy 2.6)
│   ├── slapd-init/Containerfile    # Bootstrap init container image (2.7.1; Containerfile.ol26 = legacy 2.6)
│   ├── slapd-toolkit/Containerfile # Toolkit image (ldap-utils, python3, pyyaml, ldap3)
│   ├── slapd-exporter/Containerfile # Exporter sidecar image (static binary, distroless/static; own version line)
│   └── operator/Containerfile      # Operator image (multi-stage, distroless/static; /manager only)
├── scripts/                        # Mesh bootstrap, all reading lab.yaml, all with --dry-run
│   ├── mesh-derive-topology.sh     # lab.yaml → the chart's mesh: block (pure; stdout)
│   ├── mesh-share-credentials.sh   # one credential set per database, IDENTICAL per site (ADR-008)
│   ├── mesh-establish-trust.sh     # a cert per site, then every site's CA to the others (ADR-007)
│   ├── mesh-authorize-peers.sh     # RBAC + one kubeconfig Secret per ordered site pair
│   ├── image-tag.sh                # the one tag derivation (main `v*` and `exporter/v*` streams), shared by Makefile and e2e.sh
│   └── branch-slug.sh              # a branch name as a dev image tag, shared by publish-dev.yml and cleanup-dev.yml (ADR-046)
├── monitoring/                     # Monitoring deployment inputs — off-the-shelf only (ADR-033 Surface 1)
│   ├── kube-state-metrics-values.yaml      # CRS config; applied IDENTICALLY at every site
│   ├── kube-prometheus-stack-values.yaml   # applied at EVERY site; that site's Prometheus scrapes only that site (ADR-033 2026-10-09)
│   ├── prometheus-rules.yaml               # alert rules; fuses differ per condition REASON
│   ├── gateway.yaml                        # Gateway API front door — ONE Gateway PER APP (a merged
│   │                                       # catch-all route splits requests across both backends)
│   ├── dashboards/slaptain-mesh.json       # Grafana dashboard (the JSON is the source of truth)
│   └── demo/                               # reversible fault injection; the parameter is substituted
│       ├── blackout.yaml                   # a site dark to inbound LDAP incl. its own operator (VERIFIED)
│       └── cut-inbound.yaml                # one-directional cut via CiliumNetworkPolicy (unverified)
├── exporter/                       # slapd exporter sidecar (own Go module: cmd/slapd-exporter, internal/slapdexporter) — knows slapd, never slaptain (ADR-033)
├── operator/                       # kubebuilder v4 Go operator (own Go module)
│   ├── api/v1alpha1/
│   │   ├── slapdcluster_types.go   # SlapdCluster CRD (+ Restoring phase, status.restore — ADR-014)
│   │   ├── slapddatabase_types.go  # SlapdDatabase CRD (+ bootstrapFrom, restoreApplied)
│   │   ├── slapdschema_types.go    # SlapdSchema CRD
│   │   ├── slapdmesh_types.go      # SlapdMesh CRD — the site inventory a SlapdCluster resolves meshRef against (ADR-028)
│   │   ├── slapdbackup_types.go    # SlapdBackup + SlapdScheduledBackup CRDs + shared S3StorageSpec (ADR-014)
│   │   ├── slapdscheduledbackup_types.go
│   │   └── zz_generated.deepcopy.go
│   ├── internal/controller/
│   │   ├── slapdcluster_controller.go
│   │   ├── slapdcluster_restore.go # bootstrapFrom restore state machine (ADR-014 Phase 5)
│   │   ├── slapddatabase_controller.go
│   │   ├── slapdschema_controller.go
│   │   ├── slapdbackup_controller.go        # on-demand backup → co-located Job
│   │   ├── slapdscheduledbackup_controller.go # cron + retention
│   │   ├── backup_job.go           # backup Job builder (slapcat→gzip→S3)
│   │   └── restore_job.go          # restore Job builder (download→wipe→slapadd)
│   ├── config/
│   │   ├── crd/bases/              # Generated CRD YAML
│   │   ├── rbac/role.yaml          # Generated RBAC ClusterRole
│   │   └── samples/
│   │       └── ldap_v1alpha1_slapdcluster.yaml
│   ├── cmd/main.go
│   ├── go.mod                      # module: github.com/chuck-chuck-chuck-net/slaptain/operator
│   └── Makefile                    # kubebuilder-generated (generate, manifests, run, …)
└── tests/
    ├── gencert.sh                  # TLS cert generation helper
    ├── values.slapd-persistent.yaml # SlapdCluster values for the PVC-backed fixture (the only supported config per ADR-013)
    ├── e2e.sh                      # Unified e2e orchestration (no ctx / N=1 → single-site; N≥2 → multi-site)
    ├── e2e-migration.sh            # Migration-scenario e2e (independent: slaptain + fake-prod topology)
    ├── freeze-watch.sh             # Watches a cluster's RW pods during a run; on a confirmed LDAP freeze (ADR-030) captures thread states, strace, gdb backtraces and a core before the pod is replaced
    ├── resources/
    │   ├── example/                # Open-source test fixtures (SlapdDatabase, SlapdSchema, Secrets)
    │   ├── versitygw.yaml          # Lean S3 server (Apache-2.0) for backup e2e — NOT minio
    │   └── lab/                    # Internal lab configuration (SOPS-encrypted secrets)
    ├── README.md                   # Test suite documentation (quick-start cycle at top)
    └── e2e/                        # Ginkgo e2e tests (go-ldap, client-go)
        ├── suite_test.go           # BeforeSuite: NodePort LDAP connect, rootDSE baseDN discovery, admin connect
        ├── helpers_test.go         # k8s/LDAP helpers (ldapSearch, ldapAdd, dialPodLDAP, …)
        ├── slapd_test.go           # StatefulSet, Service, PVC, passwords Secret checks
        ├── bootstrap_test.go       # SlapdDatabase Running checks
        ├── ldap_test.go            # Directory content: base structure (incl. per-pod base-DN visibility — glue suffix, ADR-025), user/group CRUD, ACL basics
        ├── readpw_test.go          # cn=config access; readpw user bind + ACL enforcement
        ├── readonly_test.go        # Read-only replica tests: data sync, write rejection
        ├── resilience_test.go      # Pod-restart resilience (warm restart labelled persistent-only; gated E2E_RESILIENCE=1)
        ├── dataloss_recovery_test.go # Pod loses its PVCs; replication restores DIT (ADR-012 case 2) + ITS#9398 no-storm assertion — **the gating claim here is stale**: it reads as if the storm were `-ol26`-only, and the ITS#9398 investigation established the bug is fixed in no release including 2.7.1 and master. Measured red on 2.7.1 at M5: 4563 stale-cookie lines on one pod after a PVC-loss recovery, limit 50. See `docs/ITS-9398-STORM-SIGNATURE.md`; the spec's own failure message carries the same stale premise. Reproduced twice more on a three-site mesh 2026-10-19 (2473 and 9237 lines). The oldest journal entry on the affected pod was the pod's own birth, so with a 2 d/7 d retention on a one-hour-old cluster the purge had never DELETED a single entry — and the storm reproduced identically with the purge rotation on and with a plain fleet-wide interval. **Resolved 2026-10-23 from source: a second route exists, and the purge is not involved.** A sweep that matches nothing writes nothing (`accesslog.c:679-691`, `:752` — `minCSN` and the deletes share one `if ( pd.used )`), so the two measurements never disagreed: `accesslog_response` adds a serverID to `minCSN` on the first logged write carrying it (`:2113-2159`, present in 2.6.10 and 2.7.1), with no sweep. The podman repro used a sweep because it had one. Mitigation returns to the log DB's `syncprov-checkpoint` (upstream's own ITS#9580 `FIXME` says so); the purge schedule — and therefore ADR-037's purge half — is a write-stall mechanism only (ADR-037 eighteenth amendment, `docs/ITS-9398-REPRODUCTION.md`)
        ├── migration_test.go       # Migration scenario (gated at registration time: E2E_MIGRATION=1)
        ├── external_replication_test.go  # Cross-cluster replication (gated: E2E_EXTERNAL_REPL=1)
        ├── backup_test.go          # SlapdBackup → S3 round-trip (gated: E2E_BACKUP=1, deploys versitygw)
        ├── restore_test.go         # bootstrapFrom restore into a fresh cluster + glue-artifact preflight rejection (ADR-025) (gated: E2E_BACKUP=1)
        ├── restore_replay_test.go  # in-place restore under replication: marker written to the backup's SOURCE pod, asserted present in the artifact + source-honesty status; stale accesslog delete must not replay (gated: E2E_BACKUP=1)
        ├── authorship_gate_test.go # ADR-036: a rebuilt pod-0 gets back the entries it wrote that only one peer held — the lag built with NetworkPolicies on three RW pods, a write tried on the rebuilt pod while it is held; once losing every volume, once only the data volume (Labels resilience, authorship-gate, authorship-stamp)
        ├── restore_authorship_test.go # ADR-036: a site restored in place while cut off from the other sites is held, refuses a write, and gets back the entries written after the artifact once the cut heals (Labels restore, restore-authorship, authorship-gate; gated E2E_BACKUP=1 and E2E_EXTERNAL_REPL=1; needs `faults:` in lab.yaml)
        ├── accesslog_test.go        # Per-database accesslog: structure, no cross-DB lost-sync, convergence, ADR-020 ACL
        ├── sessionlog_test.go       # ADR-022/ADR-056: every RW pod's data DB syncprov carries olcSpSessionlogSource naming its own journal and no olcSpSessionlog; none on accesslog DBs
        ├── monitor_sidecar_test.go   # ADR-033 S3-c: `exporter` container Running + Ready on every RW/RO pod; /metrics via the API-server pod proxy carries `openldap_up 1`, the exporter counters, one representative per curated family group, no `dn`-labelled upstream family, and openldap_mdb_* for every data (and, RW, accesslog) suffix (Labels monitor-sidecar, monitor; ungated; the fixture enables monitoring unless E2E_MONITORING=0)
        ├── tunables_test.go         # ADR-024 degrades/hygiene tunables: cn=config posture per pod (ungated); + Label "monitor" (ADR-033 S3-a): monitor DB on every pod RW+RO, node-local readers only, olmMDB* per mdb (red by design on an upgraded cluster until its pods restart), zero writes at rest (`monitor-at-rest`, 90 s)
        ├── overlay_tunables_test.go # ADR-024 R4/R5 converged overlay tunables (olcAccessLogPurge, olcSpCheckpoint) per RW pod per database; + Label "purge-rotation" (ADR-037): with `SlapdCluster.spec.rotation` on, every RW pod's olcAccessLogPurge must carry THREE fields, interval = replicas × slotLength, phase = ordinal × slotLength and **DISTINCT per pod**, all databases on one pod sharing that phase. The distinctness is the assertion the ADR's third amendment demands — a driver writing one phase for every pod looks identical from outside; proven by deploying exactly that mutation to a live cluster and watching the spec catch it. Skips when rotation is off (and the two-field spec skips when it is on). Plus the ADR-037 ninth-amendment regression guard, ungated and deliberately the WEAKEST assertion available: every replicated database on every RW pod carries *some* `olcAccessLogPurge`. It is the dissolved defect's negation — a database that ended up with no purge value at all, every pod, every site — costs one search per pod per database, and would have caught the outage
        ├── write_rotation_test.go  # ADR-037 Phase 4 (Labels purge-rotation, write-rotation): turns `spec.rotation` on with a 20s slot and restores it. `<cluster>-write` exists, selects exactly ONE RW pod and resolves to one ready address; the pod it names is NEVER the pod whose purge phase is current (the grid recomputed from time.Now(), sampled away from boundaries); the selector MOVES across a boundary; rotation off widens it to the fleet instead of deleting it. Plus the connection measurement: a throwaway NodePort mirror of the endpoint, the writing pod read out of each entry's entryCSN #sid#. A FRESH connection reaching the new target is asserted; a held connection staying on the old one is RECORDED — a Service does not re-wire an established flow, which is the documented precondition, not a defect. Plus the `leadTime` spec: with a lead set, a sample taken INSIDE the lead window (after `boundary−lead`, before the boundary) must already name the writer of the slot that has not begun — asserted against the unleaded answer by name, since an operator accepting `leadTime` and ignoring it looks like a perfectly healthy rotation
        ├── write_timeout_test.go    # ADR-056 decision 5 (Label write-timeout; ungated): sets `spec.tuning.writeTimeout: 60s` and reads `olcWriteTimeout: 60` back on every pod, RW and RO, with pod UIDs, restart counts and StatefulSet revisions unchanged; clears it and reads the attribute gone, again with no restart. Restarts nothing
        ├── scale_topology_test.go   # spec.replicas up/down must rewrite olcSyncRepl on every surviving pod WITHOUT replacing one: STS revision + pod UIDs unchanged, stanza count +/-1 (ungated, Label "scale-topology")
        ├── cleanup_policy_test.go   # ADR-005 cleanupPolicy: Delete tears a replicated DB (+ its accesslog DB) off EVERY pod; Retain leaves it; re-adoption (ungated, Label "cleanup-policy"; rolls the cluster per ADR-013)
        ├── scale_test.go            # many-entries fixture: 1200-entry seed + churn (gated: E2E_SCALE=1; knobs E2E_SCALE_ENTRIES/E2E_SCALE_CHURN)
        └── scaleup_test.go         # standalone → HA transition: schema/modules/serverID runtime convergence; each RW pod replaced exactly once by the ADR-056 session-log restart (pod-0 after pod-1 is up), StatefulSet revision unchanged, both pods source their journal (gated: E2E_SCALEUP=1)
```

---

### Image Details

- **Build tooling:** Plain Containerfile + `docker buildx bake` (`docker-bake.hcl`; the Makefile image targets are aliases, CI runs bake directly; apko dropped — only beneficial in the Wolfi ecosystem).
- **Supply chain** (ADR-054, `docs/VERIFYING-IMAGES.md`): images published from CI are an OCI index carrying an SPDX SBOM and SLSA provenance (`mode=max`, flags on the publish workflows' bake only — local builds and lab imports keep the single manifest), and every pushed index digest is signed keylessly with cosign (identity = the publishing workflow and ref; signatures are cosign 3 bundles). The slapd runtime images (2.7 and `-ol26`) write a dpkg record per package they take files from to `/var/lib/dpkg/status.d/` (`images/openldap/sbom/dpkg-records.sh`; an unowned staged file other than the launcher fails the build), and `sbom-gate.sh` scans the shipped filesystem with syft and requires `slapd` at the version built. `cosign download attestation` does NOT return the SBOM/provenance — they are buildx attestations in the index; read them with `docker buildx imagetools inspect` or `skopeo copy` of the attestation manifest.
- **Debug variants** (`docs/DEBUG-IMAGES.md`): `BUILD_VARIANT=release|debug|asan` on both the package build and the slapd runtime Containerfile. `-debug` ships **bit-identical** binaries plus their `-dbgsym` debug info, so it resolves offsets recorded against the release image of the same tag; `-asan` is an AddressSanitizer build that names an invalid free or use-after-free at the moment it happens. libasan's in-process symbolizer reads `/usr/lib/debug/.build-id`, which is why no external symbolizer is needed in a distroless image. `nostrip` is NOT the route — `dh` drops `dh_strip` under it and this packaging creates the `slapadd`/`slappasswd` hardlinks inside `override_dh_strip`.
- **slapd runtime** (`images/slapd/`): OpenLDAP **2.7.2**, built from the vendored packaging fork in `images/openldap-deb/` (ADR-021), on `gcr.io/distroless/base-debian13` — glibc, libssl, ca-certs, no shell. **Since v0.5.0 the unsuffixed tag is the PURE build** (`slapd -VV` ends `2.7.2-0+pure<N>`): upstream 2.7.1 with none of our patches, so it refuses ADR-037's three-field purge phase. The patched pair is `slapd:<tag>-ol2.7.2-slaptain` (`+slaptain<N>`, `SLAPD_TAG_SUFFIX=-ol2.7.2-slaptain`), and the 2.6 builds stay as `slapd:<tag>-ol26` (Debian's binary) and `-ol26src` (ours) for hot-migration interop (ADR-011). A user picks a flavour through `spec.images.slapd.select.{storageFormat,flavour}` (ADR-040), not by spelling a tag — the selector drives BOTH images, so "pin both or neither" cannot be violated. **LMDB 1.0 format break:** 2.6-written volumes cannot be opened by 2.7 — see `docs/OPENLDAP-VERSIONS.md` for the migration runbook.
- **EXPERIMENTAL 2.6 forward-port** (`make build-ol2616`, internal use only): upstream **2.6.16** with the vendored Debian packaging and BOTH local patches, tagged `:<tag>-ol2.6.16-slaptain`. **Not** in `all`/`push`, not in any chart, and deliberately **not** a `select.flavour` cell — the `lmdb0.9` cells mean "Debian's", which is the contract `-ol26`/`-ol26src` carry and a forward-port breaks. Reach it by pinning both tags or `SLAPD_TAG_SUFFIX=-ol2.6.16-slaptain`. Exists because Debian offers no safe recent 2.6 (stable 2.6.10 is 17 months behind; sid 2.6.14 carries ITS#10597's accesslog double-free; 2.6.16 fixes it and nobody packages it) and because ITS#10465's purge pacing never landed on 2.6, so its purge loop is the one every ADR-037 figure was measured against — a comparable measurement arm in a way no 2.7 build is. Built by `Containerfile.ol2616` from Debian **sid's** packaging (`2.6.14+dfsg-2`) over pristine upstream 2.6.16 — NOT the vendored `debian/` fork, which is rebased onto 2.7 and whose `getaddrinfo-is-threadsafe` fails on a 2.6 tree at the zero fuzz `dpkg-source` enforces. Provenance is rewritten rather than inherited (`Maintainer: slaptain`, `XSBC-Original-Maintainer` preserved, gated), and the version comes from a new `dch` entry so `SOURCE_DATE_EPOCH` is not sid's. Built and verified 2026-10-29 by two routes; nothing measured, no e2e. See `docs/OPENLDAP-VERSIONS.md`.
- **slapd-init** (`images/slapd-init/`): `debian:trixie-slim` + the same locally-built 2.7.1 packages (slapcat/slapadd/slaptest must match the slapd version) — ephemeral bootstrap; shell + python3. `-ol26` variant pairs with the 2.6 slapd image — always pin both or neither.
- **operator** (`images/operator/`): `gcr.io/distroless/static-debian13:nonroot`, statically-linked Go binary (`/manager` only), UID 65532. Builder stage uses `golang:1.27.4`.
- **slapd-exporter** (`images/slapd-exporter/`): `gcr.io/distroless/static-debian13:nonroot`, static binary, `ENTRYPOINT ["/slapd-exporter"]`, built from the `exporter/` module. Its own version line: git tag `exporter/vX.Y.Z` → image `X.Y.Z` (`docs/VERSIONING.md`); the operator pins a compiled-in default.
- **User (slapd):** `openldap` (UID/GID 1024). Debian's slapd package creates this user; we `groupmod`/`usermod` to 1024.
- **Ports:** 1024 (ldap), 1025 (ldaps) — non-privileged. Service maps 389→1024 and 636→1025.
- **Probe client:** the runtime image carries exactly one LDAP client, `/usr/bin/ldapwhoami`, for the readiness/startup exec probes (ADR-030). Same vendored package build as slapd, so it can never drift from the server. Both image variants carry it — a `-ol26` pod without it would never go Ready. Debugging still belongs to `slapd-toolkit`.
- **Mount Points:** `/config` (slapd.d config dir, PVC), `/data` (LMDB data, PVC), `/accesslog` (delta-syncrepl change journals, PVC — one `<dbname>` subdirectory per replicated database, ADR-019), `/run/openldap` (socket, emptyDir), `/etc/openldap/tls` (TLS secret, optional).
- **Module path:** `/usr/lib/ldap` (Debian path). Modules loaded dynamically; plan to compile in statically later.
- **Schema path:** `/etc/ldap/schema/` (Debian path).
- **Init Container:** Sets up `cn=config` (admin credentials, modules, TLS). Creates per-database data directories from the `<name>-database-dirs` ConfigMap mounted at `/etc/slaptain/database-dirs` (a ConfigMap, not pod-template env, so a database add/remove rolls nothing — ADR-013 amendment 2026-09-28). Does NOT create data databases, schemas, or ACLs. Also sets each delta-syncrepl data database's session log source to its own journal **offline on an EXISTING config** at every start (`sessionlog_source.py`, `slapcat`/`slapmodify -n 0`, ADR-056): derived from the pod's own `slapd.d` (the accesslog overlay's `olcAccessLogDB`), no ConfigMap and no CR; it removes an `olcSpSessionlog` beside the source in the same record, refuses on doubt (logs, exits 0, leaves the configuration alone) and fails the pod if a write it made does not read back.

---

### Operator Details

**Framework:** Go + kubebuilder v4 (`go/v4` plugin), controller-runtime v0.23.1, k8s API v0.35.0.

**Watched namespaces** (ADR-053): `WATCH_NAMESPACE` (comma-separated, set by the operator chart's
`watchNamespaces`) confines the manager's cache to those namespaces via `cache.Options.DefaultNamespaces`;
unset = every namespace. An element that cannot be a namespace name stops the manager at start, naming it. Leader election stays in the
release namespace. Every reference a CR follows resolves in that CR's own namespace — keep new fields so.

**API:**
- Group: `ldap.chuck-chuck-chuck.net`
- Version: `v1alpha1`, Scope: Namespaced
- Kinds: `SlapdCluster` (`sc`), `SlapdDatabase` (`sd`), `SlapdSchema` (`ss`),
  `SlapdBackup` (`sb`), `SlapdScheduledBackup` (`ssb`), `SlapdRestore` (`sr`)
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
  `slapcat`→gzip→S3 backup via a co-located Job; `SlapdScheduledBackup` emits
  them on a cron schedule with `retention{maxCount,maxAge}`; `SlapdDatabase.spec.bootstrapFrom`
  restores a backup into a fresh DB (cluster enters `status.phase=Restoring`,
  scales to 0, runs offline `slapadd`, scales back up). S3 creds via a Secret
  with keys `access-key-id`/`secret-access-key`. A backup always takes a backup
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

**CRD spec fields** (SlapdCluster manages infrastructure; database-level config lives on SlapdDatabase/SlapdSchema CRs — see ADR-004):

| Field | Type | Notes |
|---|---|---|
| `spec.images.{slapd,init}.{repository,tag,pullPolicy}` | `SlapdImages` | Image config for both containers. **Optional** — when omitted, the operator defaults each image to its own registry/path at its own tag (repository derived from `OPERATOR_IMAGE` by swapping the trailing path segment for `slapd`/`slapd-init`; tag from `OPERATOR_IMAGE_TAG`; canonical upstream fallback when unset). CloudNativePG-style operator-side defaulting, no CRD-baked default. Set fields to override |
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
| `externalPeers[].replicasPerPeer` | `*int32` | Cross-site fan-out (default 1). Local pod `i`, connection `k` → remote pod `(i+k) % N`. Capped at address count. Ignored in `uri` mode |
| `spec.rotation.{enabled,slotLength,slotsFromWriteToPurge,leadTime}` | `SlapdRotationConfig` | ADR-037 purge rotation, **opt-in** (unset = off, and an operator upgrade changes nothing). `slotLength` is `t`, required when enabled with **no default**; every RW pod then gets purge interval `T = spec.replicas × t` and pod `k` gets phase `k × t` on an epoch-anchored grid, written as a third value of `olcAccessLogPurge` (a slaptain patch — needs a PATCHED image, which the package revision now names: `slapd -VV` ending in `+slaptain<N>`, where `+pure<N>` is the same OpenLDAP release with none of our patches and refuses the phase). `n` is **declared, never readiness** (it fixes `T`, which is persisted — ADR-013). The CEL rule checks only the duration grammar, so `0s`/`500ms`/absent are the operator's to report on the `RotationConfigured` condition, never to refuse — as is `ScheduleDeclaredTwice` (both cluster forms set) and `WriteSlotCollidesWithPurge` (`slotsFromWriteToPurge mod replicas = 0`, which needs `spec.replicas` and so cannot be a CRD marker; the message names the slot it RESOLVED to, since `-1` and `n−1` are one answer). Per database, `AccesslogPurgeConverged` reports an unusable `retention` (**reported, and the default written anyway** — the journal must stay bounded) and any pod whose slapd refused the phase (the two-field value is written instead). `slotsFromWriteToPurge` is `v`, a SIGNED displacement in slots from a pod's write slot to its own purge slot, taken mod `n`: default **1** ("purge the slot after writing"), `-1` ≡ `n−1` and survives a scale event. The write endpoint's fallback walk **degrades in the direction of the sign** (ADR-037 amendment 10): candidates are `(v + k·sign(v)) mod n` for increasing `k`, skipping `≡ 0`, until all `n−1` non-zero offsets have been offered — preferred first, each exactly once. The sign is read BEFORE the modulo, so `-1` and `n−1` select the same pod and degrade in opposite directions (deliberate; the signed form is the recommended spelling). The earlier ascending `v … n−1` is withdrawn: it had ONE candidate at `v = -1`, so a single ineligible pod handed the writes to the purging pod with `n−2` pods unexamined, and the explicit `skip if ≡ 0` comes back with the wrap. **The rotating write endpoint landed 2026-10-18** (`PURGE-ROTATION-PLAN` Phase 4): a `<name>-write` Service selects ONE RW pod by `statefulset.kubernetes.io/pod-name` and moves at every slot boundary, so the pod taking writes is never the pod purging — the only thing in this feature that changes a client-visible number. A recommendation, not an enforcement: writes sent elsewhere stay legal and cost one stall. Per-pod readiness decides eligibility (absent = not ready, ADR-025's rule); no eligible pod leaves the selector exactly where it was (a Service selecting nothing is a total write outage) and says so as `WriteEndpointRotating=False/NoEligibleWriter`. Rotation off WIDENS the Service to the whole fleet rather than deleting it or freezing it on one pod; it is never created when rotation was never on. Benefits short-lived connections: a Service does not re-wire an established one (measured — a held connection kept writing to the old pod, a fresh one reached the new), so a pooling client needs a max connection lifetime short relative to `slotLength` — the deployment-side guide is `docs/PURGE-ROTATION.md`, which leads with that contract. **`leadTime` (`d`) landed 2026-10-20**: the endpoint moves `d` BEFORE each slot boundary instead of at it. The load run separated the two halves — staggering the purges measured as baseline, while letting the writes FOLLOW the endpoint cost 2.8 % of throughput with **99.9 % of the loss in the first 30 s after a boundary** (69 % inside the client's 20 s connection TTL), because the outgoing writer began purging at the same instant its not-yet-aged-out connections were still delivering to it. Set it above the clients' max connection lifetime; the operator cannot know that number, so there is **no default and no recommended value** and unset = 0 = today's behaviour, byte-identical in rendered charts, in `cn=config` and in the condition text. It is a LOOKAHEAD only (`writerSlot`/`nextWriterMove` read the grid at `now+d`): the purge grid is untouched, so setting or clearing it never rewrites an `olcAccessLogPurge` and never rolls a pod. **One guard**, reported as `LeadTimeOutOfRange` and withholding the rotation: `0 <= d < (replicas−1) × slotLength` — beyond that the lead reaches back past the instant the incoming writer STARTED purging. Nothing else is checked (a lead too short for the clients is a configuration an administrator chose). **Measured A/B (n=2, t=600s, τ=60s, 100k ops/s, same binary, matched 75-min arms): `d=0` → 93,686/s, 16.0M dropped, 137,626 ms worst write latency; `d=180s` → 99,245/s, 57,167 dropped, 2,314 ms — the per-boundary stall is gone, not smaller.** Three things that follow and are the user's, not the operator's: a lead **moves** the cost rather than removing it (the residue is the purging pod's replication lag, so `retention` must exceed purge duration comfortably); the feasible band is `τ < d < t − P` with `P = w·n·t/r`, and **it closes as the write rate rises** — `d=180s` is correct at 100k and infeasible above ~220k, and a deployment that outgrows its lead loses the protection silently; and **no delete rate may be quoted** (~2,400-2,600/s under load by the exact instrument, flat across a 42x range of purge sizes; whether it falls at production sizes is UNMEASURED — measure `r` at your own purge size, by both routes). All of it in `docs/PURGE-ROTATION.md` |
| `spec.singleWriter.enabled` | `*bool` | ADR-055 single writer endpoint, **opt-in** (unset = off; an operator upgrade adds nothing), **tier 1**, needs no patch (pure build and `-ol26`). Publishes `<name>-write` selecting exactly ONE RW pod, **sticky**: the current writer (read back from the Service's own `statefulset.kubernetes.io/pod-name` selector — the only record, no status field) stays while eligible (Ready, not terminating, no ADR-036 authorship hold — the rotation's `eligibleForWrites`) and `< spec.replicas`; otherwise the lowest eligible ordinal; no return-to-home. No eligible pod leaves the selector where it is. Condition `SingleWriterSelected`: `True/Selected` naming the pod, `False/NoEligibleWriter` naming why each pod was passed over (`no pod`, `terminating`, `not Ready`, authorship hold), present only while enabled. Every move is logged once with the pod left and why. With `spec.rotation` in `PurgeOnly` it composes (pinned-writer arm); with a rotation that moves the endpoint (`PurgeAndWrite`, `WriteOnly` — judged on the DECLARATION, like `ScheduleDeclaredTwice`) it is refused as `False/WriteEndpointDeclaredTwice` on both `SingleWriterSelected` and `WriteEndpointRotating`, and nothing touches the Service. Off widens `<name>-write` to the fleet (shared `retireWriteService`). Per site; clients must re-dial to follow a move. No new trigger: a deleted writer changes the StatefulSet's `currentReplicas` at once, a NotReady one its `readyReplicas`, a held one its SlapdDatabase status, and the only same-count case (another pod becoming Ready in the same StatefulSet sync) happens while the cluster is `Degraded`, which requeues every 10s. Selection: `singlewriter.go`; envtest `singlewriter_envtest_test.go`; e2e `single_writer_test.go`. User guide: `docs/WRITE-ENDPOINT.md` |
| `spec.tuning.writeTimeout` | `*metav1.Duration` | slapd's `olcWriteTimeout`: how long a write to a client may wait before slapd closes that connection. **Converged live** (ADR-024 R1, ADR-056 decision 5) on every pod, read-write and read-only, no restart; the 2026-09-13 live-modify "hang" did not reproduce in 688 live modifies and was most likely the pause freeze (ADR-024 amendment 2026-12-10). Unset = slapd's 0 = attribute absent (a bootstrapped config's literal `olcWriteTimeout: 0` is the same state and is left alone); clearing the field deletes it live. Whole seconds, 1s or more, by a struct-level CEL rule on `SlapdTuningConfig` (grammar `h`/`m`/`s` with whole numbers, then `duration() >= 1s`). A value that got past admission but cannot be written is logged and the pod is not written. **No default, no recommended value**: it is global (closes any connection whose pending write waits longer, an ordinary slow client included; read-write and read-only pods alike), so the sizing rule is "longer than the longest time a live consumer stops reading". A change arriving while a pod is already frozen waits behind the freeze. It is the lever for slapd's pause freeze (ADR-052): measured on a three-site mesh with one site cut off, timeout 0 froze a pod 314 s on a `cn=config` modify, 60 s made the blocked write fail at 60.05 s and a modify 14.5 s into the block froze 45.5 s. Unmeasured: a consumer stalled by its own purge, a slow ordinary client, other values. e2e `write_timeout_test.go`. `olcIdleTimeout` has no field |
| `spec.accesslogPurge.interval` | `*SlapdAccesslogPurgeConfig` | **Form A** of the accesslog purge schedule (ADR-024 R6): one interval, every pod purging together. Unset = the operator's **24h** default, which is what the old two-token `"7+00:00 1+00:00"` spelled. **Mutually exclusive with `spec.rotation`** (form B, which derives the interval as `replicas × slotLength` and staggers the pods) — setting both is REFUSED with `RotationConfigured=False/ScheduleDeclaredTwice`, never silently preferred, and the default interval stays in force meanwhile. `metav1.Duration` with a struct-level CEL grammar rule (controller-gen drops field markers on one) |
| `spec.replication.replicasPerPeer` | `*int32` | Cluster-wide default for the above, and **the only form a mesh cluster can reach** — `externalPeers` is derived under `meshRef` and refused if set. Stamped onto every derived peer; the per-peer field still wins where set. Buys cross-site link redundancy (a second route when the remote pod at the far end goes away), not coverage. Added 2026-09-28; the gap was missed, not decided — ADR-028 amendment |

Database-level config (ACLs, schemas, indices, replication per-DB) is declared on `SlapdDatabase` and `SlapdSchema` CRs. Per-DB tunables (`maxSize` — recreate-only, slapd segfaults on live modify; `sizeLimit`/`timeLimit`/`limits` default unlimited; checkpoint, `noSync`, `envFlags`, `accesslogPurge.{enabled,retention}` — **ADR-024 R6: `olcAccessLogPurge` is one directive with THREE owners and is decomposed accordingly.** The database declares only what it KEEPS (`retention`, default `168h`; `enabled: false` is the "never purge, keep forever" opt-out that replaced the `"none"` sentinel and sits beside the ACTION so that false cannot read as "purge everything"). WHEN the purge runs is the CLUSTER's — `spec.accesslogPurge.interval` or `spec.rotation` — so there is no declared interval to refuse, no withhold, and no way for a database to end up unpurged. A two-token legacy string is REFUSED, never reinterpreted — and that refusal covers a NEW apply only: a `SlapdDatabase` **already stored** under the string schema is an upgrade hazard, because the typed LIST fails for the whole result set (cluster-wide) and the operator's cache never syncs, so one un-rewritten CR in any namespace stops `SlapdDatabase` reconciliation everywhere. Clear the field before upgrading; measured and written up in `docs/UPGRADING.md` and `docs/TUNING.md`. An unusable `retention` is reported (`RetentionNotUsable`) and the operator's default written anyway, `syncprovCheckpoint`; `replication.syncprovSessionlogSource` admits only `Accesslog`/unset and `syncprovSessionlog` only unset — **not tunables** (ADR-056): the init container sets the journal source at every pod start, a stored refused value is reported as `TunablesConverged=False/SessionlogSourceUnavailable`) follow ADR-024's placement classes — see `docs/TUNING.md`.

**Status fields:** `phase` (Bootstrapping/Running/Degraded/Error/**Restoring**), `readyReplicas`, `replicas`, `readOnlyReadyReplicas`, `readOnlyReplicas`, `observedGeneration`, `replicationNetworkIPs` (discovered Multus IPs per pod), `externalPeerStatuses` (per-peer: `replicationState` Synced/Lagging/**PartiallyVerified**/Unreachable, `lagSeconds`, `lastChecked`, `discoveredProviders` — each a remote pod's StatefulSet `ordinal` plus the `address` it currently answers on, ordinal-ordered, ADR-031), `restore` (in-progress bootstrapFrom restore: sub-`phase`, `originalReplicas`, `databases` — ADR-014), `conditions` (including `ReplicationConverged` for local CSN convergence and `PodsResponsive`, which names any read-write pod that answered no LDAP at all this pass — pure observability, ADR-030; its `lastTransitionTime` is how long the pod has been silent; and `WriteEndpointRotating`, which names the pod `<name>-write` selects and when it moves next — observation only, present only while `spec.rotation` is on, ADR-037; and `SingleWriterSelected`, the pod `<name>-write` selects under `spec.singleWriter` or why no pod was eligible, present only while it is on, ADR-055).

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
6a. Session log restart (ADR-056 decision 8, `sessionlog_restart.go`), inside step 6 after the tunables pass: the tunables connection to each RW pod also reads its journal-backed databases (`readJournalSources`); a pod whose syncprov overlay lacks `olcSpSessionlogSource` naming its journal AND was created (`createTimestamp`) after the pod's init container finished qualifies (`sessionlogRestartReason` — the time half stops a restart that cannot help from looping); it is restarted only once every journal-backed SlapdDatabase of the cluster (`declaredJournals`, from the list step 4a already read) is in its `cn=config`, else named as waiting for the missing ones, so a pod born without its databases restarts once. A pod the time half excludes is named as not restarted (`sessionlogStuckReason`). A pod under an ADR-036 authorship hold (any SlapdDatabase's `status.authorshipHolds`, `authorshipHeldPods`, or `olcReadOnly: TRUE` on one of its journal-backed databases in its own `cn=config`, which the status lags) is named as waiting and restarts after the release — a courtesy that saves its refill, not a safety guard (the interrupted-refill defect, a held pod restarted mid-refill being released on the `contextCSN` slapd generates at startup, is ADR-036's). `planSessionlogRestart` deletes at most ONE pod per pass, only while every declared RW pod exists, is Ready and not terminating, no restore is in progress and the StatefulSet is not rolling; waiting pods are named on `Ready`. A pod DELETE, never a template change. The only path in the operator that deletes a pod
7. One `RequeueAfter` for the pass (`requeueAfterFor`): the sooner of the controller's own cadence — 10s until Running, then the 60s CSN tick, which is **gated on `spec.replication.enabled`** so a Running standalone cluster asks for nothing — and the rotation's next slot boundary. Merged rather than branched: a rotation requeue returned inside the replication gate rotates replicated clusters and silently never rotates the others

**Note:** Bootstrap, ACL management, schema management, and replication configuration have moved to the `SlapdDatabase` and `SlapdSchema` controllers (see ADR-004).

**Service naming (Bitnami convention):**
- Headless: `<name>-headless` — used by StatefulSet for pod DNS (`<name>-0.<name>-headless.ns.svc`)
- ClusterIP: `<name>` — client-facing, maps standard ports 389→1024 and 636→1025
- This ensures `SLAPD_HOST=slapd` resolves the same way for every deployment of the chart
- Write endpoint: `<name>-write` — one pod, driven by `spec.singleWriter` (ADR-055, sticky) or by `spec.rotation` (ADR-037, rotating), never both; present only once one of them has been on. The rotating case: the pod ADR-037 says to send WRITES to, present only once `spec.rotation` has been
  turned on; same ports and `spec.service.type` as `<name>`
- The `slapd` chart is itself named `slapd`, so `helm install slapd ./charts/slapd` → fullname `slapd`

**Owned resources** (the operator also deletes RW pods for the session log restart, ADR-056 decision 8; RBAC `pods: delete`): StatefulSet, Service (×2, or ×3 once `spec.rotation` or `spec.singleWriter` has been on — `<name>-write`), Secret, ConfigMap (`<name>-database-dirs`), PersistentVolumeClaim — all get `SetControllerReference`. The SlapdDatabase controller additionally owns the short-lived mkdir Jobs (`<pod>-mkdir-<hash>`), reaped per ADR-018.

**Known gotcha:** `kubebuilder init` requires `--skip-go-version-check` on Go 1.26 (version string not recognized). `kubebuilder create api` does not accept this flag and works without it.

---

### Test Resources (`tests/resources/`)

Test fixtures are plain Kubernetes manifests (SlapdDatabase, SlapdSchema, Secret) applied
via `kubectl apply`.

- `tests/resources/example/` — open-source test fixtures suitable for CI and getting started.
- `tests/resources/lab/` — internal lab configuration (SOPS-encrypted secrets, additional schemas).

Deploy with `make testing-apply`, remove with `make testing-delete`.
Or use `./tests/e2e.sh all <context> [more-contexts...]` for an all-in-one cycle —
one context for single-site, two or more for multi-site.

### slapd-toolkit chart (`charts/slapd-toolkit/`)

A debug-only chart deploying a long-running pod from the `slapd-toolkit` image. Defaults
target `clusterName: slapd` + `dbName: default`, wiring `LDAP_ADMIN_PW` from
`<dbName>-credentials` and `LDAP_ROOT_PW` from `<clusterName>-config-password`. Use it via
`make toolkit-install` or as the image for `kubectl debug --target=slapd`.

### e2e Test Suite (`tests/e2e/`)

**Typical cycle:**
```bash
make cluster-helm-install testing-apply
make e2e-run
make testing-delete cluster-helm-uninstall
```

Or all-in-one: `./tests/e2e.sh all <context> [more-contexts...]` (single-site with N=1, multi-site with N≥2)

**The suite deploys through `charts/slapd-mesh` (ADR-028).** There is one path, not
two: `e2e.sh` builds a single values file, applies it unchanged at every site, and
the operator derives each site's `serverIDBase`, `externalPeers`, network mode and
trust wiring from the `SlapdMesh` plus its own `SITE_NAME`. The Nth context is the
logical site `site-N` at `serverIDIndex` N−1, so serverID bases are 0/16/32 and
pods read `001`../`011`../`021`.. in a CSN (hex stride, ADR-028 amendment
2026-10-05; the fixture is recreated every run, so it simply adopted it). The hand-wired path — and with it `E2E_MESH`, the peer loop and
the `serverIDBase` arithmetic — was deleted in Phase 7. A multi-site run now requires
a discovery transport (`pod-routed` or `multus`) and refuses to start without one;
NodePort `uri` and static Multus `podAddresses` peers are consequently untested
(`docs/BACKLOG.md`). User-facing guide: `docs/MULTI-SITE.md`.

**Node access (NodePort reachability):** the runner reaches slapd via NodePorts on
a per-context *node access IP*, defaulting to each node's k8s `InternalIP`. On
dual-homed clusters that default is wrong when the `InternalIP` is on a network the
runner can't reach north-south (e.g. a routed replication network chosen as the
primary node network) — and the reachable NIC isn't k8s-registered, so it can't be
auto-discovered. Override it: `E2E_NODE_ACCESS_IP=<ip>`
(single-site) or `E2E_NODE_ACCESS_IPS="ctx=ip ..."` (multi-site) — or describe
the lab once in a gitignored `<repo-root>/lab.yaml` (schema: `lab.yaml.sample`;
env vars win; `./tests/e2e.sh config` dumps the resolved values; sites double
as the default context list). This drives
`LDAP_ADDR`/`E2E_REMOTE_LDAP_ADDR`, the suite's `E2E_NODE_IP`, and the TLS cert
SAN; cross-site peer URIs keep the `InternalIP` (they must ride the replication
network). See `tests/README.md`.

**Failed restore specs keep their evidence.** `restore*_test.go` skip teardown
when a spec fails (`E2E_KEEP_ON_FAILURE=0` to opt out) and print a post-mortem —
CR statuses, pod/container states, init + slapd logs, events — into the spec
output before anything is deleted. Green runs delete their
`volumeClaimTemplates` PVCs too. Run the bootstrapFrom spec alone with
`E2E_LABEL_FILTER=restore-bootstrap`.

**Backup/restore e2e** (gated `E2E_BACKUP=1`): `E2E_BACKUP=1 ./tests/e2e.sh test <ctx>`
deploys `tests/resources/versitygw.yaml` (lean Apache-2.0 S3 server — NOT minio)
and runs `backup_test.go` + `restore_test.go`. The restore spec stands up a
second single-replica `slapd-restore` cluster and exercises the full scale-to-0
restore machine. See `docs/BACKUP.md`. (For iterating on a lab cluster: pin
images with `GIT_TAG=<pushed-tag>` and use `./tests/e2e.sh setup <ctx>` once,
then re-run `test`.)

**Suite setup** (`suite_test.go` `BeforeSuite`):
1. Build k8s client
2. Wait for `slapd` StatefulSet ready
3. Wait for SlapdDatabase to reach `Running` phase
4. Read `adminPW` from `<dbname>-credentials` Secret (`root-password` key)
5. Read `rootPW` from `slapd-config-password` Secret (`root-password` key)
6. Read `readpwPWs` from `slapd-test-passwords` Secret — `map[string]string` built from all `readpw-*` keys
7. Dial `LDAP_ADDR` (NodePort, set by the e2e scripts) and query rootDSE (anonymous, `namingContexts`) → set `baseDN` (auto-discovered, no env var)
8. Connect `ldapConn` as `cn=admin,<baseDN>` (data rootDN, bypasses ACLs)

**readpwOU** is configurable via `READPW_OU` env var (default: `ServiceAccounts`).

**Readpw ACL tests** (`readpw_test.go`) skip gracefully when `readpwPWs` is empty, so the suite
runs without readpw configuration but skips those test cases.

### Makefile Targets (root)

| Target | Effect |
|---|---|
| `make all` | Build all images (2.7 slapd pair, `-ol26` 2.6 pair, toolkit, operator, slapd-exporter) |
| `make build-init` | Build slapd-init image |
| `make build-slapd` | Build slapd image |
| `make build-operator` | Build operator image (build context = repo root) |
| `make build-exporter` | Build the slapd-exporter image at `EXPORTER_IMAGE_TAG` (its own tag stream) |
| `make push` | Build + push all seven images (both slapd pairs, toolkit, operator at `IMAGE_TAG`; slapd-exporter at `EXPORTER_IMAGE_TAG`) |
| `make show-tag` | Print the git tag and the image/chart versions derived from it (`v0.2.1` → image `0.2.1`, chart `0.2.1`), and the exporter stream's (`exporter/v0.1.0` → image `0.1.0`) |
| `make helm-lint` | Lint all four published charts and render each in the shapes users install (operator with Multus/metrics/NetworkPolicy on, operator confined to two `watchNamespaces`, slapd with the persistent fixture values, the mesh from its three-site example). CI's chart gate and the release's pre-push check |
| `make verify-generated` | Regenerate CRDs/RBAC/deepcopy and fail if any checked-in copy (incl. `charts/operator/crds/` and `charts/operator/files/`) drifts — `hack/verify-generated.sh`. CI's generated-files gate |
| `make build-slapd-debug` / `build-slapd-asan` | Build a diagnostic slapd variant (`:<tag>-debug` = release-identical binaries + detached debug info + glibc heap checking; `:<tag>-asan` = AddressSanitizer). Each needs its own package build. Deliver with `import-slapd-debug`/`push-slapd-debug` (or `-asan`); deploy by pinning `spec.images.slapd.tag` ALONE — unlike `-ol26`, the init image stays on the plain tag. Never in `all`/`push`, never in a chart. See `docs/DEBUG-IMAGES.md` |
| `make build-ol2616` / `make import-ol2616` | Build / CRI-import the **experimental** 2.6.16 forward-port pair (`:<tag>-ol2.6.16-slaptain`): upstream 2.6.16, vendored Debian packaging, both local patches. Internal use only — never in `all`/`push`, never in a chart, not a selector cell. Three build args over the ordinary 2.7 Containerfile (`OPENLDAP_VERSION`, `OPENLDAP_PKG_VERSION`, `SLAPTAIN_PATCH_LIST`), so it shares that file's gates rather than duplicating them |
| `make build-ol26` / `make import-ol26` | Build / CRI-import the legacy 2.6 slapd+init pair (`:<tag>-ol26`, ADR-021) |
| `make operator-generate` | Run `make generate` in `operator/` (regenerates deepcopy) |
| `make operator-manifests` | Run `make manifests` in `operator/`, then sync CRD to `charts/operator/crds/` and the role to `charts/operator/files/manager-role.yaml` |
| `make operator-sync-crd` | Copy CRD from `operator/config/crd/bases/` to `charts/operator/crds/` |
| `make operator-sync-rbac` | Copy `operator/config/rbac/role.yaml` to `charts/operator/files/manager-role.yaml`, from which the chart's ClusterRole renders its rules (ADR-053) |
| `make operator-crd-apply` | `kubectl apply --server-side` the CRDs from `operator/config/crd/bases/` (Helm only installs `crds/` on first `install`, never on `upgrade`) |
| `make operator-helm-install` | `helm upgrade --install slaptain ./charts/operator` (depends on `operator-crd-apply`, so a new/changed CRD lands on upgrade too). t3e loop: `make operator-helm-install CONTEXT=t3e GIT_TAG=<tag>`. `SITE_NAME=<site>` sets the operator's mesh site identity (ADR-028 §4) — needed to walk `docs/MULTI-SITE.md` against a local build, since `make <target> --set …` cannot work (make parses `--set` itself); `HELM_ARGS=…` passes anything else through |
| `make operator-helm-uninstall` | Uninstall the operator Helm release |
| `make gencert` | Generate self-signed TLS cert via `tests/gencert.sh` |
| `make helm-deploy` | Full pipeline: `deliver` + `gencert` + `cluster-helm-install` |
| `make cluster-helm-install` | `helm upgrade --install slapd ./charts/slapd` |
| `make mesh-helm-install` | `helm upgrade --install ldap ./charts/slapd-mesh` at one site, from the working tree — the local-build counterpart of `docs/MULTI-SITE.md` step 7. `MESH_RELEASE`/`MESH_NAMESPACE`/`MESH_VALUES` override the release, namespace and values files; loop it over `CONTEXT` for the whole mesh. Pins no image on purpose: the chart leaves `cluster.images` empty so the operator defaults both data-plane images to its own tag |
| `make mesh-helm-uninstall` | Uninstall that release |
| `make cluster-helm-uninstall` | Uninstall the slapd Helm release |
| `make testing-apply` | `kubectl apply` test resources (SlapdDatabase, SlapdSchema, Secrets) |
| `make testing-delete` | `kubectl delete` test resources |
| `make toolkit-install` | `helm upgrade --install toolkit ./charts/slapd-toolkit` (debug pod), image pinned to `GIT_TAG` |
| `make charts-package` | Package every chart in `PUBLISH_CHARTS` (operator, slapd-mesh, slapd, slapd-toolkit) into `.charts/`, with `--version`/`--app-version` from the git tag |
| `make charts-push` | Push all packaged charts to `$(CHART_REGISTRY)` (`helm registry login` first) |
| `make operator-chart-package` / `make operator-chart-push` | The operator chart alone (same mechanism) |
| `make toolkit-uninstall` | Uninstall the toolkit Helm release |
| `make e2e-run` | Run Ginkgo e2e tests in `tests/e2e/` (requires NodePort cluster pre-deployed) |
| `make e2e-multisite CONTEXTS="c1 c2"` | All-in-one multi-site e2e cycle via the unified `tests/e2e.sh` |
| `make e2e-external-replication` | Run cross-cluster external replication tests (E2E_EXTERNAL_REPL=1) |
| `make monitoring-install` | Site-local monitoring (ADR-033 2026-10-09), run per `CONTEXT`: kube-prometheus-stack (pinned `MONITORING_STACK_VERSION`, + rules + dashboard), then kube-state-metrics (pinned `MONITORING_KSM_VERSION`, ClusterIP + ServiceMonitor). Then the operator with `metrics.enabled`, `metrics.serviceMonitor.enabled`, `slapdPodMonitor.enabled` — for an already-installed operator via `helm upgrade --reuse-values`, never `make operator-helm-install` (it swaps in this checkout's image and rolls every slapd pod). No site scrapes another; there is no `site` label. `monitoring-ksm-install`, `monitoring-stack-install`, `monitoring-rules-apply`, `monitoring-dashboard-apply` and `monitoring-rules-test` (promtool) remain as parts |

### Makefile Targets (operator/)

| Target | Effect |
|---|---|
| `make generate` | Regenerate `zz_generated.deepcopy.go` |
| `make manifests` | Regenerate CRD YAML and RBAC `role.yaml` |
| `make run` | Run operator locally against current kubeconfig |
| `make install` | `kubectl apply` the CRD |
| `make build` | Compile the manager binary |

---

### Local Dev Workflow

```bash
# 1. (If types changed) Regenerate deepcopy, CRD manifests, and sync to chart
make operator-generate operator-manifests   # operator-manifests includes operator-sync-crd and operator-sync-rbac

# 2. Deploy operator via Helm (installs CRD + RBAC + Deployment)
make operator-helm-install
# Or for development without building/pushing an image, run locally instead:
cd operator && make run

# 3. Prereqs for a SlapdCluster: TLS secret (gencert creates the
#    slaptain-testing namespace itself and puts slapd-tls there)
make gencert

# 4. Apply sample CR into the same namespace
kubectl apply -n slaptain-testing -f operator/config/samples/ldap_v1alpha1_slapdcluster.yaml

# 5. Verify
kubectl get sc -n slaptain-testing
kubectl get statefulset,svc,secret,pvc -n slaptain-testing -l app.kubernetes.io/instance=slapd
kubectl rollout status statefulset/slapd -n slaptain-testing --timeout=120s

# 6. Phase 1 guard smoke test: apply with replicas:2, verify status.phase=Error
```

### Versioning: where the `v` goes

The `v` belongs to the **git tag** and to nothing downstream of it. Images, chart `version`,
chart `appVersion` and `helm --version` all take the bare semver — `v0.2.1` is tagged in git
and published as `operator:0.2.1` / chart `0.2.1`. The Makefile keeps the two questions in two
variables: `GIT_TAG` is what HEAD *is* (version tag, else short hash, else `<hash>-dirty-<state8>`),
`IMAGE_TAG` is how it is *addressed* — bare semver on a version tag, `sha-<hash>` otherwise,
matching what `docker/metadata-action` publishes in the sibling project whose workflows
slaptain plans to adopt. This makes the charts' `image.tag | default .Chart.AppVersion` fallback an
identity rather than a coincidence. Adopted at v0.2.1 (images through `v0.2.0` keep the `v`;
that discontinuity is deliberate and documented). The slapd exporter has a second, independent
stream: git tags `exporter/vX.Y.Z` → image `slapd-exporter:X.Y.Z`; the main stream's lookup matches
`v*` only, so a commit carrying both resolves unambiguously. Full rules, traps and verification recipes:
`docs/VERSIONING.md`.

### `main` is linear, so conflicts are resolved in commits — never in merges

A repository ruleset (`protect-main-branch`) rejects any push to `main`
containing a merge commit. The 54 "Merge branch …" commits in the history
predate it. **Branches land by rebase.**

Note that this is a *ruleset*, not classic branch protection: the
`repos/…/branches/main/protection` API answers `404 Branch not protected`,
which reads as "anything goes" and is wrong. `repos/…/rulesets` is the one to
ask.

The consequence that is easy to miss, and cost a release push to discover:
**content that exists only in a merge resolution does not survive
linearization.** Rebase replays commits and drops merges, so an edit made while
resolving — narrowing a sentence, ordering two amendments, deleting a heading
the other side renamed — is silently gone from the rebased branch, and the
result still builds and still passes vet. Three such edits were lost that way
on v0.4.0.

Two rules follow:

1. **Resolve conflicts in commits.** If a resolution needs an edit of its own,
   make it a commit on the branch, where rebase will carry it.
2. **Verify a linearization against the tree you tested.** `git diff <validated
   commit> HEAD` must be empty. On v0.4.0 it was not, twice, and that diff is
   the only thing that caught it — a rebase that compiles is not a rebase that
   is correct.

### Important Notes
- **No kustomize.** All deployment is via Helm. The `operator/config/` tree is kubebuilder scaffolding only — used to generate code/CRDs, not applied directly to clusters.
- **CRD sync:** `charts/operator/crds/` is populated from `operator/config/crd/bases/` by `make operator-manifests`. Always run `make operator-manifests` after changing types and commit both the generated CRD and the chart copy together.
- **RBAC sync works the same way** (ADR-053): the `+kubebuilder:rbac` markers are the only place a verb is granted. The chart's ClusterRole renders its rules from `charts/operator/files/manager-role.yaml`, which `make operator-manifests` copies from `operator/config/rbac/role.yaml`. Change a marker, run `make operator-manifests`, commit the marker, the role and the chart copy together; `make verify-generated` fails on drift. Never edit the chart's rules by hand.
- **CRDs on upgrade:** Helm installs a chart's `crds/` **only on the first `helm install`**, never on `helm upgrade`. So a new or changed CRD will be missing/stale after an operator upgrade. `make operator-helm-install` depends on `make operator-crd-apply` to handle this; if you upgrade with a raw `helm upgrade`, also run `make operator-crd-apply` (or `kubectl apply --server-side -f operator/config/crd/bases/`).

---

### References

This repository is published as a stand-alone open-source project, so every
reference must point to something publicly available (upstream projects, RFCs,
public docs and URLs). Do not add references to unpublished or private resources:
internal repos, internal design docs, ticket IDs, cluster/host/domain names, IPs,
or absolute local paths — they are meaningless to an external reader. Use neutral
placeholders or RFC-reserved examples instead (`<context>`, `<reachable-node-ip>`,
`k8s.example`). When unsure whether something is public, ask before adding it.

### Fix Discipline

Do not fix bugs quickly or lightheartedly. A fix lands only after:

1. **Full root-cause understanding** — the actual mechanism, demonstrated (logs, live
   cluster state, a reproduction), not a plausible-sounding theory. Prefer the explanation
   that also accounts for why it *used* to work. If a first theory doesn't, keep digging;
   e.g. the ADR-015 bug looked like a readiness/DNS-publishing issue until `/etc/hosts`
   showed the real cause was a hardcoded cluster domain.
2. **Regression & side-effect analysis** — check the relevant ADRs (follow them; if the fix
   conflicts with one, discuss before proceeding) and `docs/reconcile-loop-fixes.md` for
   prior art. Map the full blast radius, not just the first symptom. Confirm the default
   path stays unchanged.
3. **e2e coverage** — either an existing e2e exercises the fix, or one is added alongside it.
   Build + `go vet` + unit tests are necessary but not sufficient.

Record the outcome: an ADR when the fix establishes a pattern future code must follow, and a
`docs/reconcile-loop-fixes.md` entry for any reconcile/replication bug.

### Test Discipline

Test-first, red-first. The prior habit — authoring tests in the same pass as the
implementation — produces tests that only mirror the code's assumptions (bugs included):
they pass, but were never shown to catch anything.

**The rule:** every test must be observed to FAIL, for the right reason, at least once
before it counts as coverage. A test that never went red is a mirror, not a check. Author
the check *before* the implementation and show the failing run first; then make it pass.
This matters most under agentic coding — an agent testing its own just-written code tends to
codify its own mistakes and report green, so the red is the only thing that proves the test
has teeth.

Applied per tier:

1. **Bugs → failing repro first.** Write the reproduction as a committed test, watch it go
   red, then fix to green. (This is Fix Discipline §1's "reproduction" promoted to a test,
   with the red shown before the fix.)
2. **New pure/unit-testable logic → assertion first.** Write the assertion straight from the
   ADR/spec, see it fail, implement to green. Fast red-green lives here.
3. **e2e-only behavior (reconcile/replication) → target assertion first.** Adjust the e2e to
   the intended behavior, confirm it is red against current code, then implement (slow loop
   accepted). Design corollary: push the *decision* into a thin pure function (e.g.
   `desiredServerID`) so it is unit-TDD-able fast, leaving e2e a thin integration shell.

**Replication-path changes see a mesh before merge.** A change that alters
syncrepl stanzas, overlays, or anything else on the replication path gets one
multi-site e2e cycle before merging — or the commit message states explicitly
that multi-site is unvalidated. Single-site fixtures structurally lack the long
refresh windows and convergence write-bursts where this class of regression
lives (the timeout= freeze was invisible on t3e and cost ~300 s full-server
silences on the mesh).

**A mutation check is only evidence if the mutation landed.** Proving a
green-from-birth test's teeth by breaking the code and watching it fail is the
right move, and it has silently failed three times in one effort — each time
reading as "this test has no teeth" when the truth was "the check did not run":
a `str.replace` whose source did not match, a marker comment that produced a
syntax error, and an edit that failed to compile on an unused import. A `grep`
confirming the marker is present proves nothing. **Verify the mutated tree
builds, then verify the test went red for the mutation's own reason** — and
treat a green mutation result as suspicious until you have done both. A test
whose teeth were "proven" by a check that never ran is worse than an untested
one, because it reads as coverage.

**Verify the checker, not just the result.** A mutation check is the special
case; the general one is that any step which *reports* on the work can be
broken in a way that reads as success. This effort paid for it six times: a
`grep -c` that matched the "not found" error text and reported a hit; a
case-sensitive `olcSyncRepl` that reported zero syncrepl stanzas and nearly
became a defect report; a mutation that came back green because it needed
`make manifests` to reach the generated CRD; a test table asserting against
the same constant the code built from, so misspelling it moved both sides
together; an `until ! pgrep -f "…"` whose pattern matched the waiting shell
itself and could never exit; and a `config` subcommand that reported
`multisite=0` while the values it rendered carried three sites.

The shape is always the same: **the reassuring answer and the empty answer are
indistinguishable unless something was built in advance to tell them apart.**
So when a check surprises you — especially when it surprises you *pleasantly* —
verify the check before believing it. A test that cannot fail, a sweep that
cannot match, a wait that cannot end and a dump that cannot disagree all look
exactly like success.

**Two kinds, two different defences.** The six above are *checks that cannot
fail*, and for those the defence is mutation: make it red on purpose, and if
you cannot, it was never a check.

The sibling kind is a *reading that cannot be distinguished from absence*, and
mutation does not help — there is nothing to make red. A query against a
mis-named metric returns an empty result rather than an error; a log fetch
against a high-volume log silently truncates and reports nothing found; a build
step reports success having reused a cached layer, so the gate inside it never
ran at all (that one is ours — a smoke test was "verified" by a build that
skipped it). For these the defence is **a second independent route to the same
number, where the agreement is the evidence** — two instruments that fail
differently are unlikely to agree on a wrong answer. Purge duration read from
the server's own timing line against purge duration derived from the delete
rate, agreeing to 2 %, is worth more than either alone.

Conflating the two is how somebody mutation-tests a dashboard query and
concludes it is sound. For a CHECK, prove it red. For a READING, get it twice
by routes that fail differently.

**And the second route has to be independent of the first — which includes
being independent of you.** A reading you already believe is one you will
confirm; the failure mode is not laziness, it is that the belief selects which
corroboration you go looking for. **A person who did not form the belief counts
as an independent route**, and is often the only one available. This was
demonstrated four times in a day across two sessions working on one feature:
each found a flaw in the other's record — a degradation that was two
instruments disagreeing, a set of derived figures that moved when their input
was corrected, a geometry attributed to the wrong author — and neither caught
their own, in either direction. So when a number matters and you cannot get it
by a second instrument, get it read by somebody who has not already concluded
what it says.

**Not dogmatic:** behavior-preserving refactors under already-green tests need no new red —
the existing tests are the guard. Red-first applies to new behavior and bug fixes. If a test
will not go red for the intended reason, treat it as a broken test and say so — do not paper
over it.

### Architecture Decision Records (ADRs)

ADRs in `docs/adrs/` record significant design decisions. They are a first-class artifact —
treat them the same as code.

**Before making a design decision:** Check existing ADRs. If a relevant ADR exists, follow it.
If the current task conflicts with an ADR, discuss with the user before proceeding — do not
silently violate an ADR.

**When to create a new ADR:** Any decision that constrains future implementation choices,
rejects a plausible alternative, or would be non-obvious to a new contributor. Examples:
choosing between two architectural approaches, deciding on a data model, establishing a
pattern that other code must follow.

**When to amend an existing ADR:** When a decision's scope expands but the core principle
holds. Add an "Amendment" section at the bottom with the date and rationale. Do not rewrite
the original decision — the history of reasoning matters.

**ADR format:**
- Status (Proposed / Accepted / Superseded), Date
- Context: what problem prompted the decision
- Options considered (with reasons for rejection)
- Decision: what was chosen and why
- Consequences: what follows from the decision
- Related: links to other ADRs

**Current ADRs:**
- ADR-001: Double reconciliation runs are harmless (idempotency requirement)
- ADR-002: cn=config is node-local; the operator manages it per-pod — *amended 2026-08-26: per-pod convergence is event-driven and its only periodic trigger is incidental (the 60s `lastChecked` status churn); filtering the SlapdCluster watch stops convergence, and a non-replicated cluster has no periodic resync at all; amended 2026-12-05: an experimental `spec.configWriteGuard` held a pod's `cn=config` writes while one of its replication connections waited to write to a vanished peer; amended 2026-12-06: **the guard is withdrawn** (it was in no release) — it covered only the operator's writes, its criterion missed a partition and a peer whose pod object still exists, and slapd's own `olcWriteTimeout` bounds the wait whatever the cause and whoever writes. Offered as `spec.tuning.writeTimeout` (converged live since ADR-056). The amendment carries the measurement (three-site mesh, one site cut: 314 s frozen at timeout 0; at 60 s the write failed after 60.05 s), and a freeze the operator triggered itself: sessions orphaned by the cut, to a pod replaced afterwards, froze a pod 337 s on the operator's own stanza rewrite — a pod replacement alone leaves no such session (ten replacements, 0 of 160 sockets left). The rewrite has a bounded pause of its own, up to the stanza's 10 s `network-timeout`*
- ADR-003: Operator owns all syncrepl configuration (RID scheme, single source of truth)
- ADR-004: Multi-resource CRD architecture (SlapdCluster / SlapdSchema / SlapdDatabase)
- ADR-005: SlapdDatabase cleanup policy (Retain default, Delete opt-in) — *amended 2026-09-14: the decision was never implemented for the databases it exists for — a replicated data DB is not a leaf and slapd does not cascade, so `Delete` always failed and the finalizer was released anyway. Teardown is now subtree-deepest-first, reaps the database's own `cn=accesslog-<db>` (data DB first, so no dangling `olcAccessLogDB` — ADR-026), covers RO pods, and a failed teardown keeps the finalizer and retries as the ADR always said it would*
- ADR-006: Schema lifecycle (additive-only, desired-minimum model)
- ADR-007: Multus-based dedicated replication network for cross-site traffic (amended: dynamic peer discovery via remote kubeconfig)
- ADR-008: CSN monitoring uses replication bind credentials (uniform-password assumption) — *amended 2026-08-26: what CSN comparison can and cannot observe — peer status is consumer-side and one-directional, and lag is only observable while writes flow, so an idle database reads `Synced` across a broken link; amended again 2026-09-11: the "heartbeats only help during idle periods, when nothing is at stake" premise was refuted by ITS#9580 dormancy (idleness lets a SID's minCSN go stale; the next reconnect pays with a stale-cookie full-refresh storm) — heartbeats stay deferred regardless, superseded by ADR-021 (OpenLDAP 2.7) and ADR-022 (syncprov sessionlog); amended 2026-09-15: the monitoring bind now tries `cn=repl-<db>,cn=slaptain-auth` first and the legacy DN second (the fallback exists for cross-site peers on a pre-ADR-027 operator, which would otherwise read Unreachable for the whole migration window), and "create-only, never rotates" is retired — the Secret is the source of truth and rotation is supported, except during the ADR-027 migration window; amended 2026-12-01 (ADR-027 step 4): the legacy fallback is gone — own pods are read as the node-local identity only, an external peer as exactly the identity this cluster's stanza for it presents (`peerCSNIdentity`: `bindDN`/`bindPasswordSecretName` when set), where it used to guess `cn=replication,<suffix>` with the local password*
- ADR-009: SlapdUser lifecycle (service users only, single-pod write, retain default) — *Proposed*
- ADR-010: SlapdCluster replication modes (peer / consumer-only, in-place promotion) — *Accepted (impl + e2e green 2026-05-13); amended 2026-10-07: `spec.replication.enabled` is a creation-time declaration and a ONE-WAY on-ramp, not a pause switch. `false → true` is live, supported and (since the ADR-013 amendment of the same date) rolls no pod. `true → false` is a half-teardown nothing rejects: the syncprov/accesslog overlays go and the accesslog DB is **dropped**, while `olcSyncRepl` and `olcMultiProvider` are left untouched — step 10 is `if enabled {…}` with no else — leaving every pod consuming from peers that no longer serve syncrepl. The designed demotion is `mode: consumer-only`, which keeps `enabled: true` so the stanza set CONVERGES instead of being abandoned. A real disable path is deliberately unbuilt: it would be the destructive short-set `Replace` that ADR-031 decision 6 exists to prevent, on state ADR-026 R2 says not to destroy. Observability item filed in `docs/BACKLOG.md`*
- ADR-011: Hot migration topology contract (RID/ServerID coexistence, plain-syncrepl interop, stage transitions) — *Accepted (impl + e2e green 2026-05-13)*
- ADR-012: Seed is one-shot; cluster wipe is a Kubernetes resource lifecycle operation (replaces removed `forceRebootstrap` + reverted `verifySeedExists`)
- ADR-013: Defer hot SlapdDatabase add/remove; require persistent storage — *amended twice on 2026-09-28: first, `DATABASE_DIRS` is the ONLY sanctioned pod-template roll trigger (an `LDAP_REPLICAS` leak had been rolling the fleet on every scale-up for months); then that exemption is retired too, so the count is **zero**. The directory list moves to a ConfigMap (off the template, so add and remove both stop rolling) and already-running pods get their directories from a co-located mkdir Job — ADR-018's pattern, which postdates the May deferral and makes option H dominate the C'/G/F options this ADR costed. Subsumes a latent defect: the list was keyed on CR names, but a database's data directory is `spec.dataDirectory` when set. Mesh-validated 2026-09-28 (three sites, 96/1 — the one failure was the scale-topology spec's own nil-pointer on a nil `spec.replication.network`, fixed, then 4/4 on re-run). Three defects came out of running it, all absences rather than failures: a duplicate Job per RW pod (two call sites, one pass), a Job orphaned when the path set changed before the reap (the name is a hash of it — TTL removed it at 5m03s), and `slctl inspect` judging syncrepl on the first data DB only; amended a third time 2026-10-07: **the count was not zero, it was two** — `NeedsAccesslogVolume()` (the `/accesslog` mount) and `spec.replication.enabled` (`LDAP_REPLICATION_ENABLED`) were both in the pod template and both flip on the one edit everybody makes, a standalone cluster becoming an HA one. Pods 1..N are born at the new revision, pod-0 is left stale and gets replaced; it reads as `Running` **then** `Degraded` (with `OrderedReady` the new pods all reach Ready before the stale one is touched, so `readyReplicas == spec.replicas` is briefly true and honest), with `restartCount: 0` and pod-0 *younger* than its siblings — the inverted age is the fingerprint. Both effects are now unconditional on every RW pod, which is what `olcServerID` has done since ADR-017; costs one upgrade roll of RW pods (RO pods unaffected, their template is byte-identical). The 1↔2 boundary had been written down as a deliberate exemption in the guard test's own comment* *Amended 2026-10-08: the zero-trigger rule is about side-effect rolls (another resource's lifecycle, scaling, derived state, an operator upgrade); a field whose purpose is to change the pod — an image, `resources`, `logLevel`, `monitoring.enabled` — rolls when the user changes it, and its unset/off state must be byte-identical (pinned by golden pod templates in `exporter_sidecar_test.go`).*
- ADR-014: S3 backup/restore (slapcat→gzip→S3 via co-located Job; bootstrapFrom restore into a fresh DB) — *Accepted (impl + e2e green 2026-06-09; amended 2026-08-24: `SlapdRestore` is a rollback only without external peers — on a mesh member peers replay newer changes, so it is a local re-seed; true rollback is a mesh-wide human runbook)*
- ADR-015: Cluster DNS domain is resolved (CLUSTER_DOMAIN env → resolv.conf → cluster.local), never hardcoded — *Accepted 2026-07-05*
- ADR-016: Direct native pod-IP routing as a cross-cluster replication transport (alongside Multus/NodePort; `network.mode: pod-routed`) — *Accepted (impl + e2e green across three routed-pod-CIDR sites 2026-07-06)* — *amended 2026-08-26: replacing a pod invalidates every peer's syncrepl addresses, including via the scale-to-0 restore machine; measured recovery 130-268s, because address discovery rides on the 60s CSN-monitoring tick*
- ADR-017: `olcServerID` is a bare integer (`serverIDBase + ordinal + 1`), not the URL-list self-match form — sheds the FQDN/cluster-domain coupling that made serverID the ADR-015 boot crash surface — *Accepted 2026-07-17*
- ADR-018: Co-located PVC access — RWO is per-node, but any pod object naming a PVC (finished pods included) is a deletion lease that blocks pod re-roll; the operator reaps every Job it creates — *Accepted 2026-08-23*
- ADR-019: One accesslog DB per replicated data DB (`cn=accesslog-<dbname>` at `/accesslog/<dbname>`) — a shared log makes every write to one DB kick the other DB's consumers into full refresh; verified against slapd sources and upstream guidance — *Accepted (impl + e2e green 2026-08-25; amended twice the same day from the first live run — R8 step order + reference-counted delete, then the "never reuse an olcDatabase={N} DN across a delete" rule and per-pod stanza deferral; Consequences corrected: a missing `logbase` **halts** replication, it does not degrade to full refresh; amended 2026-09-12: adopts upstream's full index set — adds `reqDN`, `entryCSN`, `objectClass`, drops the no-op `default eq` — converged onto existing log DBs; amended 2026-09-14: **R8 withdrawn** — the operator no longer migrates a legacy cluster-shared log. Its reference-counted delete authorised itself from other databases' overlays (state the operator does not own) and `DropOverlay` was gated on the database it deletes, so a stranded `olcAccessLogDB` was unrepairable and fatal at the pod's next startup — slapd validates `logdb` online but resolves it offline in `accesslog_db_open`. Replaced by a manual runbook + an `slctl inspect` issue; the rule is ADR-026)*
- ADR-021: OpenLDAP 2.7.1 by default, built from a vendored Debian packaging fork — **the default STANDS; the reason does not.** ADR-040 decision 8 superseded it (2.6 as default) and was REVERSED the same day by that ADR's amendment: 2.7 stays, 2.6 stays `-ol26`, no trade. ADR-040 changes the default FLAVOUR (unsuffixed becomes pure) and the rationale — whoever takes the default never migrates (`images/openldap-deb/`); the 2.6 pair stays as `:<tag>-ol26` for hot-migration interop (ADR-011). ITS#9580 is fixed in no 2.6.x release and no distro ships 2.7; LMDB 1.0 makes 2.6→2.7 a dump/reload (`docs/OPENLDAP-VERSIONS.md` runbook) — *Accepted (images + single-site e2e green on 2.7.1 2026-09-11; the ITS#9580 storm red and mixed-mesh validation belong to the deferred multi-site session — a fresh single-site cluster measured 0 storm lines even on 2.6)*
- ADR-022: The syncprov sessionlog belongs on the data DB only — never an accesslog DB, where a successful replay would displace the minCSN guard and under-replicate silently. On by default at 5000 ops via `spec.replication.syncprovSessionlog` (tristate: unset→5000, 0→off, >0 verbatim) — *Accepted (unit red-first + e2e red/green on live clusters 2026-09-11); amended 2026-12-10: a delta-syncrepl database takes its journal as the session log and nothing else (ADR-056); the in-memory log and the sizes return when slapd can change the source live*
- ADR-023: Rolling volume replacement — an imperative, one-shot `SlapdRollingReplace` rebuilds pods from the mesh one ordinal at a time (ADR-012 case 2 promoted to an operation), gated on surviving redundancy and CSN convergence; headline use case: the 2.6 → 2.7 LMDB format break (ADR-021) without the ADR-014 outage — *Proposed 2026-09-12, implementation after v0.1.0*
- ADR-024: Where an OpenLDAP tunable lives — three placement classes (converged-per-pod as the default, bootstrap-time, create-only-by-nature), a spec field that cannot be honoured is rejected or converged but never ignored, and unset means slaptain's default rather than slapd's — *Accepted 2026-09-12; amended twice from live evidence: olcDbMaxSize and olcDbEnvFlags segfault slapd on a live modify, olcIdleTimeout/olcWriteTimeout and the monitor ACL MOD hang it — R1 membership is proven on a running pod; amended 2026-09-21: R1 says WHEN a tunable converges, not into which entry — `olcPasswordHash` moves to `olcDatabase={-1}frontend` because slapd 2.7 deprecates the global entry and warns it "may refuse to start" for module-provided schemes, which is the {ARGON2} case the backlog contemplates. Placement is per attribute and expressed as data, and the operator retires the copy an older version left behind. User-facing guide: docs/TUNING.md; amended 2026-12-06: `olcWriteTimeout` moves from "cannot be offered" to the startup-only class as `spec.tuning.writeTimeout` (ADR-034) — the first member of the server-global family that is not R1; `olcIdleTimeout` is unchanged and has no field; amended 2026-12-10: the 2026-09-13 live-modify "hang" of `olcWriteTimeout`/`olcIdleTimeout` was the pause freeze (688 live modifies, 0 hangs; strongly indicated, not proven), `olcWriteTimeout` moves to R1, and the fourth class goes with ADR-056*
- ADR-025: Seed is single-creator MESH-wide (founder-only: exactly one site carries `spec.seed`; peers sync). A multi-site seed race demotes one pod's suffix entry to a permanent hidden GLUE — invisible to ordinary searches (ManageDSAIT reveals it), frozen at the winner's entryCSN so all CSN health reads clean, silently breaking that pod and making every backup from it unrestorable. Fix set: e2e founder-only seeding; operator withhold belt (foreign-sid suffix creator → seed withheld — the OPPOSITE direction of the reverted verifySeedExists); restore preflight rejects a glue/RDN-less suffix entry (destroy-last); `SourceSuffixHealthy` on SlapdBackup; `DataPresent` all-pods; `slctl inspect` suffix-visibility + suffix-uuid-agreement; NO auto-heal (manual runbook in the ADR) — *Accepted 2026-09-13; amended 2026-09-14: following Decision 1 switched OFF Decision 5 — a never-seeded database (every non-founder site, migration, consumer-only, bootstrapFrom) never latched `SeedApplied`, so the per-pod suffix probe never ran; measured 4 of 6 databases on a healthy mesh. The probe is now ungated and the seed latch informs only what an all-empty reading means (`Unknown/NoDataYet` vs `False/DataMissing`, via the new one-way `status.dataObserved`); a ManageDsaIT-confirmed glue reports `False/GlueSuffix` on its own. One shared probe in `internal/suffixprobe` for operator, backup and slctl; amended again 2026-09-14: the all-pods rule now includes the **read-only fleet** — an RO-only divergence reports `False/DataMissingOnReadOnlyPods` (its own reason, because an RO initial sync makes it legitimately transient), phase-neutral, byte-identical at `readReplicas: 0`*
- ADR-026: What a `SlapdDatabase` reconcile may do to `cn=config` state it does not exclusively own — R1 `olcDatabase={N}` is a positional namespace, so re-resolve after any delete (implemented, correct); R2 never destroy shared state on evidence the operator does not own (another database's overlays, a hand edit — ADR-002 sanctions both; report and stall instead, because the bad state here is silent until a restart); R3 trigger a repair on the condition it repairs, never on a sibling artifact the same pass may delete. Origin: the withdrawn ADR-019 R8 migration stranded an `olcAccessLogDB` and made a pod permanently unbootable. R2/R3 are forward-looking guards — after R8's removal no live path violates them — *Accepted 2026-09-14*
- ADR-027: The replication identity is node-local, not an entry in the replicated tree — `cn=repl-<db>,cn=slaptain-auth` in a per-pod, never-replicated auth database on the data PVC, converged from the Secret (so rotation finally works). Kills the two-store class at its cause: the duplication is inherent to simple bind, but putting the verifier copy in the *replicated customer tree* is what made it shared multi-writer state (ADR-026 R2) and produced both the 19-day dead db2 link and a password-stripped copy. Fixed infrastructure: outside `DATABASE_DIRS`, so no new ADR-013 roll. SASL EXTERNAL/mTLS considered and deferred with its real marginal value recorded — *Accepted 2026-09-15 for what a single site can show; amended twice: 2026-09-14 (M1, the database + entries, additive) and 2026-09-15 (M2, the cutover — stanzas, ACLs and olcLimits and the operator's CSN bind all name the node-local DN, with the legacy grants RETAINED; identity convergence is now an ordering GATE that withholds syncrepl until every RW pod carries the entry; rotation measured at 52 s across four pods). Two live findings: the migration window is one-directional (a stanza carries one binddn, so a NEW consumer against an OLD provider fails — pin `externalPeers[].bindDN` meanwhile), and rotating the Secret mid-window strands the create-only legacy entry. Mesh-validated 2026-09-15 (86/2; the two failures were the gate firing on TLS-less fixture clusters whose auth database a pre-existing short-circuit never created — `runConvergenceSteps`, see docs/reconcile-loop-fixes.md). Mixed-VERSION mesh behaviour remains reasoned, not measured. Amended 2026-12-01: **step 4 landed** — the legacy entry is no longer created, granted (`olcAccess`, `olcLimits`, data and journal) or used for CSN monitoring or `slctl --as replication`; an existing one is left inert (ADR-026 R2) and the restore preflight's replication-password check is removed with it (ADR-014 amendment). Requires every peer on v0.1.1+ and no `bindDN` pinning a slaptain peer's legacy DN. Mesh-validated 2026-12-01 (three sites, 122/1; the failure is the pre-existing orphaned mkdir Job, docs/BACKLOG.md); migration scenario 7/7 2026-12-02*
- ADR-028: The mesh is a layer of its own — `SlapdMesh` (sites, network, trust) ← `meshRef` ← `SlapdCluster` (+ a `sites` subset selector) ← `clusterRef` ← `SlapdDatabase`/`SlapdSchema`. A mesh-scoped resource carries **no per-site fields**, so it is byte-identical everywhere and parity is existence + a hash; the single per-site fact is `SITE_NAME` on the operator's own chart, never in a CR. Four of nine cross-site invariants stop existing (the operator derives `serverIDBase` from a **declared, not positional** `serverIDIndex`, plus `externalPeers`, network mode and trust wiring); the rest survive as one chart applied identically. `spec.seed.site` replaces the e2e's seed-stripping, making ADR-025's single-creator rule a property of the spec rather than of a deployment procedure. Packaging unit is a chart, not a fused CR. `meshRef` + an explicitly set derived field is refused, never silently preferred. Operator fan-out to peer clusters rejected (ADR-026 R2) — *Accepted 2026-09-18: all 7 MESH-PLAN phases landed, three-site lab at 88/93 with zero failures, serverID slots reproduced exactly; amended 2026-10-05: the per-site stride moves from decimal 100 to hex 16, because a serverID is only ever read in the three-hex-digit `#sid#` field of a CSN — site 1 pod 0 now reads `011` where it read `065`. 8 bits for the site and 4 for the pod, asymmetric on purpose: pod ordinals are reused by a StatefulSet, site indices are retired forever, so the leaky axis gets the room. Creates one new bound — `ridLayout.podsPerSite` capped at 15, since a site's ordinal 15 would take the next site's base — enforced on the declared layout so `podsPerSite` stays the single bound on `spec.replicas`. Re-striding a LIVE site is still a defect (MESH-PLAN hazard 2); taken while every deployment was a recreatable lab. Deleting the hand-wired e2e path cost the only coverage of NodePort `uri` and static Multus `podAddresses` peers (docs/BACKLOG.md); the mesh `multus` branch is written but untested*
- ADR-029: TLS is on unless the user turns it off, and a missing certificate is a legible state — the **gate** shipped in v0.2.1: when TLS is on, the cluster controller reads the named Secret and withholds only the StatefulSet until it carries `tls.crt`/`tls.key`, reporting `TLSReady=False` with a reason that names the Secret (and never tearing down a running cluster whose Secret was deleted — ADR-027 shape). The **default flip** (`enabled` → `*bool` defaulting to on, `secretName` → `<name>-tls`) is deferred until the operator can issue certificates itself, since flipping it earlier only makes the first run worse. Cluster-root-CA issuing is documented, not recommended: kubelet-csr-approver denies that CSR shape outright (docs/TLS.md) — *gate Accepted 2026-09-19; flip Proposed*
- ADR-030: Ready means slapd **answers LDAP**, and nothing restarts a frozen pod — an exec `ldapwhoami -x` on loopback (WhoAmI reads no entry, so no ACL can break the probe; TCPSocket was disproven by the 874 s freeze, which accepted connections throughout while holding `readyReplicas: 3`). `startupProbe` 300 s so a slow LMDB open cannot prevent a cluster forming under `OrderedReady`; `readinessProbe` 60 s, chosen to sit well above a routine sub-second `cn=config` pause and far below the freeze. **No liveness probe** — restarting a pod mid-freeze is an ADR-016 topology event at every peer; a frozen pod leaves the Service, not the cluster. Headless Services publish NotReady addresses (landed first, alone, while still a no-op), because a NotReady pod that drops out of headless DNS is one the operator cannot converge and ADR-027 would answer by withholding syncrepl site-wide. The convergence question stays deferred where ADR-013 left it; the startup budget is an admitted guess above fixture size, awaiting the big-DIT e2e lane — *Accepted 2026-09-28; mesh-validated the same day (three sites, 98/0/1, nothing turned red — the specs that wait on `readyReplicas` now wait on a metric that can fail and still pass, at ~2% more wall clock). Pods reach Ready in 3-5 s; a pod mid-restart correctly read NotReady and recovered. Behaviour against an actual frozen slapd stays reasoned, not measured — that incident has never been reproduced on demand*
- ADR-033: Monitoring has three surfaces and a metric belongs to the vantage point that observes it DIRECTLY, never to one that would relay it — the API server (CR state, via kube-state-metrics' custom-resource-state, no slaptain code), the operator (cross-pod and cross-site judgments only it performs), the pod (slapd's own counters, over the pod-shared `ldapi` socket with SASL EXTERNAL and no credential — the reason CLAUDE.md gives for rejecting ldapi applies to the operator being a separate pod and does not carry to a sidecar). No quantity is exported twice; the one sanctioned overlap is `up`, because the three fail independently. Unreadable evidence is absent, never `0` (ADR-008 carried onto a surface with no `Unknown`). — *Proposed 2026-10-06; Surface 1 implemented and live on a three-site mesh the same day (docs/MONITORING.md); amended 2026-10-08 (supersedes decision 6): the monitor database is **R1, operator-converged and always present** (no switch — an off-transition would be a renumbering delete), its ACL a **constant** independent of the database set (`dn.children` on `cn=slaptain-auth` and on the peercred base, so the ldapi reader is UID-agnostic — no `olcAuthzRegexp`, nothing pinning UID 1024), and the 2026-09-13 "hang" re-measured as not reproducing (71 live replaces) and most likely the same-day `timeout=` freeze — indicated, not demonstrated. Same-day correction: `olcMonitoring` is on by default and inert live; what decides `olmMDB*` is **create order** — an mdb gets statistics only if the monitor database existed when it was opened, so the SlapdDatabase controller ensures it immediately before every ADD, and pods whose databases predate it need one restart. `back_monitor` is static in every image; nothing loads it. Steady state is one read per pod per pass and zero writes (e2e `monitor-at-rest`). The sidecar sits behind `spec.monitoring.enabled`, default off — opt-in, so an operator upgrade rolls nothing. Amended again 2026-10-08: Surface 3 is **our own exporter**, written against slapd not slaptain (imports nothing from the API, reads no CR), (tomcz/openldap_exporter is archived, imageless and cannot bind EXTERNAL) — revised 2026-10-11: curated, correctly typed families replace the upstream/mixin-compatible names (breaking; a coverage test holds the table to recorded 2.7.1 and `-ol26` dumps), plus `openldap_mdb_*`; collect on scrape, absent on failure, a 5 s socket deadline; its own binary (~16 MiB vs ~55 MiB as a `/manager` subcommand) — since 2026-10-11 its own module, image and version line, the operator defaulting to a compiled-in exporter release and passing no arguments, so an operator upgrade rolls nothing through the sidecar (the introducing release rolls monitoring-enabled clusters once); `/run/openldap` mounted read-only. Live 2026-10-09 on three sites (S3-c3). Amended 2026-10-09: **monitoring is site-local** — each site's Prometheus scrapes only its own ksm, operator and exporter sidecars, no site scrapes another, no Prometheus means no monitoring; the only global view is what the operator and CRs already hold (peer verdicts, exported locally). The central observer and its NodePort scrapes are withdrawn and `site` has no job any more. ServiceMonitors use `honorLabels: true` plus a target-`pod` labeldrop (else ksm/operator `namespace`/`pod` become `exported_*`); rules gain a `slaptain.slapd` group (exporter down, cn=Monitor unreadable (`openldap_up == 0`), dial/bind failing, LMDB fill net of the free list for data and accesslog, reader slots) and the peer joins key on (namespace, cluster, mesh, peer); no thread-saturation rule (Pending>0 measured at 2-9 of 16 active). Live on three sites the same day*
- ADR-035: ADRs conflict, and **no ADR wins by number, recency, or being cited first** — a collision is itself a decision, taken on the merits and recorded in both. Before 1.0 the clean design wins where compatibility and clarity pull apart (inverts at 1.0). Scope clarification that does the work: ADR-013's subject is the **SlapdCluster's life** — rolls nobody asked for, while a cluster runs — so an **operator upgrade is not one of them** and a new version may change the pod template once; rolling a fleet because a database was added or a replica count moved stays forbidden. First case decided: ADR-034 keeps its own `<cluster>-startup-config` ConfigMap rather than hiding its table in one named `database-dirs`, and pays the single roll — *Accepted 2026-10-15*
- ADR-020: An accesslog DB is at least as restrictive as the database it journals — *amended 2026-09-12: the replication identity also gets unlimited olcLimits on the data DB and the journal (slapd's default sizelimit of 500 capped every syncrepl search — found when a journal outgrew it live); never modify olcDbMaxSize on a live database (slapd segfaults — ADR-024 amendment)* — `to * by dn.exact="cn=repl-<db>,cn=slaptain-auth" read by * none` (the legacy `cn=replication,<suffix>` clause the ADR-027 cutover added was dropped again at step 4, 2026-12-01, with its `olcLimits` exemption); without it a data DB's ACLs are bypassable through its own change journal — *Accepted (impl + e2e green 2026-08-25; the bypass was captured live before the fix — an anonymous read of the shared journal returned `reqMod: userPassword:+ {SSHA}…` for a user whose `userPassword` the data DB denies)*
- ADR-034: **Superseded by ADR-056 (2026-12-10).** Startup-only configuration has a change path — the init container converges a declared table of `cn=config` attributes **offline at every pod start** (`slapcat`/`slapmodify -n 0`), the operator never writes one to a running slapd (a guard refuses it before the wire), and a divergence is reported, never applied. ADR-024's fourth placement class: re-converged at every start, change path a **restart**, which the operator does not take — a provider restart is an ADR-016 topology event at every peer. First and only member `olcSpSessionlogSource` (`SlapdDatabase.spec.replication.syncprovSessionlogSource: Accesslog`), whose live write is a double free reproduced 60/60 under ASan and byte-identical from 2.5.20 to master — no release to upgrade to; `olcDbMaxSize`/`olcDbEnvFlags` are candidates, deliberately not moved (R5, one customer per change) — *Accepted 2026-10-14; amended four times: the ConfigMap wire format `<attr>\t<suffix>\t<value>` in `<cluster>-startup-config`, where file-absent means unmanaged and file-empty means managed-and-nothing-wanted, so an operator that understands the table always writes the key; a dangling value is **latent** (`syncprov_db_open` reaches its backend check only on a NON-EMPTY database — measured both ways, an empty one starts fine), so the converger refuses on doubt and may fail the init container; the condition is named positively, `StartupConfigConverged=False`/`RestartRequired`, unreadable pods never counting toward False (ADR-025's rule); and the in-memory session log is **handed over, never dropped** — the swap is one offline `slapmodify` record decided from the pod's live state, so the database always has exactly one session log and slapd never reads the pair (the "wasteful operation" warning measured absent across a flip-and-return on three pods); amended 2026-12-06: **`olcWriteTimeout` is the second member and the first that is server-global** (`SlapdCluster.spec.tuning.writeTimeout`). The record keeps three fields with the literal `cn=config` where a database record names a suffix, so a converger that predates it refuses the line by attribute name, converges the rest and exits 0 (tested against the converger of v0.4.0, v0.5.0 and v0.6.0, and with real 2.7.2 tools). Unset is slapd's 0, and `slaptest` writes that out, so `0` and absent are one state on both sides; the converger writes only a whole number of 1 or more. The report is a `StartupConfigConverged` condition on the SlapdCluster, same function and rules as the SlapdDatabase's; read-only pods are included because the setting is the server's, not replication's*
- ADR-036: A pod that has not recovered **its own authorship** is read-only — a rebuilt pod reuses its serverID, and one local write makes its sync cookie claim it is current for that sid, so every provider suppresses exactly the entries it is missing (`syncprov.c:3043`, reached because a non-zero cookie skips the full-refresh fallback at `syncrepl.c:734`). Measured: write-free rebuild 50/50 recovered, written-to rebuild 0/50 and 1260 entries short, with `ReplicationConverged` True and `slctl inspect` 15/0 — **no CSN check can see this**, the vectors are genuinely identical. Fix: the data database is **created** `olcReadOnly: TRUE` (no window; read-only exempts no identity, rootDN included, and syncrepl bypasses the frontend so it keeps filling) and is released when every **declared** peer answered and none reports a higher `contextCSN[own sid]` — green-field falls out vacuously, no latch. Incomplete evidence holds; completeness unit is the peer **site** (bounded residual, stated). Whole-site loss plus partition is undecidable from inside the site, so a human decides it, by writing `olcReadOnly: FALSE` on the held pod's database entry, which the operator reads as released and never writes over. Entry counts and `olmSRSyncPhase` both rejected as the gate — *Proposed 2026-10-16, Accepted 2026-12-03; amended 2026-12-02 against the code: a lost DATA volume alone bypasses decision 1 (the init container stamps it offline) and so does a restore (the restore Job stamps it); a single site that lost every pod releases vacuously rather than freezing; a local witness is an ordinal below `spec.replicas` whose data PVC exists; `olcReadOnly` itself is the state, released on the connection that read the evidence; the condition sits on the SlapdDatabase. Plan: `docs/AUTHORSHIP-GATE-PLAN.md`. Amended 2026-12-03 three times: the repro needs replication lag, built with NetworkPolicies; a witness that does not serve the database holds nothing (asked by `namingContexts` before any bind — found on the first mesh cycle, where every database added to a running mesh was held); and how the two stamps work. Amended 2026-12-06: the hand release is the release for the undecidable case — decision 5 keeps its substance and loses its vehicle, the operator is `olcReadOnly`'s one writer again, and what is given up is the in-cluster evidence record and the machine-checked `NoPriorHistory` (the hold's reason carries the distinction: never release on `Behind`). The ADR opens with an "As built" summary of the mechanism after all amendments. Phases 1 to 4 built 2026-12-03; phase 2 mesh-validated (115/1); no e2e is dedicated to the hand release (`TestReadOnlyWrite` pins that `FALSE` is never written over)*
- ADR-037: The accesslog purge runs **where the writes are not** — `accesslog_purge()` deletes expired entries in an unpaced loop holding the accesslog environment's single LMDB writer, and every client write appends to that same environment, so a provider's purge blocks that provider's writes while reads keep flowing at ~75 %. Measured 2+2 at 100k ops/s: purging the write target costs a 30 s write stall per cycle and 3,384 ms peak p99; purging only the peer costs neither. The duty cycle is `write rate / delete rate` and the interval does not appear in it, so scheduling alone cannot help a provider that takes writes — and shortening the interval is **refuted**, not merely rejected (15 s vs 5 min: 18x disk read, p99 2.1 ms → 143-230 ms, 2.2 % of load dropped, no throughput gained). Decision: rotate the write endpoint via a Service the operator repoints, purge only inactive providers, in lockstep; `olcReadOnly` keeps its single ADR-036 owner and is **not** the rotation lever; the purge is unconditional, gated on operator-owned state and never on client behaviour. The operator controls **phase** — originally by delete-and-re-set (5a), since superseded by a local `logpurge` patch adding an epoch-anchored third value, which removes all three drift sources and makes a restarted pod rejoin its own slot. Rotation also keeps every provider's own sid advancing (ADR-036), a second and independent reason to want it. Optional, opt-in, with sizing left to the user. Purge *pacing* (`olcAccessLogPurgeBatch`, 2.7-only, never set by the operator) is option A and is blocked on upstream: measuring it needs read-heavy load against 2.7.x, which frees a shared entryUUID from an unlocked path (ITS#10597) — fixed only in master, and `olcAccessLogOld` is no way around it since it would break ADR-034's accesslog-sourced session log — *Proposed 2026-10-17. **Eleven amendments, and the premise inverted twice.** (1) the phase becomes a VALUE, retiring 5a's re-assertion and inverting 5's "no per-pod policy"; (2) the grid is specified (`T = n·t`, pod k at `k·t`, databases ALIGN rather than spread); (3) **staggering alone was measured and does nothing** — staggered arms land on the synchronised arm, so option C is withdrawn and per-pod phases are a prerequisite of rotation rather than a cheaper alternative; (4) the API, with four checks admission cannot make; (5) the patch reaches the default 2.7.1 image (`2.7.1-0+slaptain2`); (6) the first live run — a stock slapd refuses the three-field value at config-parse time and takes the WHOLE accesslog overlay ADD with it, so the fallback is written rather than "left"; (7) the connection lifetime is a **precondition, not a risk** — a Service never re-wires an established connection, so the feature is scoped to clients that re-dial; (8) the endpoint moves, and rotation OFF widens `<name>-write` to the fleet rather than deleting or freezing it; (9) the API consolidated — `olcAccessLogPurge` has three owners (ADR-024 R6), the database declares only `retention`, the cluster declares the schedule in exactly one of two mutually exclusive forms, which dissolved a measured outage-class defect (a database declaring an interval on a rotation-enabled cluster ended up with NO purge value at all, every pod, every site); (10) the fallback walk **degrades in the direction of the sign**; (11) **the endpoint has to move EARLY**. **Staggering the purges is free; moving the writes is what costs** — with writes pinned, rotation measured as baseline; with writes following the endpoint it cost 2.8 % of throughput, 99.9 % of the loss inside 30 s of a boundary, because the outgoing writer began purging at the instant its not-yet-aged-out connections were still delivering to it. `leadTime` (`d`) moves the endpoint `d` BEFORE the boundary and is a lookahead only — the purge grid is untouched and `leadTime: 0` is byte-identical to the behaviour it corrects. **Measured (2026-10-20, n=2, t=600s, τ=60s, 100k ops/s, same binary, matched 75-min arms): `d=0` → 93,686/s with 16.0M dropped and a 137,626 ms worst write latency; `d=180s` → 99,245/s with 57,167 dropped and 2,314 ms — 281x fewer drops, 59x lower worst-case latency, modify p99 flat at 1.9-2.9 ms. The per-boundary stall is GONE, not smaller.** Three corrections the measurement forced: **a lead MOVES the cost, it does not remove it** (the purge still runs, on the pod not taking writes, whose syncrepl replay stalls — `contextCSN` spread alternates 0.01 s ↔ 96-150 s on the slot rhythm and recovers unaided, so retention must exceed purge duration by a comfortable margin); **there is no single correct lead and the window CLOSES as the write rate rises** (`τ < d < t − P`, `P = w·n·t/r`; at t=600s the feasible `d` falls 456s→312s→240s→197s→168s as the offered load goes 100k→300k at the MEASURED r≈2500/s — and 420s→240s→150s→96s→60s at the 2000/s this record assumed before measuring, where 300k leaves no window at all. The 25 % error in `r` is the difference between a workable lead and an impossible one — a deployment that sets a lead once and then grows its write rate loses the protection **silently**, and the symptom reads as "the feature does not work" rather than "the lead is mis-sized"); and **never quote a delete rate** — our record said ~1,000/s, direct measurement says ~2,400-2,600/s under the same load, FLAT across a 42x range of purge sizes by the server's own timing line. A single coarser reading suggested a fall; it came from a second instrument, its duration is bounded rather than measured, and its range overlaps the others — so whether `r` falls at production purge sizes is **unmeasured**, and the open question is whether the two instruments agree at one purge size. Measure `r` at YOUR purge size, by both routes. **Every figure before the 2026-10-20 run was measured on 2.6.10, not the 2.7.1 default.** **Seventeenth amendment, 2026-10-22**: the third amendment's "staggering alone does nothing" measured WRITER THROUGHPUT, and was then over-read as grounds not to expose the configuration at all. Reads keep flowing at ~75 % on a purging provider, so a synchronised purge drops the WHOLE fleet to ~75 % read capacity at one instant while a staggered one degrades one pod at a time — a quantity no arm isolated. Honest statement: **inert for writer throughput (n=2, 100k ops/s); unmeasured for fleet read capacity.** The writer arithmetic generalises and needs no re-measuring: a pinned writer purges once per T either way, for the same duration, n-independent. Under ADR-039 the two halves become independently settable TIER-2 surfaces, each carrying its own evidence — purge staggering, and endpoint rotation alone (the ADR-036/ITS#9580 dormancy argument, never measured as its own arm) — while the charts keep offering only the coupled form measured end to end. Two API consequences if built: without purge phases `slotsFromWriteToPurge` has no referent and `leadTime`'s rationale evaporates, so two of four fields go meaningless and it wants a mode enum, not two booleans. User guide: `docs/PURGE-ROTATION.md` (the client contract first); placement facts in `docs/TUNING.md`. Operational notes: at `logLevel: 16640` the stats logging buries the purge line at high rates — use `16384` when purge timing matters; the `contextCSN` spread peak is a usable proxy for `P` (139 s observed against 136 s predicted)*
- ADR-038: **Delta-syncrepl is what slaptain builds; plain syncrepl is what it migrates from** — the Phase 2 choice nobody recorded, with five ADRs standing on it (019/020/022/026/034) and a failure ledger shaped entirely like an accesslog, which is why "just use plain syncrepl" keeps coming back. Decided on two source facts: deltaMPR merges conflicting writes **per attribute** by searching its own log (`syncrepl.c:3073`, `op2.o_req_dn = si->si_logbase`) where plain syncrepl drops the older modification whole and silently (`dn_callback`, `:6119`) — the decisive difference for a mesh whose write window is a WAN round trip; and dropping the log removes the ITS#9398 storm (arm 3 at `syncprov.c:3457` is guarded by `si_nopres`, true only on a log DB) but **not** the ITS#9580 dormancy class, which simply relocates into `syncprov_findcsn` (`:3514` says so in its own TODO) and pays in present phases. Upstream states no default; the guides frame delta as a workload optimisation and ITS#10178 (milestone 3.0.0) records deltaMPR's three conflict strategies as mutually incompatible — **our RO fleet is the second one**, now recorded, not fixed. `deltaSync: false` stays as a migration-interop escape hatch (its only user is `e2e-migration.sh`'s fake-prod cluster) and is not a deployment mode; supporting both internally rejected against ADR-028's one-path rule. Reopens on two numbers we do not have: present-phase cost at target scale, and the real conflicting-write rate — *Accepted 2026-10-17*
- ADR-039: **Two tiers of support — validated, and configurable** — "supported" was doing two jobs: *have we validated this for production* and *will the operator produce a functionally valid cluster if you set it*. Conflating them withholds a knob rather than labelling it, and costs the project the one thing it needs from users — somebody running the arm we did not run. **Tier 1** is measured, e2e-covered, sized in the docs, reachable through the Helm charts, and gets an `UPGRADING.md` entry when it changes. **Tier 2** is functionally valid, honestly reported, **off by default and labelled wherever it is offered** — charts MAY expose it, because a research vehicle nobody can find is not one; the property that matters is that nobody reaches it by accident, not that nobody reaches it at all. Labelled in the CRD field documentation because `kubectl explain` is what people read, and in the chart values beside the key — and **the evidence travels with the knob**: what is measured, against which quantity, and what is unmeasured. Tier 2 is NOT a staging area for unfinished work; code that does not work is unmerged, not tier 2. The rule that would have prevented the mistake: **a refutation names what it tested** — "measured and does nothing" is a property of a configuration against a quantity under a load, and an argument from it must show the quantity measured is the quantity claimed. A tier attaches to a **surface, not a field** — `image.tag` is ordinary and supported *and* is how you reach the `-ol26` pair, and the field does not change tier because one of its values is lower-tier. ADR-038 R2 (`deltaSync: false` is an escape hatch, not a deployment mode) is retroactively the first instance; ADR-037's rotation the second; promoting `-ol26` from interop lane to deployment target would be the third, and ADR-028's one-path rule is what prices it. **The first enforcement rule — "absent from the charts", enforced by grep — was tested against the tree before acceptance and failed twice**: it condemned `spec.rotation`, whose chart example is the only path by which the feature gets e2e-tested, and it could not express the `image.tag` case at all — *Accepted 2026-10-22*
- ADR-040: **What a data-plane image is called, and which one a cluster runs** — a slapd tag today names the slaptain release and nothing else, so the OpenLDAP version is invisible, `-ol26`/`-ol26src` name neither which 2.6 nor which patches (a LABEL was added to compensate), the patched build is the default so ADR-037's prerequisite is implicit, and — the non-cosmetic one — **the default image decides an on-disk format while the operator sets it from its own tag**, making any default move a forced migration of every cluster that said nothing, arriving on operator upgrade, at every site. Decisions: (1) tag `<slaptain>-ol<openldap>[-slaptain]`, the OpenLDAP component DERIVED from `debian/changelog` or `dpkg-query` and sanitised for OCI, `-debug`/`-asan` still orthogonal suffixes — Strimzi's shape, and in fact today's scheme with the default flavour's suffix elided, so the defect was the elision and the opaque vocabulary, never the ordering; upstream-dominant (k3s/CNPG) REJECTED because it is wrong for `slapd-init`, which carries slaptain behaviour implementing a contract with the operator, and because CNPG can lead with upstream only since its images are consumable across a range while ours are a matched set; (2) **the unsuffixed build is PURE, patched requires the token** — inverting today's meaning, which gives ADR-037 a real two-act opt-in (turn it on AND ask for an image that can express it). **REFINED by the amendment, not reversed**: the naming, the inversion and the sequencing all stand, but the tag stops being how a USER asks for a flavour — `select.flavour` is — so decision 2 governs what an artifact is CALLED and the selector governs which one is CHOSEN. The alias inversion LANDED in v0.5.0: the unsuffixed tag is the pure build and the patched pair moves to `<tag>-ol2.7.1-slaptain`; (3) provenance in OCI labels, derived not asserted, with `slapd -VV` as the second route; (4) ~~a cluster records the data-plane version it was born with~~ — **DELETED, never implemented** (amendment): the probe must mount the PVC, which ADR-018 calls a deletion lease, and the cache goes stale in exactly the migration it exists to protect — decision 5's own objection, which the ADR failed to apply to itself. The selector replaces it: the user's declaration IS the record, it lives in their GitOps source, and the operator never writes to their spec; (5) **detect to refuse, not to choose** — a preflight withholds a pod whose image cannot open its volume and says so (ADR-029's shape), while inferring the image FROM the volume is rejected: the init container is the same image pair, so it cannot read the volume either, and autodetect that overrides a declaration fights a user who is deliberately upgrading; (6) **branch on observed capability, not a version string** — `isPurgeArityRejection` is the shipped precedent, and the axis that actually matters today is patched-vs-pure, not 2.6-vs-2.7. (7) **exactly one OpenLDAP version line is tier 1, in BOTH flavours**, the other tier 2 — because a tier-1 cell is a standing bill of one mesh cycle per release and the two axes (patched/pure, 2.6/2.7) would otherwise be four cells; the patch axis is forced (promising nobody must run our patch is incompatible with pure at tier 2), the version axis is a single answer by definition, and `SLAPD_TAG_SUFFIX` already makes the second cycle a run rather than a harness; (8) **the default version stays OpenLDAP 2.7 and becomes `pure`** — decision 8 was accepted as "default 2.6" and REVERSED the same day by the amendment, so ADR-021 keeps its central choice and loses only its reason (it held 2.7 for ITS#9580, retracted by its own 2026-10-04 amendment). The reversal: ITS#10597 is temporary and self-resolving (2.7.2, inside the same format line, no migration), a migration is permanent, and trading a time-limited bug for a permanent migration is the wrong trade — **whoever takes the default never migrates**. 2.6 becomes the tier-2 line, reached through the selector. **The selector replaces decision 4** (born-with pinning, DELETED not implemented — the probe mounts the PVC, an ADR-018 deletion lease, and the cache goes stale in exactly the migration it protects): `spec.images.slapd.select.{storageFormat,flavour}`, defaults `lmdb1.0` + `pure`, driving BOTH images so "pin both or neither" is unviolatable. Keyed on storage format, not version, so newer builds keep shipping under one selection. **IMPLEMENTED in v0.5.0**: it drives BOTH images, an explicit tag still wins, and every data-plane call site resolves through one function (e2e `image_selector_test.go`, whose teeth were proven by an operator that applied the selector to `slapd` only). **Execution order**: pin the Debian version (landed) → patch out of `series`, build the pure pair, mesh-cycle it (landed; cycle B 109/2, both explained), invert the alias → selector + preflight → THEN flip the default flavour. **All of it landed in v0.5.0**, the version-string collision included: the revision token is derived from `SLAPTAIN_PATCHES`, so a patched build reports `+slaptain<N>` and a pure one `+pure<N>`, asserted by a symmetric build gate — which is what `PurgePhaseUnsupported` tells operators to check with `slapd -VV`. Revisit condition: if images ever become independently consumable across a range, flip decision 1 — *Accepted 2026-10-22 and **amended the same day**: decisions 4 and 8 are deleted/reversed and the selector replaces both. Read the amendment before any decision section. ADR-021's default is NOT superseded; its rationale is*
- ADR-041: **A pod says what format its volume is, before slapd blames the disk** — implements ADR-040 decision 5, whose mechanism was open. Measured 2026-10-23: a 2.6 image on 2.7 volumes crashloops with `MDB_INVALID: File is not an LMDB file (-30793). **Restore from backup!**` — the volume is HEALTHY, and on a slaptain cluster that advice is the ADR-014 scale-to-0 machine over good data. Not `MDB_VERSION_MISMATCH` (a source read predicted it; LMDB 1.0's meta page change means 2.6's reader never reaches the version check), and it names `cn=slaptain-auth` — the first mdb opened, which the user never declared. The init container passes cleanly (it only writes configuration). **And the state is not reversible from the spec**: correcting `storageFormat` updates the template but `OrderedReady` will not replace an unhealthy pod, so the broken pod blocks its own replacement (five restarts, no progress; a manual `kubectl delete pod` recovered it in <15 s, databases intact). Decision: the **init container** reads each `data.mdb`'s magic + format version — the only place with the mount and no new ADR-018 lease, and it must be before rather than after because init containers do not re-run on a container crash and the runtime image has no shell (ADR-030). **Four answers, each a different next step** (matches / mismatches / unknown version / no magic); **refuse ONLY the certain mismatch**, record everything else and let slapd proceed. **The detector must be able to EXONERATE** — "the format is correct, look elsewhere" is most of the value, because a detector that can only accuse will eventually accuse wrongly, which is exactly how `MDB_INVALID` came to carry a restore instruction. Report the reading ("no LMDB magic"), never infer the condition ("corrupt"). The image's own format version is derived **from behaviour** — build a throwaway DB with our own `slapadd` and read it with the shipped detector — not by parsing `#define MDB_DATA_VERSION ((MDB_DEVEL) ? 999 : 3)`, which a naive grep reads as 999; that doubles as the gate. Rejected: `slaptest` without `-u` (authoritative yes/no, but answers *whether* not *why*, relays the misleading message, and creates the env on a fresh volume — kept in reserve) and dual-flavour `mdb_stat` (three answers by elimination instead of four, cross-version binaries in four image cells, and a missing foreign binary reports corruption on a healthy volume). A stale format table can only worsen a *message*, never a *decision* — which is why the fragile instrument is safe on the explaining path and would not be as a gate. Does NOT fix the stuck pod (separate, in `docs/BACKLOG.md`); the reverse direction (2.6 volume under a 2.7 image — the one the migration runbook travels) is **unmeasured** — *Accepted 2026-10-23*
- ADR-044: **The operator caches only what it labelled** — no cache options meant a cluster-wide informer for every Secret, ConfigMap, Service, StatefulSet, Job and Pod, Helm release Secrets included: 553Mi on an 84-namespace cluster against a 128Mi limit, OOM before the first reconcile. Everything the operator creates carries `app.kubernetes.io/managed-by: slaptain` and `ldap.chuck-chuck-chuck.net/cluster: <SlapdCluster name>` (Pod templates included, selectors never; names over 63 characters truncated), the cache filters those six kinds on the cluster label being present (`Cache.ByObject`; the CR kinds stay unfiltered), a Secret several clusters share carries `cluster: multi_cluster` (the `_` keeps it from ever naming a cluster), and a miss on a filtered kind is read again from the API server, which is how user Secrets are read. The operator labels only objects a slaptain CR controls; `<db>-credentials` has no controller reference and `mesh-share-credentials.sh` creates one under the same name, so an existing one stays unlabelled. `managed-by` cannot be the filter: the charts set it to `Helm`. Costs one roll per cluster on upgrade; memory after the change is unmeasured — *Accepted 2026-10-27*
- ADR-045: **The data database's syncprov checkpoint defaults ON (`100 10`), for a reason that is not the accesslog's** — `contextCSN` reaches disk by THREE paths, not two: a checkpoint, a clean shutdown, and the pod's own consumer side (`syncrepl_updateCookie` modifies the whole vector, and `check_syncprov` refreshes it from syncprov's live values first), which is the asymmetry ADR-024's 2026-10-23 amendment said was unexplained — a log DB has no consumer, so its damage is permanent (ITS#9398) where a data DB's self-heals. **The repair upstream documents does not run on back-mdb**: the Admin Guide's startup scan for `entryCSN` greater than the stored `contextCSN` is `FIND_MAXCSN`, gated `!SLAP_DBCLEAN( be )` (`syncprov.c:4096`) while `back-mdb/init.c:117` sets the flag unconditionally (`/* mdb is always clean */`), identical in 2.6.10 and 2.7.1 — so the documented COST of omitting a checkpoint (a slow scan) is one we never pay and the undocumented consequence (a stale, unrepaired advertised `contextCSN`) is one we always do. Measured 2026-10-31 on `2.7.2-0+pure1`: no checkpoint → `contextCSN` absent after `SIGKILL` and **regenerated AHEAD of all content** at restart; `5 1` → the stale on-disk value served unrepaired with entries beyond it. Two-node: a stale own-sid value self-healed on the first outbound refresh (the staleness is what makes the peer believe it has changes), so `"consumer state is newer than provider!"` (`syncprov.c:3384`) never surfaced in three runs. Ranked exposure: the provider refusal (measured self-healing; residual is the startup race and an idle mesh, reasoned); a replay of the pod's own recent writes, degrading to a full refresh if the staleness outruns `retention` (reasoned); **a non-replicated cluster has no third path at all**, so every unclean stop regenerates `contextCSN` ahead of content and the pod will then discard its own entries when a peer replays them — ADR-036's hole without PVC loss; and nothing reports any of it (`ReplicationConverged` reads it as divergence). Everybody else checkpoints the data DB (upstream's delta example `1000 60`, Symas KB and Ubuntu and Bitnami `100 10`) and nobody checkpoints the log DB — **we are inverted on both** — and our own charts, demo, samples and EVERY e2e fixture already set `"500 15"`, so the unset state is the one shape the suite never runs. `1 1` rejected (closes the window, but doubles data-environment writes on the hot path, unmeasured — the accesslog's value was bought with a load arm, this one would not be); `500 15` rejected (no provenance beyond the man page's example, which is how it reached our fixtures). **Two backlog objections retired**: the checkpoint sets `o_dont_replicate = 1` and `accesslog_response` skips such ops (`accesslog.c:1659-1661`), so it NEVER writes to the accesslog — ADR-037's scarce resource is untouched, the cost is one suffix modify in the data environment per `<ops>` writes; and the default is a converged attribute, so moving it later is one value per pod, not the ADR-040 decision 8 forced migration. The window narrows but does not close (checkpoints are only tested after a successful write, so the last write before an idle period is never flushed) — what the default removes outright is the regeneration-ahead-of-content case. **The convergence question is answered and R1 does not inherit it** (2026-11-07): the accesslog default fails to retrofit because `ensureAccesslogSyncprovCheckpoint` CONSTRUCTS the overlay DN (`olcOverlay=syncprov,<dbDN>`) and base-searches it, while slapd stores the indexed name it assigned on the ADD (`olcOverlay={0}syncprov,…`) and answers the constructed form with `No such object` — which that code reads as "no overlay yet" and returns success, so the convergence is dead on exactly the overlays it exists for and alive nowhere else (its own `docs/BACKLOG.md` entry). The DATA DB's checkpoint resolves the DN instead (`ensureSyncprovTunables` searches `(objectClass=olcSyncProvConfig)` one level down and takes `sr.Entries[0].DN`, `slapddatabase_controller.go:1424-1434`), unconditionally every reconcile — *Proposed 2026-11-07*
- ADR-046: **Branch images go to a public dev/ path, tagged by branch, and expire** — a pull request labelled `dev images` gets images on every push, under `ghcr.io/<owner>/dev` and tagged with its branch name as a slug (pin by digest for a fixed build). Removing the label stops builds and keeps the images. They go after 7 days or when the pull request closes; cleanup names the `dev/` packages one by one, so mainline and release-candidate images are out of its reach. Release candidates stay with the releases; branch charts wait until a chart can carry image tags and digests — *Proposed 2026-10-29*
- ADR-047: **CI architecture: images build with BuildKit in CI, so development needs no local hardware**. The goal is CI/CD a contributor can use remotely: no local hardware, a branch deployable to any remote cluster, fast container builds. Images build in CI (`main`, tags, PRs labelled `dev images`, ADR-046); a laptop build is optional. `docker-bake.hcl` is the one build graph and CI runs it directly; the Makefile image targets are a convenience layer of aliases. podman leaves the build path. A pair's packages are a stage of `images/openldap/Containerfile`, built once per flavour in one bake run. `linux/amd64` pinned. GitHub-hosted runners for now (one job per flavour, GHA layer cache: 219 s cold, 28 s warm), Namespace deferred until upstream activates it, probably hybrid later. e2e in CI prepared, not decided. One-command branch deploys wait for the charts to pin images by tag and digest — *Proposed 2026-11-08*
- ADR-048: **The slapd image sets slapd's open-file limit.** slapd reads the soft `RLIMIT_NOFILE` once and uses it as both its descriptor allowance and the length of its connection table, and it never raises it: 47 MiB at 65,535, about 720 MiB at 2^20 (718 bytes per slot), no listener at 2^31 (kind on GitHub runners; cause unmeasured, either the per-slot init loop or an `int` overflow), and 1024 descriptors in total under systemd's `1024:524288`. `FD_SETSIZE` does not bound it, the clamp is in the `select(2)` path only. A C launcher is the runtime `ENTRYPOINT` in both slapd Containerfiles; it sets the soft limit to `min(hard, 65,536)`, lowering or raising, logs the soft and hard limit slapd starts with as the first line of the pod log, and `execv`s slapd, which keeps PID 1. **The operator sets `args` and never `command` on the slapd container**, since a `command` skips the launcher without a symptom (`TestSlapdContainerKeepsImageEntrypoint`). Hard-coded; a future `spec.tuning.maxOpenFiles` (ADR-024) and the planned Go init take it over. *Proposed 2026-11-09*
- ADR-053: **The operator can be confined to a list of namespaces, and the namespace is the boundary** — the operator ran under one ClusterRole with every verb on `secrets` in every namespace, `delete` included, which no code uses (one marker grants `services;secrets;configmaps` together). Inside a namespace the Secret verbs are not the boundary: anything that creates pods can mount any Secret there, and RBAC cannot filter by label (ADR-044 filters the cache, not authority). Decision: the default stays cluster-wide; `charts/operator` `watchNamespaces` renders the SAME ClusterRole bound by one RoleBinding per listed namespace and no ClusterRoleBinding, and the manager sets `cache.Options.DefaultNamespaces`; leader election stays in the release namespace. The directory belongs in a namespace of its own. **No reference crosses a namespace** — audited 2026-12-07, every Secret/CR reference resolves in the referencing CR's namespace and the operator reads no cluster-scoped kind; new fields keep it so. Secret `delete` and `update` are dropped in both modes (`get, list, watch, create, patch`), and the chart's ClusterRole is rendered from the generated role. A CR in an unwatched namespace is ignored without a word (the operator has no right to say so); adding a namespace is a `helm upgrade` plus restart; a compromised operator is a compromised directory in either mode. Several instances on disjoint namespaces: not supported (shared CRDs) — *Proposed 2026-12-07*
- ADR-054: **Published images carry an SBOM, provenance and a signature, and the SBOM sees OpenLDAP** — sources were already pinned (base images by digest, the upstream tarball by sha256, the Debian packaging vendored and built with `dpkg-buildpackage`), but nothing let a deployment check that from the image it pulled: no signature, no SBOM, provenance explicitly off (b21f128, for the single-manifest shape). **Measured 2026-12-07 (syft 1.18.1, v0.6.0):** `slapd-init` lists `slapd 2.7.2-0+pure1` and friends, the operator 115 Go modules, but the **`slapd` runtime image lists only the distroless base — no OpenLDAP**, because the staging root is assembled with `cp` and the dpkg records stay behind; a plain buildx SBOM would publish that empty answer, signed. Decision: write `/var/lib/dpkg/status.d/<package>` for every package the staging step takes files from (distroless's own convention), unowned files other than the launcher fail the build; a gate scans the image and requires `slapd` at the built version (red against today's image first); SBOM + SLSA provenance `mode=max` as flags on the publish workflows only, so local builds and lab import paths keep the single manifest; keyless cosign on every pushed digest in all three publish workflows (`id-token: write`), branch images included; docs on `cosign verify` and digest pinning. Rejected: buildx SBOM alone, a builder-stage SBOM, dpkg in the runtime image, long-lived keys, `mode=min`, distribution binary packages as the source (none ships 2.7; Debian's 2.6 is `-ol26`), and builds in another CI or registry (ADR-050 is the rebuild route) — *Proposed 2026-12-07*
- ADR-055: **A single writer, held by one pod until that pod cannot take writes** — the recommended deployment is one writer (no conflicting writes for deltaMPR to merge per attribute, ADR-038; ADR-036's exposure shrinks to that pod; it is ADR-037's measured pinned-writer arm), and nothing expressed it: `<name>` spreads over the fleet and `<name>-write` existed only while the rotation moved it. `spec.singleWriter.enabled` publishes `<name>-write` on one RW pod, sticky (stays while eligible, else the lowest eligible ordinal, never back), the Service's selector being the record; no eligible pod keeps the selector; a move is a routing change, not a promotion (every pod is a provider), so nothing is fenced and a held connection's writes stay legal. Reported as `SingleWriterSelected`. Composes with `PurgeOnly`; with `PurgeAndWrite`/`WriteOnly` refused as `WriteEndpointDeclaredTwice`. Off widens, never deletes, never created unasked. Per site; a mesh-wide writer needs an external consensus store (backlog, post-1.0). Tier 1, pure build. Rejected: a documented hand-written Service (outage when pod-0 goes, blind to the authorship hold), a `Pinned` rotation mode (tier-2 feature named for the purge), hold-and-report, return-to-home — *Proposed 2026-12-08; implemented with unit + envtest + single-site e2e, multi-site unvalidated*
- ADR-056: **The journal is the session log, set at pod start; the startup-only class is retired** — slapd frees memory twice when `olcSpSessionlogSource` is set on a running server (measured under ASan on 2.6.10, 2.6.16 and 2.7.2), and ADR-034's apparatus (table ConfigMap, guard, handovers, stand-in, `StartupConfigConverged`) existed only to let that value change; a mesh cycle found it leaving a database with no session log. Every delta-syncrepl data database takes its own journal and nothing else; the init container sets it at every pod start from the pod's own `slapd.d` (the pair is the property: a source with an `olcSpSessionlog` beside it is corrected; refuses on doubt), the operator writes neither attribute. `syncprovSessionlogSource` admits only `Accesslog`, `syncprovSessionlog` only unset (field-level CEL, so ratcheting passes an untouched stored value; a stored one is reported as `TunablesConverged=False/SessionlogSourceUnavailable`). `olcWriteTimeout` converges live (R1). The leftover ConfigMap is deleted when controlled; both controllers drop the stale condition. Decision 8: the SlapdCluster controller **restarts** (deletes) a read-write pod whose database's syncprov overlay lacks the source and was created after the pod's init container finished — once per pod born without its databases (new cluster, PVC-loss rebuild, restore), after all of them exist, and once per pod per database added later — one pod at a time, gated on a Ready, non-rolling, non-restoring fleet; decided on the merits against ADR-034 R3 and ADR-013/ADR-035 (pointers in both), because the alternatives are a hidden behaviour difference (an in-memory stand-in) or a runbook step nobody performs. Costs: one restart per RW pod born without its databases and one per RW pod per added database, each a topology event at every peer (ADR-016); one roll per cluster at the upgrade. Way back named: when slapd sets the source live, both fields widen and converge live and the restart goes — *Proposed 2026-12-10; implemented with unit + envtest + single-site e2e*

---

### slctl — Diagnostic CLI

`bin/slctl` (also installed to `/usr/local/bin/slctl`) is a diagnostic and management tool
for SlapdCluster resources. Source: `operator/cmd/slctl/`.

**It is the default way to reach a cluster, not merely an option.** Reaching slapd by hand
means a `kubectl port-forward`, a `kubectl get secret … | base64 -d`, a bind DN assembled
from the right resource, and a background process to kill afterwards — four chances to get it
wrong, repeated in every script and runbook that does it. `slctl` discovers all of that from
the CRs. So: **do not hand-roll port-forward + ldapsearch plumbing** in docs, runbooks,
scripts or ad-hoc debugging. Reach for `slctl ldapsearch` / `ldapadd` / `ldapmodify` /
`ldapdelete`, `slctl inspect`, `slctl aws`, `slctl debug`. `--verbose` prints the equivalent
raw commands (password masked) when you need to show the mechanism or hand someone a
one-liner that does not need slctl.

Two traps worth knowing before you conclude it does not work:

- ADR-052: **Conservative and experimental — what slaptain owns of upstream's behaviour.** **The reference is a well-run, human-operated slapd deployment, not a perfect slapd**: slaptain's production claim is that it operates unmodified slapd correctly, and inheriting slapd's flaws is within that claim; a flaw of slapd is fixed in slapd (its configuration, or upstream), never taken over. **Two axes, with a one-way dependency**: the binary (unmodified / patched, ADR-040 `select.flavour`) and the operator's behaviour (validated / experimental, ADR-039), and a feature stands no higher than what it requires — a patched binary is experimental by definition, so "patched + validated" is empty by rule. The conservative flavour, the one meant for production, is the unmodified binary operated correctly: a safe setting of slapd's own knobs (ADR-045) and the right order of interventions (ADR-036's gate, done with `olcReadOnly`) belong there, a patch never does. Mitigations of inherited behaviour are experimental: opt-in, best-effort, labelled, never ownership. Upstream issues go upstream with a reproduction. So the purge rotation (ADR-037) is experimental because it needs the patch for the purge phase, the 2026-12-04 pause freeze (a `cn=config` pause waiting on a thread blocked writing to a consumer that no longer reads) is slapd's and bounded by slapd's own `olcWriteTimeout` (offered as `spec.tuning.writeTimeout`, converged live (ADR-056), no default; the operator-side `spec.configWriteGuard` is withdrawn, ADR-002 amendment 2026-12-06), and the e2e suite cleans up the lab conditions it creates — *Proposed 2026-12-05, revised 2026-12-06 before acceptance*
- ADR-043: **Placement is the user's, with one default the user does not have to know about** — a three-node site was measured with two of three RW pods on one node and the RO replica sharing a node with a writer, because the operator exposed no placement control at all. Sharper here than for a typical workload: the PVCs are RWO on local storage with `WaitForFirstConsumer`, so the volume binds where the pod first lands and the pod is pinned there for the life of the PVC — **a bad spread is permanent**, and correcting it is ADR-012 case 2. `spec.placement` carries five raw Kubernetes pass-throughs (`topologySpreadConstraints`, `nodeSelector`, `nodeAffinity`, `tolerations`, `priorityClassName`) applied to both pod templates, plus ONE generated constraint PER FLEET when the user declares none (`maxSkew: 1` on `kubernetes.io/hostname`, `ScheduleAnyway`) — per fleet because a combined group lets every writer share a node while the totals look even; `nodeAffinity` rather than the whole `affinity` struct, because the pod half stays reserved for the cross-fleet separation this ADR defers. `ScheduleAnyway` not `DoNotSchedule`: the latter plus a bound local PV deadlocks. The opt-out needs `*[]T`, not `[]T` — `omitempty` drops a zero-length slice as readily as a nil one, so decoding kept the absent-vs-empty distinction while ENCODING collapsed it, and a typed client doing Get/modify/Update silently restored the default it had just been told to drop (same shape as `SlapdBackup.podAffinity`'s `*bool`); Helm's `with` has the identical bug, hence `kindIs "slice"` in both charts. User guide: `docs/PLACEMENT.md` — *Accepted 2026-10-29; validated at the StatefulSet-template level on a single-node cluster, so the deadlock and the one-roll-nothing-moves behaviour stay reasoned*
- **A stale binary reads as a broken cluster.** `/usr/local/bin/slctl` is whatever was
  installed last, and against newer CRDs it fails with an unmarshal error that looks like
  cluster damage. `make build-slctl` (or `make install-slctl`) first when working on a branch
  that changed the API.
- **`--as` selects the identity, and the default is the DATA admin.** Anything under
  `cn=config`, and any accesslog DB, needs `--as config`; the data rootDN is genuinely denied
  there (ADR-020). That is a different database with a different rootDN, not a failure.

The e2e suite is the deliberate exception: it talks to pods directly because it is testing the
endpoints themselves.

| Command | Purpose |
|---|---|
| `slctl status [-n ns] [name]` | Quick overview: phase, replicas, replication, conditions |
| `slctl inspect [-n ns] [name]` | Per-pod LDAP queries + automated consistency checks (CSN convergence, topology, stanza counts). Per-database quantities are gathered and judged **per data suffix** — `contextCSN` is probed for every non-`cn=` naming context and the `csn-convergence` verdict is the worst over databases, naming the one it indicts (ADR-008 amendment 2026-09-14), alongside the ADR-025 suffix probes. `--short` for CI (checks only — every database's verdict still shows). `--json` carries `pods[].contextCSNBySuffix`, `pods[].syncReplBySuffix` and `pods[].multiProviderBySuffix`. Since 2026-09-28 the same per-suffix rule covers the syncrepl side: `syncrepl-stanza-count`, `syncrepl-skip-self`, `multi-provider`, `external-syncrepl` and `rid-uniqueness` judge **every replicated database** (scoped by the CRs' `replication.enabled`, so a non-replicated database is not held to a stanza count), and the per-pod display labels each stanza set with its suffix. `rid-uniqueness` is now cross-database, which is the collision it exists for (ADR-031 per-DB `ridSegment`). `accesslog-mincsn` (2026-10-11) is the ITS#9398 storm detector: on every RW pod's accesslog DBs, read as the config admin, every `minCSN` sid must appear in `contextCSN` — a missing one means that pod refuses every consumer of the log with `sync cookie is stale`, while `csn-convergence` stays green (docs/ITS-9398-STORM-SIGNATURE.md); `tests/e2e.sh` runs it on every site after the suite. Exits non-zero on check failure |
| `slctl rid decode <rid>` | Read a syncrepl RID back as the coordinate ADR-031 made it: `rid = 1 + segment·M + offset`, `M = podsPerSite + maxSites`. **Works with no cluster** — the default layout (`8x12`) is compiled in, so the offline path is the base case and not a degraded one; `--offline` pins it, `--layout <P>x<S>` decodes against another mesh's shape. **Does better with one**: the segment resolves to the SlapdDatabase declaring that `ridSegment`, the peer site index to the site declaring that `serverIDIndex` (ADR-028), and the layout comes from the `SlapdMesh` actually in force. `--cluster` only needed when the namespace holds more than one. **It has no failure channel — it has five answers**, each a different next step for the reader (ADR-031 Consequences): a coordinate; `reserved` (rid 0, never allocated — look for an unassigned stanza); `outside-matrix` (inside slapd's 0..999 band, above this layout's `C·M` — most likely a stanza written before the ADR-031 renumber, and the one case this command exists for); `outside-band` (not a replica ID at all); `layout-unusable` (the fault is the layout, not the number). Anything unresolved is said in words — "no SlapdDatabase of cluster … declares ridSegment 15" — never left as silence, which would read identically to "resolved to nothing"; a layout that could not be read is decoded against the defaults and **labelled untrusted** rather than silently assumed. A local offset names the pod at that ordinal **of the site the stanza came from**, which is not necessarily the cluster you pointed at. `--json` carries the layout's derived `segmentWidth`/`maxSegments` so a consumer need not re-implement the formula |
| `slctl debug-dump [-n ns] <name>` | Collect CR YAML, pod logs, LDAP state (rootDSE, contextCSN, syncrepl, ACLs), services, PVCs, events, operator logs into a timestamped directory |
| `slctl debug [cluster] [--pod <ord>] [-- cmd...]` | Attach an ephemeral **slapd-toolkit** debug container to a slapd pod (`kubectl debug --target=slapd`, defaults to `bash`; slapd is PID 1 there, its LDAP on `localhost:1024`). **Auto-detects the namespace's PodSecurity level** via a server-side dry-run probe and adapts: **privileged** → root + `SYS_PTRACE`/`SYS_ADMIN`/`NET_ADMIN`/`NET_RAW`, slapd's *live* FS at `/proc/1/root/`, `strace -p 1` works; **baseline** → root, no added caps, slapd PVCs mounted **read-only** at `/config`/`/data`/`/accesslog` (warns, prints the label command to unlock full power); **restricted** → UID 1024 + the same read-only mounts. `--no-privileged` forces the mount mode. Toolkit image auto-derived from the target pod's *running* slapd image (not the CR spec, so it works when `spec.images` is operator-defaulted; `--image` to override). The slapd container's own hardened security context is never touched. NB: `kubectl debug` ephemeral containers persist on the pod until it is recreated |
| `slctl aws --from <kind>/<name> [aws-args...]` | Wraps the system `aws` CLI the way `ldapsearch` is wrapped: the bucket's endpoint and credentials come from a slaptain resource, everything else passes through verbatim. **The source is always named** — `sb`/`ssb`/`sd`/`sr` (`spec.storage`, `spec.storage`, `spec.bootstrapFrom.s3.storage`, `spec.source.s3.storage`). Four kinds carry an `S3StorageSpec` and they routinely disagree, so there is no well-defined "the obvious one"; slctl discovers connection details, it does not guess intent — the deliberate asymmetry with `ldapsearch`, where a namespace's one SlapdCluster IS a fact to discover. Credentials (`access-key-id`/`secret-access-key`) go into the child's ENVIRONMENT, never argv, and an inherited `AWS_ENDPOINT_URL`/`AWS_SESSION_TOKEN`/`AWS_REGION` never outranks the resolved one. **Endpoint:** a cluster-internal Service DNS name (`<svc>.<ns>.svc[.<domain>]`, or a single label) is port-forwarded and rewritten to `localhost` — that is the whole point, since the endpoint is written for the pods, not for your laptop; anything else is used as-is and an empty one means real AWS. `<svc>.<ns>` is NOT treated as in-cluster (indistinguishable from `s3.example`). A scheme is required: guessing http vs https wrong sends a credential in clear. `insecureTLS` prepends `--no-verify-ssl`; an https endpoint reached THROUGH a forward warns rather than silently disabling verification. `--verbose` prints the port-forward and the full invocation with the secret access key masked (`--show-password` to show it) |
| `slctl ldapsearch [slctl-flags] [ldapsearch-args...]` | Wraps system `ldapsearch` with auto-discovered `-H`/`-D`/`-w`. Endpoint preference: LoadBalancer → NodePort → direct pod IP → port-forward. `--as admin\|config\|replication\|<DN>` selects the bind identity (default `admin`); `--anonymous` skips the bind. `--pod <ord>` targets one pod (RW or RO) — direct pod IP when reachable, else a port-forward. `--ldaps` for TLS. `--cluster`/`--database` only needed when the namespace has more than one. **Direct pod IPs (pod-routed labs / on-node shells):** whether the client can reach pod IPs directly is a property of the network path, so it is **autodetected, not configured**: a specific (non-default) kernel FIB route covering the pod IP — the artifact left by whoever set up native routing — gates one short confirming TCP dial; machines with only a default route pay nothing and port-forward as before. `--direct` forces it (skips the route check), `SLCTL_DIRECT_POD_IPS=always\|never\|auto` overrides detection (e.g. `never` in odd overlapping-CIDR setups, `always` behind a router that holds the pod-CIDR route). **Endpoint overrides (dual-homed/lab clusters where the auto-picked NodePort node IP is unreachable):** `--port-forward` forces a port-forward to pod-0 even when a NodePort/LB Service exists; `--node-ip <ip>` overrides the node address used for a NodePort endpoint (mirrors e2e `E2E_NODE_ACCESS_IP`). **Transparency:** `--verbose` prints the reproducible `kubectl port-forward` + `ldap*` command line so you can run it by hand ("disenchant the magic"), with the bind password **masked** as `<password>`. `--show-password` prints it in clear — named so that landing a credential on a terminal and in shell history is never a surprise. `--redact-password` (the old opt-in, from when clear text was the default) is still accepted, is now redundant, and still wins if combined with `--show-password`: contradictory flags resolve toward the answer that cannot leak. Reversed 2026-09-28 — the original "labs, not our job to patronize" call holds right up until the terminal is on a projector, and "remember the extra flag" is exactly what nobody remembers while presenting. **Reading an accesslog:** a log DB (`cn=accesslog-<database>`) grants read to the node-local `cn=repl-<database>,cn=slaptain-auth` and nothing else, with `cn=admin,cn=config` as its rootDN (ADR-020), so `--as config` and `--as replication` can read it while the default `--as admin` — the *data* rootDN — is **denied**; that is a different database with a different rootDN, not a bug. **A cluster with no database is still readable:** the SlapdDatabase lookup is conditional on the bind, not unconditional — only the identities a database *defines* (`admin`'s rootDN and credentials Secret, `replication`, the short-form literal DNs completed with its suffix) need one. `--as config` and `--anonymous` do not, so a freshly applied SlapdCluster — or one whose SlapdDatabase CRs have not landed yet — answers `cn=config` queries, which is exactly the window you want them in. Sibling commands: `ldapadd`, `ldapmodify`, `ldapdelete` (same flags, read LDIF from stdin or `-f`) |

Common flags: `--context`, `--kubeconfig`, `-n namespace`, `--json`, `-A` (all namespaces).

#### Reading a pod's databases ON DISK (not what slapd serves)

`slctl debug` mounts the slapd PVCs read-only at `/config`, `/data` and
`/accesslog`, which makes it the way to inspect **on-disk** state — distinct
from what `ldapsearch` returns, which is whatever slapd holds in memory. The
two genuinely differ: a log DB's `contextCSN` is only written by a syncprov
checkpoint or a clean shutdown, so a healthy pod routinely serves values that
are not on disk at all (`docs/ITS-9398-REPRODUCTION.md`).

Four obstacles, in the order you will hit them:

1. **The toolkit image has no `slapcat`** — it ships `ldap-utils`, the *client*
   package. Use `--image` to swap in `slapd-init`, which carries the matching
   server toolchain and a shell:
   `--image <registry>/slaptain/slapd-init:<same tag as the pod's slapd>`.
2. **`slapcat -F /config/slapd.d` fails** with
   `olcDbDirectory: value #0: invalid path: Read-only file system` — the config
   load insists the database directory is writable. Do not fight it; copy the
   LMDB file out and use a throwaway config instead.
3. **`mdb` is a loadable module in this build**, so a hand-written config needs
   `moduleload back_mdb.la` or you get `Unrecognized database type (mdb)` —
   which looks exactly like "the attribute is absent" if you grep past it.
4. **Databases are one directory per CR name**: `/accesslog/<db>/data.mdb`,
   `/data/<db>/data.mdb`.

```bash
slctl debug slapd --context <ctx> -n slaptain-testing --pod 0   --image <registry>/slaptain/slapd-init:<tag> -- bash -c '
rm -rf /tmp/w; mkdir -p /tmp/w/db
cp -a /accesslog/<db>/data.mdb /tmp/w/db/
cat > /tmp/w/c.conf <<EOF
include /etc/ldap/schema/core.schema
include /etc/ldap/schema/cosine.schema
modulepath /usr/lib/ldap
moduleload back_mdb.la
moduleload accesslog.la
moduleload syncprov.la
database mdb
suffix "cn=accesslog-<db>"
directory /tmp/w/db
EOF
slapcat -f /tmp/w/c.conf -b "cn=accesslog-<db>" | awk "/^dn:/{n++} n<2"'
```

Two cautions. Always look at raw `slapcat` output before grepping — a config
error and a genuinely missing attribute are indistinguishable once filtered.
And each `slctl debug` call adds an **ephemeral container that persists until
the pod is recreated**, so batch your commands into one invocation.

Example after a failed e2e test:
```bash
slctl inspect -n slaptain-testing slapd
slctl debug-dump -n slaptain-testing slapd
```

---

### Reconcile Loop Debugging

`docs/reconcile-loop-fixes.md` is a log of bugs found and fixed in the operator's reconciliation
loop. When debugging reconcile loop issues, **check this file first** — the issue may match a
previously fixed pattern. After fixing a new reconcile loop bug, **update the log** with the
symptom, root cause, why it was hard to spot, and the lesson learned.

---

### Credential & Password Architecture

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

---

### Phase 2: Multi-Replica N-way Multi-Master Delta-Syncrepl (implemented)

#### Architecture Decision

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

#### Per-Replica Components (when replication enabled)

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

#### Bootstrap Sequencing

StatefulSet ordered rollout (`podManagementPolicy: OrderedReady`, the default) provides the
necessary ordering at no extra cost:

- Pod-0 starts first; init container bootstraps standalone config, then adds accesslog, syncprov,
  and syncrepl entries pointing to all peers (pods 1..N-1). Those connections fail until peers
  exist — delta-syncrepl retries silently.
- Pod-1 starts after pod-0 is Ready; connects to pod-0, performs initial full sync, then becomes
  a fully equal replica.
- Pod-N-1 starts after pod-N-2 is Ready; same pattern.

After all pods are up, every pod replicates from every other pod. No pod retains special status.

#### PVC Changes (breaking change from Phase 1)

Phase 1 used **shared named PVCs** (`<name>-config`, `<name>-data`) — only works for 1 replica.
Phase 2 switches to **StatefulSet `volumeClaimTemplates`** for per-pod PVCs:

| Template name | Resulting PVC for pod N | Path |
|---|---|---|
| `config` | `config-<name>-<N>` | `/config` |
| `data` | `data-<name>-<N>` | `/data` |
| `accesslog` | `accesslog-<name>-<N>` | `/accesslog` (**new**); per-database journals live in `/accesslog/<dbname>` |

The `reconcilePVCs` controller step is **removed**; PVC lifecycle is managed entirely by the
StatefulSet. Breaking change for Phase 1 deployments (PVC names change). Acceptable at v1alpha1.

#### Replication Credentials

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

#### Operator Changes for Phase 2

1. **Remove `replicas > 1` guard** (controller step 2 in Phase 1).
2. **Remove `reconcilePVCs`**: replaced by StatefulSet `volumeClaimTemplates`.
3. **Update `buildStatefulSetSpec`**:
   - Add `accesslog` volume mount to init and main containers.
   - Move config/data/accesslog to `volumeClaimTemplates`.
   - Pass to init container: `LDAP_REPLICATION_ENABLED`, `LDAP_REPLICAS`,
     `LDAP_CLUSTER_HEADLESS_SVC` (`<name>-headless`), `DATABASE_DIRS_PATH`, and `LDAP_REPLICATION_PASSWORD`
     (from `<dbname>-credentials` / `replication-password`).

#### slapd-init Changes for Phase 2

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

#### Phase 2 Scope and Non-Goals

| In scope | Out of scope (Phase 3+) |
|---|---|
| Replicas > 1 with N-way multi-master | Changing replicas after cluster creation (scale-out) |
| Graceful pod failure and restart | CSN lag monitoring and alerting |
| Per-database replication credentials Secret | |
| Per-pod accesslog PVC | |
| Cross-cluster replication (ExternalPeers, Phase 3) | |
| ACLs on SlapdDatabase CRs (applied per-pod by SlapdDatabase controller) | |
| Schemas on SlapdSchema CRs (applied per-pod by SlapdSchema controller) | |
| Read-only consumer replicas (`spec.readReplicas`) | |

#### Read-Only Replicas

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

---

### cn=config Architecture Note

`cn=config` is **node-local** — it is never replicated between pods. Each pod has its own
independent copy stored in the `/config` PVC. This affects anything that lives in
`cn=config`: ACLs (`olcAccess`), schemas, overlays, and syncrepl stanzas.

The operator manages cn=config state by connecting to each pod individually via the headless
service DNS (`<name>-<N>.<name>-headless.<ns>.svc.cluster.local`). ACLs are declared on
`SlapdDatabase` CRs and applied to every pod by the SlapdDatabase controller. Schemas are
declared on `SlapdSchema` CRs and applied by the SlapdSchema controller. Both use the same
per-pod pattern: connect via headless DNS, compare current state, modify if different. See
ADR-002 and ADR-004.

---

### Backlog

Active engineering work is tracked in `docs/MIGRATION-PLAN.md` — a three-phase plan
to replace a legacy OpenLDAP-on-VMs deployment with slaptain. Phase 0 work is
generic and decoupled from the migration timing; Phases 1 and 2 are cold and hot
migration preparation respectively. ADRs 009–011 codify the architectural
decisions referenced from the plan.

The S3 backup/restore feature (ADR-014) has its own breakdown in
`docs/BACKUP-PLAN.md`. Cross-cutting tech-debt not tied to a plan or ADR (e.g.
deprecation cleanups) lives in `docs/BACKLOG.md`.

If you are picking this up after a gap, start with `docs/MIGRATION-PLAN.md` §"Resuming this work".
