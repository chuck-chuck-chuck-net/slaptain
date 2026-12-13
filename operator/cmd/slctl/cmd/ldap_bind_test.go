package cmd

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// A cluster can exist with no SlapdDatabase at all — a fresh SlapdCluster, or
// one whose databases have not been applied yet — and cn=config is exactly
// what you want to read then. Only the bind identities that are DEFINED by a
// database (its rootDN, its credentials Secret, its suffix) need one.
func TestBindNeedsDatabase(t *testing.T) {
	cases := []struct {
		name string
		f    ldapTargetFlags
		want bool
	}{
		{"default (admin)", ldapTargetFlags{}, true},
		{identAdmin, ldapTargetFlags{as: identAdmin}, true},
		{identReplication, ldapTargetFlags{as: identReplication}, true},
		{identConfig, ldapTargetFlags{as: identConfig}, false},
		{"anonymous", ldapTargetFlags{anonymous: true}, false},
		{"anonymous wins over admin", ldapTargetFlags{as: identAdmin, anonymous: true}, false},
		{"literal full DN", ldapTargetFlags{as: configAdminDN}, false},
		{"literal DN with trailing comma", ldapTargetFlags{as: "cn=someone,ou=People,"}, true},
		{"literal short form", ldapTargetFlags{as: "someone"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bindNeedsDatabase(&tc.f); got != tc.want {
				t.Fatalf("bindNeedsDatabase(%+v) = %v, want %v", tc.f, got, tc.want)
			}
		})
	}
}

// resolveBind must survive a nil database for the identities that do not need
// one — that is the whole point of making the lookup conditional.
func TestResolveBindWithoutDatabase(t *testing.T) {
	coreClient := fake.NewSimpleClientset(&corev1.Secret{
		Name: "slapd-config-password", Namespace: testNamespace,
		Data: map[string][]byte{"root-password": []byte("s3cret")},
	})
	sc := &ldapv1alpha1.SlapdCluster{Name: testClusterName, Namespace: testNamespace}

	t.Run(identConfig, func(t *testing.T) {
		dn, pw, err := resolveBind(context.Background(), coreClient, testNamespace, sc, nil,
			&ldapTargetFlags{as: identConfig})
		if err != nil {
			t.Fatalf("resolveBind: %v", err)
		}
		if dn != configAdminDN || pw != "s3cret" {
			t.Fatalf("got (%q, %q), want (cn=admin,cn=config, s3cret)", dn, pw)
		}
	})

	t.Run("anonymous", func(t *testing.T) {
		dn, pw, err := resolveBind(context.Background(), coreClient, testNamespace, sc, nil,
			&ldapTargetFlags{anonymous: true})
		if err != nil {
			t.Fatalf("resolveBind: %v", err)
		}
		if dn != "" || pw != "" {
			t.Fatalf("got (%q, %q), want empty bind", dn, pw)
		}
	})

	t.Run("literal full DN", func(t *testing.T) {
		dn, _, err := resolveBind(context.Background(), coreClient, testNamespace, sc, nil,
			&ldapTargetFlags{as: "cn=monitor,cn=config", password: "pw"})
		if err != nil {
			t.Fatalf("resolveBind: %v", err)
		}
		if dn != "cn=monitor,cn=config" {
			t.Fatalf("got %q, want cn=monitor,cn=config", dn)
		}
	})
}

// --as replication binds as the identity replication actually uses: the
// database's node-local entry in the per-pod auth database (ADR-027), with the
// password from its credentials Secret. The replicated-tree cn=replication,
// <suffix> was retired at ADR-027 step 4 — ungranted, it would bind and then
// read nothing, which reads exactly like an empty directory.
func TestResolveBindReplicationIsNodeLocal(t *testing.T) {
	db := &ldapv1alpha1.SlapdDatabase{Name: "example-db", Namespace: testNamespace}
	db.Spec.Suffix = "dc=example,dc=org"
	coreClient := fake.NewSimpleClientset(&corev1.Secret{
		Name: dbCredentialsSecret(db), Namespace: testNamespace,
		Data: map[string][]byte{"replication-password": []byte("r3pl")},
	})
	sc := &ldapv1alpha1.SlapdCluster{Name: testClusterName, Namespace: testNamespace}

	dn, pw, err := resolveBind(context.Background(), coreClient, testNamespace, sc, db,
		&ldapTargetFlags{as: identReplication})
	if err != nil {
		t.Fatalf("resolveBind: %v", err)
	}
	if want := ldapv1alpha1.AuthIdentityDN("example-db"); dn != want || pw != "r3pl" {
		t.Fatalf("got (%q, %q), want (%q, r3pl)", dn, pw, want)
	}
}

// On a TLS cluster slapd refuses a plaintext bind as the cn=config admin
// (ADR-058), so slctl takes ldaps for that identity without being asked. Every
// other identity keeps the scheme the user chose; --ldaps still forces it.
func TestUseLDAPS(t *testing.T) {
	cases := []struct {
		name     string
		explicit bool
		tlsOn    bool
		bindDN   string
		want     bool
	}{
		{"config admin, TLS cluster", false, true, "cn=admin,cn=config", true},
		{"config admin, spelled differently", false, true, "CN=Admin, cn=CONFIG", true},
		{"config admin, plaintext cluster", false, false, "cn=admin,cn=config", false},
		{"data admin, TLS cluster", false, true, "cn=admin,dc=example,dc=org", false},
		{"anonymous, TLS cluster", false, true, "", false},
		{"--ldaps, plaintext cluster", true, false, "cn=admin,dc=example,dc=org", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := useLDAPS(tc.explicit, tc.tlsOn, tc.bindDN); got != tc.want {
				t.Fatalf("useLDAPS(%v, %v, %q) = %v, want %v", tc.explicit, tc.tlsOn, tc.bindDN, got, tc.want)
			}
		})
	}
}
