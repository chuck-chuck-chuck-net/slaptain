---
id: 88
title: "`spec.placement: Invalid value: \"null\"` on one `helm upgrade --reset-values`"
state: open
labels: []
created: 2026-10-30
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #88 `spec.placement: Invalid value: "null"` on one `helm upgrade --reset-values`

Observed **once**, 2026-10-30, upgrading the mesh release during ADR-043 validation:

```
spec.placement: Invalid value: "null": spec.placement in body must be of type object
```

**Not reproduced**, and recorded for that reason rather than chased. A clean
chart install / upgrade / remove cycle did not show it, nor did the analogous
`monitoring` key, and the same upgrade carried an unrelated pre-existing SSA
conflict on `example-db .spec.replication.accesslogPurge.retention` — so there
is more than one candidate for what actually produced it.

**Why it is worth a line anyway.** If it is real it is not a property of
placement at all, but of **every conditionally-rendered object key in these
charts** — `monitoring`, `rotation`, `accesslogPurge` and now `placement` are
all emitted only when set, and all would be exposed to the same mechanism.
That makes it worth recognising on sight rather than re-diagnosing from
scratch, and it means a fix would belong to the chart idiom rather than to one
key.

## Shape of an investigation (not attempted)

- Reproduce deliberately: install with the key set, upgrade with
  `--reset-values` and the key absent, against a CRD that has the field.
- The hypothesis to test first is that `--reset-values` renders the key as an
  explicit `null` rather than omitting it, and that the structural schema
  rejects null for an object. If so, the question is whether the chart should
  be emitting the key at all in that state — which is the same `kindIs`
  reasoning ADR-043 forced for `topologySpreadConstraints`, one level up.
- Red first: a `helm template` case asserting the key is ABSENT, not null,
  when the value is unset — cheap, and it would have caught this class before
  a cluster ever saw it.
