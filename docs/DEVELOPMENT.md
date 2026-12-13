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
`SlapdDatabase` and readpw Secret fixtures. `TEST_RESOURCES` defaults to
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
