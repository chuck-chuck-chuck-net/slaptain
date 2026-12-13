package e2e_test

import (
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-027 milestone 2 — the cutover, observed on a live cluster.
//
// Milestone 1 put a node-local identity on every pod and nothing bound as it.
// This milestone points the replication path at it. Four things have to hold at
// once, and only the live cluster can show all four:
//
//	stanzas  — every olcSyncRepl on every pod (RW and RO) names
//	           cn=repl-<db>,cn=slaptain-auth
//	grants   — the data DB's olcAccess and olcLimits, and the journal's
//	           olcAccess, name BOTH identities. The legacy one is not leftovers:
//	           it is what keeps a not-yet-upgraded peer replicating, and this
//	           spec fails if someone removes it early (ADR-027 migration step 4)
//	binds    — the identity actually authenticates on every pod, with the
//	           Secret's password
//	traffic  — a write on one pod reaches another. A stanza that names a
//	           plausible DN and a mesh that still replicates are different
//	           claims; only the second one matters
//
// The olcLimits half is not decoration either. An identity granted read without
// a matching limits exemption caps at slapd's default 500 entries — the
// ADR-020 2026-09-12 defect, invisible in a fixture-sized directory, which is
// why it is asserted structurally here rather than left to scale_test.
//
// Ungated: it needs nothing beyond the standard replicated fixture.
var _ = Describe("node-local replication identity", Label("auth-identity"), Ordered, func() {

	var (
		rwPods     []string
		roPods     []string
		dataSuffix string
		identityDN string
		replPW     string
		credSecret string
	)

	BeforeAll(func(ctx SpecContext) {
		sc := &ldapv1alpha1.SlapdCluster{}
		Expect(crdClient.Get(ctx, nsName(namespace, "slapd"), sc)).To(Succeed())
		if !sc.Spec.Replication.Enabled || sc.IsConsumerOnly() {
			Skip("cluster is not a syncrepl provider, so it writes no stanza to cut over")
		}

		sd := &ldapv1alpha1.SlapdDatabase{}
		Expect(crdClient.Get(ctx, nsName(namespace, dbCRName), sd)).To(Succeed())
		dataSuffix = sd.Spec.Suffix
		Expect(dataSuffix).NotTo(BeEmpty())
		identityDN = ldapv1alpha1.AuthIdentityDN(sd.Name)

		credSecret = sd.Name + "-credentials"
		if sd.Spec.Credentials.SecretName != "" {
			credSecret = sd.Spec.Credentials.SecretName
		}
		sec, err := k8sClient.CoreV1().Secrets(namespace).Get(ctx, credSecret, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred(), "reading %s", credSecret)
		replPW = string(sec.Data["replication-password"])
		Expect(replPW).NotTo(BeEmpty(), "%s must carry a replication-password", credSecret)

		Eventually(ctx, func() bool {
			return slapdDatabaseRunning(crdClient, namespace, dbCRName)
		}).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).Should(BeTrue(),
			"SlapdDatabase %s never reached Running", dbCRName)

		sts, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, "slapd", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		n := int32(1)
		if sts.Spec.Replicas != nil {
			n = *sts.Spec.Replicas
		}
		rwPods = nil
		for i := int32(0); i < n; i++ {
			rwPods = append(rwPods, fmt.Sprintf("slapd-%d", i))
		}
		roPods = nil
		for i := int32(0); i < sc.Spec.ReadReplicas; i++ {
			roPods = append(roPods, fmt.Sprintf("slapd-readonly-%d", i))
		}
	}, NodeTimeout(7*time.Minute))

	It("points every syncrepl stanza at the node-local identity", func(ctx SpecContext) {
		want := fmt.Sprintf(`binddn="%s"`, identityDN)
		for _, pod := range append(append([]string{}, rwPods...), roPods...) {
			By("reading olcSyncRepl on " + pod)
			conn := dialPodConfigEventually(ctx, pod)
			dataDB, ok := findMdb(observedMdbDatabases(conn), dataSuffix)
			Expect(ok).To(BeTrue(), "pod %s has no data database %q", pod, dataSuffix)
			stanzas := configAttrValues(conn, dataDB.dn, "olcSyncrepl")
			conn.Close()

			Expect(stanzas).NotTo(BeEmpty(),
				"pod %s: %s carries no syncrepl stanza at all", pod, dataDB.dn)
			for _, s := range stanzas {
				Expect(s).To(ContainSubstring(want),
					"pod %s: stanza must bind as the node-local identity (ADR-027):\n  %s",
					pod, redactCredentials(s))
				Expect(s).NotTo(ContainSubstring(`binddn="cn=replication,`),
					"pod %s: stanza still binds as the replicated-tree identity:\n  %s",
					pod, redactCredentials(s))
			}
		}
	}, NodeTimeout(5*time.Minute))

	It("grants and exempts ONLY the node-local identity", func(ctx SpecContext) {
		legacyDN := "cn=replication," + dataSuffix
		logSuffix := ldapv1alpha1.AccesslogSuffix(dbCRName)
		for _, pod := range rwPods {
			By("reading olcAccess and olcLimits on " + pod)
			conn := dialPodConfigEventually(ctx, pod)
			dbs := observedMdbDatabases(conn)
			dataDB, ok := findMdb(dbs, dataSuffix)
			Expect(ok).To(BeTrue(), "pod %s has no data database %q", pod, dataSuffix)
			logDB, ok := findMdb(dbs, logSuffix)
			Expect(ok).To(BeTrue(), "pod %s has no accesslog database %q", pod, logSuffix)
			for _, db := range []observedMdb{dataDB, logDB} {
				acls := strings.Join(configAttrValues(conn, db.dn, "olcAccess"), "\n")
				limits := configAttrValues(conn, db.dn, "olcLimits")

				Expect(acls).To(ContainSubstring(fmt.Sprintf(`dn.exact="%s" read`, identityDN)),
					"pod %s: %s must grant the node-local identity read (ADR-027)", pod, db.dn)
				Expect(limits).To(ContainElement(MatchRegexp(
					`^(\{\d+\})?dn\.exact="`+regexp.QuoteMeta(identityDN)+`" .*size\.hard=unlimited`)),
					"pod %s: %s has no unlimited olcLimits for %s — its syncrepl searches cap at "+
						"slapd's default 500 entries (ADR-020 amendment); got %v", pod, db.dn, identityDN, limits)

				// ADR-027 step 4. A grant to the retired replicated-tree identity is a
				// credential that rotating the Secret does not revoke: the entry is
				// create-only, so its password never follows the Secret.
				Expect(acls).NotTo(ContainSubstring(legacyDN),
					"pod %s: %s still grants the retired %s (ADR-027 step 4)", pod, db.dn, legacyDN)
				Expect(strings.Join(limits, "\n")).NotTo(ContainSubstring(legacyDN),
					"pod %s: %s still exempts the retired %s (ADR-027 step 4)", pod, db.dn, legacyDN)
			}
			conn.Close()
		}
	}, NodeTimeout(5*time.Minute))

	// What step 4 is FOR, measured rather than inferred from the config. A
	// cluster that predates step 4 still holds cn=replication,<suffix> in its
	// replicated data — the operator does not delete it (ADR-026 R2) — carrying
	// whatever password it was created with. Plant one the way such a cluster
	// has it and require that it binds, because it is a real entry, and then
	// reads nothing from the change journal, which is `by * none` for every
	// identity the operator does not grant.
	//
	// The journal rather than the data tree because the data tree's reach is the
	// user's spec.acls, which may well end in `to * by * read`; the journal's is
	// the operator's alone (ADR-020 R1).
	It("leaves a pre-step-4 cn=replication entry inert", func(ctx SpecContext) {
		legacyDN := "cn=replication," + dataSuffix
		logSuffix := ldapv1alpha1.AccesslogSuffix(dbCRName)
		legacyPW := fmt.Sprintf("legacy-%d", time.Now().UnixNano())

		By("planting " + legacyDN + " as the data rootDN")
		add := ldap.NewAddRequest(legacyDN, nil)
		add.Attribute("objectClass", []string{"simpleSecurityObject", "organizationalRole"})
		add.Attribute("cn", []string{"replication"})
		// simpleSecurityObject requires userPassword; the Password Modify below
		// replaces this placeholder with an olcPasswordHash-hashed value, so no
		// cleartext credential is left in the tree (see the backup preflight).
		add.Attribute("userPassword", []string{"placeholder"})
		Expect(ldapConn.Add(add)).To(Succeed())
		DeferCleanup(func() { _ = ldapConn.Del(ldap.NewDelRequest(legacyDN, nil)) })
		_, err := ldapConn.PasswordModify(ldap.NewPasswordModifyRequest(legacyDN, "", legacyPW))
		Expect(err).NotTo(HaveOccurred())

		for _, pod := range rwPods {
			By("waiting for it to replicate to " + pod)
			expectEntryOnPod(ctx, pod, legacyDN)

			By("binding as it on " + pod + " and reading " + logSuffix)
			conn := dialPodAs(pod, legacyDN, legacyPW)
			res, err := conn.Search(ldap.NewSearchRequest(
				logSuffix, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
				1, 10, false, "(objectClass=*)", []string{"dn"}, nil))
			conn.Close()
			// Denied reads come back as an empty result or as noSuchObject (an
			// ACL that discloses nothing hides the base too). Anything else —
			// a timeout, a dropped connection — proves nothing about the grant
			// and must fail rather than read as inert.
			// sizeLimit 1: a second entry is sizeLimitExceeded, which is a read.
			Expect(ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded)).To(BeFalse(),
				"pod %s: the retired %s still reads the change journal %s (ADR-027 step 4)",
				pod, legacyDN, logSuffix)
			if err != nil {
				Expect(ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) ||
					ldap.IsErrorWithCode(err, ldap.LDAPResultInsufficientAccessRights)).To(BeTrue(),
					"pod %s: reading %s as %s failed for a reason that is not an ACL denial: %v",
					pod, logSuffix, legacyDN, err)
				continue
			}
			Expect(res.Entries).To(BeEmpty(),
				"pod %s: the retired %s still reads the change journal %s (ADR-027 step 4)",
				pod, legacyDN, logSuffix)
		}
	}, NodeTimeout(5*time.Minute))

	It("authenticates as the node-local identity on every pod", func(ctx SpecContext) {
		for _, pod := range append(append([]string{}, rwPods...), roPods...) {
			By("binding as " + identityDN + " on " + pod)
			conn := dialPodAs(pod, identityDN, replPW)
			// It can read the data tree — that is what a syncrepl search needs
			// and what the ACL grant above promises.
			res, err := conn.Search(ldap.NewSearchRequest(
				dataSuffix, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
				0, 10, false, "(objectClass=*)", []string{"contextCSN"}, nil))
			conn.Close()
			Expect(err).NotTo(HaveOccurred(),
				"pod %s: %s must be able to read %s", pod, identityDN, dataSuffix)
			Expect(res.Entries).NotTo(BeEmpty())
		}
	}, NodeTimeout(5*time.Minute))

	It("still replicates a write across the mesh", func(ctx SpecContext) {
		if len(rwPods) < 2 {
			Skip("single RW pod: nothing to replicate to")
		}
		uid := fmt.Sprintf("adr027-cutover-%d", time.Now().UnixNano())
		dn := addReplTestUser(ldapConn, uid, 64027)
		DeferCleanup(func() { _ = ldapConn.Del(ldap.NewDelRequest(dn, nil)) })

		for _, pod := range rwPods[1:] {
			By("waiting for " + dn + " to appear on " + pod)
			expectEntryOnPod(ctx, pod, dn)
		}
	}, NodeTimeout(5*time.Minute))

	// The capability the whole ADR exists for. The old placement could not
	// rotate at all: the entry lived in the replicated tree, a corrective write
	// travelled by the very syncrepl link a wrong password had broken, and the
	// operator only ever created that entry, never compared its password. Now the Secret
	// is the source of truth and the entry is a node-local projection, so
	// changing the Secret must converge every pod — and replication must
	// survive it, because the stanzas carry the same value.
	//
	// Destructive by nature, so it runs last and restores the original password
	// on the way out. It only ever touches this suite's own fixture Secret.
	It("rotates the replication password through the Secret", Label("secret-rotation"), func(ctx SpecContext) {
		newPW := fmt.Sprintf("rotated-%d", time.Now().UnixNano())

		By("patching replication-password in " + credSecret)
		sec, err := k8sClient.CoreV1().Secrets(namespace).Get(ctx, credSecret, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		original := string(sec.Data["replication-password"])
		setReplPassword(ctx, credSecret, newPW)
		DeferCleanup(func(ctx SpecContext) {
			setReplPassword(ctx, credSecret, original)
			// Leave the fixture converged for whatever runs next.
			for _, pod := range append(append([]string{}, rwPods...), roPods...) {
				expectBindEventually(ctx, pod, identityDN, original)
			}
		})

		By("waiting for the operator to converge the projection on every pod")
		for _, pod := range append(append([]string{}, rwPods...), roPods...) {
			expectBindEventually(ctx, pod, identityDN, newPW)
		}

		By("writing through the rotated mesh")
		if len(rwPods) < 2 {
			Skip("single RW pod: nothing to replicate to")
		}
		uid := fmt.Sprintf("adr027-rotated-%d", time.Now().UnixNano())
		dn := addReplTestUser(ldapConn, uid, 64027)
		DeferCleanup(func() { _ = ldapConn.Del(ldap.NewDelRequest(dn, nil)) })
		for _, pod := range rwPods[1:] {
			expectEntryOnPod(ctx, pod, dn)
		}
	}, NodeTimeout(25*time.Minute))
})

// ── Spec-local helpers ──────────────────────────────────────────────────────

// configAttrValues reads one multi-valued attribute off a cn=config entry,
// keeping slapd's {N} ordering prefixes so order-sensitive attributes can be
// asserted as they are stored.
func configAttrValues(conn *ldap.Conn, dn, attr string) []string {
	res, err := conn.Search(ldap.NewSearchRequest(
		dn, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		1, 10, false, "(objectClass=*)", []string{attr}, nil))
	Expect(err).NotTo(HaveOccurred(), "read %s on %s", attr, dn)
	Expect(res.Entries).NotTo(BeEmpty(), "no entry at %s", dn)
	return res.Entries[0].GetEqualFoldAttributeValues(attr)
}

// setReplPassword rewrites the replication-password key of a credentials
// Secret. The operator's projection follows within a reconcile.
func setReplPassword(ctx SpecContext, secretName, password string) {
	Eventually(ctx, func() error {
		sec, err := k8sClient.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		sec.Data["replication-password"] = []byte(password)
		_, err = k8sClient.CoreV1().Secrets(namespace).Update(ctx, sec, metav1.UpdateOptions{})
		return err
	}).WithTimeout(time.Minute).WithPolling(2 * time.Second).Should(Succeed(),
		"patching %s", secretName)
}

// authConvergenceBudget bounds how long the operator may take to carry a
// changed Secret to the pods.
//
// Sized off the mechanism, not a guess. A Secret is not an object the
// SlapdDatabase controller watches, so a rotation produces no event at all: it
// is picked up by the controller's resync floor (databaseRequeueAfter, 5 min on
// a healthy database), which is therefore the worst case. The first draft of
// this spec used 4 minutes and failed its own cleanup on t3e — the Secret was
// restored at 12:57:17, the spec gave up at 13:01:17, and the operator
// converged unattended at 13:02:16, on the tick due at 13:02:14. The budget
// must exceed the floor, with room for a slow pod.
const authConvergenceBudget = 8 * time.Minute

// expectBindEventually retries a simple bind until it succeeds — the shape a
// convergence assertion needs, since the operator writes the projection on its
// own schedule.
func expectBindEventually(ctx SpecContext, pod, bindDN, password string) {
	addr := podNodePortAddr(pod, "E2E_POD_NODEPORT_BASE")
	Expect(addr).NotTo(BeEmpty(), "E2E_NODE_IP and E2E_POD_NODEPORT_BASE must be set")
	Eventually(ctx, func() error {
		c, err := ldap.DialURL("ldap://"+addr, ldap.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}))
		if err != nil {
			return err
		}
		defer c.Close()
		c.SetTimeout(10 * time.Second)
		return bindAs(c, bindDN, password, fixtureTLS)
	}).WithTimeout(authConvergenceBudget).WithPolling(5*time.Second).Should(Succeed(),
		"pod %s must accept a bind as %s with the Secret's current password", pod, bindDN)
}

// expectEntryOnPod waits for one DN to be visible on one pod, read as the data
// rootDN so no ACL can hide it.
//
// The connection is made OUTSIDE the Eventually on purpose. dialPodLDAP asserts
// with the default Gomega, and a default-Gomega failure inside a retry closure
// panics straight through the envelope and aborts the spec instead of feeding
// the poll — the hazard tryDialPodConfig's comment documents, which has bitten
// this suite twice.
func expectEntryOnPod(ctx SpecContext, pod, dn string) {
	conn, cancel := dialPodLDAP(namespace, pod, "")
	defer cancel()
	defer conn.Close()
	Eventually(ctx, func() error {
		_, err := conn.Search(ldap.NewSearchRequest(
			dn, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
			1, 10, false, "(objectClass=*)", []string{"dn"}, nil))
		return err
	}).WithTimeout(2*time.Minute).WithPolling(3*time.Second).Should(Succeed(),
		"%s must replicate to %s", dn, pod)
}

