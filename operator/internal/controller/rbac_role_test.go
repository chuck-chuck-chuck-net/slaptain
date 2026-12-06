package controller

import (
	"os"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// TestGeneratedRoleGrantsNoSecretDelete reads the role controller-gen writes
// from the +kubebuilder:rbac markers and asserts it grants no delete on
// Secrets (ADR-053 decision 5). The chart renders its ClusterRole from a copy
// of this file, which `make verify-generated` keeps identical, so this covers
// the role a user installs.
func TestGeneratedRoleGrantsNoSecretDelete(t *testing.T) {
	const verbDelete = "delete"
	forbidden := []string{verbDelete, "deletecollection", rbacv1.VerbAll}
	raw, err := os.ReadFile("../../config/rbac/role.yaml")
	if err != nil {
		t.Fatalf("read generated role: %v", err)
	}
	var role rbacv1.ClusterRole
	if err := yaml.Unmarshal(raw, &role); err != nil {
		t.Fatalf("unmarshal generated role: %v", err)
	}
	if len(role.Rules) == 0 {
		t.Fatal("generated role has no rules; the assertion below would pass vacuously")
	}
	for i, rule := range role.Rules {
		coreGroup := slices.Contains(rule.APIGroups, "") || slices.Contains(rule.APIGroups, rbacv1.APIGroupAll)
		secrets := slices.Contains(rule.Resources, "secrets") || slices.Contains(rule.Resources, rbacv1.ResourceAll)
		if !coreGroup || !secrets {
			continue
		}
		for _, verb := range rule.Verbs {
			if slices.Contains(forbidden, verb) {
				t.Errorf("rule %d (resources %v) grants %q on Secrets", i, rule.Resources, verb)
			}
		}
	}
}
