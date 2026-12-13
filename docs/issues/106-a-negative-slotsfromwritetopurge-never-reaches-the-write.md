---
id: 106
title: "A negative `slotsFromWriteToPurge` never reaches the write endpoint's fallback walk"
state: open
labels: []
created: 2026-12-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #106 A negative `slotsFromWriteToPurge` never reaches the write endpoint's fallback walk

ADR-037's tenth amendment (restated as ADR-057 decision 2) says the write
endpoint's fallback walk degrades in the direction of the sign of `v`, read
before the modulo, so `-1` and `n−1` pick the same pod and fall back in opposite
directions. `writeTarget` (`purgerotation.go`) implements that, but the reconcile
path never hands it a negative value: `evaluateRotation` stores
`SlotsFromWriteToPurge` already reduced into `[1, n−1]` (`rotation_gate.go`,
`resolved := (want%n + n) % n`, and the plan field documented as "v, resolved
into [1, n-1]"), and `reconcileWriteService` passes that to `writeTarget`
(`writerotation.go`). So `v = -1` walks exactly like `v = n−1`: for `n = 4`,
3, 1, 2 instead of 3, 2, 1. At `n = 2` the two orders coincide, which is every
measured arm. Read from the code, not reproduced.

Fix shape: carry the declared sign through the plan (or the declared value
itself) and keep the resolved value for the collision check. Red first: a test
of the reconcile path, not of `writeTarget` alone, since `writeTarget`'s own
tests pass a signed `v` and are green.
