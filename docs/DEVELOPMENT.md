# Development Guide

How to build, run, test, debug and change slaptain: which command does what, in
which order, and where the real reference lives. This guide does not re-explain
LDAP or the operator model — [`ONBOARDING.md`](ONBOARDING.md) does that — and it
does not restate the project's conventions and discipline in full, which live in
[`CLAUDE.md`](../CLAUDE.md) (written for coding agents, binding for humans too).

---

## Prerequisites

| Tool | Why |
|---|---|
| `buildx` + a BuildKit worker | Image builds: `docker-bake.hcl` is the build graph, driven by `make` here and by `docker buildx bake` in CI. The worker can be Docker's, a rootless `buildkitd` user service, or a remote one — see *Getting a BuildKit worker* below. `BUILDX=buildx` where buildx is a standalone binary rather than a Docker CLI plugin. podman is only needed to run `docs/its9398/` |
| Go | Two modules: the operator and the e2e suite. `operator/go.mod` carries the authoritative version |
| Helm 3 | Every deployment path is Helm. There is no kustomize in this repo |
| `kubectl` | Contexts for each cluster you target |
| `yq` v4 | Only for `lab.yaml` — `tests/e2e.sh` refuses to read a config file without it |
| `ldap-utils` | `slctl ldapsearch` wraps the system binary; `tests/e2e-storm-repro.sh` needs it too |

Kubebuilder, controller-gen, setup-envtest and golangci-lint are **not**
prerequisites: `operator/Makefile` downloads pinned versions into
`operator/bin/` on first use.

Every target that touches a cluster takes `CONTEXT=<name>`, which threads
`--context` / `--kube-context` through every `kubectl` and `helm` call. Without
it they use the current kubeconfig context.

On the cluster side you need a **default StorageClass** — persistence is
mandatory since [ADR-013](adrs/adr-013-defer-hot-database-management.md), the
`persistence.enabled` field is gone — and a registry the cluster can pull from.
If it cannot pull from anywhere, `DELIVERY=import` ships images to the nodes
over SSH instead (see below).

---

## Repository map

Two Go modules, deliberately separate: `operator/`
(`github.com/chuck-chuck-chuck-net/slaptain/operator`) holds the kubebuilder v4
operator plus the `slctl` CLI under `cmd/slctl/`, and `tests/e2e/` is its own
module so the test suite's dependencies never leak into the shipped binary.

`images/` holds four build contexts: `openldap` (the `slapd` and `slapd-init`
images from one `Containerfile`, plus the legacy 2.6 `Containerfile.ol26-*`
files and the vendored Debian packaging fork that produces the `.deb` files;
[README](../images/openldap/README.md),
[ADR-021](adrs/adr-021-openldap-2.7-dual-images.md)), `slapd-toolkit`,
`operator` and `slapd-exporter`.

`charts/` holds four: `operator` (the operator itself, with the generated CRDs
under `crds/`), `slapd` (a `SlapdCluster` CR — one site), `slapd-mesh` (a whole
multi-site mesh, applied identically at every site — this is what the tests
deploy), and `slapd-toolkit` (debug pod).

`tests/` holds the Ginkgo suite (`tests/e2e/`), its fixtures
(`tests/resources/{example,lab,storm-repro}/`) and the orchestration scripts —
`e2e.sh` for the normal cycle, `e2e-migration.sh` and `e2e-storm-repro.sh` for
the two scenarios that need their own topology.

---

## Building images

```bash
make all          # every image + slctl; publishes nothing
make push         # build, then push every image
make show-tag     # print the tag everything will be built and deployed with
```

The targets are aliases onto `docker-bake.hcl`, so a laptop and CI build the
same graph, and each OpenLDAP package set compiles once per run for both
images that consume it. BuildKit's cache is what makes a second build fast.
`build-*` builds and discards the result, which checks the gates inside the
Containerfile. Add `BAKE_FLAGS=--load` to keep an image in a local Docker
store, where there is one. `RUN_UPSTREAM_TESTS=1` adds OpenLDAP's own test suite to the package
build; it costs tens of minutes and is off by default.

Individual targets: `build-init`, `build-slapd` (the pure pair),
`build-slaptain` (the patched pair), `build-ol26`, `build-ol26src`,
`build-toolkit`, `build-operator`, `build-exporter`, `build-slctl`
(→ `bin/slctl`, plus `install-slctl` for `/usr/local/bin`).
`docker buildx bake --print <target>` shows what one resolves to.

### Getting a BuildKit worker

`buildx` is a client; the build happens in a worker. Three ways to have one,
and the graph is identical on all of them:

- **Docker's built-in worker.** Nothing to set up, and `BUILDX="docker buildx"`
  — the Makefile's default — already addresses it.
- **A rootless `buildkitd` of your own.** No Docker on the machine at all.
- **A remote worker.** The build runs wherever the worker is and the client
  needs no daemon: `buildx create --driver remote --name <n> tcp://<host>:<port>`,
  then `buildx inspect --bootstrap <n>`. This is the shape CI uses.

The rootless case is the one with steps, and most distributions have already
taken them: the `buildkit` package ships a **systemd user unit** that runs
`buildkitd` under `rootlesskit`, so there is no unit file to write.

```bash
# The user namespace the daemon runs in needs a subordinate id range.
# Distribution packages usually create one; this prints it, or nothing.
grep "^$USER:" /etc/subuid /etc/subgid

systemctl --user enable --now buildkit.service
loginctl enable-linger "$USER"

buildx create --driver remote --name local-rootless --use \
    "unix://$XDG_RUNTIME_DIR/buildkit/rootless"
buildx inspect --bootstrap local-rootless
```

The driver is `remote`, not `docker-container`: the daemon is already running
and buildx only has to reach its socket. `docker-container` would ask it to
start a *second* BuildKit, inside a container it has no Docker to create.

Three things that are easy to get wrong, in the order you will meet them:

**`BUILDX` defaults to `docker buildx`.** Without Docker every image target
then fails on a missing `/var/run/docker.sock`, which reads as a broken build
rather than an unset variable. Export `BUILDX=buildx` once; every build target
goes through it.

**Lingering is off by default.** Without `enable-linger` the user unit stops
with the last login session, so a build driven over SSH — or any detached run
— loses its worker partway through. The symptom is a connection refused on a
socket that answered a moment ago.

**A remote driver has no local image store**, so `BAKE_FLAGS=--load` has
nowhere to put the result. Push instead (`make push`), or have the builder
write a file: that is what `make import` does, with
`--set <target>.output=type=docker,dest=.build/<target>.tar`.

### The tag

`GIT_TAG` is derived, not configured — by `scripts/image-tag.sh`, the single
source shared by the Makefile and `tests/e2e.sh`: an exact git tag if `HEAD` is
on one, otherwise the short commit hash, and on a dirty working tree
`<hash>-dirty-<contenthash>`.

That is what the build *is*. How it is **addressed** in a registry is a second
question with a second variable, `IMAGE_TAG` (`docs/VERSIONING.md`): a version
tag loses its `v` (`v0.2.1` → `:0.2.1`), anything else gains a `sha-` prefix
(`:sha-09ecf10`, `:sha-09ecf10-dirty-<contenthash>`). `make show-tag` prints
all three — git, image, chart.

The dirty suffix hashes the actual diff, so the
same dirty state always derives the same tag (builds and e2e runs agree),
while a different edit derives a different one — a stale image can never
masquerade as your current tree. Untracked files are invisible to the tag
(`git add -N` a new file if it must count before its first commit).

Deploying still requires the tag to have been built and delivered, so
`tests/e2e.sh setup` probes the registry first and fails immediately — with
the fix spelled out — when the derived tag was never pushed. The two working
loops:

```bash
make push && ./tests/e2e.sh all <context>   # same tree state → same tag, just works

make push                                   # …or note a tag once
GIT_TAG=<pushed-tag> ./tests/e2e.sh all <context>   # …and pin it while editing
```

Override `REGISTRY` (default `ghcr.io/chuck-chuck-chuck-net`) and `PROJECT` for
your own registry; images are always `$(REGISTRY)/$(PROJECT)/<image>:$(GIT_TAG)`.

### Delivery: push or import

`DELIVERY=push` (default) pushes to the registry. `DELIVERY=import` saves each
image and loads it into every node's CRI over SSH — for clusters with no
reachable registry:

```bash
make import CONTEXT=<context>        # init, slapd, toolkit, operator
make import-ol26 CONTEXT=<context>   # the legacy pair, separately
```

The import checks `kubectl get nodes` for the tag first and skips when it is
already there; with content-derived tags, a tag match is a version match. SSH
user and CRI flavour come from node annotations, so you set them once per
cluster rather than on every invocation:

```bash
kubectl annotate nodes --all slaptain.chuck-chuck-chuck.net/cri=crio
kubectl annotate nodes --all slaptain.chuck-chuck-chuck.net/node-user=<user>
```

Precedence is CLI/env > annotation > default (`containerd`, `debian`). Node
addresses come from the k8s `InternalIP` unless you pass `NODE_IPS="..."`.

### When you need the `-ol26` pair

Only for legacy interop: a hot migration whose source is an OpenLDAP 2.6
deployment ([ADR-011](adrs/adr-011-hot-migration-topology.md)), or a run that
deliberately exercises the legacy storage format. (This line used to say
"the ITS#9580 behaviour 2.7 fixes" — retracted: the storm is ITS#9398 and 2.7
fixes nothing about it.) Pin **both** tags or
neither — 2.6 and 2.7 do not share an on-disk format. Deployment-side, that is
`SLAPD_TAG_SUFFIX=-ol26`, which touches only the slapd pair and leaves operator
and toolkit on the plain tag. The full version and tag contract, including the
2.6 → 2.7 migration runbook, is [`OPENLDAP-VERSIONS.md`](OPENLDAP-VERSIONS.md).

---

## Running the operator

### Deployed (Helm)

```bash
make operator-helm-install CONTEXT=<context>
make deploy-operator CONTEXT=<context>   # build + deliver + upgrade + rollout restart
```

`operator-helm-install` depends on `operator-crd-apply` because **Helm installs
a chart's `crds/` only on the first `helm install`, never on `helm upgrade`**.
Upgrade with a raw `helm upgrade` and a new or changed CRD silently stays stale,
after which the operator ignores fields you know you set. `operator-crd-apply`
applies
`operator/config/crd/bases/` server-side (also sidestepping the client-side
last-applied-annotation size limit the large CRDs would hit).

### Local (no image build)

```bash
make operator-crd-apply          # CRDs must exist in the cluster
cd operator && make run          # manifests + generate + fmt + vet, then go run ./cmd/main.go
```

It runs against your current kubeconfig context with your own credentials.
Scale any deployed operator to zero first — two managers reconciling the same
CRs is a fight you do not want to debug.

### Changing the API types

```bash
make operator-generate           # zz_generated.deepcopy.go
make operator-manifests          # CRD YAML + RBAC role, then syncs CRDs into charts/operator/crds/
                                 # and the role into charts/operator/files/manager-role.yaml
```

House rule: the generated CRD under `operator/config/crd/bases/` and its copy
under `charts/operator/crds/` are **committed together with the type change**.
A chart carrying a CRD older than the code it deploys is the same failure mode
as the upgrade gotcha above, just committed.

RBAC works the same way. The operator's permissions are the `+kubebuilder:rbac`
markers in the controllers and nothing else: the chart's ClusterRole renders its
rules from `charts/operator/files/manager-role.yaml`, a copy of the generated
`operator/config/rbac/role.yaml`. Change a marker, run `make operator-manifests`,
commit the role and its chart copy with the marker. `make verify-generated`
fails on a copy that has drifted.

### Gates

```bash
cd operator && make build        # compile
cd operator && make test         # envtest (auto-downloads the binaries) + fmt + vet
cd operator && make lint         # golangci-lint, pinned version, auto-installed
make helm-lint                   # lint + render all four charts in the shapes users install
make verify-generated            # checked-in CRDs / RBAC / deepcopy still match the Go sources
```

CI (`.github/workflows/`) runs exactly these gates on every push and pull request:
`test.yml` (`make tidy` for all three modules, `verify-generated`, the envtest unit
tests, and a compile of the e2e suite), `lint.yml` (golangci-lint over **every** finding
in each module — both are at zero — plus `helm-lint`), `codeql.yml` and `security.yml`.
The e2e suite itself is not run in CI — it needs a lab cluster (see below).

#### Dependabot and the mirrored module

`tests/e2e` replaces the operator module by path, so its `go.mod` carries the
operator's whole dependency graph, most of it `// indirect`. Dependabot bumps one
module's `go.mod` and never touches a requirement that is indirect elsewhere, so a
bump in `/operator` of anything `tests/e2e` only reaches through the operator
(prometheus/client_golang was the first, in #25) arrives untidy and fails the tidy
check — correctly: at that commit the e2e suite does not compile under
`-mod=readonly`. `dependabot-tidy.yml` finishes the job on every Dependabot PR that
touches a `go.mod`: it runs `make tidy` and pushes the result onto the PR branch.

One setting decides whether that pushed commit gets CI. A push made with the
workflow's own `GITHUB_TOKEN` triggers no workflows, by GitHub's design, so the PR
would sit without checks on its new head. Store a fine-grained token with
`contents: write` on this repository as a **Dependabot** secret (Settings → Secrets
and variables → Dependabot, not Actions — a Dependabot-triggered workflow sees only
those) named `DEPENDABOT_TIDY_TOKEN`, and the push runs CI like any other. Without
it the workflow still pushes; close and reopen the PR to run the checks. The
hand-run equivalent is `make tidy` on the branch and a push, and `@dependabot rebase`
discards the tidy commit, after which the workflow simply runs again.

#### Running the lint gate before the push

`hack/git-hooks/pre-push` runs the same linter, at the same pinned version and
against the same `.golangci.yml`, over every module this push would touch — so a
finding costs a second here instead of a round trip through CI. Wire it once:

```bash
git config core.hooksPath hack/git-hooks
```

Warm, it adds well under a second to a push; the first run builds the linter's
cache. `SKIP_LINT=1 git push` bypasses it. The modules are discovered by their
`.golangci.yml`, so a third one needs no edit to the hook.

The linter runs under the Go toolchain named by the `go` line in
`operator/go.mod`,
because golangci-lint's bundled `x/tools` cannot read the export data a newer stdlib writes.
`LINT_GOTOOLCHAIN` in `operator/Makefile` and the hook both read that line,
so a Go bump moves the lint toolchain with it.
A pin below the `go` line would make every lint run die on `go.mod requires go >= …`
before a single linter starts.

Publishing is CI's too, and goes through the Makefile so the tag rule in
[Versioning](VERSIONING.md) stays the single source: `publish-main.yml` runs `make push`
on every push to `main` (images at `sha-<hash>`), and `publish.yml` runs on a `v*` tag —
`make push`, `make charts-push`, then a GitHub release carrying the `slctl` binaries and a
`slaptain-crds.yaml` bundle for the CRD-apply step that `helm upgrade` cannot do.

---

## Deploying a cluster to hack on

```bash
make gencert CONTEXT=<context>            # creates the namespace + the slapd-tls Secret
make cluster-helm-install CONTEXT=<context>
make testing-apply CONTEXT=<context>
```

`gencert` creates `slaptain-testing` if needed and is idempotent.
`cluster-helm-install` deploys `charts/slapd` with
`tests/values.slapd-persistent.yaml` (3 RW pods, 1 RO replica, replication on)
and pins the slapd image tags to `$(GIT_TAG)$(SLAPD_TAG_SUFFIX)`.
`testing-apply` applies `tests/resources/$(TEST_RESOURCES)/` — the `SlapdSchema`,
`SlapdDatabase`, `SlapdUser` and readpw Secret fixtures. `TEST_RESOURCES` defaults to
`example`, the open-source fixtures, in both the Makefile and `tests/e2e.sh`.

Minimal hand-rolled alternative: the sample CRs under
`operator/config/samples/` (`ldap_v1alpha1_slapdcluster.yaml` and siblings).

The operator generates the credentials rather than taking them from you: the
cluster controller creates `<name>-config-password` (the `cn=config` admin), the
database controller creates `<dbname>-credentials` (data admin + replication
bind). Both hold plaintext, which the operator reads back whenever it talks
LDAP. The layout and the bring-your-own-credentials path are in
[`ONBOARDING.md`](ONBOARDING.md#secret-and-credential-model) and
[`BOOTSTRAP.md`](BOOTSTRAP.md).

Tear down with `make testing-delete cluster-helm-uninstall`.

---

## The e2e cycle

[`tests/README.md`](../tests/README.md) is the authority — gates, env vars,
fixtures, topologies, troubleshooting. The short version:

```bash
./tests/e2e.sh config                    # resolved config, touches no cluster
GIT_TAG=<pushed-tag> ./tests/e2e.sh all <context> [more-contexts...]
```

One context is single-site; two or more is multi-site with a full
external-peer mesh and the cross-site specs enabled. With no context, the
script takes every site in `lab.yaml` (below), or the current kubectl context
when there is no lab file. The
script provisions NodePorts, exports the addresses the suite needs, runs
`go test ./tests/e2e`, and tears the NodePorts down. `setup` / `test` /
`teardown` split it when you want to iterate: set up once, re-run `test`.

Describe the lab once in `lab.yaml` at the repo root (gitignored;
`E2E_CONFIG=<path>` overrides) instead of carrying contexts and node-access IPs
on every invocation — schema and comments in
[`lab.yaml.sample`](../lab.yaml.sample). It supplies lab facts only; per-run
knobs (`GIT_TAG`, `SLAPD_TAG_SUFFIX`, the `E2E_*` gates) stay on the command
line, and environment variables always win over file values.

Against an already-deployed cluster, `make e2e-run` runs the suite directly.
Iterating on one area, three flags matter: `E2E_LABEL_FILTER` (a Ginkgo label
expression, e.g. `accesslog` or `backup && !restore`), `FAIL_FAST=1` (stop at
the first failure instead of letting the cascade bury its cause — nothing is
torn down, so the cluster is left ready for `slctl`), and `E2E_SEED` (the
suite shares one mutable cluster, so spec order matters; replaying the logged
seed reproduces a run exactly). Heavier scenarios are behind their own
`E2E_*` gates; which to combine for a full run, and which need a run of their
own, is in [A full run](../tests/README.md#a-full-run).

Two scenarios bring their own topology and have their own scripts:
`tests/e2e-migration.sh` (consumer-only → peer promotion, wrapped by
`make e2e-migration`) and `tests/e2e-storm-repro.sh`, which manufactures the
ITS#9398 conditions on an `-ol26` mesh and exits `0` when it finally gets the
no-storm assertion red, `3` on an honest negative.

---

## Debugging

**Read [`reconcile-loop-fixes.md`](reconcile-loop-fixes.md) first.** It is the
log of every reconcile and replication bug found so far, with the symptom, the
root cause and why it was hard to spot. A surprising fraction of new symptoms
are an old entry wearing a new hat, and at least one entry exists specifically
to stop the next person re-attempting an optimisation that breaks convergence.

`slctl` ([`slctl.md`](slctl.md), `make build-slctl`) is the first tool to reach
for:

| Command | Use |
|---|---|
| `slctl status` | Phase, replicas, conditions — the 5-second look |
| `slctl inspect` | Per-pod LDAP queries plus CSN-convergence, topology and stanza-count checks; non-zero exit on failure |
| `slctl debug-dump` | Everything (CRs, pod logs, LDAP state, events, operator logs) into a timestamped directory |
| `slctl ldapsearch` | `ldapsearch` with the endpoint and bind identity resolved for you; `--as config\|replication` to read an accesslog, `--verbose` to print the equivalent raw command |
| `slctl debug` | Attach a toolkit container to a running slapd pod, adapting to the namespace's PodSecurity level |

The slapd image is distroless and has no shell, so interactive work goes
through the toolkit image: `make toolkit-install` for a persistent pod with
credentials and the CA pre-wired, or `tests/pod-debug.sh` for an ephemeral
`kubectl debug` container with the low-level capabilities.

Operator logs: `kubectl logs -n slaptain-system deploy/slaptain`. slapd's own
logs use hex epoch timestamps — pipe them through
`tests/decode-slapd-ts.sh` to get ISO 8601. Raising slapd's verbosity is
`spec.logLevel` on the `SlapdCluster` (the e2e fixture uses 16640: sync debug
plus stats, which several specs depend on).

---

## Discipline

Three rules carry more weight here than in most repos. [`CLAUDE.md`](../CLAUDE.md)
states them in full; the short form:

### ADRs are first-class

[`docs/adrs/`](adrs/) records the decisions that constrain what you may build.
Check for a relevant one before designing, and follow it if it exists. If your
change conflicts with one, discuss it before writing code rather than silently
diverging. A decision whose scope grows gets an amendment with its date, never a
rewrite — the history of the reasoning matters as much as the conclusion.

### Fix Discipline

A fix lands only on a demonstrated root cause — logs, live cluster state, a
reproduction — never a plausible theory. Prefer the explanation that also
accounts for why it used to work. Map the blast radius against the ADRs and
`reconcile-loop-fixes.md`, and confirm the default path stays unchanged. Every
reconcile or replication fix gets an entry in that log.

### Test Discipline: red first

Every test must have been observed to fail, for the right reason, at least once
before it counts as coverage. A test written alongside the code it checks
mirrors that code's assumptions, bugs included — it passes, and it was never
shown to catch anything. Write the assertion from the ADR, watch it go red, then
implement. Where a test genuinely cannot go red, say so in writing: the
stale-cookie tripwire is on record as never having been observed red, with the
measurements that explain why, instead of being presented as proven coverage.
Behaviour-preserving refactors under green tests need no new red.

---

## File by file

What each top-level file and directory holds; `tests/` is described in `tests/CLAUDE.md` and `tests/README.md`.

```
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
│   ├── SERVICE-ACCOUNTS.md         # USER guide (ADR-060): `SlapdUser` — a first account, what the spec owns, adoption, rotation with and without overlap, ppolicy, the multi-site contract, conditions by reason
│   ├── WRITE-ENDPOINT.md           # USER guide (ADR-055): the single writer — `spec.singleWriter`, how the writer is chosen and moves, the re-dial contract, per-site scope, composing with the rotation
│   ├── PURGE-ROTATION.md           # USER guide (ADR-037): the client-side precondition FIRST, then how to turn the rotation on, the sizing arithmetic (capacity condition, P = w·n·t/r, the lead window τ < d < t − P and how it closes as the write rate rises), what to observe, and the limits
│   ├── PLACEMENT.md                # USER guide (ADR-043): where a cluster's pods land. The generated per-fleet spread and why `ScheduleAnyway`; the `DoNotSchedule`-plus-bound-local-PV deadlock; absent (generated default) vs `[]` (none) and why that needs a `*[]T`; and why cross-fleet separation is NOT expressible as a spread, with its `N >= n_w + n_r` bound
│   ├── DEBUG-IMAGES.md             # slapd:<tag>-debug / -asan: diagnostic image variants for heap corruption
│   ├── OPENLDAP-VERSIONS.md        # Dual 2.7/2.6 image pairs, tag scheme, 2.6→2.7 migration runbook (ADR-021)
│   ├── BACKUP-PLAN.md              # ADR-014 implementation breakdown (phases)
│   ├── PURGE-ROTATION-PLAN.md      # ADR-037 implementation breakdown: per-pod purge phases + the rotating write endpoint
│   ├── AUTHORSHIP-GATE-PLAN.md     # ADR-036 implementation breakdown: born read-only, witnesses, init/restore stamps, the hand release
│   ├── INTERRUPTED-REFILL-PLAN.md  # ADR-036 amendment 2026-12-11 breakdown: refill marker, hold ACL, noSync while held, e2e
│   ├── adr036-refill/              # Upstream-facing podman repro: a multi-provider node stopped mid-refill (plain 2.7.2, arms base/acl/marker)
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
│       ├── adr-056-journal-session-log-at-pod-start.md
│       ├── adr-057-purge-off-the-write-path-as-built.md
│       ├── adr-058-operator-control-channel-over-verified-tls.md
│       ├── adr-059-operator-upgrades-do-not-restart-slapd.md
│       └── adr-060-service-accounts-converged-at-every-site.md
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
│   │   ├── slapduser_types.go      # SlapdUser CRD — one service account, password from a Secret (ADR-060)
│   │   └── zz_generated.deepcopy.go
│   ├── internal/controller/
│   │   ├── slapdcluster_controller.go
│   │   ├── slapdcluster_restore.go # bootstrapFrom restore state machine (ADR-014 Phase 5)
│   │   ├── slapddatabase_controller.go
│   │   ├── slapdschema_controller.go
│   │   ├── slapdbackup_controller.go        # on-demand backup → co-located Job
│   │   ├── slapdscheduledbackup_controller.go # cron + retention
│   │   ├── slapduser_controller.go          # SlapdUser: write pod, ppolicy read, one LDAP write per pass (ADR-060)
│   │   ├── slapduser_decide.go              # pure: DN validation, duplicates, attribute diff, the password decision
│   │   ├── slapduser_plan.go                # pure: one pass's write and conditions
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
```

## Makefile targets

The full list of root targets (the root `CLAUDE.md` keeps the daily ones).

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
| `make operator-helm-install` | `helm upgrade --install slaptain ./charts/operator` (depends on `operator-crd-apply`, so a new/changed CRD lands on upgrade too). Lab loop: `make operator-helm-install CONTEXT=<context> GIT_TAG=<tag>`. `SITE_NAME=<site>` sets the operator's mesh site identity (ADR-028 §4) — needed to walk `docs/MULTI-SITE.md` against a local build, since `make <target> --set …` cannot work (make parses `--set` itself); `HELM_ARGS=…` passes anything else through |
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

## Which document answers what

| Document | Answers |
|---|---|
| [`ONBOARDING.md`](ONBOARDING.md) | LDAP and OpenLDAP concepts, the operator model, the credential model, common operations |
| [`BOOTSTRAP.md`](BOOTSTRAP.md) | How a cluster comes up: init container vs operator phases, credential flow, peer discovery |
| [`REPLICATION.md`](REPLICATION.md) | Delta-syncrepl, the RID scheme, in-cluster and cross-site topologies |
| [`BACKUP.md`](BACKUP.md) | `SlapdBackup`, scheduled backups, restore into a fresh DB, in-place rollback |
| [`OPENLDAP-VERSIONS.md`](OPENLDAP-VERSIONS.md) | Which image is 2.7 vs 2.6, how to pin, the 2.6 → 2.7 migration runbook |
| [`slctl.md`](slctl.md) | The CLI: every command, flag and check, and how to read contextCSN |
| [`reconcile-loop-fixes.md`](reconcile-loop-fixes.md) | Past reconcile/replication bugs — read before debugging a new one |
| [`MIGRATION-PLAN.md`](MIGRATION-PLAN.md), [`MIGRATION-HOT.md`](MIGRATION-HOT.md), [`MIGRATION-LEGACY-SOURCE.md`](MIGRATION-LEGACY-SOURCE.md) | Replacing a legacy OpenLDAP: phases, hot-migration mechanics, source-side prep |
| [`BACKLOG.md`](BACKLOG.md) | Cross-cutting tech debt not tied to a plan or an ADR |
| [`adrs/`](adrs/) | Why the design is what it is |
| [`../tests/README.md`](../tests/README.md) | The test suite: gates, env vars, fixtures, multi-site setup |
| [`../CLAUDE.md`](../CLAUDE.md) | Conventions, discipline, and the agent-facing project summary |
