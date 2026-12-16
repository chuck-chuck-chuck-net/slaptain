---
id: 121
title: "A config-admin bind on a read-only pod fails when StartTLS follows a search on the same connection"
state: closed
closed: 2026-12-16
resolution: "9f69a0d (PR #88): config-admin binds over ldaps; ADR-058 amendment 2026-12-15"
labels: [kind::bug]
created: 2026-12-15
source: "CI e2e (smoke) on PR #87, 2026-12-15"
---

# #121 A config-admin bind on a read-only pod fails when StartTLS follows a search on the same connection

## Problem

On a TLS cluster the e2e suite must not bind as `cn=admin,cn=config` in
plaintext (ADR-058). Since the enforcement amendment it upgraded the connection
with StartTLS just before that bind, because the per-pod NodePort Services
carried only port 1024. The read-only pods' dial helper (`dialReadOnlyPodLDAP`
→ `retryConnectLDAP`) binds as the data admin and searches the rootDSE before
it returns the connection, so on those pods StartTLS was not the connection's
first operation.

## Evidence

Two CI runs of `e2e (smoke)` on PR #87 failed the same spec,
`spec.tuning.writeTimeout converges live` (83 of 84 specs green in each, with a
different random order each time), in `forEachPodConfigConn` on
`slapd-readonly-0`:

    StartTLS before the cn=config admin bind: LDAP Result Code 1
    "Operations Error": cannot start TLS when operations are outstanding

A third run, earlier the same day, passed. slapd refuses StartTLS while it
counts another operation on the connection as outstanding; the read-write
pods' config binds dial afresh and never failed. The exact window inside slapd
was not reproduced: the fix removes the upgrade, not the window.

## Fix

TLS from the first byte, as the operator does (ADR-058 amendment 2026-12-15).
Every per-pod NodePort Service gets an `ldaps` port (636 → 1025, NodePorts
30420+ RW, 30430+ RO; the Services a spec creates are auto-assigned and
registered). Config-admin binds on a TLS cluster dial `ldaps://` (`dialAs`),
and `bindAs` refuses a config-admin bind on a connection that is not TLS. The
control-channel spec keeps StartTLS covered, as the first operation on a fresh
connection.

## Done

`e2e (smoke)` green on the fix's pull request, with the control-channel spec
passing both legs.
