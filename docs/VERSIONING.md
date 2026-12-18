# Version numbering: where the `v` goes, and where it must not

**The rule, in one line:** the `v` belongs to the **git tag** and to nothing else.

Everything downstream of the tag — container image tags, chart versions, chart `appVersion`,
`helm --version`, CHANGELOG headings — carries the bare semver: `0.2.0`, not `v0.2.0`.

SemVer 2.0.0 says outright that `v1.2.3` is *not* a semantic version; `1.2.3` is, and the `v`
is a common prefix for the *tag that points at it*. Git tags conventionally carry it; the
artifacts named by that tag should not.

Be precise about how much of that is a rule. For `Chart.yaml`'s `version:` it is enforced —
Helm rejects a leading `v` outright. For **container image tags it is convention, not law**:
`:v1.2.3` is a perfectly legal Docker tag and respectable projects ship it (cert-manager,
among others). So the case for stripping it there is not "the other way is invalid"; it is
that one spelling everywhere makes `appVersion` and the image tag the *same string*, which
turns the charts' `image.tag | default .Chart.AppVersion` fallback from a coincidence that
has to be maintained into an identity that cannot drift. That is worth more than either
spelling on its own merits, and it is why picking the same one as the sibling project costs
nothing.

---

## 1. The surfaces, and which spelling each takes

| Surface | Spelling | Example |
|---|---|---|
| git tag | **with `v`** | `v0.2.0`, `v0.2.0-rc1` |
| image tag, untagged commit | `sha-` + hash | `slapd:sha-09ecf10`, `slapd:sha-09ecf10-dirty-<state8>` |
| GitHub release title | **with `v`** (mirrors the tag) | `v0.2.0` |
| container image tag | bare | `slapd:0.2.0` |
| Helm chart version (the OCI tag) | bare | `charts/slapd:0.2.0` |
| `Chart.yaml` `version:` | bare | `version: 0.2.0` |
| `Chart.yaml` `appVersion:` | bare, and equal to the **image tag** | `appVersion: "0.2.0"` |
| `helm --version <x>` | bare | `--version 0.2.0` |
| CHANGELOG heading | bare | `## [0.2.0] - 2026-09-19` |

Two of these are not free choices:

- **`Chart.yaml` `version:` must be strict SemVer-2** — Helm rejects anything else, and a
  leading `v` is not SemVer. Off-tag builds therefore need a pseudo-version such as
  `0.0.0-<hash>`, which is a valid pre-release. (This is also why there is no `latest` *chart*
  tag anywhere: Helm reads `--version` as a semver constraint, and `latest` is not one.)
- **`appVersion` is packaged from `IMAGE_TAG`, not from `CHART_VERSION`.** In both projects the
  chart templates read `{{ .Values.image.tag | default .Chart.AppVersion }}`, so `appVersion`
  is not merely descriptive — it is *consumed as a registry address*. It therefore has to be
  the address. On a version tag the two are the same string and the choice is invisible; off
  a tag they diverge (`0.0.0-09ecf10` vs `sha-09ecf10`) and only one of them names an image
  that exists. See trap 5.

- **`helm --version` against an OCI registry is passed through as the registry tag.** It does
  not normalise, and it does not fall back. Measured on the sibling project:

      $ helm show chart oci://ghcr.io/.../charts/littlered --version v0.4.0-rc1
      Error: failed to perform "FetchReference" on source:
        ghcr.io/.../charts/littlered:v0.4.0-rc1: not found

      $ helm show chart oci://ghcr.io/.../charts/littlered --version 0.4.0-rc1
      version: 0.4.0-rc1

  So getting the spelling wrong is a hard 404, not a graceful miss.

---

## 2. Where slaptain stands: adopted at v0.2.1

**Adopted 2026-09-19.** The rule above is slaptain's, identical to the sibling project's, and
the Makefile and `tests/e2e.sh` implement it.

What changed was one variable becoming two. `GIT_TAG` (from `scripts/image-tag.sh`) answers
*what is HEAD* and is unchanged — a version tag, else a short hash, else a content-hashed
dirty form. `IMAGE_TAG` answers *how is it addressed*: the bare semver on a version tag,
`sha-<hash>` on anything else. Every image name, every `--set image.tag=` and `--app-version`
derives from it.

The predicate is "is HEAD on a version tag **at all**", prefix-matched so an `-rc1` counts —
a release candidate is addressed like any other tagged build. Whether something is a *final*
release is a different question with a different answer (it gates things like `:latest`, which
an rc must not move), and conflating the two is trap 2 below.

    $ make show-tag GIT_TAG=v0.2.1     $ make show-tag GIT_TAG=09ecf10
    git:    v0.2.1                    git:    09ecf10
    image:  0.2.1                     image:  sha-09ecf10
    chart:  0.2.1                     chart:  0.0.0-09ecf10

On a tag, one string for all three, which is the point: the charts default their image tag to
`.Chart.AppVersion`, so `helm install ./charts/operator` from a checkout and the image a
release build pushes now name the same thing *by construction*.

**What this fixed, concretely.** Before adoption, a git checkout rendered
`…/operator:0.2.1` (from the in-tree bare `appVersion`) while a release build published
`…/operator:v0.2.1`. `helm install ./charts/operator` therefore pulled a tag that would
never exist; the `make` targets masked it by passing `--set image.tag=$(GIT_TAG)` explicitly,
so it only bit a user doing the obvious thing. The published **v0.2.0 release is not affected**
and needs no correction: it was packaged with `--app-version $(GIT_TAG)`, so its chart carries
`appVersion: v0.2.0` and its image is `operator:v0.2.0` — both spellings wrong under this
rule, but wrong *together*, so it resolves. Verified against the registry rather than assumed:

    helm template slaptain oci://ghcr.io/chuck-chuck-chuck-net/charts/slaptain --version 0.2.0
      → image: "ghcr.io/chuck-chuck-chuck-net/slaptain/operator:v0.2.0"   (registry: 200)

**Why `sha-` on untagged builds.** In the sibling project the prefix is forced: its CI uses
`docker/metadata-action`, whose `type=sha` publishes exactly that, so a Makefile default
asking for `:<hash>` could never address a CI-built image. slaptain had no such constraint when
it took the spelling (it published by hand until 2026-10-10); its workflows now publish through
`make push` and `make charts-push`, so CI goes through this very rule rather than re-deriving
it (`.github/workflows/publish*.yml`, which also refuse a release whose tag the Makefile did
not see). It also makes a
registry listing self-describing: `0.2.0` is a release, `sha-09ecf10` is a build of a commit.

The `-dirty-<state8>` half is slaptain's own and predates this (`scripts/image-tag.sh`): a
bare `-dirty` would alias every dirty state of a commit to one tag, so a stale image could
masquerade as the current tree. It survives inside the new prefix unchanged.

**The `sha-` prefix never enters a version number.** `CHART_VERSION` derives from `GIT_TAG`,
not `IMAGE_TAG`: an untagged build produces chart `0.0.0-09ecf10` while addressing images at
`sha-09ecf10`. A registry addressing convention has no business inside a semver, and the
sibling project splits it the same way.

**`appVersion` takes `IMAGE_TAG`.** Both `charts-package` and `operator-chart-package` package
with `--version $(CHART_VERSION) --app-version $(IMAGE_TAG)`. That is deliberate and was
checked rather than assumed: off-tag, `--app-version $(CHART_VERSION)` produces a chart whose
default image is `operator:0.0.0-09ecf10` while `make push` publishes `operator:sha-09ecf10`.
The sibling project reached the same conclusion and changed to match (its
`fix(chart): appVersion must be the image ADDRESS, not the chart version`), so the two are
aligned on the corrected form rather than on the first one written.

**The discontinuity is deliberate and stops here.** Images through `v0.2.0` carry the `v`
(`v0.0.18` … `v0.2.0`); `0.2.1` onwards do not. History is immutable and honest; a partial
re-tag would be worse than either extreme. Chart *versions* never carried it, so the chart
series is continuous — only `appVersion` changes spelling, from `v0.2.0` to `0.2.1`.

## 3. How it was adopted (kept for the reasoning, the work is done)

1. **Split "what this build IS" from "how it is ADDRESSED."** They are different questions and
   one variable cannot answer both — `GIT_TAG` feeds `CHART_VERSION`, where a `v` is illegal,
   *and* image names, where today it is mandatory. Introduce a second variable:

       IMAGE_TAG := $(if $(filter v%,$(GIT_TAG)),$(GIT_TAG:v%=%),$(GIT_TAG))

   and use `IMAGE_TAG` in every `*_IMAGE` definition. `GIT_TAG` keeps its current meaning and
   `scripts/image-tag.sh` does not change — the off-tag hash forms pass through untouched.

2. **Decide what happens to the already-published `v0.0.x` images.** They are immutable history.
   Either leave them (the convention starts at the next release, stated in the CHANGELOG) or
   re-tag copies without the `v`. Leaving them is simpler and honest; a partial re-tag is worse
   than either extreme.

3. **Only then let a release tag be cut.** Once images and `appVersion` agree, the chart's
   default-image fallback is correct by construction and needs no code change.

---

## 4. Five traps, all of them observed in practice

These are the ways the rule gets broken *after* someone has written it down. Each one was hit
for real on the sibling project; none was caught by a test.

1. **Using the git tag verbatim as an image tag.** Produces `:v0.4.0`, which no CI ever
   publishes, so every default pull 404s at the one moment it matters most — the release.
   This was slaptain's state until v0.2.1.

2. **Reusing an `IS_RELEASE_TAG`-style predicate to decide *addressing*.** A predicate written
   to gate `:latest` deliberately excludes pre-releases (an rc must not move `latest`). Key
   image addressing off it and an rc falls into the "untagged" branch and gets a nonsense tag
   like `sha-v0.4.0-rc1`. The question to key off is *"is HEAD tagged at all"*, which is a
   different question. Two predicates, not one.

3. **`--app-version $(GIT_TAG)` while `--version` strips the `v`.** The chart then carries
   `appVersion: v0.4.0`, and because the templates default the image tag to `appVersion`, the
   chart's default image points at a tag that does not exist. This shipped once on the sibling
   project: its published `0.2.1` chart carries `appVersion: v0.2.1` while `0.2.2` and `0.3.0`
   carry the bare form — the fingerprint of a hand-packaged release. slaptain was exposed to
   the same failure from the opposite direction — images kept the `v`, the in-tree
   `appVersion` did not — which is what §2 resolves.

4. **Telling users `--version <version>` without saying which spelling.** The releases page
   shows `v0.2.0`; the chart wants `0.2.0`. A README that links to the former while asking for
   the latter is a coin flip, and losing it is a 404 rather than a warning. Write the mapping
   out: *"add `--version <version>` — without the leading `v`, e.g. `--version 0.2.0` for the
   `v0.2.0` release."*

5. **Packaging `--app-version $(CHART_VERSION)` when the chart uses `appVersion` as its image
   tag.** The two agree on every release, so the mistake is invisible exactly where anyone
   would look for it, and diverges only off-tag — where a locally packaged dev chart then
   defaults to an image tag (`0.0.0-<hash>`) that nothing ever publishes (`sha-<hash>`).
   Found in slaptain 2026-09-19 while homogenising the two projects, and present latently in
   the sibling for the same reason: its CI packages charts only on tags, so its own copy was
   never exercised in the case that distinguishes them. Both now package from `IMAGE_TAG`.

   The tell that `appVersion` is the *address* and not the *version*: something resolves it
   against a registry. If nothing did, `CHART_VERSION` would be the better answer.

The common shape of all five: **one variable was asked two different questions.** The fix is
never a cleverer regex; it is a second variable with a name that says which question it
answers.

---

## 5. Checklist for a new release surface

Before adding anything that embeds a version — a new chart, a new image, a manifest, a
download URL, a `--version` flag in docs:

- [ ] Does it derive from the git tag? Then strip the `v` unless it *is* a git ref.
- [ ] Is it a Helm `version:` field? Then it must be strict SemVer-2, so the `v` is not
      merely discouraged but invalid.
- [ ] Does anything default to it (an `appVersion` fallback, an env var, a docs example)?
      Check that the thing it resolves to actually exists in the registry — not that it looks
      plausible.
- [ ] Does a published artifact's spelling now disagree with an older one? Say so in the
      CHANGELOG rather than quietly re-tagging history.

---

## 6. How to verify, rather than assume

The registry is the authority on what was actually published. Anonymous, no credentials, so it
answers the question a *user* would get:

    # every tag of one image
    repo=chuck-chuck-chuck-net/slaptain/operator
    tok=$(curl -s "https://ghcr.io/token?scope=repository:$repo:pull" | jq -r .token)
    curl -s -H "Authorization: Bearer $tok" "https://ghcr.io/v2/$repo/tags/list" | jq .tags

    # a published chart's real metadata (version AND appVersion)
    helm show chart oci://ghcr.io/chuck-chuck-chuck-net/charts/slapd --version 0.2.0

The second is the one worth running after every release: it reads back what the pipeline
actually stamped, which is the field the four traps above all corrupt.

Whether a digest is the one CI published, and what it was built from, is a different question:
`docs/VERIFYING-IMAGES.md`.

---

## 7. A second version line: the slapd exporter

The slapd exporter (ADR-033 Surface 3) is its own Go module (`exporter/`), its own image
(`slapd-exporter`) and its own version line, released on its own schedule (ADR-033
decision 4, "Packaging"). Everything above applies to it unchanged, with a different tag
prefix:

| Surface | Main stream | Exporter stream |
|---|---|---|
| git tag | `v0.3.1` | `exporter/v0.1.0`: the form Go requires for a module in a subdirectory |
| image tag, on a version tag | `operator:0.3.1` | `slapd-exporter:0.1.0` |
| image tag, untagged commit | `sha-09ecf10`, `sha-09ecf10-dirty-<state8>` | the same, from the same commit |
| what HEAD is | `GIT_TAG`, from `scripts/image-tag.sh` | `EXPORTER_GIT_TAG`, from `scripts/image-tag.sh exporter` |
| how it is addressed | `IMAGE_TAG` | `EXPORTER_IMAGE_TAG` |

`make show-tag` prints both streams.

**Each stream matches only its own tags.** `git describe --tags --exact-match` with no
pattern returns *some* tag on HEAD, and on a commit carrying both `v9.9.9` and
`exporter/v9.9.9` it returned `exporter/v9.9.9`. The main stream would then have addressed
its images as `sha-exporter/v9.9.9`. So the main stream matches `v*` and the exporter
stream matches `exporter/v*`, and each resolves to its own tag whether or not the other
one is present.

**What a version number means for the exporter.** The metric families are the exporter's
API: the shipped rules and dashboards (`monitoring/`) query them by name and type. Renaming
or retyping a family, or changing a label's meaning, is a **major** version. Adding a family
is a minor. The flag defaults are the contract with the operator, which passes the sidecar no
command and no arguments: the `ldapi` socket in `/run/openldap`, SASL EXTERNAL and
`:9330/metrics`. Those defaults stay stable across versions, and changing one is a major
too. The first release is `0.0.1`, a lab trial; `0.0.2` is the same exporter rebuilt on a
current Go toolchain and dependencies, its families and flags unchanged. `0.1.0` follows once
it has run live at all, and `1.0.0` once the families have run on a live mesh.
While the version is `0.x`, the shipped rules and dashboards expect the `0.x` families.

**How the operator picks a version.** It does not use its own tag. It defaults the sidecar to
a compiled-in exporter release (`exporterDefaultVersion` in
`operator/internal/controller/exporter_sidecar.go`), with the repository derived from its own
like `slapd` and `slapd-init`. That constant moves only when the operator adopts a newer
exporter, and it must name a **released** exporter, because the image has to exist
(checklist above). An operator upgrade therefore leaves monitored pods alone unless that
constant moved. Moving it changes the pod template, so it ships only with a raise of the
data-plane epoch (ADR-059), which the pod-template goldens enforce. `spec.images.exporter`
overrides it. A local or e2e build of an unreleased
exporter has to be pinned there, since the default names a published release and not the
working tree (`tests/e2e.sh` does this).
