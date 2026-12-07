# Verifying an image

From the first release that includes ADR-054, every image CI publishes carries three things
beside its contents:

- a **signature**, made keylessly with cosign by the workflow that pushed the image, over the
  image's digest;
- an **SBOM** (SPDX), listing the packages the image is built from at the versions built;
- **SLSA provenance**, recording the repository, the commit, the workflow and the build
  arguments.

A tag names an OCI image index. The index holds the `linux/amd64` image and an attestation
manifest, and the attestation manifest holds the SBOM and the provenance. The signature is on
the **index digest**. So the order is: resolve the tag to a digest, verify the signature on
that digest, then read the SBOM and the provenance through the same digest. The index lists
the attestation manifest by digest, and that manifest lists each document by digest, so
whatever you read through a verified digest is covered by the signature.

All of this applies to the images: `operator`, `slapd`, `slapd-init`, `slapd-exporter` and
`slapd-toolkit`, every flavour. An image built on a workstation carries none of it.

The examples use a release coordinate. The outputs were taken from a branch build, so they
show `dev/` in the repository and the `publish-dev.yml` identity; a release prints its own
repository, digest and identity in the same places.

```bash
img=ghcr.io/chuck-chuck-chuck-net/slaptain/slapd
ver=<version>      # the release, without the leading v (docs/VERSIONING.md)
```

## 1. Resolve the tag to a digest

```bash
digest=$(skopeo inspect --format '{{.Digest}}' docker://${img}:${ver})
```

Or read the `Digest:` line of `docker buildx imagetools inspect ${img}:${ver}`:

```
Name:      ghcr.io/chuck-chuck-chuck-net/dev/slaptain/slapd:feat-image-supply-chain
MediaType: application/vnd.oci.image.index.v1+json
Digest:    sha256:28a86a51e89a6f69cd9b4e58862b912fa686e8d3021affcca8f7e33b3cc14d74

Manifests:
  Name:        ghcr.io/chuck-chuck-chuck-net/dev/slaptain/slapd:feat-image-supply-chain@sha256:1f7727dad88f5afd2717a0fdc093db4845bd711f93cbfff0295d3dfc1a5bff4a
  MediaType:   application/vnd.oci.image.manifest.v1+json
  Platform:    linux/amd64

  Name:        ghcr.io/chuck-chuck-chuck-net/dev/slaptain/slapd:feat-image-supply-chain@sha256:ec509d820c10b4341ce1e1bec149d8362ecda0c9a585c2cb43c9d4095c96b2ff
  MediaType:   application/vnd.oci.image.manifest.v1+json
  Platform:    unknown/unknown
  Annotations:
    vnd.docker.reference.digest: sha256:1f7727dad88f5afd2717a0fdc093db4845bd711f93cbfff0295d3dfc1a5bff4a
    vnd.docker.reference.type:   attestation-manifest
```

The digest to verify is the index's, the top one. The `linux/amd64` manifest below it carries no
signature of its own, and a local image store may report that one: `podman image inspect
--format '{{.Digest}}'` on a pulled image prints the platform manifest's digest (its
`RepoDigests` list both).

## 2. Verify the signature

cosign 3 or later. The signatures are stored as sigstore bundles, which cosign 2 finds only
with `--new-bundle-format`.

```bash
cosign verify ${img}@${digest} \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/chuck-chuck-chuck-net/slaptain/.github/workflows/publish.yml@refs/tags/v${ver}
```

```
Verification for ghcr.io/chuck-chuck-chuck-net/dev/slaptain/slapd@sha256:28a86a51e89a6f69cd9b4e58862b912fa686e8d3021affcca8f7e33b3cc14d74 --
The following checks were performed on each of these signatures:
  - The cosign claims were validated
  - Existence of the claims in the transparency log was verified offline
  - The code-signing certificate was verified using trusted certificate authority certificates

[{"critical":{"identity":{"docker-reference":"ghcr.io/chuck-chuck-chuck-net/dev/slaptain/slapd@sha256:28a86a51e89a6f69cd9b4e58862b912fa686e8d3021affcca8f7e33b3cc14d74"},"image":{"docker-manifest-digest":"sha256:28a86a51e89a6f69cd9b4e58862b912fa686e8d3021affcca8f7e33b3cc14d74"},"type":"https://sigstore.dev/cosign/sign/v1"},"optional":{}}]
```

The identity is the workflow file and the git ref it ran for:

| images | `--certificate-identity` |
|---|---|
| a release, `<version>` | `https://github.com/chuck-chuck-chuck-net/slaptain/.github/workflows/publish.yml@refs/tags/v<version>` |
| `main`, `sha-<hash>` | `https://github.com/chuck-chuck-chuck-net/slaptain/.github/workflows/publish-main.yml@refs/heads/main` |
| a pull request's branch images (ADR-046) | `https://github.com/chuck-chuck-chuck-net/slaptain/.github/workflows/publish-dev.yml@refs/pull/<number>/merge` |

`--certificate-identity-regexp` takes a pattern instead, e.g.
`'^https://github\.com/chuck-chuck-chuck-net/slaptain/\.github/workflows/publish\.yml@refs/tags/v'`
for any release. Pin the exact identity when you know the version: the pattern accepts every
release.

A mismatch names both sides; here the branch build, checked against a release identity:

```
Error: no matching attestations: failed to verify certificate identity: no matching CertificateIdentity found, last error: expected SAN value "https://github.com/chuck-chuck-chuck-net/slaptain/.github/workflows/publish.yml@refs/tags/v0.7.0", got "https://github.com/chuck-chuck-chuck-net/slaptain/.github/workflows/publish-dev.yml@refs/pull/69/merge"
```

An image with no signature, or a platform manifest's digest, gives
`Error: no signatures found`.

A signature says which workflow, for which ref, built the image. It does not say the image is
correct; the e2e suite and the support tiers (ADR-039) are about that.

## 3. Read the SBOM

With buildx:

```bash
docker buildx imagetools inspect ${img}@${digest} --format '{{json .SBOM}}' \
  | jq -r '.SPDX.packages[] | select(.versionInfo) | "\(.name) \(.versionInfo)"' | sort
```

```
base-files 13.8+deb13u7
ca-certificates 20250419+deb13u1
ldap-utils 2.7.2-0+pure1
libargon2-1 0~20190702+dfsg-4+b2
libc6 2.41-12+deb13u4
libcrypt1 1:4.4.38-1
libgcc-s1 14.2.0-19
libldap2 2.7.2-0+pure1
libltdl7 2.5.4-4
libsasl2-2 2.1.28+dfsg1-9
libsasl2-modules-db 2.1.28+dfsg1-9
libssl3t64 3.5.7-1~deb13u3
libwrap0 7.6.q-36
libzstd1 1.5.7+dfsg-1
media-types 13.0.0
netbase 6.5
slapd 2.7.2-0+pure1
tzdata 2026f-0+deb13u1
tzdata-legacy 2026f-0+deb13u1
zlib1g 1:1.3.dfsg+really1.3.1-1+b1
```

`select(.versionInfo)` keeps the packages and drops the document's root entry. The OpenLDAP
packages carry slaptain's own revision, `+pure<N>` or `+slaptain<N>` (ADR-040), which is what
`slapd -VV` prints in a pod. The `-ol26` image lists Debian's `2.6.10+dfsg-1`. The `operator`
and `slapd-exporter` SBOMs list Go modules and the base image's Debian packages; the
`slapd-toolkit` SBOM lists Debian and Python packages.

The slapd runtime image is distroless and its packages are copied in rather than installed, so
it carries a dpkg record (`/var/lib/dpkg/status.d/<package>`) for every package it takes files
from, and a build gate requires a scan to find `slapd` at the version just built
(`images/openldap/sbom/`). A scanner run against the image itself reads the same packages.

### What a vulnerability scanner tells you about slapd

The OpenLDAP packages keep Debian's names, and their package URL says Debian 13, because the
image's base is Debian 13:

```
pkg:deb/debian/slapd@2.7.2-0%2Bpure1?arch=amd64&distro=debian-13.7&upstream=openldap
```

A scanner such as grype therefore matches them against **Debian's** security tracker for
source `openldap`. Debian ships 2.6, so read the result accordingly:

- A CVE Debian fixed in 2.6 does not appear: `2.7.2` sorts above Debian's fixed versions.
- A CVE Debian leaves open in every version appears, with Debian's rating, whether or not it
  affects 2.7. On the first published SBOM, grype 0.86.1 reported five such CVEs on each of
  `slapd`, `libldap2` and `ldap-utils`, all Negligible.
- A CVE that affects 2.7 and not Debian's 2.6 does not appear at all. For those, follow
  upstream: the OpenLDAP release notes (`CHANGES`) and its issue tracker.

The version scheme `<upstream>-0+<pure|slaptain><N>` is stable, so suppressions and VEX
statements can key on it: the upstream release, a Debian revision starting at `0` (built by
slaptain, not by Debian), and the flavour.

Without buildx, copy the attestation manifest with skopeo; `dir:` names each document by its
digest:

```bash
att=$(skopeo inspect --raw docker://${img}@${digest} \
  | jq -r '.manifests[] | select(.annotations["vnd.docker.reference.type"] == "attestation-manifest") | .digest')
skopeo copy docker://${img}@${att} dir:attestations
jq -r '.layers[] | "\(.digest)  \(.annotations["in-toto.io/predicate-type"])"' attestations/manifest.json
```

```
sha256:6bd072b170cee01f2e4a47b4621b1fea49cc6d811fda91242c950096e3e1254c  https://spdx.dev/Document
sha256:3cf33ba07888195630a845373f88d3377220cd25d088e84343bbac5c8b77f2e2  https://slsa.dev/provenance/v1
```

Each file is an in-toto statement; the document is its `.predicate`:

```bash
jq -r '.predicate.packages[] | select(.versionInfo) | "\(.name) \(.versionInfo)"' \
  attestations/6bd072b170cee01f2e4a47b4621b1fea49cc6d811fda91242c950096e3e1254c
```

The packages are the same list as above.

The SBOM and the provenance are buildx attestations, held in the index. `cosign download
attestation` does not return them: it returns cosign's own bundles, which here is the signature.

## 4. Read the provenance

```bash
docker buildx imagetools inspect ${img}@${digest} --format '{{json .Provenance}}' \
  | jq '{source:   .SLSA.runDetails.metadata.buildkit_metadata.vcs.source,
         revision: .SLSA.runDetails.metadata.buildkit_metadata.vcs.revision,
         workflow: .SLSA.buildDefinition.internalParameters.github_workflow_ref,
         args:     .SLSA.buildDefinition.externalParameters.request.args}'
```

```
{
  "source": "https://github.com/chuck-chuck-chuck-net/slaptain",
  "revision": "aa5cf5e15587ca757f25ec2f2db5fa4d3f5e5fd5",
  "workflow": "chuck-chuck-chuck-net/slaptain/.github/workflows/publish-dev.yml@refs/pull/69/merge",
  "args": {
    "build-arg:OPENLDAP_OL26_VERSION": "2.6.10+dfsg-1",
    "build-arg:OPENLDAP_SOURCE": "fork",
    "build-arg:RUN_UPSTREAM_TESTS": "0",
    "build-arg:SLAPTAIN_PATCHES": "0",
    "local-sessionid:context": "xru3qkpfhqnn1nid9fyndw7l8",
    "local-sessionid:dockerfile": "xru3qkpfhqnn1nid9fyndw7l8",
    "target": "slapd"
  }
}
```

`revision` is the commit the image was built from; `SLAPTAIN_PATCHES` is the flavour
(`0` pure, `1` patched). The same statement is the `https://slsa.dev/provenance/v1` file of
the skopeo route, with the fields under `.predicate` instead of `.SLSA`:

```bash
jq '.predicate.runDetails.metadata.buildkit_metadata.vcs | {source, revision}' \
  attestations/3cf33ba07888195630a845373f88d3377220cd25d088e84343bbac5c8b77f2e2
```

## 5. Pin by digest

A tag can be pointed at another index; a digest cannot. Pull by the digest you verified:

```bash
podman pull ${img}@${digest}      # docker pull takes the same reference
```

The charts and `SlapdCluster.spec.images` address images by repository and tag. The operator
derives the repositories of `slapd`, `slapd-init` and `slapd-exporter` from its own image, and
the tag of `slapd` and `slapd-init` from its own tag. Give the operator chart's `image.tag` a
tag, not a digest: the chart passes it on unchanged as that default, so a digest there would be
applied to the data-plane images too. To run exactly the bytes you verified, copy each verified
digest into a registry you control, under one path and at the tag it has on `ghcr.io`, and point
the operator chart's `image.repository` there:

```bash
skopeo copy --all docker://${img}@${digest} docker://registry.example/slaptain/slapd:${ver}
```

`--all` copies the whole index, attestations included, and the copy keeps the digest. Verify
against `ghcr.io` by that digest.
