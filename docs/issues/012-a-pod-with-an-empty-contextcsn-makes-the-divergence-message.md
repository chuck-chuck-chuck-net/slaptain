---
id: 12
title: "A pod with an empty contextCSN makes the divergence message report a 292-year lag"
state: open
labels: []
created: 2026-10-13
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #12 A pod with an empty contextCSN makes the divergence message report a 292-year lag

`newestCSN` (`csn.go:135-152`) errors only when a CSN was present but unparseable:

```go
if newestRaw == "" && len(csns) > 0 {
    return time.Time{}, "", fmt.Errorf("no parseable CSN in %v", csns)
}
return newest, newestRaw, nil
```

So an **empty** slice returns the zero time with **no error** — a legitimate
reading, as far as the caller can tell.

`evaluateLocalConvergence` then treats the two bounds asymmetrically
(`csn_convergence.go:114-119`):

```go
if t.After(v.NewestBySuffix[r.Suffix]) { v.NewestBySuffix[r.Suffix] = t }   // guarded
if o, seen := oldestBySuffix[r.Suffix]; !seen || t.Before(o) { ... }        // NOT guarded
```

A zero time can never displace a real value as *newest*, but it always wins as
*oldest*. The divergence message at `:128-129` then subtracts it:

```
CSN divergence on 1 of 1 databases across 2 pods: dc=example,dc=org (9223372036.9s lag)
```

9223372036.9 s is a saturated `time.Duration` — about 292 years. The same input
one pod later, with a real older CSN, reads `(146.7s lag)`.

**It fires on exactly the shape a reader most needs a trustworthy number for**: a
pod that never received the database — the ADR-025 glue / never-synced case. The
existing case `a pod with no contextCSN diverges from pods that have one` passes
today because it only asserts the suffix is named, not the figure.

**Found 2026-10-06** by M2's test-author while building the per-database readout,
reported rather than taken: the message belongs to a verdict that milestone was
forbidden to change, and under Fix Discipline a wrong number wants its own
red-first case.

**Fix shape:** guard the oldest bound the way the newest one is guarded, or have
`newestCSN` distinguish "no CSN at all" from "a CSN I could read" so the caller
can skip the reading entirely. The second is better — it removes the class rather
than the instance — but it changes a shared helper with four call sites, so it
needs its own blast-radius pass. Red-first: a reading with an empty CSN vector
must not contribute a bound.

**Not a false-health claim**, unlike its three siblings on this branch — a
nonsense figure is at least visibly nonsense. Filed with them because it is the
same cause: evidence that is absent being used as though it were a measurement.
The per-database readout added in the same milestone is immune by construction
(such a pod counts as attempted-and-unread, so it yields no spread).

---
