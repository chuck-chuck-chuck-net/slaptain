---
id: 8
title: "The operator writes and checks `{SSHA}` verifiers — move them to a KDF"
state: open
labels: []
created: 2026-10-17
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #8 The operator writes and checks `{SSHA}` verifiers — move them to a KDF

Two places hash or verify a password as `{SSHA}` (salted SHA-1), and CodeQL
reports each as `go/weak-sensitive-data-hashing` (high):

- `generateSSHAHash` (`internal/controller/slapddatabase_controller.go`) — every
  verifier the operator writes: the data database's `olcRootPW` and the
  node-local identity (ADR-027);
- `sshaMatches` (`internal/controller/authdb.go`) — checks the node-local
  identity's stored verifier against the Secret to decide whether to rewrite it.

(A third, the restore preflight's check against a `replication-pw-hash` stamped
on the backup object, was removed with ADR-027 step 4.)

`{SSHA}` is not wrong today: it is a scheme slapd verifies natively and the
documented default of `spec.ldap.passwordHash` (ADR-024), and the secrets the
operator generates are 24 to 32 random bytes, far beyond any brute force. It is
weak for a password a person chose, which ADR-027 rotation now allows.

The forward fix is a key-derivation scheme slapd can verify. `{ARGON2}` is the
obvious candidate: the 2.7.1 images already ship slapd's `argon2` module (core
since 2.7), and `golang.org/x/crypto/argon2` produces the verifier. To decide:

- module loading: `argon2` must be loaded on every pod before any verifier in
  that scheme is written, including RO pods and the `-ol26` pair (check which
  argon2 module, if any, its Debian 2.6 build carries);
- backups: artifacts taken before the change carry an `{SSHA}` hash, so the
  preflight must keep verifying both schemes;
- the default: whether `spec.ldap.passwordHash` follows, an ADR-024 amendment.
  `docs/TUNING.md` still says slaptain does not ship an argon2 module; that is
  out of date for the 2.7.1 images.

The CodeQL alerts stay open until the scheme changes; they are not dismissed.
