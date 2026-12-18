# CLAUDE.md

## Project: slaptain (Kubernetes OpenLDAP Operator)

**Repository:** [github.com/chuck-chuck-chuck-net/slaptain](https://github.com/chuck-chuck-chuck-net/slaptain)

A Kubernetes operator for a multi-master replicating OpenLDAP (slapd) cluster: N-way
delta-syncrepl inside a site, cross-cluster replication between sites (a mesh). Decision
drivers: functionality, performance, scalability first; security hardening (rootless,
distroless, read-only root FS) second, where it does not compromise the first.

- **Image:** rootless, distroless, Debian/glibc base (not Alpine/musl).
- **Multi-site:** each site an autonomous, internally HA Kubernetes cluster; data replicates
  between independent clusters.
- **Security:** UID/GID 1024, no privilege escalation, read-only root FS.

## This file, and the others

This file holds what every session needs. More loads on its own when you touch the area:
`operator/CLAUDE.md` (API, CRD fields, reconcile order, credentials, replication
architecture), `tests/CLAUDE.md` (suite layout, fixtures, suite setup), `images/CLAUDE.md`
(image details), `.claude/rules/test-discipline.md` (the full test discipline, loaded with
any test file). Decisions are in `docs/adrs/`: the index is at the end of this file, and
every ADR opens with a **"Decision as it stands"** block — read that block, and the rest of
the ADR only when the reasoning or history matters.

## Where things are

- `operator/` — Go module, kubebuilder v4: `api/v1alpha1/` (CRDs), `internal/controller/`,
  `cmd/main.go`, `cmd/slctl/` (the CLI).
- `exporter/` — the slapd exporter sidecar, its own Go module and version line (ADR-033).
- `images/` — Containerfiles and the vendored OpenLDAP packaging (`images/openldap/`), the
  init container's scripts (`images/openldap/init/`). `docker-bake.hcl` is the build graph.
- `charts/` — `operator`, `slapd` (one SlapdCluster), `slapd-mesh` (a whole multi-site mesh,
  applied identically at every site), `slapd-toolkit` (debug pod).
- `tests/` — `e2e.sh` and the Ginkgo suite `tests/e2e/`; `tests/README.md` is the authority.
- `scripts/` (mesh bootstrap from `lab.yaml`), `monitoring/` (off-the-shelf monitoring
  inputs), `hack/`, `Makefile`, `CHANGELOG.md`, `lab.yaml.sample`.
- `docs/` — user guides: `MULTI-SITE`, `BACKUP`, `TLS`, `TUNING`, `PLACEMENT`,
  `WRITE-ENDPOINT`, `SERVICE-ACCOUNTS`, `PURGE-ROTATION`, `MONITORING`, `SLAPD-BEHAVIOUR`,
  `OPENLDAP-VERSIONS`, `VERIFYING-IMAGES`, `DEBUG-IMAGES`, `UPGRADING`, `VERSIONING`, `slctl`.
  Internals:
  `BOOTSTRAP`, `REPLICATION`, `ONBOARDING`, `DEVELOPMENT` (dev guide, all Makefile targets).
  Plans: `*-PLAN.md`. Issues: `issues/`, indexed by `BACKLOG.md`. Bug log: `reconcile-loop-fixes.md`. Upstream
  write-ups: `ITS-9398-*`, `its9398/`, `adr036-refill/`.

## Images, in brief

slapd runs OpenLDAP 2.7.2 built from vendored Debian packaging on
`gcr.io/distroless/base-debian13`. The unsuffixed tag is the **pure** build; the patched
pair is `<tag>-ol2.7.2-slaptain`, the 2.6 pairs `-ol26`/`-ol26src`; users choose through
`spec.images.select` (ADR-040), which drives both images. slapd-init carries the
matching server tools and a shell. Ports 1024/1025 (Service 389/636). The runtime image has
no shell; its one LDAP client is `ldapwhoami`, for the probes. Details: `images/CLAUDE.md`.

## Commands

```bash
make operator-generate operator-manifests   # after changing API types (syncs CRDs + RBAC into the chart)
make verify-generated                       # CI's generated-files gate
make helm-lint                              # CI's chart gate
cd operator && go build ./... && go vet ./... && go test ./...
make push REGISTRY=<registry>               # build + push every image flavour (docker buildx bake)
make show-tag                               # the tags HEAD derives
make operator-helm-install CONTEXT=<ctx>    # applies the CRDs first; Helm never updates them
./tests/e2e.sh config                       # resolved lab config, touches nothing
./tests/e2e.sh all <ctx> [more...]          # setup + test + teardown; gates: tests/README.md
make build-slctl                            # before using slctl on a branch that changed the API
```

The full target list is in `docs/DEVELOPMENT.md`.

## Conventions that differ from the defaults

- **No kustomize.** All deployment is Helm; `operator/config/` is kubebuilder scaffolding
  used only to generate code, CRDs and RBAC.
- **Generated files are committed together.** After changing types or a
  `+kubebuilder:rbac` marker, run `make operator-manifests` and commit the marker, the
  generated CRD/role and the chart copies in one commit. Never edit the chart's RBAC rules
  by hand (ADR-053).
- **Helm installs CRDs only on first install.** Upgrades need `make operator-crd-apply`
  (or `kubectl apply --server-side -f operator/config/crd/bases/`); a stale CRD prunes new
  fields silently.
- **The `v` belongs to the git tag only.** `v0.2.1` → image `0.2.1`, chart `0.2.1`;
  untagged builds are `sha-<hash>`. The exporter has its own stream, `exporter/vX.Y.Z`.
  Rules and traps: `docs/VERSIONING.md`.
- **`main` is linear** (a ruleset rejects merge commits; ask `repos/…/rulesets`, not the
  branch-protection API). Branches land by rebase, and content that exists only in a merge
  resolution does not survive it. So: resolve conflicts in commits, and verify a
  linearization against the tree you tested — `git diff <validated commit> HEAD` must be
  empty.
- **slctl is the default way to reach a cluster.** Do not hand-roll port-forward,
  Secret-decoding and bind-DN plumbing in docs, runbooks, scripts or debugging; use
  `slctl ldapsearch|ldapadd|ldapmodify|ldapdelete|inspect|debug|aws` (`--verbose` prints
  the raw commands). Two traps: a stale `/usr/local/bin/slctl` fails against newer CRDs
  like cluster damage; and `--as` defaults to the DATA admin, so `cn=config` and every
  accesslog need `--as config`. Reference: `docs/slctl.md`. The e2e suite talks to pods
  directly on purpose.
- **Reconcile bugs:** read `docs/reconcile-loop-fixes.md` first; add an entry for every
  reconcile or replication bug you fix.
- **cn=config is node-local.** The operator converges it per pod over the headless Service,
  with credentials from Secrets (ADR-002, ADR-004); never exec, never a sidecar.

### References

This repository is published as a stand-alone open-source project, so every reference must
point to something publicly available (upstream projects, RFCs, public docs and URLs). Do
not add references to unpublished or private resources: internal repos, internal design
docs, ticket IDs, cluster/host/domain names, IPs, or absolute local paths. Use neutral
placeholders or RFC-reserved examples instead (`<context>`, `<reachable-node-ip>`,
`k8s.example`). When unsure whether something is public, ask before adding it.

## Discipline

### Fix Discipline

Do not fix bugs quickly or lightheartedly. A fix lands only after:

1. **Full root-cause understanding** — the actual mechanism, demonstrated (logs, live
   cluster state, a reproduction), not a plausible-sounding theory. Prefer the explanation
   that also accounts for why it *used* to work.
2. **Regression & side-effect analysis** — check the relevant ADRs (follow them; if the fix
   conflicts with one, discuss before proceeding) and `docs/reconcile-loop-fixes.md`. Map
   the full blast radius. Confirm the default path stays unchanged.
3. **e2e coverage** — an existing e2e exercises the fix, or one is added alongside it.
   Build + `go vet` + unit tests are necessary but not sufficient.

Record the outcome: an ADR when the fix establishes a pattern future code must follow, and a
`docs/reconcile-loop-fixes.md` entry for any reconcile/replication bug.

### Test Discipline

The full text, with the incidents behind each rule, is `.claude/rules/test-discipline.md`.

- **Red first.** Every test must be seen to FAIL, for the right reason, before it counts.
  Bugs: a failing repro first. New logic: the assertion first. e2e-only behaviour: adjust
  the e2e to the intended behaviour, show it red, then implement; push the decision into a
  thin pure function so it is unit-testable.
- **Replication-path changes see a mesh before merge**, or the commit message says
  multi-site is unvalidated.
- **A mutation check is evidence only if the mutation landed**: the mutated tree builds,
  and the test went red for the mutation's own reason.
- **Verify the checker, not just the result.** A check that cannot fail looks like success;
  prove it red. A reading that cannot be told from absence (an empty query, a truncated
  log, a cached build step) needs a second, independent route to the same number — and a
  person who did not form the belief counts as one.
- Behaviour-preserving refactors under green tests need no new red.

### Architecture Decision Records

ADRs in `docs/adrs/` are first-class, like code.

- **Before a design decision**, find the relevant ADR in the index below and read its
  "Decision as it stands" block. Follow it; if the task conflicts with it, discuss before
  proceeding. ADRs conflict sometimes; none wins by number or recency (ADR-035).
- **New ADR** for any decision that constrains future implementation, rejects a plausible
  alternative, or would surprise a new contributor. Format: Status, Date, a "Decision as it
  stands" block, Context, Options considered, Decision, Consequences, Related.
- **Amend** when the scope grows but the principle holds: an "Amendment" section at the
  bottom with the date and reason, and update the "Decision as it stands" block. Never
  rewrite the original text.
- **Supersede** when amendments have changed the decision itself: a new ADR states it as it
  stands and the old one becomes history (ADR-057 supersedes ADR-037).

## Backlog

Active work: `docs/MIGRATION-PLAN.md` (start at "Resuming this work"), the `*-PLAN.md`
files, and the engineering issues in `docs/issues/`, one file each, indexed by
`docs/BACKLOG.md` (its rules are at its top). Reports from outside the project live in GitHub
Issues. A new issue takes the next free number and its index row in the same commit.

## ADR index

The decision in one line each; read the ADR's opening block before relying on it.

- ADR-001: double reconciles are expected and harmless; any step that talks to a live slapd must check state first or record that it acted
- ADR-002: cn=config is converged per pod by the operator from SlapdDatabase/SlapdSchema; the write freeze is bounded by slapd's olcWriteTimeout
- ADR-003: the operator owns all replication cn=config state per pod (stanzas, multiProvider, accesslog, serverID, modules); init writes are a fast path
- ADR-004: Three CRDs: SlapdCluster for infrastructure only, SlapdDatabase for everything per database, SlapdSchema for global schemas; no default database *(Proposed)*
- ADR-005: deleting a SlapdDatabase retains it unmanaged by default; cleanupPolicy Delete tears down its cn=config subtree and journal on every pod, never files
- ADR-006: the schema controller only adds declared elements, never deletes or modifies; a differing definition is reported (today: created once by name, #112) *(Proposed; partly built)*
- ADR-007: cross-site replication may use a Multus NIC; the operator discovers net1 IPs and writes one stanza per remote pod (uri/podAddresses/discovery)
- ADR-008: CSN health is read per database as the node-local replication identity; unreadable evidence on either side is never a good verdict
- ADR-009: a SlapdUser CR declares a service user, written to one RW pod and replicated; owned via a description marker; never built *(Superseded by ADR-060)*
- ADR-010: consumer-only vs peer is an in-place cn=config mode; replication.enabled is a one-way on-ramp, and demotion goes through consumer-only
- ADR-011: slaptain ships a hot-migration contract (syncMode plain/delta, serverIDBase, foreignServerIDs), never a schedule; stages are user actions
- ADR-012: the seed is written once, by one founder site, and never re-created; a wipe deletes CR and PVCs together, lost pods refill by syncrepl behind ADR-036
- ADR-013: no pod-template roll as a side effect: database add/remove via a ConfigMap plus per-pod mkdir Jobs; persistent storage is required
- ADR-014: slapcat→gzip→S3 via a co-located Job; restore = preflight, then scale to 0 and slapadd into every pod; a backup always runs and records its source; a backup is parts + manifest, every store operation runs in a Job, credentials from a Secret, AWS or CCE pod identity
- ADR-015: the operator resolves the cluster DNS domain once (CLUSTER_DOMAIN, then resolv.conf, then cluster.local) and never hardcodes one
- ADR-016: cross-site syncrepl defaults to remote primary pod IPs (pod-routed); multus is inferred when multusNetwork is set
- ADR-017: olcServerID is a bare integer serverIDBase+ordinal+1 per RW pod, set at boot and never changed on a live pod
- ADR-018: a pod object naming a PVC is a deletion lease, so the operator reaps every PVC-mounting Job pod on success and failure
- ADR-019: every replicated database gets its own accesslog cn=accesslog-<dbname> in one shared PVC; a legacy shared log is diagnosed, never migrated
- ADR-020: each accesslog grants read and unlimited olcLimits to the node-local cn=repl-<db> identity only, and nothing to anyone else
- ADR-021: default slapd is OpenLDAP 2.7 built from a vendored Debian packaging fork; 2.6 stays as -ol26; 2.6→2.7 is dump and reload
- ADR-022: a delta-syncrepl data database takes its journal as session log, set by the init container at pod start; no accesslog DB ever has one
- ADR-023: rebuilding pods from the mesh is a one-shot SlapdRollingReplace, gated per ordinal on redundancy and ADR-036 release; not built *(Proposed)*
- ADR-024: every tunable has one placement class (converged per pod by default); a field that cannot be honoured is rejected or reported, never ignored
- ADR-025: seed is single-creator mesh-wide (spec.seed.site); glue suffixes are rejected at restore and reported by DataPresent on every pod
- ADR-026: never destroy shared cn=config state on evidence the operator does not own; re-resolve DNs after deletes; trigger repairs on what they repair
- ADR-027: replication binds as a per-pod, never-replicated cn=repl-<db>,cn=slaptain-auth converged from the Secret; the legacy entry is retired
- ADR-028: SlapdMesh is a layer above SlapdCluster carrying no per-site field; the operator derives serverID (index×16), peers, network and trust from it
- ADR-029: a TLS Secret missing tls.crt/tls.key withholds the StatefulSet with TLSReady=False; TLS default-on waits for operator-issued certs *(gate Accepted / flip Proposed)*
- ADR-030: Ready means an ldapwhoami exec probe answers (startup 300 s, readiness 60 s); no liveness probe; headless Services publish NotReady addresses
- ADR-031: a RID is the coordinate 1 + ridSegment·(P+S) + offset; the segment is declared, collisions refused, nothing in status
- ADR-032: cross-site links are R per site pair, placed on distinct pods by a pure function; R supersedes replicasPerPeer; not built *(Proposed)*
- ADR-033: a metric is exported only from the vantage point that observes it directly: CR state via ksm, cross-pod judgments by the operator, slapd counters by an opt-in sidecar
- ADR-034: startup-only attributes were converged offline at pod start from a table, never written live; retired by ADR-056 *(Superseded by ADR-056)*
- ADR-035: no ADR outranks another; before 1.0 the clean design wins, and an operator upgrade may change the pod template once, only in a release that raises the data-plane epoch
- ADR-036: a rebuilt pod's database is born read-only and released only once every witness answers and none is ahead on its serverID
- ADR-037: the accesslog purge runs where the writes are not: per-pod purge phases plus a rotating write endpoint; history and measurements *(Superseded by ADR-057)*
- ADR-038: slaptain replicates with delta-syncrepl everywhere; deltaSync false is only a migration escape hatch; plain syncrepl stays at the boundary
- ADR-039: a surface is tier 1 (measured, e2e, charted, upgrade-noted) or tier 2 (valid, off by default, labelled, evidence attached), never both
- ADR-040: images are chosen by spec.images.select (storageFormat, flavour), default lmdb1.0 + pure, OpenLDAP 2.7; tags name <slaptain>-ol<version>[-slaptain]
- ADR-041: the init container reads each data.mdb's LMDB meta page and refuses only a certain format mismatch; it must be able to clear the format; a pod stuck on a bad image is reported, never healed
- ADR-043: spec.placement passes raw k8s placement through; one ScheduleAnyway hostname spread per fleet is generated unless the user sets a list ([] = none)
- ADR-044: the operator labels what it creates and caches six core kinds only by the cluster label; a cache miss falls back to an API read
- ADR-045: the data DB's syncprov checkpoint defaults to "100 10", converged per pod; "none" is the only opt-out
- ADR-046: PRs labelled `dev images` publish public dev/ images tagged by branch slug, deleted after 7 days or when the PR closes
- ADR-047: images build in CI with BuildKit from one docker-bake.hcl graph on GitHub-hosted runners, so development needs no local hardware
- ADR-048: a C launcher entrypoint sets slapd's soft open-file limit to min(hard, 65,536); the operator never sets command
- ADR-049: e2e runs on kind on GitHub runners against a labelled pull request's dev images: smoke tier built, slow tier planned *(Proposed)*
- ADR-052: slaptain operates unmodified slapd correctly; a feature stands no higher than what it requires, so patched means experimental
- ADR-053: cluster-wide by default; watchNamespaces confines the operator per namespace, which is the boundary; Secret verbs cut to those used
- ADR-054: CI-published images carry an SBOM, max provenance and a keyless cosign signature, and the slapd image ships dpkg records so the SBOM lists OpenLDAP
- ADR-055: spec.singleWriter publishes <name>-write on one sticky eligible RW pod, moved only when it cannot take writes; per site
- ADR-056: every delta-syncrepl DB's session log is its own journal, set by the init container at pod start; the operator writes neither attribute
- ADR-057: each pod purges on its own slot of an epoch grid; <name>-write moves a leadTime ahead of the purge (supersedes ADR-037) *(Proposed)*
- ADR-058: with TLS on, the operator configures its pods over ldaps:// on 1025, verifying the client Service name, and slapd refuses plaintext cn=config admin binds; with TLS off it stays plaintext and says so; a rejected certificate shows as ControlChannelEncrypted=False/CertificateRejected *(Proposed)*
- ADR-059: an operator upgrade restarts no slapd pod: default images are kept from the StatefulSet; a release that needs a roll raises the data-plane epoch *(Proposed)*
- ADR-060: one SlapdUser per service account, owned per listed attribute; its password follows a Secret, with overlap unless ppolicy; every site converges alone under an identical-resources contract (supersedes ADR-009)
- ADR-061: `status.formedAt` records once that every RW pod was Ready; the phase reads it (Bootstrapping only before), nothing acts on it; per site *(Proposed)*
