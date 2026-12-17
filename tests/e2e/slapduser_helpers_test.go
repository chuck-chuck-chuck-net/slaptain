package e2e_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// Helpers for slapduser_test.go (ADR-060). Every helper takes the site it
// acts on, so the single-site and the mesh specs share them: a site is the
// fixture's `slapd` cluster at one Kubernetes cluster, reached through the
// per-pod NodePorts, which have the same numbers at every site.

const (
	// suStepBudget bounds one step that a SlapdUser change triggers at once
	// (a spec edit, an annotation poke, a status wipe): one reconcile, one
	// write, replication to the read-only pods.
	suStepBudget = 2 * time.Minute
	// suLabel marks every SlapdUser and Secret these specs create, so the
	// cleanup finds them all, at every site.
	suLabel = "e2e.slaptain/slapduser"
	// suPokeAnnotation is the annotation a poke rewrites: any update of a
	// SlapdUser wakes its controller, and an annotation changes no generation.
	suPokeAnnotation = "e2e.slaptain/poke"
)

// suSite is one site of the fixture.
type suSite struct {
	name     string
	k8s      kubernetes.Interface
	crd      client.Client
	nodeIP   string // the runner's address for this site's NodePorts
	configPW string // cn=admin,cn=config at this site
}

// suPod is one pod of the fixture at one site, with its per-pod NodePort.
type suPod struct {
	site, name, addr string
	readOnly         bool
}

func (p suPod) String() string { return p.site + "/" + p.name }

// suLocalSite is the site the suite runs against.
func suLocalSite() suSite {
	return suSite{name: "local", k8s: k8sClient, crd: crdClient, nodeIP: os.Getenv("E2E_NODE_IP"), configPW: rootPW}
}

// suMeshSites reads E2E_SITES: one `name|kubeconfig|node-address` per site,
// in the order of the contexts e2e.sh was given, so the first is the site
// LDAP_ADDR points at. Empty when the variable is unset (a single-site run).
// The shape is E2E_BOOTSTRAP_SITES' (sessionlog_bootstrap_test.go); the CRD
// client is why this is not fixtureSites.
func suMeshSites(ctx context.Context) []suSite {
	return suSitesFrom(ctx, "E2E_SITES")
}

// suSitesFrom reads the sites from env, in E2E_SITES' shape.
func suSitesFrom(ctx context.Context, env string) []suSite {
	var sites []suSite
	for s := range strings.FieldsSeq(os.Getenv(env)) {
		f := strings.Split(s, "|")
		Expect(f).To(HaveLen(3), "%s entry %q is not name|kubeconfig|address", env, s)
		cfg, err := clientcmd.BuildConfigFromFlags("", f[1])
		Expect(err).NotTo(HaveOccurred(), "kubeconfig of %s", f[0])
		k8s, err := kubernetes.NewForConfig(cfg)
		Expect(err).NotTo(HaveOccurred(), "client for %s", f[0])
		scheme := runtime.NewScheme()
		Expect(ldapv1alpha1.AddToScheme(scheme)).To(Succeed())
		crd, err := client.New(cfg, client.Options{Scheme: scheme})
		Expect(err).NotTo(HaveOccurred(), "CRD client for %s", f[0])
		sec, err := k8s.CoreV1().Secrets(namespace).Get(ctx, "slapd-config-password", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "config password at %s", f[0])
		sites = append(sites, suSite{
			name: f[0], k8s: k8s, crd: crd, nodeIP: f[2], configPW: string(sec.Data["root-password"]),
		})
	}
	return sites
}

// suPods lists the fixture's pods at a site, read-write first, by the declared
// replica counts.
func suPods(ctx context.Context, site suSite) []suPod {
	Expect(site.nodeIP).NotTo(BeEmpty(), "no node address for site %s (E2E_NODE_IP)", site.name)
	sts, err := site.k8s.AppsV1().StatefulSets(namespace).Get(ctx, "slapd", metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "StatefulSet slapd at %s", site.name)
	rw := int32(1)
	if sts.Spec.Replicas != nil {
		rw = *sts.Spec.Replicas
	}
	sc := &ldapv1alpha1.SlapdCluster{}
	Expect(site.crd.Get(ctx, nsName(namespace, "slapd"), sc)).To(Succeed(), "SlapdCluster slapd at %s", site.name)
	port := func(env string, ord int32) string {
		base, err := strconv.Atoi(os.Getenv(env))
		Expect(err).NotTo(HaveOccurred(), "%s must be set", env)
		return fmt.Sprintf("%s:%d", site.nodeIP, base+int(ord))
	}
	pods := make([]suPod, 0, rw+sc.Spec.ReadReplicas)
	for i := range rw {
		pods = append(pods, suPod{site: site.name, name: fmt.Sprintf("slapd-%d", i), addr: port("E2E_POD_NODEPORT_BASE", i)})
	}
	for i := range sc.Spec.ReadReplicas {
		pods = append(pods, suPod{site: site.name, name: fmt.Sprintf("slapd-readonly-%d", i),
			addr: port("E2E_RO_POD_NODEPORT_BASE", i), readOnly: true})
	}
	return pods
}

func suReadWrite(pods []suPod) []suPod {
	var out []suPod
	for _, p := range pods {
		if !p.readOnly {
			out = append(out, p)
		}
	}
	return out
}

// ── LDAP, per pod ───────────────────────────────────────────────────────────

// suTryBind dials one pod afresh and binds; the error is the bind's.
func suTryBind(p suPod, dn, pw string) error {
	c, err := dialAs(p.addr, dn, fixtureTLS)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer c.Close()
	c.SetTimeout(10 * time.Second)
	return bindAs(c, dn, pw, fixtureTLS)
}

// suReadEntry reads dn on one pod as the data rootDN; nil when absent.
// ManageDsaIT, as the controller reads: slapd 2.7 then returns the stored
// pwdPolicySubentry rather than the computed one.
func suReadEntry(p suPod, dn string, attrs ...string) (*ldap.Entry, error) {
	c, err := dialBound(p.addr, "cn=admin,"+baseDN, adminPW, fixtureTLS)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	res, err := c.Search(ldap.NewSearchRequest(dn, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		1, 10, false, "(objectClass=*)", attrs, []ldap.Control{ldap.NewControlManageDsaIT(false)}))
	if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(res.Entries) == 0 {
		return nil, nil
	}
	return res.Entries[0], nil
}

// suEach waits until f holds on every pod at once; the failure names every
// pod that still disagrees.
func suEach(ctx context.Context, pods []suPod, budget time.Duration, what string, f func(suPod) error) {
	Eventually(ctx, func() error {
		var errs []error
		for _, p := range pods {
			if err := f(p); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p, err))
			}
		}
		return errors.Join(errs...)
	}).WithTimeout(budget).WithPolling(5*time.Second).Should(Succeed(), what)
}

func suBindsEverywhere(ctx context.Context, pods []suPod, dn, pw string, budget time.Duration) {
	suEach(ctx, pods, budget, fmt.Sprintf("%s must bind with the Secret's password on every pod", dn),
		func(p suPod) error { return suTryBind(p, dn, pw) })
}

// suRefusedEverywhere waits until a bind with pw is refused with
// invalidCredentials (49) on every pod. Anything else — a dial error, a
// timeout — is not a refusal and keeps the wait going.
//
// Called once the new password binds everywhere, so a step budget suffices.
func suRefusedEverywhere(ctx context.Context, pods []suPod, dn, pw string) {
	suEach(ctx, pods, suStepBudget, fmt.Sprintf("%s must refuse the revoked password on every pod", dn),
		func(p suPod) error {
			err := suTryBind(p, dn, pw)
			switch {
			case err == nil:
				return errors.New("still binds")
			case ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials):
				return nil
			default:
				return fmt.Errorf("not a refusal: %w", err)
			}
		})
}

// suEntryEverywhere waits until dn exists on every pod and check accepts it.
func suEntryEverywhere(ctx context.Context, pods []suPod, dn string, budget time.Duration,
	check func(*ldap.Entry) error, attrs ...string) {
	suEach(ctx, pods, budget, fmt.Sprintf("%s must exist, as specified, on every pod", dn), func(p suPod) error {
		e, err := suReadEntry(p, dn, attrs...)
		switch {
		case err != nil:
			return err
		case e == nil:
			return errors.New("absent")
		case check == nil:
			return nil
		default:
			return check(e)
		}
	})
}

func suAbsentEverywhere(ctx context.Context, pods []suPod, dn string, budget time.Duration) {
	suEach(ctx, pods, budget, fmt.Sprintf("%s must be absent on every pod", dn), func(p suPod) error {
		e, err := suReadEntry(p, dn, "1.1")
		switch {
		case err != nil:
			return err
		case e != nil:
			return errors.New("present")
		}
		return nil
	})
}

// suCSNs reads dn's entryCSN on every pod; an absent entry reads as "".
func suCSNs(pods []suPod, dn string) map[string]string {
	out := map[string]string{}
	for _, p := range pods {
		e, err := suReadEntry(p, dn, "entryCSN")
		Expect(err).NotTo(HaveOccurred(), "read entryCSN of %s on %s", dn, p)
		if e != nil {
			out[p.String()] = e.GetAttributeValue("entryCSN")
		} else {
			out[p.String()] = ""
		}
	}
	return out
}

// suValues is an attribute's values, case-folded and sorted, for comparison.
func suValues(e *ldap.Entry, attr string) []string {
	vals := slices.Clone(e.GetEqualFoldAttributeValues(attr))
	for i := range vals {
		vals[i] = strings.ToLower(vals[i])
	}
	sort.Strings(vals)
	return vals
}

func suHasObjectClasses(e *ldap.Entry, want ...string) error {
	have := suValues(e, "objectClass")
	for _, w := range want {
		if !slices.Contains(have, strings.ToLower(w)) {
			return fmt.Errorf("objectClass %v lacks %s", have, w)
		}
	}
	return nil
}

func suAttrIs(e *ldap.Entry, attr string, want ...string) error {
	have := e.GetEqualFoldAttributeValues(attr)
	got, exp := slices.Clone(have), slices.Clone(want)
	sort.Strings(got)
	sort.Strings(exp)
	if !slices.Equal(got, exp) {
		return fmt.Errorf("%s is %q, want %q", attr, have, want)
	}
	return nil
}

// suDeleteSubtree deletes base and everything under it, leaves first.
func suDeleteSubtree(conn *ldap.Conn, base string) {
	res, err := conn.Search(ldap.NewSearchRequest(base, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=*)", []string{"1.1"}, nil))
	if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
		return
	}
	Expect(err).NotTo(HaveOccurred(), "list %s for deletion", base)
	dns := make([]string, 0, len(res.Entries))
	for _, e := range res.Entries {
		dns = append(dns, e.DN)
	}
	sort.Slice(dns, func(i, j int) bool { return strings.Count(dns[i], ",") > strings.Count(dns[j], ",") })
	for _, dn := range dns {
		err := conn.Del(ldap.NewDelRequest(dn, nil))
		if err != nil && !ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
			Expect(err).NotTo(HaveOccurred(), "delete %s", dn)
		}
	}
}

// ── The change journal ──────────────────────────────────────────────────────

// suJournalWrite is one logged write of one DN, from the database's journal
// (cn=accesslog-<db>, ADR-019). Every RW pod logs every write it applies, its
// own and replicated ones alike, under the write's own CSN; the CSN's serverID
// says which pod made it.
type suJournalWrite struct {
	logDN, reqType, csn string
	sid                 int
	password            bool
}

// suJournal reads every successful logged write of dn on one RW pod, keyed by
// the log entry's DN. Its callers diff a snapshot taken before an action
// against one taken after, so no clock is compared with the runner's.
//
// A reading of zero is indistinguishable from a query that cannot match, so
// every spec that asserts "no write" through this also shows it counting a
// write it caused (the positive controls).
func suJournal(p suPod, configPW, dn string) (map[string]suJournalWrite, error) {
	c, err := dialBound(p.addr, configAdminDN, configPW, fixtureTLS)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	res, err := c.Search(ldap.NewSearchRequest(ldapv1alpha1.AccesslogSuffix(dbCRName),
		ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 0, 0, false,
		fmt.Sprintf("(&(objectClass=auditWriteObject)(reqDN=%s))", ldap.EscapeFilter(dn)),
		[]string{"reqType", "reqMod", "reqResult", "entryCSN"}, nil))
	if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
		return map[string]suJournalWrite{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]suJournalWrite{}
	for _, e := range res.Entries {
		if r := e.GetAttributeValue("reqResult"); r != "" && r != "0" {
			continue
		}
		w := suJournalWrite{logDN: e.DN, reqType: e.GetAttributeValue("reqType"), csn: e.GetAttributeValue("entryCSN")}
		for _, m := range e.GetAttributeValues("reqMod") {
			name, val, _ := strings.Cut(m, ":")
			switch {
			case strings.EqualFold(name, "userPassword"):
				w.password = true
			case strings.EqualFold(name, "entryCSN") && len(val) > 2:
				// "entryCSN:= <csn>" on a modify, "entryCSN:+ <csn>" on an add:
				// the CSN of the data entry, which is the write's.
				w.csn = strings.TrimSpace(val[1:])
			}
		}
		w.sid = suCSNSID(w.csn)
		out[e.DN] = w
	}
	return out, nil
}

// suCSNSID is the serverID of a CSN (…Z#count#sid#mod, sid in hex); -1 when
// the CSN does not parse.
func suCSNSID(csn string) int {
	f := strings.Split(csn, "#")
	if len(f) != 4 {
		return -1
	}
	sid, err := strconv.ParseInt(f[2], 16, 32)
	if err != nil {
		return -1
	}
	return int(sid)
}

// suJournalSnapshot reads the journal on one pod, retrying a pod between
// connections.
func suJournalSnapshot(ctx context.Context, p suPod, configPW, dn string) map[string]suJournalWrite {
	var out map[string]suJournalWrite
	Eventually(ctx, func() error {
		var err error
		out, err = suJournal(p, configPW, dn)
		return err
	}).WithTimeout(time.Minute).WithPolling(3*time.Second).Should(Succeed(), "read the journal on %s", p)
	return out
}

// suNewWrites is what after holds that before did not.
func suNewWrites(before, after map[string]suJournalWrite) []suJournalWrite {
	var out []suJournalWrite
	for k, w := range after {
		if _, ok := before[k]; !ok {
			out = append(out, w)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].logDN < out[j].logDN })
	return out
}

// suServerID reads one RW pod's olcServerID.
func suServerID(ctx context.Context, p suPod, configPW string) int {
	var sid int
	Eventually(ctx, func() error {
		c, err := dialBound(p.addr, configAdminDN, configPW, fixtureTLS)
		if err != nil {
			return err
		}
		defer c.Close()
		res, err := c.Search(ldap.NewSearchRequest("cn=config", ldap.ScopeBaseObject, ldap.NeverDerefAliases,
			1, 10, false, "(objectClass=*)", []string{"olcServerID"}, nil))
		if err != nil {
			return err
		}
		vals := res.Entries[0].GetAttributeValues("olcServerID")
		if len(vals) != 1 {
			return fmt.Errorf("olcServerID is %q, want one value", vals)
		}
		sid, err = strconv.Atoi(strings.Fields(vals[0])[0])
		return err
	}).WithTimeout(time.Minute).WithPolling(3*time.Second).Should(Succeed(), "read olcServerID on %s", p)
	return sid
}

// ── Kubernetes objects ──────────────────────────────────────────────────────

// suUser builds a SlapdUser of the fixture's primary database, its password
// under the Secret's key "password", no previousKey (the specs that need one
// set it with suUpdate). An empty secret leaves spec.password unset.
func suUser(name, dn string, attrs map[string][]string, secret string) *ldapv1alpha1.SlapdUser {
	su := &ldapv1alpha1.SlapdUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{suLabel: "true"}},
		Spec: ldapv1alpha1.SlapdUserSpec{
			DatabaseRef:   dbCRName,
			DN:            dn,
			ObjectClasses: []string{"organizationalRole", "simpleSecurityObject"},
			Attributes:    attrs,
		},
	}
	if secret != "" {
		su.Spec.Password = &ldapv1alpha1.SlapdUserPassword{SecretRef: ldapv1alpha1.SlapdUserSecretRef{
			Name: secret, Key: "password",
		}}
	}
	return su
}

func suCreate(ctx context.Context, site suSite, su *ldapv1alpha1.SlapdUser) {
	Expect(site.crd.Create(ctx, su.DeepCopy())).To(Succeed(), "create SlapdUser %s at %s", su.Name, site.name)
}

func suGet(ctx context.Context, site suSite, name string) *ldapv1alpha1.SlapdUser {
	su := &ldapv1alpha1.SlapdUser{}
	Expect(site.crd.Get(ctx, nsName(namespace, name), su)).To(Succeed(), "get SlapdUser %s at %s", name, site.name)
	return su
}

// suUpdate applies mutate to the live SlapdUser, retrying on conflict.
func suUpdate(ctx context.Context, site suSite, name string, mutate func(*ldapv1alpha1.SlapdUser)) {
	Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		su := &ldapv1alpha1.SlapdUser{}
		if err := site.crd.Get(ctx, nsName(namespace, name), su); err != nil {
			return err
		}
		mutate(su)
		return site.crd.Update(ctx, su)
	})).To(Succeed(), "update SlapdUser %s at %s", name, site.name)
}

// suPoke rewrites an annotation. The controller has no Secret watch
// (ADR-044), so a spec that changes a Secret and must not wait for the
// five-minute resync pokes the SlapdUser instead.
func suPoke(ctx context.Context, site suSite, name string) error {
	su := &ldapv1alpha1.SlapdUser{}
	if err := site.crd.Get(ctx, nsName(namespace, name), su); err != nil {
		return err
	}
	patch := client.MergeFrom(su.DeepCopy())
	if su.Annotations == nil {
		su.Annotations = map[string]string{}
	}
	su.Annotations[suPokeAnnotation] = strconv.FormatInt(time.Now().UnixNano(), 10)
	return site.crd.Patch(ctx, su, patch)
}

// suWipeStatus empties the status. The conditions coming back is the
// witness that a reconcile ran afterwards — an annotation poke leaves none.
func suWipeStatus(ctx context.Context, site suSite, name string) {
	Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		su := &ldapv1alpha1.SlapdUser{}
		if err := site.crd.Get(ctx, nsName(namespace, name), su); err != nil {
			return err
		}
		su.Status = ldapv1alpha1.SlapdUserStatus{}
		return site.crd.Status().Update(ctx, su)
	})).To(Succeed(), "wipe the status of SlapdUser %s at %s", name, site.name)
}

// suCondition is the condition's current state, for failure messages.
func suCondition(su *ldapv1alpha1.SlapdUser, condType string) *metav1.Condition {
	return meta.FindStatusCondition(su.Status.Conditions, condType)
}

func suDescribeConditions(su *ldapv1alpha1.SlapdUser) string {
	parts := make([]string, 0, len(su.Status.Conditions))
	for _, c := range su.Status.Conditions {
		parts = append(parts, fmt.Sprintf("%s=%s/%s (gen %d): %s",
			c.Type, c.Status, c.Reason, c.ObservedGeneration, c.Message))
	}
	if len(parts) == 0 {
		return "no conditions"
	}
	return strings.Join(parts, "; ")
}

// suCheckCondition is nil when condType has status and one of reasons, for
// the SlapdUser's current generation.
func suCheckCondition(su *ldapv1alpha1.SlapdUser, condType string, status metav1.ConditionStatus, reasons ...string) error {
	c := suCondition(su, condType)
	switch {
	case c == nil:
		return fmt.Errorf("%s: no %s condition (%s)", su.Name, condType, suDescribeConditions(su))
	case c.ObservedGeneration != su.Generation:
		return fmt.Errorf("%s: %s is for generation %d, spec is at %d", su.Name, condType, c.ObservedGeneration, su.Generation)
	case c.Status != status || (len(reasons) > 0 && !slices.Contains(reasons, c.Reason)):
		return fmt.Errorf("%s: %s is %s/%s, want %s/%v: %s", su.Name, condType, c.Status, c.Reason, status, reasons, c.Message)
	}
	return nil
}

// suExpectCondition waits for condType to reach status with one of reasons.
func suExpectCondition(ctx context.Context, site suSite, name, condType string,
	status metav1.ConditionStatus, budget time.Duration, reasons ...string) *metav1.Condition {
	var got *metav1.Condition
	Eventually(ctx, func() error {
		su := &ldapv1alpha1.SlapdUser{}
		if err := site.crd.Get(ctx, nsName(namespace, name), su); err != nil {
			return err
		}
		if err := suCheckCondition(su, condType, status, reasons...); err != nil {
			return fmt.Errorf("at %s: %w", site.name, err)
		}
		got = suCondition(su, condType)
		return nil
	}).WithTimeout(budget).WithPolling(3*time.Second).Should(Succeed(),
		"SlapdUser %s at %s: %s must become %s %v", name, site.name, condType, status, reasons)
	return got
}

// suPutSecret creates or replaces a labelled Secret.
func suPutSecret(ctx context.Context, site suSite, name string, data map[string]string) error {
	want := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{suLabel: "true"}},
		StringData: data,
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur, err := site.k8s.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = site.k8s.CoreV1().Secrets(namespace).Create(ctx, want, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		cur.Data = map[string][]byte{}
		for k, v := range data {
			cur.Data[k] = []byte(v)
		}
		_, err = site.k8s.CoreV1().Secrets(namespace).Update(ctx, cur, metav1.UpdateOptions{})
		return err
	})
}

func suMustPutSecret(ctx context.Context, site suSite, name string, data map[string]string) {
	Expect(suPutSecret(ctx, site, name, data)).To(Succeed(), "put Secret %s at %s", name, site.name)
}

func suDeleteSecret(ctx context.Context, site suSite, name string) {
	err := site.k8s.CoreV1().Secrets(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if !apierrors.IsNotFound(err) {
		Expect(err).NotTo(HaveOccurred(), "delete Secret %s at %s", name, site.name)
	}
}

func suDeleteUser(ctx context.Context, site suSite, name string) {
	err := site.crd.Delete(ctx, &ldapv1alpha1.SlapdUser{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
	if !apierrors.IsNotFound(err) {
		Expect(err).NotTo(HaveOccurred(), "delete SlapdUser %s at %s", name, site.name)
	}
}

// suCleanup removes what the specs made: the labelled SlapdUsers first, at
// every site, so no controller re-creates an entry; then the labelled
// Secrets; then the test subtree, written through LDAP_ADDR and awaited on
// every pod of every site.
func suCleanup(ctx context.Context, sites []suSite, pods []suPod, ou string) {
	for _, site := range sites {
		Expect(site.crd.DeleteAllOf(ctx, &ldapv1alpha1.SlapdUser{},
			client.InNamespace(namespace), client.MatchingLabels{suLabel: "true"})).To(Succeed(),
			"delete the SlapdUsers at %s", site.name)
		Expect(site.k8s.CoreV1().Secrets(namespace).DeleteCollection(ctx, metav1.DeleteOptions{},
			metav1.ListOptions{LabelSelector: suLabel + "=true"})).To(Succeed(),
			"delete the Secrets at %s", site.name)
		Eventually(ctx, func() int {
			var l ldapv1alpha1.SlapdUserList
			_ = site.crd.List(ctx, &l, client.InNamespace(namespace), client.MatchingLabels{suLabel: "true"})
			return len(l.Items)
		}).WithTimeout(time.Minute).Should(BeZero(), "SlapdUsers left at %s", site.name)
	}
	refreshLDAPConn()
	suDeleteSubtree(ldapConn, ou)
	suAbsentEverywhere(ctx, pods, ou, crossSiteRecoveryBudget)
}

// suAddOU adds an organizationalUnit through LDAP_ADDR.
func suAddOU(dn string) {
	rdn, _, _ := strings.Cut(dn, ",")
	_, val, _ := strings.Cut(rdn, "=")
	req := ldap.NewAddRequest(dn, nil)
	req.Attribute("objectClass", []string{"organizationalUnit"})
	req.Attribute("ou", []string{val})
	Expect(ldapConn.Add(req)).To(Succeed(), "add %s", dn)
}

// suCountInLog counts lines containing needle in one pod's slapd log since
// a time; streamed, as countInContainerLog, at any site.
func suCountInLog(ctx context.Context, k8s kubernetes.Interface, pod string, since time.Time,
	needle string) (int, error) {
	st := metav1.NewTime(since)
	stream, err := k8s.CoreV1().Pods(namespace).GetLogs(pod, &corev1.PodLogOptions{Container: "slapd", SinceTime: &st}).Stream(ctx)
	if err != nil {
		return 0, err
	}
	defer stream.Close() //nolint:errcheck // read-only stream
	r := bufio.NewReader(stream)
	n := 0
	for {
		line, err := r.ReadString('\n')
		if strings.Contains(line, needle) {
			n++
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

// suPassword is a fresh password, unique per call.
func suPassword(tag string) string {
	return fmt.Sprintf("e2e-%s-%d", tag, time.Now().UnixNano())
}

// suReport records a reading as a spec report entry and in the spec output.
func suReport(name string, lines []string) {
	text := strings.Join(lines, "\n")
	AddReportEntry(name, text)
	fmt.Fprintf(GinkgoWriter, "%s:\n%s\n", name, text)
}
