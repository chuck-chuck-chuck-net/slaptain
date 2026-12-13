---
id: 110
title: "ADR-041's volume-format check is accepted and not built"
state: open
labels: [kind::design, area::images]
milestone: "first production deployment"
created: 2026-12-13
source: "an adoption review of v0.6.0"
---

# #110 ADR-041's volume-format check is accepted and not built

ADR-041 (accepted 2026-10-23) decides that the init container reads each
`data.mdb`'s LMDB meta page before slapd starts, refuses only a certain format
mismatch, and records every other reading, so that a 2.6 image on a 2.7 volume
fails with "this volume is LMDB format X, this image reads Y" instead of slapd's
`MDB_INVALID … Restore from backup!` on a healthy volume. Nothing of it exists:
the init container's scripts (`images/openldap/init/`) contain no format reader,
and no image build derives its own format version.

It is the "say so when a pod is stuck on a bad image" part of making an operator
upgrade safe; #65 (an operator upgrade rolls every pod) and #45 (an unhealthy pod
blocks its own replacement) are the other two, and ADR-041 says explicitly that
it does not fix #45.

**The instrument is ADR-041's** (settled 2026-12-13, #108 item 3). ADR-040's
2026-10-23 amendment recorded `slaptest` without `-u` as "the first proposal";
ADR-041 considered it and rejected it as the mechanism, because it answers
whether a volume opens, not why not, relays back-mdb's misleading message, and
creates an environment on a fresh volume. ADR-040 now carries a pointer.

Done when: the init container refuses a certain mismatch with a message naming
both formats and records the other three readings; the image build derives its
format version from behaviour (ADR-041's gate); e2e puts a 2.6 image on a 2.7
volume and sees the refusal, red first against today's images.
