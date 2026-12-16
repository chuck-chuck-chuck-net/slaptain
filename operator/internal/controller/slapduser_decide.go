/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
)

// ADR-060: SlapdUser service accounts. The decisions the SlapdUser controller
// takes at one site, all pure: the site's serverID block, DN validation,
// duplicate claims, the owned-attribute difference, the password decision and
// the ppolicy gate. The controller reads, calls these, and writes.

// foreignWriteWindow is ADR-060's hour: a mismatching userPassword whose
// entryCSN carries a foreign serverID and is younger than this is left alone.
// A constant, not a field (ADR-060 "The password decision").
const foreignWriteWindow = time.Hour

// PasswordInSync reasons (ADR-060 "The password decision", "ppolicy").
const (
	reasonPasswordInSync = "InSync"
	// reasonPasswordConverged: the operator replaced userPassword, and the
	// value it replaced was not a recent foreign write.
	reasonPasswordConverged     = "Converged"
	reasonForeignWriteRecent    = "ForeignWriteRecent"
	reasonOverwroteForeignWrite = "OverwroteForeignWrite"
	// reasonEntryCSNUnreadable: not in sync and the entryCSN does not parse,
	// so nobody can say who wrote it (ADR-008).
	reasonEntryCSNUnreadable = "EntryCSNUnreadable"
	reasonOverlapUnavailable = "OverlapUnavailable"
	reasonPolicyUndetermined = "PolicyUndetermined"
	reasonMustChangePolicy   = "MustChangePolicy"
)

// ownSIDBlock is the site's own serverID block (ADR-060 "The password
// decision"): serverIDBase+1 … serverIDBase+16, ADR-028's stride, or
// serverIDBase+replicas when that is larger. It is the block, not the pods
// that exist now, so a pod removed by a scale-down still counts as this
// site's. replicas is the read-write replica count (ADR-017).
func ownSIDBlock(serverIDBase, replicas int) (lo, hi int) {
	return serverIDBase + 1, serverIDBase + max(serverIDStride, replicas)
}

// validateUserDN is ADR-060 "The resource": dn parses and lies strictly under
// suffix, and is not the database's rootDN. DNs compare case-insensitively
// and by structure, not as strings. An empty rootDN is no constraint.
func validateUserDN(dn, suffix, rootDN string) error {
	sfx, err := ldap.ParseDN(suffix)
	if err != nil {
		return fmt.Errorf("database suffix %q does not parse: %w", suffix, err)
	}
	d, err := ldap.ParseDN(dn)
	if err != nil {
		return fmt.Errorf("dn %q does not parse: %w", dn, err)
	}
	if d.EqualFold(sfx) {
		return fmt.Errorf("dn %q is the database suffix", dn)
	}
	if !sfx.AncestorOfFold(d) {
		return fmt.Errorf("dn %q is not under the database suffix %q", dn, suffix)
	}
	if rootDN == "" {
		return nil
	}
	root, err := ldap.ParseDN(rootDN)
	if err != nil {
		return fmt.Errorf("database rootDN %q does not parse: %w", rootDN, err)
	}
	if d.EqualFold(root) {
		return errors.New("dn is the database rootDN")
	}
	return nil
}

// userDNClaim is one SlapdUser's claim on a DN: its name and its spec.dn.
type userDNClaim struct {
	Name string
	DN   string
}

// duplicateDNs is ADR-060 "Convergence at one site", step 1: symmetric
// refusal. It returns, for every claimant of a DN claimed more than once, the
// sorted names of the other claimants. DNs compare after parsing,
// case-insensitively, so "cn=Dovecot, ou=config" and "cn=dovecot,ou=config"
// are one DN. An unparseable DN duplicates nothing; it fails validation on its
// own. Computed from the current set; nothing is remembered.
func duplicateDNs(claims []userDNClaim) map[string][]string {
	parsed := make([]*ldap.DN, len(claims))
	for i, c := range claims {
		if d, err := ldap.ParseDN(c.DN); err == nil {
			parsed[i] = d
		}
	}
	out := map[string][]string{}
	for i, a := range parsed {
		if a == nil {
			continue
		}
		for j, b := range parsed {
			if i != j && b != nil && a.EqualFold(b) {
				out[claims[i].Name] = append(out[claims[i].Name], claims[j].Name)
			}
		}
	}
	for _, others := range out {
		sort.Strings(others)
	}
	return out
}

// attrChange is one modification of a SlapdUser's entry.
type attrChange struct {
	Op     string // attrChangeAdd or attrChangeReplace
	Attr   string
	Values []string
}

const (
	attrChangeAdd     = "add"
	attrChangeReplace = "replace"
)

// attributeChanges is ADR-060 "The spec owns what it lists, per attribute".
// Missing desired object classes are added (compared case-insensitively),
// surplus ones never removed. Every listed attribute whose stored value SET
// differs from the listed set is replaced; attribute names compare
// case-insensitively, values exactly, order and repetition ignored. An
// attribute the spec does not list is never touched. A listed attribute with
// no values asks for it to be absent.
//
// The object-class add comes first, then the replaces in attribute-name
// order, so the result is deterministic. Empty means no change.
func attributeChanges(storedAttrs map[string][]string, storedObjectClasses []string,
	desiredAttrs map[string][]string, desiredObjectClasses []string) []attrChange {
	var changes []attrChange

	have := map[string]bool{}
	for _, oc := range storedObjectClasses {
		have[strings.ToLower(oc)] = true
	}
	var missing []string
	for _, oc := range desiredObjectClasses {
		if k := strings.ToLower(oc); !have[k] {
			have[k] = true
			missing = append(missing, oc)
		}
	}
	if len(missing) > 0 {
		changes = append(changes, attrChange{attrChangeAdd, "objectClass", missing})
	}

	stored := map[string][]string{}
	for name, vals := range storedAttrs {
		stored[strings.ToLower(name)] = vals
	}
	names := make([]string, 0, len(desiredAttrs))
	for name := range desiredAttrs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !sameValueSet(stored[strings.ToLower(name)], desiredAttrs[name]) {
			changes = append(changes, attrChange{attrChangeReplace, name, desiredAttrs[name]})
		}
	}
	return changes
}

// sameValueSet compares two value lists as sets, values exactly.
func sameValueSet(a, b []string) bool {
	as, bs := slices.Clone(a), slices.Clone(b)
	slices.Sort(as)
	slices.Sort(bs)
	return slices.Equal(slices.Compact(as), slices.Compact(bs))
}

// passwordAction is what the password decision asks of the controller.
type passwordAction int

const (
	// passwordActionInSync: no write.
	passwordActionInSync passwordAction = iota
	// passwordActionDefer: no write; report the reason.
	passwordActionDefer
	// passwordActionWrite: replace userPassword with fresh {SSHA} hashes of
	// the desired passwords.
	passwordActionWrite
)

// passwordVerdict is the password decision. ForeignSID is the entryCSN's
// serverID when it lies outside the site's block and decided the outcome
// (ForeignWriteRecent, OverwroteForeignWrite); otherwise 0.
type passwordVerdict struct {
	Action     passwordAction
	Reason     string
	ForeignSID int
}

// passwordDecision is ADR-060 "The password decision".
//
// stored are the entry's userPassword values, entryCSN its entryCSN, [lo, hi]
// the site's own serverID block (ownSIDBlock), desired the Secret's passwords
// in plaintext: the current one, and the previous one when it holds a value.
//
//   - In sync when every stored value verifies against a desired password and
//     every desired password verifies against a stored value. Verification
//     recomputes the salted hash (sshaMatches); a value in another scheme, or
//     cleartext, never verifies. Two different hashes of one password, with
//     that one password desired, are in sync by this rule. In sync wins
//     whoever wrote and whenever.
//   - Not in sync and the entryCSN does not parse (serverID or time): defer,
//     EntryCSNUnreadable. Unreadable evidence is not evidence of a local write
//     (ADR-008).
//   - Not in sync, serverID outside [lo, hi], and the CSN less than
//     foreignWriteWindow before now: defer, ForeignWriteRecent. Exactly one
//     window old is no longer recent ("less than one hour"). A CSN dated after
//     now (clock skew) is recent.
//   - Otherwise write: OverwroteForeignWrite when the serverID was foreign,
//     Converged when it was the site's own.
func passwordDecision(stored []string, entryCSN string, now time.Time, lo, hi int, desired []string) passwordVerdict {
	if passwordsInSync(stored, desired) {
		return passwordVerdict{Action: passwordActionInSync, Reason: reasonPasswordInSync}
	}
	sid, sidOK := csnSID(entryCSN)
	at, err := parseCSNTime(entryCSN)
	if !sidOK || err != nil {
		return passwordVerdict{Action: passwordActionDefer, Reason: reasonEntryCSNUnreadable}
	}
	if sid >= lo && sid <= hi {
		return passwordVerdict{Action: passwordActionWrite, Reason: reasonPasswordConverged}
	}
	if now.Sub(at) < foreignWriteWindow {
		return passwordVerdict{Action: passwordActionDefer, Reason: reasonForeignWriteRecent, ForeignSID: sid}
	}
	return passwordVerdict{Action: passwordActionWrite, Reason: reasonOverwroteForeignWrite, ForeignSID: sid}
}

// passwordsInSync: every stored value verifies against some desired password,
// and every desired password verifies against some stored value.
func passwordsInSync(stored, desired []string) bool {
	verifiesAny := func(hash string) bool {
		return slices.ContainsFunc(desired, func(pw string) bool { return sshaMatches(hash, pw) })
	}
	verifiedBy := func(pw string) bool {
		return slices.ContainsFunc(stored, func(hash string) bool { return sshaMatches(hash, pw) })
	}
	for _, h := range stored {
		if !verifiesAny(h) {
			return false
		}
	}
	for _, pw := range desired {
		if !verifiedBy(pw) {
			return false
		}
	}
	return true
}

// effectivePolicy is ADR-060 "ppolicy": the password policy that governs the
// entry. entrySubentry is its pwdPolicySubentry (the value the spec lists, or
// the stored one), overlayDefault the database's olcPPolicyDefault, and
// rulesConfigured whether the ppolicy overlay has rule child entries (olcPPolicyScopedRule, olcPPolicyRegexRule).
//
// An explicit subentry wins. Without one, configured rules make the policy
// undeterminable (false): the operator does not evaluate rules. Otherwise the
// default applies; an empty default means no policy.
func effectivePolicy(entrySubentry, overlayDefault string, rulesConfigured bool) (string, bool) {
	if entrySubentry != "" {
		return entrySubentry, true
	}
	if rulesConfigured {
		return "", false
	}
	return overlayDefault, true
}

// passwordGate is ADR-060 "ppolicy": whether a password write may happen at
// all. It returns "" when it may, or the PasswordInSync reason when not.
//
// Precedence, first match wins:
//  1. no ppolicy overlay on the database: "" (nothing below applies);
//  2. previousKey holds a value: OverlapUnavailable, since the overlay
//     enforces a single userPassword value whatever the policy;
//  3. the effective policy is undeterminable: PolicyUndetermined, so a
//     mustChange read from an undetermined policy is never trusted;
//  4. the effective policy has pwdMustChange TRUE: MustChangePolicy.
func passwordGate(overlayPresent, overlapRequested, determinable, mustChange bool) string {
	switch {
	case !overlayPresent:
		return ""
	case overlapRequested:
		return reasonOverlapUnavailable
	case !determinable:
		return reasonPolicyUndetermined
	case mustChange:
		return reasonMustChangePolicy
	}
	return ""
}
