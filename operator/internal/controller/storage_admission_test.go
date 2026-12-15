/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// storage.s3 (ADR-014 amendment 2026-12-14, decisions 4 and 5): a field that
// cannot be honoured is refused, never ignored (ADR-024). credentialsSecretName
// belongs to the secret source and to no other; podLabels cannot take over the
// operator's own labels. Run against the real CRDs envtest installed, so an
// admitted create also proves the rules installed.

var storageAdmissionSeq int

func backupWithStorage(ctx context.Context, st ldapv1alpha1.S3StorageSpec) *ldapv1alpha1.SlapdBackup {
	storageAdmissionSeq++
	ns := fmt.Sprintf("storage-admission-%d", storageAdmissionSeq)
	Expect(k8sClient.Create(ctx, &corev1.Namespace{Name: ns})).To(Succeed())
	if st.Bucket == "" {
		st.Bucket = "b"
	}
	return &ldapv1alpha1.SlapdBackup{Name: "bk", Namespace: ns,
		Spec: ldapv1alpha1.SlapdBackupSpec{DatabaseRef: "absent", Storage: st}}
}

var _ = Describe("storage.s3 credential source, identity, addressing and encryption admission (ADR-014)", func() {
	ctx := context.Background()

	DescribeTable("admits",
		func(st ldapv1alpha1.S3StorageSpec) {
			sb := backupWithStorage(ctx, st)
			want := *sb.Spec.Storage.DeepCopy() // Create overwrites sb with what was stored
			Expect(k8sClient.Create(ctx, sb)).To(Succeed())
			// Stored as written: a field the CRD does not know is pruned
			// silently, which is the ignoring this guards against.
			got := &ldapv1alpha1.SlapdBackup{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sb), got)).To(Succeed())
			Expect(got.Spec.Storage).To(Equal(want))
		},
		Entry("a Secret with the source unset, as before", ldapv1alpha1.S3StorageSpec{CredentialsSecretName: "s3"}),
		Entry("a Secret with source secret", ldapv1alpha1.S3StorageSpec{
			CredentialsSource: srcSecret, CredentialsSecretName: "s3"}),
		Entry("aws without a Secret", ldapv1alpha1.S3StorageSpec{CredentialsSource: srcAWS, ServiceAccountName: testServiceAccount}),
		Entry("huawei-cce-pod-identity without a Secret, with labels and annotations", ldapv1alpha1.S3StorageSpec{
			CredentialsSource: srcHuawei, ServiceAccountName: testServiceAccount,
			PodLabels:      map[string]string{"example.com/injection": "on", "app.kubernetes.io/part-of": "identity-store"},
			PodAnnotations: map[string]string{"example.com/role": "arn:example"}}),
		Entry("virtual addressing and KMS with a key id", ldapv1alpha1.S3StorageSpec{
			CredentialsSecretName: "s3", Addressing: addrVirtual,
			ServerSideEncryption: &ldapv1alpha1.S3ServerSideEncryption{Mode: sseKMS, KMSKeyID: "key-1"}}),
	)

	DescribeTable("refuses",
		func(st ldapv1alpha1.S3StorageSpec, want string) {
			err := k8sClient.Create(ctx, backupWithStorage(ctx, st))
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "got %v", err)
			Expect(err.Error()).To(ContainSubstring(want))
		},
		Entry("no Secret with the source unset", ldapv1alpha1.S3StorageSpec{},
			"credentialsSecretName is required when credentialsSource is secret"),
		Entry("no Secret with source secret", ldapv1alpha1.S3StorageSpec{CredentialsSource: srcSecret},
			"credentialsSecretName is required when credentialsSource is secret"),
		Entry("a Secret with source aws, which would be ignored", ldapv1alpha1.S3StorageSpec{
			CredentialsSource: srcAWS, CredentialsSecretName: "s3"},
			"credentialsSecretName is used only by credentialsSource secret"),
		Entry("a Secret with the pod-identity source", ldapv1alpha1.S3StorageSpec{
			CredentialsSource: srcHuawei, CredentialsSecretName: "s3"},
			"credentialsSecretName is used only by credentialsSource secret"),
		Entry("an unknown source", ldapv1alpha1.S3StorageSpec{CredentialsSource: "gcp"}, "credentialsSource"),
		Entry("an unknown addressing", ldapv1alpha1.S3StorageSpec{CredentialsSecretName: "s3", Addressing: "dns"},
			"addressing"),
		Entry("an unknown encryption mode", ldapv1alpha1.S3StorageSpec{CredentialsSecretName: "s3",
			ServerSideEncryption: &ldapv1alpha1.S3ServerSideEncryption{Mode: "AES256"}}, "mode"),
		// Without a key id the store picks the key, and AWS S3 and OBS both pick
		// their platform key, not the bucket's default (measured 2026-12-15).
		Entry("KMS without a key id", ldapv1alpha1.S3StorageSpec{CredentialsSecretName: "s3",
			ServerSideEncryption: &ldapv1alpha1.S3ServerSideEncryption{Mode: sseKMS}}, "kmsKeyID"),
		Entry("a pod label the operator owns", ldapv1alpha1.S3StorageSpec{CredentialsSecretName: "s3",
			PodLabels: map[string]string{"app.kubernetes.io/component": labelMine}}, "podLabels may not set"),
		Entry("a pod label under the operator's prefix", ldapv1alpha1.S3StorageSpec{CredentialsSecretName: "s3",
			PodLabels: map[string]string{"ldap.chuck-chuck-chuck.net/cluster": "x"}}, "podLabels may not set"),
	)
})
