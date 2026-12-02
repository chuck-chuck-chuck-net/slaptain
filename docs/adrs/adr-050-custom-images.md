# ADR-050: Custom images are enabled, not supported

**Status:** Proposed
**Date:** 2026-11-22

Anyone may build their own slapd image and run slaptain on it.
We do not support it: a bug report must reproduce on an official image.
A Linux distribution handles custom kernels the same way.

## Context

The slapd and slapd-init images are a matched pair that implement a contract with the operator,
and most of it has no other record than the build that produces it:

- `bootstrap.sh` and the inputs it reads: environment, the database-dirs ConfigMap (ADR-013),
  the startup-config table it converges offline (ADR-034);
- the open-file launcher as the slapd `ENTRYPOINT` (ADR-048);
- `ldapwhoami` for the readiness and startup probes (ADR-030);
- `back_monitor` compiled in (ADR-033);
- the volume format detector and the format version it is built against (ADR-041);
- the revision token `+pure<N>` or `+slaptain<N>` that `slapd -VV` reports (ADR-040);
- `slapcat` and `slapadd` from the same build as slapd, for backup and restore jobs (ADR-014);
- the Debian paths, UID/GID 1024, ports 1024 and 1025.

The contract changes with operator releases.
The launcher, the format detector and the startup-config converger all landed within two months.

Some deployments need a slapd we do not ship:
their own patches, modules built from the same source tree, SASL plugins, another OpenLDAP release.
Our own variants already work this way.
`-debug`, `-asan` and the experimental 2.6.16 pair are built by the same Containerfiles
with different inputs (`BUILD_VARIANT`, `OPENLDAP_VERSION`, `SLAPTAIN_PATCH_LIST`).

One derived image was built outside this build system.
It took `bootstrap.sh` from a 0.5.0 init image and started its own slapd directly.
One release later it lacked the ADR-048 launcher, and nothing reported that.

slaptain gets hardened by being used, so we want custom images to be possible.
We cannot test what we did not build, so we cannot support them.

## Decisions

1. **Who may run a custom image?** Anyone.
   We do not triage, support or maintain one.
   A bug report must reproduce on an official image first.
   - Discarded:
     - Refusing non-official images.
       The operator cannot tell reliably, and it would turn away the users who harden slaptain.
     - Supporting them. We cannot test what we did not build.
2. **What is a custom image?** One built by our build system, with only its inputs replaced.
   - The inputs are:
     - the OpenLDAP source: an upstream release plus Debian packaging, built with Debian tooling;
     - a patch series, with or without ours;
     - extra modules, built in the same source tree;
     - extra runtime files, such as SASL plugins.
   - Everything else comes from our Containerfiles unmodified:
     the base images, `bootstrap.sh`, the launcher, the probe client, every build gate,
     and both images of the pair built from one package build.
   - The image therefore meets the contract by construction.
     A build against a newer slaptain release meets the newer contract.
   - Discarded:
     - A written contract that images must implement.
       It goes stale with the first release that changes it.
     - An image that copies `bootstrap.sh` into another base.
       That forks the contract.
     - Packages built elsewhere, installed into our image.
       They skip the gates, and `slapcat` and `slapadd` may not match slapd.
3. **Which flavour is a custom image?** Its patch series decides it.
   With our patches it is a slaptain-flavoured build, without them a vanilla one.
   The operator decides what a build can do by observed behaviour (ADR-040 decision 6),
   so it has no separate code path for custom images.
4. **How does a custom image identify itself?** By its revision token, derived from the build inputs.
   - A build with any input beyond ours wears `+custom<N>`,
     and the version gate refuses `+pure` or `+slaptain` on it.
   - An OCI label lists the custom inputs, computed from them,
     in the same way as `net.chuck-chuck-chuck.slaptain.local-patches` (ADR-040 decision 3).
   - The token states provenance. It is not a security control,
     because anyone can fake a version string, but no build gets it wrong by accident.
5. **Who sees it?** The operator reports a custom data plane in the SlapdCluster status.
   `slctl inspect` and `slctl debug-dump` print it first.
   It works like a kernel taint flag: whoever reads a bug report can see the image is custom
   without asking the reporter.
6. **How does a cluster select a custom image?** By an explicit repository and tag for both images.
   An explicit tag already overrides the selector (ADR-040).
   `select.{storageFormat,flavour}` chooses official images only.
7. **Which support tier is it?** Neither.
   ADR-039's tiers describe what we ship, and both are ours to test or label.
   A custom image is a third state, enabled and not supported.
8. **Where do custom builds live?** In the repository of whoever builds them,
   against a pinned slaptain release.
   This repository carries none of them, and our CI neither builds, publishes nor tests them.
9. **What may an image carry?** Code, never configuration.
   Schemas go through `SlapdSchema`.
   The operator loads modules.
   Global options are typed fields (ADR-024).
   An image that supplies `cn=config` content becomes a second writer to state the operator owns.

## Consequences

- Bug triage gets a rule that needs no judgement: reproduce on an official image first.
- A custom image is as current as the slaptain release it was built against.
  It picks up contract changes only when rebuilt.
- The build inputs become an interface others rely on.
  We still change it when we need to, and we note the change in `CHANGELOG.md`.
- Work this creates:
  - the input interface for builds in other repositories;
  - the `+custom<N>` derivation and its gate;
  - the operator's report and slctl's display of it;
  - a build guide (`docs/CUSTOM-IMAGES.md`);
  - a support statement, and an issue template that asks which image is running.

## Open

- **The build interface.** A bake target whose inputs are overridable build contexts,
  or a documented input directory at a pinned release.
- **How the operator reads the token.** Candidates:
  - The init container writes its `slapd -VV` to its termination message,
    and the operator reads it from pod status.
    No new RBAC, no LDAP read, no PVC mount. Not verified.
  - The exporter publishes a build-info metric.
    That covers clusters with monitoring enabled only, and the operator does not see it.
  - The operator reads `monitoredInfo` from `cn=Monitor`.
    That changes ADR-033's constant monitor ACL.
- **Storage format.** ADR-041 derives the format from a test database at build time,
  so a custom build that runs our gate knows its format.
  How a custom image declares it to the operator, which has no selector to read it from, is open.
- **Other packaging bases.** The 2.6.16 pair uses Debian sid's packaging, not our fork,
  so the Containerfiles can take more than one packaging base.
  Which bases a custom build may use is open.

## Related

- ADR-014: backup and restore jobs, which need `slapcat` and `slapadd` from the same build as slapd.
- ADR-021: the vendored Debian packaging fork.
- ADR-024: typed tunables, the route for global options.
- ADR-030, ADR-033, ADR-034, ADR-041, ADR-048: parts of the image contract.
- ADR-039: the two support tiers, which a custom image falls outside.
- ADR-040: image identity, the revision token, the selector, observed capability.
- ADR-047: the build graph (`docker-bake.hcl`) that custom builds would use.
