package e2e_test

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// ADR-060 — service accounts as SlapdUser resources, observed on a live
// cluster. "Evidence required before Accepted" lists what only a cluster can
// show, and each of the three containers below takes one part of it:
//
//	single site — create, adopt, an attribute change, a rotation with and
//	              without previousKey (the old password refused), ensure:
//	              absent, a duplicate DN in two spellings, a missing parent, a
//	              missing or empty Secret, and no write to a converged entry
//	ppolicy     — the overlay injected by hand on every pod: a hard cut-over
//	              works, previousKey gives OverlapUnavailable, a pwdMustChange
//	              policy gives MustChangePolicy, a rule without a subentry
//	              gives PolicyUndetermined
//	mesh        — the same SlapdUser and Secret at every site: a rotation at
//	              once costs at most one write per site; Secrets that differ
//	              defer rather than alternate; a creation race leaves one
//	              entry, and its entryUUID on every pod is recorded
//
// "No write" is read twice, by instruments that fail differently: the entry's
// entryCSN on every pod, and the change journal on a read-write pod. Each
// spec that asserts zero writes through the journal also shows it counting a
// write the spec caused, since a journal query that cannot match reads zero
// too.

// ── Single site ─────────────────────────────────────────────────────────────

var _ = Describe("SlapdUser service accounts", Label("slapduser"), Ordered, func() {
	var (
		site   suSite
		pods   []suPod
		writer suPod // the pod whose journal is read: every RW pod logs every write
		ou     string

		createDN, adoptDN, dupDN string
		createPW, dupPW          string
	)
	const (
		secretCreate = "slapduser-e2e-create"
		secretAdopt  = "slapduser-e2e-adopt"
		secretDup    = "slapduser-e2e-dup"
		secretAbsent = "slapduser-e2e-absent"
	)

	BeforeAll(func(ctx SpecContext) {
		Eventually(ctx, func() bool {
			return slapdDatabaseRunning(crdClient, namespace, dbCRName)
		}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(BeTrue(),
			"SlapdDatabase %s never reached Running", dbCRName)
		site = suLocalSite()
		pods = suPods(ctx, site)
		writer = suReadWrite(pods)[0]

		ou = fmt.Sprintf("ou=slapduser-e2e-%d,%s", time.Now().Unix(), baseDN)
		createDN, adoptDN, dupDN = "cn=svc-create,"+ou, "cn=svc-adopt,"+ou, "cn=svc-dup,"+ou
		suAddOU(ou)
		DeferCleanup(func(ctx SpecContext) { suCleanup(ctx, []suSite{site}, pods, ou) }, NodeTimeout(10*time.Minute))
		suEntryEverywhere(ctx, pods, ou, suStepBudget, nil)
	}, NodeTimeout(10*time.Minute))

	It("creates the entry, and its password binds on every pod", func(ctx SpecContext) {
		createPW = suPassword("create")
		suMustPutSecret(ctx, site, secretCreate, map[string]string{"password": createPW})
		suCreate(ctx, site, suUser("svc-create", createDN,
			map[string][]string{"description": {"e2e: created"}}, secretCreate))

		suExpectCondition(ctx, site, "svc-create", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suExpectCondition(ctx, site, "svc-create", "PasswordInSync", metav1.ConditionTrue, suStepBudget, "Converged", "InSync")
		suExpectCondition(ctx, site, "svc-create", "DuplicateDN", metav1.ConditionFalse, suStepBudget)
		suEntryEverywhere(ctx, pods, createDN, suStepBudget, func(e *ldap.Entry) error {
			if err := suHasObjectClasses(e, "organizationalRole", "simpleSecurityObject"); err != nil {
				return err
			}
			if err := suAttrIs(e, "description", "e2e: created"); err != nil {
				return err
			}
			// Salted SHA written by the operator, never the cleartext.
			if pw := e.GetAttributeValues("userPassword"); len(pw) != 1 || !strings.HasPrefix(pw[0], "{SSHA}") {
				return fmt.Errorf("userPassword is %d value(s), want one {SSHA} hash", len(pw))
			}
			return nil
		}, "objectClass", "description", "userPassword")
		suBindsEverywhere(ctx, pods, createDN, createPW, suStepBudget)
	}, NodeTimeout(8*time.Minute))

	It("adopts an existing entry and keeps what the spec does not list", func(ctx SpecContext) {
		By("adding " + adoptDN + " by hand, with an attribute no SlapdUser will list")
		add := ldap.NewAddRequest(adoptDN, nil)
		add.Attribute("objectClass", []string{"organizationalRole"})
		add.Attribute("cn", []string{"svc-adopt"})
		add.Attribute("description", []string{"made by hand"})
		add.Attribute("telephoneNumber", []string{"+49 30 1234"})
		Expect(ldapConn.Add(add)).To(Succeed())
		suEntryEverywhere(ctx, pods, adoptDN, suStepBudget, nil)
		before, err := suReadEntry(writer, adoptDN, "entryUUID")
		Expect(err).NotTo(HaveOccurred())
		uuid := before.GetAttributeValue("entryUUID")
		Expect(uuid).NotTo(BeEmpty())

		pw := suPassword("adopt")
		suMustPutSecret(ctx, site, secretAdopt, map[string]string{"password": pw})
		suCreate(ctx, site, suUser("svc-adopt", adoptDN,
			map[string][]string{"description": {"managed"}}, secretAdopt))

		suExpectCondition(ctx, site, "svc-adopt", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suEntryEverywhere(ctx, pods, adoptDN, suStepBudget, func(e *ldap.Entry) error {
			if e.GetAttributeValue("entryUUID") != uuid {
				return fmt.Errorf("entryUUID is %s, was %s: the entry was re-created, not adopted",
					e.GetAttributeValue("entryUUID"), uuid)
			}
			return errors.Join(
				suHasObjectClasses(e, "organizationalRole", "simpleSecurityObject"),
				suAttrIs(e, "description", "managed"),
				suAttrIs(e, "telephoneNumber", "+49 30 1234"))
		}, "objectClass", "description", "telephoneNumber", "entryUUID")
		suBindsEverywhere(ctx, pods, adoptDN, pw, suStepBudget)
	}, NodeTimeout(8*time.Minute))

	It("converges a changed attribute, and removes one listed with no values", func(ctx SpecContext) {
		suUpdate(ctx, site, "svc-create", func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes = map[string][]string{"description": {"e2e: changed"}, "ou": {"e2e"}}
		})
		suExpectCondition(ctx, site, "svc-create", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suEntryEverywhere(ctx, pods, createDN, suStepBudget, func(e *ldap.Entry) error {
			return errors.Join(suAttrIs(e, "description", "e2e: changed"), suAttrIs(e, "ou", "e2e"))
		}, "description", "ou")

		suUpdate(ctx, site, "svc-create", func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes = map[string][]string{"description": {"e2e: changed"}, "ou": {}}
		})
		suExpectCondition(ctx, site, "svc-create", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suEntryEverywhere(ctx, pods, createDN, suStepBudget, func(e *ldap.Entry) error {
			return errors.Join(suAttrIs(e, "description", "e2e: changed"), suAttrIs(e, "ou"))
		}, "description", "ou")
		suBindsEverywhere(ctx, pods, createDN, createPW, suStepBudget)
	}, NodeTimeout(8*time.Minute))

	// The one rotation that must arrive without help: no watch on the Secret
	// (ADR-044), no change to the SlapdUser, so only the resync floor
	// (databaseResyncInterval, 5 min) can carry it. authConvergenceBudget is
	// sized off that floor (authidentity_test.go).
	It("picks up a rotation without previousKey by the resync alone, and refuses the old password", func(ctx SpecContext) {
		su := suGet(ctx, site, "svc-create")
		gen, annotations := su.Generation, su.Annotations
		journal := suJournalSnapshot(ctx, writer, site.configPW, createDN)

		old := createPW
		createPW = suPassword("rotated")
		started := time.Now()
		suMustPutSecret(ctx, site, secretCreate, map[string]string{"password": createPW})

		suBindsEverywhere(ctx, pods, createDN, createPW, authConvergenceBudget)
		fmt.Fprintf(GinkgoWriter, "SLAPDUSER: rotation picked up without a poke after %s\n", time.Since(started).Round(time.Second))
		suRefusedEverywhere(ctx, pods, createDN, old)

		su = suGet(ctx, site, "svc-create")
		Expect(su.Generation).To(Equal(gen), "the SlapdUser's spec changed during the rotation")
		Expect(su.Annotations).To(Equal(annotations), "the SlapdUser was poked during the rotation")

		writes := suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, createDN))
		Expect(writes).To(HaveLen(1), "one rotation must cost exactly one write; got %+v", writes)
		Expect(writes[0].password).To(BeTrue(), "the write must replace userPassword: %+v", writes[0])
	}, NodeTimeout(15*time.Minute))

	It("binds both passwords while previousKey holds one, and revokes the old when it is emptied", func(ctx SpecContext) {
		old := createPW
		createPW = suPassword("overlap")
		suMustPutSecret(ctx, site, secretCreate, map[string]string{"password": createPW, "previous": old})
		suUpdate(ctx, site, "svc-create", func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Password.SecretRef.PreviousKey = "previous"
		})
		suExpectCondition(ctx, site, "svc-create", "PasswordInSync", metav1.ConditionTrue, suStepBudget, "Converged", "InSync")
		suBindsEverywhere(ctx, pods, createDN, createPW, suStepBudget)
		suBindsEverywhere(ctx, pods, createDN, old, suStepBudget)
		suEntryEverywhere(ctx, pods, createDN, suStepBudget, func(e *ldap.Entry) error {
			if n := len(e.GetAttributeValues("userPassword")); n != 2 {
				return fmt.Errorf("userPassword has %d values, want 2", n)
			}
			return nil
		}, "userPassword")

		By("emptying previous")
		suMustPutSecret(ctx, site, secretCreate, map[string]string{"password": createPW, "previous": ""})
		Expect(suPoke(ctx, site, "svc-create")).To(Succeed())
		suRefusedEverywhere(ctx, pods, createDN, old)
		suBindsEverywhere(ctx, pods, createDN, createPW, suStepBudget)
		suEntryEverywhere(ctx, pods, createDN, suStepBudget, func(e *ldap.Entry) error {
			if n := len(e.GetAttributeValues("userPassword")); n != 1 {
				return fmt.Errorf("userPassword has %d values, want 1", n)
			}
			return nil
		}, "userPassword")
	}, NodeTimeout(10*time.Minute))

	// ADR-001: a double reconcile writes nothing. Three status wipes, each
	// witnessed by the conditions coming back, and two annotation pokes in
	// between.
	It("writes nothing to a converged entry, however often it reconciles", func(ctx SpecContext) {
		csns := suCSNs(pods, createDN)
		journal := suJournalSnapshot(ctx, writer, site.configPW, createDN)

		for i := range 3 {
			By(fmt.Sprintf("reconcile %d: wiping the status", i+1))
			suWipeStatus(ctx, site, "svc-create")
			suExpectCondition(ctx, site, "svc-create", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
			suExpectCondition(ctx, site, "svc-create", "PasswordInSync", metav1.ConditionTrue, suStepBudget, "InSync")
			if i < 2 {
				Expect(suPoke(ctx, site, "svc-create")).To(Succeed())
				time.Sleep(5 * time.Second)
			}
		}
		Expect(suCSNs(pods, createDN)).To(Equal(csns), "entryCSN moved: a converged entry was written")
		Expect(suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, createDN))).To(BeEmpty(),
			"the journal logged a write to a converged entry")

		By("positive control: a spec change is one write, seen by both instruments")
		suUpdate(ctx, site, "svc-create", func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes = map[string][]string{"description": {"e2e: control"}}
		})
		suEntryEverywhere(ctx, []suPod{writer}, createDN, suStepBudget, func(e *ldap.Entry) error {
			return suAttrIs(e, "description", "e2e: control")
		}, "description")
		Expect(suCSNs([]suPod{writer}, createDN)[writer.String()]).NotTo(Equal(csns[writer.String()]),
			"entryCSN did not move on a write: the instrument is blind")
		writes := suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, createDN))
		Expect(writes).To(HaveLen(1), "the control write must be logged once; got %+v", writes)
		Expect(writes[0].password).To(BeFalse(), "the control write must not touch userPassword: %+v", writes[0])
	}, NodeTimeout(10*time.Minute))

	It("deletes the entry on every pod with ensure: absent; deleting the resource leaves the entry", func(ctx SpecContext) {
		suUpdate(ctx, site, "svc-adopt", func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Ensure = ldapv1alpha1.EnsureAbsent
		})
		suExpectCondition(ctx, site, "svc-adopt", "Ready", metav1.ConditionTrue, suStepBudget, "Absent")
		suAbsentEverywhere(ctx, pods, adoptDN, suStepBudget)
		suDeleteUser(ctx, site, "svc-adopt")

		By("deleting SlapdUser svc-create, which has no finalizer")
		suDeleteUser(ctx, site, "svc-create")
		Consistently(ctx, func() error {
			e, err := suReadEntry(writer, createDN, "1.1")
			if err == nil && e == nil {
				return errors.New("the entry was deleted with its SlapdUser")
			}
			return err
		}).WithTimeout(20 * time.Second).WithPolling(5 * time.Second).Should(Succeed())
	}, NodeTimeout(8*time.Minute))

	It("refuses both SlapdUsers naming one DN in two spellings, and writes neither", func(ctx SpecContext) {
		journal := suJournalSnapshot(ctx, writer, site.configPW, dupDN)
		// The same entry to slapd: the type and every value is case-ignore, and
		// a space after the comma is not part of the DN.
		otherSpelling := "CN=Svc-Dup, " + strings.ToUpper(ou)
		// Two creations are two events, and the first claimant's first pass runs
		// before the second exists: alone, it is no duplicate, and it writes. So
		// the Secret is withheld (SecretNotFound writes nothing) until both
		// exist; only then can "neither is written" be observed.
		suDeleteSecret(ctx, site, secretDup)
		suCreate(ctx, site, suUser("svc-dup-a", dupDN, nil, secretDup))
		suCreate(ctx, site, suUser("svc-dup-b", otherSpelling, nil, secretDup))
		for _, name := range []string{"svc-dup-a", "svc-dup-b"} {
			suExpectCondition(ctx, site, name, "DuplicateDN", metav1.ConditionTrue, suStepBudget, "DuplicateDN")
		}

		By("providing the Secret: both claimants exist, neither may write")
		dupPW = suPassword("dup")
		suMustPutSecret(ctx, site, secretDup, map[string]string{"password": dupPW})
		for _, name := range []string{"svc-dup-a", "svc-dup-b"} {
			Expect(suPoke(ctx, site, name)).To(Succeed())
		}
		for _, name := range []string{"svc-dup-a", "svc-dup-b"} {
			suWipeStatus(ctx, site, name)
			suExpectCondition(ctx, site, name, "DuplicateDN", metav1.ConditionTrue, suStepBudget, "DuplicateDN")
			suExpectCondition(ctx, site, name, "Ready", metav1.ConditionFalse, suStepBudget, "DuplicateDN")
		}
		Consistently(ctx, func() error {
			e, err := suReadEntry(writer, dupDN, "1.1")
			if err == nil && e != nil {
				return errors.New("a duplicate claim was written")
			}
			return err
		}).WithTimeout(30 * time.Second).WithPolling(5 * time.Second).Should(Succeed())
		Expect(suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, dupDN))).To(BeEmpty(),
			"the journal logged a write under a duplicate claim")

		By("deleting one claimant clears the other")
		suDeleteUser(ctx, site, "svc-dup-b")
		suExpectCondition(ctx, site, "svc-dup-a", "DuplicateDN", metav1.ConditionFalse, suStepBudget)
		suExpectCondition(ctx, site, "svc-dup-a", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suBindsEverywhere(ctx, pods, dupDN, dupPW, suStepBudget)
		writes := suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, dupDN))
		Expect(writes).To(HaveLen(1), "the surviving claim must be written once; got %+v", writes)
		Expect(writes[0].reqType).To(Equal("add"))
	}, NodeTimeout(8*time.Minute))

	It("waits for a missing parent rather than creating it", func(ctx SpecContext) {
		parent := "ou=late-parent," + ou
		dn := "cn=svc-orphan," + parent
		pw := suPassword("orphan")
		suMustPutSecret(ctx, site, "slapduser-e2e-orphan", map[string]string{"password": pw})
		suCreate(ctx, site, suUser("svc-orphan", dn, nil, "slapduser-e2e-orphan"))

		suExpectCondition(ctx, site, "svc-orphan", "Ready", metav1.ConditionFalse, suStepBudget, "ParentMissing")
		suAbsentEverywhere(ctx, pods, parent, suStepBudget)

		By("adding the parent by hand: the 30 s retry must find it")
		suAddOU(parent)
		suExpectCondition(ctx, site, "svc-orphan", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suBindsEverywhere(ctx, pods, dn, pw, suStepBudget)
	}, NodeTimeout(8*time.Minute))

	It("writes nothing without a usable Secret: missing, or an empty key", func(ctx SpecContext) {
		dn := "cn=svc-nosecret," + ou
		suDeleteSecret(ctx, site, secretAbsent)
		journal := suJournalSnapshot(ctx, writer, site.configPW, dn)
		suCreate(ctx, site, suUser("svc-nosecret", dn, nil, secretAbsent))

		By("a new entry whose Secret does not exist is not created")
		suExpectCondition(ctx, site, "svc-nosecret", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "SecretNotFound")
		suExpectCondition(ctx, site, "svc-nosecret", "Ready", metav1.ConditionFalse, suStepBudget, "PasswordNotInSync")
		suAbsentEverywhere(ctx, pods, dn, suStepBudget)

		By("nor one whose key is empty")
		suMustPutSecret(ctx, site, secretAbsent, map[string]string{"password": ""})
		Expect(suPoke(ctx, site, "svc-nosecret")).To(Succeed())
		suExpectCondition(ctx, site, "svc-nosecret", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "PasswordKeyEmpty")
		suAbsentEverywhere(ctx, pods, dn, suStepBudget)
		Expect(suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, dn))).To(BeEmpty(),
			"the journal logged a write without a usable Secret")

		By("an existing entry keeps its password when the key empties")
		csns := suCSNs(pods, dupDN)
		dupJournal := suJournalSnapshot(ctx, writer, site.configPW, dupDN)
		suMustPutSecret(ctx, site, secretDup, map[string]string{"password": ""})
		Expect(suPoke(ctx, site, "svc-dup-a")).To(Succeed())
		suExpectCondition(ctx, site, "svc-dup-a", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "PasswordKeyEmpty")
		suBindsEverywhere(ctx, pods, dupDN, dupPW, suStepBudget)

		By("and when the Secret is deleted")
		suDeleteSecret(ctx, site, secretDup)
		Expect(suPoke(ctx, site, "svc-dup-a")).To(Succeed())
		suExpectCondition(ctx, site, "svc-dup-a", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "SecretNotFound")
		suBindsEverywhere(ctx, pods, dupDN, dupPW, suStepBudget)
		Expect(suCSNs(pods, dupDN)).To(Equal(csns), "entryCSN moved: an entry was written without a usable Secret")
		Expect(suNewWrites(dupJournal, suJournalSnapshot(ctx, writer, site.configPW, dupDN))).To(BeEmpty(),
			"the journal logged a write without a usable Secret")
	}, NodeTimeout(10*time.Minute))
})

// ── ppolicy ─────────────────────────────────────────────────────────────────

// ppPodState is what the ppolicy container changed in one pod's cn=config,
// so that the cleanup puts back exactly what was there.
type ppPodState struct {
	pod          suPod
	dataDB       string
	moduleDN     string
	moduleBefore []string
	addedModule  string // the stored olcModuleLoad value this spec added; "" if none
	overlayDN    string // the overlay entry this spec added; "" if none
}

var _ = Describe("SlapdUser under ppolicy", Label("slapduser", "ppolicy"), Ordered, func() {
	var (
		site     suSite
		pods     []suPod
		writer   suPod
		states   []*ppPodState
		ou       string
		plainDN  string // a policy with nothing in it but pwdAttribute
		mustDN   string // the same, with pwdMustChange: TRUE
		svcDN    string
		svcPW    string
		ppSecret = "slapduser-pp"
	)

	BeforeAll(func(ctx SpecContext) {
		// The policy entries carry the ppolicy schema and replicate to every
		// site; a site whose pods do not load ppolicy cannot apply them.
		if os.Getenv("E2E_EXTERNAL_REPL") == "1" {
			Skip("multi-site run: the policy entries would replicate into sites that do not load ppolicy")
		}
		Eventually(ctx, func() bool {
			return slapdDatabaseRunning(crdClient, namespace, dbCRName)
		}).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).Should(BeTrue())
		site = suLocalSite()
		pods = suPods(ctx, site)
		writer = suReadWrite(pods)[0]

		By("reading every pod's cn=config before changing any")
		for _, p := range pods {
			conn := ppConfigConn(ctx, p)
			db, ok := findMdb(observedMdbDatabases(conn), baseDN)
			Expect(ok).To(BeTrue(), "%s has no database for %s", p, baseDN)
			if dn := ppOverlayDN(conn, db.dn); dn != "" {
				conn.Close()
				Skip(fmt.Sprintf("%s already carries a ppolicy overlay (%s); this container injects and removes its own", p, dn))
			}
			modDN, mods := ppModules(conn)
			conn.Close()
			states = append(states, &ppPodState{pod: p, dataDB: db.dn, moduleDN: modDN, moduleBefore: mods})
		}
		// Registered before the first change, so it runs last: after the data
		// that uses the ppolicy schema is gone from every pod.
		DeferCleanup(func(ctx SpecContext) { ppRestore(ctx, states) }, NodeTimeout(5*time.Minute))

		By("loading ppolicy and adding the overlay on every pod (cn=config is node-local)")
		for _, st := range states {
			conn := ppConfigConn(ctx, st.pod)
			if !slices.ContainsFunc(st.moduleBefore, ppIsPPolicyModule) {
				mod := ldap.NewModifyRequest(st.moduleDN, nil)
				mod.Add("olcModuleLoad", []string{"ppolicy"})
				Expect(conn.Modify(mod)).To(Succeed(), "load ppolicy on %s", st.pod)
				_, after := ppModules(conn)
				for _, v := range after {
					if ppIsPPolicyModule(v) && !slices.Contains(st.moduleBefore, v) {
						st.addedModule = v
					}
				}
				Expect(st.addedModule).NotTo(BeEmpty(), "%s: olcModuleLoad shows no ppolicy after the add: %v", st.pod, after)
			}
			add := ldap.NewAddRequest("olcOverlay=ppolicy,"+st.dataDB, nil)
			add.Attribute("objectClass", []string{"olcOverlayConfig", "olcPPolicyConfig"})
			add.Attribute("olcOverlay", []string{"ppolicy"})
			Expect(conn.Add(add)).To(Succeed(), "add the ppolicy overlay on %s", st.pod)
			st.overlayDN = ppOverlayDN(conn, st.dataDB)
			Expect(st.overlayDN).NotTo(BeEmpty(), "%s: the overlay was added and cannot be found", st.pod)
			conn.Close()
		}

		By("adding the test subtree and its two policies")
		ou = fmt.Sprintf("ou=slapduser-pp-%d,%s", time.Now().Unix(), baseDN)
		plainDN, mustDN, svcDN = "cn=plain-policy,"+ou, "cn=mustchange-policy,"+ou, "cn=svc-pp,"+ou
		suAddOU(ou)
		DeferCleanup(func(ctx SpecContext) { suCleanup(ctx, []suSite{site}, pods, ou) }, NodeTimeout(10*time.Minute))
		for _, pol := range []struct {
			dn   string
			must bool
		}{{plainDN, false}, {mustDN, true}} {
			add := ldap.NewAddRequest(pol.dn, nil)
			add.Attribute("objectClass", []string{"organizationalRole", "pwdPolicy"})
			add.Attribute("cn", []string{strings.TrimPrefix(strings.SplitN(pol.dn, ",", 2)[0], "cn=")})
			add.Attribute("pwdAttribute", []string{"userPassword"})
			if pol.must {
				add.Attribute("pwdMustChange", []string{"TRUE"})
			}
			Expect(ldapConn.Add(add)).To(Succeed(), "add %s", pol.dn)
		}
		suEntryEverywhere(ctx, pods, mustDN, suStepBudget, nil)
		suEntryEverywhere(ctx, pods, plainDN, suStepBudget, nil)
	}, NodeTimeout(10*time.Minute))

	It("rotates by hard cut-over under the overlay", func(ctx SpecContext) {
		first := suPassword("pp-first")
		suMustPutSecret(ctx, site, ppSecret, map[string]string{"password": first})
		suCreate(ctx, site, suUser("svc-pp", svcDN, nil, ppSecret))
		suExpectCondition(ctx, site, "svc-pp", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suBindsEverywhere(ctx, pods, svcDN, first, suStepBudget)

		svcPW = suPassword("pp-second")
		suMustPutSecret(ctx, site, ppSecret, map[string]string{"password": svcPW})
		Expect(suPoke(ctx, site, "svc-pp")).To(Succeed())
		suBindsEverywhere(ctx, pods, svcDN, svcPW, suStepBudget)
		suRefusedEverywhere(ctx, pods, svcDN, first)
		suExpectCondition(ctx, site, "svc-pp", "PasswordInSync", metav1.ConditionTrue, suStepBudget, "Converged", "InSync")
	}, NodeTimeout(8*time.Minute))

	It("refuses previousKey with OverlapUnavailable and writes nothing until it is removed", func(ctx SpecContext) {
		csns := suCSNs(pods, svcDN)
		journal := suJournalSnapshot(ctx, writer, site.configPW, svcDN)
		old := svcPW
		next := suPassword("pp-next")
		suMustPutSecret(ctx, site, ppSecret, map[string]string{"password": next, "previous": old})
		suUpdate(ctx, site, "svc-pp", func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Password.SecretRef.PreviousKey = "previous"
		})
		suExpectCondition(ctx, site, "svc-pp", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "OverlapUnavailable")
		suExpectCondition(ctx, site, "svc-pp", "Ready", metav1.ConditionFalse, suStepBudget, "PasswordNotInSync")
		// Two more passes, witnessed, so "nothing written" covers more than one.
		for range 2 {
			suWipeStatus(ctx, site, "svc-pp")
			suExpectCondition(ctx, site, "svc-pp", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "OverlapUnavailable")
		}
		suBindsEverywhere(ctx, pods, svcDN, old, suStepBudget)
		suRefusedEverywhere(ctx, pods, svcDN, next)
		Expect(suCSNs(pods, svcDN)).To(Equal(csns), "entryCSN moved under OverlapUnavailable")
		Expect(suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, svcDN))).To(BeEmpty(),
			"the journal logged a write under OverlapUnavailable")

		By("removing previousKey: the hard cut-over goes through")
		suUpdate(ctx, site, "svc-pp", func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Password.SecretRef.PreviousKey = ""
		})
		suExpectCondition(ctx, site, "svc-pp", "PasswordInSync", metav1.ConditionTrue, suStepBudget, "Converged", "InSync")
		suBindsEverywhere(ctx, pods, svcDN, next, suStepBudget)
		suRefusedEverywhere(ctx, pods, svcDN, old)
		writes := suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, svcDN))
		Expect(writes).To(HaveLen(1), "the cut-over must be one write; got %+v", writes)
		Expect(writes[0].password).To(BeTrue())
	}, NodeTimeout(10*time.Minute))

	It("refuses a pwdMustChange policy with MustChangePolicy and writes nothing", func(ctx SpecContext) {
		dn := "cn=svc-must," + ou
		By("adding " + dn + " by hand under the pwdMustChange policy")
		add := ldap.NewAddRequest(dn, nil)
		add.Attribute("objectClass", []string{"organizationalRole", "simpleSecurityObject"})
		add.Attribute("cn", []string{"svc-must"})
		add.Attribute("userPassword", []string{suPassword("pre-must")})
		add.Attribute("pwdPolicySubentry", []string{mustDN})
		Expect(ldapConn.Add(add)).To(Succeed())
		suEntryEverywhere(ctx, pods, dn, suStepBudget, nil)
		csns := suCSNs(pods, dn)
		journal := suJournalSnapshot(ctx, writer, site.configPW, dn)

		pw := suPassword("must")
		suMustPutSecret(ctx, site, "slapduser-pp-must", map[string]string{"password": pw})
		suCreate(ctx, site, suUser("svc-must", dn,
			map[string][]string{"pwdPolicySubentry": {mustDN}}, "slapduser-pp-must"))
		suExpectCondition(ctx, site, "svc-must", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "MustChangePolicy")
		suWipeStatus(ctx, site, "svc-must")
		suExpectCondition(ctx, site, "svc-must", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "MustChangePolicy")
		suRefusedEverywhere(ctx, pods, dn, pw)
		Expect(suCSNs(pods, dn)).To(Equal(csns), "entryCSN moved under MustChangePolicy")
		Expect(suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, dn))).To(BeEmpty(),
			"the journal logged a write under MustChangePolicy")
	}, NodeTimeout(8*time.Minute))

	// Last: the rule covers the whole test subtree.
	It("reports PolicyUndetermined under a rule, until pwdPolicySubentry is listed", func(ctx SpecContext) {
		By("adding a scoped rule under the overlay on every pod")
		for _, st := range states {
			conn := ppConfigConn(ctx, st.pod)
			add := ldap.NewAddRequest("cn=rule,"+st.overlayDN, nil)
			add.Attribute("objectClass", []string{"olcPPolicyScopedRule"})
			add.Attribute("cn", []string{"rule"})
			add.Attribute("olcPPolicyRuleObject", []string{ou})
			add.Attribute("olcPPolicyRuleScope", []string{"subtree"})
			add.Attribute("olcPPolicyRulePolicy", []string{plainDN})
			Expect(conn.Add(add)).To(Succeed(), "add a ppolicy rule on %s", st.pod)
			conn.Close()
		}

		dn := "cn=svc-rule," + ou
		journal := suJournalSnapshot(ctx, writer, site.configPW, dn)
		pw := suPassword("rule")
		suMustPutSecret(ctx, site, "slapduser-pp-rule", map[string]string{"password": pw})
		suCreate(ctx, site, suUser("svc-rule", dn, nil, "slapduser-pp-rule"))
		suExpectCondition(ctx, site, "svc-rule", "PasswordInSync", metav1.ConditionFalse, suStepBudget, "PolicyUndetermined")
		suAbsentEverywhere(ctx, pods, dn, suStepBudget)
		Expect(suNewWrites(journal, suJournalSnapshot(ctx, writer, site.configPW, dn))).To(BeEmpty(),
			"the journal logged a write under PolicyUndetermined")

		By("listing pwdPolicySubentry resolves it")
		suUpdate(ctx, site, "svc-rule", func(su *ldapv1alpha1.SlapdUser) {
			su.Spec.Attributes = map[string][]string{"pwdPolicySubentry": {plainDN}}
		})
		suExpectCondition(ctx, site, "svc-rule", "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suExpectCondition(ctx, site, "svc-rule", "PasswordInSync", metav1.ConditionTrue, suStepBudget, "Converged", "InSync")
		suBindsEverywhere(ctx, pods, dn, pw, suStepBudget)
	}, NodeTimeout(8*time.Minute))
})

// ppConfigConn binds one pod's cn=config admin, retrying a pod between
// connections.
func ppConfigConn(ctx SpecContext, p suPod) *ldap.Conn {
	var conn *ldap.Conn
	Eventually(ctx, func() error {
		c, err := dialBound(p.addr, configAdminDN, rootPW, fixtureTLS)
		conn = c
		return err
	}).WithTimeout(2*time.Minute).WithPolling(5*time.Second).Should(Succeed(), "cn=config on %s", p)
	return conn
}

// ppOverlayDN is the ppolicy overlay entry under a database, "" when none.
func ppOverlayDN(conn *ldap.Conn, dbDN string) string {
	res, err := conn.Search(ldap.NewSearchRequest(dbDN, ldap.ScopeSingleLevel, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=olcPPolicyConfig)", []string{"1.1"}, nil))
	Expect(err).NotTo(HaveOccurred(), "search overlays under %s", dbDN)
	if len(res.Entries) == 0 {
		return ""
	}
	return res.Entries[0].DN
}

// ppModules is the pod's olcModuleList entry and its olcModuleLoad values.
func ppModules(conn *ldap.Conn) (string, []string) {
	res, err := conn.Search(ldap.NewSearchRequest("cn=config", ldap.ScopeSingleLevel, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=olcModuleList)", []string{"olcModuleLoad"}, nil))
	Expect(err).NotTo(HaveOccurred(), "search olcModuleList")
	Expect(res.Entries).NotTo(BeEmpty(), "no olcModuleList entry under cn=config")
	return res.Entries[0].DN, res.Entries[0].GetAttributeValues("olcModuleLoad")
}

var ppOrdinalPrefix = regexp.MustCompile(`^\{\d+\}`)

func ppIsPPolicyModule(v string) bool {
	base := ppOrdinalPrefix.ReplaceAllString(v, "")
	base = strings.TrimSuffix(strings.TrimSuffix(base, ".la"), ".so")
	return base == "ppolicy"
}

// ppRestore puts every pod's cn=config back as far as slapd allows: the rules
// and the overlay entry removed. The olcModuleLoad value it added stays: slapd
// 2.7 refuses to delete one online (result 80, "cannot delete
// olcModuleLoad"), so the value lives until the pod's config volume is
// rebuilt. That is harmless: a loaded module with no overlay instance changes
// nothing, and the data that used the ppolicy schema is gone by now. What is
// asserted is that no overlay is left and that olcModuleLoad is what it was,
// plus at most the one value this container added.
func ppRestore(ctx SpecContext, states []*ppPodState) {
	var kept []string
	for _, st := range states {
		conn := ppConfigConn(ctx, st.pod)
		if st.overlayDN != "" {
			res, err := conn.Search(ldap.NewSearchRequest(st.overlayDN, ldap.ScopeSingleLevel, ldap.NeverDerefAliases,
				0, 0, false, "(objectClass=*)", []string{"1.1"}, nil))
			Expect(err).NotTo(HaveOccurred(), "list the rules under %s on %s", st.overlayDN, st.pod)
			for _, e := range res.Entries {
				Expect(conn.Del(ldap.NewDelRequest(e.DN, nil))).To(Succeed(), "delete %s on %s", e.DN, st.pod)
			}
			err = conn.Del(ldap.NewDelRequest(st.overlayDN, nil))
			if !ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
				Expect(err).NotTo(HaveOccurred(), "delete %s on %s", st.overlayDN, st.pod)
			}
		}
		Expect(ppOverlayDN(conn, st.dataDB)).To(BeEmpty(), "%s still carries a ppolicy overlay", st.pod)
		_, mods := ppModules(conn)
		want := st.moduleBefore
		if st.addedModule != "" {
			want = append(slices.Clone(st.moduleBefore), st.addedModule)
			kept = append(kept, fmt.Sprintf("%s: olcModuleLoad %s kept", st.pod, st.addedModule))
		}
		Expect(mods).To(Equal(want), "%s: olcModuleLoad changed beyond the value this container added", st.pod)
		conn.Close()
	}
	if len(kept) > 0 {
		suReport("ppolicy module values slapd would not delete online", kept)
	}
}

// ── Mesh ────────────────────────────────────────────────────────────────────

// suMeshBudget bounds a change made at one site reaching every pod of every
// site in steady state, with room for a peer still rediscovering an address.
const suMeshBudget = 5 * time.Minute

// suDivergeWatch is how long the diverging-Secret spec watches for a second
// write. The window under test is an hour (ADR-060); ten minutes with a
// forced reconcile every two is two resync periods and five pokes.
const suDivergeWatch = 10 * time.Minute

// suRaceAttempts bounds the creation-race spec's attempts to provoke a race.
const suRaceAttempts = 5

var _ = Describe("SlapdUser across a mesh", Label("slapduser", "multisite"), Ordered, func() {
	var (
		sites    []suSite
		sitePods map[string][]suPod
		allPods  []suPod
		sidSite  map[int]string
		ou       string
	)

	BeforeAll(func(ctx SpecContext) {
		if os.Getenv("E2E_EXTERNAL_REPL") != "1" {
			Skip("E2E_EXTERNAL_REPL not set; skipping the SlapdUser mesh specs")
		}
		sites = suMeshSites(ctx)
		if len(sites) < 2 {
			Skip("E2E_SITES names fewer than two sites; skipping the SlapdUser mesh specs")
		}
		sitePods, sidSite = map[string][]suPod{}, map[int]string{}
		for _, s := range sites {
			Eventually(ctx, func() bool {
				return slapdDatabaseRunning(s.crd, namespace, dbCRName)
			}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(BeTrue(),
				"SlapdDatabase %s is not Running at %s", dbCRName, s.name)
			sitePods[s.name] = suPods(ctx, s)
			allPods = append(allPods, sitePods[s.name]...)
			for _, p := range suReadWrite(sitePods[s.name]) {
				sidSite[suServerID(ctx, p, s.configPW)] = s.name
			}
		}
		fmt.Fprintf(GinkgoWriter, "SLAPDUSER: serverIDs by site: %v\n", sidSite)

		ou = fmt.Sprintf("ou=slapduser-mesh-%d,%s", time.Now().Unix(), baseDN)
		suAddOU(ou)
		DeferCleanup(func(ctx SpecContext) { suCleanup(ctx, sites, allPods, ou) }, NodeTimeout(15*time.Minute))
		suEntryEverywhere(ctx, allPods, ou, crossSiteRecoveryBudget, nil)
	}, NodeTimeout(20*time.Minute))

	// meshJournal snapshots the journal at one RW pod of every site.
	meshJournal := func(ctx SpecContext, dn string) map[string]map[string]suJournalWrite {
		out := map[string]map[string]suJournalWrite{}
		for _, s := range sites {
			out[s.name] = suJournalSnapshot(ctx, suReadWrite(sitePods[s.name])[0], s.configPW, dn)
		}
		return out
	}
	// meshWrites is the writes after holds and before does not, at every site,
	// one per CSN: a write is logged at every pod that applies it. The record
	// kept is the originating site's, since a replica may log it differently:
	// an add that reaches a site already holding the entry is logged there as
	// a modify.
	meshWrites := func(before, after map[string]map[string]suJournalWrite) []suJournalWrite {
		byKey := map[string]suJournalWrite{}
		var order []string
		for _, s := range sites {
			for _, w := range suNewWrites(before[s.name], after[s.name]) {
				key := w.csn
				if key == "" {
					key = s.name + "|" + w.logDN
				}
				if _, ok := byKey[key]; !ok {
					order = append(order, key)
					byKey[key] = w
				} else if sidSite[w.sid] == s.name {
					byKey[key] = w
				}
			}
		}
		out := make([]suJournalWrite, 0, len(order))
		for _, k := range order {
			out = append(out, byKey[k])
		}
		return out
	}
	passwordWritesBySite := func(writes []suJournalWrite) map[string]int {
		n := map[string]int{}
		for _, w := range writes {
			site, ok := sidSite[w.sid]
			Expect(ok).To(BeTrue(), "a write by serverID %d, which no site's RW pod carries: %+v", w.sid, w)
			if w.password {
				n[site]++
			}
		}
		return n
	}
	expectEverySite := func(ctx SpecContext, name, condType string, status metav1.ConditionStatus, reasons ...string) {
		for _, s := range sites {
			suExpectCondition(ctx, s, name, condType, status, suMeshBudget, reasons...)
		}
	}
	pokeEverySite := func(ctx SpecContext, name string) {
		Expect(suAtEverySite(sites, func(s suSite) error { return suPoke(ctx, s, name) })).To(Succeed())
	}

	It("settles a rotation applied at every site at once with at most one password write per site", func(ctx SpecContext) {
		const name, secret = "svc-mesh-rot", "slapduser-mesh-rot"
		dn := "cn=" + name + "," + ou
		first := suPassword("mesh-first")

		By("creating the account at the first site, then the same at the others")
		for _, s := range sites {
			suMustPutSecret(ctx, s, secret, map[string]string{"password": first})
		}
		suCreate(ctx, sites[0], suUser(name, dn, nil, secret))
		suExpectCondition(ctx, sites[0], name, "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suEntryEverywhere(ctx, allPods, dn, suMeshBudget, nil)
		for _, s := range sites[1:] {
			suCreate(ctx, s, suUser(name, dn, nil, secret))
			// The entry arrived first, already in sync: this site writes nothing.
			suExpectCondition(ctx, s, name, "PasswordInSync", metav1.ConditionTrue, suMeshBudget, "InSync")
		}
		suBindsEverywhere(ctx, allPods, dn, first, suMeshBudget)

		By("rotating the Secret at every site at once")
		journal := meshJournal(ctx, dn)
		second := suPassword("mesh-second")
		Expect(suAtEverySite(sites, func(s suSite) error {
			if err := suPutSecret(ctx, s, secret, map[string]string{"password": second}); err != nil {
				return err
			}
			return suPoke(ctx, s, name)
		})).To(Succeed())

		suBindsEverywhere(ctx, allPods, dn, second, authConvergenceBudget)
		suRefusedEverywhere(ctx, allPods, dn, first)

		By("forcing one more reconcile at every site, then counting")
		// A site that deferred to the other's recent write looks again only at
		// the requeue; the poke makes it look now, and must find it in sync.
		pokeEverySite(ctx, name)
		expectEverySite(ctx, name, "PasswordInSync", metav1.ConditionTrue, "InSync", "Converged")
		time.Sleep(30 * time.Second)
		for _, s := range sites {
			suWipeStatus(ctx, s, name)
		}
		expectEverySite(ctx, name, "PasswordInSync", metav1.ConditionTrue, "InSync")

		writes := meshWrites(journal, meshJournal(ctx, dn))
		bySite := passwordWritesBySite(writes)
		suReport("SlapdUser mesh rotation: password writes by site", suFormatWrites(writes, sidSite))
		total := 0
		for _, s := range sites {
			Expect(bySite[s.name]).To(BeNumerically("<=", 1),
				"site %s wrote the password %d times for one rotation", s.name, bySite[s.name])
			total += bySite[s.name]
		}
		Expect(total).To(BeNumerically(">=", 1), "no password write was logged: the journal reading is blind")
		suExpectSameCSN(ctx, allPods, dn)
	}, NodeTimeout(30*time.Minute))

	It("defers to a recent foreign write when the Secret differs between sites", Label("diverging-secrets"), func(ctx SpecContext) {
		const name, secret = "svc-mesh-diverge", "slapduser-mesh-diverge"
		dn := "cn=" + name + "," + ou
		passwords := map[string]string{}
		for _, s := range sites {
			passwords[s.name] = suPassword("diverge-" + s.name)
			suMustPutSecret(ctx, s, secret, map[string]string{"password": passwords[s.name]})
		}
		founder := sites[0]
		suCreate(ctx, founder, suUser(name, dn, nil, secret))
		suExpectCondition(ctx, founder, name, "Ready", metav1.ConditionTrue, suStepBudget, "Converged")
		suBindsEverywhere(ctx, allPods, dn, passwords[founder.name], suMeshBudget)

		journal := meshJournal(ctx, dn)
		for _, s := range sites[1:] {
			suCreate(ctx, s, suUser(name, dn, nil, secret))
			c := suExpectCondition(ctx, s, name, "PasswordInSync", metav1.ConditionFalse, suMeshBudget, "ForeignWriteRecent")
			sid := suSIDInMessage(c.Message)
			Expect(sidSite[sid]).To(Equal(founder.name),
				"site %s must name the founder's serverID as the foreign writer: %s", s.name, c.Message)
		}

		By(fmt.Sprintf("watching %s for a second write, poking every site every two minutes", suDivergeWatch))
		deadline := time.Now().Add(suDivergeWatch)
		for time.Now().Before(deadline) {
			pokeEverySite(ctx, name)
			time.Sleep(min(2*time.Minute, time.Until(deadline)))
		}
		for _, s := range sites {
			suWipeStatus(ctx, s, name)
		}
		suExpectCondition(ctx, founder, name, "PasswordInSync", metav1.ConditionTrue, suStepBudget, "InSync")
		for _, s := range sites[1:] {
			suExpectCondition(ctx, s, name, "PasswordInSync", metav1.ConditionFalse, suStepBudget, "ForeignWriteRecent")
		}

		writes := meshWrites(journal, meshJournal(ctx, dn))
		suReport("SlapdUser diverging Secrets: writes after the founder's", suFormatWrites(writes, sidSite))
		for site, n := range passwordWritesBySite(writes) {
			Expect(n).To(BeZero(), "site %s overwrote a password less than an hour old (%d writes)", site, n)
		}
		suBindsEverywhere(ctx, allPods, dn, passwords[founder.name], suStepBudget)
		for _, s := range sites[1:] {
			suRefusedEverywhere(ctx, allPods, dn, passwords[s.name])
		}
	}, NodeTimeout(30*time.Minute))

	// A race needs two sites to add before either sees the other's entry
	// replicated. One release of creations at every site was measured to leave
	// one writer, the others finding the entry already there. So each attempt
	// first parks the SlapdUser at every site behind a missing Secret
	// (SecretNotFound writes nothing), then creates the Secret and pokes at
	// every site at once, and attempts repeat on fresh DNs until the journals
	// show adds from more than one site. Whether it was provoked is recorded;
	// what is asserted, every attempt, is one entry with the same content on
	// every pod.
	It("leaves one entry with the same content on every pod after a creation race", Label("creation-race"), func(ctx SpecContext) {
		// The runner's clock against the nodes': the log window starts early,
		// and its readings are recorded, not asserted.
		logSince := time.Now().Add(-30 * time.Second)
		var attempts []string
		var dn, name string
		var writes []suJournalWrite
		for i := 1; i <= suRaceAttempts; i++ {
			name = fmt.Sprintf("svc-mesh-race-%d", i)
			secret := "slapduser-" + name
			dn = "cn=" + name + "," + ou
			pw := suPassword("race")
			journal := meshJournal(ctx, dn)

			By(fmt.Sprintf("attempt %d: parking %s at every site behind a missing Secret", i, name))
			for _, s := range sites {
				suCreate(ctx, s, suUser(name, dn, nil, secret))
			}
			expectEverySite(ctx, name, "PasswordInSync", metav1.ConditionFalse, "SecretNotFound")

			By(fmt.Sprintf("attempt %d: providing the Secret and poking at every site at once", i))
			Expect(suAtEverySite(sites, func(s suSite) error {
				if err := suPutSecret(ctx, s, secret, map[string]string{"password": pw}); err != nil {
					return err
				}
				return suPoke(ctx, s, name)
			})).To(Succeed())

			Eventually(ctx, func() error {
				prints := map[string][]string{}
				for _, p := range allPods {
					e, err := suReadEntry(p, dn, "objectClass", "cn", "userPassword", "entryCSN")
					if err != nil {
						return fmt.Errorf("%s: %w", p, err)
					}
					if e == nil {
						return fmt.Errorf("%s: absent", p)
					}
					fp := strings.Join([]string{
						strings.Join(suValues(e, "objectClass"), ","), strings.Join(suValues(e, "cn"), ","),
						strings.Join(suValues(e, "userPassword"), ","), e.GetAttributeValue("entryCSN"),
					}, " | ")
					prints[fp] = append(prints[fp], p.String())
				}
				if len(prints) != 1 {
					return fmt.Errorf("%d different versions of the entry: %v", len(prints), prints)
				}
				return nil
			}).WithTimeout(suMeshBudget).WithPolling(5*time.Second).Should(Succeed(),
				"attempt %d: one entry with the same content on every pod of every site", i)
			suBindsEverywhere(ctx, allPods, dn, pw, suStepBudget)

			writes = meshWrites(journal, meshJournal(ctx, dn))
			adders := map[string]bool{}
			for _, w := range writes {
				if w.reqType == "add" {
					adders[sidSite[w.sid]] = true
				}
			}
			attempts = append(attempts, fmt.Sprintf("attempt %d (%s): adds from %d site(s) %v", i, name, len(adders), adders))
			if len(adders) > 1 {
				break
			}
		}
		suReport("SlapdUser creation race: attempts", attempts)

		By("recording what the ADR leaves open, for the last attempt")
		uuids := make([]string, 0, len(allPods)+1)
		distinct := map[string]bool{}
		for _, p := range allPods {
			e, err := suReadEntry(p, dn, "entryUUID")
			Expect(err).NotTo(HaveOccurred())
			Expect(e).NotTo(BeNil(), "%s vanished from %s", dn, p)
			u := e.GetAttributeValue("entryUUID")
			distinct[u] = true
			uuids = append(uuids, fmt.Sprintf("%-28s entryUUID %s", p, u))
		}
		uuids = append(uuids, fmt.Sprintf("distinct entryUUIDs: %d", len(distinct)))
		suReport("SlapdUser creation race: entryUUID per pod", uuids)
		suReport("SlapdUser creation race: logged writes", suFormatWrites(writes, sidSite))

		var fallback []string
		for _, s := range sites {
			for _, p := range suReadWrite(sitePods[s.name]) {
				for _, needle := range []string{"delta-sync lost sync", "switching to REFRESH"} {
					n, err := suCountInLog(ctx, s.k8s, p.name, logSince, needle)
					if err != nil {
						fallback = append(fallback, fmt.Sprintf("%-28s %q: log unreadable: %v", p, needle, err))
						continue
					}
					fallback = append(fallback, fmt.Sprintf("%-28s %q: %d", p, needle, n))
				}
			}
		}
		suReport("SlapdUser creation race: delta-sync fallback lines since the first attempt", fallback)

		conds := make([]string, 0, len(sites))
		for _, s := range sites {
			su := suGet(ctx, s, name)
			conds = append(conds, fmt.Sprintf("%s: %s", s.name, suDescribeConditions(su)))
		}
		suReport("SlapdUser creation race: conditions by site", conds)
	}, NodeTimeout(30*time.Minute))
})

// suAtEverySite runs f for every site at once, released together.
func suAtEverySite(sites []suSite, f func(suSite) error) error {
	var wg sync.WaitGroup
	errs := make([]error, len(sites))
	start := make(chan struct{})
	for i, s := range sites {
		wg.Go(func() {
			<-start
			if err := f(s); err != nil {
				errs[i] = fmt.Errorf("%s: %w", s.name, err)
			}
		})
	}
	close(start)
	wg.Wait()
	return errors.Join(errs...)
}

// suExpectSameCSN waits until dn carries one entryCSN on every pod.
func suExpectSameCSN(ctx SpecContext, pods []suPod, dn string) {
	Eventually(ctx, func() error {
		byCSN := map[string][]string{}
		for _, p := range pods {
			e, err := suReadEntry(p, dn, "entryCSN")
			if err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
			csn := ""
			if e != nil {
				csn = e.GetAttributeValue("entryCSN")
			}
			byCSN[csn] = append(byCSN[csn], p.String())
		}
		if len(byCSN) != 1 {
			return fmt.Errorf("entryCSN differs between pods: %v", byCSN)
		}
		return nil
	}).WithTimeout(suMeshBudget).WithPolling(5*time.Second).Should(Succeed(),
		"%s must carry one entryCSN on every pod", dn)
}

var suSIDMessage = regexp.MustCompile(`serverID (\d+)`)

// suSIDInMessage is the serverID a ForeignWriteRecent message names; -1 when none.
func suSIDInMessage(msg string) int {
	m := suSIDMessage.FindStringSubmatch(msg)
	if m == nil {
		return -1
	}
	sid, err := strconv.Atoi(m[1])
	if err != nil {
		return -1
	}
	return sid
}

func suFormatWrites(writes []suJournalWrite, sidSite map[int]string) []string {
	lines := make([]string, 0, 1+len(writes))
	lines = append(lines, fmt.Sprintf("%d write(s)", len(writes)))
	sort.Slice(writes, func(i, j int) bool { return writes[i].csn < writes[j].csn })
	for _, w := range writes {
		lines = append(lines, fmt.Sprintf("%-6s csn %s sid %d (%s) password=%t",
			w.reqType, w.csn, w.sid, sidSite[w.sid], w.password))
	}
	return lines
}
