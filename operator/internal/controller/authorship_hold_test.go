/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// What a held data database serves (ADR-036 amendment of 2026-12-11,
// decisions 2 and 3): the hold clause first in olcAccess, so a peer's full
// refresh from a half-filled copy gets noSuchObject instead of an answer it
// would delete by; and olcDbNoSync off, so a refill commits durably.

// The literals the init container's offline stamp writes too. Spelled out
// here, not derived from the constants under test, so a change to either side
// fails a test instead of moving both (TestAuthorshipStampSpellsTheSameClause
// pins the Python side to the same literals).
const (
	usersRead = `to * by users read`

	wantHoldACL    = `to * by dn.children="cn=slaptain-auth" none by * break`
	wantDefaultACL = `to * by * read`
)

func TestAuthorshipHoldACLLiterals(t *testing.T) {
	if authorshipHoldACL != wantHoldACL {
		t.Errorf("authorshipHoldACL = %q, want %q", authorshipHoldACL, wantHoldACL)
	}
	if slapdDefaultReadACL != wantDefaultACL {
		t.Errorf("slapdDefaultReadACL = %q, want %q", slapdDefaultReadACL, wantDefaultACL)
	}
}

// authorshipHeld is the one predicate the clause and noSync follow: TRUE in
// peer mode. Consumer-only's TRUE is the mode, not a hold, and its pods run no
// syncprov, so they serve no refresh to anybody.
func TestAuthorshipHeld(t *testing.T) {
	for _, tc := range []struct {
		consumerOnly bool
		current      string
		want         bool
	}{
		{false, olcTrue, true},
		{false, "True", true},
		{false, olcFalse, false},
		{false, "", false},
		{true, olcTrue, false},
		{true, olcFalse, false},
	} {
		if got := authorshipHeld(tc.consumerOnly, tc.current); got != tc.want {
			t.Errorf("authorshipHeld(%v, %q) = %v, want %v", tc.consumerOnly, tc.current, got, tc.want)
		}
	}
}

func TestHeldAndUnheldACLs(t *testing.T) {
	user := []string{`to attrs=userPassword by self write by * auth`, usersRead}

	t.Run("the clause goes first, the declared list follows unchanged", func(t *testing.T) {
		want := append([]string{wantHoldACL}, user...)
		if got := heldACLs(user); !reflect.DeepEqual(got, want) {
			t.Errorf("heldACLs = %q, want %q", got, want)
		}
	})
	t.Run("an empty list gets slapd's default restated", func(t *testing.T) {
		// A database with any olcAccess clause loses be_dfltaccess (acl.c:199):
		// the clause alone would deny every identity but the rootDN.
		want := []string{wantHoldACL, wantDefaultACL}
		if got := heldACLs(nil); !reflect.DeepEqual(got, want) {
			t.Errorf("heldACLs(nil) = %q, want %q", got, want)
		}
	})
	t.Run("heldACLs does not alias its input", func(t *testing.T) {
		in := make([]string, 0, 8)
		in = append(in, user...)
		_ = heldACLs(in)
		if !reflect.DeepEqual(in, user) {
			t.Errorf("input modified: %q", in)
		}
	})
	t.Run("unheld reverses held", func(t *testing.T) {
		for _, base := range [][]string{nil, user, {wantDefaultACL, `to * by users write`}} {
			got := unheldACLs(heldACLs(base))
			if len(got) != len(base) || (len(base) > 0 && !reflect.DeepEqual(got, base)) {
				t.Errorf("unheldACLs(heldACLs(%q)) = %q", base, got)
			}
		}
	})
	t.Run("a list without the clause is left as it is", func(t *testing.T) {
		in := []string{wantDefaultACL}
		if got := unheldACLs(in); !reflect.DeepEqual(got, in) {
			t.Errorf("unheldACLs(%q) = %q", in, got)
		}
	})
}

// applyACLs REPLACES the whole list. A desired list without the clause while
// the database is held strips it on the next pass: the likeliest defect of
// this change, and the first of these cases.
func TestDesiredDataACLs(t *testing.T) {
	user := []string{usersRead}
	declared := append([]string{replicationACL("db")}, user...)
	// Spelled out rather than heldACLs(...): the expectation must not move
	// with the function under test.
	held := append([]string{wantHoldACL}, declared...)
	heldUser := append([]string{wantHoldACL}, user...)
	prefixed := func(vals []string) []string {
		out := make([]string, len(vals))
		for i, v := range vals {
			out[i] = "{" + string(rune('0'+i)) + "}" + v
		}
		return out
	}

	for _, tc := range []struct {
		name      string
		declared  []string
		current   []string
		held      bool
		want      []string
		wantWrite bool
	}{
		{"held: the converged list keeps the clause", declared, prefixed(held), true, held, false},
		{"held: the clause is added to a declared list", declared, prefixed(declared), true, held, true},
		{"held, nothing declared: the clause plus slapd's default", nil, nil, true, []string{wantHoldACL, wantDefaultACL}, true},
		{"held, nothing declared, already there: nothing", nil, prefixed([]string{wantHoldACL, wantDefaultACL}), true, []string{wantHoldACL, wantDefaultACL}, false},
		{"held, nothing declared, a hand-written list: the clause in front of it", nil, prefixed(user), true, heldUser, true},
		{"released: the clause goes", declared, prefixed(held), false, declared, true},
		{"released, nothing declared: the list goes", nil, prefixed([]string{wantHoldACL, wantDefaultACL}), false, nil, true},
		{"released, nothing declared, a hand-written list: kept, clause removed", nil, prefixed(heldUser), false, user, true},
		{"released, nothing declared, nothing there: nothing", nil, nil, false, nil, false},
		{"released, nothing declared, a hand-written list: left alone", nil, prefixed(user), false, user, false},
		{"released, declared and converged: nothing", declared, prefixed(declared), false, declared, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, write := desiredDataACLs(tc.declared, tc.current, tc.held)
			if len(got) != len(tc.want) || (len(got) > 0 && !reflect.DeepEqual(got, tc.want)) {
				t.Errorf("want list %q, got %q", tc.want, got)
			}
			if write != tc.wantWrite {
				t.Errorf("write = %v, want %v", write, tc.wantWrite)
			}
		})
	}
}

func TestDesiredDataNoSync(t *testing.T) {
	for _, tc := range []struct{ declared, held, want bool }{
		{true, false, true},
		{true, true, false},
		{false, true, false},
		{false, false, false},
	} {
		if got := desiredDataNoSync(tc.declared, tc.held); got != tc.want {
			t.Errorf("desiredDataNoSync(%v, %v) = %v, want %v", tc.declared, tc.held, got, tc.want)
		}
	}
}

// The ADD is where olcReadOnly: TRUE is born for a peer-mode read-write pod,
// so the clause and a synced environment are born with it.
func TestBirthStateFor(t *testing.T) {
	declared := []string{usersRead}
	for _, tc := range []struct {
		name                                 string
		declaredNoSync, consumerOnly, bornRO bool
		want                                 birthState
	}{
		{"peer, born held: clause, synced", true, false, true,
			birthState{ReadOnly: true, ACLs: append([]string{wantHoldACL}, declared...), NoSync: false}},
		{"consumer-only: read-only, no clause, declared noSync", true, true, true,
			birthState{ReadOnly: true, NoSync: true}},
		{"read-only fleet pod: not born read-only, nothing", true, false, false,
			birthState{NoSync: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := birthStateFor(declared, tc.declaredNoSync, tc.consumerOnly, tc.bornRO)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("birthStateFor = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The release removes the clause and restores noSync in the SAME modify as
// olcReadOnly: FALSE, on the connection the verdict was read on.
func TestReleaseModify(t *testing.T) {
	const dn = "olcDatabase={2}mdb,cn=config"
	declared := []string{replicationACL("db"), usersRead}

	changes := func(m *ldap.ModifyRequest) map[string]ldap.Change {
		out := map[string]ldap.Change{}
		for _, c := range m.Changes {
			out[c.Modification.Type] = c
		}
		return out
	}

	t.Run("declared list, declared noSync", func(t *testing.T) {
		m := releaseModify(dn, declared, append([]string{wantHoldACL}, declared...), true, olcFalse)
		got := changes(m)
		if c, ok := got["olcReadOnly"]; !ok || c.Operation != ldap.ReplaceAttribute || !reflect.DeepEqual(c.Modification.Vals, []string{olcFalse}) {
			t.Errorf("olcReadOnly: %+v", c)
		}
		if c, ok := got["olcAccess"]; !ok || c.Operation != ldap.ReplaceAttribute || !reflect.DeepEqual(c.Modification.Vals, declared) {
			t.Errorf("olcAccess: want replace with %q, got %+v", declared, c)
		}
		if c, ok := got["olcDbNoSync"]; !ok || !reflect.DeepEqual(c.Modification.Vals, []string{olcTrue}) {
			t.Errorf("olcDbNoSync: want TRUE, got %+v", c)
		}
		if m.Changes[0].Modification.Type != "olcReadOnly" {
			t.Errorf("olcReadOnly must lead the modify: %+v", m.Changes)
		}
	})
	t.Run("nothing declared: the restated default goes too", func(t *testing.T) {
		got := changes(releaseModify(dn, nil, []string{wantHoldACL, wantDefaultACL}, false, olcFalse))
		if c, ok := got["olcAccess"]; !ok || c.Operation != ldap.DeleteAttribute {
			t.Errorf("olcAccess: want delete, got %+v", c)
		}
		if _, ok := got["olcDbNoSync"]; ok {
			t.Errorf("olcDbNoSync already FALSE: no change expected")
		}
	})
	t.Run("hand-released earlier and already converged: only olcReadOnly", func(t *testing.T) {
		got := changes(releaseModify(dn, declared, declared, false, olcFalse))
		if len(got) != 1 {
			t.Errorf("want only olcReadOnly, got %+v", got)
		}
	})
}

// The offline stamp (images/openldap/init/authorship_stamp.py) writes the same
// clause wherever it writes olcReadOnly: TRUE, before slapd starts, and the
// operator then converges the list. If the two spellings differ the operator
// rewrites the stamp's list on its first pass, leaving a window in which a
// held pod serves a full refresh. The Python test pins the rendered list for
// the same inputs as TestHeldAndUnheldACLs.
func TestAuthorshipStampSpellsTheSameClause(t *testing.T) {
	path := filepath.Join("..", "..", "..", "images", "openldap", "init", "authorship_stamp.py")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	for _, want := range []string{
		"HOLD_ACL = '" + wantHoldACL + "'",
		"DEFAULT_ACL = '" + wantDefaultACL + "'",
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("%s does not carry %s", path, want)
		}
	}
}

// declaredDataACLs is what applyACLs has always computed, gated as it always
// was: nothing declared means nothing operator-owned.
func TestDeclaredDataACLs(t *testing.T) {
	sd := &ldapv1alpha1.SlapdDatabase{Name: "db"}
	sc := &ldapv1alpha1.SlapdCluster{}
	sc.Spec.Replication.Enabled = true
	sc.Spec.Replicas = 3
	if got := declaredDataACLs(sd, sc); got != nil {
		t.Errorf("no spec.acls: want nil, got %q", got)
	}
	sd.Spec.ACLs = []string{usersRead}
	want := []string{replicationACL("db"), usersRead}
	if got := declaredDataACLs(sd, sc); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if !reflect.DeepEqual(sd.Spec.ACLs, []string{usersRead}) {
		t.Errorf("spec.acls aliased: %q", sd.Spec.ACLs)
	}
}
