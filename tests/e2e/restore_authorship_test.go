package e2e_test

// ADR-036, amendment of 2026-12-02 ("Restore has the same hole"): a restored
// database is born read-only.
//
// An in-place restore at one site of a mesh loads an artifact into every RW
// pod there. Entries those pods wrote AFTER the artifact was taken are gone
// from all of them and survive only at the other sites. If a restored pod
// takes a write before they are back, its cookie claims it is current for its
// own serverID and no provider ever sends them: the loss of decision 1, made
// by a restore instead of a rebuild. Every local peer was restored too, so
// none of them can supply the entries; only the other sites can.
//
// So the local site is cut off from every other site while it is restored,
// using the lab's network fault hook (lab.yaml `faults:`, handed over by
// tests/e2e.sh). The cut is proven twice before the spec relies on it: in the
// data path, by the restored pods staying without the entries, and by the
// operator reporting every peer unreachable. Then a write is tried on the
// restored pod-0. With the
// restore stamp it is refused and the hold names the unreachable sites; once
// the cut is healed the entries come back. Without it the write lands and the
// entries never return.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

var _ = Describe("restore under a partition (ADR-036)",
	Label("restore", "restore-authorship", "authorship-gate"), func() {

		It("a restored site gets back the entries it wrote after the artifact, which only the other sites held",
			func(ctx SpecContext) {
				if os.Getenv("E2E_BACKUP") != "1" {
					Skip("needs the backup fixture (E2E_BACKUP=1)")
				}
				if os.Getenv("E2E_EXTERNAL_REPL") != "1" {
					Skip("needs a mesh: on a single site no copy outlives the restore")
				}
				cut, heal := networkFaults()
				if cut == nil {
					Skip("needs lab.yaml `faults:` (cutOff for the local site, and heal)")
				}
				remoteAddr := os.Getenv("E2E_REMOTE_LDAP_ADDR")
				Expect(remoteAddr).NotTo(BeEmpty(), "E2E_REMOTE_LDAP_ADDR must name a remote site")

				const (
					bucket     = "slaptain-backups"
					credSecret = "versitygw-creds"
				)
				endpoint := fmt.Sprintf("http://versitygw.%s.svc:7480", namespace)
				runID := fmt.Sprintf("%d", time.Now().Unix())
				backupName := "authorship-restore-" + runID
				restoreName := "authorship-restore-" + runID
				triggerDN := fmt.Sprintf("uid=authorship-%s-trigger,ou=People,%s", runID, baseDN)
				var ownDNs []string
				healed := false
				DeferCleanup(func(ctx SpecContext) {
					// The cut is shared lab state: undo it whatever happened.
					if !healed {
						runFault(ctx, "heal", heal)
					}
					_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdRestore{ObjectMeta: metav1.ObjectMeta{Name: restoreName, Namespace: namespace}})
					_ = crdClient.Delete(ctx, &ldapv1alpha1.SlapdBackup{ObjectMeta: metav1.ObjectMeta{Name: backupName, Namespace: namespace}})
					refreshLDAPConn()
					for _, dn := range append(ownDNs, triggerDN) {
						_ = ldapConn.Del(ldap.NewDelRequest(dn, nil))
					}
				})

				peers := peerNames(ctx)
				Expect(peers).NotTo(BeEmpty(), "the cluster declares no external peer")

				By("backing up " + dbCRName + ": the artifact the site is restored to")
				Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdBackup{
					ObjectMeta: metav1.ObjectMeta{Name: backupName, Namespace: namespace},
					Spec: ldapv1alpha1.SlapdBackupSpec{
						DatabaseRef: dbCRName,
						Storage: ldapv1alpha1.S3StorageSpec{
							Bucket: bucket, Endpoint: endpoint, Region: "us-east-1",
							CredentialsSecretName: credSecret,
						},
					},
				})).To(Succeed())
				Eventually(ctx, func() ldapv1alpha1.SlapdBackupPhase {
					b := &ldapv1alpha1.SlapdBackup{}
					if err := crdClient.Get(ctx, client.ObjectKey{Name: backupName, Namespace: namespace}, b); err != nil {
						return ""
					}
					return b.Status.Phase
				}).WithTimeout(5 * time.Minute).WithPolling(5 * time.Second).Should(Equal(ldapv1alpha1.BackupPhaseCompleted))

				By(fmt.Sprintf("writing %d entries on %s after the artifact", authored, podA))
				conn, err := dialAdmin(podA)
				Expect(err).NotTo(HaveOccurred())
				for i := range authored {
					ownDNs = append(ownDNs,
						addReplTestUser(conn, fmt.Sprintf("authorship-%s-%03d", runID, i), 62000+i))
				}
				conn.Close()

				By("waiting until a remote site holds all of them")
				Eventually(ctx, func() int { return countAt(remoteAddr, runID) }).
					WithTimeout(3*time.Minute).WithPolling(5*time.Second).Should(Equal(authored),
					"the remote site must hold every entry written after the artifact")

				By("restoring " + dbCRName + " in place, at this site only")
				Expect(crdClient.Create(ctx, &ldapv1alpha1.SlapdRestore{
					ObjectMeta: metav1.ObjectMeta{Name: restoreName, Namespace: namespace},
					Spec: ldapv1alpha1.SlapdRestoreSpec{
						DatabaseRef: dbCRName,
						Source:      ldapv1alpha1.RestoreSource{BackupRef: backupName},
					},
				})).To(Succeed())
				// The cut goes in once the restore machine has taken the request,
				// while the pods are going down: the machine takes a request only
				// for a Running database, and whether a cut-off site's database
				// stays Running depends on its peer discovery, which this spec is
				// not about.
				Eventually(ctx, func(g Gomega) {
					sc := &ldapv1alpha1.SlapdCluster{}
					g.Expect(crdClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "slapd"}, sc)).To(Succeed())
					g.Expect(sc.Status.Restore).NotTo(BeNil(), "the restore has not started")
				}).WithTimeout(3 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())

				By("cutting the local site off from every other site, while it is being restored")
				runFault(ctx, "cut", cut)

				awaitRestoreRequest(ctx, "slapd", dbCRName, restoreName, 0)
				Eventually(ctx, func() error {
					c, err := dialAdmin(podA)
					if err != nil {
						return err
					}
					c.Close()
					return nil
				}).WithTimeout(5*time.Minute).WithPolling(2*time.Second).Should(Succeed())

				By("checking every local pod lost the entries with the restore, and stays without them")
				// This is the proof the cut holds, in the data path: freshly
				// restored pods refresh from every reachable provider at once, so
				// a site that still reached a peer would get the entries back here.
				Consistently(ctx, func(g Gomega) {
					for _, pod := range rwPodNames(ctx, "slapd") {
						g.Expect(countOnPod(pod, runID)).To(Equal(0), "%s", pod)
					}
				}).WithTimeout(20*time.Second).WithPolling(5*time.Second).Should(Succeed(),
					"a restored pod holds entries written after the artifact: either the restore did not "+
						"replace its data or the cut is not in effect, and this spec cannot build the loss it needs")

				By("checking the operator itself reports every peer unreachable")
				Eventually(ctx, func(g Gomega) {
					states := peerStates(ctx, g)
					for _, p := range peers {
						g.Expect(states[p]).To(Equal(ldapv1alpha1.ReplicationUnreachable), "peer states: %v", states)
					}
				}).WithTimeout(4*time.Minute).WithPolling(10*time.Second).Should(Succeed())

				By(fmt.Sprintf("writing on %s the instant a write is accepted, for up to %s, with every peer cut off",
					podA, cutWindow))
				landedEarly, refused := tryTrigger(podA, triggerDN, cutWindow)
				GinkgoLogr.Info("trigger while cut off", "landed", landedEarly, "refusedSeen", refused)

				By("checking the operator reports " + podA + " held, waiting for the cut-off sites")
				Eventually(ctx, func(g Gomega) {
					hold := holdOf(ctx, g, dbCRName, podA)
					g.Expect(hold).NotTo(BeNil(), "%s not held in %s after the restore", podA, dbCRName)
					for _, p := range peers {
						g.Expect(hold.Missing).To(ContainElement(p), "hold: %+v", *hold)
					}
				}).WithTimeout(time.Minute).WithPolling(3*time.Second).Should(Succeed())

				By("healing the cut")
				runFault(ctx, "heal", heal)
				healed = true
				Eventually(ctx, func(g Gomega) {
					states := peerStates(ctx, g)
					for _, p := range peers {
						g.Expect(states[p]).NotTo(Equal(ldapv1alpha1.ReplicationUnreachable), "peer states: %v", states)
					}
				}).WithTimeout(6*time.Minute).WithPolling(10*time.Second).Should(Succeed())

				if !landedEarly {
					By("writing on " + podA + " until a write is accepted")
					landed, _ := tryTrigger(podA, triggerDN, 5*time.Minute)
					Expect(landed).To(BeTrue(), "%s must accept a write once its history is back", podA)
				}

				By("requiring every entry written after the artifact to come back on every local pod")
				for _, pod := range rwPodNames(ctx, "slapd") {
					var have int
					Eventually(ctx, func() int {
						have = countOnPod(pod, runID)
						return have
					}).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(Equal(authored),
						"%s came back holding %d of the %d entries written after the artifact, which the "+
							"other sites held. A write landed on %s before they arrived (landedWhileCut=%v), "+
							"so its cookie claimed its own serverID current and no provider sent the rest (ADR-036).",
						pod, have, authored, podA, landedEarly)
				}

				// The restore loaded every local read-write pod with offline
				// slapadd, which no journal logs: re-bootstrap them before the
				// cross-site wait, which then also covers the restarts' new
				// addresses (ADR-056 decision 8).
				rebootstrapFixturePods(ctx, rwPodNames(ctx, "slapd")...)

				waitForCrossSiteReplication(ctx, "the restore under a partition")
			}, NodeTimeout(30*time.Minute))
	})

// networkFaults returns the argv lists tests/e2e.sh hands over from lab.yaml
// `faults:`: the command that cuts the local site off from every other one,
// and the one that heals it. Both nil when the lab declares none.
func networkFaults() (cut, heal []string) {
	parse := func(name string) []string {
		raw := os.Getenv(name)
		if raw == "" {
			return nil
		}
		var argv []string
		Expect(json.Unmarshal([]byte(raw), &argv)).To(Succeed(), "%s is not a JSON list: %s", name, raw)
		Expect(argv).NotTo(BeEmpty(), "%s is an empty list", name)
		return argv
	}
	cut, heal = parse("E2E_FAULT_CUTOFF_LOCAL"), parse("E2E_FAULT_HEAL")
	if cut == nil || heal == nil {
		return nil, nil
	}
	return cut, heal
}

// runFault runs one fault command and fails the spec when it fails.
func runFault(ctx SpecContext, what string, argv []string) {
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // argv comes from the lab's own lab.yaml
	GinkgoLogr.Info("network fault", "what", what, "argv", strings.Join(argv, " "), "output", string(out))
	Expect(err).NotTo(HaveOccurred(), "network fault %q failed: %s", what, out)
}

// peerNames lists the external peers the local cluster declares.
func peerNames(ctx SpecContext) []string {
	var names []string
	for name := range peerStates(ctx, Default) {
		names = append(names, name)
	}
	return names
}

// peerStates is the operator's replication state per external peer.
func peerStates(ctx SpecContext, g Gomega) map[string]ldapv1alpha1.ExternalPeerReplicationState {
	sc := &ldapv1alpha1.SlapdCluster{}
	g.Expect(crdClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "slapd"}, sc)).To(Succeed())
	states := map[string]ldapv1alpha1.ExternalPeerReplicationState{}
	for _, ps := range sc.Status.ExternalPeerStatuses {
		states[ps.Name] = ps.ReplicationState
	}
	return states
}

// holdOf returns pod's hold in the SlapdDatabase named db, or nil.
func holdOf(ctx SpecContext, g Gomega, db, pod string) *ldapv1alpha1.AuthorshipHold {
	sd := &ldapv1alpha1.SlapdDatabase{}
	g.Expect(crdClient.Get(ctx, client.ObjectKey{Namespace: namespace, Name: db}, sd)).To(Succeed())
	for i := range sd.Status.AuthorshipHolds {
		if sd.Status.AuthorshipHolds[i].Pod == pod {
			return &sd.Status.AuthorshipHolds[i]
		}
	}
	return nil
}
