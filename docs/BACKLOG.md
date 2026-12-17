# Backlog

Engineering issues: one Markdown file per issue in [`issues/`](issues/), and this file is the index.
Reports from outside the project, and anything meant for public discussion, live in GitHub Issues;
an issue file links to its GitHub number when there is one.

- **File:** `issues/NNN-slug.md`. One flat number space; numbers are never reused.
- **Front matter:** `id`, `title`, `state` (`open` or `closed`), `labels`, `created`, `source`,
  and `milestone` when the issue is scheduled;
  on closing add `closed` (date) and `resolution` (commit, ADR or reason), and update the row below.
- **Body:** the problem, the evidence and how it was obtained (read from the code, measured,
  reproduced, argued), the proposed fix, and what done means.
- A new issue takes the next free number, and its row is added here in the same commit.
- Issues 1 to 106 were the sections of this file until 2026-12-13, in their order here; their
  `labels` are empty until someone works on them. A pointer elsewhere to "the X entry in
  docs/BACKLOG.md" is found by title in the table.

| # | Title | State | Created |
|---|---|---|---|
| [#1](issues/001-deprecation-cleanup-client-apply-client-client-apply.md) | Deprecation cleanup: `client.Apply` → `client.Client.Apply()` / `SubResource().Apply()` | closed | 2026-06-08 |
| [#2](issues/002-three-paths-hand-replace-olcsyncrepl-a-short-set-with-no.md) | Three paths hand `Replace("olcSyncRepl")` a short set with no error | closed | 2026-10-05 |
| [#3](issues/003-a-rotating-write-endpoint-has-no-answer-for-read-after.md) | A rotating write endpoint has no answer for read-after-write clients | open | 2026-10-24 |
| [#4](issues/004-the-crd-samples-are-unreadable-as-a-starting-point.md) | The CRD samples are unreadable as a starting point | open | 2026-10-23 |
| [#5](issues/005-a-slapdcluster-cannot-influence-where-its-pods-are-scheduled.md) | A SlapdCluster cannot influence where its pods are scheduled | open | 2026-10-23 |
| [#6](issues/006-the-accesslog-purge-stalls-the-pod-that-runs-it-and-we-pin.md) | The accesslog purge stalls the pod that runs it, and we pin writes to one pod | open | 2026-10-17 |
| [#7](issues/007-olcaccesslogpurgebatch-paces-the-purge-and-we-have-never.md) | `olcAccessLogPurgeBatch` paces the purge, and we have never set it | open | 2026-10-17 |
| [#8](issues/008-the-operator-writes-and-checks-ssha-verifiers-move-them-to.md) | The operator writes and checks `{SSHA}` verifiers — move them to a KDF | open | 2026-10-17 |
| [#9](issues/009-a-site-that-cannot-read-its-own-databases-reports-every.md) | A site that cannot read its OWN databases reports every external peer as disconnected | closed | 2026-10-13 |
| [#10](issues/010-the-cross-site-csn-baseline-is-gated-on-ready-2-so-a-1.md) | The cross-site CSN baseline is gated on `ready >= 2`, so a 1-replica cluster reads PartiallyVerified forever | open | 2026-10-13 |
| [#11](issues/011-evaluatepeerconvergence-cannot-tell-a-failed-local-read.md) | `evaluatePeerConvergence` cannot tell a failed local read from an empty database | open | 2026-10-13 |
| [#12](issues/012-a-pod-with-an-empty-contextcsn-makes-the-divergence-message.md) | A pod with an empty contextCSN makes the divergence message report a 292-year lag | open | 2026-10-13 |
| [#13](issues/013-judgeexternalpeers-refuses-a-duplicate-siteindex-but-not-a.md) | `judgeExternalPeers` refuses a duplicate `siteIndex` but not a duplicate peer `name` | open | 2026-10-13 |
| [#14](issues/014-surface-1-does-not-export-three-things-adr-033-decision-2.md) | Surface 1 does not export three things ADR-033 decision 2 says it does | open | 2026-10-13 |
| [#15](issues/015-a-pod-that-loses-its-disk-never-gets-back-the-entries-it.md) | A pod that loses its disk never gets back the entries IT wrote, and every health signal says it did | open | 2026-10-16 |
| [#16](issues/016-rebuild-a-lost-pod-from-its-own-backup-instead-of-a-full.md) | Rebuild a lost pod from its own backup instead of a full refresh — four open hazards, and no measured problem yet | open | 2026-10-21 |
| [#17](issues/017-a-database-cannot-ask-for-its-sessionlog-to-come-from-the.md) | A database cannot ask for its sessionlog to come from the accesslog | closed | 2026-10-14 |
| [#18](issues/018-a-stale-crd-prunes-a-new-spec-field-silently-and-nothing.md) | A stale CRD prunes a new spec field silently, and nothing notices | open | 2026-10-15 |
| [#19](issues/019-tests-e2e-sh-setup-never-re-applies-crds-so-a-new-api-field.md) | `tests/e2e.sh setup` never re-applies CRDs, so a new API field is silently dropped | open | 2026-10-15 |
| [#20](issues/020-ensureserverids-will-renumber-a-live-pod-if-the-derivation.md) | `ensureServerIDs` will renumber a live pod if the derivation ever moves again | open | 2026-10-06 |
| [#21](issues/021-a-scaled-away-pod-s-mkdir-job-is-never-reaped-only-ttl-d.md) | A scaled-away pod's mkdir Job is never reaped, only TTL'd | open | 2026-10-06 |
| [#22](issues/022-spec-replicas-above-the-rid-layout-s-p-has-no-cluster-level.md) | `spec.replicas` above the RID layout's `P` has no cluster-level diagnosis | open | 2026-10-05 |
| [#23](issues/023-externalpeer-s-exactly-one-of-uri-podaddresses-or-discovery.md) | `ExternalPeer`'s "exactly one of uri, podAddresses, or discovery" is unenforced | open | 2026-10-05 |
| [#24](issues/024-preserve-an-unresolved-peer-s-stanzas-instead-of.md) | Preserve an unresolved peer's stanzas instead of withholding the whole pass | open | 2026-10-05 |
| [#25](issues/025-a-discovery-refusal-is-invisible-outside-the-operator-log.md) | A discovery refusal is invisible outside the operator log | open | 2026-10-05 |
| [#26](issues/026-a-reinstall-over-surviving-pvcs-produces-a-healthy-looking.md) | A reinstall over surviving PVCs produces a healthy-looking, unconfigurable cluster | open | 2026-09-21 |
| [#27](issues/027-lab-yaml-s-vms-is-libvirt-specific-unread-and-inside-sites.md) | `lab.yaml`'s `vms:` is libvirt-specific, unread, and inside `sites[]` | open | 2026-09-21 |
| [#28](issues/028-the-e2e-fixture-s-founder-is-hardcoded-site-1-and-e2e-sh.md) | The e2e fixture's founder is hardcoded `site-1`, and `e2e.sh config` claims it regardless | open | 2026-09-21 |
| [#29](issues/029-needsaccesslog-and-needsaccesslogvolume-have-identical.md) | `NeedsAccesslog` and `NeedsAccesslogVolume` have identical bodies | open | 2026-09-18 |
| [#30](issues/030-two-cross-site-transports-have-no-e2e-coverage-any-more.md) | Two cross-site transports have no e2e coverage any more | open | 2026-09-18 |
| [#31](issues/031-make-c-operator-lint-cannot-run-under-go-1-27.md) | `make -C operator lint` cannot run under Go 1.27 | closed | 2026-09-14 |
| [#32](issues/032-deleting-a-replicated-database-live-then-re-creating-it.md) | Deleting a replicated database live, then re-creating it, crashes slapd 2.7.1 | open | 2026-10-13 |
| [#33](issues/033-a-one-replica-replicated-cluster-never-gets-its-accesslog.md) | A one-replica replicated cluster never gets its accesslog directory | open | 2026-10-13 |
| [#34](issues/034-trydialpodconfig-dials-every-read-only-pod-as-its-rw.md) | `tryDialPodConfig` dials every read-only pod as its RW namesake | open | 2026-10-13 |
| [#35](issues/035-e2e-framework-specs-cannot-provision-their-own-topology.md) | e2e framework: specs cannot provision their own topology | open | 2026-08-25 |
| [#36](issues/036-permanent-e2e-coverage-for-in-place-restore-topologies.md) | Permanent e2e coverage for in-place restore topologies | open | 2026-08-25 |
| [#37](issues/037-flake-bootstrapfrom-restore-intermittently-never-sets.md) | Flake: bootstrapFrom restore intermittently never sets restoreApplied | open | 2026-08-26 |
| [#38](issues/038-cross-site-recovery-after-a-pod-ip-change-the-bottleneck-is.md) | Cross-site recovery after a pod-IP change: the bottleneck is downstream of discovery | open | 2026-08-26 |
| [#39](issues/039-slapddatabase-and-slapdschema-need-an-explicit-periodic.md) | SlapdDatabase and SlapdSchema need an explicit periodic resync | open | 2026-08-26 |
| [#40](issues/040-cross-site-replication-health-is-not-readable-from-one-site.md) | Cross-site replication health is not readable from one site | open | 2026-08-26 |
| [#41](issues/041-e2e-cannot-pin-an-old-slapd-init-image-so-one-migration.md) | e2e cannot pin an old `slapd-init` image, so one migration failure mode has no guard | open | 2026-08-25 |
| [#42](issues/042-cross-site-orchestration-hub-and-spoke-explicitly-undecided.md) | Cross-site orchestration (hub-and-spoke) — explicitly undecided | open | 2026-08-25 |
| [#43](issues/043-adr-022-follow-ups-the-persistent-sessionlog-source.md) | ADR-022 follow-ups: the persistent sessionlog source | open | 2026-09-13 |
| [#44](issues/044-ridbase-cross-cr-uniqueness-is-documented-but-not-enforced.md) | ridBase cross-CR uniqueness is documented but not enforced | open | 2026-09-12 |
| [#45](issues/045-an-unhealthy-pod-blocks-its-own-replacement-so-a-bad-image.md) | An unhealthy pod blocks its own replacement, so a bad image change is a one-way door | closed | 2026-10-23 |
| [#46](issues/046-a-version-crossing-image-change-on-a-populated-cluster.md) | A version-crossing image change on a populated cluster fails without explanation | open | 2026-09-12 |
| [#47](issues/047-kubectl-rollout-status-returns-before-readiness-on-slaptain.md) | `kubectl rollout status` returns before readiness on slaptain StatefulSets | open | 2026-09-12 |
| [#48](issues/048-the-slapd-container-has-no-readinessprobe-readyreplicas-can.md) | The slapd container has no `readinessProbe` — `readyReplicas` can lie | closed | 2026-09-28 |
| [#49](issues/049-a-pod-rebuilt-while-a-peer-site-is-unreachable-gets-no.md) | A pod rebuilt while a peer site is unreachable gets no syncrepl stanzas | open | 2026-12-06 |
| [#50](issues/050-the-cn-config-pause-freeze-mechanism-known-trigger.md) | The `cn=config` pause freeze: mechanism known, trigger unreproduced | open | 2026-09-16 |
| [#51](issues/051-adr-027-s-identity-gate-is-all-or-nothing-per-site.md) | ADR-027's identity gate is all-or-nothing per site | open | 2026-09-16 |
| [#52](issues/052-rotating-replication-password-does-not-revoke-the-leaked.md) | Rotating `replication-password` does not revoke the leaked credential | closed | 2026-09-28 |
| [#53](issues/053-designed-deferred-opt-in-slapdbackup-spec-requireconverged.md) | Designed, deferred: opt-in `SlapdBackup.spec.requireConverged` with a bounded wait | open | 2026-09-12 |
| [#54](issues/054-scale-and-operations-tunables-from-the-production-config.md) | Scale and operations tunables — from the production-config review, 2026-09-12 | open | 2026-09-12 |
| [#55](issues/055-replicationconverged-compares-csn-sets-across-databases.md) | ReplicationConverged compares CSN sets ACROSS databases — structurally ~always False on a multi-DB cluster | closed | 2026-09-13 |
| [#56](issues/056-slctl-inspect-s-csn-check-only-ever-looks-at-the-first-data.md) | `slctl inspect`'s CSN check only ever looks at the FIRST data suffix | closed | 2026-09-14 |
| [#57](issues/057-the-replication-credential-lives-in-two-stores-with-no.md) | The replication credential lives in two stores with no reconciliation between them | closed | 2026-09-13 |
| [#58](issues/058-r4-debt-syncprovcheckpoint-and-accesslogpurge-are-silently.md) | R4 debt: syncprovCheckpoint and accesslogPurge are silently write-once; purge has no default | closed | 2026-09-13 |
| [#59](issues/059-datapresent-does-not-cover-read-only-replica-pods.md) | `DataPresent` does not cover read-only replica pods | closed | 2026-09-14 |
| [#60](issues/060-adr-005-step-4-is-unimplemented-for-cleanuppolicy-retain.md) | ADR-005 step 4 is unimplemented for `cleanupPolicy: Retain` | open | 2026-09-15 |
| [#61](issues/061-e2e-needs-a-liveness-assertion-class-found-via-the-timeout.md) | e2e needs a liveness assertion class (found via the timeout= freeze) | open | 2026-09-14 |
| [#62](issues/062-priority-raised-the-big-dit-initial-sync-e2e.md) | PRIORITY RAISED: the big-DIT initial-sync e2e | open | 2026-09-14 |
| [#63](issues/063-readreplicas-1-0-leaves-the-read-only-fleet-running.md) | `readReplicas: 1 → 0` leaves the read-only fleet running | open | 2026-09-21 |
| [#64](issues/064-the-operator-s-control-channel-has-no-stated-tls-posture.md) | The operator's control channel has no stated TLS posture | closed | 2026-09-28 |
| [#65](issues/065-an-operator-upgrade-rolls-every-slapd-pod-in-every-cluster.md) | An operator upgrade rolls every slapd pod in every cluster it manages | closed | 2026-09-28 |
| [#66](issues/066-hot-migration-e2e-never-wires-the-source-back-so-stage-2-is.md) | Hot migration e2e never wires the source back, so Stage 2 is untested | open | 2026-10-01 |
| [#67](issues/067-cross-site-csn-unreachable-is-a-hard-fail-so-a-bootstrap.md) | `cross-site-csn` Unreachable is a hard `fail`, so a bootstrap blip red-exits `slctl inspect` | open | 2026-10-06 |
| [#68](issues/068-replication-enabled-true-false-half-tears-down-a-live.md) | `replication.enabled: true → false` half-tears-down a live cluster, silently | open | 2026-10-10 |
| [#69](issues/069-a-fresh-slapddatabase-reads-error-nopodsreachable-while-its.md) | A fresh SlapdDatabase reads `Error/NoPodsReachable` while its mkdir Job runs | open | 2026-10-10 |
| [#70](issues/070-adding-or-removing-a-mesh-site-rolls-every-pod-at-every.md) | Adding or removing a mesh site rolls every pod at every other site | open | 2026-10-22 |
| [#71](issues/071-a-pure-slapd-build-reports-the-same-version-as-a-patched-one.md) | A pure slapd build reports the same version as a patched one | closed | 2026-10-22 |
| [#72](issues/072-is-the-purge-a-necessary-step-into-the-its-9398-fatal-state.md) | Is the purge a NECESSARY step into the ITS#9398 fatal state, or only a sufficient one? | closed | 2026-10-22 |
| [#73](issues/073-staleon-in-the-its-9398-controls-can-fail-to-produce-a.md) | `stale_on()` in the ITS#9398 controls can fail to produce a number | open | 2026-10-23 |
| [#74](issues/074-its-9398-stale-cookie-storm-on-openldap-2-7-1-filed.md) | ITS#9398 stale-cookie storm on OpenLDAP 2.7.1 (filed upstream in 2020, still open) | open | 2026-10-04 |
| [#75](issues/075-the-pod-name-label-is-a-constant-in-one-place-and-a-literal.md) | The pod-name label is a constant in one place and a literal in two | open | 2026-10-18 |
| [#76](issues/076-the-suite-has-never-swept-a-cluster-that-was-upgraded-into.md) | The suite has never swept a cluster that was upgraded into rotation | open | 2026-10-19 |
| [#77](issues/077-the-rotation-aware-read-service-deferred-a-third-time-now.md) | The rotation-aware read Service — deferred a third time, now on topology rather than on numbers | open | 2026-10-25 |
| [#78](issues/078-a-context-the-lab-file-does-not-describe-can-collide-with-a.md) | A context the lab file does not describe can collide with a real site | open | 2026-10-19 |
| [#79](issues/079-the-2-6-build-s-version-string-no-longer-discriminates.md) | The 2.6 build's version string no longer discriminates | open | 2026-10-20 |
| [#80](issues/080-olcthreads-has-no-crd-field-and-the-condition-for-adding.md) | `olcThreads` has no CRD field, and the condition for adding one is now met | open | 2026-10-25 |
| [#81](issues/081-no-thread-saturation-rule-and-the-refutation-named-the.md) | No thread-saturation rule, and the refutation named the wrong metric | open | 2026-10-25 |
| [#82](issues/082-openldapwaiters-direction-read-may-be-connectionscurrent.md) | `openldap_waiters{direction="read"}` may be `connections_current` renamed | open | 2026-10-25 |
| [#83](issues/083-a-purge-is-invisible-to-every-instrument-slaptain-currently.md) | A purge is invisible to every instrument slaptain currently has | open | 2026-10-25 |
| [#84](issues/084-openldap-2-7-1-segfaults-reliably-under-load-testing-its.md) | OpenLDAP 2.7.1 segfaults reliably under load testing — ITS#10597, almost certainly, and shipped fixed in 2.7.2 | open | 2026-10-29 |
| [#85](issues/085-slapd-segfaults-when-olcaccesslogpurge-is-rewritten-while.md) | slapd segfaults when `olcAccessLogPurge` is rewritten while that database's purge is running | open | 2026-10-25 |
| [#86](issues/086-the-accesslog-syncprov-checkpoint-does-not-retrofit-and-the.md) | The accesslog syncprov checkpoint does not retrofit, and the data DB has no default at all | open | 2026-10-31 |
| [#87](issues/087-a-hand-applied-cluster-lands-in-startupconfigconverged.md) | A hand-applied cluster lands in `StartupConfigConverged=False/RestartRequired` and stays there | closed | 2026-10-31 |
| [#88](issues/088-spec-placement-invalid-value-null-on-one-helm-upgrade-reset.md) | `spec.placement: Invalid value: "null"` on one `helm upgrade --reset-values` | open | 2026-10-30 |
| [#89](issues/089-a-second-slapdrestore-queues-behind-the-running-one-and.md) | A second `SlapdRestore` queues behind the running one and then rolls back data nobody chose | open | 2026-11-29 |
| [#90](issues/090-the-default-session-log-source-names-a-journal-that-does.md) | The default session-log source names a journal that does not exist | closed | 2026-12-02 |
| [#91](issues/091-e2e-migration-sh-s-teardown-deletes-every-slaptain-crd-on.md) | e2e-migration.sh's teardown deletes every slaptain CRD on the cluster | open | 2026-12-02 |
| [#92](issues/092-tests-e2e-sh-teardown-can-wait-forever-on-a-crd-delete-to.md) | `tests/e2e.sh teardown` can wait forever on a CRD delete — to investigate | open | 2026-12-03 |
| [#93](issues/093-re-running-tests-e2e-sh-setup-on-an-existing-fixture-fails.md) | Re-running `tests/e2e.sh setup` on an existing fixture fails on a field conflict — to investigate | open | 2026-12-03 |
| [#94](issues/094-the-write-endpoint-can-miss-a-slot-when-a-remote-peer-is.md) | The write endpoint can miss a slot when a remote peer is slow to answer | open | 2026-12-05 |
| [#95](issues/095-the-slapd-images-ship-libsasldb-so-without-the-libdb-it.md) | The slapd images ship `libsasldb.so` without the `libdb` it needs | open | 2026-12-07 |
| [#96](issues/096-the-chart-s-clusterrole-is-maintained-by-hand-and-nothing.md) | The chart's ClusterRole is maintained by hand, and nothing compares it with the generated role | closed | 2026-12-07 |
| [#97](issues/097-a-digest-in-the-operator-chart-s-image-tag-becomes-the-data.md) | A digest in the operator chart's `image.tag` becomes the data-plane images' default tag | open | 2026-12-07 |
| [#98](issues/098-tests-e2e-sh-setup-cannot-be-re-run-over-an-existing-fixture.md) | `tests/e2e.sh setup` cannot be re-run over an existing fixture | open | 2026-12-07 |
| [#99](issues/099-deletes-that-reached-some-replicas-and-not-others-with.md) | Deletes that reached some replicas and not others, with matching `contextCSN` (seen once) | open | 2026-12-12 |
| [#100](issues/100-slapd-2-7-2-can-segfault-when-its-stanzas-are-rewritten.md) | slapd 2.7.2 can segfault when its stanzas are rewritten during bring-up, and then advertises a `contextCSN` no entry carries | open | 2026-12-08 |
| [#101](issues/101-one-writer-for-the-whole-mesh-needs-an-external-consensus.md) | One writer for the whole mesh needs an external consensus store (post-1.0) | open | 2026-12-08 |
| [#102](issues/102-slapd-s-syncprov-frees-an-uninitialised-pointer-when-a.md) | slapd's syncprov frees an uninitialised pointer when a journal has no `minCSN` | open | 2026-12-12 |
| [#103](issues/103-the-debug-image-cannot-resolve-a-pure-build-s-crash-as-built.md) | The `-debug` image cannot resolve a pure build's crash as built | open | 2026-12-12 |
| [#104](issues/104-the-warm-restart-spec-restarts-every-pod-named-slapd-not.md) | The warm-restart spec restarts every pod named `slapd`, not the fixture's RW pods | open | 2026-12-12 |
| [#105](issues/105-a-failed-database-spec-can-leave-its-database-on-the-fixture.md) | A failed database spec can leave its database on the fixture | open | 2026-12-12 |
| [#106](issues/106-a-negative-slotsfromwritetopurge-never-reaches-the-write.md) | A negative `slotsFromWriteToPurge` never reaches the write endpoint's fallback walk | open | 2026-12-13 |
| [#107](issues/107-eleven-adrs-say-proposed-for-decisions-that-read-as-built.md) | Eleven ADRs say Proposed (or validated less than they were) for decisions that read as built | closed | 2026-12-13 |
| [#108](issues/108-four-disagreements-between-adrs-nobody-has-settled.md) | Four disagreements between ADRs, or between an ADR and itself, that nobody has settled | closed | 2026-12-13 |
| [#109](issues/109-backup-fits-only-static-keys-path-style-and-multipart.md) | Backup and restore fit only static keys, path-style addressing and multipart upload | closed | 2026-12-13 |
| [#110](issues/110-adr-041-volume-format-check-is-accepted-and-not-built.md) | ADR-041's volume-format check is accepted and not built | open | 2026-12-13 |
| [#111](issues/111-service-accounts-are-not-managed.md) | Service accounts are not managed: no SlapdUser, no rotation from a Secret | open | 2026-12-13 |
| [#112](issues/112-schemas-are-created-once-by-name-and-never-compared.md) | A SlapdSchema is created once by name and never compared again | open | 2026-12-13 |
| [#113](issues/113-adding-a-replicated-database-with-one-rw-pod-and-read-replicas-wedges.md) | Adding a replicated database to a cluster with one read-write pod and read replicas wedges | open | 2026-12-14 |
| [#114](issues/114-a-restore-whose-preflight-failed-wedges-when-its-request-is-deleted.md) | A restore whose preflight failed wedges the cluster when its request is deleted | open | 2026-12-15 |
| [#115](issues/115-a-digest-pinned-operator-image-gives-new-clusters-data-plane-images-that-do-not-exist.md) | A digest-pinned operator image gives new clusters data-plane images that do not exist | open | 2026-12-15 |
| [#116](issues/116-sourceconverged-reports-a-lag-of-9223372036-9s-on-a-fresh-cluster.md) | `SourceConverged` reports a lag of `9223372036.9s` on a fresh cluster | open | 2026-12-15 |
| [#117](issues/117-a-failed-backups-status-path-names-a-manifest-that-was-never-written.md) | A failed backup's `status.path` names a manifest that was never written | open | 2026-12-15 |
| [#118](issues/118-a-new-slapddatabase-reports-phase-error-while-its-directories-are-being-created.md) | A new `SlapdDatabase` reports phase Error while its directories are being created | open | 2026-12-15 |
| [#119](issues/119-a-successful-store-job-is-reaped-with-its-log-so-its-principal-line-cannot-be-read-afterwards.md) | A successful store Job is reaped with its log, so its principal line cannot be read afterwards | open | 2026-12-15 |
| [#120](issues/120-a-missing-pod-identity-association-looks-like-the-endpoints-transient-errors.md) | A missing pod-identity association looks like the endpoint's transient errors | open | 2026-12-15 |
| [#121](issues/121-a-config-admin-bind-on-a-read-only-pod-fails-when-starttls-follows-a-search.md) | A config-admin bind on a read-only pod fails when StartTLS follows a search on the same connection | closed | 2026-12-15 |
| [#122](issues/122-a-cluster-with-no-ready-pod-reports-bootstrapping-even-after-it-ran.md) | A cluster with no Ready pod reports Bootstrapping, even after it ran | closed | 2026-12-17 |
| [#123](issues/123-the-csn-evidence-incomplete-alert-can-never-fire.md) | SlaptainCSNEvidenceIncomplete can never fire: it selects an Unknown condition by value 0 | open | 2026-12-17 |
