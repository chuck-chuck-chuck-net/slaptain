package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// Bootstrapping a cluster's session logs (ADR-056 decision 8).
//
// slapd cannot take olcSpSessionlogSource on a running server, so the init
// container sets it at pod start, and a database the operator created on a
// running pod has none until that pod restarts. The restart is the
// administrator's step, and it is safe only once the pod's journal shows
// minCSN: a journal whose database holds data it never logged crashes slapd
// at every start, at the first consumer that reconnects with a cookie
// (docs/SLAPD-BEHAVIOUR.md). bootstrapSessionlog performs that runbook:
//
//  1. one marker entry into each journal-backed database, at the first site;
//  2. every read-write pod at every site shows minCSN on each journal. A
//     replicated write is logged by every journal it reaches, so a timeout is
//     a finding about replication, not a flake;
//  3. the read-write pods restart one at a time, one site after the other,
//     each surviving its peers' reconnect before the next goes;
//  4. every restarted pod carries the journal source and no in-memory log.
//
// Every spec that asserts behaviour of a cluster or database it created calls
// it, and so does every spec that rebuilds a pod of the shared fixture, for
// that pod, before it finishes. The fixture itself is bootstrapped once, by
// `e2e.sh setup`, through the gated spec at the end of this file.

// bootstrapSite is one site of a cluster, as the bootstrap reaches it.
type bootstrapSite struct {
	name     string
	k8s      kubernetes.Interface
	podAddr  func(pod string) string // host:port of one pod's LDAP listener
	configPW string                  // cn=admin,cn=config on this site's pods
	tls      bool                    // the cluster's spec.ldap.tls.enabled (bindAs)
}

// bootstrapDB is one journal-backed database. Its journal is
// cn=accesslog-<name> (ADR-019); the marker is written as its rootDN.
type bootstrapDB struct {
	name, suffix     string
	adminDN, adminPW string
}

// bootstrapTarget names what to bootstrap. sites[0] takes the write. restart
// limits step 3 to some pods of sites[0] (a re-bootstrap after a rebuild);
// empty means every read-write pod of every site.
type bootstrapTarget struct {
	namespace, cluster string
	sites              []bootstrapSite
	databases          []bootstrapDB
	restart            []string
}

const (
	// bootstrapMinCSNBudget covers replication of one write to every pod of
	// every site, including a peer still rediscovering a moved address
	// (ADR-016 measured 130-268 s).
	bootstrapMinCSNBudget = 8 * time.Minute
	// bootstrapSettle is how long a restarted pod must stay up before the next
	// restart: consumers retry every 10 s by default, and the crash this
	// guards against fires about a second after the first reconnect with a
	// cookie. Ready alone does not show that it survived one.
	bootstrapSettle = 30 * time.Second
)

// bootstrapSessionlog performs ADR-056's runbook on t; see the file comment.
func bootstrapSessionlog(ctx SpecContext, t bootstrapTarget) {
	Expect(t.sites).NotTo(BeEmpty(), "bootstrap of %s: no site", t.cluster)
	Expect(t.databases).NotTo(BeEmpty(), "bootstrap of %s: no journal-backed database", t.cluster)
	marker := fmt.Sprintf("cn=sessionlog-bootstrap-%d", time.Now().UnixNano())

	By(fmt.Sprintf("bootstrap %s: writing %s into each journal-backed database at %s",
		t.cluster, marker, t.sites[0].name))
	for _, db := range t.databases {
		bootstrapWrite(ctx, t, db, marker+","+db.suffix)
	}

	By(fmt.Sprintf("bootstrap %s: waiting for minCSN on every journal of every read-write pod at every site", t.cluster))
	Eventually(ctx, func() error {
		var missing []string
		for _, site := range t.sites {
			for _, pod := range rwPodsAt(ctx, site, t.namespace, t.cluster) {
				for _, db := range t.databases {
					if err := journalHasMinCSN(site, pod, db); err != nil {
						missing = append(missing, fmt.Sprintf("%s/%s %s: %v",
							site.name, pod, ldapv1alpha1.AccesslogSuffix(db.name), err))
					}
				}
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("no minCSN yet on:\n  %s", strings.Join(missing, "\n  "))
		}
		return nil
	}).WithTimeout(bootstrapMinCSNBudget).WithPolling(5*time.Second).Should(Succeed(),
		"the write at %s must reach every journal of every read-write pod at every site; "+
			"restarting a pod whose journal has no minCSN crashes slapd (ADR-056 decision 8)",
		t.sites[0].name)

	for i, site := range t.sites {
		pods := rwPodsAt(ctx, site, t.namespace, t.cluster)
		if len(t.restart) > 0 {
			if i > 0 {
				break
			}
			pods = t.restart
		}
		for _, pod := range pods {
			restartAndSettle(ctx, site, t.namespace, pod)
		}
	}

	By(fmt.Sprintf("bootstrap %s: every restarted pod sources each session log from its journal", t.cluster))
	for i, site := range t.sites {
		pods := rwPodsAt(ctx, site, t.namespace, t.cluster)
		if len(t.restart) > 0 {
			if i > 0 {
				break
			}
			pods = t.restart
		}
		for _, pod := range pods {
			for _, db := range t.databases {
				expectJournalSessionlog(ctx, site, pod, db)
			}
		}
	}

	for _, db := range t.databases {
		bootstrapDelete(t, db, marker+","+db.suffix)
	}
}

// bootstrapWrite adds the marker on the first read-write pod of sites[0]
// that takes it. A pod under an ADR-036 authorship hold refuses writes, and a
// rebuilt pod usually carries one, so the others are tried in turn.
func bootstrapWrite(ctx SpecContext, t bootstrapTarget, db bootstrapDB, dn string) {
	site := t.sites[0]
	Eventually(ctx, func() error {
		var errs []error
		for _, pod := range rwPodsAt(ctx, site, t.namespace, t.cluster) {
			c, err := dialBound(site.podAddr(pod), db.adminDN, db.adminPW, site.tls)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", pod, err))
				continue
			}
			req := ldap.NewAddRequest(dn, nil)
			req.Attribute("objectClass", []string{"organizationalRole"})
			req.Attribute("cn", []string{strings.TrimPrefix(strings.SplitN(dn, ",", 2)[0], "cn=")})
			err = c.Add(req)
			c.Close()
			if err == nil || ldap.IsErrorWithCode(err, ldap.LDAPResultEntryAlreadyExists) {
				return nil
			}
			errs = append(errs, fmt.Errorf("%s: %w", pod, err))
		}
		return errors.Join(errs...)
	}).WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(Succeed(),
		"no read-write pod of %s at %s took the bootstrap write %s", t.cluster, site.name, dn)
}

// bootstrapDelete removes the marker again, best effort: it is one more
// logged write, and its absence changes nothing for a later spec.
func bootstrapDelete(t bootstrapTarget, db bootstrapDB, dn string) {
	site := t.sites[0]
	for _, pod := range rwPodsAt(context.Background(), site, t.namespace, t.cluster) {
		c, err := dialBound(site.podAddr(pod), db.adminDN, db.adminPW, site.tls)
		if err != nil {
			continue
		}
		err = c.Del(ldap.NewDelRequest(dn, nil))
		c.Close()
		if err == nil || ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
			return
		}
	}
}

// journalHasMinCSN reads the journal's root entry on one pod as the config
// admin. A missing root entry and an empty minCSN are both "not yet".
func journalHasMinCSN(site bootstrapSite, pod string, db bootstrapDB) error {
	c, err := dialBound(site.podAddr(pod), configAdminDN, site.configPW, site.tls)
	if err != nil {
		return err
	}
	defer c.Close()
	res, err := c.Search(ldap.NewSearchRequest(ldapv1alpha1.AccesslogSuffix(db.name),
		ldap.ScopeBaseObject, ldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=*)", []string{"minCSN"}, nil))
	if err != nil {
		return err
	}
	if len(res.Entries) != 1 || len(res.Entries[0].GetAttributeValues("minCSN")) == 0 {
		return errors.New("no minCSN")
	}
	return nil
}

// restartAndSettle deletes one pod and waits for its replacement to be Ready
// and to stay up through bootstrapSettle with its slapd container never
// restarted.
func restartAndSettle(ctx SpecContext, site bootstrapSite, ns, pod string) {
	By(fmt.Sprintf("restarting %s/%s", site.name, pod))
	old, err := site.k8s.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "get %s/%s", site.name, pod)
	Expect(site.k8s.CoreV1().Pods(ns).Delete(ctx, pod, metav1.DeleteOptions{})).To(Succeed())
	var uid string
	Eventually(ctx, func() error {
		p, err := site.k8s.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if p.UID == old.UID || p.DeletionTimestamp != nil || !podIsReady(p) {
			return fmt.Errorf("%s/%s not yet replaced and Ready", site.name, pod)
		}
		uid = string(p.UID)
		return nil
	}).WithTimeout(5*time.Minute).WithPolling(2*time.Second).Should(Succeed(),
		"%s/%s must come back Ready after a restart", site.name, pod)
	Consistently(ctx, func() error {
		p, err := site.k8s.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if string(p.UID) != uid {
			return fmt.Errorf("%s/%s was replaced again", site.name, pod)
		}
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name == "slapd" && cs.RestartCount > 0 {
				last := "no termination recorded"
				if term := cs.LastTerminationState.Terminated; term != nil {
					last = fmt.Sprintf("exit %d (%s)", term.ExitCode, term.Reason)
				}
				return fmt.Errorf("%s/%s: slapd restarted after the bootstrap restart, %s", site.name, pod, last)
			}
		}
		return nil
	}).WithTimeout(bootstrapSettle).WithPolling(2*time.Second).Should(Succeed(),
		"%s/%s must survive its peers' reconnect after the restart", site.name, pod)
}

// expectJournalSessionlog asserts that a pod's data database sources its
// session log from its own journal, with no in-memory log beside it.
func expectJournalSessionlog(ctx SpecContext, site bootstrapSite, pod string, db bootstrapDB) {
	var dn string
	var source, inMemory []string
	Eventually(ctx, func() error {
		c, err := dialBound(site.podAddr(pod), configAdminDN, site.configPW, site.tls)
		if err != nil {
			return err
		}
		defer c.Close()
		dn, source, inMemory, err = sessionlogAttrs(c, db.suffix)
		return err
	}).WithTimeout(2*time.Minute).WithPolling(5*time.Second).Should(Succeed(),
		"read the session log of %s on %s/%s", db.suffix, site.name, pod)
	Expect(inMemory).To(BeEmpty(), "%s/%s: %s carries an in-memory olcSpSessionlog %v",
		site.name, pod, dn, inMemory)
	Expect(source).To(HaveLen(1), "%s/%s: %s must carry exactly one olcSpSessionlogSource; got %v",
		site.name, pod, dn, source)
	Expect(strings.EqualFold(source[0], ldapv1alpha1.AccesslogSuffix(db.name))).To(BeTrue(),
		"%s/%s: %s olcSpSessionlogSource is %q, not its journal %q",
		site.name, pod, dn, source[0], ldapv1alpha1.AccesslogSuffix(db.name))
}

// sessionlogAttrs reads the syncprov overlay of the data database serving
// suffix: its DN, olcSpSessionlogSource and olcSpSessionlog, trimmed.
func sessionlogAttrs(c *ldap.Conn, suffix string) (string, []string, []string, error) {
	res, err := c.Search(ldap.NewSearchRequest("cn=config", ldap.ScopeSingleLevel,
		ldap.NeverDerefAliases, 0, 0, false,
		"(&(objectClass=olcMdbConfig)(olcSuffix="+ldap.EscapeFilter(suffix)+"))",
		[]string{"dn"}, nil))
	if err != nil {
		return "", nil, nil, err
	}
	if len(res.Entries) != 1 {
		return "", nil, nil, fmt.Errorf("%d databases serve %s", len(res.Entries), suffix)
	}
	res, err = c.Search(ldap.NewSearchRequest(res.Entries[0].DN, ldap.ScopeSingleLevel,
		ldap.NeverDerefAliases, 0, 0, false, "(objectClass=olcSyncProvConfig)",
		[]string{"olcSpSessionlogSource", "olcSpSessionlog"}, nil))
	if err != nil {
		return "", nil, nil, err
	}
	if len(res.Entries) != 1 {
		return "", nil, nil, fmt.Errorf("%d syncprov overlays on %s", len(res.Entries), suffix)
	}
	e := res.Entries[0]
	trim := func(vs []string) []string {
		var out []string
		for _, v := range vs {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	return e.DN, trim(e.GetEqualFoldAttributeValues("olcSpSessionlogSource")),
		trim(e.GetEqualFoldAttributeValues("olcSpSessionlog")), nil
}

// rwPodsAt lists a cluster's read-write pods at one site, by its declared
// replica count, in ordinal order.
func rwPodsAt(ctx context.Context, site bootstrapSite, ns, cluster string) []string {
	sts, err := site.k8s.AppsV1().StatefulSets(ns).Get(ctx, cluster, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "get StatefulSet %s at %s", cluster, site.name)
	n := int32(1)
	if sts.Spec.Replicas != nil {
		n = *sts.Spec.Replicas
	}
	pods := make([]string, 0, n)
	for i := int32(0); i < n; i++ {
		pods = append(pods, fmt.Sprintf("%s-%d", cluster, i))
	}
	return pods
}

func podIsReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func dialBound(addr, dn, pw string, tlsOn bool) (*ldap.Conn, error) {
	if addr == "" {
		return nil, errors.New("no address")
	}
	c, err := ldap.DialURL("ldap://"+addr, ldap.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}))
	if err != nil {
		return nil, err
	}
	c.SetTimeout(10 * time.Second)
	if err := bindAs(c, dn, pw, tlsOn); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// fixtureLocalSite is the shared `slapd` cluster at the site the suite runs
// against, reached through its per-pod NodePorts.
func fixtureLocalSite() bootstrapSite {
	return bootstrapSite{
		name:     "local",
		k8s:      k8sClient,
		podAddr:  func(pod string) string { return podNodePortAddr(pod, "E2E_POD_NODEPORT_BASE") },
		configPW: rootPW,
		tls:      fixtureTLS,
	}
}

// fixtureDatabases lists the fixture's journal-backed databases, each with
// its rootDN and password.
func fixtureDatabases(ctx context.Context) []bootstrapDB {
	list := &ldapv1alpha1.SlapdDatabaseList{}
	Expect(crdClient.List(ctx, list, client.InNamespace(namespace))).To(Succeed())
	var out []bootstrapDB
	for i := range list.Items {
		sd := &list.Items[i]
		if sd.Spec.ClusterRef != "slapd" || sd.DeletionTimestamp != nil || !sd.DeltaSyncEnabled() {
			continue
		}
		secret := sd.Name + "-credentials"
		switch sd.Name {
		case dbCRName:
			secret = envOrDefault("DB_CREDENTIALS_SECRET", secret)
		case os.Getenv("DB2_CR_NAME"):
			secret = envOrDefault("DB2_CREDENTIALS_SECRET", secret)
		}
		s, err := k8sClient.CoreV1().Secrets(namespace).Get(ctx, secret, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "read %s", secret)
		out = append(out, bootstrapDB{
			name: sd.Name, suffix: sd.Spec.Suffix,
			adminDN: "cn=admin," + sd.Spec.Suffix, adminPW: string(s.Data["root-password"]),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// rebootstrapFixturePods re-bootstraps fixture pods a spec rebuilt: the
// write goes to the local site, every local read-write pod must show minCSN,
// and only the named pods restart.
func rebootstrapFixturePods(ctx SpecContext, pods ...string) {
	bootstrapSessionlog(ctx, bootstrapTarget{
		namespace: namespace, cluster: "slapd",
		sites:     []bootstrapSite{fixtureLocalSite()},
		databases: fixtureDatabases(ctx),
		restart:   pods,
	})
}

// fixtureSites is every site of the fixture, from E2E_BOOTSTRAP_SITES: one
// `name|kubeconfig|node-address` per site, the founder first. Each site's
// pods are reached through the same per-pod NodePort base, and its config
// password is read from that site's own Secret.
func fixtureSites(ctx context.Context) []bootstrapSite {
	spec := strings.Fields(os.Getenv("E2E_BOOTSTRAP_SITES"))
	if len(spec) == 0 {
		return []bootstrapSite{fixtureLocalSite()}
	}
	base := os.Getenv("E2E_POD_NODEPORT_BASE")
	var sites []bootstrapSite
	for _, s := range spec {
		f := strings.Split(s, "|")
		Expect(f).To(HaveLen(3), "E2E_BOOTSTRAP_SITES entry %q is not name|kubeconfig|address", s)
		cfg, err := clientcmd.BuildConfigFromFlags("", f[1])
		Expect(err).NotTo(HaveOccurred(), "kubeconfig of %s", f[0])
		k8s, err := kubernetes.NewForConfig(cfg)
		Expect(err).NotTo(HaveOccurred(), "client for %s", f[0])
		sec, err := k8s.CoreV1().Secrets(namespace).Get(ctx, "slapd-config-password", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "config password at %s", f[0])
		nodeIP := f[2]
		sites = append(sites, bootstrapSite{
			name: f[0], k8s: k8s, configPW: string(sec.Data["root-password"]), tls: fixtureTLS,
			podAddr: func(pod string) string {
				parts := strings.Split(pod, "-")
				var ord, b int
				fmt.Sscanf(parts[len(parts)-1], "%d", &ord)
				fmt.Sscanf(base, "%d", &b)
				return fmt.Sprintf("%s:%d", nodeIP, b+ord)
			},
		})
	}
	return sites
}

// The fixture bootstrap. `e2e.sh setup` runs it once, after the fixture's
// databases are Running at every site; it is registered only then, so an
// ordinary `e2e.sh test` never restarts the fixture.
var _ = func() bool {
	if os.Getenv("E2E_FIXTURE_BOOTSTRAP") != "1" {
		return false
	}
	Describe("fixture session log bootstrap", Label("fixture-bootstrap"), func() {
		It("bootstraps every journal-backed database of the fixture at every site", func(ctx SpecContext) {
			start := time.Now()
			bootstrapSessionlog(ctx, bootstrapTarget{
				namespace: namespace, cluster: "slapd",
				sites:     fixtureSites(ctx),
				databases: fixtureDatabases(ctx),
			})
			fmt.Fprintf(GinkgoWriter, "BOOTSTRAP: fixture bootstrapped in %s\n", time.Since(start).Round(time.Second))
		}, NodeTimeout(30*time.Minute))
	})
	return true
}()
