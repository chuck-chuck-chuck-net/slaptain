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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// S3StorageSpec configures an S3 (or S3-compatible) object store for backup
// artifacts. Shared by SlapdBackup, SlapdScheduledBackup, and
// SlapdDatabase.spec.bootstrapFrom (see ADR-014).
//
// +kubebuilder:validation:XValidation:rule="(has(self.credentialsSource) && self.credentialsSource != 'secret') || has(self.credentialsSecretName)",message="credentialsSecretName is required when credentialsSource is secret (the default)."
// +kubebuilder:validation:XValidation:rule="!has(self.credentialsSource) || self.credentialsSource == 'secret' || !has(self.credentialsSecretName)",message="credentialsSecretName is used only by credentialsSource secret; remove it, or set credentialsSource to secret."
type S3StorageSpec struct {
	// bucket is the S3 bucket name.
	// +required
	Bucket string `json:"bucket"`
	// prefix is an optional key prefix within the bucket. A backup is a set of
	// objects under "<prefix>/<cluster>/<database>/<timestamp>/": the parts
	// "part-NNNN.ldif.gz" and "manifest.json", written last.
	// +optional
	Prefix string `json:"prefix,omitempty"`
	// partSize bounds each part of a backup set: every part is a complete gzip
	// stream of at most this many bytes, uploaded in one request. Unset means
	// 1Gi; the smallest accepted is 1Ki. Ignored by restores, which read the
	// sizes from the set's manifest.
	// +optional
	PartSize *resource.Quantity `json:"partSize,omitempty"`
	// stagingSizeLimit is the size limit of the emptyDir the backup and restore
	// Jobs stage the compressed dump in, which holds the whole compressed dump
	// at once. Unset means no limit.
	// +optional
	StagingSizeLimit *resource.Quantity `json:"stagingSizeLimit,omitempty"`
	// endpoint is the S3 endpoint URL. Leave empty for AWS S3; set it for an
	// S3-compatible store (Ceph RGW, versitygw), e.g. "https://s3.example:9000".
	// +optional
	Endpoint string `json:"endpoint,omitempty"`
	// region is the S3 region. Some S3-compatible stores ignore it.
	// +optional
	Region string `json:"region,omitempty"`
	// credentialsSource says where the Jobs that talk to the store get their
	// credentials (ADR-014 amendment 2026-12-14, decision 4). Unset means
	// "secret".
	//   - secret: static keys from the Secret credentialsSecretName names.
	//   - aws: the AWS SDK's default chain, which covers IRSA and EKS Pod
	//     Identity; bind the identity to serviceAccountName. Not validated on
	//     a real AWS platform yet.
	//   - huawei-cce-pod-identity: a pod-identity endpoint the platform injects
	//     into the pod (HC_CONTAINER_CREDENTIALS_FULL_URI with
	//     HC_CONTAINER_AUTHORIZATION_TOKEN_FILE); bind the identity to
	//     serviceAccountName and set the platform's injection label in
	//     podLabels. Not validated on the real platform yet.
	// +kubebuilder:validation:Enum=secret;aws;huawei-cce-pod-identity
	// +optional
	CredentialsSource string `json:"credentialsSource,omitempty"`
	// credentialsSecretName references a Secret holding the S3 credentials.
	// Required keys (plaintext): "access-key-id" and "secret-access-key".
	// Required when credentialsSource is secret (or unset), refused otherwise.
	// +optional
	CredentialsSecretName string `json:"credentialsSecretName,omitempty"`
	// serviceAccountName runs every Job that talks to the store (backup,
	// restore preflight, restore, retention prune) under this ServiceAccount,
	// which is what pod-identity schemes bind an identity to. Unset means the
	// namespace's default ServiceAccount.
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
	// podLabels are added to the pods of every Job that talks to the store.
	// The operator's own label keys (app.kubernetes.io/name, instance,
	// component, managed-by, and the ldap.chuck-chuck-chuck.net/ prefix) are
	// refused.
	// +kubebuilder:validation:XValidation:rule="self.all(k, !(k in ['app.kubernetes.io/name', 'app.kubernetes.io/instance', 'app.kubernetes.io/component', 'app.kubernetes.io/managed-by']) && !k.startsWith('ldap.chuck-chuck-chuck.net/'))",message="podLabels may not set the operator's own label keys: app.kubernetes.io/name, app.kubernetes.io/instance, app.kubernetes.io/component, app.kubernetes.io/managed-by, or any key under ldap.chuck-chuck-chuck.net/."
	// +optional
	PodLabels map[string]string `json:"podLabels,omitempty"`
	// podAnnotations are added to the pods of every Job that talks to the
	// store.
	// +optional
	PodAnnotations map[string]string `json:"podAnnotations,omitempty"`
	// addressing selects the request style: "path" (bucket in the path) or
	// "virtual" (bucket in the host name). Unset means path-style for a
	// custom endpoint and virtual-hosted style for AWS S3, as before the
	// field existed. Some stores refuse one of the two; a refusal of
	// path-style can read like a credentials error.
	// +kubebuilder:validation:Enum=path;virtual
	// +optional
	Addressing string `json:"addressing,omitempty"`
	// serverSideEncryption is sent with every upload. Unset sends no
	// encryption header, and the bucket's own default applies.
	// +optional
	ServerSideEncryption *S3ServerSideEncryption `json:"serverSideEncryption,omitempty"`
	// insecureTLS disables TLS certificate verification against the endpoint.
	// Use only for testing against a self-signed S3-compatible server. Default false.
	// +kubebuilder:default=false
	// +optional
	InsecureTLS bool `json:"insecureTLS,omitempty"`
}

// S3ServerSideEncryption is the server-side encryption an upload asks for.
type S3ServerSideEncryption struct {
	// mode is the encryption: "kms" sends x-amz-server-side-encryption:
	// aws:kms.
	// +kubebuilder:validation:Enum=kms
	// +required
	Mode string `json:"mode"`
	// kmsKeyID is sent as x-amz-server-side-encryption-aws-kms-key-id, as
	// given. Required: without a key id the store chooses the key, and AWS S3
	// and Huawei OBS both choose their platform's managed key, not the
	// bucket's default key. For the bucket's default, leave
	// serverSideEncryption unset instead.
	// +kubebuilder:validation:MinLength=1
	// +required
	KMSKeyID string `json:"kmsKeyID"`
}

// SlapdBackupPhase represents the lifecycle phase of a backup.
type SlapdBackupPhase string

const (
	BackupPhasePending   SlapdBackupPhase = "Pending"
	BackupPhaseRunning   SlapdBackupPhase = "Running"
	BackupPhaseCompleted SlapdBackupPhase = "Completed"
	BackupPhaseFailed    SlapdBackupPhase = "Failed"
)

// SlapdBackupSpec defines the desired state of SlapdBackup. A SlapdBackup is an
// on-demand, run-once backup of one SlapdDatabase's data tree to S3, taken via
// slapcat in a co-located Job (see ADR-014). Spec fields are effectively
// immutable once the backup has run.
type SlapdBackupSpec struct {
	// databaseRef is the name of the SlapdDatabase to back up. Must be in the
	// same namespace.
	// +required
	DatabaseRef string `json:"databaseRef"`
	// storage configures the S3 target for the backup artifact.
	// +required
	Storage S3StorageSpec `json:"storage"`
	// compression for the LDIF artifact. Only "gzip" is supported in the MVP.
	// +kubebuilder:default=gzip
	// +kubebuilder:validation:Enum=gzip
	// +optional
	Compression string `json:"compression,omitempty"`
	// podAffinity controls whether the backup Job is pinned (required
	// PodAffinity, topologyKey kubernetes.io/hostname) to the node of the target
	// slapd pod, which it must co-locate with to mount the ReadWriteOnce data
	// PVC. Default true. Set false only when the cluster forbids co-scheduling
	// Jobs onto data nodes — a node able to mount the PVC must then be available.
	//
	// Tristate (*bool): an explicit false must round-trip through the API server
	// unchanged, which a plain bool + omitempty + kubebuilder:default does not
	// guarantee.
	// +kubebuilder:default=true
	// +optional
	PodAffinity *bool `json:"podAffinity,omitempty"`
}

// SlapdBackupStatus defines the observed state of SlapdBackup.
type SlapdBackupStatus struct {
	// phase summarises the backup's lifecycle state.
	// +optional
	Phase SlapdBackupPhase `json:"phase,omitempty"`
	// jobName is the name of the Job the controller created to run the backup.
	// +optional
	JobName string `json:"jobName,omitempty"`
	// startedAt is when the backup Job started running.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`
	// completedAt is when the backup finished (success or failure).
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
	// path is the S3 key of the backup set's manifest
	// ("<prefix>/<cluster>/<database>/<timestamp>/manifest.json"). A backup
	// taken before backup sets has the key of its single object here.
	// +optional
	Path string `json:"path,omitempty"`
	// sizeBytes is the size of the uploaded artifact in bytes: the sum of the
	// set's parts.
	// +optional
	SizeBytes int64 `json:"sizeBytes,omitempty"`
	// sourcePod is the slapd pod the artifact was read from (today always
	// "<cluster>-0" — the backup Job co-locates with pod-0). A backup is one
	// pod's view of the DIT, not the cluster's; recording which pod makes that
	// explicit and is the first thing to look at when a restored tree is missing
	// a write that was ACKed before the backup (ADR-014 amendment 2026-09-12).
	// +optional
	SourcePod string `json:"sourcePod,omitempty"`
	// sourceContextCSN is the source pod's contextCSN vector for the database's
	// suffix, read when the backup Job was created. It is the queryable copy of
	// the vector the artifact itself embeds, and pins the artifact's position in
	// the replication timeline. Empty when the database has no contextCSN (an
	// unreplicated database has no syncprov overlay) or when the read failed —
	// a failed read never fails the backup.
	// +optional
	SourceContextCSN []string `json:"sourceContextCSN,omitempty"`
	// observedGeneration is the .metadata.generation the controller last reconciled.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// conditions holds standard Kubernetes condition entries. Besides "Complete",
	// a backup carries "SourceConverged": whether the SlapdCluster reported its
	// replicas converged (its own ReplicationConverged condition) at backup time.
	// It is a record, never a gate — a backup always takes a backup.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=sb
// +kubebuilder:printcolumn:name="Database",type=string,JSONPath=`.spec.databaseRef`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Source",type=string,priority=1,JSONPath=`.status.sourcePod`
// +kubebuilder:printcolumn:name="Completed",type=date,JSONPath=`.status.completedAt`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// SlapdBackup is the Schema for the slapdbackups API. Each instance is one
// on-demand backup of a SlapdDatabase's data tree to S3. See ADR-014.
type SlapdBackup struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired backup.
	// +required
	Spec SlapdBackupSpec `json:"spec"`

	// status defines the observed state of the backup.
	// +optional
	Status SlapdBackupStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// SlapdBackupList contains a list of SlapdBackup.
type SlapdBackupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []SlapdBackup `json:"items"`
}

func init() {
	SchemeBuilder.Register(&SlapdBackup{}, &SlapdBackupList{})
}

// PodAffinityEnabled reports whether the backup Job should be node-pinned to the
// target slapd pod, treating an unset (nil) PodAffinity as the documented
// default (true).
func (sb *SlapdBackup) PodAffinityEnabled() bool {
	if sb.Spec.PodAffinity == nil {
		return true
	}
	return *sb.Spec.PodAffinity
}
