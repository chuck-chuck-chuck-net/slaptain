/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

// ADR-060: the SlapdUser decisions, all pure.

const (
	tAttrDescription = "description"
	tAttrSeeAlso     = "seeAlso"
	tPwNew           = "new"
	tDNB             = "cn=b,o=x"
	tNameDovecot     = "dovecot"
	tNameDovecot2    = "dovecot2"
	tOCTop           = "top"
	tPolicyDefault   = "cn=default,ou=policies,o=x"
	tPolicyStrict    = "cn=strict,ou=policies,o=x"
)

func TestSlapdUserOwnSIDBlock(t *testing.T) {
	cases := []struct {
		name           string
		base, replicas int
		lo, hi         int
	}{
		{"one pod still owns the whole stride", 0, 1, 1, 16},
		{"three pods, site index 1", 16, 3, 17, 32},
		{"a scaled-down site keeps its stride", 32, 0, 33, 48},
		{"exactly the stride", 0, 16, 1, 16},
		{"more replicas than the stride widen the block", 100, 20, 101, 120},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lo, hi := ownSIDBlock(c.base, c.replicas)
			if lo != c.lo || hi != c.hi {
				t.Errorf("ownSIDBlock(%d, %d) = [%d, %d], want [%d, %d]", c.base, c.replicas, lo, hi, c.lo, c.hi)
			}
		})
	}
}

func TestSlapdUserValidateUserDN(t *testing.T) {
	const suffix = "o=example"
	const rootDN = "cn=admin,o=example"
	cases := []struct {
		name   string
		dn     string
		wantOK bool
	}{
		{"directly under the suffix", "cn=dovecot,o=example", true},
		{"deeper under the suffix", "cn=dovecot,ou=config,o=example", true},
		{"suffix spelled differently still under", "CN=Dovecot, OU=Config, O=Example", true},
		{"the suffix itself", "o=example", false},
		{"the suffix in another case", "O=Example", false},
		{"the rootDN", "cn=admin,o=example", false},
		{"the rootDN in another spelling", "CN=Admin, o=Example", false},
		{"outside the suffix", "cn=dovecot,o=other", false},
		{"a sibling suffix that shares a suffix string", "cn=x,o=example2", false},
		{"unparseable", "cn=dovecot,,o=example", false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateUserDN(c.dn, suffix, rootDN)
			if (err == nil) != c.wantOK {
				t.Errorf("validateUserDN(%q) err = %v, wantOK %v", c.dn, err, c.wantOK)
			}
		})
	}
	t.Run("an unparseable suffix refuses everything", func(t *testing.T) {
		if err := validateUserDN("cn=a,o=example", "o=example,,", rootDN); err == nil {
			t.Error("want an error for an unparseable suffix")
		}
	})
	t.Run("an empty rootDN is no constraint", func(t *testing.T) {
		if err := validateUserDN("cn=admin,o=example", suffix, ""); err != nil {
			t.Errorf("want nil, got %v", err)
		}
	})
}

func TestSlapdUserDuplicateDNs(t *testing.T) {
	cases := []struct {
		name   string
		claims []userDNClaim
		want   map[string][]string
	}{
		{"no claims", nil, map[string][]string{}},
		{"distinct DNs", []userDNClaim{
			{"a", "cn=a,o=x"}, {"b", tDNB},
		}, map[string][]string{}},
		{"one DN in two spellings is a duplicate, both ways", []userDNClaim{
			{tNameDovecot, "cn=Dovecot, ou=config,o=x"}, {tNameDovecot2, "cn=dovecot,ou=config,o=x"},
		}, map[string][]string{tNameDovecot: {tNameDovecot2}, tNameDovecot2: {tNameDovecot}}},
		{"three claimants, sorted others, the bystander untouched", []userDNClaim{
			{"c", "cn=s,o=x"}, {"bystander", "cn=t,o=x"}, {"a", "CN=S,O=X"}, {"b", "cn=s, o=x"},
		}, map[string][]string{"a": {"b", "c"}, "b": {"a", "c"}, "c": {"a", "b"}}},
		{"same RDN value under different parents is not a duplicate", []userDNClaim{
			{"a", "cn=reader,ou=a,o=x"}, {"b", "cn=reader,ou=b,o=x"},
		}, map[string][]string{}},
		{"unparseable DNs duplicate nothing, not even each other", []userDNClaim{
			{"a", "cn=a,,o=x"}, {"b", "cn=a,,o=x"}, {"c", "cn=c,o=x"},
		}, map[string][]string{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := duplicateDNs(c.claims)
			if got == nil {
				got = map[string][]string{}
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("duplicateDNs = %v, want %v", got, c.want)
			}
		})
	}
}

func TestSlapdUserAttributeChanges(t *testing.T) {
	cases := []struct {
		name         string
		storedAttrs  map[string][]string
		storedOCs    []string
		desiredAttrs map[string][]string
		desiredOCs   []string
		want         []attrChange
	}{
		{
			name:         "in sync, order and name case irrelevant",
			storedAttrs:  map[string][]string{"Description": {"b", "a"}, "mail": {"x@y"}},
			storedOCs:    []string{tOCTop, ocOrganizationalRole, ocSimpleSecurityObject},
			desiredAttrs: map[string][]string{tAttrDescription: {"a", "b"}},
			desiredOCs:   []string{"OrganizationalRole", "simplesecurityobject"},
			want:         nil,
		},
		{
			name:         "a differing value set is replaced in the desired spelling",
			storedAttrs:  map[string][]string{tAttrDescription: {"old"}},
			storedOCs:    []string{ocOrganizationalRole},
			desiredAttrs: map[string][]string{tAttrDescription: {tPwNew}},
			desiredOCs:   []string{ocOrganizationalRole},
			want:         []attrChange{{attrChangeReplace, tAttrDescription, []string{tPwNew}}},
		},
		{
			name:         "values compare exactly",
			storedAttrs:  map[string][]string{tAttrDescription: {"Bind account"}},
			desiredAttrs: map[string][]string{tAttrDescription: {"bind account"}},
			want:         []attrChange{{attrChangeReplace, tAttrDescription, []string{"bind account"}}},
		},
		{
			name:         "a missing listed attribute is set",
			storedAttrs:  map[string][]string{},
			desiredAttrs: map[string][]string{tAttrDescription: {"d"}},
			want:         []attrChange{{attrChangeReplace, tAttrDescription, []string{"d"}}},
		},
		{
			name:         "an extra stored value is removed by the replace",
			storedAttrs:  map[string][]string{tAttrDescription: {"a", "b"}},
			desiredAttrs: map[string][]string{tAttrDescription: {"a"}},
			want:         []attrChange{{attrChangeReplace, tAttrDescription, []string{"a"}}},
		},
		{
			name:         "an unlisted attribute is never touched",
			storedAttrs:  map[string][]string{"mail": {"x@y"}, tAttrDescription: {"d"}},
			desiredAttrs: map[string][]string{tAttrDescription: {"d"}},
			want:         nil,
		},
		{
			name:       "a missing object class is added, a surplus one never removed",
			storedOCs:  []string{tOCTop, ocOrganizationalRole, "extensibleObject"},
			desiredOCs: []string{ocOrganizationalRole, ocSimpleSecurityObject},
			want:       []attrChange{{attrChangeAdd, "objectClass", []string{ocSimpleSecurityObject}}},
		},
		{
			name:         "object classes first, attributes sorted by name",
			storedAttrs:  map[string][]string{tAttrSeeAlso: {"cn=a,o=x"}},
			storedOCs:    []string{tOCTop},
			desiredAttrs: map[string][]string{tAttrSeeAlso: {tDNB}, tAttrDescription: {"d"}},
			desiredOCs:   []string{ocOrganizationalRole, ocSimpleSecurityObject, "ORGANIZATIONALROLE"},
			want: []attrChange{
				{attrChangeAdd, "objectClass", []string{ocOrganizationalRole, ocSimpleSecurityObject}},
				{attrChangeReplace, tAttrDescription, []string{"d"}},
				{attrChangeReplace, tAttrSeeAlso, []string{tDNB}},
			},
		},
		{
			name:         "duplicate desired values compare as a set",
			storedAttrs:  map[string][]string{tAttrDescription: {"a"}},
			desiredAttrs: map[string][]string{tAttrDescription: {"a", "a"}},
			want:         nil,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := attributeChanges(c.storedAttrs, c.storedOCs, c.desiredAttrs, c.desiredOCs)
			if len(got) == 0 && len(c.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("attributeChanges = %+v, want %+v", got, c.want)
			}
		})
	}
}

// csnAt builds an entryCSN (YYYYMMDDHHMMSS.µsZ#count#sid#modcount).
func csnAt(at time.Time, sid int) string {
	return fmt.Sprintf("%s#000000#%03x#000000", at.UTC().Format("20060102150405.000000Z"), sid)
}

func mustSSHA(t *testing.T, pw string) string {
	t.Helper()
	h, err := generateSSHAHash(pw)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestSlapdUserPasswordDecision(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	lo, hi := 17, 32 // site index 1
	const own, foreign = 18, 2

	newH, newH2, prevH := mustSSHA(t, tPwNew), mustSSHA(t, tPwNew), mustSSHA(t, "prev")
	oldH := mustSSHA(t, "old")

	cases := []struct {
		name    string
		stored  []string
		csn     string
		desired []string
		want    passwordVerdict
	}{
		// In sync: no write, whoever wrote and however recently.
		{"in sync, own write", []string{newH}, csnAt(now.Add(-time.Minute), own), []string{tPwNew},
			passwordVerdict{passwordActionInSync, reasonPasswordInSync, 0}},
		{"rotation race: foreign recent but matching is in sync", []string{newH}, csnAt(now.Add(-time.Second), foreign), []string{tPwNew},
			passwordVerdict{passwordActionInSync, reasonPasswordInSync, 0}},
		{"in sync even with an unparseable entryCSN", []string{newH}, "garbage", []string{tPwNew},
			passwordVerdict{passwordActionInSync, reasonPasswordInSync, 0}},
		{"overlap in sync: both stored, both desired", []string{prevH, newH}, csnAt(now, foreign), []string{tPwNew, "prev"},
			passwordVerdict{passwordActionInSync, reasonPasswordInSync, 0}},
		{"two hashes of one password, one desired: every stored verifies, every desired verified", []string{newH, newH2}, csnAt(now, foreign), []string{tPwNew},
			passwordVerdict{passwordActionInSync, reasonPasswordInSync, 0}},

		// Lagging site: a recent foreign mismatch defers.
		{"lagging site: foreign recent mismatch defers", []string{newH}, csnAt(now.Add(-10*time.Minute), foreign), []string{"old"},
			passwordVerdict{passwordActionDefer, reasonForeignWriteRecent, foreign}},
		{"a foreign sid just above the block is foreign", []string{oldH}, csnAt(now, hi+1), []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonForeignWriteRecent, hi + 1}},
		{"a foreign sid just below the block is foreign", []string{oldH}, csnAt(now, lo-1), []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonForeignWriteRecent, lo - 1}},
		{"a foreign CSN from the future (skew) is recent", []string{oldH}, csnAt(now.Add(5*time.Minute), foreign), []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonForeignWriteRecent, foreign}},
		{"a foreign sid outside the mesh (migration source) defers", []string{oldH}, csnAt(now, 0xfff), []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonForeignWriteRecent, 0xfff}},

		// Own-site drift: repaired at once.
		{"own-site drift is written", []string{oldH}, csnAt(now.Add(-time.Second), own), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},
		{"the block's low edge is own", []string{oldH}, csnAt(now, lo), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},
		{"the block's high edge is own (a scaled-down pod)", []string{oldH}, csnAt(now, hi), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},

		// Gone site: an old foreign write is overwritten.
		{"gone site: foreign 2h old is overwritten", []string{oldH}, csnAt(now.Add(-2*time.Hour), foreign), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonOverwroteForeignWrite, foreign}},
		{"boundary: foreign exactly 1h old is no longer recent", []string{oldH}, csnAt(now.Add(-foreignWriteWindow), foreign), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonOverwroteForeignWrite, foreign}},
		{"boundary: foreign 1h less 1µs old is recent", []string{oldH}, csnAt(now.Add(-foreignWriteWindow+time.Microsecond), foreign), []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonForeignWriteRecent, foreign}},

		// Overlap and revocation.
		{"overlap begins: stored {new}, desired {new, prev} is not in sync", []string{newH}, csnAt(now, own), []string{tPwNew, "prev"},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},
		{"revocation: stored {new, prev}, desired {new} is not in sync", []string{newH, prevH}, csnAt(now, own), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},
		{"revocation through a recent foreign write defers", []string{newH, prevH}, csnAt(now, foreign), []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonForeignWriteRecent, foreign}},

		// Unverifiable stored values are mismatches.
		{"no stored value", nil, csnAt(now, own), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},
		{"{CRYPT} never verifies", []string{"{CRYPT}abJnggxhB/yWI"}, csnAt(now, own), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},
		{"{ARGON2} never verifies", []string{"{ARGON2}$argon2id$v=19$m=65536,t=2,p=1$c2FsdA$aGFzaA"}, csnAt(now, own), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},
		{"cleartext equal to the password never verifies", []string{tPwNew}, csnAt(now, own), []string{tPwNew},
			passwordVerdict{passwordActionWrite, reasonPasswordConverged, 0}},
		{"a foreign-scheme value written recently by a foreign site defers", []string{"{CRYPT}abJnggxhB/yWI"}, csnAt(now, foreign), []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonForeignWriteRecent, foreign}},

		// Unreadable evidence (ADR-008): defer.
		{"empty entryCSN defers", []string{oldH}, "", []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonEntryCSNUnreadable, 0}},
		{"unparseable SID defers", []string{oldH}, "20261216120000.000000Z#000000#zzz#000000", []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonEntryCSNUnreadable, 0}},
		{"unparseable time with an own SID defers", []string{oldH}, "2026-12-16#000000#012#000000", []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonEntryCSNUnreadable, 0}},
		{"unparseable time with a foreign SID defers", []string{oldH}, "notatime#000000#002#000000", []string{tPwNew},
			passwordVerdict{passwordActionDefer, reasonEntryCSNUnreadable, 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := passwordDecision(c.stored, c.csn, now, lo, hi, c.desired)
			if got != c.want {
				t.Errorf("passwordDecision = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestSlapdUserEffectivePolicy(t *testing.T) {
	cases := []struct {
		name             string
		subentry, def    string
		rules            bool
		wantDN           string
		wantDeterminable bool
	}{
		{"explicit subentry wins over the default", tPolicyStrict, tPolicyDefault, false, tPolicyStrict, true},
		{"explicit subentry wins over rules", tPolicyStrict, tPolicyDefault, true, tPolicyStrict, true},
		{"no subentry, no rules: the default", "", tPolicyDefault, false, tPolicyDefault, true},
		{"no subentry, no rules, no default: no policy", "", "", false, "", true},
		{"no subentry, rules configured: undeterminable", "", tPolicyDefault, true, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dn, ok := effectivePolicy(c.subentry, c.def, c.rules)
			if dn != c.wantDN || ok != c.wantDeterminable {
				t.Errorf("effectivePolicy = (%q, %v), want (%q, %v)", dn, ok, c.wantDN, c.wantDeterminable)
			}
		})
	}
}

func TestSlapdUserPasswordGate(t *testing.T) {
	cases := []struct {
		name                                       string
		overlay, overlap, determinable, mustChange bool
		want                                       string
	}{
		{"no overlay: everything goes", false, true, false, true, ""},
		{"overlay, plain single password, determinable, no mustChange", true, false, true, false, ""},
		{"overlay and overlap requested", true, true, true, false, reasonOverlapUnavailable},
		{"overlap is reported before an undetermined policy", true, true, false, true, reasonOverlapUnavailable},
		{"overlay, policy undeterminable", true, false, false, false, reasonPolicyUndetermined},
		{"undetermined wins over a mustChange read from nowhere", true, false, false, true, reasonPolicyUndetermined},
		{"overlay, mustChange policy", true, false, true, true, reasonMustChangePolicy},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := passwordGate(c.overlay, c.overlap, c.determinable, c.mustChange)
			if got != c.want {
				t.Errorf("passwordGate = %q, want %q", got, c.want)
			}
		})
	}
}
