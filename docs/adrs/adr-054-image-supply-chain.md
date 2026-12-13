# ADR-054: Published images carry an SBOM, provenance and a signature, and the SBOM sees OpenLDAP

**Status:** Accepted 2026-12-13 (was Proposed): shipped in v0.7.0; the published v0.7.0 operator image verifies with `cosign verify` against the publishing workflow's identity.
**Date:** 2026-12-07

## Decision as it stands (2026-12-13)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **The slapd runtime image carries a dpkg record for every package it takes files from**,
  in `/var/lib/dpkg/status.d/<package>` as distroless does. Unowned files other than the
  open-file launcher (ADR-048) fail the build.
- **The base's libraries stay the base's:** a library whose path exists in the distroless base
  is not copied, so base security updates reach the image. A staged file owned by a base
  package fails the build, and `sbom/loader-gate.sh` resolves every program and module with
  the image's own loader under `chroot`.
- **A build gate scans the slapd image and requires `slapd` at the version just built**, in
  the bake graph so a cached layer cannot skip it.
- **CI-published images carry an SBOM and SLSA provenance** (`type=sbom`,
  `type=provenance,mode=max`), as flags on the publish workflows only; local builds and lab
  imports keep the single manifest.
- **Every pushed index digest is signed keylessly with cosign** in all three publish
  workflows, branch images included, by digest, never by tag. Signatures are cosign 3 bundles.
- **The package identity is a contract:** Debian's names, version `<upstream>-0+<pure|slaptain><N>`
  (ADR-040); scanners therefore apply Debian's advisories for `openldap`. Changing it is an
  `UPGRADING.md` entry.
- **`docs/VERIFYING-IMAGES.md` says how to check a pulled image**: `cosign verify`, the
  attestations via `docker buildx imagetools inspect` or `skopeo`, pinning by digest.
- **Rejected:** buildx SBOM alone; a builder-stage SBOM; dpkg in the runtime image; long-lived
  keys; `mode=min`; distribution binary packages as the source; builds in another CI or
  registry (ADR-050); renaming the packages or a custom SBOM generator.
- **Status:** Accepted 2026-12-13 (was Proposed): shipped in v0.7.0; the published v0.7.0 operator image verifies with `cosign verify` against the publishing workflow's identity.
- **Open:** Helm charts are not signed; workstation-built lab images stay unsigned.
- **Related:** ADR-039, ADR-040, ADR-046, ADR-047, ADR-048, ADR-050.

## Context

slaptain's images are built by this repository's CI (`docker-bake.hcl`, ADR-047) and pushed to
its registry by `publish.yml` (release tags), `publish-main.yml` (`main`) and `publish-dev.yml`
(labelled pull requests, ADR-046). What goes into them is already pinned at the source:

- every base image by digest (`debian:trixie-slim`, `gcr.io/distroless/base-debian13`,
  `distroless/static-debian13`, the Go builder);
- the upstream OpenLDAP release tarball by sha256, verified before anything is built;
- the Debian packaging, vendored (`images/openldap-deb/`), built with `dpkg-buildpackage` over
  that tarball — the method Debian itself uses — and the resulting `.deb`s are what the images
  carry.

What a deployment cannot do today is check any of that from the image it pulled. The images are
not signed, carry no SBOM, and carry no provenance: `attest = ["type=provenance,disabled=true"]`
in `docker-bake.hcl`, set in b21f128 to keep every published image a single manifest.

Keyless signatures through the CI's OIDC identity, plus SBOM and SLSA provenance attestations, are
how open-source projects publishing from GitHub Actions to an OCI registry answer that question.
It costs a project like this one a few lines of workflow.

### Measured: an SBOM of the slapd image would not list OpenLDAP

Scanned with syft 1.18.1 against the v0.6.0 release images (2026-12-07):

| image | what the scan lists |
|---|---|
| `slapd-init` | `slapd`, `libldap2`, `libldap-common`, `ldap-utils` at `2.7.2-0+pure1`, `libsasl2-2`, `libsasl2-modules-db`, and the Debian base |
| `operator` | 115 Go modules from the binary's build info, 6 base packages |
| `slapd` | the distroless base only: `base-files`, `ca-certificates`, `libc6`, `libssl3t64`, `zlib1g`, `tzdata`, … — **no OpenLDAP, no libsasl2, none of the libraries slaptain adds** |

The runtime stage assembles a staging root with `cp` from a stage where the `.deb`s are
installed, and copies that root into distroless (`images/openldap/Containerfile`, `slapd-build`
→ `runtime-base`). Files arrive; the dpkg records that say which package they came from do not.
A scanner reads those records, so for the one image whose contents matter most it reports
nothing — and an empty answer from a vulnerability scan reads exactly like a clean one.
Switching on buildx's SBOM as things stand would publish that empty answer, signed.

## Options considered

| Option | Why not |
|---|---|
| Turn on buildx `type=sbom` and stop | Publishes the measurement above: an SBOM without OpenLDAP. |
| Generate the SBOM from the build stage and attach it | Describes the builder, compilers included, not the image that runs. |
| Install the `.deb`s with dpkg in the runtime image | distroless has no dpkg; adding it gives up the base for a bookkeeping problem. |
| Write the dpkg records the scanner reads (chosen) | distroless records its own packages this way: one `/var/lib/dpkg/status.d/<package>` per package. |
| Signing with a long-lived key | A key to store, rotate and lose. Keyless signing binds the signature to the workflow identity and the commit, with nothing to keep secret. |
| Provenance `mode=min` | Records less of the build (no build arguments, no materials). The repository and its build arguments are public, so `max` costs nothing. |
| Distribution binary packages of slapd as the image's source | No distribution ships OpenLDAP 2.7. Debian's 2.6 binary is already an image (`-ol26`, ADR-040's second-tier line). Building from distribution packaging over the upstream tarball is what is done instead. |
| Builds in another CI or pushes to another registry | A deployment that wants its own build or mirror makes one; rebuilding follows ADR-050, which keeps the build system and every gate. The project's images come from the project's CI. |

## Decision

1. **The slapd runtime image carries a dpkg record for every package it takes files from.**
   The staging step resolves each staged file to its package (`dpkg -S`) and writes that
   package's record (`dpkg-query -s`) to `/var/lib/dpkg/status.d/<package>`, as distroless does.
   Files that belong to no package are slaptain's own (the open-file launcher, ADR-048) and are
   listed by name; any other unowned file fails the build.
   **The staging step leaves the base's libraries to the base** (amended 2026-12-07): a library
   whose resolved path exists in the distroless base is not copied, so the image runs the
   base's libc6, libssl3t64, zlib1g and libzstd1. Copied, they overwrote the base's, and a
   distroless security update never reached the image — measured on the first distroless bump
   after this ADR, whose zlib1g `+deb13u1` would have shipped as the build stage's `+b1`; and
   the two pinned bases are never at the same Debian revisions for long (on the same day,
   current trixie-slim carried libssl3t64 3.5.9 and current distroless 3.5.10). Both directions
   are enforced: a staged file owned by a package the base records fails the build, and a
   loader check in the gate stage (`sbom/loader-gate.sh`) resolves every program and module
   inside the runtime filesystem with the image's own loader, under `chroot`. slapd, linked in
   the build stage, then runs against another Debian stable revision of the same upstream
   library and soname; a TLS bind against a base one revision newer than the build stage
   (libssl 3.5.10 against 3.5.9) was measured working.
2. **A build gate scans the slapd image and requires `slapd` at the version just built.** The
   gate is red against today's image (the measurement above) before it is green. It runs in the
   bake graph, so a cached layer cannot skip it unnoticed (CLAUDE.md: "Verify the checker").
3. **Images published from CI carry an SBOM and SLSA provenance** (`type=sbom`,
   `type=provenance,mode=max`). Set as flags on the publish workflows' `docker buildx bake`
   only: local builds and the lab import paths (`skopeo copy docker-archive:`,
   `ctr images import`) keep the single-manifest shape b21f128 chose, which they are the only
   users of.
4. **Every pushed digest is signed keylessly with cosign** in all three publish workflows, using
   the workflow's OIDC token (`id-token: write`). Signed by digest, never by tag. Branch images
   (ADR-046) are signed too: the cost is the same, and a branch image someone deploys should be
   checkable for the same reason.
5. **The documentation says how to check a pulled image** (`docs/VERIFYING-IMAGES.md`):
   `cosign verify` with the certificate identity of the publishing workflow and GitHub's OIDC
   issuer, `docker buildx imagetools inspect` (or `skopeo`, without docker) for the SBOM and
   provenance, and pinning by digest. `cosign download attestation` is not a route: the SBOM
   and provenance are BuildKit attestations stored in the image index, not cosign attestations,
   and the command returns cosign's own signature bundle (measured against the first signed
   branch images).

## Consequences

- Published images become an OCI image index with attestation manifests beside the image.
  Kubernetes runtimes and registries handle it; a tool that expected a single manifest from a
  pulled slaptain image would see the change.
- **The OpenLDAP packages' identity in the SBOM is a published contract** (amended
  2026-12-07). The names stay Debian's (`slapd`, `libldap2`, `ldap-utils`, …) and the version
  scheme is `<upstream>-0+<pure|slaptain><N>` (ADR-040): the upstream release, a Debian revision
  starting at `0`, which by convention marks a build not made by Debian, and the flavour token.
  Scanner suppressions and VEX statements key on it, so changing the token or the names breaks
  them; such a change is an `UPGRADING.md` entry. The package URL syft derives says
  `pkg:deb/debian/slapd@…?distro=debian-13…`, because the namespace comes from the image's
  `/etc/os-release`, and a scanner therefore applies **Debian's** advisories for source
  `openldap` to our build. Measured with grype 0.86.1 on the first published slapd SBOM: 5
  findings on each of `slapd`, `libldap2` and `ldap-utils`, all rated Negligible — Debian's
  ratings for the 2.6 it ships. Fixed CVEs drop out, since `2.7.2` sorts above Debian's fixed
  2.6 versions; a CVE affecting 2.7 but not Debian's 2.6 is not reported at all, because
  Debian does not track a version it does not ship. The documentation says so
  (`docs/VERIFYING-IMAGES.md`). Rejected: renaming the packages, which leaves a scanner nothing
  to match (syft's CPE for them is the generic `slapd:slapd`, NVD's is `openldap:openldap`) —
  an empty result that reads as clean; and rewriting the SBOM's identity with a custom
  generator, which is new machinery for a modest gain. If Debian ever ships `2.7.2+dfsg-1`, our
  `2.7.2-0+…` sorts below it, so fixes Debian makes there show as open for us — the
  conservative direction.
- The launcher appears in no SBOM package. It is one C file in this repository, and the
  provenance records the commit it was built from.
- A signature says which workflow, at which commit, built the image. It does not say the image
  is correct; the e2e suite and ADR-039's tiers do.
- **The index digest is what is signed**, the digest a registry reports for the tag. A runtime
  that reports the platform manifest's digest (`podman image inspect`) names a digest with no
  signature of its own; verify the index digest.
- Signatures are cosign 3 bundles; cosign 2 finds them only with `--new-bundle-format`.
- Helm charts are not signed by this decision; it covers the images `docker buildx bake` pushes.
- Signing reaches only what CI publishes. Images built on a workstation and pushed to a lab
  registry stay unsigned, as they are not releases.

## Related

- ADR-040 — image names and the `+pure`/`+slaptain` revision token
- ADR-046 — branch images
- ADR-047 — CI builds with bake
- ADR-048 — the open-file launcher
- ADR-050 — custom images are enabled, not supported (unmerged)
