package e2e_test

import (
	"fmt"
	"os"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// What the operator's service account may do, and where (ADR-053).
//
// Both specs ask the API server, by SubjectAccessReview, what it would allow
// the account that the operator's Deployment runs as. That is the authority
// itself rather than a reading of the ClusterRole: it sees every binding,
// including one to a group the account belongs to, so the review names the
// account's groups as the API server would.
//
// Each refusal is paired with a grant the operator does have. A review for a
// misspelled account is refused everything, and would pass every refusal.

// operatorNamespace is where charts/operator was installed (tests/e2e.sh sets
// it from the lab's operatorNamespace).
var operatorNamespace = envOrDefault("OPERATOR_NAMESPACE", "slaptain-system")

// operatorServiceAccount returns the account the operator's Deployment runs as,
// read off the Deployment rather than assumed from a release name.
func operatorServiceAccount(ctx SpecContext) string {
	deps, err := k8sClient.AppsV1().Deployments(operatorNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "control-plane=controller-manager",
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(deps.Items).To(HaveLen(1),
		"exactly one operator Deployment (control-plane=controller-manager) expected in %s", operatorNamespace)
	sa := deps.Items[0].Spec.Template.Spec.ServiceAccountName
	if sa == "" {
		sa = "default"
	}
	return sa
}

// operatorMay asks the API server whether the operator's account may perform
// verb on Secrets in ns, and returns the verdict with the reviewer's reason.
func operatorMay(ctx SpecContext, sa, verb, ns string) (bool, string) {
	sar, err := k8sClient.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			User: "system:serviceaccount:" + operatorNamespace + ":" + sa,
			Groups: []string{
				"system:serviceaccounts",
				"system:serviceaccounts:" + operatorNamespace,
				"system:authenticated",
			},
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: ns,
				Verb:      verb,
				Resource:  "secrets",
			},
		},
	}, metav1.CreateOptions{})
	Expect(err).NotTo(HaveOccurred(), "SubjectAccessReview for %s secrets in %s", verb, ns)
	return sar.Status.Allowed, fmt.Sprintf("allowed=%t denied=%t reason=%q",
		sar.Status.Allowed, sar.Status.Denied, sar.Status.Reason)
}

// grantedOf returns, for each of verbs the operator's account MAY perform on
// Secrets in ns, the verb and the reviewer's reason; empty means all refused.
// All verbs are asked, so a failure names every grant, not the first.
func grantedOf(ctx SpecContext, sa, ns string, verbs ...string) []string {
	var granted []string
	for _, verb := range verbs {
		if ok, why := operatorMay(ctx, sa, verb, ns); ok {
			granted = append(granted, verb+": "+why)
		}
	}
	return granted
}

// Ungated: holds in either install mode, so every run checks it.
var _ = Describe("operator Secret verbs", Label("operator-rbac"), func() {
	It("may read Secrets but neither delete nor update them", func(ctx SpecContext) {
		sa := operatorServiceAccount(ctx)

		By("granting get in the test namespace (control: the review names the right account)")
		ok, why := operatorMay(ctx, sa, "get", namespace)
		Expect(ok).To(BeTrue(), "the operator reads Secrets in %s: %s", namespace, why)

		By("refusing delete and update")
		Expect(grantedOf(ctx, sa, namespace, "delete", "update")).To(BeEmpty(),
			"the operator's account must neither delete nor update Secrets in %s (ADR-053 decision 5)", namespace)
	})
})

// Gated on E2E_WATCH_NAMESPACES=1, with which tests/e2e.sh installs the
// operator confined to the test namespace. Against a cluster-wide install every
// assertion below is false.
var _ = Describe("watched namespaces", Label("watch-namespaces"), Ordered, ContinueOnFailure, func() {
	const (
		clusterName = "slapd-unwatched"
		dbName      = "unwatched-db"
		// Long enough that a watching operator would have acted several times
		// over: the fixture cluster gets its StatefulSet within seconds.
		quietWindow = 60 * time.Second
	)
	unwatched := envOrDefault("E2E_UNWATCHED_NAMESPACE", "adr053-unwatched-e2e")

	var sa string

	BeforeAll(func(ctx SpecContext) {
		if os.Getenv("E2E_WATCH_NAMESPACES") != "1" {
			Skip("E2E_WATCH_NAMESPACES not set; the operator is installed cluster-wide")
		}
		sa = operatorServiceAccount(ctx)

		By("creating the namespace the operator does not watch: " + unwatched)
		_, err := k8sClient.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: unwatched},
		}, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred(),
			"%s must not exist before the spec; a leftover is removed by ./tests/e2e.sh teardown", unwatched)
	})

	AfterAll(func(ctx SpecContext) {
		if os.Getenv("E2E_WATCH_NAMESPACES") != "1" {
			return
		}
		By("deleting " + unwatched)
		err := k8sClient.CoreV1().Namespaces().Delete(ctx, unwatched, metav1.DeleteOptions{})
		if apierrors.IsNotFound(err) {
			return
		}
		Expect(err).NotTo(HaveOccurred())
		// The operator never touched these CRs, so nothing holds them. Against
		// a cluster-wide install it did, and may not release its finalizer for
		// a cluster that never came up; the spec owns them, so it lets go.
		time.Sleep(10 * time.Second)
		for _, obj := range []client.Object{
			&ldapv1alpha1.SlapdDatabase{ObjectMeta: metav1.ObjectMeta{Name: dbName, Namespace: unwatched}},
			&ldapv1alpha1.SlapdCluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: unwatched}},
		} {
			_ = crdClient.Patch(ctx, obj, client.RawPatch(client.Merge.Type(), []byte(`{"metadata":{"finalizers":null}}`)))
		}
		Eventually(func() bool {
			_, err := k8sClient.CoreV1().Namespaces().Get(ctx, unwatched, metav1.GetOptions{})
			return apierrors.IsNotFound(err)
		}).WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(BeTrue(),
			"namespace %s was not removed", unwatched)
	})

	It("refuses the operator's account a Secret read outside the watched namespaces", func(ctx SpecContext) {
		By("granting get in the watched test namespace (control)")
		ok, why := operatorMay(ctx, sa, "get", namespace)
		Expect(ok).To(BeTrue(), "the operator reads Secrets in its watched namespace %s: %s", namespace, why)

		By("refusing get and list in " + unwatched)
		Expect(grantedOf(ctx, sa, unwatched, "get", "list")).To(BeEmpty(),
			"a confined operator must neither get nor list Secrets in %s", unwatched)
	})

	It("leaves a SlapdCluster outside the watched namespaces alone", func(ctx SpecContext) {
		By("copying the fixture cluster's images, so a watching operator could build a valid StatefulSet")
		src := &ldapv1alpha1.SlapdCluster{}
		Expect(crdClient.Get(ctx, client.ObjectKey{Name: "slapd", Namespace: namespace}, src)).To(Succeed())

		By("applying a SlapdCluster and a SlapdDatabase in " + unwatched)
		small := ldapv1alpha1.SlapdPVCConfig{Size: "64Mi"}
		Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdCluster{
			ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: unwatched},
			Spec: ldapv1alpha1.SlapdClusterSpec{
				Images:      src.Spec.Images,
				Replicas:    1,
				Persistence: ldapv1alpha1.SlapdPersistenceConfig{Config: small, Data: small, Accesslog: small},
			},
		})).To(Succeed())
		disabled := false
		Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdDatabase{
			ObjectMeta: metav1.ObjectMeta{Name: dbName, Namespace: unwatched},
			Spec: ldapv1alpha1.SlapdDatabaseSpec{
				ClusterRef:  clusterName,
				Suffix:      "dc=unwatched,dc=example",
				Replication: ldapv1alpha1.DatabaseReplicationConfig{Enabled: &disabled},
			},
		})).To(Succeed())

		By(fmt.Sprintf("seeing no StatefulSet, no generated Secret and no status for %s", quietWindow))
		Consistently(func(g Gomega) {
			_, err := k8sClient.AppsV1().StatefulSets(unwatched).Get(ctx, clusterName, metav1.GetOptions{})
			g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "StatefulSet %s/%s exists: %v", unwatched, clusterName, err)

			for _, name := range []string{clusterName + "-config-password", dbName + "-credentials"} {
				_, err = k8sClient.CoreV1().Secrets(unwatched).Get(ctx, name, metav1.GetOptions{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue(), "Secret %s/%s exists: %v", unwatched, name, err)
			}

			sc := &ldapv1alpha1.SlapdCluster{}
			g.Expect(crdClient.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: unwatched}, sc)).To(Succeed())
			g.Expect(sc.Status.Phase).To(BeEmpty(), "SlapdCluster status.phase")
			g.Expect(sc.Status.Conditions).To(BeEmpty(), "SlapdCluster status.conditions")
			g.Expect(sc.Finalizers).To(BeEmpty(), "SlapdCluster finalizers")

			sd := &ldapv1alpha1.SlapdDatabase{}
			g.Expect(crdClient.Get(ctx, client.ObjectKey{Name: dbName, Namespace: unwatched}, sd)).To(Succeed())
			g.Expect(sd.Status.Phase).To(BeEmpty(), "SlapdDatabase status.phase")
			g.Expect(sd.Status.Conditions).To(BeEmpty(), "SlapdDatabase status.conditions")
			g.Expect(sd.Finalizers).To(BeEmpty(), "SlapdDatabase finalizers")
		}).WithTimeout(quietWindow).WithPolling(5 * time.Second).Should(Succeed())
	})
})
