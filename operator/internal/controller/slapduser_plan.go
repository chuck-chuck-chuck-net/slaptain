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
	"sort"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-060: the SlapdUser controller's remaining decisions, pure. The shell in
// slapduser_controller.go reads, calls these and the ones in
// slapduser_decide.go, and writes what they return.

// SlapdUser condition types; Ready is conditionReady.
const (
	conditionPasswordInSync = "PasswordInSync"
	conditionDuplicateDN    = "DuplicateDN"
)

// SlapdUser reasons beyond slapduser_decide.go's PasswordInSync reasons.
const (
	// Ready=False: the SlapdDatabase is missing or not Running.
	reasonDatabaseNotReady = "DatabaseNotReady"
	// Ready=False: spec.dn does not lie strictly under the suffix, or is the rootDN.
	reasonInvalidDN = "InvalidDN"
	// Ready=False and DuplicateDN=True: another SlapdUser names the same DN.
	reasonDuplicateDN = "DuplicateDN"
	// DuplicateDN=False.
	reasonUniqueDN = "Unique"
	// Ready=False: the add found no parent entry; the operator never creates one.
	reasonParentMissing = "ParentMissing"
	// Ready=False: no read-write pod is eligible for writes.
	reasonNoWritePod = "NoWritePod"
	// Ready=True: ensure is absent and the entry is gone.
	reasonUserAbsent = "Absent"
	// Ready=False: the entry's other attributes converged, its password did not.
	reasonPasswordNotInSync = "PasswordNotInSync"
	// Ready=False: a write of the listed attributes succeeded, but a re-read
	// still differs from the spec, so every pass would rewrite them.
	reasonAttributeUnstable = "AttributeUnstable"
	// Ready=False: a read or write failed; the pass is retried.
	reasonReconcileError = "ReconcileError"
	// PasswordInSync=False: the Secret does not exist.
	reasonSecretNotFound = "SecretNotFound"
	// PasswordInSync=False: secretRef.key is missing from the Secret or empty.
	reasonPasswordKeyEmpty = "PasswordKeyEmpty"
)

// userRetryInterval is how soon a pass blocked by something no watch reports
// (a parent entry created by hand, a pod becoming eligible) is retried.
const userRetryInterval = 30 * time.Second

// attrPwdPolicySubentry names the entry's password policy (slapo-ppolicy(5)).
const attrPwdPolicySubentry = "pwdPolicySubentry"

// userCond is one condition's verdict, before it is stamped with a generation.
type userCond struct {
	Status  metav1.ConditionStatus
	Reason  string
	Message string
}

// userCondition renders a verdict as the condition the status carries.
func userCondition(condType string, c userCond, generation int64) metav1.Condition {
	return metav1.Condition{
		Type:               condType,
		Status:             c.Status,
		Reason:             c.Reason,
		Message:            c.Message,
		LastTransitionTime: metav1.Now(),
		ObservedGeneration: generation,
	}
}

// duplicateCondition is DuplicateDN from the other claimants of the same DN.
func duplicateCondition(dn string, others []string) userCond {
	if len(others) == 0 {
		return userCond{metav1.ConditionFalse, reasonUniqueDN,
			fmt.Sprintf("no other SlapdUser names %s", dn)}
	}
	return userCond{metav1.ConditionTrue, reasonDuplicateDN,
		fmt.Sprintf("%s is also named by SlapdUser %s; none of them is written", dn, strings.Join(others, ", "))}
}

// writePodOrdinal is ADR-060's write target at one site. With ADR-055's single
// writer on, it is the pod <name>-write selects (writer, read back from the
// Service), and only while that pod is eligible: the single-writer controller
// moves an ineligible writer, and writing past it would hit a pod that refuses
// or loses the race. Otherwise it is the lowest eligible read-write ordinal.
// false means no pod: the pass waits rather than choosing another.
func writePodOrdinal(singleWriter bool, writer *int32, replicas int32, eligible func(int32) bool) (int32, bool) {
	if singleWriter {
		if writer != nil && *writer < replicas && eligible(*writer) {
			return *writer, true
		}
		return -1, false
	}
	for o := range replicas {
		if eligible(o) {
			return o, true
		}
	}
	return -1, false
}

// policySubentry is the pwdPolicySubentry effectivePolicy is asked about: the
// value the spec lists, since that is what the entry will hold after this
// pass, else the stored one. A listed attribute with no values asks for it to
// be absent, so the answer is then "".
func policySubentry(specAttrs map[string][]string, stored string) string {
	for name, vals := range specAttrs {
		if strings.EqualFold(name, attrPwdPolicySubentry) {
			if len(vals) == 0 {
				return ""
			}
			return vals[0]
		}
	}
	return stored
}

// deferRequeueAfter is when a pass that deferred to a recent foreign write
// looks again: when the write stops being recent, or at the resync floor,
// whichever is sooner. Never less than a second.
func deferRequeueAfter(entryCSN string, now time.Time, resync time.Duration) time.Duration {
	at, err := parseCSNTime(entryCSN)
	if err != nil {
		return resync
	}
	return max(min(resync, at.Add(foreignWriteWindow).Sub(now)), time.Second)
}

// userPasswordInput is the Secret's side of the password, read by the shell.
type userPasswordInput struct {
	// Managed: spec.password is set.
	Managed bool
	// Desired: the current password, then the previous one when it holds a
	// value. Never empty when Blocked is "".
	Desired []string
	// Overlap: previousKey is named and holds a value.
	Overlap bool
	// Blocked: the PasswordInSync reason that forbids a password write this
	// pass, "" when one may happen; BlockedMessage says why.
	Blocked        string
	BlockedMessage string
}

// secretPasswords reads the Secret's passwords for ref. A missing or empty key
// blocks the write (PasswordKeyEmpty): an empty desired set would otherwise
// read as "remove every password". previousKey contributes only a non-empty
// value; missing or empty is no overlap.
func secretPasswords(data map[string][]byte, ref ldapv1alpha1.SlapdUserSecretRef) userPasswordInput {
	in := userPasswordInput{Managed: true}
	current := string(data[ref.Key])
	if current == "" {
		in.Blocked = reasonPasswordKeyEmpty
		in.BlockedMessage = fmt.Sprintf("Secret %s has no value under key %q; userPassword is left alone", ref.Name, ref.Key)
		return in
	}
	in.Desired = []string{current}
	if ref.PreviousKey != "" {
		if previous := string(data[ref.PreviousKey]); previous != "" {
			in.Desired = append(in.Desired, previous)
			in.Overlap = true
		}
	}
	return in
}

// userEntry is what one base read of spec.dn returned.
type userEntry struct {
	Exists        bool
	ObjectClasses []string
	// Attrs holds the attributes the spec lists, as stored, under the names
	// the server returned them.
	Attrs        map[string][]string
	UserPassword []string
	EntryCSN     string
	// PolicySubentry is the STORED pwdPolicySubentry (read with ManageDsaIT,
	// so slapd 2.7's computed value does not stand in for it).
	PolicySubentry string
}

// userOp is the one LDAP write a pass issues, if any.
type userOp int

const (
	userOpNone userOp = iota
	userOpAdd
	userOpModify
	userOpDelete
)

// userPlanInput is everything planUser decides from.
type userPlanInput struct {
	Ensure        ldapv1alpha1.SlapdUserEnsure
	DN            string
	Entry         userEntry
	ObjectClasses []string
	Attributes    map[string][]string
	Password      userPasswordInput
	Now           time.Time
	// SIDLo, SIDHi: the site's own serverID block (ownSIDBlock).
	SIDLo, SIDHi int
	// Resync is the requeue floor.
	Resync time.Duration
}

// userPlan is one pass's verdict: at most one write, and the conditions it
// leaves behind.
type userPlan struct {
	Op userOp
	// Changes are the owned-attribute changes a modify carries.
	Changes []attrChange
	// WritePassword: the add or modify carries fresh {SSHA} hashes of
	// Password.Desired as userPassword.
	WritePassword bool
	Ready         userCond
	// Password is PasswordInSync; nil when spec.password is unset, or when the
	// pass did not look at the password (ensure: absent).
	Password     *userCond
	RequeueAfter time.Duration
	// OverwroteSID is the foreign serverID whose write this pass replaces, for
	// the log; 0 when none.
	OverwroteSID int
}

// planUser is ADR-060 "Convergence at one site", steps 2-4, for an entry
// already read. A converged entry yields userOpNone: a second pass writes
// nothing (ADR-001).
func planUser(in userPlanInput) userPlan {
	plan := userPlan{RequeueAfter: in.Resync}
	if in.Ensure == ldapv1alpha1.EnsureAbsent {
		plan.Ready = userCond{metav1.ConditionTrue, reasonUserAbsent, fmt.Sprintf("no entry at %s", in.DN)}
		if in.Entry.Exists {
			plan.Op = userOpDelete
			plan.Ready.Message = fmt.Sprintf("deleted %s", in.DN)
		}
		return plan
	}

	pw := in.Password
	if !in.Entry.Exists {
		if pw.Managed && pw.Blocked != "" {
			// An add without the password could break the schema (a
			// simpleSecurityObject must have one) or create an account the
			// spec does not describe; nothing is written.
			plan.Password = &userCond{metav1.ConditionFalse, pw.Blocked, pw.BlockedMessage}
			plan.Ready = userCond{metav1.ConditionFalse, reasonPasswordNotInSync,
				fmt.Sprintf("%s not created: %s", in.DN, pw.BlockedMessage)}
			return plan
		}
		plan.Op = userOpAdd
		plan.Ready = userCond{metav1.ConditionTrue, reasonConverged, fmt.Sprintf("created %s", in.DN)}
		if pw.Managed {
			plan.WritePassword = true
			plan.Password = &userCond{metav1.ConditionTrue, reasonPasswordConverged, "created with the Secret's password"}
		}
		return plan
	}

	plan.Changes = attributeChanges(in.Entry.Attrs, in.Entry.ObjectClasses, in.Attributes, in.ObjectClasses)
	if pw.Managed {
		plan.Password = in.passwordCondition(&plan)
	}
	if len(plan.Changes) > 0 || plan.WritePassword {
		plan.Op = userOpModify
	}
	switch {
	case plan.Password != nil && plan.Password.Status != metav1.ConditionTrue:
		plan.Ready = userCond{metav1.ConditionFalse, reasonPasswordNotInSync, plan.Password.Message}
	case plan.Op == userOpModify:
		plan.Ready = userCond{metav1.ConditionTrue, reasonConverged, fmt.Sprintf("converged %s", in.DN)}
	default:
		plan.Ready = userCond{metav1.ConditionTrue, reasonConverged, fmt.Sprintf("%s matches the spec", in.DN)}
	}
	return plan
}

// passwordCondition runs the gate's verdict and the password decision for a
// present entry, setting WritePassword, RequeueAfter and OverwroteSID on plan.
func (in userPlanInput) passwordCondition(plan *userPlan) *userCond {
	pw := in.Password
	if pw.Blocked != "" {
		return &userCond{metav1.ConditionFalse, pw.Blocked, pw.BlockedMessage}
	}
	v := passwordDecision(in.Entry.UserPassword, in.Entry.EntryCSN, in.Now, in.SIDLo, in.SIDHi, pw.Desired)
	switch v.Action {
	case passwordActionInSync:
		return &userCond{metav1.ConditionTrue, v.Reason, "userPassword verifies against the Secret"}
	case passwordActionWrite:
		plan.WritePassword = true
		if v.Reason == reasonOverwroteForeignWrite {
			plan.OverwroteSID = v.ForeignSID
			return &userCond{metav1.ConditionTrue, v.Reason, fmt.Sprintf(
				"replaced a userPassword last written by serverID %d, outside this site's block %d-%d, more than %s ago",
				v.ForeignSID, in.SIDLo, in.SIDHi, foreignWriteWindow)}
		}
		return &userCond{metav1.ConditionTrue, v.Reason, "replaced userPassword with the Secret's password"}
	}
	if v.Reason == reasonForeignWriteRecent {
		plan.RequeueAfter = deferRequeueAfter(in.Entry.EntryCSN, in.Now, in.Resync)
		return &userCond{metav1.ConditionFalse, v.Reason, fmt.Sprintf(
			"userPassword does not match the Secret, and the entry was last written by serverID %d, outside this site's block %d-%d, less than %s ago (entryCSN %s); deferring",
			v.ForeignSID, in.SIDLo, in.SIDHi, foreignWriteWindow, in.Entry.EntryCSN)}
	}
	return &userCond{metav1.ConditionFalse, v.Reason, fmt.Sprintf(
		"userPassword does not match the Secret, and entryCSN %q does not parse, so who wrote it is unknown; deferring",
		in.Entry.EntryCSN)}
}

// userAddRequest builds the add: the listed object classes, the listed
// attributes that have values, and the password hashes when there are any.
func userAddRequest(dn string, objectClasses []string, attrs map[string][]string, hashes []string) *ldap.AddRequest {
	req := ldap.NewAddRequest(dn, nil)
	req.Attribute(attrObjectClass, objectClasses)
	names := make([]string, 0, len(attrs))
	for name, vals := range attrs {
		if len(vals) > 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		req.Attribute(name, attrs[name])
	}
	if len(hashes) > 0 {
		req.Attribute(attrUserPassword, hashes)
	}
	return req
}

// userModifyRequest builds the one modify a pass issues: the attribute
// changes in order, then userPassword replaced by hashes when there are any.
func userModifyRequest(dn string, changes []attrChange, hashes []string) *ldap.ModifyRequest {
	req := ldap.NewModifyRequest(dn, nil)
	for _, c := range changes {
		if c.Op == attrChangeAdd {
			req.Add(c.Attr, c.Values)
		} else {
			req.Replace(c.Attr, c.Values)
		}
	}
	if len(hashes) > 0 {
		req.Replace(attrUserPassword, hashes)
	}
	return req
}

// attributesUnstable judges the re-read after a write that carried the listed
// attributes (an add, or a modify with attribute changes). If attributeChanges
// still finds a difference, the write did not stick as written: slapd returns
// an alias or OID under the attribute's primary name, and stores DN values in
// its own form, so the next pass would write again, and every pass after it.
// The result is Ready=False AttributeUnstable naming the attributes; nil when
// the re-read matches.
func attributesUnstable(reread userEntry, desiredObjectClasses []string, desiredAttrs map[string][]string) *userCond {
	if !reread.Exists {
		return nil
	}
	changes := attributeChanges(reread.Attrs, reread.ObjectClasses, desiredAttrs, desiredObjectClasses)
	if len(changes) == 0 {
		return nil
	}
	names := make([]string, 0, len(changes))
	for _, c := range changes {
		names = append(names, c.Attr)
	}
	return &userCond{metav1.ConditionFalse, reasonAttributeUnstable, fmt.Sprintf(
		"attributes rewritten but still differ: %s; use the attribute's primary name and the value form slapd stores",
		strings.Join(names, ", "))}
}
