package e2e_test

// ADR-036, amendment of 2026-12-11: a rebuilt pod stopped in the middle of its
// refill.
//
// A pod refilling into an empty data database passes, within seconds of the
// first entry arriving, from "no suffix entry" to "suffix entry, no stored
// contextCSN". Stopped in that window, slapd generates a contextCSN at the
// next start, under the pod's own serverID and at the current time
// (syncprov_db_open), which is ahead of everything the pod holds. Its cookie
// then claims it is current for its own serverID, every provider suppresses
// the entries under that serverID it has not received, and the gate finds no
// witness ahead of the generated value and releases it. The pod stays short
// of its own entries for good.
//
// The fix restarts an interrupted refill from empty (a marker the init
// container writes into an empty data directory and acts on at the next
// start), refuses the replication identities on a held data database so no
// peer runs a full refresh against a partial copy, and runs a held database
// synced.
//
// The spec builds the window on purpose:
//
//  1. enough entries written on one read-write pod that its refill takes
//     several seconds, and a witness entry written last on it;
//  2. every read-write pod of every site holds them;
//  3. the pod loses every volume and is deleted (ADR-012 case 2);
//  4. once the rebuilt pod holds some of the entries and not all, it is
//     deleted again with a grace period of 0;
//  5. the rebuilt pod must come back with every entry and the witness, every
//     other read-write pod must still hold every entry, and the pod's data
//     database must not have been released while it was short.
//
// The count at the kill is printed, and a kill that found the refill already
// complete fails the spec: it would test nothing. E2E_REFILL_ENTRIES sizes
// step 1.

import (
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

// refillPod is rebuilt and stopped mid-refill. Not pod-0, so the spec stays
// orthogonal to the seed.
const refillPod = "slapd-1"

// refillHoldClause is the first olcAccess clause of a held data database, as
// the ADR states it. Spelled out here rather than imported: the spec checks
// what slapd stores against the design, not against the operator's constant.
const refillHoldClause = `to * by dn.children="cn=slaptain-auth" none by * break`

// refillWriters is the number of connections the entries are written over.
const refillWriters = 8

var _ = Describe("interrupted refill (ADR-036)",
	Label("resilience", "refill-interrupted"), func() {

		It("a rebuilt pod stopped mid-refill comes back with every entry it wrote, and no peer loses one",
			func(ctx SpecContext) {
				refillInterruptedScenario(ctx)
			}, NodeTimeout(55*time.Minute))
	})

// refillSample is one reading of the rebuilt pod during its recovery:
// olcReadOnly first, then the count, so a released reading followed by a
// short count proves the pod was short when it was released.
type refillSample struct {
	at       time.Duration // since the kill
	readOnly string        // "" when unread
	count    int           // -1 when unread
	access   []string      // olcAccess as stored, {N} prefixes stripped
	noSync   string
}

func refillInterruptedScenario(ctx SpecContext) {
	pods := rwPodNames(ctx, "slapd")
	if len(pods) < 3 {
		Skip(fmt.Sprintf("needs three RW pods (one rebuilt, two local witnesses), have %d", len(pods)))
	}
	total := refillEntryCount()
	runID := strconv.FormatInt(time.Now().Unix(), 10)
	prefix := "refill-" + runID
	witnessUID := prefix + "-witness"
	witnessDN := fmt.Sprintf("uid=%s,ou=People,%s", witnessUID, baseDN)
	want := total + 1 // the entries and the witness

	DeferCleanup(func(ctx SpecContext) {
		deleteRefillEntries(prefix, total)
		// Separate from the fix's assertions: every delete was accepted, so an
		// entry left anywhere is a replication divergence after delete, not a
		// refill failure — and the next spec would otherwise inherit it.
		By("checking every pod of every site applied the cleanup deletes")
		expectNoRefillLeftovers(ctx, prefix, pods)
	}, NodeTimeout(10*time.Minute))

	By(fmt.Sprintf("writing %d entries on %s, then the witness", total, refillPod))
	start := time.Now()
	writeRefillEntries(refillPod, prefix, total)
	c, err := dialAdmin(refillPod)
	Expect(err).NotTo(HaveOccurred())
	addReplTestUser(c, witnessUID, 64999)
	witness := ldapSearch(c, witnessDN, "(objectClass=*)", "entryCSN")
	c.Close()
	Expect(witness).To(HaveLen(1))
	authorSID := csnSIDField(witness[0].GetAttributeValue("entryCSN"))
	GinkgoLogr.Info("entries written", "pod", refillPod, "entries", want,
		"elapsed", time.Since(start).Round(time.Second).String(), "authorSID", authorSID)

	// The premise is local: the pod's site peers hold every entry, so nothing
	// is lost by destroying it. Peer sites catch up at their own pace (a
	// cross-site consumer has lagged a 20000-entry burst by tens of minutes)
	// and are judged at the end, when they must hold every entry.
	everyRW := refillEveryRWAddr(pods)
	By(fmt.Sprintf("waiting until every RW pod of this site holds all %d", want))
	Eventually(ctx, func() map[string]int {
		short := map[string]int{}
		for _, p := range pods {
			if n := refillCountAt(everyRW["local/"+p], prefix); n != want {
				short[p] = n
			}
		}
		return short
	}).WithTimeout(10*time.Minute).WithPolling(5*time.Second).Should(BeEmpty(),
		"every RW pod of this site must hold every entry before %s is destroyed, or a loss "+
			"could be ordinary lag", refillPod)

	By("destroying " + refillPod + "'s volumes and the pod")
	old, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, refillPod, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	for _, tpl := range []string{"config", "data", "accesslog"} {
		pvc := tpl + "-" + refillPod
		err := k8sClient.CoreV1().PersistentVolumeClaims(namespace).Delete(ctx, pvc, metav1.DeleteOptions{})
		if err != nil && !kerrors.IsNotFound(err) {
			Expect(err).NotTo(HaveOccurred(), "deleting pvc %s", pvc)
		}
	}
	Expect(k8sClient.CoreV1().Pods(namespace).Delete(ctx, refillPod, metav1.DeleteOptions{})).To(Succeed())

	By("killing the rebuilt " + refillPod + " once it holds some of the entries and not all")
	countAtKill, killedAt := killMidRefill(ctx, old.UID, prefix, want)
	GinkgoLogr.Info("killed mid-refill", "pod", refillPod, "countAtKill", countAtKill, "of", want)
	fmt.Fprintf(GinkgoWriter, "REFILL: %s killed holding %d of %d entries\n", refillPod, countAtKill, want)

	By("following the rebuilt " + refillPod + " until it is released and complete")
	samples := followRefillRecovery(ctx, prefix, want, killedAt)
	var held, releasedShort []refillSample
	for _, s := range samples {
		switch {
		case strings.EqualFold(s.readOnly, "TRUE"):
			held = append(held, s)
		case strings.EqualFold(s.readOnly, "FALSE") && s.count >= 0 && s.count < want:
			releasedShort = append(releasedShort, s)
		}
	}
	last := samples[len(samples)-1]
	fmt.Fprintf(GinkgoWriter, "REFILL: %d samples, %d held, %d released while short; last %+v\n",
		len(samples), len(held), len(releasedShort), last)

	have := refillCountAt(podNodePortAddr(refillPod, "E2E_POD_NODEPORT_BASE"), prefix)
	Expect(have).To(Equal(want),
		"%s came back holding %d of the %d entries it wrote (killed holding %d). slapd "+
			"generated a contextCSN ahead of the partial copy at the restart, so every "+
			"provider took it for current under serverID %s and sent no more (ADR-036, "+
			"amendment of 2026-12-11)", refillPod, have, want, countAtKill, authorSID)
	Expect(existsOnPod(refillPod, witnessDN)).To(BeTrue(),
		"%s has no witness entry, the last one it wrote before its volumes were lost", refillPod)

	By("checking no read-write pod of any site lost an entry")
	// A delete replicates and is permanent, so a peer short now and still
	// short when the budget runs out lost entries; one merely behind catches
	// up. Peer sites lag a large write burst by many minutes.
	lost := map[string]int{}
	Eventually(ctx, func() map[string]int {
		lost = map[string]int{}
		for name, addr := range everyRW {
			if name == "local/"+refillPod {
				continue
			}
			if n := refillCountAt(addr, prefix); n != want {
				lost[name] = n
			}
		}
		return lost
	}).WithTimeout(20*time.Minute).WithPolling(15*time.Second).Should(BeEmpty(),
		"peers short of the %d entries after %s's interrupted refill: a full refresh "+
			"against its partial copy deleted what it did not list", want, refillPod)

	Expect(releasedShort).To(BeEmpty(),
		"%s's data database was released (olcReadOnly FALSE) while it held fewer than %d entries",
		refillPod, want)

	By("checking the operator no longer reports " + refillPod + " held")
	Eventually(ctx, func(g Gomega) {
		sd := databaseFor(ctx, g, baseDN)
		cond := meta.FindStatusCondition(sd.Status.Conditions, "AuthorshipRecovered")
		g.Expect(cond).NotTo(BeNil())
		g.Expect(cond.Status).To(Equal(metav1.ConditionTrue), "condition: %+v", cond)
	}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

	By("checking what the held and the released database carried")
	if len(held) == 0 {
		fmt.Fprintf(GinkgoWriter, "REFILL: no held reading was taken; the hold's olcAccess was not observed\n")
	} else {
		h := held[len(held)-1]
		Expect(h.access).NotTo(BeEmpty(), "a held data database carries the hold clause")
		Expect(h.access[0]).To(Equal(refillHoldClause),
			"slapd stores the hold clause in another form than the operator writes it, so "+
				"the operator rewrites it on every pass and never recognises it to remove")
		Expect(h.noSync).NotTo(Equal("TRUE"), "a held data database runs synced")
	}
	Expect(last.access).NotTo(ContainElement(refillHoldClause),
		"the release takes the hold clause out")
	peerNoSync := refillConfigOf(pods[0]).noSync
	Expect(last.noSync).To(Equal(peerNoSync),
		"after the release olcDbNoSync is back to what the unheld %s runs", pods[0])

	// The rebuilt pod is a fixture pod: bring its journal back to a properly
	// bootstrapped state (ADR-056) before anything else runs against it.
	rebootstrapFixturePods(ctx, refillPod)
	waitForCrossSiteReplication(ctx, "the re-bootstrap restart of "+refillPod)
}

// refillEntryCount reads E2E_REFILL_ENTRIES, default 5000: enough that a
// refill on the lab takes long enough to stop it in the middle.
func refillEntryCount() int {
	n, err := strconv.Atoi(envOrDefault("E2E_REFILL_ENTRIES", "5000"))
	Expect(err).NotTo(HaveOccurred(), "E2E_REFILL_ENTRIES")
	Expect(n).To(BeNumerically(">", 0))
	return n
}

// writeRefillEntries adds n entries on pod over refillWriters connections.
func writeRefillEntries(pod, prefix string, n int) {
	var wg sync.WaitGroup
	errs := make(chan error, refillWriters)
	for w := range refillWriters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer GinkgoRecover()
			c, err := dialAdmin(pod)
			if err != nil {
				errs <- err
				return
			}
			defer c.Close()
			for i := w; i < n; i += refillWriters {
				uid := fmt.Sprintf("%s-%06d", prefix, i)
				req := ldap.NewAddRequest(fmt.Sprintf("uid=%s,ou=People,%s", uid, baseDN), nil)
				req.Attribute("objectClass", []string{"inetOrgPerson"})
				req.Attribute("cn", []string{uid})
				req.Attribute("sn", []string{"refill"})
				if err := c.Add(req); err != nil && !ldap.IsErrorWithCode(err, ldap.LDAPResultEntryAlreadyExists) {
					errs <- fmt.Errorf("add %s: %w", uid, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		Expect(err).NotTo(HaveOccurred())
	}
}

// deleteRefillEntries removes the spec's entries through the cluster Service.
// Best effort: a failure is logged, never asserted.
func deleteRefillEntries(prefix string, n int) {
	dns := make(chan string, n+1)
	for i := range n {
		dns <- fmt.Sprintf("uid=%s-%06d,ou=People,%s", prefix, i, baseDN)
	}
	dns <- fmt.Sprintf("uid=%s-witness,ou=People,%s", prefix, baseDN)
	close(dns)
	var wg sync.WaitGroup
	var mu sync.Mutex
	failed := 0
	for range refillWriters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var c *ldap.Conn
			defer func() {
				if c != nil {
					c.Close()
				}
			}()
			for dn := range dns {
				var err error
				for attempt := 0; attempt < 5; attempt++ {
					if c == nil {
						if c, err = dialAdminAt(localLDAPAddr); err != nil {
							c = nil
							time.Sleep(time.Second)
							continue
						}
					}
					err = c.Del(ldap.NewDelRequest(dn, nil))
					if err == nil || ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
						err = nil
						break
					}
					c.Close()
					c = nil
				}
				if err != nil {
					mu.Lock()
					failed++
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if failed > 0 {
		fmt.Fprintf(GinkgoWriter, "refill cleanup: %d entries with prefix %s could not be deleted\n", failed, prefix)
	}
}

// dialAdminAt dials addr and binds as the data rootDN.
func dialAdminAt(addr string) (*ldap.Conn, error) {
	c, err := ldap.DialURL("ldap://"+addr, ldap.DialWithDialer(&netDialer))
	if err != nil {
		return nil, err
	}
	c.SetTimeout(30 * time.Second)
	if err := c.Bind("cn=admin,"+baseDN, adminPW); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// refillEveryRWAddr names every RW pod of every site with its per-pod NodePort
// address: this site's under "local/", a peer site's under its node address.
// E2E_PEER_NODE_IPS lists the peer sites' node addresses (multi-site runs);
// each site runs the same StatefulSet shape (one chart, ADR-028).
func refillEveryRWAddr(pods []string) map[string]string {
	addrs := map[string]string{}
	for _, p := range pods {
		addrs["local/"+p] = podNodePortAddr(p, "E2E_POD_NODEPORT_BASE")
	}
	base, _ := strconv.Atoi(os.Getenv("E2E_POD_NODEPORT_BASE"))
	for _, ip := range strings.Fields(os.Getenv("E2E_PEER_NODE_IPS")) {
		for i := range pods {
			addrs[fmt.Sprintf("%s/slapd-%d", ip, i)] = fmt.Sprintf("%s:%d", ip, base+i)
		}
	}
	return addrs
}

// refillCountAt counts the spec's entries (witness included) at addr, read as
// the data rootDN. -1 when the read failed, 0 when the tree is not there yet.
// The password is the same on every site (shared database credentials).
func refillCountAt(addr, prefix string) int {
	c, err := ldap.DialURL("ldap://"+addr, ldap.DialWithDialer(&netDialer))
	if err != nil {
		return -1
	}
	defer c.Close()
	c.SetTimeout(30 * time.Second)
	if err := c.Bind("cn=admin,"+baseDN, adminPW); err != nil {
		return -1
	}
	res, err := c.Search(ldap.NewSearchRequest("ou=People,"+baseDN,
		ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 0, false,
		fmt.Sprintf("(uid=%s-*)", prefix), []string{"1.1"}, nil))
	if err != nil {
		if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
			return 0
		}
		return -1
	}
	return len(res.Entries)
}

// killMidRefill waits for the StatefulSet's replacement of the pod with UID
// old, reads its count through a port-forward (which reaches the pod before it
// is Ready and never a stale endpoint), and deletes it with a grace period of
// 0 at the first reading of some entries and not all. A replacement in
// between (the operator restarts a rebuilt pod once, ADR-056) is followed. It
// fails when the pod is seen complete first: that kill would test nothing.
func killMidRefill(ctx SpecContext, old types.UID, prefix string, want int) (int, time.Time) {
	deadline := time.Now().Add(15 * time.Minute)
	var fwUID types.UID
	var addr string
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	seen := -1
	for time.Now().Before(deadline) {
		p, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, refillPod, metav1.GetOptions{})
		if err != nil || p.UID == old || p.DeletionTimestamp != nil || !slapdContainerRunning(p) {
			time.Sleep(200 * time.Millisecond)
			continue
		}
		if p.UID != fwUID {
			if stop != nil {
				stop()
				stop = nil
			}
			a, s, err := tryPortForwardLDAP(refillPod)
			if err != nil {
				time.Sleep(time.Second)
				continue
			}
			addr, stop, fwUID = a, s, p.UID
		}
		n := refillCountAt(addr, prefix)
		if n > seen {
			seen = n
		}
		switch {
		case n == want:
			Fail(fmt.Sprintf("the rebuilt %s already held all %d entries at the first reading "+
				"that found any; the kill would land after the refill and test nothing. "+
				"Raise E2E_REFILL_ENTRIES", refillPod, want))
		case n > 0:
			grace := int64(0)
			Expect(k8sClient.CoreV1().Pods(namespace).Delete(ctx, refillPod,
				metav1.DeleteOptions{GracePeriodSeconds: &grace})).To(Succeed())
			return n, time.Now()
		}
		time.Sleep(200 * time.Millisecond)
	}
	Fail(fmt.Sprintf("the rebuilt %s never held any of the entries within 15 minutes "+
		"(highest reading %d)", refillPod, seen))
	return 0, time.Time{}
}

func slapdContainerRunning(p *corev1.Pod) bool {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name == "slapd" {
			return cs.State.Running != nil
		}
	}
	return false
}

// followRefillRecovery samples the rebuilt pod every two seconds until its data
// database is released and complete, or until it has been released and short
// for three minutes (it will not recover: nothing more arrives), or 15 minutes.
func followRefillRecovery(ctx SpecContext, prefix string, want int, killedAt time.Time) []refillSample {
	var samples []refillSample
	var releasedShortSince time.Time
	deadline := time.Now().Add(15 * time.Minute)
	addr := podNodePortAddr(refillPod, "E2E_POD_NODEPORT_BASE")
	for time.Now().Before(deadline) && ctx.Err() == nil {
		s := refillConfigOf(refillPod)
		s.at = time.Since(killedAt).Round(time.Second)
		s.count = refillCountAt(addr, prefix)
		samples = append(samples, s)
		released := strings.EqualFold(s.readOnly, "FALSE")
		switch {
		case released && s.count == want:
			return samples
		case released && s.count >= 0 && s.count < want:
			if releasedShortSince.IsZero() {
				releasedShortSince = time.Now()
			}
			if time.Since(releasedShortSince) > 3*time.Minute {
				return samples
			}
		default:
			releasedShortSince = time.Time{}
		}
		time.Sleep(2 * time.Second)
	}
	Expect(samples).NotTo(BeEmpty())
	return samples
}

// refillConfigOf reads the data database's olcReadOnly, olcAccess and
// olcDbNoSync on pod as the config admin. Fields stay empty when unread.
func refillConfigOf(pod string) refillSample {
	s := refillSample{count: -1}
	c, err := tryDialPodConfig(pod)
	if err != nil {
		return s
	}
	defer c.Close()
	res, err := c.Search(ldap.NewSearchRequest("cn=config", ldap.ScopeSingleLevel,
		ldap.NeverDerefAliases, 0, 0, false,
		fmt.Sprintf("(olcSuffix=%s)", ldap.EscapeFilter(baseDN)),
		[]string{"olcReadOnly", "olcAccess", "olcDbNoSync"}, nil))
	if err != nil || len(res.Entries) != 1 {
		return s
	}
	e := res.Entries[0]
	s.readOnly = e.GetAttributeValue("olcReadOnly")
	if s.readOnly == "" {
		s.readOnly = "FALSE" // absent is slapd's default
	}
	for _, v := range e.GetAttributeValues("olcAccess") {
		if i := strings.Index(v, "}"); strings.HasPrefix(v, "{") && i > 0 {
			v = v[i+1:]
		}
		s.access = append(s.access, v)
	}
	s.noSync = strings.ToUpper(e.GetAttributeValue("olcDbNoSync"))
	if s.noSync == "" {
		s.noSync = "FALSE" // absent is slapd's default
	}
	return s
}

// tryPortForwardLDAP is portForwardLDAP returning an error instead of failing,
// for a pod that may not be there yet.
func tryPortForwardLDAP(pod string) (string, func(), error) {
	cfg := restConfig()
	transport, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return "", nil, err
	}
	url := k8sClient.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(namespace).Name(pod).SubResource("portforward").URL()
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, url)
	stop, ready := make(chan struct{}), make(chan struct{})
	fw, err := portforward.New(dialer, []string{"0:1024"}, stop, ready, GinkgoWriter, GinkgoWriter)
	if err != nil {
		return "", nil, err
	}
	failed := make(chan error, 1)
	go func() { failed <- fw.ForwardPorts() }()
	select {
	case <-ready:
	case err := <-failed:
		return "", nil, fmt.Errorf("port-forward to %s: %v", pod, err)
	case <-time.After(10 * time.Second):
		close(stop)
		return "", nil, fmt.Errorf("port-forward to %s did not become ready", pod)
	}
	ports, err := fw.GetPorts()
	if err != nil {
		close(stop)
		return "", nil, err
	}
	return fmt.Sprintf("127.0.0.1:%d", ports[0].Local), func() { close(stop) }, nil
}

// refillLeftoverBudget is how long the cleanup deletes get to reach every pod
// of every site before a remaining entry counts as a divergence.
const refillLeftoverBudget = 5 * time.Minute

// refillEveryPodAddr is refillEveryRWAddr plus the read-only fleet: a delete
// that reached the providers and not a consumer is the same divergence.
func refillEveryPodAddr(ctx SpecContext, pods []string) map[string]string {
	addrs := refillEveryRWAddr(pods)
	ro := 0
	if sts, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, "slapd-readonly", metav1.GetOptions{}); err == nil && sts.Spec.Replicas != nil {
		ro = int(*sts.Spec.Replicas)
	}
	base, err := strconv.Atoi(os.Getenv("E2E_RO_POD_NODEPORT_BASE"))
	if err != nil || ro == 0 {
		return addrs
	}
	ips := append([]string{"local"}, strings.Fields(os.Getenv("E2E_PEER_NODE_IPS"))...)
	for _, ip := range ips {
		for i := range ro {
			host := ip
			if ip == "local" {
				host = os.Getenv("E2E_NODE_IP")
			}
			addrs[fmt.Sprintf("%s/slapd-readonly-%d", ip, i)] = fmt.Sprintf("%s:%d", host, base+i)
		}
	}
	return addrs
}

// expectNoRefillLeftovers polls every pod of every site until none holds an
// entry with the spec's prefix, and fails naming each pod that still does:
// its count, its contextCSN, and the serverIDs that wrote the leftovers.
func expectNoRefillLeftovers(ctx SpecContext, prefix string, pods []string) {
	addrs := refillEveryPodAddr(ctx, pods)
	names := make([]string, 0, len(addrs))
	for name := range addrs {
		names = append(names, name)
	}
	sort.Strings(names)
	remaining := func() map[string]int {
		left := map[string]int{}
		for _, name := range names {
			if n := refillCountAt(addrs[name], prefix); n != 0 {
				left[name] = n // -1: unread, which is not evidence of absence
			}
		}
		return left
	}
	deadline := time.Now().Add(refillLeftoverBudget)
	left := remaining()
	for len(left) > 0 && time.Now().Before(deadline) && ctx.Err() == nil {
		time.Sleep(10 * time.Second)
		left = remaining()
	}
	if len(left) == 0 {
		GinkgoLogr.Info("cleanup deletes reached every pod", "pods", len(names), "prefix", prefix)
		return
	}
	var report strings.Builder
	for _, name := range names {
		n, ok := left[name]
		if !ok {
			continue
		}
		if n < 0 {
			fmt.Fprintf(&report, "\n  %s: unreadable", name)
			continue
		}
		csn, sids := refillLeftoverEvidence(addrs[name], prefix)
		fmt.Fprintf(&report, "\n  %s: %d left, written by serverID %s; contextCSN %s", name, n, sids, csn)
	}
	Fail(fmt.Sprintf("replication divergence after delete: every delete of the %s-* entries was "+
		"accepted, yet %d of %d pods still hold some after %s (or could not be read):%s",
		prefix, len(left), len(names), refillLeftoverBudget, report.String()))
}

// refillLeftoverEvidence reads, at addr, the data suffix's contextCSN and the
// serverIDs in the leftover entries' entryCSN with how many each wrote.
func refillLeftoverEvidence(addr, prefix string) (string, string) {
	c, err := dialAdminAt(addr)
	if err != nil {
		return "unread: " + err.Error(), "unread"
	}
	defer c.Close()
	csn := "unread"
	if res, err := c.Search(ldap.NewSearchRequest(baseDN, ldap.ScopeBaseObject,
		ldap.NeverDerefAliases, 0, 0, false, "(objectClass=*)", []string{"contextCSN"}, nil)); err == nil && len(res.Entries) == 1 {
		csn = "[" + strings.Join(res.Entries[0].GetAttributeValues("contextCSN"), " ") + "]"
	}
	res, err := c.Search(ldap.NewSearchRequest("ou=People,"+baseDN, ldap.ScopeSingleLevel,
		ldap.NeverDerefAliases, 0, 0, false, fmt.Sprintf("(uid=%s-*)", prefix), []string{"entryCSN"}, nil))
	if err != nil {
		return csn, "unread: " + err.Error()
	}
	bySID := map[string]int{}
	for _, e := range res.Entries {
		bySID[csnSIDField(e.GetAttributeValue("entryCSN"))]++
	}
	parts := make([]string, 0, len(bySID))
	for sid, n := range bySID {
		parts = append(parts, fmt.Sprintf("%s (%d)", sid, n))
	}
	sort.Strings(parts)
	return csn, strings.Join(parts, ", ")
}
