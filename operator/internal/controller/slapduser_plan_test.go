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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-ldap/ldap/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-060: the SlapdUser controller's remaining decisions.

const (
	tUserDN    = "cn=dovecot,ou=config,o=x"
	tPwOld     = "old"
	tOCRole    = "organizationalRole"
	tOCSimple  = "simpleSecurityObject"
	tKeyCur    = "current"
	tKeyPrev   = "previous"
	tCSNFormat = "20060102150405.000000Z"
	tCSNBroken = "not-a-csn"
	tHashStub  = "{SSHA}stub"
	tDescSvc   = "svc account"
)

var tNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// tCSN is an entryCSN written by sid, age before tNow.
func tCSN(age time.Duration, sid int) string {
	return fmt.Sprintf("%s#000000#%03x#000000", tNow.Add(-age).Format(tCSNFormat), sid)
}

func tHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := generateSSHAHash(pw)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestSlapdUserWritePodOrdinal(t *testing.T) {
	ptr := func(v int32) *int32 { return &v }
	eligible := func(ords ...int32) func(int32) bool {
		return func(o int32) bool { return slices.Contains(ords, o) }
	}
	cases := []struct {
		name     string
		single   bool
		writer   *int32
		replicas int32
		eligible func(int32) bool
		want     int32
		ok       bool
	}{
		{"no single writer: lowest eligible", false, nil, 3, eligible(1, 2), 1, true},
		{"no single writer: the Service is ignored", false, ptr(2), 3, eligible(0, 2), 0, true},
		{"no single writer: nobody eligible", false, nil, 3, eligible(), -1, false},
		{"no single writer: eligible beyond replicas does not count", false, nil, 2, eligible(5), -1, false},
		{"single writer: the Service's pod", true, ptr(2), 3, eligible(0, 1, 2), 2, true},
		{"single writer: no writer selected waits", true, nil, 3, eligible(0, 1, 2), -1, false},
		{"single writer: an ineligible writer waits, never another pod", true, ptr(1), 3, eligible(0, 2), -1, false},
		{"single writer: a writer beyond replicas waits", true, ptr(3), 3, eligible(0, 1, 2, 3), -1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := writePodOrdinal(c.single, c.writer, c.replicas, c.eligible)
			if got != c.want || ok != c.ok {
				t.Errorf("writePodOrdinal = (%d, %v), want (%d, %v)", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestSlapdUserPolicySubentry(t *testing.T) {
	cases := []struct {
		name   string
		spec   map[string][]string
		stored string
		want   string
	}{
		{"nothing listed: the stored one", nil, tPolicyDefault, tPolicyDefault},
		{"nothing listed, nothing stored", map[string][]string{tAttrDescription: {"x"}}, "", ""},
		{"listed wins over stored", map[string][]string{"pwdPolicySubentry": {tPolicyStrict}}, tPolicyDefault, tPolicyStrict},
		{"listed in another case", map[string][]string{"PWDPOLICYSUBENTRY": {tPolicyStrict}}, "", tPolicyStrict},
		{"listed empty asks for none", map[string][]string{"pwdPolicySubentry": {}}, tPolicyDefault, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := policySubentry(c.spec, c.stored); got != c.want {
				t.Errorf("policySubentry = %q, want %q", got, c.want)
			}
		})
	}
}

func TestSlapdUserDeferRequeueAfter(t *testing.T) {
	const resync = 5 * time.Minute
	cases := []struct {
		name string
		csn  string
		want time.Duration
	}{
		{"young write: the resync floor is sooner", tCSN(time.Minute, 0x21), resync},
		{"write about to age out: when it does", tCSN(58*time.Minute, 0x21), 2 * time.Minute},
		{"future CSN: the floor", tCSN(-10*time.Minute, 0x21), resync},
		{"unreadable CSN: the floor", tCSNBroken, resync},
		{"already aged out: a second, never zero", tCSN(2*time.Hour, 0x21), time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := deferRequeueAfter(c.csn, tNow, resync); got != c.want {
				t.Errorf("deferRequeueAfter = %v, want %v", got, c.want)
			}
		})
	}
}

func TestSlapdUserSecretPasswords(t *testing.T) {
	ref := ldapv1alpha1.SlapdUserSecretRef{Name: "s", Key: tKeyCur, PreviousKey: tKeyPrev}
	noPrev := ldapv1alpha1.SlapdUserSecretRef{Name: "s", Key: tKeyCur}
	cases := []struct {
		name    string
		data    map[string][]byte
		ref     ldapv1alpha1.SlapdUserSecretRef
		desired []string
		overlap bool
		blocked string
	}{
		{"current only", map[string][]byte{tKeyCur: []byte(tPwNew)}, ref, []string{tPwNew}, false, ""},
		{"current and previous", map[string][]byte{tKeyCur: []byte(tPwNew), tKeyPrev: []byte(tPwOld)}, ref, []string{tPwNew, tPwOld}, true, ""},
		{"previous empty is no overlap", map[string][]byte{tKeyCur: []byte(tPwNew), tKeyPrev: {}}, ref, []string{tPwNew}, false, ""},
		{"previous in the Secret but not named is no overlap", map[string][]byte{tKeyCur: []byte(tPwNew), tKeyPrev: []byte(tPwOld)}, noPrev, []string{tPwNew}, false, ""},
		{"key missing blocks", map[string][]byte{tKeyPrev: []byte(tPwOld)}, ref, nil, false, reasonPasswordKeyEmpty},
		{"key empty blocks", map[string][]byte{tKeyCur: {}}, ref, nil, false, reasonPasswordKeyEmpty},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := secretPasswords(c.data, c.ref)
			if !got.Managed || !reflect.DeepEqual(got.Desired, c.desired) || got.Overlap != c.overlap || got.Blocked != c.blocked {
				t.Errorf("secretPasswords = %+v, want managed, desired %v, overlap %v, blocked %q", got, c.desired, c.overlap, c.blocked)
			}
			if got.Blocked != "" && got.BlockedMessage == "" {
				t.Error("a blocked password needs a message")
			}
		})
	}
}

func TestSlapdUserDuplicateCondition(t *testing.T) {
	if got := duplicateCondition(tUserDN, nil); got.Status != metav1.ConditionFalse || got.Reason != reasonUniqueDN {
		t.Errorf("no others: %+v, want False/%s", got, reasonUniqueDN)
	}
	got := duplicateCondition(tUserDN, []string{"a", "b"})
	if got.Status != metav1.ConditionTrue || got.Reason != reasonDuplicateDN || !strings.Contains(got.Message, "a, b") {
		t.Errorf("others: %+v, want True/%s naming a, b", got, reasonDuplicateDN)
	}
}

func TestSlapdUserCondition(t *testing.T) {
	got := userCondition(conditionPasswordInSync, userCond{metav1.ConditionFalse, reasonForeignWriteRecent, "m"}, 7)
	want := metav1.Condition{Type: conditionPasswordInSync, Status: metav1.ConditionFalse, Reason: reasonForeignWriteRecent, Message: "m", ObservedGeneration: 7}
	got.LastTransitionTime = metav1.Time{}
	if got != want {
		t.Errorf("userCondition = %+v, want %+v", got, want)
	}
}

// planCase builds a userPlanInput for a present entry with the spec
// {organizationalRole, simpleSecurityObject; description: [svc]} and the
// given stored state.
func planInput(entry userEntry, pw userPasswordInput) userPlanInput {
	return userPlanInput{
		Ensure:        ldapv1alpha1.EnsurePresent,
		DN:            tUserDN,
		Entry:         entry,
		ObjectClasses: []string{tOCRole, tOCSimple},
		Attributes:    map[string][]string{tAttrDescription: {tDescSvc}},
		Password:      pw,
		Now:           tNow,
		SIDLo:         1,
		SIDHi:         16,
		Resync:        5 * time.Minute,
	}
}

func TestSlapdUserPlan(t *testing.T) {
	hNew, hOld, hOther := tHash(t, tPwNew), tHash(t, tPwOld), tHash(t, "other")
	pwNew := userPasswordInput{Managed: true, Desired: []string{tPwNew}}
	pwBoth := userPasswordInput{Managed: true, Desired: []string{tPwNew, tPwOld}, Overlap: true}
	unmanaged := userPasswordInput{}
	converged := func(pw ...string) userEntry {
		return userEntry{
			Exists:        true,
			ObjectClasses: []string{tOCTop, tOCRole, tOCSimple},
			Attrs:         map[string][]string{tAttrDescription: {tDescSvc}},
			UserPassword:  pw,
			EntryCSN:      tCSN(time.Minute, 0x21), // a recent FOREIGN write: in sync must win anyway
		}
	}
	withCSN := func(e userEntry, csn string) userEntry { e.EntryCSN = csn; return e }
	withDesc := func(e userEntry, v string) userEntry {
		e.Attrs = map[string][]string{tAttrDescription: {v}}
		return e
	}
	blocked := func(reason string) userPasswordInput {
		return userPasswordInput{Managed: true, Overlap: true, Blocked: reason, BlockedMessage: "why"}
	}

	type want struct {
		op        userOp
		changes   int
		writePW   bool
		ready     metav1.ConditionStatus
		readyWhy  string
		pw        string // PasswordInSync reason; "" means nil
		pwStatus  metav1.ConditionStatus
		requeue   time.Duration
		overwrote int
	}
	cases := []struct {
		name string
		in   userPlanInput
		want want
	}{
		{"converged with password: zero writes", planInput(converged(hNew), pwNew),
			want{userOpNone, 0, false, metav1.ConditionTrue, reasonConverged, reasonPasswordInSync, metav1.ConditionTrue, 5 * time.Minute, 0}},
		{"converged with overlap: zero writes", planInput(converged(hNew, hOld), pwBoth),
			want{userOpNone, 0, false, metav1.ConditionTrue, reasonConverged, reasonPasswordInSync, metav1.ConditionTrue, 5 * time.Minute, 0}},
		{"converged, password unmanaged: zero writes, no PasswordInSync", planInput(converged(hOther), unmanaged),
			want{userOpNone, 0, false, metav1.ConditionTrue, reasonConverged, "", "", 5 * time.Minute, 0}},
		{"absent entry: add with password", planInput(userEntry{}, pwNew),
			want{userOpAdd, 0, true, metav1.ConditionTrue, reasonConverged, reasonPasswordConverged, metav1.ConditionTrue, 5 * time.Minute, 0}},
		{"absent entry, password unmanaged: add without", planInput(userEntry{}, unmanaged),
			want{userOpAdd, 0, false, metav1.ConditionTrue, reasonConverged, "", "", 5 * time.Minute, 0}},
		{"absent entry, password blocked: nothing written", planInput(userEntry{}, blocked(reasonOverlapUnavailable)),
			want{userOpNone, 0, false, metav1.ConditionFalse, reasonPasswordNotInSync, reasonOverlapUnavailable, metav1.ConditionFalse, 5 * time.Minute, 0}},
		{"attribute drift only: one modify, no password", planInput(withDesc(converged(hNew), "old"), pwNew),
			want{userOpModify, 1, false, metav1.ConditionTrue, reasonConverged, reasonPasswordInSync, metav1.ConditionTrue, 5 * time.Minute, 0}},
		{"own-site password drift and attribute drift: one modify carries both",
			planInput(withCSN(withDesc(converged(hOld), "old"), tCSN(time.Minute, 2)), pwNew),
			want{userOpModify, 1, true, metav1.ConditionTrue, reasonConverged, reasonPasswordConverged, metav1.ConditionTrue, 5 * time.Minute, 0}},
		{"recent foreign write: defer the password, still converge attributes",
			planInput(withCSN(withDesc(converged(hOld), "old"), tCSN(58*time.Minute, 0x21)), pwNew),
			want{userOpModify, 1, false, metav1.ConditionFalse, reasonPasswordNotInSync, reasonForeignWriteRecent, metav1.ConditionFalse, 2 * time.Minute, 0}},
		{"recent foreign write, nothing else: no write at all",
			planInput(withCSN(converged(hOld), tCSN(time.Minute, 0x21)), pwNew),
			want{userOpNone, 0, false, metav1.ConditionFalse, reasonPasswordNotInSync, reasonForeignWriteRecent, metav1.ConditionFalse, 5 * time.Minute, 0}},
		{"old foreign write: overwrite and say so",
			planInput(withCSN(converged(hOld), tCSN(2*time.Hour, 0x21)), pwNew),
			want{userOpModify, 0, true, metav1.ConditionTrue, reasonConverged, reasonOverwroteForeignWrite, metav1.ConditionTrue, 5 * time.Minute, 0x21}},
		{"unreadable CSN: defer",
			planInput(withCSN(converged(hOld), tCSNBroken), pwNew),
			want{userOpNone, 0, false, metav1.ConditionFalse, reasonPasswordNotInSync, reasonEntryCSNUnreadable, metav1.ConditionFalse, 5 * time.Minute, 0}},
		{"password blocked on a present entry: attributes still converge",
			planInput(withDesc(converged(hOld), "old"), blocked(reasonMustChangePolicy)),
			want{userOpModify, 1, false, metav1.ConditionFalse, reasonPasswordNotInSync, reasonMustChangePolicy, metav1.ConditionFalse, 5 * time.Minute, 0}},
		{"key empty on a present entry: no password write",
			planInput(converged(hOld), blocked(reasonPasswordKeyEmpty)),
			want{userOpNone, 0, false, metav1.ConditionFalse, reasonPasswordNotInSync, reasonPasswordKeyEmpty, metav1.ConditionFalse, 5 * time.Minute, 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := planUser(c.in)
			w := c.want
			if got.Op != w.op || len(got.Changes) != w.changes || got.WritePassword != w.writePW {
				t.Errorf("write: op %v, %d changes, password %v; want op %v, %d changes, password %v",
					got.Op, len(got.Changes), got.WritePassword, w.op, w.changes, w.writePW)
			}
			if got.Ready.Status != w.ready || got.Ready.Reason != w.readyWhy {
				t.Errorf("Ready = %s/%s, want %s/%s", got.Ready.Status, got.Ready.Reason, w.ready, w.readyWhy)
			}
			switch {
			case w.pw == "" && got.Password != nil:
				t.Errorf("PasswordInSync = %+v, want none", *got.Password)
			case w.pw != "" && got.Password == nil:
				t.Errorf("PasswordInSync missing, want %s/%s", w.pwStatus, w.pw)
			case w.pw != "" && (got.Password.Status != w.pwStatus || got.Password.Reason != w.pw):
				t.Errorf("PasswordInSync = %s/%s, want %s/%s", got.Password.Status, got.Password.Reason, w.pwStatus, w.pw)
			}
			if got.RequeueAfter != w.requeue {
				t.Errorf("RequeueAfter = %v, want %v", got.RequeueAfter, w.requeue)
			}
			if got.OverwroteSID != w.overwrote {
				t.Errorf("OverwroteSID = %d, want %d", got.OverwroteSID, w.overwrote)
			}
			if got.Ready.Message == "" || (got.Password != nil && got.Password.Message == "") {
				t.Error("every condition needs a message")
			}
		})
	}
}

func TestSlapdUserPlanForeignSIDInMessage(t *testing.T) {
	got := planUser(planInput(userEntry{Exists: true, UserPassword: []string{tHash(t, tPwOld)},
		EntryCSN: tCSN(time.Minute, 0x21)}, userPasswordInput{Managed: true, Desired: []string{tPwNew}}))
	if got.Password == nil || !strings.Contains(got.Password.Message, "serverID 33") {
		t.Errorf("PasswordInSync message must name the foreign serverID 33: %+v", got.Password)
	}
}

func TestSlapdUserPlanAbsent(t *testing.T) {
	cases := []struct {
		name   string
		exists bool
		op     userOp
	}{
		{"present entry is deleted", true, userOpDelete},
		{"gone entry: zero writes", false, userOpNone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := planInput(userEntry{Exists: c.exists}, userPasswordInput{Managed: true, Desired: []string{tPwNew}})
			in.Ensure = ldapv1alpha1.EnsureAbsent
			got := planUser(in)
			if got.Op != c.op || got.Ready.Status != metav1.ConditionTrue || got.Ready.Reason != reasonUserAbsent || got.Password != nil {
				t.Errorf("planUser = op %v Ready %s/%s password %v; want op %v Ready True/%s, no PasswordInSync",
					got.Op, got.Ready.Status, got.Ready.Reason, got.Password, c.op, reasonUserAbsent)
			}
		})
	}
}

func TestSlapdUserAddRequest(t *testing.T) {
	req := userAddRequest(tUserDN, []string{tOCRole, tOCSimple},
		map[string][]string{tAttrSeeAlso: {"cn=a"}, tAttrDescription: {tDescSvc}, "l": {}}, []string{tHashStub})
	if req == nil {
		t.Fatal("nil request")
	}
	want := []ldap.Attribute{
		{Type: attrObjectClass, Vals: []string{tOCRole, tOCSimple}},
		{Type: tAttrDescription, Vals: []string{tDescSvc}},
		{Type: tAttrSeeAlso, Vals: []string{"cn=a"}},
		{Type: attrUserPassword, Vals: []string{tHashStub}},
	}
	if req.DN != tUserDN || !reflect.DeepEqual(req.Attributes, want) {
		t.Errorf("userAddRequest = %s %+v, want %+v (empty attributes dropped, names sorted)", req.DN, req.Attributes, want)
	}
	if noPW := userAddRequest(tUserDN, []string{tOCRole}, nil, nil); len(noPW.Attributes) != 1 {
		t.Errorf("no hashes: %+v, want objectClass only", noPW.Attributes)
	}
}

func TestSlapdUserModifyRequest(t *testing.T) {
	changes := []attrChange{
		{attrChangeAdd, attrObjectClass, []string{tOCSimple}},
		{attrChangeReplace, tAttrDescription, []string{tDescSvc}},
		{attrChangeReplace, tAttrSeeAlso, nil},
	}
	req := userModifyRequest(tUserDN, changes, []string{"{SSHA}a", "{SSHA}b"})
	if req == nil {
		t.Fatal("nil request")
	}
	want := []ldap.Change{
		{Operation: ldap.AddAttribute, Modification: ldap.PartialAttribute{Type: attrObjectClass, Vals: []string{tOCSimple}}},
		{Operation: ldap.ReplaceAttribute, Modification: ldap.PartialAttribute{Type: tAttrDescription, Vals: []string{tDescSvc}}},
		{Operation: ldap.ReplaceAttribute, Modification: ldap.PartialAttribute{Type: tAttrSeeAlso, Vals: nil}},
		{Operation: ldap.ReplaceAttribute, Modification: ldap.PartialAttribute{Type: attrUserPassword, Vals: []string{"{SSHA}a", "{SSHA}b"}}},
	}
	if req.DN != tUserDN || !reflect.DeepEqual(req.Changes, want) {
		t.Errorf("userModifyRequest = %s %+v, want %+v", req.DN, req.Changes, want)
	}
	if noPW := userModifyRequest(tUserDN, changes[:1], nil); len(noPW.Changes) != 1 {
		t.Errorf("no hashes: %+v, want the one change only", noPW.Changes)
	}
}

func TestSlapdUserAttributesUnstable(t *testing.T) {
	ocs := []string{tOCRole}
	stored := func(attrs map[string][]string) userEntry {
		return userEntry{Exists: true, ObjectClasses: []string{tOCTop, tOCRole}, Attrs: attrs}
	}
	cases := []struct {
		name    string
		reread  userEntry
		desired map[string][]string
		names   []string // nil: stable
	}{
		{"the write stuck", stored(map[string][]string{"CN": {"a"}}), map[string][]string{"cn": {"a"}}, nil},
		{"an alias comes back under the primary name",
			stored(map[string][]string{"cn": {"a"}}), map[string][]string{"commonName": {"a"}}, []string{"commonName"}},
		{"a DN value comes back in slapd's form",
			stored(map[string][]string{attrPwdPolicySubentry: {"cn=p,ou=q"}}),
			map[string][]string{attrPwdPolicySubentry: {"cn=p, ou=q"}, "cn": {"a"}}, []string{attrPwdPolicySubentry, "cn"}},
		{"an object class that did not stick", userEntry{Exists: true, ObjectClasses: []string{tOCTop}},
			nil, []string{attrObjectClass}},
		{"the entry vanished: the next pass handles it", userEntry{}, map[string][]string{"cn": {"a"}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := attributesUnstable(c.reread, ocs, c.desired)
			if c.names == nil {
				if got != nil {
					t.Errorf("attributesUnstable = %+v, want nil", *got)
				}
				return
			}
			if got == nil {
				t.Fatalf("attributesUnstable = nil, want AttributeUnstable naming %v", c.names)
			}
			if got.Status != metav1.ConditionFalse || got.Reason != reasonAttributeUnstable {
				t.Errorf("condition = %s/%s, want False/%s", got.Status, got.Reason, reasonAttributeUnstable)
			}
			for _, n := range c.names {
				if !strings.Contains(got.Message, n) {
					t.Errorf("message %q does not name %s", got.Message, n)
				}
			}
		})
	}
}
