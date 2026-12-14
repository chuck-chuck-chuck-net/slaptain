# ADR-059: Operator upgrades do not restart slapd; a release that must says so with a data-plane epoch

**Status:** Proposed
**Date:** 2026-12-14

## Decision as it stands (2026-12-14)

The decision after every amendment below; the sections that follow give the
reasons and the history.

- **An operator upgrade restarts no slapd pod.** With `spec.images` unset, the
  operator resolves its default images when it creates a cluster's first
  StatefulSet, and from then on keeps the images that StatefulSet runs. Later
  StatefulSets (a read-only fleet) and every Job that mounts the cluster's
  volumes (database directories, backup, restore) take the cluster's images,
  never the operator's current default.
- **A release that needs new slapd or slapd-init images, or a different pod
  template, raises the data-plane epoch**: an integer in the operator, written
  as an annotation on each StatefulSet whenever the operator writes its
  template. A StatefulSet whose annotation is below the operator's epoch is
  rolled once to the operator's defaults and current template; one at the
  current epoch is left alone. The raise is a reviewed change with a
  `docs/UPGRADING.md` entry saying why the release restarts every pod.
- **Every release that does not raise the epoch renders byte-identical pod
  templates**, guarded by a golden-template unit test that fails on any change
  to the rendered template unless the epoch changed with it.
- **`spec.images` set by the user is never changed by the operator**, epoch or
  not. Image upgrades there are the user's edit, as today.
- **No compatibility window for older images.** A release whose operator needs
  newer images raises the epoch; it does not carry code for the images it
  replaces. This is pre-1.0 policy (ADR-035 R2) and is revisited when leaving
  alpha.
- **The first raise is ADR-058** (epoch 0 to 1): its enforcement lives in the
  slapd-init image, so that release restarts every defaulted cluster once,
  which is what every operator upgrade did before this ADR.
- **Rejected:** requiring `spec.images`; writing resolved images into `spec`
  (fights GitOps); comparing image tags to decide (`sha-<hash>` tags have no
  order, and "this release must restart" is a decision, not a derivation); a
  compatibility window now.
- **Status:** Proposed. Nothing built.
- **Open:** whether to report, on a cluster with `spec.images` set, that the
  operator's epoch has moved past what it knows the images to be; nothing
  records that relation today, so nothing is reported.
- **Related:** ADR-013, ADR-035 (amended below by this ADR's R3 rule), ADR-040,
  ADR-041, ADR-058, docs/issues/045, docs/issues/065, docs/issues/110.

## Context

With `spec.images` unset, the documented default, both data-plane images
resolve from the operator: `defaultDataPlaneRepo(r.OperatorImage, …)` for the
repository and `r.DefaultImageTag` (`OPERATOR_IMAGE_TAG`, the chart's
`appVersion`) for the tag, in the StatefulSets (`slapdcluster_controller.go`)
and in the Jobs (`dirjob.go`, `slapdcluster_restore.go`,
`slapdbackup_controller.go`). So `helm upgrade` of the operator rewrites the
image of every pod template of every cluster it manages and the StatefulSet
controller rolls all of them (docs/issues/065).

slapd is restarted only for a reason. A restart costs replication catch-up
(ADR-016: peer stanzas name pod IPs), it is when a rebuilt pod's refill and the
authorship gate run (ADR-036), and OpenLDAP 2.7.2 has known ways to fail at
start. ADR-013 already forbids pod-template changes as a side effect of another
resource's life; an operator upgrade is the same kind of side effect, and
ADR-035 R3 carved it out ("an operator upgrade may change the pod template
once"). This ADR closes that carve-out except where a release declares it.

Operator upgrades rarely need new data-plane images: most changes are to how
the operator converges `cn=config`, which reaches running pods over the network
(ADR-002). Some do: ADR-058's enforcement is a step in the init container.

## Options considered

1. **Require `spec.images`.** Explicit, but every user carries version
   bookkeeping, and the documented shape changes. Rejected.
2. **Write the resolved images into `spec` at first reconcile.** Visible in the
   object, but a controller rewriting user spec produces drift in every GitOps
   tool that applies the cluster. Rejected.
3. **The StatefulSet is the record (chosen).** The images a cluster runs are in
   its StatefulSet already; keeping them needs no new field. What needs
   deciding is only when a release may replace them, which is the epoch.
4. **Compare image tags.** Release tags order; `sha-<hash>` dev and branch tags
   do not, and a newer tag does not mean the release needs it. Rejected.
5. **Keep rolling and document it.** The minimum fix #65 named. Rejected: it
   documents a restart that has no reason.

## Decision

1. **Resolution.** For a cluster with `spec.images` unset:
   - no StatefulSet yet: the operator's defaults (ADR-040's resolver, unchanged);
   - a StatefulSet exists at the operator's epoch: the images in its pod
     template, `slapd` and `slapd-init` read together;
   - a StatefulSet exists below the operator's epoch: the operator's defaults
     and current template, written once with the new epoch.
   The read-write StatefulSet is the cluster's record; a read-only StatefulSet
   created later takes its images. Every Job that mounts the cluster's volumes
   takes the same images.
2. **The epoch** is a constant in the operator, starting at 1 with ADR-058's
   release; StatefulSets written before it carry no annotation and count as 0.
   The annotation is on the StatefulSet object, not its pod template, so
   writing it rolls nothing.
3. **Template discipline.** A golden test renders the StatefulSet templates for
   a fixed set of clusters and compares them with committed files; a difference
   fails unless the epoch constant changed in the same commit, and the commit
   updates the files. The pod template changes in a release only together with
   an epoch raise.
4. **Explicit images** (`spec.images.*.tag`, `repository`, or a `select` the
   user changes) behave as today: the user's edit rolls, the operator never
   rewrites them. An epoch raise still re-renders their template; the release
   note says what images it expects.
5. **ADR-035 R3 is amended:** an operator upgrade may change the pod template
   only in a release that raises the data-plane epoch.

## Consequences

- `helm upgrade` of the operator restarts nothing, except in a release that
  says it does.
- Features that live in the data-plane images reach a cluster only through an
  epoch raise (defaulted clusters) or the user's image edit (explicit ones).
  ADR-058's `ControlChannelEncrypted` reports the operator's own posture; the
  enforcement arrives with epoch 1.
- A release with a template change costs one roll everywhere, as before; the
  difference is that it is declared, reviewed and rare.
- #45 (a pod stuck on a bad image blocks its own replacement) is not fixed by
  this; it becomes reachable only through an explicit edit or an epoch raise.
  #110 (the volume-format check) stays what makes such a roll diagnosable.

## Verification

- Unit, red first: the resolver for the three cases in decision 1, the
  read-only fleet inheriting the read-write images, Jobs taking the cluster's
  images; the golden test failing on a template change without an epoch raise.
- e2e: install the cluster with one operator build, upgrade the operator to a
  build with a different default tag and the same epoch, and assert that no
  pod's UID changes and the StatefulSets' images are unchanged; then raise the
  epoch and assert exactly one roll.

## Related

- ADR-013 — no pod-template change as a side effect.
- ADR-035 — R3 amended by decision 5.
- ADR-040 — the resolver this decides when to call.
- ADR-041, docs/issues/110 — the format check that makes a bad roll legible.
- ADR-058 — the first epoch raise.
- docs/issues/045, docs/issues/065.
