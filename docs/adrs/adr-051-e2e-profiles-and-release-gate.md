# ADR-051: The e2e suite runs in named profiles, and a release needs every one

**Status:** Proposed
**Date:** 2026-12-02

Which specs a run covers is decided by whoever starts it,
from a list of gates they have to remember.
A spec that nobody remembers stops running, and nothing says so.
This ADR names the runs, keeps their definition in one place,
makes a skipped spec visible, and makes a release depend on the runs.

## Context

The migration scenario (`tests/e2e-migration.sh`, ADR-010, ADR-011)
was run on 2026-12-02 for the first time in a long while,
and it took five fixes before its first spec ran:

- it addressed images by the bare commit hash, a form retired at v0.2.1;
- its external peer had no `siteIndex`, which ADR-031 requires,
  so the consumer withheld every stanza;
- its peer URI spelled `cluster.local`, which ADR-015 forbids;
- it dialled NodePorts on an address a dual-homed lab does not route;
- a change to the shared `BeforeSuite` failed every migration run before its first spec.

Every one was introduced by a change elsewhere,
and a routine run would have caught each the day it landed.

The scenario was not the only one going without runs.
Gates are opt-in: nine `E2E_*` variables, each adding specs when set to `1`.
The mesh run of 2026-12-01 set four of them,
and its summary reported "3 Skipped" without naming them.
The migration specs do not even appear as skipped:
they are registered only when `E2E_MIGRATION=1`,
so the summary does not say they were left out.

The list of what to run exists in three places that have already drifted:

- the gates a person types for `tests/e2e.sh`;
- `.github/workflows/e2e.yml`, whose smoke and slow tiers (ADR-049)
  spell their own label filters and gates.
  The slow tier is described as "the specs smoke leaves out",
  and it sets neither `E2E_RESILIENCE` nor anything for migration;
- `tests/e2e-migration.sh`, a separate script with its own fixture.

A release requires no e2e run at all.
The rules that a replication-path change sees a mesh before merge,
and that a linearized branch must match the tree that was tested,
are in `CLAUDE.md` and enforced by memory.

## Decisions

1. **What is a profile?**
   - A named selection of specs on two axes:
     scope (`smoke` or `full`) and topology (`single-site` or `mesh`).
   - `full` is every spec the topology can run.
     `smoke` is `full` minus the specs that roll, restart or change the cluster for minutes,
     the set ADR-049 decision 4 leaves out of the smoke tier.
   - ADR-049's smoke tier is `smoke`/`single-site`,
     and its slow tier is `full`/`single-site` minus `smoke`.
   - The flavour and rotation arms are not profiles.
     They change what is installed, not which specs run (decision 7).
2. **Where are profiles defined?**
   - Once, in the repository, read by `tests/e2e.sh`.
     `e2e.yml` passes a profile name and spells no filter or gate of its own.
   - A spec belongs to every profile unless the definition excludes it.
     A new spec therefore runs in `full` the day it lands,
     and keeping it out of `smoke` is a line someone writes and a reviewer sees.
   - The `E2E_*` gates stay as the suite's internal switches.
     The profile sets them; a person no longer types them.
     What a gate needs (versitygw for backup, a second site for external replication)
     is something the profile sets up, not something the caller remembers.
3. **What does a run say about the specs it did not run?**
   - Every spec is registered in every run.
     A spec outside the profile, or whose prerequisite is missing,
     skips with a reason, and the summary lists the skipped specs by name.
   - The registration-time gate in `migration_test.go` goes.
     It was added to keep "SKIPPED" out of the summary,
     and that is what let the scenario go without runs unnoticed.
   - A unit test over `tests/e2e/` fails when a spec reads an `E2E_*` gate
     that the profile definition does not mention.
     It has to be shown red once, with a gate added only to a spec.
4. **Where does the migration scenario run?**
   - In `tests/e2e.sh`, as part of `smoke`/`single-site`:
     two one-pod clusters, cheap enough to run on every labelled push,
     on kind as well as in the lab.
   - In the mesh profiles it runs on one site.
   - First it has to stop deleting the CRDs cluster-wide
     and stop reusing the mesh operator's release
     (`docs/BACKLOG.md`, "e2e-migration.sh's teardown deletes every slaptain CRD").
     `tests/e2e-migration.sh` is removed once its fixture lives in `tests/e2e.sh`.
5. **What does a run leave behind?**
   - A result record, in a directory the caller names:
     the commit, the tree, whether the tree was dirty,
     the profile, the arm (decision 7), the image tags, the sites, the seed,
     the pass/fail/skip counts, and the names of the skipped and failed specs.
   - The tree rather than the commit,
     because a rebase that reproduces the tested tree is the same tested code,
     and one that does not is not, whatever the commit message says.
6. **What does a release need?**
   - A green record, for the tree being tagged, of every arm the release lists (decision 7).
     The release target checks for them and refuses to tag without them.
   - Green means no failed spec.
     A spec that fails for a known reason is fixed,
     or excluded in the profile definition with that reason beside it.
     It is never waived at release time,
     because a waiver is the same act as forgetting, with a comment attached.
7. **Which arms does a release list?**
   - `full`/`mesh` with the default images.
   - `full`/`mesh` with `spec.rotation` on, which installs a different fixture (`E2E_ROTATION`).
   - The other tier-1 flavour, which ADR-040 decision 7 makes a standing cost of one mesh cycle per release.
   - The list lives beside the profile definition, so adding an arm is a reviewed change.
8. **What is rejected?**
   - A release checklist in a document.
     The rule that a mesh run precedes a replication-path merge was already written down,
     and the migration scenario was already documented.
     Neither stopped it going stale.
   - Enforcement in CI alone.
     A mesh needs routed pod networks between clusters,
     which ADR-049 leaves out, so CI can enforce `single-site` only.
   - One command that runs everything a release needs.
     The arms in decision 7 install different fixtures,
     so a release is a fixed list of runs, each with its record.

## Consequences

- The next release waits for the mkdir-Job reap
  (`docs/BACKLOG.md`, "A scaled-away pod's mkdir Job is never reaped, only TTL'd"),
  or for `job-lease` to be excluded with that reason.
  It failed the mesh run of 2026-12-01 because of the spec order.
- ADR-049's slow tier gets its contents from here,
  which settles what its decision 8 left open.
- A pull request labelled `dev images` runs the migration scenario on kind.
- A release costs at least three mesh runs, which is the cost ADR-039 and ADR-040 already accepted for tier 1,
  now counted where it is paid.

## Order

1. Profiles and visible skips (decisions 1-3).
2. The migration fixture made safe and folded in (decision 4).
3. Records and the release gate (decisions 5-7).

## Related

- ADR-010, ADR-011: the migration topology the scenario tests.
- ADR-028: one deployment path, which a single profile definition extends to test selection.
- ADR-039: tier 1 is what is e2e-covered, which decision 7 turns into a release condition.
- ADR-040 decision 7: one OpenLDAP line at tier 1, in both flavours.
- ADR-049: the CI tiers, which become two profiles.
