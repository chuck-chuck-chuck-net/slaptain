package e2e_test

import (
	"fmt"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// Syncprov session log placement (ADR-022, ADR-056).
//
// Two assertions, one per half of the decision:
//
//	data DB      — on a delta-syncrepl database, the syncprov overlay carries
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
// is what every replicated cluster must carry. It reads the fixture database,
// which exists from the first pod start; a database added to a running pod
// gets the source only at that pod's next start (ADR-056 Consequences).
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

	// A database the operator created on a running pod gets its source when
	// the operator restarts that pod (ADR-056 decision 8), one pod at a time,
	// so on a fresh cluster this converges some minutes after the databases
	// reach Running. The budget is that convergence, not a retry for flakes.
	It("sources every RW pod's data database session log from its own journal", func(ctx SpecContext) {
		Eventually(ctx, func() error {
			for _, pod := range rwPods {
				if err := sessionlogSourceProblem(pod, dataSuffix, logSuffix, deltaSync); err != nil {
					return err
				}
			}
			return nil
		}).WithTimeout(12*time.Minute).WithPolling(10*time.Second).Should(Succeed(),
			"every RW pod's data database must take its session log from its own journal, "+
				"with no in-memory log beside it (ADR-056)")
	}, NodeTimeout(15*time.Minute))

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

// sessionlogSourceProblem reads one pod's data database syncprov overlay and
// says what is wrong with its session log, or nil: a delta-syncrepl database
// carries exactly one olcSpSessionlogSource naming its own journal and no
// olcSpSessionlog; a database without a journal carries neither.
func sessionlogSourceProblem(pod, dataSuffix, logSuffix string, deltaSync bool) error {
	conn, err := tryDialPodConfig(pod)
	if err != nil {
		return err
	}
	defer conn.Close()
	res, err := conn.Search(ldap.NewSearchRequest(
		"cn=config", ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 0, false,
		"(&(objectClass=olcMdbConfig)(olcSuffix="+ldap.EscapeFilter(dataSuffix)+"))",
		[]string{"dn"}, nil))
	if err != nil {
		return fmt.Errorf("pod %s: search for %s: %w", pod, dataSuffix, err)
	}
	if len(res.Entries) != 1 {
		return fmt.Errorf("pod %s: %d databases serve %s", pod, len(res.Entries), dataSuffix)
	}
	res, err = conn.Search(ldap.NewSearchRequest(
		res.Entries[0].DN, ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=olcSyncProvConfig)", []string{"olcSpSessionlogSource", "olcSpSessionlog"}, nil))
	if err != nil {
		return fmt.Errorf("pod %s: search the syncprov overlay: %w", pod, err)
	}
	if len(res.Entries) != 1 {
		return fmt.Errorf("pod %s: %d syncprov overlays on %s", pod, len(res.Entries), dataSuffix)
	}
	e := res.Entries[0]
	source := e.GetEqualFoldAttributeValues("olcSpSessionlogSource")
	inMemory := e.GetEqualFoldAttributeValues("olcSpSessionlog")
	switch {
	case len(inMemory) > 0:
		return fmt.Errorf("pod %s: %s carries the in-memory olcSpSessionlog %v", pod, e.DN, inMemory)
	case !deltaSync && len(source) > 0:
		return fmt.Errorf("pod %s: %s has no journal but carries olcSpSessionlogSource %v", pod, e.DN, source)
	case deltaSync && (len(source) != 1 || !strings.EqualFold(strings.TrimSpace(source[0]), logSuffix)):
		return fmt.Errorf("pod %s: %s olcSpSessionlogSource is %v, not its own journal %q", pod, e.DN, source, logSuffix)
	}
	return nil
}
