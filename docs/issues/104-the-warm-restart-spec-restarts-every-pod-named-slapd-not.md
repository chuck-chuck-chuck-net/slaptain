---
id: 104
title: "The warm-restart spec restarts every pod named `slapd`, not the fixture's RW pods"
state: open
labels: []
created: 2026-12-12
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #104 The warm-restart spec restarts every pod named `slapd`, not the fixture's RW pods

`resilience_test.go`'s warm-restart spec lists pods by
`app.kubernetes.io/name=slapd`, which also matches the read-only fleet and every
other SlapdCluster in the namespace. A spec cluster that exists at that moment
(scale-up, restore, image selector) is restarted with the fixture, and one that
has not been bootstrapped (ADR-056 decision 8) can crash at that restart; the
failure then reads as the warm restart's. Narrow it to
`app.kubernetes.io/instance=slapd`, and decide whether the read-only pods
belong in it.
