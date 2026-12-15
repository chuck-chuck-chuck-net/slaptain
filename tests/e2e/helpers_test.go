package e2e_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ── Kubernetes helpers ────────────────────────────────────────────────────────

func newK8sClient() *kubernetes.Clientset {
	c, err := kubernetes.NewForConfig(restConfig())
	Expect(err).NotTo(HaveOccurred(), "failed to create k8s client")
	return c
}

func newCRDClient() client.Client {
	cfg := restConfig()
	s := runtime.NewScheme()
	Expect(ldapv1alpha1.AddToScheme(s)).To(Succeed(), "failed to add ldap scheme")
	c, err := client.New(cfg, client.Options{Scheme: s})
	Expect(err).NotTo(HaveOccurred(), "failed to create CRD client")
	return c
}

// restConfig returns the *rest.Config used by both newK8sClient and newCRDClient.
func restConfig() *rest.Config {
	var config *rest.Config
	var err error
	if kubeconfig := os.Getenv("KUBECONFIG"); kubeconfig != "" {
		config, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	} else {
		config, err = rest.InClusterConfig()
		if err != nil {
			config, err = clientcmd.BuildConfigFromFlags("", os.ExpandEnv("$HOME/.kube/config"))
		}
	}
	Expect(err).NotTo(HaveOccurred(), "failed to build k8s config")
	return config
}

func statefulSetReady(c *kubernetes.Clientset, ns, name string) bool {
	sts, err := c.AppsV1().StatefulSets(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return false
	}
	desired := int32(1)
	if sts.Spec.Replicas != nil {
		desired = *sts.Spec.Replicas
	}
	return sts.Status.ReadyReplicas >= desired
}

// podReady returns true when pod <name> is in Running phase with every container ready.
func podReady(c *kubernetes.Clientset, ns, name string) bool {
	pod, err := c.CoreV1().Pods(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return false
	}
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	if len(pod.Status.ContainerStatuses) == 0 {
		return false
	}
	for _, cs := range pod.Status.ContainerStatuses {
		if !cs.Ready {
			return false
		}
	}
	return true
}

// slapdDatabaseRunning returns true when the named SlapdDatabase CR has phase=Running.
func slapdDatabaseRunning(c client.Client, ns, name string) bool {
	db := &ldapv1alpha1.SlapdDatabase{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: name, Namespace: ns}, db); err != nil {
		return false
	}
	return db.Status.Phase == ldapv1alpha1.DatabasePhaseRunning
}

// dataPresentCondition returns the named SlapdDatabase's DataPresent condition,
// or nil when the CR or the condition is absent.
//
// DataPresent is ADR-025 decision 5's standing detector: the suffix's root
// entry must be visible to an ordinary base search on EVERY reached pod — RW
// pods and, since 2026-09-14, the read-only fleet too — so a pod whose suffix
// was demoted to a hidden glue turns it False. Asserting it True is therefore
// an assertion that no pod is silently broken — cheap, and the operator has
// already done the per-pod work.
func dataPresentCondition(c client.Client, ns, name string) *metav1.Condition {
	db := &ldapv1alpha1.SlapdDatabase{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: name, Namespace: ns}, db); err != nil {
		return nil
	}
	for i := range db.Status.Conditions {
		if db.Status.Conditions[i].Type == "DataPresent" {
			return &db.Status.Conditions[i]
		}
	}
	return nil
}

// describeDataPresent renders the condition for a failure message.
func describeDataPresent(cond *metav1.Condition) string {
	if cond == nil {
		return "<no DataPresent condition>"
	}
	return fmt.Sprintf("%s/%s: %s", cond.Status, cond.Reason, cond.Message)
}

// slapdSchemaApplied returns true when the named SlapdSchema CR has applied=true.
func slapdSchemaApplied(c client.Client, ns, name string) bool {
	ss := &ldapv1alpha1.SlapdSchema{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: name, Namespace: ns}, ss); err != nil {
		return false
	}
	return ss.Status.Applied
}

func jobSucceeded(c *kubernetes.Clientset, ns, name string) bool {
	job, err := c.BatchV1().Jobs(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return false
	}
	for _, cond := range job.Status.Conditions {
		if cond.Type == batchv1.JobComplete && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func deploymentReady(c *kubernetes.Clientset, ns, name string) bool {
	d, err := c.AppsV1().Deployments(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return false
	}
	return d.Status.ReadyReplicas >= 1
}

// ── Pod log helpers ──────────────────────────────────────────────────────────

// rwPodNames returns the RW StatefulSet's pod names (slapd-0 … slapd-N-1),
// derived from its desired replica count rather than a label list — pods can be
// mid-recreation, and the desired set is what we want to inspect.
func rwPodNames(ctx context.Context, stsName string) []string {
	sts, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, stsName, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "get statefulset %s", stsName)
	n := int32(1)
	if sts.Spec.Replicas != nil {
		n = *sts.Spec.Replicas
	}
	names := make([]string, 0, n)
	for i := int32(0); i < n; i++ {
		names = append(names, fmt.Sprintf("%s-%d", stsName, i))
	}
	return names
}

// countInContainerLog streams one container's log for one pod — limited to
// entries at or after `since` — and counts occurrences of `needle`. It streams
// rather than buffering because the logs this is used on can be enormous: the
// pathology it looks for is a log storm. A pod that was deleted and recreated
// only has the new container's log, which is exactly the window a recovery test
// cares about.
func countInContainerLog(ctx context.Context, podName, container string, since time.Time, needle string) (int, error) {
	sinceTime := metav1.NewTime(since)
	req := k8sClient.CoreV1().Pods(namespace).GetLogs(podName, &corev1.PodLogOptions{
		Container: container,
		SinceTime: &sinceTime,
	})
	stream, err := req.Stream(ctx)
	if err != nil {
		return 0, err
	}
	defer stream.Close() //nolint:errcheck // read-only stream

	// bufio.Reader, not Scanner: a Scanner gives up on a line longer than its
	// buffer, and slapd can emit long lines. Reading to the delimiter cannot
	// split a match, since the needles we look for never contain a newline.
	r := bufio.NewReader(stream)
	n := 0
	for {
		line, err := r.ReadString('\n')
		n += strings.Count(line, needle)
		if err != nil {
			if err == io.EOF {
				return n, nil
			}
			return n, err
		}
	}
}

// countInSlapdLogs counts occurrences of `needle` in the slapd container log of
// every named pod since `since`. Returns the per-pod counts and the total. A pod
// whose log cannot be read is reported as an error entry rather than silently
// counted as zero — "no log" must never read as "no problem".
func countInSlapdLogs(ctx context.Context, podNames []string, since time.Time, needle string) (map[string]int, int, []string) {
	counts := map[string]int{}
	var problems []string
	total := 0
	for _, p := range podNames {
		n, err := countInContainerLog(ctx, p, "slapd", since, needle)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		counts[p] = n
		total += n
	}
	return counts, total, problems
}

// ── LDAP helpers ──────────────────────────────────────────────────────────────

func connectLDAP(addr, base, password string) *ldap.Conn {
	conn, err := ldap.Dial("tcp", addr)
	Expect(err).NotTo(HaveOccurred(), "failed to dial LDAP at %s", addr)
	adminDN := fmt.Sprintf("cn=admin,%s", base)
	Expect(conn.Bind(adminDN, password)).To(Succeed(), "admin bind failed")
	return conn
}

// ldapExists returns true when a single entry exists at dn.
//
// Errors are folded into "false" because the typical caller is an Eventually
// loop polling for an entry to appear/disappear, where transient "not yet"
// states (LDAPResultNoSuchObject) are expected. But genuine failures
// (connection drops, referrals, ACL refusals, server errors) would otherwise
// be invisible — Expect-style callers see only "false" with no diagnostic.
// So: NoSuchObject is silent (the expected "doesn't exist"); every other
// error is logged to GinkgoWriter with the DN and the LDAP result code,
// which surfaces in the failure output for the spec that called us.
func ldapExists(conn *ldap.Conn, dn string) bool {
	req := ldap.NewSearchRequest(dn,
		ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=*)", []string{"dn"}, nil)
	result, err := conn.Search(req)
	if err != nil {
		if !ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
			fmt.Fprintf(GinkgoWriter, "ldapExists(%q): search returned non-NoSuchObject error: %v\n", dn, err)
		}
		return false
	}
	return len(result.Entries) == 1
}

// ldapSearch runs a subtree search and returns entries; fails the test on error.
func ldapSearch(conn *ldap.Conn, base, filter string, attrs ...string) []*ldap.Entry {
	req := ldap.NewSearchRequest(base,
		ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
		0, 0, false, filter, attrs, nil)
	result, err := conn.Search(req)
	Expect(err).NotTo(HaveOccurred(), "ldapSearch(%s, %s) failed", base, filter)
	return result.Entries
}

// ldapAdd is idempotent: an "entry already exists" error is silently ignored.
func ldapAdd(conn *ldap.Conn, req *ldap.AddRequest) {
	err := conn.Add(req)
	if ldap.IsErrorWithCode(err, ldap.LDAPResultEntryAlreadyExists) {
		return
	}
	Expect(err).NotTo(HaveOccurred(), "ldapAdd(%s) failed", req.DN)
}

// refreshLDAPConn checks if ldapConn is still alive and reconnects if needed.
// This guards against server-side connection resets caused by operator
// reconciliation (e.g. olcSyncRepl replacement restarts slapd's replication
// engine and can drop existing client connections).
func refreshLDAPConn() {
	if ldapConn == nil {
		ldapConn = retryConnectLDAP(context.Background(), localLDAPAddr, baseDN, adminPW)
		return
	}
	// Lightweight rootDSE search as a connection health check.
	req := ldap.NewSearchRequest("", ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=*)", []string{"1.1"}, nil)
	if _, err := ldapConn.Search(req); err != nil {
		ldapConn.Close()
		ldapConn = retryConnectLDAP(context.Background(), localLDAPAddr, baseDN, adminPW)
	}
}

// configAdminDN is the cn=config rootDN.
const configAdminDN = "cn=admin,cn=config"

// needsTLS says whether a bind as dn on a cluster whose spec.ldap.tls.enabled
// is tlsOn must travel over TLS: on a TLS cluster slapd refuses the cn=config
// admin's bind in plaintext (ADR-058: olcSecurity simple_bind=1 on the config
// database). Other DNs bind over plain ldap:// as before.
func needsTLS(dn string, tlsOn bool) bool {
	return tlsOn && strings.EqualFold(dn, configAdminDN)
}

// tlsNodePorts maps a plaintext NodePort the suite dials to the NodePort of
// the same Service's ldaps port (636 → 1025). It is filled from the env that
// tests/e2e.sh exports (the per-pod bases and the slapd-external pair), which
// hold at every site because every site gets the same NodePort numbers, and
// by exposePodNodePort for the Services a spec creates itself.
var (
	tlsNodePortsMu   sync.Mutex
	tlsNodePorts     map[int]int
	tlsNodePortsOnce sync.Once
)

// perPodNodePorts is how many ordinals a per-pod NodePort base covers; the
// RW and RO bases tests/e2e.sh uses are this far apart.
const perPodNodePorts = 10

func loadTLSNodePorts() {
	tlsNodePorts = map[int]int{}
	envInt := func(k string) (int, bool) {
		v, err := strconv.Atoi(os.Getenv(k))
		return v, err == nil
	}
	for _, pair := range [][2]string{
		{"E2E_POD_NODEPORT_BASE", "E2E_POD_TLS_NODEPORT_BASE"},
		{"E2E_RO_POD_NODEPORT_BASE", "E2E_RO_POD_TLS_NODEPORT_BASE"},
	} {
		plain, ok1 := envInt(pair[0])
		tlsBase, ok2 := envInt(pair[1])
		if ok1 && ok2 {
			for i := 0; i < perPodNodePorts; i++ {
				tlsNodePorts[plain+i] = tlsBase + i
			}
		}
	}
	if plain, ok := envInt("E2E_LDAP_NODEPORT"); ok {
		if tlsPort, ok := envInt("E2E_LDAPS_NODEPORT"); ok {
			tlsNodePorts[plain] = tlsPort
		}
	}
}

// registerTLSNodePort records that a Service the suite created serves ldaps
// on tlsPort beside plain.
func registerTLSNodePort(plain, tlsPort int) {
	tlsNodePortsOnce.Do(loadTLSNodePorts)
	tlsNodePortsMu.Lock()
	defer tlsNodePortsMu.Unlock()
	tlsNodePorts[plain] = tlsPort
}

// ldapsAddr turns a plaintext host:port the suite dials into the host:port of
// the same Service's ldaps port.
func ldapsAddr(addr string) (string, error) {
	tlsNodePortsOnce.Do(loadTLSNodePorts)
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("ldaps address for %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return "", fmt.Errorf("ldaps address for %q: %w", addr, err)
	}
	tlsNodePortsMu.Lock()
	tlsPort, ok := tlsNodePorts[port]
	tlsNodePortsMu.Unlock()
	if !ok {
		return "", fmt.Errorf("no ldaps NodePort known beside %s (tests/e2e.sh exports the bases; "+
			"exposePodNodePort registers the Services a spec creates)", addr)
	}
	return net.JoinHostPort(host, strconv.Itoa(tlsPort)), nil
}

// dialAs dials the Service behind addr, a plaintext host:port, for a bind as
// dn: over ldaps:// on the same Service's TLS port when needsTLS, else over
// plain ldap:// at addr. TLS is unverified, as everywhere in this suite: the
// point is confidentiality on the wire, not server identity. Like the
// operator's control channel (ADR-058), it is TLS from the first byte; no
// connection is upgraded with StartTLS. Bind with bindAs.
func dialAs(addr, dn string, tlsOn bool) (*ldap.Conn, error) {
	dialer := ldap.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second})
	if !needsTLS(dn, tlsOn) {
		return ldap.DialURL("ldap://"+addr, dialer)
	}
	a, err := ldapsAddr(addr)
	if err != nil {
		return nil, err
	}
	//nolint:gosec // G402: confidentiality on the wire, not server identity
	return ldap.DialURL("ldaps://"+a, dialer,
		ldap.DialWithTLSConfig(&tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}))
}

// bindAs binds c as dn. Every bind in this suite as the cn=config admin goes
// through here. tlsOn is the target cluster's spec.ldap.tls.enabled
// (fixtureTLS for the fixture, clusterTLS for any other): when the bind
// needsTLS and c is not a TLS connection (dial it with dialAs), bindAs refuses
// rather than send the password in clear.
func bindAs(c *ldap.Conn, dn, password string, tlsOn bool) error {
	if needsTLS(dn, tlsOn) {
		if _, ok := c.TLSConnectionState(); !ok {
			return fmt.Errorf("refusing a plaintext bind as %s on a TLS cluster: dial it with dialAs", dn)
		}
	}
	return c.Bind(dn, password)
}

// dialBoundEventually dials addr with dialAs and binds as dn, retrying for up
// to two minutes: a pod between connections or mid-restart is "not yet".
func dialBoundEventually(ctx context.Context, addr, dn, password string, tlsOn bool) *ldap.Conn {
	var conn *ldap.Conn
	Eventually(ctx, func() error {
		c, err := dialAs(addr, dn, tlsOn)
		if err != nil {
			return err
		}
		c.SetTimeout(10 * time.Second)
		if err := bindAs(c, dn, password, tlsOn); err != nil {
			c.Close()
			return err
		}
		conn = c
		return nil
	}).WithTimeout(2*time.Minute).WithPolling(2*time.Second).Should(Succeed(),
		"bind as %s at %s", dn, addr)
	return conn
}

// clusterTLS reads spec.ldap.tls.enabled of a SlapdCluster in the suite's
// namespace.
func clusterTLS(ctx context.Context, name string) bool {
	sc := &ldapv1alpha1.SlapdCluster{}
	Expect(crdClient.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, sc)).To(Succeed(),
		"read SlapdCluster %s for its TLS setting", name)
	return sc.Spec.LDAP.TLS.Enabled
}

// retryConnectLDAP retries dialing + binding as admin until success or the
// context deadline is reached. Use this instead of connectLDAP when a transient
// failure is expected — e.g. immediately after a pod restart when kubectl
// port-forward may briefly return EOF while it re-establishes to a new backend.
//
// The retry loop verifies the connection with a rootDSE search after binding.
// This catches connections that are TCP-established but about to be dropped
// (e.g. during operator reconciliation of syncrepl stanzas).
func retryConnectLDAP(ctx context.Context, addr, base, password string) *ldap.Conn {
	var conn *ldap.Conn
	Eventually(ctx, func() bool {
		c, err := ldap.Dial("tcp", addr)
		if err != nil {
			return false
		}
		adminDN := fmt.Sprintf("cn=admin,%s", base)
		if err := c.Bind(adminDN, password); err != nil {
			c.Close()
			return false
		}
		// Verify the connection is responsive, not just TCP-connected.
		req := ldap.NewSearchRequest("", ldap.ScopeBaseObject, ldap.NeverDerefAliases,
			0, 0, false, "(objectClass=*)", []string{"1.1"}, nil)
		if _, err := c.Search(req); err != nil {
			c.Close()
			return false
		}
		conn = c
		return true
	}).WithTimeout(30*time.Second).WithPolling(2*time.Second).Should(BeTrue(),
		"should reconnect to LDAP at %s within 30 s", addr)
	return conn
}

// existsOnPod dials one read-write pod afresh, binds as the data admin and
// reports whether dn exists there; any dial, bind or search failure reads as
// "not yet". A fresh connection per call is what makes it safe across a
// restart of that pod: the per-pod NodePort Service follows the replacement
// pod by name.
func existsOnPod(pod, dn string) bool {
	conn, err := tryDialAnyPod(pod, fmt.Sprintf("cn=admin,%s", baseDN), adminPW)
	if err != nil {
		fmt.Fprintf(GinkgoWriter, "existsOnPod(%s): %v\n", pod, err)
		return false
	}
	defer conn.Close()
	return ldapExists(conn, dn)
}

// refreshPodConn checks if a per-pod LDAP connection is still alive and
// re-establishes it via dialPodLDAP if dead. Call this before first use when
// the connection may have sat idle (e.g. while other connections were being
// established). The old cancel function is called on reconnect.
func refreshPodConn(conn *ldap.Conn, cancel context.CancelFunc, ns, podName, localPort string) (*ldap.Conn, context.CancelFunc) {
	req := ldap.NewSearchRequest("", ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=*)", []string{"1.1"}, nil)
	if _, err := conn.Search(req); err == nil {
		return conn, cancel // still alive
	}
	conn.Close()
	cancel()
	return dialPodLDAP(ns, podName, localPort)
}

// refreshReadOnlyPodConn is the read-only variant of refreshPodConn.
func refreshReadOnlyPodConn(conn *ldap.Conn, cancel context.CancelFunc, ns, podName, localPort string) (*ldap.Conn, context.CancelFunc) {
	req := ldap.NewSearchRequest("", ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=*)", []string{"1.1"}, nil)
	if _, err := conn.Search(req); err == nil {
		return conn, cancel
	}
	conn.Close()
	cancel()
	return dialReadOnlyPodLDAP(ns, podName, localPort)
}

// podNodePortAddr returns the NodePort address for a specific pod if per-pod
// NodePort env vars are configured (E2E_NODE_IP + E2E_POD_NODEPORT_BASE).
// Returns "" if not configured. The ordinal is extracted from the pod name
// (e.g. "slapd-2" → 2).
func podNodePortAddr(podName, baseEnv string) string {
	nodeIP := os.Getenv("E2E_NODE_IP")
	baseStr := os.Getenv(baseEnv)
	if nodeIP == "" || baseStr == "" {
		return ""
	}
	// Extract ordinal from pod name: last segment after "-"
	parts := strings.Split(podName, "-")
	ordinalStr := parts[len(parts)-1]
	ordinal := 0
	fmt.Sscanf(ordinalStr, "%d", &ordinal)

	base := 0
	fmt.Sscanf(baseStr, "%d", &base)
	return fmt.Sprintf("%s:%d", nodeIP, base+ordinal)
}

// dialPodLDAP connects directly to a specific slapd pod as admin via its
// dedicated NodePort. E2E_NODE_IP and E2E_POD_NODEPORT_BASE must be set by
// the e2e setup scripts. The returned cancel func is a no-op (kept in the
// signature for callers that still hold per-pod connection lifecycle state);
// connections are torn down by ldap.Conn.Close().
func dialPodLDAP(ns, podName, _ string) (*ldap.Conn, context.CancelFunc) {
	addr := podNodePortAddr(podName, "E2E_POD_NODEPORT_BASE")
	Expect(addr).NotTo(BeEmpty(),
		"E2E_NODE_IP and E2E_POD_NODEPORT_BASE must be set to dial pod %s", podName)
	_ = ns
	return retryConnectLDAP(context.Background(), addr, baseDN, adminPW), func() {}
}

// dialReadOnlyPodLDAP connects directly to a specific read-only slapd pod via
// its dedicated NodePort. E2E_NODE_IP and E2E_RO_POD_NODEPORT_BASE must be set.
func dialReadOnlyPodLDAP(ns, podName, _ string) (*ldap.Conn, context.CancelFunc) {
	addr := podNodePortAddr(podName, "E2E_RO_POD_NODEPORT_BASE")
	Expect(addr).NotTo(BeEmpty(),
		"E2E_NODE_IP and E2E_RO_POD_NODEPORT_BASE must be set to dial RO pod %s", podName)
	_ = ns
	return retryConnectLDAP(context.Background(), addr, baseDN, adminPW), func() {}
}

// addReplTestUser adds a minimal posixAccount entry to ou=People for use in
// replication and resilience tests. Returns the DN. Caller is responsible for
// deleting the entry when done.
func addReplTestUser(conn *ldap.Conn, uid string, uidNum int) string {
	dn := fmt.Sprintf("uid=%s,ou=People,%s", uid, baseDN)
	req := ldap.NewAddRequest(dn, nil)
	req.Attribute("objectClass", []string{"posixAccount", "shadowAccount", "inetOrgPerson"})
	req.Attribute("cn", []string{"Replication Test"})
	req.Attribute("sn", []string{"Test"})
	req.Attribute("uid", []string{uid})
	req.Attribute("uidNumber", []string{fmt.Sprintf("%d", uidNum)})
	req.Attribute("gidNumber", []string{"65500"})
	req.Attribute("homeDirectory", []string{"/dev/null"})
	ldapAdd(conn, req)
	return dn
}

// ── Cross-site replication recovery ──────────────────────────────────────────

// crossSiteRecoveryBudget bounds how long a peer site may take to notice that
// this site's pod IPs have changed and rewrite its syncrepl stanzas.
//
// Sized off a measurement, not a guess. Under ADR-016 pod-routed transport a
// peer's stanzas name our *pod IPs*, so replacing a pod invalidates them until
// the peer's operator rediscovers the new ones. Rediscovery happens inside a
// SlapdCluster reconcile, and for a Running cluster that requeue is
// csnCheckInterval = 60 s; the rewrite is then a further hop through the
// SlapdDatabase controller, and the consumer picks it up on its next syncrepl
// retry (retry="10 +" in the test fixture).
//
// Measured on a three-site pod-routed lab, deleting all of siteA's pods and
// timing a siteA write until it appeared on siteB:
//
//	147 s  by hand (125 s from the first accepted write)
//	140 s  in-suite (E2E_SEED=1787729356)
//	268 s  in-suite, same seed, next run
//
// Right after siteA's pods were Ready, siteB was still naming siteA's previous
// pod IP as a provider — a dead address. The spread is the point: where the
// restart lands in the peer's 60 s requeue cycle, times three peer sites, plus
// syncrepl retry backoff, moves this by minutes. 5 minutes left only 32 s of
// headroom over the 268 s observation, so the budget is 8 — a wait that itself
// races is worse than no wait at all. This is NOT an assertion about acceptable
// production recovery time; the operator-side question of tying rediscovery to
// the CSN-monitoring requeue is tracked separately.
const crossSiteRecoveryBudget = 8 * time.Minute

// waitForCrossSiteReplication blocks until a write made on this site is visible
// on the remote peer site, then removes the probe entry.
//
// Call it from any spec that replaces a pod. Replacing a pod changes its IP,
// and under pod-routed cross-cluster replication (ADR-016) the peer sites'
// syncrepl stanzas name those IPs — so until every peer has rediscovered them,
// cross-site replication is silently dead in the "peer consumes from us"
// direction. Nothing in the peer's own state is wrong, so no local wait
// (StatefulSet ready, CSN convergence, cluster phase Running) detects it: the
// only honest signal available to the runner is a functional probe.
//
// This was a real cascade: `resilience data persists after simultaneous restart
// of all pods` deleted all four siteA pods, and the next spec to write across
// sites — `external replication a write on siteA propagates to siteB` — timed
// out after 104 s waiting for a write that could not arrive, with siteB's
// contextCSN for siteA's serverIDs frozen five seconds before the deletion. The
// spec that invalidates the addresses is the one that must wait for them.
//
// AMENDED 2026-09-19, after the same spec failed the same way a second time:
// "the spec that invalidates them" is not the whole rule, because a spec is not
// the only thing that can. That run's site-1 pods were created 62 s before the
// first spec ran — by SETUP, not by any spec — and the propagation assertion
// (60 s budget) raced a recovery measured at 146-432 s. So the rule is: ANY
// pod-IP change must be followed by this wait, including one that happens
// before the suite starts. BeforeSuite now calls it unconditionally, and
// cleanup_policy_test used to too, because its DATABASE_DIRS churn rolled the
// SHARED fixture cluster; since the ADR-013 amendment of 2026-09-28 it rolls
// nothing and no longer needs the wait.
//
// No-op unless E2E_EXTERNAL_REPL=1, so single-site runs pay nothing.
func waitForCrossSiteReplication(ctx SpecContext, why string) {
	if os.Getenv("E2E_EXTERNAL_REPL") != "1" {
		return // single-site: no peer holds our pod IPs
	}
	remoteAddr := os.Getenv("E2E_REMOTE_LDAP_ADDR")
	if remoteAddr == "" {
		GinkgoLogr.Info("skipping cross-site recovery wait: E2E_REMOTE_LDAP_ADDR unset")
		return
	}
	remotePW := os.Getenv("E2E_REMOTE_ADMIN_PW")
	if remotePW == "" {
		remotePW = adminPW // e2e.sh pre-creates identical database credentials per site
	}

	By("waiting for cross-site replication to recover after " + why +
		" (peer stanzas name our pod IPs — ADR-016)")

	// The local connection may have been severed along with the pods.
	local := retryConnectLDAP(ctx, localLDAPAddr, baseDN, adminPW)
	defer local.Close()

	uid := fmt.Sprintf("xsite-probe-%d-%d", GinkgoRandomSeed(), time.Now().UnixNano()%100000)
	dn := addReplTestUser(local, uid, 65490)
	defer local.Del(ldap.NewDelRequest(dn, nil)) //nolint:errcheck // best-effort; it replicates out

	start := time.Now()
	var remote *ldap.Conn
	defer func() {
		if remote != nil {
			remote.Close()
		}
	}()
	Eventually(ctx, func() bool {
		// Re-dial on every failure: the peer drops client connections while its
		// operator rewrites olcSyncRepl, which is exactly the window we are in.
		if remote == nil {
			// Deadlines, not just retries: a NodePort connection can establish
			// against a backend that no longer exists (stale conntrack after the
			// pod replacement we are waiting on) and then block in readPacket
			// indefinitely, burning the whole budget in one poll.
			c, err := ldap.DialURL("ldap://"+remoteAddr,
				ldap.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}))
			if err != nil {
				return false
			}
			c.SetTimeout(10 * time.Second)
			if err := c.Bind(fmt.Sprintf("cn=admin,%s", baseDN), remotePW); err != nil {
				c.Close()
				return false
			}
			remote = c
		}
		if ldapExists(remote, dn) {
			return true
		}
		// ldapExists folds errors into false; drop a possibly-dead connection so
		// the next poll re-dials rather than polling a corpse.
		if _, err := remote.Search(ldap.NewSearchRequest("", ldap.ScopeBaseObject,
			ldap.NeverDerefAliases, 0, 0, false, "(objectClass=*)", []string{"1.1"}, nil)); err != nil {
			remote.Close()
			remote = nil
		}
		return false
	}).WithTimeout(crossSiteRecoveryBudget).WithPolling(5*time.Second).Should(BeTrue(),
		"cross-site replication did not recover within %s after %s: probe %s never reached %s. "+
			"The peer site is most likely still pointing its syncrepl stanzas at pod IPs that "+
			"no longer exist (ADR-016 pod-routed transport); check its olcSyncRepl providers "+
			"against the current pod IPs.", crossSiteRecoveryBudget, why, dn, remoteAddr)

	GinkgoLogr.Info("cross-site replication recovered",
		"after", why, "elapsed", time.Since(start).Round(time.Second).String(), "probe", dn)
}

// credentialsRE matches the plaintext bind password in an olcSyncRepl stanza,
// bare or quoted.
var credentialsRE = regexp.MustCompile(`credentials=(?:"[^"]*"|\S+)`)

// redactCredentials masks the replication password when a stanza is printed
// into a failure message. Assertions run against the raw stanza; only the
// rendered output is masked. Spec output lands in CI logs and bug reports —
// a real password was captured in one this way (ADR-027 follow-up). The
// operator-side twin lives in operator/cmd/slctl/cmd/redact.go.
func redactCredentials(s string) string {
	return credentialsRE.ReplaceAllString(s, "credentials=<redacted>")
}

// ── External peers: ask the OPERATOR, never the raw spec ─────────────────────

// clusterExternalPeerNames reports one cluster's external peers by name, as the
// operator resolved them.
//
// Reading spec.replication.externalPeers directly is the trap this exists to
// close. On a mesh-driven cluster that field is EMPTY by design: the peers are
// derived from the SlapdMesh plus the operator's own SITE_NAME, applied in
// memory and deliberately never written back, because writing them back would
// make each site's SlapdCluster differ from its neighbours' and destroy the
// byte-identical property ADR-028 §3 rests on. Every consumer therefore has to
// resolve for itself, and one that forgets does not see a wrong cluster — it
// sees an UNWIRED one. That is precisely how a guard reading this field ends up
// skipping a spec that should run, or passing one that asserted nothing.
//
// It reads back status.externalPeerStatuses rather than re-deriving, which is
// the choice MESH-PLAN Phase 6a made for slctl and for the same reason: a second
// authority on a derivation whose output is baked into replicated data is free
// to disagree with the operator you are using it to check. The status list is
// rebuilt from the RESOLVED peer set on every reconcile, one entry per peer with
// its name populated straight away, so the names are current as soon as the mesh
// resolves — the discovery and CSN detail that fills in later is not needed here.
//
// An empty answer means "this cluster has no external peers", never "I could not
// tell": when meshRef is set the call waits for MeshResolved=True and FAILS the
// spec if it never arrives. Silently reading zero is the defect, and returning it
// one layer up would have been the same defect wearing a helper's name.
func clusterExternalPeerNames(ctx context.Context, clusterName string) []string {
	sc := &ldapv1alpha1.SlapdCluster{}
	Expect(crdClient.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: namespace}, sc)).To(Succeed())

	if sc.Spec.MeshRef == "" {
		// Hand-wired: the spec IS the resolved set, and it is authoritative the
		// instant the object exists — nothing to wait for.
		names := make([]string, 0, len(sc.Spec.Replication.ExternalPeers))
		for _, ep := range sc.Spec.Replication.ExternalPeers {
			names = append(names, ep.Name)
		}
		return names
	}

	var cond *metav1.Condition
	Eventually(ctx, func(g Gomega) metav1.ConditionStatus {
		cur := &ldapv1alpha1.SlapdCluster{}
		g.Expect(crdClient.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: namespace}, cur)).To(Succeed())
		sc = cur
		cond = findCondition(cur.Status.Conditions, "MeshResolved")
		g.Expect(cond).NotTo(BeNil(),
			"cluster %q sets spec.meshRef=%q but publishes no MeshResolved condition",
			clusterName, cur.Spec.MeshRef)
		return cond.Status
	}).WithTimeout(2*time.Minute).WithPolling(5*time.Second).
		Should(Equal(metav1.ConditionTrue), func() string {
			if cond == nil {
				return "MeshResolved was never published"
			}
			return fmt.Sprintf("MeshResolved=%s (%s): %s — until the mesh resolves, this cluster's "+
				"peer set is unknown, and treating unknown as empty is the bug this helper exists "+
				"to prevent", cond.Status, cond.Reason, cond.Message)
		})

	names := make([]string, 0, len(sc.Status.ExternalPeerStatuses))
	for _, ps := range sc.Status.ExternalPeerStatuses {
		names = append(names, ps.Name)
	}
	return names
}

// ── StatefulSet rollout ───────────────────────────────────────────────────────

// rolloutSettled reports whether both slapd StatefulSets have finished rolling:
// the controller has observed the current pod template, every pod is at the
// updated revision, and every pod is Ready. It returns an error naming what is
// unsettled rather than a bool, so a caller's failure message says which
// StatefulSet is still moving and why — "not settled" and "could not read the
// StatefulSet" are different answers and must not look alike.
//
// This is the condition a spec that rolls the fleet has to leave behind. A roll
// walks ordinals downward, so a pod that is still serving is no evidence the
// roll is over: the pod a client is talking to may be the one that has not been
// replaced yet. That is the 2026-10-29 scale-seed failure — a 1200-entry seed
// opened a connection to slapd-0 five seconds into a roll started by the
// mesh-peer-removal spec, and slapd-0 was killed under it at entry 448.
func rolloutSettled(ctx context.Context) error {
	for _, name := range []string{"slapd", "slapd-readonly"} {
		s, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			// A cluster with readReplicas=0 has no RO StatefulSet.
			if name == "slapd-readonly" && apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("reading StatefulSet %s: %w", name, err)
		}
		desired := int32(1)
		if s.Spec.Replicas != nil {
			desired = *s.Spec.Replicas
		}
		if s.Status.ObservedGeneration != s.Generation {
			return fmt.Errorf("%s: the StatefulSet controller has not observed generation %d yet (at %d) — "+
				"a pod template change is pending, so the roll has not even started",
				name, s.Generation, s.Status.ObservedGeneration)
		}
		if s.Status.UpdatedReplicas != desired {
			return fmt.Errorf("%s: %d/%d pods at the updated revision %s — roll in flight",
				name, s.Status.UpdatedReplicas, desired, s.Status.UpdateRevision)
		}
		if s.Status.ReadyReplicas != desired {
			return fmt.Errorf("%s: %d/%d pods ready", name, s.Status.ReadyReplicas, desired)
		}
	}
	return nil
}
