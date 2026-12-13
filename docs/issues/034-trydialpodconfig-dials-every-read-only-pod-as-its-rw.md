---
id: 34
title: "`tryDialPodConfig` dials every read-only pod as its RW namesake"
state: open
labels: []
created: 2026-10-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #34 `tryDialPodConfig` dials every read-only pod as its RW namesake

`tryDialPodConfig` / `dialPodConfigEventually` (`tests/e2e/accesslog_test.go`)
always resolve the address through `E2E_POD_NODEPORT_BASE`. A pod name like
`slapd-readonly-0` therefore lands on the NodePort of `slapd-0`, the RW pod with the
same ordinal. Nothing errors. The read-only loops in `tunables_test.go` and
`authidentity_test.go` think they inspect the RO fleet but read slapd-0 a second time,
so an RO-only divergence cannot turn them red. Found by the ADR-033 S3-a test author,
whose `cn=monitor` specs bypass the helper and pick the base by pod kind
(`anyPodAddr`, `E2E_RO_POD_NODEPORT_BASE`). *Fix:* move that choice into
`tryDialPodConfig` itself, then watch the RO loops go red once against an RO pod that
has been made to diverge, so the fix is shown to bite.
