package e2e_test

import (
	"fmt"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// Syncprov session log placement (ADR-022, ADR-056).
//
// Two assertions, one per half of the decision:
//
//	data DB      — on a delta-syncrepl database, the syncprov overlay of every
//	               RW pod started after the database existed carries
//	               olcSpSessionlogSource naming the database's own journal and
//	               no olcSpSessionlog beside it (ADR-056: the init container
//	               sets it at every pod start). A database without a journal
//	               carries neither.
//	accesslog DB — the syncprov overlay on an *accesslog* database carries no
//	               sessionlog at all. This is the placement rule, not a detail:
//	               a successful replay there displaces the minCSN guard and
//	               trades a loud REFRESH_REQUIRED for silent under-replication.
//
// Ungated: it needs nothing beyond the standard fixture, and the state it checks
// is what every replicated cluster must carry. The operator creates the
// fixture database on running pods, so on a fresh fixture every pod predates
// it and gets the source only at its next restart (ADR-056 decision 8).
var _ = Describe("syncprov sessionlog", Label("sessionlog"), Ordered, func() {

	var (
		rwPods     []string
		dataSuffix string
		logSuffix  string
		deltaSync  bool
	)

	BeforeAll(func(ctx SpecContext) {
		By("reading the SlapdCluster and its database")
		sc := &ldapv1alpha1.SlapdCluster{}
		Expect(crdClient.Get(ctx, nsName(namespace, "slapd"), sc)).To(Succeed())
		if !sc.Spec.Replication.Enabled || sc.IsConsumerOnly() {
			Skip("cluster is not a syncrepl provider (replication disabled or consumer-only), " +
				"so its data DB carries no syncprov overlay to hold a sessionlog")
		}

		sd := &ldapv1alpha1.SlapdDatabase{}
		Expect(crdClient.Get(ctx, nsName(namespace, dbCRName), sd)).To(Succeed())
		dataSuffix = sd.Spec.Suffix
		Expect(dataSuffix).NotTo(BeEmpty())
		logSuffix = ldapv1alpha1.AccesslogSuffix(sd.Name)
		deltaSync = sd.DeltaSyncEnabled()

		Eventually(ctx, func() bool {
			return slapdDatabaseRunning(crdClient, namespace, dbCRName)
		}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(BeTrue(),
			"SlapdDatabase %s never reached Running", dbCRName)

		rwPods = rwPodNames(ctx, "slapd")
	}, NodeTimeout(7*time.Minute))

	// slapd cannot take a session log source live, so the init container sets
	// it at pod start, from the pod's own slapd.d. A pod whose init container
	// ran after the database's syncprov overlay existed must carry the source;
	// a pod that predates its database has none until its next restart, which
	// is the runbook's step, not the operator's (ADR-056 decision 8). Those are
	// named, not failed. When no pod is of the first kind (a fresh fixture,
	// where the operator creates the database on running pods), the named
	// pods are asserted instead to carry neither a source nor an in-memory
	// log, so the spec is never vacuous.
	It("sources the session log from the journal on every RW pod started after its database existed", func(ctx SpecContext) {
		var predating []sessionlogState
		after := 0
		for _, pod := range rwPods {
			By("inspecting cn=config on " + pod)
			st := readSessionlogState(ctx, pod, dataSuffix)
			Expect(st.inMemory).To(BeEmpty(),
				"pod %s: %s carries the in-memory olcSpSessionlog %v; a delta-syncrepl "+
					"database takes its session log from its journal, and nothing writes an "+
					"in-memory log (ADR-056)", pod, st.overlayDN, st.inMemory)
			if !deltaSync {
				Expect(st.source).To(BeEmpty(),
					"pod %s: %s has no journal, so it must carry no olcSpSessionlogSource", pod, st.overlayDN)
				continue
			}
			if !st.created.Before(st.initStarted) {
				fmt.Fprintf(GinkgoWriter, "pod %s predates %s: overlay created %s, init container started %s; "+
					"its session log source is set at its next restart (source now: %v)\n",
					pod, dataSuffix, st.created.UTC().Format(time.RFC3339), st.initStarted.UTC().Format(time.RFC3339), st.source)
				predating = append(predating, st)
				continue
			}
			after++
			Expect(st.source).To(HaveLen(1),
				"pod %s: its init container started %s, after %s's overlay was created %s, so it "+
					"must carry exactly one olcSpSessionlogSource; got %v",
				pod, st.initStarted.UTC().Format(time.RFC3339), dataSuffix, st.created.UTC().Format(time.RFC3339), st.source)
			Expect(strings.EqualFold(st.source[0], logSuffix)).To(BeTrue(),
				"pod %s: %s olcSpSessionlogSource is %q, not the database's own journal %q",
				pod, st.overlayDN, st.source[0], logSuffix)
		}
		if after > 0 || !deltaSync {
			return
		}
		By("no RW pod started after the database existed: asserting the not-yet-set state on all of them")
		for _, st := range predating {
			Expect(st.source).To(BeEmpty(),
				"pod %s predates %s, so nothing can have set its olcSpSessionlogSource live; got %v",
				st.pod, dataSuffix, st.source)
		}
	}, NodeTimeout(5*time.Minute))

	It("leaves the accesslog database's syncprov without a sessionlog", func(ctx SpecContext) {
		for _, pod := range rwPods {
			By("inspecting cn=config on " + pod)
			conn := dialPodConfigEventually(ctx, pod)

			logDB, ok := findMdb(observedMdbDatabases(conn), logSuffix)
			if !ok {
				conn.Close()
				Skip(fmt.Sprintf("pod %s has no accesslog DB %q — the database is not delta-sync",
					pod, logSuffix))
			}

			dn, values := syncprovAttr(conn, logDB.dn, "olcSpSessionlog")
			conn.Close()

			Expect(dn).NotTo(BeEmpty(),
				"pod %s: accesslog DB %q has no syncprov overlay", pod, logSuffix)
			Expect(values).To(BeEmpty(),
				"pod %s: %s must carry no olcSpSessionlog — on a log DB a successful "+
					"replay displaces the minCSN guard and under-replicates silently (ADR-022)",
				pod, dn)
		}
	}, NodeTimeout(5*time.Minute))

	// The ITS#9398 storm precondition, asserted at its cause rather than at its
	// symptom. A log DB's contextCSN is written only by a checkpoint or a clean
	// shutdown, while its minCSN is durable from the first write carrying a
	// serverID the log has not seen; an unclean stop in between is the fatal
	// state, permanently, for every consumer of that log.
	//
	// This is the assertion that turns every subsequent suite run into a data
	// point for the default. It is deliberately about the CONFIGURATION rather
	// than about storm lines: a run that happens not to storm proves nothing,
	// whereas a pod whose accesslog overlay has lost its checkpoint is exposed
	// whether or not this particular run was unlucky.
	It("gives the accesslog database's syncprov a checkpoint, on every RW pod", func(ctx SpecContext) {
		for _, pod := range rwPods {
			By("inspecting cn=config on " + pod)
			conn := dialPodConfigEventually(ctx, pod)

			logDB, ok := findMdb(observedMdbDatabases(conn), logSuffix)
			if !ok {
				conn.Close()
				Skip(fmt.Sprintf("pod %s has no accesslog DB %q — the database is not delta-sync",
					pod, logSuffix))
			}

			dn, values := syncprovAttr(conn, logDB.dn, "olcSpCheckpoint")
			conn.Close()

			Expect(dn).NotTo(BeEmpty(),
				"pod %s: accesslog DB %q has no syncprov overlay", pod, logSuffix)
			Expect(values).To(HaveLen(1),
				"pod %s: %s must carry exactly one olcSpCheckpoint — without it the log DB's "+
					"contextCSN is never written and an unclean stop leaves this pod refusing "+
					"every consumer forever (ITS#9398)", pod, dn)

			// chkops MUST be 1. Any larger value reopens the window between the
			// log entry's ADD and the minCSN modify that follows it, which is
			// exactly what the `100 5` control measured storming.
			fields := strings.Fields(values[0])
			Expect(fields).To(HaveLen(2), "pod %s: %s olcSpCheckpoint %q is not \"<ops> <minutes>\"",
				pod, dn, values[0])
			Expect(fields[0]).To(Equal("1"),
				"pod %s: %s olcSpCheckpoint is %q — the ops half must be 1. The checkpoint has to "+
					"fire on the log entry's own operation, so that contextCSN reaches disk before "+
					"minCSN gains the new serverID; a larger value reopens the window between two "+
					"adjacent operations", pod, dn, values[0])
		}
	}, NodeTimeout(5*time.Minute))
})

// syncprovAttr returns the DN of the syncprov overlay under dbDN and the values
// of one attribute on it (trimmed). An empty DN means there is no syncprov
// overlay.
func syncprovAttr(conn *ldap.Conn, dbDN, attr string) (string, []string) {
	res, err := conn.Search(ldap.NewSearchRequest(
		dbDN, ldap.ScopeSingleLevel, ldap.NeverDerefAliases,
		0, 0, false, "(objectClass=olcSyncProvConfig)",
		[]string{attr}, nil))
	Expect(err).NotTo(HaveOccurred(), "search syncprov overlay under %s", dbDN)
	if len(res.Entries) == 0 {
		return "", nil
	}
	var out []string
	for _, v := range res.Entries[0].GetEqualFoldAttributeValues(attr) {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return res.Entries[0].DN, out
}

// sessionlogState is one RW pod's view of a data database's session log: the
// syncprov overlay's createTimestamp and session log attributes in that pod's
// cn=config, and when that pod's init container started.
type sessionlogState struct {
	pod, overlayDN   string
	created          time.Time
	initStarted      time.Time
	source, inMemory []string
}

// readSessionlogState reads it. It fails the spec on anything it cannot read:
// an unreadable timestamp must not decide which assertion a pod gets.
func readSessionlogState(ctx SpecContext, pod, dataSuffix string) sessionlogState {
	p, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "get pod %s", pod)
	st := sessionlogState{pod: pod}
	for _, cs := range p.Status.InitContainerStatuses {
		if cs.State.Terminated != nil {
			st.initStarted = cs.State.Terminated.StartedAt.Time
		}
	}
	Expect(st.initStarted.IsZero()).To(BeFalse(), "pod %s: no finished init container", pod)

	conn := dialPodConfigEventually(ctx, pod)
	defer conn.Close()
	dataDB, ok := findMdb(observedMdbDatabases(conn), dataSuffix)
	Expect(ok).To(BeTrue(), "pod %s has no data database %q", pod, dataSuffix)
	res, err := conn.Search(ldap.NewSearchRequest(
		dataDB.dn, ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=olcSyncProvConfig)",
		[]string{"olcSpSessionlogSource", "olcSpSessionlog", "createTimestamp"}, nil))
	Expect(err).NotTo(HaveOccurred(), "pod %s: search the syncprov overlay under %s", pod, dataDB.dn)
	Expect(res.Entries).To(HaveLen(1), "pod %s: syncprov overlays under %s", pod, dataDB.dn)
	e := res.Entries[0]
	st.overlayDN = e.DN
	st.created, err = time.Parse("20060102150405Z", e.GetAttributeValue("createTimestamp"))
	Expect(err).NotTo(HaveOccurred(), "pod %s: createTimestamp of %s", pod, e.DN)
	for _, v := range e.GetEqualFoldAttributeValues("olcSpSessionlogSource") {
		if v = strings.TrimSpace(v); v != "" {
			st.source = append(st.source, v)
		}
	}
	for _, v := range e.GetEqualFoldAttributeValues("olcSpSessionlog") {
		if v = strings.TrimSpace(v); v != "" {
			st.inMemory = append(st.inMemory, v)
		}
	}
	return st
}
