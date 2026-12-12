# Interrupted Refill Implementation Plan (ADR-036, amendment of 2026-12-11)

A held pod stopped in the middle of its refill restarts with a `contextCSN`
slapd generated at startup, ahead of its content. It then never gets back its
own missing entries, the gate releases it, and, when its journal is in the same
state, its peers fall back to a full refresh of the half-filled database and
delete entries. This plan implements the fix: an interrupted refill restarts
from empty, a held pod serves no full refresh, and a held database is synced.

Read [ADR-036](adrs/adr-036-authorship-recovery-gate.md), its "As built"
summary and its amendment of 2026-12-11, first. This plan implements the ADR
and does not re-argue it. `docs/AUTHORSHIP-GATE-PLAN.md` describes the gate
this builds on.

## Where this stands

| phase | what it is | state |
|---|---|---|
| 0 | the reproduction, committed | landed 2026-12-11: `docs/adr036-refill/`, four arms rerun on plain 2.7.2 with the committed script |
| 1 | the refill marker in the init container | init half landed 2026-12-11 (`refill_marker.py`); the operator half (ConfigMap key, restore Job) with phase 2 |
| 2 | the hold ACL | landed 2026-12-11 (unit + envtest; clause stored verbatim, release lifts it, peers refused with noSuchObject, all live on a three-site mesh) |
| 3 | `noSync` off while held | landed 2026-12-11 (unit; LMDB flush checked in source; off while held and restored at release, live) |
| 4 | e2e: a rebuilt pod stopped mid-refill | landed 2026-12-11/12 (`refill_interrupted_test.go`): red on the base (released holding 7 of 5001), green on the fix three times on a three-site mesh; full cycle on the tip carrying ADR-056 126/1, the one failure the upstream 2.7.2 syncprov crash |
| 5 | documentation | landed 2026-12-12: ADR-036 "As built", MULTI-SITE.md runbook, UPGRADING.md, SLAPD-BEHAVIOUR.md, CLAUDE.md, a BACKLOG entry for the unexplained delete divergence |

Phases 1 to 3 change the replication path. Each gets a mesh cycle before merge,
or its commit says plainly that multi-site is unvalidated. Mesh cycles run only
when the maintainer schedules them.

The branch is stacked on ADR-056 (`feat/adr-056-journal-sessionlog`), whose
init container and `SlapdDatabase` controller it touches. Rebase onto that
branch as it moves; never merge it in.

## Phase 0: the reproduction

Commit the podman harness as `docs/adr036-refill/repro.sh`, upstream-facing and
in pure slapd terms, in the shape of `docs/its9398/repro.sh`: three
multi-provider nodes in one container, delta-syncrepl, a replication identity
that is not a rootDN (ACLs must apply to it), the rebuilt node stopped once it
holds a given number of entries. Arms selected by environment: as built,
journal without a checkpoint, hold ACL, marker. It prints per node the total,
the count per serverID, the witness entry and `contextCSN`, and on the peers
the refresh results and deletes applied.

Red: the as-built arm leaves the rebuilt node short and the witness missing;
the no-checkpoint arm without the ACL leaves every node short. Both measured
before this plan (ADR amendment table) and must reproduce from the committed
file.

## Phase 1: the refill marker (init container)

`images/openldap/init/`, next to `authorship_stamp.py`, which reads the same
inputs.

- **Pure planner** `plan_refill(entries, data_root, data_dirs, data_present, marker_present) → [actions]`,
  table-tested red-first from the ADR's rule table:
  - no `data.mdb`, no marker → write marker;
  - marker, database entry `olcReadOnly: TRUE` or no entry → wipe data and
    that database's journal, keep the marker;
  - marker, `olcReadOnly: FALSE` → remove the marker;
  - no marker → nothing.
  Include the positive controls: a released database is never wiped, and a
  database with data and no marker is never touched.
- **Ordering in `bootstrap.sh`:** refill (wipe, marker) runs **before**
  `authorship_stamp.py`, because the wipe recreates the state the stamp looks
  for. Read-write pods only, as the stamp.
- **The journal path** for a data database: `/accesslog/<db>/` (ADR-019), wiped
  in the same step. Confirm from `slapd.d` (`olcAccessLogDB` on the overlay →
  that database's `olcDbDirectory`), never from a naming convention alone.
- **Consumer-only mode (ADR-010)** holds `olcReadOnly: TRUE` permanently, so
  the rule would wipe it at every start. The init container must not write or
  honour a marker there. **Decided:** the operator states the mode in the
  `<cluster>-database-dirs` ConfigMap, a new key the init container reads at
  start (no pod-template change, ADR-013). File absent means an operator that
  predates the key: the init container then does nothing with markers, the
  pre-amendment behaviour. Test both: consumer-only never wiped; absent key
  never wiped.
- **Restore Job:** removes a marker it finds and writes none
  (`restore_job.go` `restoreStamp`). A restore after an interrupted refill must
  not be wiped by the next start. Unit test red first: a marker left behind by
  the restore and a held database is wiped.
- Marker name: a dotfile slapd ignores, e.g. `.slaptain-refill`. LMDB does not
  mind foreign files in its directory; check it once in the init image.

## Phase 2: the hold ACL

The data database's first `olcAccess` clause, while held:
`to * by dn.children="cn=slaptain-auth" none by * break` (constant, so the offline stamp can write it; ADR amendment).
Verify the exact form against `applyACLs`, so that the converged list and the
offline-stamped list are byte-identical and the operator never fights the
stamp. `by * break` keeps every other identity's evaluation unchanged; confirm
in the source, then by test, that `none` without `disclose` returns
`noSuchObject` to a base search (`back-mdb/search.c:589-596`).

- **One predicate**, next to `readOnlyWrite`: the held clause is present iff
  the database is held in peer mode (`olcReadOnly: TRUE`, not consumer-only).
  Consumer-only pods serve nobody as providers; check before deciding they
  need no clause.
- **The ADD** (`olcReadOnly: TRUE` born) carries the clause.
- **Offline:** `authorship_stamp.py` writes the clause where it writes `TRUE`;
  the restore Job reuses the script, as it does today.
- **The release** removes the clause **in the same modify** as
  `olcReadOnly: FALSE`, on the same connection (the incarnation binding).
- **Hand release:** a human writes `FALSE` only; the next pass sees `FALSE` and
  removes the clause. Test that the operator never removes the clause from a
  database it reads as `TRUE`.
- **`applyACLs` replaces the whole list.** The desired list must include the
  held clause while held, or the next pass strips it. This is the likeliest
  defect; a unit test must go red on exactly that.
- **Readers of the data database as the replication identity:** CSN
  monitoring, the ADR-025 suffix probe, backup source reads, remote witnesses.
  Each will now see a held pod as unreadable. Check that each reports it as
  incomplete evidence and never as a verdict, and note the change in the
  condition texts.

## Phase 3: `noSync` off while held

`olcDbNoSync` converges to declared `noSync` and not held. The ADD and the
offline stamps write `FALSE` when born held. Before building, verify: (a)
turning `olcDbNoSync` off live on 2.7.2 is safe (ADR-024 lists live modifies
that crash slapd; this one is recorded as accepted); (b) an LMDB sync after it
flushes commits made before, with and without `writemap` (`envFlags`). If (b)
fails, stop and report: the residual stays and this phase is dropped.

## Phase 4: e2e

`tests/e2e/`, label `refill-interrupted`, alongside `dataloss_recovery_test.go`:

1. load enough entries authored by one pod that its refill takes several
   seconds, plus a witness entry written last on that pod;
2. delete that pod's three PVCs and the pod (ADR-012 case 2);
3. once the rebuilt pod holds part of the data, delete it again with
   `--grace-period=0`;
4. assert: the rebuilt pod ends with every entry and the witness; no peer lost
   an entry; the database was released only after that.

Red first against the operator and images before phase 1. Then green. Run the
existing `dataloss_recovery_test.go` and `authorship_gate_test.go` repeatedly
on top of ADR-056's restart: they were red once from exactly this mechanism and
must stay green.

## Phase 5: documentation

- ADR-036 "As built" summary: the marker, the hold ACL, `noSync`.
- `docs/MULTI-SITE.md` hand-release runbook: a hand release also lifts the
  clause (operator, next pass); never release a pod still refilling.
- `docs/UPGRADING.md`: a held pod now refuses the replication identity on its
  data database; peers retry it.
- `docs/BACKLOG.md`: the residuals in the amendment.
- `CLAUDE.md`: the ADR-036 line.

## Coordination with ADR-056

ADR-056 leaves a database's session-log source to a restart after its first
write, by runbook; the operator restarts no pod for it. Not restarting a pod
that carries an authorship hold is part of that runbook, as a courtesy: it
saves a refill, and correctness does not depend on it (amendment decision 4).
