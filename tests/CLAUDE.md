# tests/ — working on the test suite

Loaded when Claude reads or edits a file under `tests/`. How to run the suite, its gates and its env vars: `tests/README.md` (the authority). Test discipline (red first, verify the checker): `.claude/rules/test-discipline.md`.

## Layout

```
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
        ├── slapduser_test.go       # SlapdUser (ADR-060): single site, ppolicy, mesh (gated)
        ├── slapduser_helpers_test.go # per-site helpers shared by the SlapdUser specs
        ├── readonly_test.go        # Read-only replica tests: data sync, write rejection
        ├── resilience_test.go      # Pod-restart resilience (warm restart labelled persistent-only; gated E2E_RESILIENCE=1)
        ├── dataloss_recovery_test.go # Pod loses its PVCs; replication restores DIT (ADR-012 case 2) + ITS#9398 no-storm assertion — **the gating claim here is stale**: it reads as if the storm were `-ol26`-only, and the ITS#9398 investigation established the bug is fixed in no release including 2.7.1 and master. Measured red on 2.7.1 at M5: 4563 stale-cookie lines on one pod after a PVC-loss recovery, limit 50. See `docs/ITS-9398-STORM-SIGNATURE.md`; the spec's own failure message carries the same stale premise. Reproduced twice more on a three-site mesh 2026-10-19 (2473 and 9237 lines). The oldest journal entry on the affected pod was the pod's own birth, so with a 2 d/7 d retention on a one-hour-old cluster the purge had never DELETED a single entry — and the storm reproduced identically with the purge rotation on and with a plain fleet-wide interval. **Resolved 2026-10-23 from source: a second route exists, and the purge is not involved.** A sweep that matches nothing writes nothing (`accesslog.c:679-691`, `:752` — `minCSN` and the deletes share one `if ( pd.used )`), so the two measurements never disagreed: `accesslog_response` adds a serverID to `minCSN` on the first logged write carrying it (`:2113-2159`, present in 2.6.10 and 2.7.1), with no sweep. The podman repro used a sweep because it had one. Mitigation returns to the log DB's `syncprov-checkpoint` (upstream's own ITS#9580 `FIXME` says so); the purge schedule — and therefore ADR-037's purge half — is a write-stall mechanism only (ADR-037 eighteenth amendment, `docs/ITS-9398-REPRODUCTION.md`)
        ├── migration_test.go       # Migration scenario (gated at registration time: E2E_MIGRATION=1)
        ├── external_replication_test.go  # Cross-cluster replication (gated: E2E_EXTERNAL_REPL=1)
        ├── backup_test.go          # SlapdBackup → S3 round-trip (gated: E2E_BACKUP=1, deploys versitygw)
        ├── restore_test.go         # bootstrapFrom restore into a fresh cluster + glue-artifact preflight rejection (ADR-025) (gated: E2E_BACKUP=1)
        ├── restore_replay_test.go  # in-place restore under replication: marker written to the backup's SOURCE pod, asserted present in the artifact + source-honesty status; stale accesslog delete must not replay (gated: E2E_BACKUP=1)
        ├── refill_interrupted_test.go # ADR-036 amendment 2026-12-11: a rebuilt pod stopped mid-refill (grace 0) comes back with every entry, no peer on any site lost one, never released while short; while held the hold clause leads `olcAccess` and noSync is off, after release both are gone; the cleanup fails as "replication divergence after delete" if a delete missed a pod (Labels resilience, refill-interrupted)
        ├── authorship_gate_test.go # ADR-036: a rebuilt pod-0 gets back the entries it wrote that only one peer held — the lag built with NetworkPolicies on three RW pods, a write tried on the rebuilt pod while it is held; once losing every volume, once only the data volume (Labels resilience, authorship-gate, authorship-stamp)
        ├── restore_authorship_test.go # ADR-036: a site restored in place while cut off from the other sites is held, refuses a write, and gets back the entries written after the artifact once the cut heals (Labels restore, restore-authorship, authorship-gate; gated E2E_BACKUP=1 and E2E_EXTERNAL_REPL=1; needs `faults:` in lab.yaml)
        ├── accesslog_test.go        # Per-database accesslog: structure, no cross-DB lost-sync, convergence, ADR-020 ACL
        ├── sessionlog_test.go       # ADR-022/ADR-056: every journal-backed DB on every RW pod: syncprov carries olcSpSessionlogSource naming its own journal and no olcSpSessionlog; none on accesslog DBs
        ├── fixture_accounts_test.go # ADR-060: the fixture's SlapdUsers, gated `E2E_FIXTURE_ACCOUNTS=1`, a post-suite gate in `run_tests` (so also the end of `e2e.sh setup`): after a status wipe, Ready/Converged, PasswordInSync/InSync, binds on every pod, one entryCSN everywhere, modifyTimestamp == createTimestamp on every pod; verdict `fixtureAccountProblems` unit-tested in fixture_accounts_unit_test.go
        ├── sessionlog_bootstrap_test.go # ADR-056 decision 8 runbook as `bootstrapSessionlog` (write, minCSN everywhere, restart one at a time); `e2e.sh setup` runs it on the fixture (gated `E2E_FIXTURE_BOOTSTRAP=1`); specs that create a journal-backed cluster/DB or rebuild a fixture pod call it
        ├── monitor_sidecar_test.go   # ADR-033 S3-c: `exporter` container Running + Ready on every RW/RO pod; /metrics via the API-server pod proxy carries `openldap_up 1`, the exporter counters, one representative per curated family group, no `dn`-labelled upstream family, and openldap_mdb_* for every data (and, RW, accesslog) suffix (Labels monitor-sidecar, monitor; ungated; the fixture enables monitoring unless E2E_MONITORING=0)
        ├── tunables_test.go         # ADR-024 degrades/hygiene tunables: cn=config posture per pod (ungated); + Label "monitor" (ADR-033 S3-a): monitor DB on every pod RW+RO, node-local readers only, olmMDB* per mdb (red by design on an upgraded cluster until its pods restart), zero writes at rest (`monitor-at-rest`, 90 s)
        ├── operator_upgrade_test.go # Label "operator-upgrade" (ADR-059, ungated): moving the operator's default tag (OPERATOR_IMAGE_TAG) to an absent tag restarts no pod and changes no StatefulSet; a Job made afterwards takes the cluster's recorded init image; a select edit resolves fresh. Restores the operator in AfterAll
        ├── overlay_tunables_test.go # ADR-024 R4/R5 converged overlay tunables (olcAccessLogPurge, olcSpCheckpoint) per RW pod per database; + Label "purge-rotation" (ADR-037): with `SlapdCluster.spec.rotation` on, every RW pod's olcAccessLogPurge must carry THREE fields, interval = replicas × slotLength, phase = ordinal × slotLength and **DISTINCT per pod**, all databases on one pod sharing that phase. The distinctness is the assertion the ADR's third amendment demands — a driver writing one phase for every pod looks identical from outside; proven by deploying exactly that mutation to a live cluster and watching the spec catch it. Skips when rotation is off (and the two-field spec skips when it is on). Plus the ADR-037 ninth-amendment regression guard, ungated and deliberately the WEAKEST assertion available: every replicated database on every RW pod carries *some* `olcAccessLogPurge`. It is the dissolved defect's negation — a database that ended up with no purge value at all, every pod, every site — costs one search per pod per database, and would have caught the outage
        ├── write_rotation_test.go  # ADR-037 Phase 4 (Labels purge-rotation, write-rotation): turns `spec.rotation` on with a 20s slot and restores it. `<cluster>-write` exists, selects exactly ONE RW pod and resolves to one ready address; the pod it names is NEVER the pod whose purge phase is current (the grid recomputed from time.Now(), sampled away from boundaries); the selector MOVES across a boundary; rotation off widens it to the fleet instead of deleting it. Plus the connection measurement: a throwaway NodePort mirror of the endpoint, the writing pod read out of each entry's entryCSN #sid#. A FRESH connection reaching the new target is asserted; a held connection staying on the old one is RECORDED — a Service does not re-wire an established flow, which is the documented precondition, not a defect. Plus the `leadTime` spec: with a lead set, a sample taken INSIDE the lead window (after `boundary−lead`, before the boundary) must already name the writer of the slot that has not begun — asserted against the unleaded answer by name, since an operator accepting `leadTime` and ignoring it looks like a perfectly healthy rotation
        ├── write_timeout_test.go    # ADR-056 decision 5 (Label write-timeout; ungated): sets `spec.tuning.writeTimeout: 60s` and reads `olcWriteTimeout: 60` back on every pod, RW and RO, with pod UIDs, restart counts and StatefulSet revisions unchanged; clears it and reads the attribute gone, again with no restart. Restarts nothing
        ├── control_channel_test.go  # ADR-058 (Labels control-channel, tls; ungated): fixture reports ControlChannelEncrypted=True/VerifiedTLS; on every RW and RO pod a plaintext cn=config admin bind is refused with 13 and the same bind succeeds over ldaps and after StartTLS on a fresh connection. Restarts and writes nothing
        ├── control_channel_cert_test.go # ADR-058 amendment 2026-12-14 (Labels control-channel, tls, control-channel-cert; ungated): a second cluster whose certificate lacks the client Service name reports ControlChannelEncrypted=False/CertificateRejected, writes no status while rejected, makes no plaintext config bind; a correct certificate plus a pod restart brings VerifiedTLS back
        ├── formation_test.go        # ADR-061 (Label formation; ungated): a one-pod replicated cluster of its own with one replicated DB forms (Running, `status.formedAt` set — read unstructured so the spec compiles against an API without the field —, PodsResponsive=True, ReplicationConverged=Unknown/TooFewPods); its slapd tag pinned to an absent one reads Degraded, not Bootstrapping, formedAt unchanged, PodsResponsive not True; images restored and the stuck pod deleted (#45) brings Running back with the same formedAt
        ├── scale_topology_test.go   # spec.replicas up/down must rewrite olcSyncRepl on every surviving pod WITHOUT replacing one: STS revision + pod UIDs unchanged, stanza count +/-1 (ungated, Label "scale-topology")
        ├── cleanup_policy_test.go   # ADR-005 cleanupPolicy: Delete tears a replicated DB (+ its accesslog DB) off EVERY pod; Retain leaves it; re-adoption (ungated, Label "cleanup-policy"; rolls the cluster per ADR-013)
        ├── scale_test.go            # many-entries fixture: 1200-entry seed + churn (gated: E2E_SCALE=1; knobs E2E_SCALE_ENTRIES/E2E_SCALE_CHURN)
        └── scaleup_test.go         # standalone → HA transition: schema/modules/serverID runtime convergence (gated: E2E_SCALEUP=1)
```
```

## Test Resources (`tests/resources/`)

Test fixtures are plain Kubernetes manifests (SlapdDatabase, SlapdSchema, Secret) applied
via `kubectl apply`.

- `tests/resources/example/` — open-source test fixtures suitable for CI and getting started.
- `tests/resources/lab/` — internal lab configuration (SOPS-encrypted secrets, additional schemas).

Deploy with `make testing-apply`, remove with `make testing-delete`.
Or use `./tests/e2e.sh all <context> [more-contexts...]` for an all-in-one cycle —
one context for single-site, two or more for multi-site.

## slapd-toolkit chart (`charts/slapd-toolkit/`)

A debug-only chart deploying a long-running pod from the `slapd-toolkit` image. Defaults
target `clusterName: slapd` + `dbName: default`, wiring `LDAP_ADMIN_PW` from
`<dbName>-credentials` and `LDAP_ROOT_PW` from `<clusterName>-config-password`. Use it via
`make toolkit-install` or as the image for `kubectl debug --target=slapd`.

## e2e Test Suite (`tests/e2e/`)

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
6. Read `readpwPWs` from `slapd-test-passwords` Secret — `map[string]string` built from all `readpw-*` keys. The accounts themselves are fixture `SlapdUser`s (ADR-060) that name those keys; `e2e.sh setup` waits for them at every site, so the suite finds them bound-ready
7. Dial `LDAP_ADDR` (NodePort, set by the e2e scripts) and query rootDSE (anonymous, `namingContexts`) → set `baseDN` (auto-discovered, no env var)
8. Connect `ldapConn` as `cn=admin,<baseDN>` (data rootDN, bypasses ACLs)

**readpwOU** is configurable via `READPW_OU` env var (default: `ServiceAccounts`).

**Readpw ACL tests** (`readpw_test.go`) skip gracefully when `readpwPWs` is empty, so the suite
runs without readpw configuration but skips those test cases.
