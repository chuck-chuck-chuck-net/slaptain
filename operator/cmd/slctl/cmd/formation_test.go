package cmd

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// A formed cluster short of pods is Degraded (ADR-061). Whether it formed is
// read from status.formedAt and reported as information; the phase is not
// evidence about the bootstrap, so no check may warn or fail on it.
func TestRunChecksNoBootstrapVerdictFromPhase(t *testing.T) {
	sc := &ldapv1alpha1.SlapdCluster{}
	sc.Spec.Replicas = 1
	sc.Status.Phase = ldapv1alpha1.PhaseDegraded
	sc.Status.FormedAt = &metav1.Time{Time: time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)}
	for _, c := range runChecks(sc, nil, nil, nil) {
		if c.Name == "bootstrap" {
			t.Errorf("check %q = %s (%s): formation is information, not a check", c.Name, c.Status, c.Detail)
		}
	}
}

func TestFormationLine(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	formed := &metav1.Time{Time: time.Date(2026, 12, 17, 10, 30, 0, 0, cet)}
	if got, want := formationLine(formed), "formed 2026-12-17T09:30:00Z"; got != want {
		t.Errorf("formationLine(set) = %q, want %q", got, want)
	}
	if got, want := formationLine(nil), "not yet formed"; got != want {
		t.Errorf("formationLine(nil) = %q, want %q", got, want)
	}
}
