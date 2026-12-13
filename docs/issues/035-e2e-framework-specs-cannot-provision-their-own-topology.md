---
id: 35
title: "e2e framework: specs cannot provision their own topology"
state: open
labels: []
created: 2026-08-25
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #35 e2e framework: specs cannot provision their own topology

**What:** the Go e2e suite cannot stand up the environment it runs against. The
primary fixture — namespace, operator install, TLS, NodePort services, node
access IPs, cross-site kubeconfigs, versitygw — is provisioned by
`tests/e2e.sh` before `go test` starts, and `BeforeSuite` simply assumes it is
there. Specs *can* create `SlapdCluster` CRs (`restore_test.go`,
`restore_inplace_test.go`, `restore_replication_test.go` each do), but there is
no framework for "give me a cluster with topology X, reachable, with
credentials": every such spec hand-rolls the same boilerplate — clone images and
pull secrets from the source cluster, mirror the suffix, expose a NodePort,
read the generated password, wait for readiness — and depends on `E2E_NODE_IP`
being exported by the shell.

**Why it matters:** any behaviour that only appears in a *particular topology*
is effectively untestable without either bending the shared fixture or
duplicating that boilerplate again. It is why the whole suite leans on one
shared, mutable `slapd` cluster that ~15 specs read from and three actively
damage, and why cross-spec interference is a recurring failure mode (see the
`FAIL_FAST` / `E2E_SEED` knobs added for exactly this reason).

**Why deferred:** it is a refactor of the test framework, not a change to the
product, and doing it inline inside feature work would bury it. It wants a
deliberate design pass: what a "cluster fixture" helper looks like, whether
`e2e.sh` shrinks to bootstrapping only the operator and the S3 target, and how
per-topology fixtures are torn down without leaking PVCs.

**How:** introduce a fixture helper that provisions a `SlapdCluster` +
`SlapdDatabase` of a requested shape (replica count, replication on/off,
external peers or none, TLS or not), exposes it, returns a connected client, and
registers its own cleanup. Port the three existing hand-rolled cases onto it
first — they are the specification for what the helper must do.

## 2026-09-14: the `cleanupPolicy` spec is the newest instance, and it cost a run

`cleanup_policy_test.go` (ADR-005 coverage, landed today) needed three
throwaway `SlapdDatabase`s and had nowhere to put them, so it creates them on
the **shared** `slapd` fixture. Two concrete taxes followed, both of which a
fixture helper would have removed:

- **Cost:** every create and delete changed the StatefulSet's `DATABASE_DIRS`
  and rolled the cluster (ADR-013's accepted wart). The container paid that four
  times — ~8-10 minutes of a suite that otherwise runs in ~13. *Removed
  2026-09-28: the list moved off the pod template (ADR-013's second amendment
  that day), so the container now rolls nothing. The argument for the fixture
  helper stands on its other leg — the shared cluster is still shared.*
- **A wrong-tree failure that only a live run could catch:** the fixtures were
  first written with suffixes *under* the shared fixture's own suffix
  (`dc=cleanupdel,dc=example,dc=org` under `dc=example,dc=org`). slapd refuses a
  database whose naming context is already served by a preceding one
  (LDAP 80, "already served by a preceding mdb database"), so the databases
  could never be created and `BeforeAll` timed out after 8 minutes. The spec was
  red — for the wrong reason. A helper that owns its own cluster would have
  given the spec its own naming-context namespace and made the collision
  impossible rather than merely detectable.

Reading for whoever picks this up: the collision is *not* a slaptain rule, it is
slapd's — any fixture that invents a suffix on a shared cluster has to pick a
tree no existing database serves.

## 2026-09-15: and the restore specs pay it as a timing coupling

The restore specs read the shared fixture's DIT (their artifact is a slapcat of
it) and time the restore machine against it, so `E2E_SCALE=1` — which inflates
that fixture to 1200+ entries and, more importantly, the operator's per-tick
workload — changed how long their waits needed to be. Their fixed 8-minute
budgets failed a restore that was still progressing. Fixed spec-side by waiting
on progress instead (see "e2e needs a liveness assertion class"), but the
coupling itself is this entry's: a spec that owned its own small cluster would
not have had its budget moved by an unrelated spec's write volume.

## 2026-09-15: and teardown could not see what the specs had created

A three-site run deadlocked in `./tests/e2e.sh teardown`. An earlier suite's
in-place restore spec had failed and kept its evidence by design
(`E2E_KEEP_ON_FAILURE`), leaving a spec-created `SlapdCluster` + `SlapdDatabase`
standing — and therefore a running pod. Teardown deleted the resources *it* had
created, then ran `kubectl delete pvc --all`; a pod object naming a PVC is a
deletion lease on it (ADR-018), so those PVCs went `Terminating` and stayed
there, the namespace never drained, and — the context loop being serial — the
other two sites were never torn down at all.

The ordering fix landed in `tests/e2e.sh` (owners before storage, by `--all`
rather than by fixture name; bounded waits; a loud line naming any leftover it
destroys). But the *cause* is this entry's: teardown has no inventory of what
the specs provisioned, because provisioning is hand-rolled per spec. A fixture
helper that registered its own cleanup would have removed both the debris and
teardown's need to guess at it — the `--all` sweep is a safety net over an
unknown set, not knowledge of it. Note the second-order cost too: the sweep now
deletes kept-on-failure evidence that somebody may have wanted, which is the
right default for a teardown but a worse trade than never needing the sweep.
