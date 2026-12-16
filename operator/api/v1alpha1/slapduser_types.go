/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// SlapdUserEnsure says whether a SlapdUser's entry should exist.
type SlapdUserEnsure string

const (
	// EnsurePresent creates the entry, or adopts the one already at the DN, and
	// converges what the spec lists.
	EnsurePresent SlapdUserEnsure = "present"
	// EnsureAbsent deletes the entry.
	EnsureAbsent SlapdUserEnsure = "absent"
)

// SlapdUserSpec declares one service account: an entry in a SlapdDatabase's
// data tree, converged at every site from the same spec and the same Secret
// (ADR-060). The spec owns what it lists, attribute by attribute; attributes
// it does not list are never touched.
type SlapdUserSpec struct {
	// databaseRef is the name of the SlapdDatabase the entry lives in, in the
	// same namespace. Immutable: to move an account, create another SlapdUser.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="databaseRef is immutable."
	DatabaseRef string `json:"databaseRef"`
	// dn is the entry's DN. It must lie strictly under the database's suffix;
	// the suffix itself and the rootDN are refused, by the controller. The
	// parent entry must exist: the operator never creates it. Immutable.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="dn is immutable."
	DN string `json:"dn"`
	// ensure is present (default) or absent. absent deletes the entry.
	// Deleting the SlapdUser leaves the entry and stops managing it.
	// +kubebuilder:default=present
	// +kubebuilder:validation:Enum=present;absent
	// +optional
	Ensure SlapdUserEnsure `json:"ensure,omitempty"`
	// objectClasses are added to the entry if missing, never removed.
	// +optional
	ObjectClasses []string `json:"objectClasses,omitempty"`
	// attributes are converged to exactly the listed values. Attributes not
	// listed are never touched. objectClass and userPassword have their own
	// fields and are refused here, with or without options; pwdPolicySubentry
	// is allowed.
	// +kubebuilder:validation:MaxProperties=64
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k.split(';')[0].lowerAscii() in ['objectclass', 'userpassword', '2.5.4.0', '2.5.4.35']))",message="attributes may not name objectClass or userPassword; use objectClasses and password."
	// +optional
	Attributes map[string][]string `json:"attributes,omitempty"`
	// password, when set, makes userPassword a projection of a Secret. Unset
	// leaves userPassword alone.
	// +optional
	Password *SlapdUserPassword `json:"password,omitempty"`
}

// SlapdUserPassword is where a SlapdUser's password comes from.
type SlapdUserPassword struct {
	// secretRef names the Secret, in the SlapdUser's namespace, and its keys.
	// +required
	SecretRef SlapdUserSecretRef `json:"secretRef"`
}

// SlapdUserSecretRef names one Secret and the key(s) holding the password.
// Both keys name keys of the SAME Secret, so each step of a rotation is one
// apply of one object. Neither key has a default, deliberately: a credential
// read from a key nobody wrote down is a bad surprise.
type SlapdUserSecretRef struct {
	// name is the Secret's name.
	// +required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// key holds the current password.
	// +required
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`
	// previousKey holds the old password during a rotation. While it holds a
	// non-empty value, both passwords bind; a missing or empty value is no
	// overlap. Under the ppolicy overlay userPassword is single-valued, so a
	// non-empty previousKey is refused there (PasswordInSync=False, reason
	// OverlapUnavailable) and no password is written until it is removed.
	// +optional
	PreviousKey string `json:"previousKey,omitempty"`
}

// SlapdUserStatus is the observed state of a SlapdUser at this site.
type SlapdUserStatus struct {
	// observedGeneration is the .metadata.generation the controller last reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// conditions are:
	//   - Ready: the entry matches the spec at this site. Reasons: Converged;
	//     Absent (ensure is absent and the entry is gone); DatabaseNotReady
	//     (the SlapdDatabase is missing or not Running); InvalidDN; DuplicateDN;
	//     NoWritePod (no read-write pod is eligible for writes); ParentMissing
	//     (the parent entry does not exist; the operator never creates it);
	//     PasswordNotInSync (see PasswordInSync); AttributeUnstable (the listed
	//     attributes were written but a re-read still differs: use the
	//     attribute's primary name and the value form slapd stores);
	//     ReconcileError (a read or write failed; retried).
	//   - PasswordInSync: userPassword verifies against the Secret's passwords.
	//     Reasons: InSync; ForeignWriteRecent (another site wrote less than an
	//     hour ago, so this site defers); OverwroteForeignWrite; OverlapUnavailable
	//     (ppolicy, and previousKey holds a value); MustChangePolicy (the
	//     effective policy has pwdMustChange: TRUE); PolicyUndetermined
	//     (olcPPolicyRule is configured and the entry names no pwdPolicySubentry);
	//     EntryCSNUnreadable (the entry's entryCSN does not parse, so who wrote
	//     it is unknown and this site defers); Converged (this site replaced
	//     userPassword); SecretNotFound (the Secret does not exist);
	//     PasswordKeyEmpty (secretRef.key is missing or empty). Under
	//     SecretNotFound and PasswordKeyEmpty userPassword is left alone.
	//   - DuplicateDN: another SlapdUser names the same normalised DN; neither
	//     is written.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=su
// +kubebuilder:printcolumn:name="Database",type=string,JSONPath=`.spec.databaseRef`
// +kubebuilder:printcolumn:name="DN",type=string,JSONPath=`.spec.dn`
// +kubebuilder:printcolumn:name="Ensure",type=string,JSONPath=`.spec.ensure`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// SlapdUser is the Schema for the slapdusers API. Each instance is one service
// account in a SlapdDatabase's data tree. Every site converges it on its own;
// the contract is the same SlapdUser and the same Secret at every site
// (ADR-060).
type SlapdUser struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec declares the account.
	// +required
	Spec SlapdUserSpec `json:"spec"`

	// status is the observed state of the account at this site.
	// +optional
	Status SlapdUserStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// SlapdUserList contains a list of SlapdUser.
type SlapdUserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []SlapdUser `json:"items"`
}

func init() {
	SchemeBuilder.Register(&SlapdUser{}, &SlapdUserList{})
}
