---
id: 45
title: "An unhealthy pod blocks its own replacement, so a bad image change is a one-way door"
state: closed
closed: 2026-12-16
resolution: "decided: report through standard Kubernetes signals, no healing; recovery documented (ADR-041 amendment 2026-12-16)"
labels: [kind::design, area::operator]
milestone: "first production deployment"
created: 2026-10-23
source: "docs/BACKLOG.md, split into this directory on 2026-12-13"
---

# #45 An unhealthy pod blocks its own replacement, so a bad image change is a one-way door

Found 2026-10-23 while measuring ADR-041's case, and it is the half that
ADR-041 deliberately does NOT fix.

Apply a bad image (wrong LMDB format, a tag that does not exist, anything that
stops the pod reaching Ready) and the StatefulSet rolls it. Then correct the
spec. The template updates — and **the pod stays on the old image**. Under
`podManagementPolicy: OrderedReady` the controller will not replace a pod that
is not Ready, so the broken pod blocks the very update that would fix it.

Measured: `storageFormat` put back to the correct value, StatefulSet template
confirmed back on the 2.7 image, pod still running the `-ol26` image through
five restarts with no progress. `kubectl delete pod slapd-2` recovered it in
under 15 s with both databases intact.

So the user reaches this with one CR edit and cannot leave it with another.
ADR-041's preflight makes the state much harder to ENTER; nothing makes it
easier to LEAVE, and the format mismatch is only one of the ways in.

**Why it is not obviously the operator's to fix.** Deleting a user's pod is a
destructive act on state the operator did not create, and "the pod is not Ready
and its image differs from the template" is also true, transiently, during
every normal roll. A fix has to distinguish "mid-roll" from "wedged", and the
honest signal for that is time plus restart count, which is a heuristic.

Shape of a fix, in increasing order of nerve:

1. **Say so.** A condition naming the pod, its image, the template's image, and
   the fact that correcting the spec will not move it — with the
   `kubectl delete pod` escape. Pure observability, no new risk, and it closes
   the gap between "the operator knows" and "the user knows".
2. **Offer it.** An explicit, imperative, one-shot request (the
   `SlapdRollingReplace`/`SlapdRestore` shape) that carries the human's
   assertion and does the delete.
3. **Do it.** Automatically delete a pod that is crashlooping on a stale
   revision past some threshold. Needs the heuristic above to be right, and
   gets it wrong during a slow image pull.

1 is clearly worth building and is a small amount of work. 2 fits the existing
pattern. 3 wants evidence nobody has.

Documented meanwhile in `docs/OPENLDAP-VERSIONS.md`, which now tells the reader
that correcting the spec is necessary but not sufficient.

## Decision (2026-12-16): report, do not heal

slaptain keeps Kubernetes' StatefulSet behaviour for a pod that never becomes
Ready after an image change: the roll halts at that pod, the rest of the fleet
keeps serving, and correcting the spec does not replace it. The operator deletes
nothing and copies nothing; the recovery is the one Kubernetes documents for a
forced rollback, `kubectl delete pod`, in `docs/OPENLDAP-VERSIONS.md`.

What reports it is already there:

- on the SlapdCluster: `phase: Degraded`, `readyReplicas` one short,
  `PodsResponsive=False` naming the pod;
- the reason is the pod's own: `kubectl describe pod` shows the kubelet's
  `ImagePullBackOff`, `CrashLoopBackOff` or the init container's exit;
- with the monitoring stack in `monitoring/`, the default kubernetes-mixin
  alerts fire on it: `KubeContainerWaiting` (the waiting reason as a label),
  `KubePodCrashLooping`, `KubeStatefulSetUpdateNotRolledOut`. Read from the rules
  deployed on a lab cluster.

**Compared with eleven other operators (source read 2026-12-16):** none copies
the kubelet's reason into a status condition. Only the two Percona operators
copy its message, as free text; CloudNativePG, Zalando, mariadb-operator, Crunchy
PGO, Strimzi, cass-operator, ECK, RabbitMQ and MongoDB Community report a ready
count or a generic phase. Freeing the pod after a revert splits them: Crunchy,
ECK, Strimzi, Zalando, Percona XtraDB and cass-operator do it, each because it
replaces pods itself (`OnDelete` or no StatefulSet) or runs `Parallel`; the rule
they share is "outdated and not Ready: delete". CloudNativePG, mariadb-operator
and Percona MongoDB gate their roll on every pod being Ready and stay stuck like
a StatefulSet; MongoDB Community runs the same `OrderedReady` StatefulSet as we
do. Healing would mean taking pod replacement over from the StatefulSet, which
slaptain's bootstrap sequencing relies on; reporting the reason as a condition
would be a status surface no comparable operator has.

Options 1 to 3 above are therefore not built. #110 (the format check) is
separate: it improves the message for one cause and is decided on its own.
