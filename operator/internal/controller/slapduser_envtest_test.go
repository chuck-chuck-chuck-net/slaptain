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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-060: the SlapdUser controller's gates that run before any LDAP, against
// a real API server. No SlapdCluster exists in these namespaces, so a pass
// that got past its gates would fail reading one: a gate that holds is a pass
// that returns without error and says why.
var _ = Describe("SlapdUser controller gates (ADR-060)", func() {
	const (
		suffix = "o=x"
		dbName = "db"
	)
	ctx := context.Background()
	var (
		ns  string
		r   *SlapdUserReconciler
		seq int
	)

	BeforeEach(func() {
		seq++
		ns = fmt.Sprintf("slapduser-ctl-%d", seq)
		Expect(k8sClient.Create(ctx, &corev1.Namespace{Name: ns})).To(Succeed())
		r = &SlapdUserReconciler{Client: k8sClient, Scheme: k8sClient.Scheme()}
	})

	user := func(name, dn string) *ldapv1alpha1.SlapdUser {
		su := &ldapv1alpha1.SlapdUser{}
		su.Name, su.Namespace = name, ns
		su.Spec.DatabaseRef = dbName
		su.Spec.DN = dn
		su.Spec.ObjectClasses = []string{"organizationalRole"}
		Expect(k8sClient.Create(ctx, su)).To(Succeed())
		return su
	}
	database := func(phase ldapv1alpha1.SlapdDatabasePhase) {
		db := &ldapv1alpha1.SlapdDatabase{}
		db.Name, db.Namespace = dbName, ns
		db.Spec.ClusterRef = "absent-cluster"
		db.Spec.Suffix = suffix
		db.Spec.Replication.RIDSegment = ptr.To[int32](1)
		Expect(k8sClient.Create(ctx, db)).To(Succeed())
		if phase != "" {
			db.Status.Phase = phase
			Expect(k8sClient.Status().Update(ctx, db)).To(Succeed())
		}
	}
	reconcile := func(su *ldapv1alpha1.SlapdUser) (ctrl.Result, error) {
		return r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(su)})
	}
	// passes reconciles su, wants no error, and returns its fresh status.
	passes := func(su *ldapv1alpha1.SlapdUser) ldapv1alpha1.SlapdUserStatus {
		GinkgoHelper()
		res, err := reconcile(su)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(BeNumerically(">", 0), "every pass requeues: there is no Secret watch")
		got := &ldapv1alpha1.SlapdUser{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(su), got)).To(Succeed())
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))
		return got.Status
	}
	cond := func(st ldapv1alpha1.SlapdUserStatus, t string) metav1.Condition {
		GinkgoHelper()
		c := meta.FindStatusCondition(st.Conditions, t)
		Expect(c).NotTo(BeNil(), "condition %s missing in %+v", t, st.Conditions)
		return *c
	}

	It("waits with DatabaseNotReady while the database is missing, then while it is not Running", func() {
		su := user("svc", "cn=svc,"+suffix)
		c := cond(passes(su), conditionReady)
		Expect(c.Status).To(Equal(metav1.ConditionFalse))
		Expect(c.Reason).To(Equal(reasonDatabaseNotReady))
		Expect(c.Message).To(ContainSubstring("not found"))

		database("")
		c = cond(passes(su), conditionReady)
		Expect(c.Reason).To(Equal(reasonDatabaseNotReady))
		Expect(c.Message).To(ContainSubstring("not Running"))
	})

	It("refuses a DN outside the suffix with InvalidDN", func() {
		database(ldapv1alpha1.DatabasePhaseRunning)
		c := cond(passes(user("svc", "cn=svc,o=elsewhere")), conditionReady)
		Expect(c.Status).To(Equal(metav1.ConditionFalse))
		Expect(c.Reason).To(Equal(reasonInvalidDN))
	})

	It("marks both claimants of one DN DuplicateDN, writes neither, and clears it when one goes", func() {
		database(ldapv1alpha1.DatabasePhaseRunning)
		a := user("a", "cn=Dovecot, ou=config,"+suffix)
		b := user("b", "cn=dovecot,ou=config,"+suffix)
		user("elsewhere", "cn=other,ou=config,"+suffix)

		for _, pair := range [][2]*ldapv1alpha1.SlapdUser{{a, b}, {b, a}} {
			st := passes(pair[0])
			d := cond(st, conditionDuplicateDN)
			Expect(d.Status).To(Equal(metav1.ConditionTrue))
			Expect(d.Reason).To(Equal(reasonDuplicateDN))
			Expect(d.Message).To(ContainSubstring(pair[1].Name))
			ready := cond(st, conditionReady)
			Expect(ready.Status).To(Equal(metav1.ConditionFalse))
			Expect(ready.Reason).To(Equal(reasonDuplicateDN))
		}

		Expect(k8sClient.Delete(ctx, b)).To(Succeed())
		// Now a goes past the gate and fails on the absent SlapdCluster:
		// proof the gate was what stopped it before.
		_, err := reconcile(a)
		Expect(err).To(MatchError(ContainSubstring("absent-cluster")))
		got := &ldapv1alpha1.SlapdUser{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), got)).To(Succeed())
		d := cond(got.Status, conditionDuplicateDN)
		Expect(d.Status).To(Equal(metav1.ConditionFalse))
		Expect(d.Reason).To(Equal(reasonUniqueDN))
		Expect(cond(got.Status, conditionReady).Reason).To(Equal(reasonReconcileError))
	})

	It("ends a pass quietly when the SlapdUser is gone by the time its status is applied", func() {
		// The cache can still serve a SlapdUser the API server has deleted;
		// the pass then runs on the stale copy and its status apply finds
		// nothing. That is the deletion having won, not a failure.
		su := user("gone", "cn=gone,"+suffix)
		stale := su.DeepCopy()
		Expect(k8sClient.Delete(ctx, su)).To(Succeed())
		r.Client = staleUserClient{Client: k8sClient, user: stale}
		_, err := reconcile(su)
		Expect(err).NotTo(HaveOccurred())
	})

	It("does not count a SlapdUser of another database as a claimant", func() {
		database(ldapv1alpha1.DatabasePhaseRunning)
		a := user("a", "cn=svc,"+suffix)
		other := &ldapv1alpha1.SlapdUser{}
		other.Name, other.Namespace = "other-db", ns
		other.Spec.DatabaseRef = "another"
		other.Spec.DN = "cn=svc," + suffix
		Expect(k8sClient.Create(ctx, other)).To(Succeed())

		_, err := reconcile(a)
		Expect(err).To(HaveOccurred()) // past the gate, on to the absent cluster
		got := &ldapv1alpha1.SlapdUser{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(a), got)).To(Succeed())
		Expect(cond(got.Status, conditionDuplicateDN).Status).To(Equal(metav1.ConditionFalse))
	})
})

// staleUserClient serves one SlapdUser from a copy taken before it was
// deleted, as a lagging cache does; everything else reaches the API server.
type staleUserClient struct {
	client.Client
	user *ldapv1alpha1.SlapdUser
}

func (c staleUserClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if su, ok := obj.(*ldapv1alpha1.SlapdUser); ok && key == client.ObjectKeyFromObject(c.user) {
		c.user.DeepCopyInto(su)
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}
