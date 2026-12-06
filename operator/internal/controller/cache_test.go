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
	"reflect"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/cache"
)

const (
	nsDirectory = "directory"
	nsStaging   = "directory-staging"
)

func TestParseWatchNamespaces(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    []string
		wantErr string // substring the error must carry; "" = no error
	}{
		{name: "unset", raw: "", want: nil},
		{name: "whitespace only", raw: "  \t ", want: nil},
		{name: "commas only", raw: " , ,, ", want: nil},
		{name: "one", raw: nsDirectory, want: []string{nsDirectory}},
		{name: "two", raw: "directory,directory-staging", want: []string{nsDirectory, nsStaging}},
		{name: "trimmed", raw: " directory , directory-staging\n", want: []string{nsDirectory, nsStaging}},
		{name: "empty elements dropped", raw: ",directory,,directory-staging,", want: []string{nsDirectory, nsStaging}},
		{name: "deduplicated in first-seen order", raw: "b,a,b,a", want: []string{"b", "a"}},
		{name: "uppercase is not a namespace", raw: "directory,LDAP", wantErr: `"LDAP"`},
		{name: "interior space is not a namespace", raw: "ld ap", wantErr: `"ld ap"`},
		{name: "a selector is not a namespace", raw: "directory,*", wantErr: `"*"`},
		{name: "too long", raw: strings.Repeat("a", 64), wantErr: strings.Repeat("a", 64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseWatchNamespaces(tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parseWatchNamespaces(%q) error = %v, want one naming %s", tc.raw, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseWatchNamespaces(%q) error = %v", tc.raw, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("parseWatchNamespaces(%q) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}

// Unconfined, the options are what ADR-044 built and nothing more: a
// DefaultNamespaces map, even an empty one, is a different cache.
func TestCacheOptionsUnconfinedIsTodaysCache(t *testing.T) {
	opts := CacheOptions()
	if opts.DefaultNamespaces != nil {
		t.Errorf("DefaultNamespaces = %v, want nil (every namespace)", opts.DefaultNamespaces)
	}
	for obj, by := range opts.ByObject {
		if by.Namespaces != nil {
			t.Errorf("%s: ByObject.Namespaces = %v, want nil", typeName(obj), by.Namespaces)
		}
	}
	if len(opts.ByObject) != len(labelFilteredKinds) {
		t.Errorf("ByObject has %d kinds, want %d", len(opts.ByObject), len(labelFilteredKinds))
	}
}

// Confined, the cache lists exactly the given namespaces, and every filtered
// kind keeps its label selector and leaves Namespaces nil so it inherits
// DefaultNamespaces (controller-runtime's defaulting). A ByObject entry with
// its own Namespaces would escape the confinement for that kind.
func TestCacheOptionsConfinedKeepsTheLabelFilter(t *testing.T) {
	opts := CacheOptions(nsDirectory, nsStaging)
	got := make([]string, 0, len(opts.DefaultNamespaces))
	for ns := range opts.DefaultNamespaces {
		got = append(got, ns)
	}
	slices.Sort(got)
	if !reflect.DeepEqual(got, []string{nsDirectory, nsStaging}) {
		t.Errorf("DefaultNamespaces keys = %v, want [directory directory-staging]", got)
	}
	labelled := labels.Set{LabelCluster: goldenClusterName}
	unlabelled := labels.Set{labelManagedBy: managedBy}
	if len(opts.ByObject) != len(labelFilteredKinds) {
		t.Errorf("ByObject has %d kinds, want %d", len(opts.ByObject), len(labelFilteredKinds))
	}
	for obj, by := range opts.ByObject {
		if by.Label == nil || !by.Label.Matches(labelled) || by.Label.Matches(unlabelled) {
			t.Errorf("%s: selector %v lost the %s filter", typeName(obj), by.Label, LabelCluster)
		}
		if by.Namespaces != nil {
			t.Errorf("%s: ByObject.Namespaces = %v, want nil so it inherits DefaultNamespaces", typeName(obj), by.Namespaces)
		}
	}
	if opts.DefaultLabelSelector != nil {
		t.Errorf("DefaultLabelSelector = %v; it would filter the slaptain CRs too", opts.DefaultLabelSelector)
	}
}

// The options above are only the request; this asks a real API server what a
// cache built from them holds. A labelled Secret in a namespace outside the set
// must stay out, and inside the set ADR-044's filter must still keep an
// unlabelled one out.
var _ = Describe("a confined cache holds only its namespaces (ADR-053)", func() {
	It("lists the labelled Secret of the watched namespace and nothing else", func() {
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		secret := func(ns, name string, l map[string]string) {
			Expect(k8sClient.Create(ctx, &corev1.Secret{
				Name: name, Namespace: ns, Labels: l,
			})).To(Succeed())
		}
		for _, ns := range []string{"watched-ns", "unwatched-ns"} {
			Expect(k8sClient.Create(ctx, &corev1.Namespace{Name: ns})).To(Succeed())
			secret(ns, "labelled", map[string]string{LabelCluster: goldenClusterName})
		}
		secret("watched-ns", "unlabelled", nil)

		opts := CacheOptions("watched-ns")
		opts.Scheme = scheme.Scheme
		c, err := cache.New(cfg, opts)
		Expect(err).NotTo(HaveOccurred())
		go func() { _ = c.Start(ctx) }()
		Expect(c.WaitForCacheSync(ctx)).To(BeTrue())

		var list corev1.SecretList
		Expect(c.List(ctx, &list)).To(Succeed())
		got := make([]string, 0, len(list.Items))
		for _, s := range list.Items {
			got = append(got, s.Namespace+"/"+s.Name)
		}
		Expect(got).To(ConsistOf("watched-ns/labelled"))
	})
})
