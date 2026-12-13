---
id: 97
title: "A digest in the operator chart's `image.tag` becomes the data-plane images' default tag"
state: open
labels: []
created: 2026-12-07
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #97 A digest in the operator chart's `image.tag` becomes the data-plane images' default tag

`charts/operator` passes `image.tag` to the operator as `OPERATOR_IMAGE_TAG`
(`templates/deployment.yaml`), and the operator uses that value as the default tag of the
`slapd` and `slapd-init` images when a SlapdCluster names none (`DefaultImageTag`,
`slapdcluster_controller.go:73-78`; `resolveImageRef`, `resolveImageRefSelected` in
`imageselector.go`, which also appends the flavour suffix after it). A digest given as
`image.tag` to pin the operator is therefore applied to images it does not belong to, with a
suffix after it: the data-plane references are wrong, and the pods cannot pull. Found while
writing `docs/VERIFYING-IMAGES.md`, which tells users to pin the operator by tag for now.

The defect is the coupling of two values: which operator image runs, and which data-plane
release the operator defaults to. A fix separates them — a digest field for the operator's own
image beside the tag that names the release — and belongs with pinned data-plane images
(ADR-047 defers charts that pin by digest). Unmeasured on a cluster: the analysis is from
`helm template` and the code.
