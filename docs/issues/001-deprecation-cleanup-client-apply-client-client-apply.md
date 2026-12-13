---
id: 1
title: "Deprecation cleanup: `client.Apply` → `client.Client.Apply()` / `SubResource().Apply()`"
state: closed
closed: 2026-09-14
resolution: "DONE (2026-09-14)"
labels: []
created: 2026-06-08
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #1 Deprecation cleanup: `client.Apply` → `client.Client.Apply()` / `SubResource().Apply()`

All twelve package-level `client.Apply` call sites are migrated to
`client.Client.Apply()` (six object patches in `slapdcluster_controller.go`) and
`r.Status().Apply()` — i.e. `SubResource("status").Apply()` — (six status
patches across the cluster/restore, database, schema, backup and scheduled-backup
controllers). `SA1019` is 0; the two `ldap.Dial` → `ldap.DialURL` sites in
`slctl` went with it, being a literal substitution on a plaintext
`localhost:<port>` port-forward.

The new API takes a `runtime.ApplyConfiguration` rather than a typed object.
Generated apply configurations exist for the core kinds but not for our CRDs, so
the objects are adapted through `client.ApplyConfigurationFromUnstructured` by
the one `applyConfiguration()` helper in `internal/controller/apply.go`. Both
paths send `json.Marshal` of the payload as an `application/apply-patch+yaml`
body, and `apply_test.go` pins that the unstructured form marshals to the same
JSON as the typed object — so the field set recorded for each field manager is
unchanged, as are `FieldOwner` and `ForceOwnership` (both option types implement
`ApplyToApply` / `ApplyToSubResourceApply` identically).

The broader pre-existing lint debt this entry always excluded is paid down too
(2026-10-17, #17): the operator module is at zero golangci-lint findings under an
unchanged `.golangci.yml`, so the CI gate's whole-module fallback (taken when a PR
diff is too large for the API) no longer fails on debt a PR did not add.
