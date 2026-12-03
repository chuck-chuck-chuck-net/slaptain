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

// ForceWritableAssertion is what the human asserts about the held pods'
// history (ADR-036 decision 5).
// +kubebuilder:validation:Enum=NoPriorHistory;AcceptHistoryLoss
type ForceWritableAssertion string

const (
	// ForceWritableNoPriorHistory asserts the held pods never wrote anything:
	// a new mesh's founder, whose declared peer sites do not exist yet.
	// Checked: refused when any copy that answered remembers a write under the
	// serverID of a pod it would release.
	ForceWritableNoPriorHistory ForceWritableAssertion = "NoPriorHistory"
	// ForceWritableAcceptHistoryLoss accepts that entries the held pods wrote
	// and that only unreachable copies hold are lost for good. Uncheckable by
	// nature, which is why it is its own spelling.
	ForceWritableAcceptHistoryLoss ForceWritableAssertion = "AcceptHistoryLoss"
)

// SlapdForceWritableSpec is a one-shot request to release data databases the
// authorship gate holds read-only (ADR-036). Immutable: to ask again, create
// another SlapdForceWritable.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="SlapdForceWritable spec is immutable; create a new SlapdForceWritable to ask again."
type SlapdForceWritableSpec struct {
	// clusterRef names the SlapdCluster, in this namespace, whose held pods
	// are released.
	// +kubebuilder:validation:MinLength=1
	// +required
	ClusterRef string `json:"clusterRef"`

	// databases names the SlapdDatabases to release. Empty means every
	// SlapdDatabase of the cluster.
	// +optional
	Databases []string `json:"databases,omitempty"`

	// assertion is what you assert about the held pods' history:
	// NoPriorHistory (they never wrote anything; checked) or AcceptHistoryLoss
	// (entries they wrote that only unreachable copies hold are discarded).
	// +required
	Assertion ForceWritableAssertion `json:"assertion"`

	// reason is why, in your words. It is recorded in the status and in an
	// event, beside the evidence the request overrode.
	// +kubebuilder:validation:MinLength=1
	// +required
	Reason string `json:"reason"`
}

// ForceWritablePhase is where a SlapdForceWritable stands.
type ForceWritablePhase string

const (
	// ForceWritablePending: not yet decided; the status says what it waits for.
	ForceWritablePending ForceWritablePhase = "Pending"
	// ForceWritableHonoured: every pod held at honour time was released.
	ForceWritableHonoured ForceWritablePhase = "Honoured"
	// ForceWritableRefused: nothing was released, and nothing will be.
	ForceWritableRefused ForceWritablePhase = "Refused"
)

// ForceWritableReading is one copy the gate asked, and what it said under the
// held pod's serverID.
type ForceWritableReading struct {
	// witness names the copy: a pod, a remote site's pod address, or a site.
	Witness string `json:"witness"`
	// answered is false for a copy that could not be read.
	Answered bool `json:"answered"`
	// contextCSN is the copy's contextCSN under the held pod's serverID, empty
	// when it has none.
	// +optional
	ContextCSN string `json:"contextCSN,omitempty"`
}

// ForceWritableEvidence is what the gate read for one held database on one
// pod at honour time: after an AcceptHistoryLoss nothing else keeps a record
// of what was discarded.
type ForceWritableEvidence struct {
	Database string `json:"database"`
	Pod      string `json:"pod"`
	ServerID int32  `json:"serverID"`
	// holdReason is why the gate held it: Behind or WitnessesMissing.
	HoldReason string `json:"holdReason"`
	// localContextCSN is the pod's own contextCSN under its serverID.
	// +optional
	LocalContextCSN string `json:"localContextCSN,omitempty"`
	// readings are every copy asked, answered or not.
	// +optional
	Readings []ForceWritableReading `json:"readings,omitempty"`
	// released is true once olcReadOnly: FALSE was written.
	Released bool `json:"released"`
}

// SlapdForceWritableStatus records the decision and the evidence it rested on.
type SlapdForceWritableStatus struct {
	// +optional
	Phase ForceWritablePhase `json:"phase,omitempty"`
	// reason is a machine-readable cause: Honoured, NothingHeld, Contradicted,
	// ConsumerOnly, or while Pending what is awaited.
	// +optional
	Reason string `json:"reason,omitempty"`
	// +optional
	Message string `json:"message,omitempty"`
	// decidedAt is when the request was honoured or refused.
	// +optional
	DecidedAt *metav1.Time `json:"decidedAt,omitempty"`
	// evidence is one record per held database copy at honour time.
	// +optional
	Evidence []ForceWritableEvidence `json:"evidence,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=sfw
// +kubebuilder:printcolumn:name="Cluster",type=string,JSONPath=`.spec.clusterRef`
// +kubebuilder:printcolumn:name="Assertion",type=string,JSONPath=`.spec.assertion`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// SlapdForceWritable releases data databases the authorship gate holds
// read-only when no evidence can: a site that lost every pod and cannot reach
// any site that remembers it, or a new mesh's founder whose peer sites do not
// exist yet (ADR-036 decision 5).
type SlapdForceWritable struct {
	metav1.TypeMeta `json:",inline"`

	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec SlapdForceWritableSpec `json:"spec"`

	// +optional
	Status SlapdForceWritableStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// SlapdForceWritableList contains a list of SlapdForceWritable.
type SlapdForceWritableList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []SlapdForceWritable `json:"items"`
}

func init() {
	SchemeBuilder.Register(&SlapdForceWritable{}, &SlapdForceWritableList{})
}

// IsTerminal reports whether the request has been decided.
func (f *SlapdForceWritable) IsTerminal() bool {
	return f.Status.Phase == ForceWritableHonoured || f.Status.Phase == ForceWritableRefused
}
