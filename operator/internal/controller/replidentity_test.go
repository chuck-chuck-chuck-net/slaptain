/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"strings"
	"testing"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-027: everything that authenticates on the replication path — syncrepl
// stanzas, the ACL grants and olcLimits that let the bound identity actually
// read, and the operator's CSN monitoring — names the node-local identity
// cn=repl-<db>,cn=slaptain-auth, and nothing else.
//
// Migration step 4 retired the replicated-tree entry cn=replication,<suffix>:
// the operator no longer creates it and no longer grants it anything. Several
// tests below exist to fail if a grant to it comes back — an ungranted entry
// is inert, a granted one is a credential that rotating the Secret does not
// revoke (it is create-only and lives in replicated data).

const testExampleDBIdentity = "cn=repl-example-db,cn=slaptain-auth"

func TestReplicationBindDN(t *testing.T) {
	for _, c := range []struct{ dbName, want string }{
		{testDBName, testExampleDBIdentity},
		{testDefaultDB, "cn=repl-default,cn=slaptain-auth"},
	} {
		if got := replicationBindDN(c.dbName); got != c.want {
			t.Errorf("replicationBindDN(%q) = %q, want %q", c.dbName, got, c.want)
		}
	}
}

// Drift guard: the controller's notion of the bind identity must be the API
// package's, not a parallel spelling that can wander away from it.
func TestReplicationBindDNMatchesAPI(t *testing.T) {
	if got, want := replicationBindDN(testDBName), ldapv1alpha1.AuthIdentityDN(testDBName); got != want {
		t.Errorf("replicationBindDN = %q, API AuthIdentityDN = %q", got, want)
	}
}

// The data database's operator-owned grant: the node-local identity reads; the
// rule ends in `by * break` so the user's own spec.acls still see the request.
func TestReplicationACLGrantsOnlyNodeLocalIdentity(t *testing.T) {
	got := replicationACL("example-db")
	want := `to * by dn.exact="` + testExampleDBIdentity + `" read by * break`
	if got != want {
		t.Errorf("replicationACL =\n  %q\nwant\n  %q", got, want)
	}
	if strings.Contains(got, "cn=replication,") {
		t.Errorf("the retired cn=replication,<suffix> identity must not be granted (ADR-027 step 4):\n  %q", got)
	}
}

// The journal's grant (ADR-020): the same single identity, and the rule ends in
// `by * none`, because nothing else may read a change journal at all.
func TestAccesslogACLGrantsOnlyNodeLocalIdentity(t *testing.T) {
	got := accesslogACL(testDBName)
	want := `to * by dn.exact="` + testExampleDBIdentity + `" read by * none`
	if got != want {
		t.Errorf("accesslogACL =\n  %q\nwant\n  %q", got, want)
	}
}

// ADR-020's 2026-09-12 amendment: the ACL says WHO may read, olcLimits says HOW
// MUCH. One identity granted, one exemption — a second value would select an
// identity nothing grants.
func TestReplicationLimitsCoverOnlyNodeLocalIdentity(t *testing.T) {
	got := replicationLimits(testDBName)
	want := []string{`dn.exact="` + testExampleDBIdentity + `" ` +
		`time.soft=unlimited time.hard=unlimited size.soft=unlimited size.hard=unlimited`}
	if len(got) != len(want) || got[0] != want[0] {
		t.Errorf("replicationLimits =\n  %q\nwant\n  %q", got, want)
	}
}

// The operator's CSN monitoring of its OWN pods (ADR-008) binds as the
// node-local identity alone. A cross-site peer is read as the identity its
// stanza presents — see TestPeerCSNIdentity — never as a guessed DN.
func TestCSNBindDNsAreNodeLocalOnly(t *testing.T) {
	got := csnBindDNs(testDBName)
	want := []string{testExampleDBIdentity}
	if len(got) != len(want) || got[0] != want[0] {
		t.Errorf("csnBindDNs = %q, want %q", got, want)
	}
}

// An external peer's contextCSN is read as the SAME identity this cluster's
// stanza for that peer binds as (externalBindIdentity): the derived node-local
// DN with the database's password by default, and the peer's own bindDN and
// password when set — the ADR-011 foreign-source case. Before ADR-027 step 4
// the monitor guessed cn=replication,<suffix> with the LOCAL password, which
// read a legacy source only when the two passwords happened to match.
func TestPeerCSNIdentity(t *testing.T) {
	db := databaseCSNInfo{name: testDBName, suffix: testSuffix,
		bindDNs: csnBindDNs(testDBName), bindPW: "local-pw"}

	t.Run("no override: the derived node-local identity, local password", func(t *testing.T) {
		ep := &ldapv1alpha1.ExternalPeer{Name: "site-2"}
		dns, pw := peerCSNIdentity(ep, "", db)
		if len(dns) != 1 || dns[0] != testExampleDBIdentity || pw != "local-pw" {
			t.Errorf("peerCSNIdentity = %q / %q", dns, pw)
		}
	})
	t.Run("override: the peer's bindDN and the peer's password", func(t *testing.T) {
		ep := &ldapv1alpha1.ExternalPeer{Name: "legacy", BindDN: "cn=replication,dc=legacy,dc=net",
			BindPasswordSecretName: "legacy-pw"}
		dns, pw := peerCSNIdentity(ep, "peer-pw", db)
		if len(dns) != 1 || dns[0] != "cn=replication,dc=legacy,dc=net" || pw != "peer-pw" {
			t.Errorf("peerCSNIdentity = %q / %q", dns, pw)
		}
	})
}
