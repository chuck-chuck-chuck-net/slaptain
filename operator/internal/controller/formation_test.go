package controller

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// TestClusterPhase pins ADR-061's table: Bootstrapping only before the cluster
// formed; afterwards a cluster short of Ready pods is Degraded, also at zero.
func TestClusterPhase(t *testing.T) {
	cases := []struct {
		name           string
		formed         bool
		ready, desired int32
		want           ldapv1alpha1.SlapdClusterPhase
	}{
		{"never formed, 0 ready", false, 0, 3, ldapv1alpha1.PhaseBootstrapping},
		{"never formed, some ready", false, 2, 3, ldapv1alpha1.PhaseDegraded},
		{"formed, 0 ready", true, 0, 3, ldapv1alpha1.PhaseDegraded},
		{"formed, one pod, 0 ready", true, 0, 1, ldapv1alpha1.PhaseDegraded},
		{"formed, some ready", true, 1, 3, ldapv1alpha1.PhaseDegraded},
		{"never formed, all ready", false, 3, 3, ldapv1alpha1.PhaseRunning},
		{"formed, all ready", true, 3, 3, ldapv1alpha1.PhaseRunning},
		{"formed, more ready than desired", true, 4, 3, ldapv1alpha1.PhaseRunning},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := clusterPhase(c.formed, c.ready, c.desired); got != c.want {
				t.Errorf("clusterPhase(formed=%v, ready=%d, desired=%d) = %s, want %s",
					c.formed, c.ready, c.desired, got, c.want)
			}
		})
	}
}

// TestShouldMarkFormed: the record is written once, on the first pass that
// sees every desired read-write pod Ready, and never again.
func TestShouldMarkFormed(t *testing.T) {
	formed := metav1.Now()
	cases := []struct {
		name           string
		formedAt       *metav1.Time
		ready, desired int32
		want           bool
	}{
		{"unset and full", nil, 3, 3, true},
		{"unset and more than full", nil, 4, 3, true},
		{"unset and short", nil, 2, 3, false},
		{"unset and empty", nil, 0, 1, false},
		{"set and full", &formed, 3, 3, false},
		{"set and short", &formed, 0, 3, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status := &ldapv1alpha1.SlapdClusterStatus{FormedAt: c.formedAt}
			if got := shouldMarkFormed(status, c.ready, c.desired); got != c.want {
				t.Errorf("shouldMarkFormed(formedAt=%v, ready=%d, desired=%d) = %v, want %v",
					c.formedAt != nil, c.ready, c.desired, got, c.want)
			}
		})
	}
}

// TestSetTLSBlockedStatus: a pass the TLS gate holds goes through
// setReadyPhase in both branches (ADR-029 amendment 2026-12-17), so it writes
// Ready and reads the formation record like every other pass.
func TestSetTLSBlockedStatus(t *testing.T) {
	const noneOf3 = "0/3"
	formed := metav1.Now()
	sts := func(ready int32) *appsv1.StatefulSet {
		s := &appsv1.StatefulSet{}
		s.Status.Replicas, s.Status.ReadyReplicas = 3, ready
		return s
	}
	cases := []struct {
		name      string
		formedAt  *metav1.Time
		replicas  int32
		sts       *appsv1.StatefulSet
		wantPhase ldapv1alpha1.SlapdClusterPhase
		wantReady metav1.ConditionStatus
		wantMsg   string
	}{
		{"never formed, no StatefulSet", nil, 3, nil, ldapv1alpha1.PhaseBootstrapping, metav1.ConditionFalse, noneOf3},
		{"formed, no StatefulSet", &formed, 3, nil, ldapv1alpha1.PhaseDegraded, metav1.ConditionFalse, noneOf3},
		{"never formed, StatefulSet, 0 ready", nil, 3, sts(0), ldapv1alpha1.PhaseBootstrapping, metav1.ConditionFalse, noneOf3},
		{"formed, StatefulSet, 0 ready", &formed, 3, sts(0), ldapv1alpha1.PhaseDegraded, metav1.ConditionFalse, noneOf3},
		{"StatefulSet, some ready", &formed, 3, sts(2), ldapv1alpha1.PhaseDegraded, metav1.ConditionFalse, "2/3"},
		{"StatefulSet, all ready", &formed, 3, sts(3), ldapv1alpha1.PhaseRunning, metav1.ConditionTrue, "3/3"},
		// spec.replicas unset reads as one pod, as on the normal pass.
		{"replicas unset, one ready", nil, 0, sts(1), ldapv1alpha1.PhaseRunning, metav1.ConditionTrue, "1/1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sc := &ldapv1alpha1.SlapdCluster{}
			sc.Spec.Replicas = c.replicas
			sc.Spec.Replication.Enabled = true
			sc.Status.FormedAt = c.formedAt
			standingTrue(sc)
			setTLSBlockedStatus(sc, c.sts)
			// The gate dials no pod, so the CSN-derived conditions are
			// Unknown, never a verdict from before the gate closed (#122).
			for _, typ := range []string{podsResponsiveCondition, replicationConvergedCondition} {
				got := meta.FindStatusCondition(sc.Status.Conditions, typ)
				if got == nil || got.Status != metav1.ConditionUnknown || got.Reason != reasonNoPodsQueried ||
					!strings.Contains(got.Message, "TLS gate") {
					t.Errorf("%s = %+v, want Unknown/%s naming the TLS gate", typ, got, reasonNoPodsQueried)
				}
			}
			if sc.Status.Phase != c.wantPhase {
				t.Errorf("phase = %s, want %s", sc.Status.Phase, c.wantPhase)
			}
			ready := meta.FindStatusCondition(sc.Status.Conditions, conditionReady)
			if ready == nil {
				t.Fatalf("Ready condition not written")
			}
			if ready.Status != c.wantReady || !strings.HasPrefix(ready.Message, c.wantMsg) {
				t.Errorf("Ready = %s %q, want %s %q", ready.Status, ready.Message, c.wantReady, c.wantMsg)
			}
			if c.formedAt != sc.Status.FormedAt {
				t.Errorf("the gate changed formedAt")
			}
		})
	}
}

// standingTrue gives sc the CSN-derived conditions an earlier, healthy pass
// left behind.
func standingTrue(sc *ldapv1alpha1.SlapdCluster) {
	for _, typ := range []string{podsResponsiveCondition, replicationConvergedCondition} {
		meta.SetStatusCondition(&sc.Status.Conditions, metav1.Condition{
			Type: typ, Status: metav1.ConditionTrue, Reason: "FromAnEarlierPass",
		})
	}
}

// TestSetTLSBlockedStatusReplicationOff: without replication neither
// CSN-derived condition applies, on the gate's pass as on every other.
func TestSetTLSBlockedStatusReplicationOff(t *testing.T) {
	sc := &ldapv1alpha1.SlapdCluster{}
	sc.Spec.Replicas = 1
	standingTrue(sc)
	setTLSBlockedStatus(sc, nil)
	for _, typ := range []string{podsResponsiveCondition, replicationConvergedCondition} {
		if got := meta.FindStatusCondition(sc.Status.Conditions, typ); got != nil {
			t.Errorf("%s = %+v, want it absent with replication off", typ, got)
		}
	}
}
