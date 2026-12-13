---
id: 83
title: "A purge is invisible to every instrument slaptain currently has"
state: open
labels: []
created: 2026-10-25
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #83 A purge is invisible to every instrument slaptain currently has

A purge stall does not make operations fail, it makes them wait. Three columns,
and only one of them sees it (slapload's record, 2026-10-25):

| instrument | during a purge stall | why |
|---|---|---|
| error rate | ~0 | a stalled operation is not a failed one |
| p99 latency | flat, or **down** | stalled operations never complete, so the percentile is computed from the fast ones that did |
| dropped iterations | **the signal** | requests the client could not issue, because every worker is parked |

The honest reading of a zero error rate during a purge is "no reads failed",
never "reads were unaffected".

**Our own side is worse, because we have no client at all.** The exporter
collects on scrape with a 5 s socket deadline and, per ADR-033, unreadable
evidence is **absent, never 0**. So a stalling pod reports nothing rather than
something bad. The only rule watching that is `SlaptainSlapdExporterDown` at
`for: 5m`; a purge of order 140 s produces a silent gap with no alert,
indistinguishable from a scrape blip. The PodMonitor default interval is 30 s,
which is about four samples across such a purge — enough to establish presence,
not shape, and useless against the few-second stalls inside it.

There is an inversion worth naming: ADR-033's "absent, never 0" exists to stop
absence masquerading as a healthy zero. Here absence **is** the signal, and the
principle converts it back into "unknown", which on a dashboard reads as fine.

**And two different phenomena look alike.** A 25k/s dropped-iteration figure
seen the same day turned out to be a ramp knee at ~275k ops/s, not a purge:
drops rising monotonically with offered rate, no periodicity, errors ~0. A
purge shows as **periodic bursts at a fixed offered rate, on the purge cycle**.
Any future claim resting on drop rates has to carry that discriminator.

## Shape of a fix (not written)

- **The operator exports a per-pod "purging now" gauge.** It already computes
  the epoch-anchored grid for the write endpoint, so this is ADR-033 Surface 2
  by the book — the operator observes it directly rather than relaying it, and
  it needs no new reading from slapd. It turns an invisible event into a
  labelled window, after which any metric, ours or a load generator's, can be
  split in-purge versus out-of-purge.
- Without it, confirming anything about purge impact means correlating by wall
  clock against a grid reconstructed by hand.
- Red first: a unit assertion that the gauge is 1 exactly on `[k·t, k·t+P)` for
  pod `k` and 0 elsewhere, against the same pure grid function the write
  endpoint uses.
