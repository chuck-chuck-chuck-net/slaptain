package e2e_test

import (
	"context"
	"fmt"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Fixed test credentials — plain text is fine for e2e.
const testUserPassword = "e2etestpass"

var _ = Describe("LDAP directory", func() {

	// ── Base structure ────────────────────────────────────────────────────────

	Describe("base structure", func() {
		It("has the base DN", func() {
			Expect(ldapExists(ldapConn, baseDN)).To(BeTrue())
		})

		It("has all OUs created by bootstrap", func() {
			for _, ou := range []string{"People", "Mail", readpwOU} {
				dn := fmt.Sprintf("ou=%s,%s", ou, baseDN)
				Expect(ldapExists(ldapConn, dn)).To(BeTrue(), "OU %s is missing", dn)
			}
		})

		// ADR-025: a multi-site seed race can demote ONE pod's suffix entry to a
		// hidden GLUE entry — an ordinary base search returns nothing on exactly
		// that pod while every peer looks healthy, the pod is silently broken for
		// clients, and any backup taken from it is unrestorable. The
		// Service-routed "has the base DN" spec above only catches this when the
		// Service happens to route there; this spec asks every pod directly.
		It("shows the base DN on every pod (hidden glue suffix — ADR-025)", func(ctx SpecContext) {
			if podNodePortAddr("slapd-0", "E2E_POD_NODEPORT_BASE") == "" {
				Skip("per-pod NodePorts not configured (E2E_NODE_IP/E2E_POD_NODEPORT_BASE)")
			}

			pods := map[string]func(ns, pod, port string) (*ldap.Conn, context.CancelFunc){}
			sts, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, "slapd", metav1.GetOptions{})
			Expect(err).NotTo(HaveOccurred())
			replicas := int32(1)
			if sts.Spec.Replicas != nil {
				replicas = *sts.Spec.Replicas
			}
			for i := int32(0); i < replicas; i++ {
				pods[fmt.Sprintf("slapd-%d", i)] = dialPodLDAP
			}
			// RO pods too: a consumer that initial-syncs from a glued provider
			// replicates the glue (measured live 2026-09-13).
			if roSts, err := k8sClient.AppsV1().StatefulSets(namespace).
				Get(ctx, "slapd-readonly", metav1.GetOptions{}); err == nil &&
				podNodePortAddr("slapd-readonly-0", "E2E_RO_POD_NODEPORT_BASE") != "" {
				ro := int32(0)
				if roSts.Spec.Replicas != nil {
					ro = *roSts.Spec.Replicas
				}
				for i := int32(0); i < ro; i++ {
					pods[fmt.Sprintf("slapd-readonly-%d", i)] = dialReadOnlyPodLDAP
				}
			}

			for pod, dial := range pods {
				conn, done := dial(namespace, pod, "")
				visible := ldapExists(conn, baseDN)
				conn.Close()
				done()
				Expect(visible).To(BeTrue(),
					"base DN %s is not visible to an ordinary base search on %s — "+
						"likely a hidden glue suffix entry (verify with ldapsearch -M; ADR-025)",
					baseDN, pod)
			}
		})
	})

	// ── User management ───────────────────────────────────────────────────────

	Describe("user management", Ordered, func() {
		BeforeAll(func() {
			addUser("alice", "Alice", "Smith", 10001, 10000, testUserPassword)
			addUser("bob", "Bob", "Jones", 10002, 10000, "")
		})

		It("finds a user by uid filter", func() {
			entries := ldapSearch(ldapConn, baseDN, "(uid=alice)", "uid", "cn", "uidNumber", "homeDirectory")
			Expect(entries).To(HaveLen(1))
			e := entries[0]
			Expect(e.GetAttributeValue("uid")).To(Equal("alice"))
			Expect(e.GetAttributeValue("cn")).To(Equal("Alice Smith"))
			Expect(e.GetAttributeValue("uidNumber")).To(Equal("10001"))
			Expect(e.GetAttributeValue("homeDirectory")).To(Equal("/home/alice"))
		})

		It("returns all posixAccount users under ou=People", func() {
			entries := ldapSearch(ldapConn,
				fmt.Sprintf("ou=People,%s", baseDN),
				"(objectClass=posixAccount)",
				"uid",
			)
			uids := make([]string, 0, len(entries))
			for _, e := range entries {
				uids = append(uids, e.GetAttributeValue("uid"))
			}
			Expect(uids).To(ContainElements("alice", "bob"))
		})

		It("returns users matching a gidNumber filter", func() {
			entries := ldapSearch(ldapConn,
				fmt.Sprintf("ou=People,%s", baseDN),
				"(gidNumber=10000)",
				"uid",
			)
			uids := make([]string, 0, len(entries))
			for _, e := range entries {
				uids = append(uids, e.GetAttributeValue("uid"))
			}
			Expect(uids).To(ContainElements("alice", "bob"))
		})

		It("returns combined results with an OR filter", func() {
			entries := ldapSearch(ldapConn, baseDN,
				"(|(uid=alice)(uid=bob))",
				"uid",
			)
			Expect(entries).To(HaveLen(2))
		})

		It("allows a user to bind with the correct password", func(ctx SpecContext) {
			// Fresh ldap.Dial LB-routes to whichever pod kube-proxy picks,
			// which may differ from the pod ldapConn wrote alice to. Allow
			// replication a moment to converge. Same race the readpw_test
			// userPassword tests already account for.
			aliceDN := fmt.Sprintf("uid=alice,ou=People,%s", baseDN)
			Eventually(ctx, func(g Gomega) {
				conn, err := ldap.Dial("tcp", localLDAPAddr)
				g.Expect(err).NotTo(HaveOccurred())
				defer conn.Close()
				g.Expect(conn.Bind(aliceDN, testUserPassword)).To(Succeed(),
					"bind as alice with correct password should succeed")
			}).WithTimeout(30 * time.Second).WithPolling(2 * time.Second).Should(Succeed())
		})

		It("rejects a bind with the wrong password", func() {
			conn, err := ldap.Dial("tcp", localLDAPAddr)
			Expect(err).NotTo(HaveOccurred())
			defer conn.Close()

			aliceDN := fmt.Sprintf("uid=alice,ou=People,%s", baseDN)
			err = conn.Bind(aliceDN, "wrongpassword")
			Expect(err).To(HaveOccurred(), "bind with wrong password should fail")
			Expect(ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials)).To(BeTrue())
		})
	})

	// ── Group management ──────────────────────────────────────────────────────

	Describe("group management", Ordered, func() {
		BeforeAll(func() {
			addGroupsOU()
			addGroup("linuxusers", 10000, []string{"alice", "bob"})
			addGroup("admins", 10001, []string{"alice"})
		})

		It("finds a group by cn filter", func() {
			entries := ldapSearch(ldapConn,
				fmt.Sprintf("ou=Groups,%s", baseDN),
				"(cn=linuxusers)",
				"cn", "gidNumber", "memberUid",
			)
			Expect(entries).To(HaveLen(1))
			e := entries[0]
			Expect(e.GetAttributeValue("gidNumber")).To(Equal("10000"))
			Expect(e.GetAttributeValues("memberUid")).To(ConsistOf("alice", "bob"))
		})

		It("finds groups a user belongs to", func() {
			entries := ldapSearch(ldapConn,
				fmt.Sprintf("ou=Groups,%s", baseDN),
				"(memberUid=alice)",
				"cn",
			)
			groupNames := make([]string, 0, len(entries))
			for _, e := range entries {
				groupNames = append(groupNames, e.GetAttributeValue("cn"))
			}
			Expect(groupNames).To(ContainElements("linuxusers", "admins"))
		})

		It("lists all groups", func() {
			entries := ldapSearch(ldapConn,
				fmt.Sprintf("ou=Groups,%s", baseDN),
				"(objectClass=posixGroup)",
				"cn",
			)
			Expect(len(entries)).To(BeNumerically(">=", 2))
		})
	})

	// ── ACL enforcement ───────────────────────────────────────────────────────

	Describe("ACL enforcement", Label("acl-enforcement"), Ordered, func() {
		// The user these specs read. Added here rather than relied on from
		// "user management" or readpw's setup: the suite runs in random order,
		// so either may run after this container. ldapAdd ignores an existing
		// entry, and the attributes match those containers' alice.
		BeforeAll(func() {
			addUser("alice", "Alice", "Smith", 10001, 10000, testUserPassword)
		})

		// A fresh dial routes to whichever pod kube-proxy picks, which may not
		// yet hold the alice ldapConn just wrote, so each search waits for her.
		It("allows anonymous read of non-sensitive attributes", func(ctx SpecContext) {
			Eventually(ctx, func(g Gomega) {
				conn, err := ldap.Dial("tcp", localLDAPAddr)
				g.Expect(err).NotTo(HaveOccurred())
				defer conn.Close()

				// no Bind call = anonymous
				req := ldap.NewSearchRequest(baseDN,
					ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
					0, 0, false, "(uid=alice)", []string{"uid", "cn", "homeDirectory"}, nil)
				result, err := conn.Search(req)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(result.Entries).To(HaveLen(1))
				g.Expect(result.Entries[0].GetAttributeValue("uid")).To(Equal("alice"))
			}).WithTimeout(30 * time.Second).WithPolling(2 * time.Second).Should(Succeed())
		})

		It("hides userPassword from anonymous searches", func(ctx SpecContext) {
			Eventually(ctx, func(g Gomega) {
				conn, err := ldap.Dial("tcp", localLDAPAddr)
				g.Expect(err).NotTo(HaveOccurred())
				defer conn.Close()

				req := ldap.NewSearchRequest(baseDN,
					ldap.ScopeWholeSubtree, ldap.NeverDerefAliases,
					0, 0, false, "(uid=alice)", []string{"userPassword"}, nil)
				result, err := conn.Search(req)
				g.Expect(err).NotTo(HaveOccurred())
				// alice has a userPassword, so an empty result would prove nothing.
				g.Expect(result.Entries).To(HaveLen(1))
				// ACL: userPassword by anonymous auth by * none — not readable in search
				g.Expect(result.Entries[0].GetAttributeValue("userPassword")).To(BeEmpty(),
					"userPassword must not be returned to anonymous")
			}).WithTimeout(30 * time.Second).WithPolling(2 * time.Second).Should(Succeed())
		})

		It("allows readpw users to authenticate", func(ctx SpecContext) {
			// Bind checks (auth) are always permitted for anonymous per ACL rule {1}.
			// We verify by attempting an anonymous auth-style bind — i.e. any user
			// can be authenticated against their stored password via Bind.
			//
			// Same Eventually pattern as the user-management bind test: fresh
			// dial LB-routes to a pod that may not yet have alice's userPassword.
			aliceDN := fmt.Sprintf("uid=alice,ou=People,%s", baseDN)
			Eventually(ctx, func(g Gomega) {
				conn, err := ldap.Dial("tcp", localLDAPAddr)
				g.Expect(err).NotTo(HaveOccurred())
				defer conn.Close()
				g.Expect(conn.Bind(aliceDN, testUserPassword)).To(Succeed())
			}).WithTimeout(30 * time.Second).WithPolling(2 * time.Second).Should(Succeed())
		})
	})
})

// ── Entry creation helpers ────────────────────────────────────────────────────

func addUser(uid, givenName, sn string, uidNum, gidNum int, password string) {
	dn := fmt.Sprintf("uid=%s,ou=People,%s", uid, baseDN)
	req := ldap.NewAddRequest(dn, nil)
	req.Attribute("objectClass", []string{"posixAccount", "shadowAccount", "inetOrgPerson"})
	req.Attribute("cn", []string{givenName + " " + sn})
	req.Attribute("givenName", []string{givenName})
	req.Attribute("sn", []string{sn})
	req.Attribute("uid", []string{uid})
	req.Attribute("uidNumber", []string{fmt.Sprintf("%d", uidNum)})
	req.Attribute("gidNumber", []string{fmt.Sprintf("%d", gidNum)})
	req.Attribute("homeDirectory", []string{fmt.Sprintf("/home/%s", uid)})
	req.Attribute("loginShell", []string{"/bin/bash"})
	if password != "" {
		req.Attribute("userPassword", []string{password})
	}
	ldapAdd(ldapConn, req)
}

func addGroupsOU() {
	dn := fmt.Sprintf("ou=Groups,%s", baseDN)
	req := ldap.NewAddRequest(dn, nil)
	req.Attribute("objectClass", []string{"organizationalUnit"})
	req.Attribute("ou", []string{"Groups"})
	ldapAdd(ldapConn, req)
}

func addGroup(cn string, gidNum int, memberUids []string) {
	dn := fmt.Sprintf("cn=%s,ou=Groups,%s", cn, baseDN)
	req := ldap.NewAddRequest(dn, nil)
	req.Attribute("objectClass", []string{"posixGroup"})
	req.Attribute("cn", []string{cn})
	req.Attribute("gidNumber", []string{fmt.Sprintf("%d", gidNum)})
	if len(memberUids) > 0 {
		req.Attribute("memberUid", memberUids)
	}
	ldapAdd(ldapConn, req)
}
