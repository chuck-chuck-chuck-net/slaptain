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

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-056 decision 4: slapd cannot change a database's session log on a
// running server, so a delta-syncrepl database takes its journal and nothing
// else. syncprovSessionlogSource admits unset or Accesslog, syncprovSessionlog
// admits unset only, and each refusal says the other values return when slapd
// can make the change live. Accesslog still requires the two switches that
// produce the journal (replication.enabled and deltaSync).
//
// These specs run against the REAL CRD envtest installed, so they also answer
// whether the rules install at all: a CEL expression the API server rejects
// takes the whole SlapdDatabase schema down with it, and that shows up here as
// the VALID create failing.

var sessionlogSourceAdmissionSeq int

func sessionlogSourceNamespace(ctx context.Context) string {
	sessionlogSourceAdmissionSeq++
	ns := fmt.Sprintf("sessionlog-source-%d", sessionlogSourceAdmissionSeq)
	Expect(k8sClient.Create(ctx, &corev1.Namespace{
		Name: ns,
	})).To(Succeed())
	return ns
}

// dbWithSessionlogSource builds an otherwise-valid SlapdDatabase carrying the
// given source, in-memory size (nil for omitted) and replication switches (nil
// for omitted, i.e. the CRD defaults of true).
func dbWithSessionlogSource(
	ns, source string, sessionlog *int32, enabled, deltaSync *bool,
) *ldapv1alpha1.SlapdDatabase {
	segment := int32(0)
	return &ldapv1alpha1.SlapdDatabase{
		Name: testDefaultDB, Namespace: ns,
		Spec: ldapv1alpha1.SlapdDatabaseSpec{
			ClusterRef: testClusterName,
			Suffix:     "dc=example,dc=org",
			Replication: ldapv1alpha1.DatabaseReplicationConfig{
				Enabled:                  enabled,
				DeltaSync:                deltaSync,
				RIDSegment:               &segment,
				SyncprovSessionlog:       sessionlog,
				SyncprovSessionlogSource: source,
			},
		},
	}
}

var _ = Describe("syncprovSessionlogSource and syncprovSessionlog admission (ADR-056)", func() {
	ctx := context.Background()
	i := func(v int32) *int32 { return &v }
	b := func(v bool) *bool { return &v }

	It("admits a database that sets neither field", func() {
		// The proof that the rules INSTALLED.
		ns := sessionlogSourceNamespace(ctx)
		Expect(k8sClient.Create(ctx, dbWithSessionlogSource(ns, "", nil, nil, nil))).To(Succeed())
	})

	It("admits Accesslog on a replicated delta-sync database", func() {
		ns := sessionlogSourceNamespace(ctx)
		Expect(k8sClient.Create(ctx, dbWithSessionlogSource(ns,
			ldapv1alpha1.SyncprovSessionlogSourceAccesslog, nil, b(true), b(true)))).To(Succeed())
	})

	It("admits a database excluded from replication that sets neither field", func() {
		ns := sessionlogSourceNamespace(ctx)
		Expect(k8sClient.Create(ctx, dbWithSessionlogSource(ns, "", nil, b(false), nil))).To(Succeed())
	})

	It("refuses InMemory, saying when it returns", func() {
		ns := sessionlogSourceNamespace(ctx)
		err := k8sClient.Create(ctx, dbWithSessionlogSource(ns,
			ldapv1alpha1.SyncprovSessionlogSourceInMemory, nil, nil, nil))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("syncprovSessionlogSource"))
		Expect(err.Error()).To(ContainSubstring("running server"))
		Expect(err.Error()).To(ContainSubstring("ADR-056"))
	})

	DescribeTable("refuses any syncprovSessionlog, saying when it returns",
		func(v int32) {
			ns := sessionlogSourceNamespace(ctx)
			err := k8sClient.Create(ctx, dbWithSessionlogSource(ns, "", i(v), nil, nil))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("syncprovSessionlog"))
			Expect(err.Error()).To(ContainSubstring("running server"))
			Expect(err.Error()).To(ContainSubstring("ADR-056"))
		},
		Entry("5000", int32(5000)),
		Entry("0", int32(0)),
	)

	It("refuses an unknown source value", func() {
		ns := sessionlogSourceNamespace(ctx)
		err := k8sClient.Create(ctx, dbWithSessionlogSource(ns, "accesslog", nil, nil, nil))
		Expect(err).To(HaveOccurred(),
			"a typo must not resolve to the default silently")
	})

	It("refuses Accesslog on a database excluded from replication", func() {
		ns := sessionlogSourceNamespace(ctx)
		err := k8sClient.Create(ctx, dbWithSessionlogSource(ns,
			ldapv1alpha1.SyncprovSessionlogSourceAccesslog, nil, b(false), nil))
		Expect(err).To(HaveOccurred(),
			"a non-replicated database has no accesslog DB, so there is no journal to source from")
		Expect(err.Error()).To(ContainSubstring("deltaSync"))
	})

	It("refuses Accesslog on a database with deltaSync off", func() {
		ns := sessionlogSourceNamespace(ctx)
		err := k8sClient.Create(ctx, dbWithSessionlogSource(ns,
			ldapv1alpha1.SyncprovSessionlogSourceAccesslog, nil, nil, b(false)))
		Expect(err).To(HaveOccurred(),
			"plain syncrepl writes no accesslog, so there is nothing to source the session log from")
	})
})
