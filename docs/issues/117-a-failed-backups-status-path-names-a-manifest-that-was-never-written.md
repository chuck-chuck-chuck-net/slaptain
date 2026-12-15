---
id: 117
title: "A failed backup's status.path names a manifest that was never written"
state: open
labels: [kind::bug, area::backup]
created: 2026-12-15
source: "#109 real-platform runs, 2026-12-15"
---

# #117 A failed backup's status.path names a manifest that was never written

Observed: backups whose upload Job failed before writing anything (credentials
not obtainable, an upload refused with 403) end `Failed` with `status.path` set
to `<prefix>/<cluster>/<db>/<ts>/manifest.json`. No object exists under that
prefix. The field reads as "where the backup is", and on a failed backup it
names nothing.

Fix, to be decided: set `status.path` only when the Job reports the manifest
written, or document it as "where the backup would be". Prune and restore read
`status.path` only on `Completed` backups (to be confirmed in the code), so
this is a misleading record, not a wrong action.

Done: a failed backup's status no longer names a set that does not exist, or the
field's documentation says what it means on `Failed`; a test either way.
