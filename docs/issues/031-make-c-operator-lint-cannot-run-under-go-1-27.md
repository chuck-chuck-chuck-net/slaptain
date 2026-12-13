---
id: 31
title: "`make -C operator lint` cannot run under Go 1.27"
state: closed
closed: 2026-10-10
resolution: "DONE (2026-10-10)"
labels: []
created: 2026-09-14
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #31 `make -C operator lint` cannot run under Go 1.27

Re-pinned to v2.12.2, the version `.github/workflows/lint.yml` runs too, so
local and CI lint by one ruleset; verified against the go 1.26 toolchain in
`operator/go.mod`. The debt itself is untouched: an uncapped run at v2.12.2
on the Go 1.26 tree reports 581 findings (goconst 407, modernize 67, errcheck
47, lll 36, gocyclo 8, unparam 7, unused 5, prealloc 3, revive 1 — the
modernize count was 28 on Go 1.25; the 1.26 rewrites added the rest). Until
the sweep, CI's gate is `only-new-issues` — it holds the line rather than
drawing it. A golangci-lint built with an older Go than the module targets
refuses to run at all ("the Go language version used to build golangci-lint
is lower than the targeted Go version"); `make -C operator lint` installs it
under the module's toolchain, so delete a stale `operator/bin/golangci-lint-*`
after a toolchain bump.

The sweep landed on 2026-10-17 (#17), and the exporter module followed with
ADR-033: both are at zero, so CI's gate is now "have none" (`only-new-issues`
is off) and lints `operator/` and `exporter/` alike.


**What:** the pinned `golangci-lint` v2.7.2 cannot read Go 1.27's export data
(`export data version 4 is greater than maximum supported version 2`). It fails
with 5 bogus `typecheck` errors and never reaches the real linters, so the
target is unusable on a machine whose default toolchain is 1.27.

**Workaround in use:** run `operator/bin/golangci-lint` with `GOROOT`/`PATH`
pointed at a go1.26.x toolchain (one is already in the module cache).

**Why it matters:** the lint gate silently reports nothing useful rather than
failing loudly as a version problem, so a contributor can believe the tree is
lint-clean when the linters never ran. Found 2026-09-14 while closing the
`client.Apply` deprecation, where the before/after counts had to be produced
through the workaround.

**How:** bump the pinned golangci-lint to a release that supports the current
Go export format, and re-pin deliberately rather than floating. While there,
note that golangci caps identical messages at 3 by default — the uncapped
counts (`--max-same-issues=0 --max-issues-per-linter=0`) are the honest ones,
and the remaining debt is 128 findings (errcheck 40, lll 31, modernize 15,
goconst 13, prealloc 13, gocyclo 9, unused 4, unparam 2, revive 1).

---
