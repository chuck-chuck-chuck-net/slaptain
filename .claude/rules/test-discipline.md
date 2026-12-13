---
paths:
  - "tests/**"
  - "**/*_test.go"
  - "**/test_*.py"
  - "hack/**"
---

## Test Discipline

Test-first, red-first. The prior habit — authoring tests in the same pass as the
implementation — produces tests that only mirror the code's assumptions (bugs included):
they pass, but were never shown to catch anything.

**The rule:** every test must be observed to FAIL, for the right reason, at least once
before it counts as coverage. A test that never went red is a mirror, not a check. Author
the check *before* the implementation and show the failing run first; then make it pass.
This matters most under agentic coding — an agent testing its own just-written code tends to
codify its own mistakes and report green, so the red is the only thing that proves the test
has teeth.

Applied per tier:

1. **Bugs → failing repro first.** Write the reproduction as a committed test, watch it go
   red, then fix to green. (This is Fix Discipline §1's "reproduction" promoted to a test,
   with the red shown before the fix.)
2. **New pure/unit-testable logic → assertion first.** Write the assertion straight from the
   ADR/spec, see it fail, implement to green. Fast red-green lives here.
3. **e2e-only behavior (reconcile/replication) → target assertion first.** Adjust the e2e to
   the intended behavior, confirm it is red against current code, then implement (slow loop
   accepted). Design corollary: push the *decision* into a thin pure function (e.g.
   `desiredServerID`) so it is unit-TDD-able fast, leaving e2e a thin integration shell.

**Replication-path changes see a mesh before merge.** A change that alters
syncrepl stanzas, overlays, or anything else on the replication path gets one
multi-site e2e cycle before merging — or the commit message states explicitly
that multi-site is unvalidated. Single-site fixtures structurally lack the long
refresh windows and convergence write-bursts where this class of regression
lives (the timeout= freeze was invisible on a single-site cluster and cost ~300 s full-server
silences on the mesh).

**A mutation check is only evidence if the mutation landed.** Proving a
green-from-birth test's teeth by breaking the code and watching it fail is the
right move, and it has silently failed three times in one effort — each time
reading as "this test has no teeth" when the truth was "the check did not run":
a `str.replace` whose source did not match, a marker comment that produced a
syntax error, and an edit that failed to compile on an unused import. A `grep`
confirming the marker is present proves nothing. **Verify the mutated tree
builds, then verify the test went red for the mutation's own reason** — and
treat a green mutation result as suspicious until you have done both. A test
whose teeth were "proven" by a check that never ran is worse than an untested
one, because it reads as coverage.

**Verify the checker, not just the result.** A mutation check is the special
case; the general one is that any step which *reports* on the work can be
broken in a way that reads as success. This effort paid for it six times: a
`grep -c` that matched the "not found" error text and reported a hit; a
case-sensitive `olcSyncRepl` that reported zero syncrepl stanzas and nearly
became a defect report; a mutation that came back green because it needed
`make manifests` to reach the generated CRD; a test table asserting against
the same constant the code built from, so misspelling it moved both sides
together; an `until ! pgrep -f "…"` whose pattern matched the waiting shell
itself and could never exit; and a `config` subcommand that reported
`multisite=0` while the values it rendered carried three sites.

The shape is always the same: **the reassuring answer and the empty answer are
indistinguishable unless something was built in advance to tell them apart.**
So when a check surprises you — especially when it surprises you *pleasantly* —
verify the check before believing it. A test that cannot fail, a sweep that
cannot match, a wait that cannot end and a dump that cannot disagree all look
exactly like success.

**Two kinds, two different defences.** The six above are *checks that cannot
fail*, and for those the defence is mutation: make it red on purpose, and if
you cannot, it was never a check.

The sibling kind is a *reading that cannot be distinguished from absence*, and
mutation does not help — there is nothing to make red. A query against a
mis-named metric returns an empty result rather than an error; a log fetch
against a high-volume log silently truncates and reports nothing found; a build
step reports success having reused a cached layer, so the gate inside it never
ran at all (that one is ours — a smoke test was "verified" by a build that
skipped it). For these the defence is **a second independent route to the same
number, where the agreement is the evidence** — two instruments that fail
differently are unlikely to agree on a wrong answer. Purge duration read from
the server's own timing line against purge duration derived from the delete
rate, agreeing to 2 %, is worth more than either alone.

Conflating the two is how somebody mutation-tests a dashboard query and
concludes it is sound. For a CHECK, prove it red. For a READING, get it twice
by routes that fail differently.

**And the second route has to be independent of the first — which includes
being independent of you.** A reading you already believe is one you will
confirm; the failure mode is not laziness, it is that the belief selects which
corroboration you go looking for. **A person who did not form the belief counts
as an independent route**, and is often the only one available. This was
demonstrated four times in a day across two sessions working on one feature:
each found a flaw in the other's record — a degradation that was two
instruments disagreeing, a set of derived figures that moved when their input
was corrected, a geometry attributed to the wrong author — and neither caught
their own, in either direction. So when a number matters and you cannot get it
by a second instrument, get it read by somebody who has not already concluded
what it says.

**Not dogmatic:** behavior-preserving refactors under already-green tests need no new red —
the existing tests are the guard. Red-first applies to new behavior and bug fixes. If a test
will not go red for the intended reason, treat it as a broken test and say so — do not paper
over it.
