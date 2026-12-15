---
id: 119
title: "A successful store Job is reaped with its log, so its principal line cannot be read afterwards"
state: open
labels: [kind::design, area::backup]
created: 2026-12-15
source: "#109 real-platform runs, 2026-12-15"
---

# #119 A successful store Job is reaped with its log, so its principal line cannot be read afterwards

Every store Job logs the principal it obtained (`credentials: source=…
accessKeyID=… expires=…`, and for `aws` the STS role). `docs/BACKUP.md` points
at that line as the way to see which identity a Job used. A successful Job is
reaped at once (ADR-018: a pod object that names a PVC is a deletion lease), and
its log goes with it. During the real-platform runs the line could only be read
by following the pod's log while it ran.

Options: record the principal on the CR (`status` of SlapdBackup, SlapdRestore,
the prune's backup), which the Job already reports through its termination
message for other results; or emit an Event carrying it. Never a secret: the
line is already redacted to four characters of the key id.

Done: the principal of a completed backup, restore and prune can be read after
the Job is gone, and BACKUP.md points there.
