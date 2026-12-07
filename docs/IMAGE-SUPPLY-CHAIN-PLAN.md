# ADR-054 implementation plan: SBOM, provenance and signatures

Design: `docs/adrs/adr-054-image-supply-chain.md`. This plan orders the work; the ADR decides it.

## Shape, and the simpler alternative it was costed against

Two independent pieces. In the image: dpkg records for the files the slapd runtime image
copies in, and a gate that proves a scanner sees them. In CI: two attestation flags on the
publish builds and one signing step after the push. No operator code, no CRD, no chart
change, no persistent state.

The simpler alternative is the CI half alone (switch on buildx's SBOM, sign). ADR-054's
measurement rules it out: it would publish an SBOM of the slapd image without OpenLDAP.
So the image half is the price of the SBOM being true, and it is kept to the staging step
that already exists.

## Milestones

| | Milestone | Owns | Depends on |
|---|---|---|---|
| S1 | dpkg records in the slapd runtime image, and the scan gate | `images/openldap/Containerfile` (the staging step, `runtime-base`, a new gate stage), `docker-bake.hcl` only if the gate needs a target | — |
| S2 | Attestations and signatures in the publish workflows | `.github/workflows/publish.yml`, `publish-main.yml`, `publish-dev.yml` | — (may run beside S1) |
| S3 | How to check a pulled image | user docs (where the images are documented), `docs/VERSIONING.md` if digests belong there, `CHANGELOG.md`, `CLAUDE.md` | S1, S2, and a first real CI publish |

### S1 — dpkg records, and the scan gate

- In the staging step, resolve each staged file to its package (`dpkg -S`), write each
  package's record (`dpkg-query -s`) to `/staging/var/lib/dpkg/status.d/<package>`, as
  distroless does. Files owned by no package other than the named slaptain ones (the
  launcher, ADR-048) fail the build.
- A gate scans the assembled runtime filesystem with syft (pinned by digest) and requires
  `slapd` at the version just built, plus the libraries the staging step takes. It follows the
  shape of the Containerfile's existing gates (version gate, logpurge gate): symmetric across
  flavours, and wired so the image cannot be produced without the gate having run.
- **Red first:** the gate is red against today's staging root (no records), for the
  missing-`slapd` reason, before the records make it green. The second route is the external
  scan used in ADR-054's measurement, run against the built image: the two must agree.
- Debug and ASan variants (`BUILD_VARIANT`) get the same records; the gate runs for them too
  or states why not.
- Built locally with podman (`podman build --target …`); the workstation has no docker.

### S2 — attestations and signatures

- `--sbom=true --provenance=mode=max` (or the bake `--set` equivalent) on the `docker buildx
  bake --push` of all three publish workflows. `docker-bake.hcl`'s `_common` keeps
  provenance disabled, so local builds keep the single manifest.
- After the push: collect every pushed digest (bake `--metadata-file`) and `cosign sign` each
  by digest, keyless, with `id-token: write` on the job. Pinned action/cosign versions.
- Validation available locally: workflow lint (the repository's `lint-workflows.yml` tool) and
  a dry reading of the metadata-file shape. The real proof is a CI run — see "Open decision".

### S3 — how to check a pulled image

- `cosign verify` with the workflow's certificate identity and GitHub's OIDC issuer, the SBOM
  and provenance via `docker buildx imagetools inspect` / `cosign download attestation`, and
  pinning by digest. Every command in the docs is one that was run against a real published
  image, with its output.

## How S2 is proven

A workflow change is proven only by a CI run. S2 is proven through a pull request labelled
`dev images` (ADR-046): its push runs `publish-dev.yml`, which publishes branch images under
`dev/`. The run must show the attestations on the pushed index and a signature that
`cosign verify` accepts for each digest. `publish.yml` and `publish-main.yml` share the steps,
so their first runs after the merge are read the same way. S3 is written from that run's images.

## Checkpoints

At each milestone boundary the orchestrator records lines added versus replaced, new state
(expected: none), new failure modes (expected: a build that fails on an unowned staged file,
by design), and whether the shape still earns it.
