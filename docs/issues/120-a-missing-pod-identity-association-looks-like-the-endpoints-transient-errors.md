---
id: 120
title: "A missing pod-identity association looks like the endpoint's transient errors"
state: open
labels: [kind::design, area::backup]
created: 2026-12-15
source: "#109 real-platform runs, 2026-12-15"
---

# #120 A missing pod-identity association looks like the endpoint's transient errors

With `credentialsSource: huawei-cce-pod-identity`, a pod whose ServiceAccount
has no pod-identity association but which carries the injection label gets the
endpoint variables injected, and the endpoint answers every request with
`HTTP 500` ("failed to get cce credentials"). The provider retries 500s (the
endpoint has transient ones), so the Job fails only after five attempts, with a
message that reads like a platform outage:

    huawei-cce-pod-identity: 5 attempts: retryable: http://169.254.170.23:3230/v1/credentials
    answered HTTP 500: failed to get cce credentials, err:

A missing label is reported clearly (`HC_CONTAINER_CREDENTIALS_FULL_URI is not
set; …`); a missing association is not.

Fix: when every attempt answered 500, the final error says that a persistent
500 most often means the ServiceAccount has no pod-identity association, and
names the ServiceAccount. BACKUP.md says the same in the source's section.

Done: the exhausted-retries error names the likely cause and the ServiceAccount,
with a unit test against a fake endpoint that always answers 500.
