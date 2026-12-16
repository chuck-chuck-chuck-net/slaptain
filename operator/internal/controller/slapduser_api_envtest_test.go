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
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The SlapdUser API refuses at admission what the controller could only
// refuse later, per account and at every site (ADR-060): a dn or databaseRef
// changed under a live account, an attribute that bypasses objectClasses or
// password, and a password with no key named.
//
// These specs run against the REAL CRD envtest installed, so the valid creates
// also prove the rules installed at all.

var slapdUserAdmissionSeq int

func slapdUserAdmissionNamespace(ctx context.Context) string {
	slapdUserAdmissionSeq++
	ns := fmt.Sprintf("slapduser-api-%d", slapdUserAdmissionSeq)
	Expect(k8sClient.Create(ctx, &corev1.Namespace{
		Name: ns,
	})).To(Succeed())
	return ns
}

func slapdUserIn(ns string) *ldapv1alpha1.SlapdUser {
	return &ldapv1alpha1.SlapdUser{
		Name: "dovecot", Namespace: ns,
		Spec: ldapv1alpha1.SlapdUserSpec{
			DatabaseRef:   "example",
			DN:            "cn=dovecot,ou=config,o=example",
			ObjectClasses: []string{"organizationalRole", "simpleSecurityObject"},
			Attributes:    map[string][]string{"description": {"Dovecot bind account"}},
			Password: &ldapv1alpha1.SlapdUserPassword{
				SecretRef: ldapv1alpha1.SlapdUserSecretRef{Name: "dovecot-ldap", Key: "current", PreviousKey: "previous"},
			},
		},
	}
}

// attrRefusal is the attributes rule's own message, so a refusal for any
// other reason does not count.
const attrRefusal = "attributes may not name objectClass or userPassword"

// expectRefused wants a validation error that mentions want: the field path,
// or the rule's message where the rule is CEL.
func expectRefused(err error, want string) {
	GinkgoHelper()
	Expect(err).To(HaveOccurred(), "admitted; want a refusal mentioning %q", want)
	Expect(apierrors.IsInvalid(err)).To(BeTrue(), "want a validation error, got: %v", err)
	Expect(err.Error()).To(ContainSubstring(want))
}

var _ = Describe("SlapdUser admission (ADR-060)", func() {
	ctx := context.Background()

	It("admits the ADR's example and defaults ensure to present", func() {
		su := slapdUserIn(slapdUserAdmissionNamespace(ctx))
		Expect(k8sClient.Create(ctx, su)).To(Succeed())
		got := &ldapv1alpha1.SlapdUser{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(su), got)).To(Succeed())
		Expect(got.Spec.Ensure).To(Equal(ldapv1alpha1.EnsurePresent))
	})

	It("admits pwdPolicySubentry in attributes", func() {
		su := slapdUserIn(slapdUserAdmissionNamespace(ctx))
		su.Spec.Attributes["pwdPolicySubentry"] = []string{"cn=service,ou=policies,o=example"}
		Expect(k8sClient.Create(ctx, su)).To(Succeed())
	})

	It("admits a change to a mutable field", func() {
		su := slapdUserIn(slapdUserAdmissionNamespace(ctx))
		Expect(k8sClient.Create(ctx, su)).To(Succeed())
		su.Spec.Ensure = ldapv1alpha1.EnsureAbsent
		su.Spec.Password.SecretRef.PreviousKey = ""
		Expect(k8sClient.Update(ctx, su)).To(Succeed())
	})

	DescribeTable("refuses changing an immutable field",
		func(want string, mutate func(*ldapv1alpha1.SlapdUser)) {
			su := slapdUserIn(slapdUserAdmissionNamespace(ctx))
			Expect(k8sClient.Create(ctx, su)).To(Succeed())
			mutate(su)
			expectRefused(k8sClient.Update(ctx, su), want)
		},
		Entry("dn", "dn is immutable", func(su *ldapv1alpha1.SlapdUser) { su.Spec.DN = "cn=imap,ou=config,o=example" }),
		Entry("databaseRef", "databaseRef is immutable", func(su *ldapv1alpha1.SlapdUser) { su.Spec.DatabaseRef = "example-moved" }),
	)

	DescribeTable("refuses on create",
		func(want string, mutate func(*ldapv1alpha1.SlapdUser)) {
			su := slapdUserIn(slapdUserAdmissionNamespace(ctx))
			mutate(su)
			expectRefused(k8sClient.Create(ctx, su), want)
		},
		Entry("an empty dn", "spec.dn", func(su *ldapv1alpha1.SlapdUser) { su.Spec.DN = "" }),
		Entry("an empty databaseRef", "spec.databaseRef", func(su *ldapv1alpha1.SlapdUser) { su.Spec.DatabaseRef = "" }),
		Entry("an ensure outside present|absent", "spec.ensure", func(su *ldapv1alpha1.SlapdUser) { su.Spec.Ensure = "Present" }),
		Entry("an empty secret key", "spec.password.secretRef.key", func(su *ldapv1alpha1.SlapdUser) { su.Spec.Password.SecretRef.Key = "" }),
		Entry("an empty secret name", "spec.password.secretRef.name", func(su *ldapv1alpha1.SlapdUser) { su.Spec.Password.SecretRef.Name = "" }),
		Entry("objectClass in attributes", attrRefusal, func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes["objectClass"] = []string{"top"}
		}),
		Entry("userPassword in attributes", attrRefusal, func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes["userPassword"] = []string{"{SSHA}x"}
		}),
		Entry("USERPASSWORD in another case", attrRefusal, func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes["USERPASSWORD"] = []string{"{SSHA}x"}
		}),
		Entry("userPassword with an option", attrRefusal, func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes["userPassword;binary"] = []string{"x"}
		}),
		Entry("userPassword by OID", attrRefusal, func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes["2.5.4.35"] = []string{"x"}
		}),
		Entry("objectClass by OID", attrRefusal, func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes["2.5.4.0"] = []string{"top"}
		}),
	)

	// A Go client cannot omit key: it is not omitempty. Only a raw object
	// shows that the field is required, not merely non-empty.
	It("refuses a password whose secretRef names no key", func() {
		ns := slapdUserAdmissionNamespace(ctx)
		u := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": ldapv1alpha1.GroupVersion.String(),
			"kind":       "SlapdUser",
			"metadata":   map[string]any{"name": "nokey", "namespace": ns},
			"spec": map[string]any{
				"databaseRef": "example",
				"dn":          "cn=nokey,ou=config,o=example",
				"password":    map[string]any{"secretRef": map[string]any{"name": "dovecot-ldap"}},
			},
		}}
		expectRefused(k8sClient.Create(ctx, u), "spec.password.secretRef.key")
	})
})
