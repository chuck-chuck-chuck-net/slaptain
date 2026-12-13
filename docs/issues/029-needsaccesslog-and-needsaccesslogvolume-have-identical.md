---
id: 29
title: "`NeedsAccesslog` and `NeedsAccesslogVolume` have identical bodies"
state: open
labels: []
created: 2026-09-18
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #29 `NeedsAccesslog` and `NeedsAccesslogVolume` have identical bodies

`operator/api/v1alpha1/slapdcluster_types.go:951` and `:978` are byte-identical:
`return sc.Spec.Replicas > 1 || len(sc.Spec.Replication.ExternalPeers) > 0`. Two
names for one predicate, so a change to the rule has to be made twice and a
reader cannot tell which distinction was intended.

Cost observed 2026-09-18: a reviewer mutation-testing the accesslog-mount guard
patched the first occurrence, saw the test still pass, and nearly recorded a
coverage gap that did not exist — the guard depends on the *second*. A
duplicated predicate wastes verification, which is exactly when you least want
to be misled.

Decide whether the two concepts are genuinely distinct (then the bodies should
diverge, or one should call the other) or the same (then one should go).

*Update 2026-10-07:* still open, and the quoted bodies have since drifted apart
(`NeedsAccesslogVolume` now also tests `Replication.Enabled` and the
`AccesslogEnabled` override), so the line numbers above are stale. The
observed-cost paragraph is now history rather than a live trap: the
accesslog-*mount* guard it refers to no longer exists — ADR-013's amendment of
2026-10-07 made the mount unconditional on RW pods, because gating it put it in
the pod template. `NeedsAccesslogVolume` now serves only the ephemeral
backup/restore/mkdir Jobs, and the name is wrong for that: nothing it decides is
a volume any more.

---
