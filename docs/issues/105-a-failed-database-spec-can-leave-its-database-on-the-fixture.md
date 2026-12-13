---
id: 105
title: "A failed database spec can leave its database on the fixture"
state: open
labels: []
created: 2026-12-12
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #105 A failed database spec can leave its database on the fixture

`cleanup_policy_test.go` and `database_hotadd_test.go` add a database to the
shared `slapd` cluster and remove it at the end. When a spec fails before the
removal, the database stays, journal-backed and never bootstrapped, so the
next restart of a fixture pod can crash on it (ADR-056 decision 8), and
`sessionlog_test.go` reports it without a source. Neither is the spec that
failed. Either the removal moves into a `DeferCleanup` that runs whatever the
outcome, or such a database gets the re-bootstrap before the spec ends.
