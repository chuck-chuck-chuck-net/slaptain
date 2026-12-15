---
id: 118
title: "A new SlapdDatabase reports phase Error while its directories are being created"
state: open
labels: [kind::bug, area::operator]
created: 2026-12-15
source: "#109 real-platform runs, 2026-12-15"
---

# #118 A new SlapdDatabase reports phase Error while its directories are being created

Observed every time a SlapdDatabase was created with its cluster: for some
seconds the database is in phase `Error` with `Ready=False/NoPodsReachable`
("Could not apply database to any pod") and `DataPresent=Unknown`, while the
per-pod mkdir Jobs (ADR-013) run. It then converges to `Running` on its own.

`Error` is the phase a user or an alert reads as "act now", and here nothing is
wrong: the database is waiting for its directories. A script that waits for
`Running` and fails on `Error` fails here.

Fix, to be decided: a phase (or a reason under `Pending`) for "waiting for the
directory Jobs", reported until they have run, and `Error` only once a pod is
reachable and the apply fails.

Done: a database created with its cluster never passes through `Error` on its
way to `Running`, shown by an e2e that records the phases it passes through.
