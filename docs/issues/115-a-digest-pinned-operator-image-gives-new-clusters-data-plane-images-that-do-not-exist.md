---
id: 115
title: "A digest-pinned operator image gives new clusters data-plane images that do not exist"
state: open
labels: [kind::bug, area::operator]
created: 2026-12-15
source: "#109 real-platform runs, 2026-12-15"
---

# #115 A digest-pinned operator image gives new clusters data-plane images that do not exist

Observed: the operator chart's `image.tag` is also the default tag of the
data-plane images (`OPERATOR_IMAGE_TAG`). Installed with
`image.tag=<tag>@sha256:<operator digest>`, a SlapdCluster created afterwards
got `slapd:<tag>@sha256:<operator digest>` and `slapd-init:<tag>@sha256:<operator
digest>`: references that name the operator's digest under another repository,
which no registry holds. Its pods stayed in `ImagePullBackOff`. Existing
clusters were not affected, because ADR-059 keeps the images their StatefulSet
recorded.

Pinning the operator by digest is the natural thing to do with a branch build
or a mirrored release, so the trap is easy to step into.

Fix, to be decided: strip a digest from the tag before it becomes the
data-plane default (and say that defaulted data-plane images then follow the
tag), or give the chart a separate data-plane tag value. Workaround today: pin
`spec.images.{slapd,init}` per cluster, or pin the operator by tag only.

Done: a digest-pinned operator gives new clusters pullable images, by a test on
the derivation (`defaultDataPlaneRepo`/`OPERATOR_IMAGE_TAG`), and the chart
docs say what a pinned operator means for new clusters.
