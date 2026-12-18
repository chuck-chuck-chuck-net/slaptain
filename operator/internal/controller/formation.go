package controller

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// clusterPhase is the phase a cluster's read-write ready count gives it
// (ADR-061). Bootstrapping is the state before the cluster formed; once it has,
// a cluster short of Ready pods is Degraded, also at zero, because it is not
// starting up — it is down.
func clusterPhase(formed bool, ready, desired int32) ldapv1alpha1.SlapdClusterPhase {
	switch {
	case ready >= desired:
		return ldapv1alpha1.PhaseRunning
	case ready == 0 && !formed:
		return ldapv1alpha1.PhaseBootstrapping
	default:
		return ldapv1alpha1.PhaseDegraded
	}
}

// formationFieldManager owns status.formedAt and nothing else. The main status
// apply (applyStatus, under fieldManager) never carries the field, and
// server-side apply removes a field only for the manager that owned it, so a
// main apply built from a read older than the formation write cannot drop it
// (ADR-061 decision 1).
const formationFieldManager = "slaptain-formation"

// shouldMarkFormed reports whether this pass records the cluster's formation:
// the record is unset and every desired read-write pod is Ready.
func shouldMarkFormed(status *ldapv1alpha1.SlapdClusterStatus, ready, desired int32) bool {
	return status.FormedAt == nil && ready >= desired
}

// markFormed writes status.formedAt once, on the first pass that sees the
// read-write fleet whole (ADR-061). The cached read this pass started from may
// predate an earlier write, so the field is re-read uncached first; if it is
// still unset, a status patch carrying only formedAt is applied under
// formationFieldManager. Either way sc.Status.FormedAt is set in memory, so
// this pass's phase reads it.
//
// Nothing acts on the record but the phase: it is never an input to a write.
// A nil APIReader records nothing, which leaves the phase as it was before the
// record existed.
func (r *SlapdClusterReconciler) markFormed(ctx context.Context, sc *ldapv1alpha1.SlapdCluster, ready, desired int32) error {
	if !shouldMarkFormed(&sc.Status, ready, desired) || r.APIReader == nil {
		return nil
	}
	fresh := &ldapv1alpha1.SlapdCluster{}
	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(sc), fresh); err != nil {
		return client.IgnoreNotFound(err)
	}
	if fresh.Status.FormedAt != nil {
		sc.Status.FormedAt = fresh.Status.FormedAt
		return nil
	}
	now := metav1.Now()
	patch := &ldapv1alpha1.SlapdCluster{
		APIVersion: ldapv1alpha1.GroupVersion.String(),
		Kind:       "SlapdCluster",
		Name:       sc.Name,
		Namespace:  sc.Namespace,
	}
	patch.Status.FormedAt = &now
	ac, err := applyConfiguration(patch)
	if err != nil {
		return err
	}
	if err := r.Status().Apply(ctx, ac, client.FieldOwner(formationFieldManager)); err != nil {
		return client.IgnoreNotFound(err)
	}
	sc.Status.FormedAt = &now
	return nil
}
