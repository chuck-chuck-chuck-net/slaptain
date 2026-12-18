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

package controller

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// sourceCSN is a contextCSN of serverID 1.
const sourceCSN = "20260912104300.000000Z#000000#001#000000"

// A backup records its circumstances; it never judges them (ADR-014 amendment
// 2026-09-12). sourceConvergedCondition therefore CONSUMES the SlapdCluster's
// ReplicationConverged condition — the signal regular operations already
// maintain — and must never re-derive convergence of its own.

func replicatedCluster(conds ...metav1.Condition) *ldapv1alpha1.SlapdCluster {
	return &ldapv1alpha1.SlapdCluster{
		Name: testClusterName, Namespace: "ns",
		Spec: ldapv1alpha1.SlapdClusterSpec{
			Replicas:    3,
			Replication: ldapv1alpha1.SlapdReplicationConfig{Enabled: true},
		},
		Status: ldapv1alpha1.SlapdClusterStatus{Conditions: conds},
	}
}

// What a backup records from a cluster whose convergence is unknown, and the
// message of one that is not replicated.
const (
	wantConvergenceUnknown = "ConvergenceUnknown"
	wantNotReplicatedMsg   = "not replicated"
)

func TestSourceConvergedCondition(t *testing.T) {
	now := metav1.Now()

	tests := []struct {
		name       string
		cluster    *ldapv1alpha1.SlapdCluster
		wantStatus metav1.ConditionStatus
		wantReason string
		wantMsgHas string
	}{
		{
			name: "cluster reports converged",
			cluster: replicatedCluster(metav1.Condition{
				Type:    replicationConvergedCondition,
				Status:  metav1.ConditionTrue,
				Reason:  reasonCSNsMatch,
				Message: testConvergedMessage,
			}),
			wantStatus: metav1.ConditionTrue,
			wantReason: "ClusterConverged",
			wantMsgHas: testConvergedMessage,
		},
		{
			// The incident shape: pod-0 lagged the write that had just been
			// ACKed on another pod. The backup still runs, but says so.
			name: "cluster reports divergence",
			cluster: replicatedCluster(metav1.Condition{
				Type:    replicationConvergedCondition,
				Status:  metav1.ConditionFalse,
				Reason:  reasonCSNsDiverged,
				Message: "local CSN divergence: 3.0s lag across 3 pods",
			}),
			wantStatus: metav1.ConditionFalse,
			wantReason: "ClusterDiverged",
			wantMsgHas: "3.0s lag across 3 pods",
		},
		{
			name: "cluster reports unknown",
			cluster: replicatedCluster(metav1.Condition{
				Type:    replicationConvergedCondition,
				Status:  metav1.ConditionUnknown,
				Reason:  "Whatever",
				Message: "no idea",
			}),
			wantStatus: metav1.ConditionUnknown,
			wantReason: wantConvergenceUnknown,
			wantMsgHas: "no idea",
		},
		{
			// Replication is on but the cluster has not produced the signal yet
			// (too few CSN sets, monitoring not yet run). Unknown, not True:
			// silence is not evidence of convergence.
			name:       "replicated cluster without the condition",
			cluster:    replicatedCluster(),
			wantStatus: metav1.ConditionUnknown,
			wantReason: reasonNoConvergenceSignal,
			wantMsgHas: replicationConvergedCondition,
		},
		{
			// Nothing to converge WITH: pod-0 is the only writable copy, so the
			// artifact is by construction the whole truth.
			name: "replication disabled",
			cluster: &ldapv1alpha1.SlapdCluster{
				Name: testClusterName, Namespace: "ns",
				Spec: ldapv1alpha1.SlapdClusterSpec{Replicas: 1},
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: reasonNotReplicated,
			wantMsgHas: wantNotReplicatedMsg,
		},
		{
			name: "replication enabled but single replica, no peers",
			cluster: &ldapv1alpha1.SlapdCluster{
				Name: testClusterName, Namespace: "ns",
				Spec: ldapv1alpha1.SlapdClusterSpec{
					Replicas:    1,
					Replication: ldapv1alpha1.SlapdReplicationConfig{Enabled: true},
				},
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: reasonNotReplicated,
			wantMsgHas: wantNotReplicatedMsg,
		},
		{
			// One replica but an external peer: writes can land elsewhere, so
			// this cluster IS a replication participant.
			name: "single replica with an external peer",
			cluster: &ldapv1alpha1.SlapdCluster{
				Name: testClusterName, Namespace: "ns",
				Spec: ldapv1alpha1.SlapdClusterSpec{
					Replicas: 1,
					Replication: ldapv1alpha1.SlapdReplicationConfig{
						Enabled:       true,
						ExternalPeers: []ldapv1alpha1.ExternalPeer{{Name: "siteb"}},
					},
				},
			},
			wantStatus: metav1.ConditionUnknown,
			wantReason: reasonNoConvergenceSignal,
			wantMsgHas: replicationConvergedCondition,
		},
		{
			// #122: below two Ready pods the cluster takes no readings and
			// says Unknown, so a backup cannot record the verdict an earlier,
			// fully Ready pass left behind.
			name: "cluster scaled below two Ready pods",
			cluster: replicatedCluster(metav1.Condition{
				Type:    replicationConvergedCondition,
				Status:  metav1.ConditionUnknown,
				Reason:  reasonNoPodsQueried,
				Message: "no contextCSN queries were made this pass: 1 of 3 read-write pods Ready",
			}),
			wantStatus: metav1.ConditionUnknown,
			wantReason: wantConvergenceUnknown,
			wantMsgHas: reasonNoPodsQueried,
		},
		{
			// A one-pod mesh site carries TooFewPods; it is a participant, so
			// that is what the backup records, as NoConvergenceSignal before.
			name: "single replica with an external peer, TooFewPods",
			cluster: &ldapv1alpha1.SlapdCluster{
				Name: testClusterName, Namespace: "ns",
				Spec: ldapv1alpha1.SlapdClusterSpec{
					Replicas: 1,
					Replication: ldapv1alpha1.SlapdReplicationConfig{
						Enabled:       true,
						ExternalPeers: []ldapv1alpha1.ExternalPeer{{Name: "siteb"}},
					},
				},
				Status: ldapv1alpha1.SlapdClusterStatus{Conditions: []metav1.Condition{{
					Type: replicationConvergedCondition, Status: metav1.ConditionUnknown, Reason: reasonTooFewPods,
				}}},
			},
			wantStatus: metav1.ConditionUnknown,
			wantReason: wantConvergenceUnknown,
			wantMsgHas: reasonTooFewPods,
		},
		{
			// A one-pod cluster with replication on and no peer now carries
			// TooFewPods too (#122). It is still the only writable copy, so
			// the backup says NotReplicated, as it did when the condition was
			// absent; the condition must not turn that into Unknown.
			name: "single replica, no peers, TooFewPods",
			cluster: &ldapv1alpha1.SlapdCluster{
				Name: testClusterName, Namespace: "ns",
				Spec: ldapv1alpha1.SlapdClusterSpec{
					Replicas:    1,
					Replication: ldapv1alpha1.SlapdReplicationConfig{Enabled: true},
				},
				Status: ldapv1alpha1.SlapdClusterStatus{Conditions: []metav1.Condition{{
					Type: replicationConvergedCondition, Status: metav1.ConditionUnknown, Reason: reasonTooFewPods,
				}}},
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: reasonNotReplicated,
			wantMsgHas: wantNotReplicatedMsg,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sourceConvergedCondition(tc.cluster, 7, now)
			if got.Type != backupSourceConvergedCondition {
				t.Errorf("Type = %q, want %q", got.Type, backupSourceConvergedCondition)
			}
			if got.Status != tc.wantStatus {
				t.Errorf("Status = %q, want %q", got.Status, tc.wantStatus)
			}
			if got.Reason != tc.wantReason {
				t.Errorf("Reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if !strings.Contains(got.Message, tc.wantMsgHas) {
				t.Errorf("Message = %q, want it to contain %q", got.Message, tc.wantMsgHas)
			}
			if got.ObservedGeneration != 7 {
				t.Errorf("ObservedGeneration = %d, want 7", got.ObservedGeneration)
			}
			if got.LastTransitionTime.IsZero() {
				t.Error("LastTransitionTime is zero")
			}
		})
	}
}

// The status copy of the source's contextCSN vector must be stable across
// reconciles: the same vector read twice in a different order must not churn
// the status (and therefore must not re-trigger SSA writes).
// TestSourceSuffixHealthyCondition pins the ADR-025 C2 record: a backup taken
// from a pod whose suffix entry is a hidden glue produces an artifact that
// restore preflight will reject, and the SlapdBackup must say so — record-only,
// never refusing the backup. Silence (a failed probe) is Unknown, not True.
func TestSourceSuffixHealthyCondition(t *testing.T) {
	now := metav1.Now()
	tests := []struct {
		name       string
		outcome    suffixProbeOutcome
		detail     string
		wantStatus metav1.ConditionStatus
		wantReason string
		wantInMsg  string
	}{
		{"visible entry is healthy", suffixProbeVisible, "", metav1.ConditionTrue, "SuffixEntryVisible", ""},
		{"glue suffix recorded", suffixProbeGlue, "entryUUID 1a914f3a-43f0-1041-9ed3-896165d17446",
			metav1.ConditionFalse, reasonGlueSuffix, "1a914f3a"},
		{"glue message warns about restore", suffixProbeGlue, "", metav1.ConditionFalse, reasonGlueSuffix, "preflight"},
		{"missing suffix recorded", suffixProbeMissing, "", metav1.ConditionFalse, "SuffixMissing", ""},
		{"probe failure is unknown", suffixProbeError, "dial tcp: timeout",
			metav1.ConditionUnknown, "CheckFailed", "timeout"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cond := sourceSuffixHealthyCondition(tc.outcome, tc.detail, 3, now)
			if cond.Type != backupSuffixHealthyCondition {
				t.Errorf("condition type = %q, want %q", cond.Type, backupSuffixHealthyCondition)
			}
			if cond.Status != tc.wantStatus || cond.Reason != tc.wantReason {
				t.Errorf("condition = (%s, %s, %q), want (%s, %s)",
					cond.Status, cond.Reason, cond.Message, tc.wantStatus, tc.wantReason)
			}
			if tc.wantInMsg != "" && !strings.Contains(cond.Message, tc.wantInMsg) {
				t.Errorf("message %q does not mention %q", cond.Message, tc.wantInMsg)
			}
			if cond.ObservedGeneration != 3 {
				t.Errorf("observedGeneration = %d, want 3", cond.ObservedGeneration)
			}
		})
	}
}

func TestNormalizedCSNVector(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{name: "nil", in: nil, want: nil},
		{name: testCaseEmpty, in: []string{}, want: nil},
		{
			name: "sorted deterministically",
			in: []string{
				"20260912104500.000000Z#000000#003#000000",
				sourceCSN,
			},
			want: []string{
				sourceCSN,
				"20260912104500.000000Z#000000#003#000000",
			},
		},
		{
			name: "duplicates collapsed, blanks dropped",
			in: []string{
				sourceCSN,
				"",
				"  ",
				sourceCSN,
			},
			want: []string{sourceCSN},
		},
		{
			name: "surrounding whitespace trimmed",
			in:   []string{" 20260912104300.000000Z#000000#001#000000 "},
			want: []string{sourceCSN},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizedCSNVector(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v (len %d), want %v (len %d)", got, len(got), tc.want, len(tc.want))
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}

	// The input slice must not be mutated — the caller owns it (it comes
	// straight off an LDAP entry).
	in := []string{"b", "a"}
	_ = normalizedCSNVector(in)
	if in[0] != "b" || in[1] != "a" {
		t.Errorf("input slice was mutated: %v", in)
	}
}

// status.sourcePod must name the pod the Job actually reads. The two facts are
// derived independently (backupSourcePod for the record, buildBackupJob for the
// PVCs and the node pin), so pin them together: a future change that moves the
// backup off pod-0 and forgets the record fails here.
//
// Green from birth — it asserts agreement between two existing behaviours.
// Mutation-checked: returning sc.Name+"-1" from backupSourcePod fails all three
// assertions below (verified 2026-09-12).
func TestBackupSourcePodMatchesJobAffinity(t *testing.T) {
	sc := &ldapv1alpha1.SlapdCluster{
		Name: testClusterName, Namespace: "ns",
		Spec: ldapv1alpha1.SlapdClusterSpec{Replicas: 3},
	}
	sd := &ldapv1alpha1.SlapdDatabase{
		Name: testDefaultDB, Namespace: "ns",
		Spec: ldapv1alpha1.SlapdDatabaseSpec{Suffix: testSuffix},
	}
	sb := &ldapv1alpha1.SlapdBackup{
		Name: "b1", Namespace: "ns",
		Spec: ldapv1alpha1.SlapdBackupSpec{DatabaseRef: testDefaultDB},
	}

	want := backupSourcePod(sc)
	job := buildBackupJob(sb, sd, sc, "init:latest", "operator:latest", "k/e/y.ldif.gz", nil)

	terms := job.Spec.Template.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if len(terms) != 1 {
		t.Fatalf("expected exactly one pod affinity term, got %d", len(terms))
	}
	if got := terms[0].LabelSelector.MatchLabels["statefulset.kubernetes.io/pod-name"]; got != want {
		t.Errorf("Job is pinned to pod %q but status would report %q", got, want)
	}

	var claims []string
	for _, v := range job.Spec.Template.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			claims = append(claims, v.PersistentVolumeClaim.ClaimName)
		}
	}
	for _, prefix := range []string{"config-", "data-"} {
		wantClaim := prefix + want
		found := false
		for _, c := range claims {
			if c == wantClaim {
				found = true
			}
		}
		if !found {
			t.Errorf("Job mounts %v, expected the reported source pod's claim %q", claims, wantClaim)
		}
	}
}
