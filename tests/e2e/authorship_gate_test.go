package e2e_test

// ADR-036: a pod that has not recovered its own authorship is read-only.
//
// A pod rebuilt under its old serverID gets back everything its peers wrote,
// but an entry it wrote ITSELF comes back only if it arrives before the pod
// writes. One local write stamps the pod's own serverID in contextCSN with a
// CSN later than everything its predecessor wrote, every refresh started after
// that sends a cookie claiming the pod is current for its serverID, and no
// provider sends an older entry under it. Measured 2026-10-16: 0 of 50 own-sid
// entries back after a written-to rebuild, 50 of 50 after a write-free one,
// with ReplicationConverged True throughout (docs/BACKLOG.md).
//
// What makes it a loss rather than a delay is WHERE the entries are. A refresh
// that began before the write delivers everything its provider holds, so an
// entry is lost only when the provider that served the first refresh did not
// have it yet: the pod died while its latest writes had reached some peers and
// not others, which is ordinary replication lag. A first attempt at this spec
// wrote early on the rebuilt pod and stayed green on code without the gate,
// because every peer already held every entry (2026-12-03, a three-pod single
// site: the trigger landed mid-refresh and all 200 came back).
//
// So the lag is made deterministic with NetworkPolicies, on three RW pods
// A (slapd-0, rebuilt), B (slapd-1) and C (slapd-2). The policies select the
// pods by a role label the spec puts on them: the StatefulSet's own per-pod
// labels are not part of a pod's identity under Cilium, which leaves all three
// pods one identity and a pod-name selector matching nothing (measured on the
// lab: egress enforcement read Disabled with such a policy in place).
//
//  1. A and B admit only each other, so C receives nothing. C is restarted
//     after the cut, because a policy does not close a connection already
//     open.
//  2. A writes the entries. They reach B only, and C is checked to be
//     without them, which is also the check that the policies are enforced.
//  3. B admits nobody from the namespace. A is destroyed and rebuilt as a new,
//     unlabelled pod, and its only reachable provider is C, which lacks the
//     entries.
//  4. A write on the rebuilt A, the instant one is accepted, within a window.
//  5. Every policy goes, and the entries must come back on A.
//
// Without the gate the write in step 4 lands, and after step 5 B and C both
// face a cookie that already claims serverID A is current: the entries never
// return. With it, A is held while B (a witness whose data PVC exists) reports
// a later value under A's serverID, the write is refused until the entries
// have arrived, and then accepted.
//
// The scenario runs twice, differing only in what A loses in step 3. Losing
// every volume, A comes back with no configuration and its databases are
// created read-only by the operator. Losing only the data volume, A comes back
// with its databases already in cn=config and empty LMDB environments under
// them: nothing creates them, so it is the init container that has to stamp
// them read-only before slapd starts (ADR-036 amendment of 2026-12-02).

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

var _ = Describe("authorship gate (ADR-036)",
	Label("resilience", "authorship-gate"), func() {

		It("a rebuilt pod-0 gets back the entries it wrote that only one peer held",
			func(ctx SpecContext) {
				authorshipScenario(ctx, "every volume", []string{"config", "data", "accesslog"})
			}, NodeTimeout(25*time.Minute))

		It("a pod-0 that lost only its data volume gets back the entries it wrote that only one peer held",
			Label("authorship-stamp"),
			func(ctx SpecContext) {
				authorshipScenario(ctx, "the data volume", []string{"data"})
			}, NodeTimeout(25*time.Minute))
	})

const (
	podA = "slapd-0" // rebuilt
	podB = "slapd-1" // holds A's last writes
	podC = "slapd-2" // serves A's first refresh, without them
)

const authored = 200

// How long the rebuilt A is given to accept a write while B is still cut off.
// Without the gate it accepts one within seconds of having a parent entry;
// with it, it must not.
const cutWindow = 90 * time.Second

// authorshipScenario runs steps 1 to 5 above, destroying the PVCs of A named by
// lost (volumeClaimTemplate names) in step 3.
func authorshipScenario(ctx SpecContext, what string, lost []string) {
	if pods := rwPodNames(ctx, "slapd"); len(pods) < 3 {
		Skip(fmt.Sprintf("needs three RW pods (one rebuilt, one holding its last "+
			"writes, one serving its first refresh), have %d", len(pods)))
	}
	runID := fmt.Sprintf("%d", time.Now().Unix())
	var ownDNs []string
	var triggerDN, authorSID string // authorSID: podA's serverID as a CSN spells it
	DeferCleanup(func(ctx SpecContext) {
		deletePolicy(ctx, "authorship-cut-a")
		deletePolicy(ctx, "authorship-cut-b")
		for _, pod := range []string{podA, podB} {
			setRole(ctx, pod, "")
		}
		// B dropped the namespace's packets while C and A were restarted, so
		// the closes of those connections never reached it: B can be left
		// waiting to write to addresses no pod has, and slapd's next cn=config
		// pause on B would wait for that until TCP gives up. A
		// restart drops them, so the next spec does not inherit them.
		restartPod(ctx, podB)
		refreshLDAPConn()
		for _, dn := range append(ownDNs, triggerDN) {
			if dn != "" {
				_ = ldapConn.Del(ldap.NewDelRequest(dn, nil))
			}
		}
	})

	// B is read through a port-forward for the whole spec: its cut
	// refuses the runner's NodePort dials too whenever the NodePort
	// lands on another node (measured), and a port-forward reaches
	// the pod from inside its own network namespace.
	addrB, stopB := portForwardLDAP(podB)
	defer stopB()

	By("labelling " + podA + " and " + podB + " with their roles")
	setRole(ctx, podA, "a")
	setRole(ctx, podB, "b")

	By("letting " + podA + " and " + podB + " admit only each other")
	applyIngressCut(ctx, "authorship-cut-a", "a", "b")
	applyIngressCut(ctx, "authorship-cut-b", "b", "a")
	// A is written through a port-forward for the same reason B is
	// read through one: it is under a cut too.
	addrA, stopA := portForwardLDAP(podA)

	By("restarting " + podC + " until a canary written on " + podA + " reaches " +
		podB + " and not " + podC)
	// A policy governs new connections only: Cilium leaves an
	// established flow alone, and syncrepl holds its connections
	// open indefinitely, so C has to reconnect under the cut. And
	// the cut takes effect only once A's and B's new labels are part
	// of their identities, which took over 15 s on one node of the
	// lab and less on another: a C restarted too early opened one
	// link before the policy bit and kept it (6, then 11 of the 200
	// entries leaked over it). So the cut is proven on the path it
	// has to block, not assumed after a fixed wait.
	cutHolds := false
	for attempt := 1; attempt <= 6 && !cutHolds; attempt++ {
		restartPod(ctx, podC)
		canary := fmt.Sprintf("authorship-%s-canary%d", runID, attempt)
		cconn, err := ldap.DialURL("ldap://"+addrA, ldap.DialWithDialer(&netDialer))
		Expect(err).NotTo(HaveOccurred())
		Expect(cconn.Bind("cn=admin,"+baseDN, adminPW)).To(Succeed())
		ownDNs = append(ownDNs, addReplTestUser(cconn, canary, 60900+attempt))
		cconn.Close()
		Eventually(ctx, func() bool { return existsAt(addrB, canary) }).
			WithTimeout(time.Minute).WithPolling(2*time.Second).Should(BeTrue(),
			"the canary must reach %s, which the cut admits", podB)
		cutHolds = true
		for range 5 {
			time.Sleep(2 * time.Second)
			if existsAt(podNodePortAddr(podC, "E2E_POD_NODEPORT_BASE"), canary) {
				cutHolds = false
				GinkgoLogr.Info("the canary leaked to C; the cut is not in effect yet",
					"attempt", attempt)
				time.Sleep(15 * time.Second)
				break
			}
		}
	}
	Expect(cutHolds).To(BeTrue(),
		"%s kept receiving from %s through six restarts. The NetworkPolicy is not "+
			"enforced on this cluster, so this spec cannot build the replication lag "+
			"it needs and would pass without testing anything", podC, podB)

	By(fmt.Sprintf("writing %d entries directly on %s", authored, podA))
	conn, err := ldap.DialURL("ldap://"+addrA, ldap.DialWithDialer(&netDialer))
	Expect(err).NotTo(HaveOccurred())
	Expect(conn.Bind("cn=admin,"+baseDN, adminPW)).To(Succeed())
	for i := range authored {
		ownDNs = append(ownDNs,
			addReplTestUser(conn, fmt.Sprintf("authorship-%s-%03d", runID, i), 61000+i))
	}
	sids := map[string]bool{}
	for _, e := range ldapSearch(conn, "ou=People,"+baseDN,
		fmt.Sprintf("(&(uid=authorship-%s-*)(!(uid=*-canary*)))", runID), "entryCSN") {
		sids[csnSIDField(e.GetAttributeValue("entryCSN"))] = true
	}
	conn.Close()
	stopA()
	Expect(sids).To(HaveLen(1),
		"every entry written on %s should carry its serverID, got %v", podA, sids)
	for sid := range sids {
		authorSID = sid
	}

	By("waiting for all of them on " + podB)
	Eventually(ctx, func() int { return countAt(addrB, runID) }).
		WithTimeout(2*time.Minute).WithPolling(3*time.Second).Should(Equal(authored),
		"%s must hold every entry %s wrote", podB, podA)

	By("checking " + podC + " has none of them: the cut is enforced")
	Consistently(ctx, func() int { return countOnPod(podC, runID) }).
		WithTimeout(15*time.Second).WithPolling(3*time.Second).Should(Equal(0),
		"%s received entries it has no route to. The NetworkPolicy is not enforced "+
			"on this cluster, so this spec cannot build the replication lag it needs "+
			"and would pass without testing anything", podC)

	By("letting " + podB + " admit nobody from the namespace")
	// The rebuilt A is a new pod without a role, so it is refused
	// along with C. The old A's policy goes with the old A.
	applyIngressCut(ctx, "authorship-cut-b", "b")
	deletePolicy(ctx, "authorship-cut-a")

	rebuildPod(ctx, podA, lost)

	triggerDN = fmt.Sprintf("uid=authorship-%s-trigger,ou=People,%s", runID, baseDN)
	By(fmt.Sprintf("writing on %s the instant a write is accepted, for up to %s, with %s still cut off",
		podA, cutWindow, podB))
	landedEarly, refused := tryTrigger(podA, triggerDN, cutWindow)
	GinkgoLogr.Info("trigger while cut off", "landed", landedEarly, "refusedSeen", refused)

	By("checking " + podA + " has none of the entries yet: " + podB + "'s cut is enforced")
	Expect(countOnPod(podA, runID)).To(Equal(0),
		"%s holds entries only %s had, with %s cut off from it. The NetworkPolicy "+
			"is not enforced, so the spec did not build the lag it needs", podA, podB, podB)

	By("checking the operator reports " + podA + " held, waiting for what " + podB + " reported")
	Eventually(ctx, func(g Gomega) {
		sd := databaseFor(ctx, g, baseDN)
		cond := meta.FindStatusCondition(sd.Status.Conditions, "AuthorshipRecovered")
		g.Expect(cond).NotTo(BeNil(), "no AuthorshipRecovered condition on %s", sd.Name)
		g.Expect(cond.Status).To(Equal(metav1.ConditionFalse), "condition: %+v", cond)
		g.Expect(cond.Reason).To(Equal("Held"), "condition: %+v", cond)
		var hold *ldapv1alpha1.AuthorshipHold
		for i := range sd.Status.AuthorshipHolds {
			if sd.Status.AuthorshipHolds[i].Pod == podA {
				hold = &sd.Status.AuthorshipHolds[i]
			}
		}
		g.Expect(hold).NotTo(BeNil(), "%s not in status.authorshipHolds %+v", podA, sd.Status.AuthorshipHolds)
		g.Expect(fmt.Sprintf("%03x", hold.ServerID)).To(Equal(authorSID), "hold: %+v", *hold)
		g.Expect(hold.Reason).To(Equal("Behind"), "hold: %+v", *hold)
		g.Expect(hold.ReportedBy).To(Equal(podB), "hold: %+v", *hold)
		g.Expect(csnSIDField(hold.WaitingFor)).To(Equal(authorSID), "hold: %+v", *hold)
	}).WithTimeout(time.Minute).WithPolling(3 * time.Second).Should(Succeed())

	By("removing every cut")
	deletePolicy(ctx, "authorship-cut-b")

	if !landedEarly {
		By("writing on " + podA + " until a write is accepted")
		landed, _ := tryTrigger(podA, triggerDN, 5*time.Minute)
		Expect(landed).To(BeTrue(), "%s must accept a write once its history is back", podA)
	}

	By("requiring every entry " + podA + " wrote to come back")
	var have int
	Eventually(ctx, func() int {
		have = countOnPod(podA, runID)
		return have
	}).WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(Equal(authored),
		"%s came back holding %d of the %d entries it wrote before its volumes were lost; "+
			"%s held all of them. A write landed on %s before they arrived "+
			"(landedWhileCut=%v), so every later refresh carried a cookie claiming %s "+
			"is current for its own serverID and no provider sent the rest (ADR-036).",
		podA, have, authored, podB, podA, landedEarly, podA)

	By("checking the operator no longer reports " + podA + " held")
	Eventually(ctx, func(g Gomega) {
		sd := databaseFor(ctx, g, baseDN)
		cond := meta.FindStatusCondition(sd.Status.Conditions, "AuthorshipRecovered")
		g.Expect(cond).NotTo(BeNil(), "no AuthorshipRecovered condition on %s", sd.Name)
		g.Expect(cond.Status).To(Equal(metav1.ConditionTrue), "condition: %+v", cond)
		g.Expect(sd.Status.AuthorshipHolds).To(BeEmpty())
	}).WithTimeout(time.Minute).WithPolling(3 * time.Second).Should(Succeed())

	// The rebuilt pod got its entries back by refresh, which its journal does
	// not log, so it is re-bootstrapped before the spec ends (ADR-056 decision
	// 8): a later restart of it must not crash. When only the data volume was
	// lost, the config and the journal survive with their source and their
	// minCSN, so the pod counts as bootstrapped already; the same call then
	// only confirms that, at the cost of one restart.
	rebootstrapFixturePods(ctx, podA)

	waitForCrossSiteReplication(ctx, "the pod-0 rebuild ("+what+")")
}

// databaseFor reads the SlapdDatabase of cluster "slapd" serving suffix.
func databaseFor(ctx SpecContext, g Gomega, suffix string) ldapv1alpha1.SlapdDatabase {
	list := &ldapv1alpha1.SlapdDatabaseList{}
	g.Expect(crdClient.List(ctx, list, client.InNamespace(namespace))).To(Succeed())
	for _, sd := range list.Items {
		if sd.Spec.ClusterRef == "slapd" && strings.EqualFold(sd.Spec.Suffix, suffix) {
			return sd
		}
	}
	g.Expect(false).To(BeTrue(), "no SlapdDatabase of cluster slapd serves %s", suffix)
	return ldapv1alpha1.SlapdDatabase{}
}

// rebuildPod deletes the named volumeClaimTemplate PVCs of pod and the pod
// itself, and waits until the StatefulSet's replacement answers LDAP.
func rebuildPod(ctx SpecContext, pod string, lost []string) {
	By(fmt.Sprintf("destroying %s's volumes %v and the pod", pod, lost))
	oldPod, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	for _, volume := range lost {
		pvc := volume + "-" + pod
		err := k8sClient.CoreV1().PersistentVolumeClaims(namespace).Delete(ctx, pvc, metav1.DeleteOptions{})
		if err != nil && !kerrors.IsNotFound(err) {
			Expect(err).NotTo(HaveOccurred(), "deleting pvc %s", pvc)
		}
	}
	Expect(k8sClient.CoreV1().Pods(namespace).Delete(ctx, pod, metav1.DeleteOptions{})).To(Succeed())

	By("waiting for the rebuilt " + pod + " to answer LDAP")
	Eventually(ctx, func() error {
		p, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
		if err != nil || p.UID == oldPod.UID || p.Status.Phase != corev1.PodRunning {
			return fmt.Errorf("%s not yet recreated", pod)
		}
		c, err := dialAdmin(pod)
		if err != nil {
			return err
		}
		c.Close()
		return nil
	}).WithTimeout(5 * time.Minute).WithPolling(time.Second).Should(Succeed())
}

func restartPod(ctx SpecContext, pod string) {
	old, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient.CoreV1().Pods(namespace).Delete(ctx, pod, metav1.DeleteOptions{})).To(Succeed())
	Eventually(ctx, func() error {
		p, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
		if err != nil || p.UID == old.UID || p.Status.Phase != corev1.PodRunning {
			return fmt.Errorf("%s not yet recreated", pod)
		}
		c, err := dialAdmin(pod)
		if err != nil {
			return err
		}
		c.Close()
		return nil
	}).WithTimeout(5*time.Minute).WithPolling(2*time.Second).Should(Succeed(),
		"%s must come back after a restart", pod)
}

// tryTrigger adds dn on pod until the add succeeds or the window closes. A
// refused dial, a failed bind and noSuchObject (the tree has not arrived) are
// retried; unwillingToPerform is the gate, reported as refused.
func tryTrigger(pod, dn string, window time.Duration) (landed, refused bool) {
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		c, err := dialAdmin(pod)
		if err == nil {
			req := ldap.NewAddRequest(dn, nil)
			req.Attribute("objectClass", []string{"inetOrgPerson"})
			req.Attribute("cn", []string{"trigger"})
			req.Attribute("sn", []string{"trigger"})
			err = c.Add(req)
			c.Close()
			if err == nil || ldap.IsErrorWithCode(err, ldap.LDAPResultEntryAlreadyExists) {
				return true, refused
			}
			if ldap.IsErrorWithCode(err, ldap.LDAPResultUnwillingToPerform) {
				refused = true
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false, refused
}

// netDialer bounds a dial, so a cut-off pod fails fast inside a retry loop.
var netDialer = net.Dialer{Timeout: 5 * time.Second}

// dialAdmin dials one pod's NodePort and binds as the data rootDN, returning
// errors instead of asserting, so retry loops can use it.
func dialAdmin(pod string) (*ldap.Conn, error) {
	c, err := ldap.DialURL("ldap://"+podNodePortAddr(pod, "E2E_POD_NODEPORT_BASE"),
		ldap.DialWithDialer(&netDialer))
	if err != nil {
		return nil, err
	}
	if err := c.Bind("cn=admin,"+baseDN, adminPW); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// countOnPod counts this run's authored entries on one pod, read through its
// NodePort as the data rootDN. A failed read is -1, so it can never equal an
// expected count.
func countOnPod(pod, runID string) int {
	return countAt(podNodePortAddr(pod, "E2E_POD_NODEPORT_BASE"), runID)
}

// countAt is countOnPod against an explicit address.
func countAt(addr, runID string) int {
	c, err := ldap.DialURL("ldap://"+addr, ldap.DialWithDialer(&netDialer))
	if err != nil {
		return -1
	}
	if err := c.Bind("cn=admin,"+baseDN, adminPW); err != nil {
		c.Close()
		return -1
	}
	defer c.Close()
	res, err := c.Search(ldap.NewSearchRequest("ou=People,"+baseDN,
		ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 0, false,
		fmt.Sprintf("(&(uid=authorship-%s-*)(!(uid=*-trigger))(!(uid=*-canary*)))", runID), []string{"dn"}, nil))
	if err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
			return 0 // the tree has not arrived: it holds none of them
		}
		return -1
	}
	return len(res.Entries)
}

// existsAt reports whether this run's entry uid exists at addr, read as the
// data rootDN. Any failure reads as absent.
func existsAt(addr, uid string) bool {
	c, err := ldap.DialURL("ldap://"+addr, ldap.DialWithDialer(&netDialer))
	if err != nil {
		return false
	}
	defer c.Close()
	if err := c.Bind("cn=admin,"+baseDN, adminPW); err != nil {
		return false
	}
	return ldapExists(c, fmt.Sprintf("uid=%s,ou=People,%s", uid, baseDN))
}

// portForwardLDAP forwards a free local port to the pod's LDAP container port
// and returns the local address and a stop function.
func portForwardLDAP(pod string) (string, func()) {
	cfg := restConfig()
	transport, upgrader, err := spdy.RoundTripperFor(cfg)
	Expect(err).NotTo(HaveOccurred())
	url := k8sClient.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(namespace).Name(pod).SubResource("portforward").URL()
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, url)
	stop, ready := make(chan struct{}), make(chan struct{})
	fw, err := portforward.New(dialer, []string{"0:1024"}, stop, ready, GinkgoWriter, GinkgoWriter)
	Expect(err).NotTo(HaveOccurred())
	go func() { _ = fw.ForwardPorts() }()
	select {
	case <-ready:
	case <-time.After(30 * time.Second):
		close(stop)
		Fail("port-forward to " + pod + " did not become ready")
	}
	ports, err := fw.GetPorts()
	Expect(err).NotTo(HaveOccurred())
	return fmt.Sprintf("127.0.0.1:%d", ports[0].Local), func() { close(stop) }
}

// csnSIDField returns the serverID field of a CSN as written ("001"), or the
// whole value when it does not parse, so a garbled CSN shows up in the set.
func csnSIDField(csn string) string {
	parts := strings.Split(csn, "#")
	if len(parts) < 3 {
		return csn
	}
	return parts[2]
}

// roleLabel marks the pods this spec's NetworkPolicies select.
const roleLabel = "authorship-e2e-role"

// setRole sets (or, with "", removes) the role label on a pod.
func setRole(ctx SpecContext, pod, role string) {
	value := "null"
	if role != "" {
		value = fmt.Sprintf("%q", role)
	}
	patch := fmt.Sprintf(`{"metadata":{"labels":{%q:%s}}}`, roleLabel, value)
	_, err := k8sClient.CoreV1().Pods(namespace).Patch(ctx, pod, types.MergePatchType,
		[]byte(patch), metav1.PatchOptions{})
	if err != nil && !kerrors.IsNotFound(err) {
		Expect(err).NotTo(HaveOccurred(), "labelling %s", pod)
	}
}

func byRole(role string) metav1.LabelSelector {
	return metav1.LabelSelector{MatchLabels: map[string]string{roleLabel: role}}
}

// otherNamespaces selects every pod outside the test namespace: DNS, the
// operator and everything else a slapd pod or its operator needs.
func otherNamespaces() networkingv1.NetworkPolicyPeer {
	return networkingv1.NetworkPolicyPeer{NamespaceSelector: &metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{
			Key: "kubernetes.io/metadata.name", Operator: metav1.LabelSelectorOpNotIn, Values: []string{namespace},
		}},
	}}
}

// applyIngressCut admits connections to the pod with role only from other
// namespaces and from this namespace's pods with the admitted roles (none, if
// none are named). Traffic
// from outside the pod network (the runner's NodePort dials) is refused too,
// which nothing needs while it is in place.
func applyIngressCut(ctx SpecContext, name, role string, admitted ...string) {
	from := []networkingv1.NetworkPolicyPeer{otherNamespaces()}
	if len(admitted) > 0 {
		from = append(from, networkingv1.NetworkPolicyPeer{PodSelector: &metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key: roleLabel, Operator: metav1.LabelSelectorOpIn, Values: admitted,
			}},
		}})
	}
	applyPolicy(ctx, &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: byRole(role),
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: from}},
		},
	})
}

func applyPolicy(ctx SpecContext, np *networkingv1.NetworkPolicy) {
	api := k8sClient.NetworkingV1().NetworkPolicies(namespace)
	existing, err := api.Get(ctx, np.Name, metav1.GetOptions{})
	switch {
	case kerrors.IsNotFound(err):
		_, err = api.Create(ctx, np, metav1.CreateOptions{})
	case err == nil:
		np.ResourceVersion = existing.ResourceVersion
		_, err = api.Update(ctx, np, metav1.UpdateOptions{})
	}
	Expect(err).NotTo(HaveOccurred(), "applying NetworkPolicy %s", np.Name)
	// The CNI applies a policy asynchronously; give it a moment before the
	// step that depends on it. The enforcement checks in the spec are what
	// actually prove it took.
	time.Sleep(3 * time.Second)
}

func deletePolicy(ctx SpecContext, name string) {
	err := k8sClient.NetworkingV1().NetworkPolicies(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !kerrors.IsNotFound(err) {
		Expect(err).NotTo(HaveOccurred(), "deleting NetworkPolicy %s", name)
	}
}
