package e2e_test

// ADR-052: the cn=config write guard, an experimental mitigation of a slapd
// behaviour.
//
// Every cn=config write pauses slapd until every running operation has
// finished. A provider thread sending changes to a consumer that vanished
// without its connection closing waits for the socket with no limit
// (olcWriteTimeout 0), so the pause waits too and the whole provider answers
// nothing until TCP gives up, 13 to 30 minutes later. Caught live on a mesh
// on 2026-12-04, after a replication-password rotation made the operator
// rewrite a provider's stanzas.
//
// The spec builds that state on purpose, with the guard enabled:
//
//  1. slapd-1, the provider, admits nobody from the namespace, so its
//     consumers' acknowledgements stop arriving, and a 20 MB write fills its
//     send buffers: cn=Monitor shows its connection to slapd-2 waiting to write.
//  2. slapd-2 is deleted behind the cut, so its connection's close never
//     reaches slapd-1, and the cut goes. slapd-1 still waits to write to an
//     address that no pod has any more: a dead connection, proven before
//     anything relies on it. The other waiting connections (slapd-0, other
//     sites) drain once the cut is gone: live peers the guard must not mistake
//     for dead ones.
//  3. The database's size limit is set to a value unique to the run, a
//     cn=config write on every pod.
//
// Without the guard the write freezes slapd-1. With it, the operator holds
// slapd-1's writes, slapd-1 keeps answering, and ConfigWritesHeld names it and
// the dead address. Cleanup restarts slapd-1, which drops the dead connection,
// so the next spec does not inherit a condition this one made (ADR-052).

import (
	"fmt"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

var _ = Describe("config write guard (ADR-052)",
	Label("resilience", "config-write-guard"), func() {

		It("keeps a provider answering while it waits to write to a consumer that vanished",
			func(ctx SpecContext) {
				if pods := rwPodNames(ctx, "slapd"); len(pods) < 3 {
					Skip(fmt.Sprintf("needs three RW pods, have %d", len(pods)))
				}
				const (
					provider = "slapd-1"
					consumer = "slapd-2"
					cut      = "write-guard-cut"
				)
				runID := fmt.Sprintf("%d", time.Now().Unix())
				floodOU := fmt.Sprintf("ou=flood-%s,%s", runID, baseDN)
				// A size limit unique to this run: olcSizeLimit is converged both
				// ways, so it is a cn=config write on every pod each time. An index
				// is not — index convergence only adds, so a second run found the
				// index already on every pod, wrote nothing, and froze nothing.
				sizeLimit := fmt.Sprintf("%d", 100000+time.Now().Unix()%100000)
				var priorSizeLimit *string
				limitSet := false

				DeferCleanup(func(ctx SpecContext) {
					deletePolicy(ctx, cut)
					setRole(ctx, provider, "")
					setConfigWriteGuard(ctx, false)
					if limitSet {
						setSizeLimit(ctx, priorSizeLimit)
					}
					// Drop the dead connection this spec made, so the next
					// spec does not freeze on it.
					restartPod(ctx, provider)
					refreshLDAPConn()
					_ = ldapConn.Del(ldap.NewDelRequest(floodOU, []ldap.Control{ldap.NewControlSubtreeDelete()}))
				})

				By("enabling the guard")
				setConfigWriteGuard(ctx, true)

				By("letting " + provider + " admit nobody from the namespace")
				setRole(ctx, provider, "p")
				applyIngressCut(ctx, cut, "p")
				addrP, stopP := portForwardLDAP(provider)
				defer stopP()
				consumerIP := podIP(ctx, consumer)

				By("writing 20 MB on " + provider + " until it waits to write to " + consumer)
				conn, err := ldap.DialURL("ldap://"+addrP, ldap.DialWithDialer(&netDialer))
				Expect(err).NotTo(HaveOccurred())
				Expect(conn.Bind("cn=admin,"+baseDN, adminPW)).To(Succeed())
				ou := ldap.NewAddRequest(floodOU, nil)
				ou.Attribute("objectClass", []string{"organizationalUnit"})
				ou.Attribute("ou", []string{"flood-" + runID})
				Expect(conn.Add(ou)).To(Succeed())
				pad := strings.Repeat("x", 4000)
				for i := range 5000 {
					add := ldap.NewAddRequest(fmt.Sprintf("cn=f%05d,%s", i, floodOU), nil)
					add.Attribute("objectClass", []string{"person"})
					add.Attribute("cn", []string{fmt.Sprintf("f%05d", i)})
					add.Attribute("sn", []string{"flood"})
					add.Attribute("description", []string{pad})
					Expect(conn.Add(add)).To(Succeed())
				}
				conn.Close()
				Eventually(ctx, func() []string { return writeWaiters(addrP) }).
					WithTimeout(2*time.Minute).WithPolling(5*time.Second).Should(ContainElement(consumerIP),
					"%s never waited to write to %s (%s): the cut does not hold back its "+
						"consumers' acknowledgements, and this spec cannot build the state it needs",
					provider, consumer, consumerIP)

				By("deleting " + consumer + " behind the cut, then lifting the cut")
				restartPod(ctx, consumer)
				Expect(podIP(ctx, consumer)).NotTo(Equal(consumerIP),
					"%s came back on the same address; the old connection would not be dead", consumer)
				deletePolicy(ctx, cut)
				setRole(ctx, provider, "")

				By("checking " + provider + " still waits to write to the address " + consumer + " had")
				Consistently(ctx, func() []string { return writeWaiters(addrP) }).
					WithTimeout(30*time.Second).WithPolling(5*time.Second).Should(ContainElement(consumerIP),
					"%s stopped waiting on %s: the connection closed, so there is no dead "+
						"connection for the guard to see", provider, consumerIP)

				By("setting a size limit of " + sizeLimit + ", a cn=config write on every pod")
				priorSizeLimit = setSizeLimit(ctx, &sizeLimit)
				limitSet = true

				By("requiring " + provider + " to keep answering")
				// Bounded at every step: a frozen slapd still accepts TCP, so an
				// unbounded bind or search just waits out the freeze and then
				// succeeds. A first version did exactly that, and passed across a
				// 14-minute freeze.
				Consistently(ctx, func() error {
					c, err := ldap.DialURL("ldap://"+podNodePortAddr(provider, "E2E_POD_NODEPORT_BASE"),
						ldap.DialWithDialer(&netDialer))
					if err != nil {
						return err
					}
					defer c.Close()
					c.SetTimeout(8 * time.Second)
					if err := c.Bind("cn=admin,"+baseDN, adminPW); err != nil {
						return err
					}
					_, err = c.Search(ldap.NewSearchRequest(baseDN, ldap.ScopeBaseObject,
						ldap.NeverDerefAliases, 0, 5, false, "(objectClass=*)", []string{"dn"}, nil))
					return err
				}).WithTimeout(3*time.Minute).WithPolling(10*time.Second).Should(Succeed(),
					"%s stopped answering after the cn=config write: the write paused it behind "+
						"a thread waiting to write to the vanished %s (ADR-052)", provider, consumerIP)

				By("checking the operator reports the held writes and the dead address")
				Eventually(ctx, func(g Gomega) {
					sd := databaseFor(ctx, g, baseDN)
					cond := meta.FindStatusCondition(sd.Status.Conditions, "ConfigWritesHeld")
					g.Expect(cond).NotTo(BeNil(), "no ConfigWritesHeld condition on %s", sd.Name)
					g.Expect(cond.Status).To(Equal(metav1.ConditionTrue), "condition: %+v", cond)
					g.Expect(cond.Message).To(And(ContainSubstring(provider), ContainSubstring(consumerIP)),
						"condition: %+v", cond)
				}).WithTimeout(2*time.Minute).WithPolling(5*time.Second).Should(Succeed())
			}, NodeTimeout(20*time.Minute))
	})

// writeWaiters lists the peer addresses of the replication connections a
// slapd waits to write to, from its cn=Monitor (read as the config admin).
func writeWaiters(addr string) []string {
	c, err := ldap.DialURL("ldap://"+addr, ldap.DialWithDialer(&netDialer))
	if err != nil {
		return nil
	}
	defer c.Close()
	c.SetTimeout(10 * time.Second)
	if err := c.Bind("cn=admin,cn=config", rootPW); err != nil {
		return nil
	}
	res, err := c.Search(ldap.NewSearchRequest("cn=Connections,cn=Monitor", ldap.ScopeSingleLevel,
		ldap.NeverDerefAliases, 0, 10, false, "(objectClass=*)",
		[]string{"monitorConnectionMask", "monitorConnectionPeerAddress", "monitorConnectionAuthzDN"}, nil))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range res.Entries {
		authz := strings.ToLower(e.GetAttributeValue("monitorConnectionAuthzDN"))
		if !strings.Contains(e.GetAttributeValue("monitorConnectionMask"), "w") ||
			!strings.HasPrefix(authz, "cn=repl-") || !strings.HasSuffix(authz, ",cn=slaptain-auth") {
			continue
		}
		peer := strings.TrimPrefix(e.GetAttributeValue("monitorConnectionPeerAddress"), "IP=")
		if i := strings.LastIndex(peer, ":"); i > 0 {
			peer = strings.Trim(peer[:i], "[]")
		}
		out = append(out, peer)
	}
	return out
}

func podIP(ctx SpecContext, pod string) string {
	p, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	Expect(p.Status.PodIP).NotTo(BeEmpty(), "%s has no pod IP", pod)
	return p.Status.PodIP
}

func setConfigWriteGuard(ctx SpecContext, on bool) {
	Eventually(ctx, func() error {
		sc := &ldapv1alpha1.SlapdCluster{}
		if err := crdClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "slapd"}, sc); err != nil {
			return err
		}
		sc.Spec.ConfigWriteGuard.Enabled = on
		return crdClient.Update(ctx, sc)
	}).WithTimeout(time.Minute).WithPolling(2 * time.Second).Should(Succeed())
}

// setSizeLimit sets the fixture database's spec.sizeLimit and returns the
// value it replaced.
func setSizeLimit(ctx SpecContext, v *string) *string {
	var prior *string
	Eventually(ctx, func() error {
		sd := &ldapv1alpha1.SlapdDatabase{}
		if err := crdClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: dbCRName}, sd); err != nil {
			return err
		}
		prior = sd.Spec.SizeLimit
		sd.Spec.SizeLimit = v
		return crdClient.Update(ctx, sd)
	}).WithTimeout(time.Minute).WithPolling(2 * time.Second).Should(Succeed())
	return prior
}
