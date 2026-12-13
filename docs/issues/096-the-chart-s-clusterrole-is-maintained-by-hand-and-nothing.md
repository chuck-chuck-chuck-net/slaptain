---
id: 96
title: "The chart's ClusterRole is maintained by hand, and nothing compares it with the generated role"
state: closed
closed: 2026-12-07
resolution: "DONE (2026-12-07)"
labels: []
created: 2026-12-07
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #96 The chart's ClusterRole is maintained by hand, and nothing compares it with the generated role

The chart's ClusterRole now renders its rules from `charts/operator/files/manager-role.yaml`, a copy of `role.yaml` that `make operator-manifests` writes and `make verify-generated` checks (ADR-053 M1).

`charts/operator/templates/clusterrole.yaml` restates the rules that controller-gen writes to
`operator/config/rbac/role.yaml` from the `+kubebuilder:rbac` markers. `make verify-generated`
regenerates the latter and checks the CRD copy in `charts/operator/crds/`, but never compares the
two roles, so a marker change reaches the chart only if someone remembers to copy it. A verb added
to a marker and missed in the chart fails at run time as `forbidden`; a verb removed from a marker
and left in the chart stays granted without a word. ADR-053 decision 5 edits both by hand.

A fix renders the chart's rules from `role.yaml` (as the CRDs are synced), or adds a comparison of
the rule sets to `hack/verify-generated.sh` — red first, against a chart rule the marker no longer
grants.
