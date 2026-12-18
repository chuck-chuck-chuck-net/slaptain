package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
	k8scli "github.com/chuck-chuck-chuck-net/slaptain/operator/internal/cli/k8s"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/suffixprobe"
)

// ── Flags ─────────────────────────────────────────────────────────────────────

var shortOutput bool

// ── JSON types ────────────────────────────────────────────────────────────────

type inspectJSON struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	// FormedAt is status.formedAt: when the operator first saw every desired
	// read-write pod Ready (ADR-061). Absent until the cluster formed.
	FormedAt *metav1.Time `json:"formedAt,omitempty"`
	Pods     []podJSON    `json:"pods"`
	// MeshRef / ExternalPeerSource / MeshNote describe where ExternalPeers
	// below came from, and are emitted ONLY for a cluster that references a
	// SlapdMesh (ADR-028 §4) — omitempty everywhere else, so a non-mesh
	// cluster's JSON is byte-identical to what it has always been.
	MeshRef            string             `json:"meshRef,omitempty"`
	ExternalPeerSource string             `json:"externalPeerSource,omitempty"`
	MeshNote           string             `json:"meshNote,omitempty"`
	ExternalPeers      []externalPeerInfo `json:"externalPeers,omitempty"`
	Checks             []checkResult      `json:"checks"`
	Summary            string             `json:"summary"`
}

type externalPeerInfo struct {
	Name         string   `json:"name"`
	URI          string   `json:"uri"`
	PodAddresses []string `json:"podAddresses,omitempty"`
	// DiscoveredProviders replaced the former discoveredAddresses list: a
	// discovery peer's pods are reported as (ordinal, address) pairs, in
	// ordinal order, because position in an address list was never an
	// identity (ADR-031).
	DiscoveredProviders []ldapv1alpha1.DiscoveredProvider `json:"discoveredProviders,omitempty"`
	ReplicasPerPeer     int32                             `json:"replicasPerPeer,omitempty"`
	// Connected is nil when not tested (Multus/discovery).
	Connected *bool  `json:"connected,omitempty"`
	LastError string `json:"lastError,omitempty"`
	// Multus is true for a podAddresses or discovery peer.
	Multus           bool   `json:"multus,omitempty"`
	ReplicationState string `json:"replicationState,omitempty"`
	LagSeconds       string `json:"lagSeconds,omitempty"`
}

type podJSON struct {
	Name           string   `json:"name"`
	Ready          bool     `json:"ready"`
	Phase          string   `json:"phase"`
	NamingContexts []string `json:"namingContexts,omitempty"`
	// ContextCSNBySuffix is keyed by data suffix: a contextCSN vector belongs
	// to ONE database (ADR-008 amendment 2026-09-14). Replaces the former flat
	// "contextCSN" array, which only ever carried the first suffix's vector.
	ContextCSNBySuffix map[string][]string `json:"contextCSNBySuffix,omitempty"`
	// SyncReplBySuffix and MultiProviderBySuffix are keyed by data suffix:
	// olcSyncRepl and olcMultiProvider live on ONE olcDatabase={N}mdb entry, so
	// a pod serving two databases has two of each. They replace the former flat
	// "syncRepl"/"multiProvider", which only ever carried the first data DB's.
	SyncReplBySuffix      map[string][]string `json:"syncReplBySuffix,omitempty"`
	MultiProviderBySuffix map[string]string   `json:"multiProviderBySuffix,omitempty"`
	ConfigQueryError      string              `json:"configQueryError,omitempty"`
	Error                 string              `json:"error,omitempty"`
}

type checkResult struct {
	Name   string `json:"name"`
	Status string `json:"status"` // checkPass, checkWarn or checkFail
	Detail string `json:"detail,omitempty"`
}

// A check's verdict, as reported in checkResult.Status.
const (
	checkPass = "pass"
	checkWarn = "warn"
	checkFail = "fail"
)

// attrContextCSN is the operational attribute every CSN check reads.
const attrContextCSN = "contextCSN"

// ── Internal pod state (shared by display + checks) ──────────────────────────

type podState struct {
	name           string
	ready          bool
	phase          string
	namingContexts []string
	// contextCSN is keyed by data suffix. A key present with an empty vector
	// means the pod serves that database but no contextCSN could be read.
	contextCSN map[string][]string
	// dbs is every olcMdbConfig entry this pod serves — data and accesslog
	// alike — with each data DB's accesslog overlay, syncrepl stanzas and
	// olcMultiProvider resolved onto it. It is the ONLY source for those: the
	// scalar syncRepl/multiProvider fields that used to sit here carried the
	// FIRST data DB's values, so every check and the whole display silently
	// reported on one database of however many the pod served (fixed
	// 2026-09-28, the counterpart of the ADR-008 CSN amendment).
	dbs []observedDB
	// suffixEntries is each data suffix's base entry as this pod shows it —
	// ordinary visibility, glue verdict (ManageDSAIT), entryUUID (ADR-025).
	suffixEntries []suffixObservation
	// logCSN is each accesslog database's minCSN/contextCSN, read as the
	// config admin — the ITS#9398 storm detector's evidence.
	logCSN      []logCSNReading
	configError string
	err         string
}

func (ps podState) toJSON() podJSON {
	return podJSON{
		Name:               ps.name,
		Ready:              ps.ready,
		Phase:              ps.phase,
		NamingContexts:     ps.namingContexts,
		ContextCSNBySuffix: ps.contextCSN,
		SyncReplBySuffix:   ps.syncReplBySuffix(),
		MultiProviderBySuffix: func() map[string]string {
			out := map[string]string{}
			for _, db := range ps.dataDBs() {
				if db.MultiProvider != "" {
					out[db.Suffix] = db.MultiProvider
				}
			}
			if len(out) == 0 {
				return nil
			}
			return out
		}(),
		ConfigQueryError: ps.configError,
		Error:            ps.err,
	}
}

// ── Command ───────────────────────────────────────────────────────────────────

var inspectCmd = &cobra.Command{
	Use:          "inspect [name]",
	Short:        "Inspect and verify a SlapdCluster",
	SilenceUsage: true,
	Long: `Query each pod's LDAP instance and run consistency checks.

Shows per-pod detail (namingContexts, contextCSN, syncRepl, multiProvider)
followed by automated verification checks (replica counts, CSN convergence,
topology correctness, etc.).

Use --short to show only the checks summary (for CI/pipelines).
Exits non-zero if any check fails.`,
	Args:              cobra.MaximumNArgs(1),
	RunE:              runInspect,
	ValidArgsFunction: completeSlapdClusterNames,
}

func init() {
	rootCmd.AddCommand(inspectCmd)
	inspectCmd.Flags().BoolVar(&shortOutput, "short", false, "show only checks summary, skip per-pod detail")
}

func runInspect(cmd *cobra.Command, args []string) error {
	ctx := context.Background()
	k8sClient, coreClient, config, ns, err := initClient()
	if err != nil {
		return err
	}

	targets, err := resolveTargets(ctx, k8sClient, args, ns)
	if err != nil {
		return err
	}

	var jsonResults []inspectJSON
	hasFail := false

	for i, key := range targets {
		sc := &ldapv1alpha1.SlapdCluster{}
		if err := k8sClient.Get(ctx, key, sc); err != nil {
			if _, werr := fmt.Fprintf(cmd.ErrOrStderr(), "Error fetching %s/%s: %v\n",
				key.Namespace, key.Name, err); werr != nil {
				return werr
			}
			continue
		}

		// A mesh-driven cluster's cross-site wiring exists nowhere in its own
		// spec: the operator derives it in memory and never writes it back
		// (ADR-028 §4, MESH-PLAN Phase 4). Recover the resolved peer set from
		// what the operator published BEFORE any check reads
		// spec.replication.externalPeers — otherwise every cross-site check
		// silently degrades to "this cluster has no peers", which is the one
		// answer a mesh debugging session must never be given.
		peers := applyResolvedPeers(sc)

		configPW, _ := readSecretKey(ctx, coreClient, key.Namespace, sc.Name+"-config-password", "root-password")

		// SlapdDatabase CRs are the intent side of the per-database accesslog
		// checks (ADR-019): which databases exist, and which use delta-syncrepl.
		dbs, err := clusterDatabases(ctx, k8sClient, sc)
		if err != nil {
			if _, werr := fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %v\n", err); werr != nil {
				return werr
			}
		}

		result := inspectAndVerify(ctx, coreClient, config, sc, dbs, configPW, peers)

		if jsonOutput {
			jsonResults = append(jsonResults, result)
		} else {
			if i > 0 {
				fmt.Println()
			}
			printInspectResult(result)
		}

		for _, c := range result.Checks {
			if c.Status == checkFail {
				hasFail = true
			}
		}
	}

	if jsonOutput {
		out, _ := json.MarshalIndent(jsonResults, "", "  ")
		fmt.Println(string(out))
	}

	if hasFail {
		return fmt.Errorf("verification failed")
	}
	return nil
}

// ── Core logic ────────────────────────────────────────────────────────────────

func inspectAndVerify(
	ctx context.Context, coreClient kubernetes.Interface, config *rest.Config, sc *ldapv1alpha1.SlapdCluster,
	dbs []dbIdentity, configPW string, peers peerResolution,
) inspectJSON {
	result := inspectJSON{
		Name:      sc.Name,
		Namespace: sc.Namespace,
		FormedAt:  sc.Status.FormedAt,
	}
	if peers.Source != peerSourceSpec {
		result.MeshRef = peers.MeshRef
		result.ExternalPeerSource = string(peers.Source)
		result.MeshNote = peers.Note
	}

	// Gather state from all pods (one port-forward + LDAP session per pod)
	rwNames := podNames(sc.Name, sc.Spec.Replicas)
	rwPods := make([]podState, 0, len(rwNames))
	roNames := roPodNames(sc.Name, sc.Spec.ReadReplicas)
	roPods := make([]podState, 0, len(roNames))

	for _, pn := range rwNames {
		if !jsonOutput && !shortOutput {
			fmt.Fprintf(os.Stderr, "  Inspecting %s...\n", pn)
		}
		ps := gatherPodStateWithTimeout(ctx, coreClient, config, sc, pn, configPW)
		rwPods = append(rwPods, ps)
		result.Pods = append(result.Pods, ps.toJSON())
	}
	for _, pn := range roNames {
		if !jsonOutput && !shortOutput {
			fmt.Fprintf(os.Stderr, "  Inspecting %s...\n", pn)
		}
		ps := gatherPodStateWithTimeout(ctx, coreClient, config, sc, pn, configPW)
		roPods = append(roPods, ps)
		result.Pods = append(result.Pods, ps.toJSON())
	}

	// Populate external peer info
	for _, ep := range sc.Spec.Replication.ExternalPeers {
		epi := externalPeerInfo{Name: ep.Name}
		if ep.Discovery != nil {
			epi.Multus = true
		} else if len(ep.PodAddresses) > 0 {
			epi.Multus = true
			epi.PodAddresses = ep.PodAddresses
		} else {
			epi.URI = ep.URI
		}
		// Look up status entry for this peer.
		for _, eps := range sc.Status.ExternalPeerStatuses {
			if eps.Name != ep.Name {
				continue
			}
			c := eps.Connected
			epi.Connected = &c
			epi.LastError = eps.LastError
			epi.DiscoveredProviders = eps.DiscoveredProviders
			epi.ReplicationState = string(eps.ReplicationState)
			epi.LagSeconds = eps.LagSeconds
			break
		}
		// Set URI display for Multus/discovery modes.
		rpp := int32(1)
		if ep.ReplicasPerPeer != nil && *ep.ReplicasPerPeer > 1 {
			rpp = *ep.ReplicasPerPeer
		}
		epi.ReplicasPerPeer = rpp
		fanout := ""
		if ep.Discovery != nil {
			n := int32(len(epi.DiscoveredProviders))
			if n > 0 && rpp > 1 {
				selected := min(rpp, n)
				fanout = fmt.Sprintf(", rpp=%d/%d", selected, n)
			}
			if n > 0 {
				epi.URI = fmt.Sprintf("pods %s via discovery%s",
					providerOrdinalList(epi.DiscoveredProviders), fanout)
			} else {
				epi.URI = "discovery (no providers yet)"
			}
		} else if len(ep.PodAddresses) > 0 {
			n := int32(len(ep.PodAddresses))
			if rpp > 1 {
				selected := min(rpp, n)
				fanout = fmt.Sprintf(", rpp=%d/%d", selected, n)
			}
			epi.URI = fmt.Sprintf("%d pod(s) via Multus%s", len(ep.PodAddresses), fanout)
		}
		result.ExternalPeers = append(result.ExternalPeers, epi)
	}

	// Run checks against gathered state
	result.Checks = runChecks(sc, dbs, rwPods, roPods)

	// The mesh-resolution verdict goes FIRST, and only for a mesh-driven
	// cluster, so a non-mesh cluster's check list is byte-identical. It leads
	// because every cross-site check below is only as trustworthy as the peer
	// set it ran against.
	if peers.Source != peerSourceSpec {
		result.Checks = append([]checkResult{meshResolutionCheck(peers)}, result.Checks...)
	}

	pass, warn, fail := 0, 0, 0
	for _, c := range result.Checks {
		switch c.Status {
		case checkPass:
			pass++
		case checkWarn:
			warn++
		case checkFail:
			fail++
		}
	}
	result.Summary = fmt.Sprintf("%d passed, %d warnings, %d failed", pass, warn, fail)

	return result
}

// ── Pod state gathering ───────────────────────────────────────────────────────

const perPodTimeout = 15 * time.Second

// gatherPodStateWithTimeout wraps gatherPodState with a hard timeout.
// The SPDY port-forward dialer doesn't respect context cancellation,
// so we run the gather in a goroutine and abandon it if it takes too long.
func gatherPodStateWithTimeout(
	ctx context.Context, coreClient kubernetes.Interface, config *rest.Config, sc *ldapv1alpha1.SlapdCluster, podName,
	configPW string,
) podState {
	// Quick check: if the pod isn't ready, skip without starting a goroutine
	pod, err := coreClient.CoreV1().Pods(sc.Namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return podState{name: podName, err: fmt.Sprintf("pod not found: %v", err)}
	}
	if !isPodReady(pod) {
		return podState{name: podName, phase: string(pod.Status.Phase), err: "pod not ready"}
	}

	ch := make(chan podState, 1)
	go func() {
		ch <- gatherPodState(ctx, coreClient, config, sc, podName, configPW)
	}()

	select {
	case ps := <-ch:
		return ps
	case <-time.After(perPodTimeout):
		return podState{
			name:  podName,
			phase: string(pod.Status.Phase),
			ready: true,
			err:   fmt.Sprintf("timed out after %s (pod ready but LDAP unresponsive)", perPodTimeout),
		}
	}
}

// closeLDAP ends a session whose reads are complete. The observations are
// already in hand, so a failed close changes no verdict; it is reported on
// stderr (never stdout, which may carry --json) rather than swallowed.
func closeLDAP(conn *ldap.Conn, what string) {
	if err := conn.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "⚠ close %s: %v\n", what, err)
	}
}

func gatherPodState(
	ctx context.Context, coreClient kubernetes.Interface, config *rest.Config, sc *ldapv1alpha1.SlapdCluster, podName,
	configPW string,
) podState {
	ps := podState{name: podName}

	pod, err := coreClient.CoreV1().Pods(sc.Namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		ps.err = fmt.Sprintf("pod not found: %v", err)
		return ps
	}
	ps.phase = string(pod.Status.Phase)
	ps.ready = isPodReady(pod)

	if !ps.ready {
		ps.err = "pod not ready"
		return ps
	}

	// Per-pod timeout to avoid hanging on unresponsive pods
	podCtx, podCancel := context.WithTimeout(ctx, perPodTimeout)
	defer podCancel()

	localPort, cancel, err := k8scli.PortForward(podCtx, coreClient, config, sc.Namespace, podName, 1024)
	if err != nil {
		ps.err = fmt.Sprintf("port-forward: %v", err)
		return ps
	}
	defer cancel()

	addr := fmt.Sprintf("localhost:%d", localPort)

	dialer := net.Dialer{Timeout: 5 * time.Second}
	netConn, err := dialer.DialContext(podCtx, "tcp", addr)
	if err != nil {
		ps.err = fmt.Sprintf("LDAP dial: %v", err)
		return ps
	}
	conn := ldap.NewConn(netConn, false)
	conn.Start()
	if err != nil {
		ps.err = fmt.Sprintf("LDAP dial: %v", err)
		return ps
	}
	defer closeLDAP(conn, "LDAP session to "+podName)

	// rootDSE (anonymous)
	rootDSE, err := conn.Search(ldap.NewSearchRequest(
		"", ldap.ScopeBaseObject, ldap.NeverDerefAliases, 0, 5, false,
		"(objectClass=*)", []string{"namingContexts"}, nil,
	))
	if err == nil && len(rootDSE.Entries) > 0 {
		ps.namingContexts = rootDSE.Entries[0].GetEqualFoldAttributeValues("namingContexts")
	}

	// Per-data-suffix probes, anonymous. EVERY data suffix: a contextCSN
	// vector belongs to one database (ADR-008 amendment 2026-09-14), so
	// reading one suffix's vector and reporting it as the pod's leaves every
	// other database unexamined — which is what this did until the suffix
	// axis was added.
	//
	//  - contextCSN, keyed by suffix. The key is recorded even when the read
	//    yields nothing, so "this pod holds the database but no contextCSN
	//    could be read" stays distinguishable from "this pod does not hold
	//    the database" — the check needs that difference.
	//  - suffix-entry health (ADR-025): ordinary base search first (a real
	//    entry is visible, a glue is not), then ManageDSAIT (RFC 3296) when
	//    hidden, which reveals glue entries (slapd hides them at the
	//    frontend, not via ACLs). Per-pod DISAGREEMENT is the check's signal,
	//    so an ACL that hides the entry uniformly only downgrades it to warn.
	ps.contextCSN = map[string][]string{}
	for _, nc := range ps.namingContexts {
		if strings.HasPrefix(strings.ToLower(nc), "cn=") {
			continue // accesslog / internal DBs: journals, no seed identity of their own
		}
		var csns []string
		csnResult, err := conn.Search(ldap.NewSearchRequest(
			nc, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 0, 5, false,
			"(objectClass=*)", []string{attrContextCSN}, nil,
		))
		if err == nil && len(csnResult.Entries) > 0 {
			csns = csnResult.Entries[0].GetEqualFoldAttributeValues(attrContextCSN)
		}
		ps.contextCSN[nc] = csns

		ps.suffixEntries = append(ps.suffixEntries, suffixprobe.Probe(conn, nc))
	}

	// cn=config (config admin bind)
	if configPW == "" {
		if sc.Spec.Replication.Enabled {
			ps.configError = "config password not available"
		}
	} else {
		configConn, err := bindConfigAdmin(addr, sc.Spec.LDAP.TLS.Enabled, configPW)
		if err != nil {
			ps.configError = fmt.Sprintf("cn=config bind failed: %v", err)
		} else {
			defer closeLDAP(configConn, "cn=config session to "+podName)
			// minCSN/contextCSN of every accesslog database (ITS#9398).
			// The log DBs grant read to the replication identity alone
			// and have the config admin as rootDN (ADR-020), so this is
			// the bind that can see them.
			for _, nc := range ps.namingContexts {
				if !isAnyAccesslogSuffix(nc) {
					continue
				}
				r := logCSNReading{Pod: ps.name, Log: nc}
				res, err := configConn.Search(ldap.NewSearchRequest(
					nc, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 0, 5, false,
					"(objectClass=*)", []string{"minCSN", attrContextCSN}, nil,
				))
				switch {
				case err != nil:
					r.Err = err.Error()
				case len(res.Entries) == 0:
					r.Err = "no entry"
				default:
					r.MinCSN = res.Entries[0].GetEqualFoldAttributeValues("minCSN")
					r.ContextCSN = res.Entries[0].GetEqualFoldAttributeValues(attrContextCSN)
				}
				ps.logCSN = append(ps.logCSN, r)
			}

			// Search for all olcMdbConfig entries to find syncRepl/multiProvider
			dbResult, err := configConn.Search(ldap.NewSearchRequest(
				"cn=config", ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 0, false,
				"(objectClass=olcMdbConfig)",
				[]string{"olcSuffix", "olcSyncRepl", "olcMultiProvider", "olcDbDirectory"}, nil,
			))
			if err != nil {
				ps.configError = fmt.Sprintf("cn=config search: %v", err)
			} else {
				for _, entry := range dbResult.Entries {
					suffix := ""
					if vals := entry.GetEqualFoldAttributeValues("olcSuffix"); len(vals) > 0 {
						suffix = vals[0]
					}
					ps.dbs = append(ps.dbs, observedDB{
						DN:            entry.DN,
						Suffix:        suffix,
						Dir:           entry.GetEqualFoldAttributeValue("olcDbDirectory"),
						SyncRepl:      redactCredentialsAll(entry.GetEqualFoldAttributeValues("olcSyncRepl")),
						MultiProvider: entry.GetEqualFoldAttributeValue("olcMultiProvider"),
					})
				}
				// Resolve each data DB's accesslog overlay onto it. The
				// overlay hangs under the database it logs, and slapd's {N}
				// ordering prefix makes its own RDN unpredictable, so it is
				// attributed by parent DN (ADR-019 R5: olcAccessLogDB must
				// agree with logbase and the log's olcSuffix).
				ovResult, err := configConn.Search(ldap.NewSearchRequest(
					"cn=config", ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 0, 0, false,
					"(objectClass=olcAccessLogConfig)", []string{"olcAccessLogDB"}, nil,
				))
				if err != nil {
					ps.configError = fmt.Sprintf("cn=config accesslog overlay search: %v", err)
				} else {
					for _, ov := range ovResult.Entries {
						logDB := ov.GetEqualFoldAttributeValue("olcAccessLogDB")
						for i := range ps.dbs {
							if dnHasParent(ov.DN, ps.dbs[i].DN) {
								ps.dbs[i].AccessLogDB = logDB
								break
							}
						}
					}
				}
			}
		}
	}

	ps.logCSN = readLogCSNs(ps.name, ps.namingContexts, ps.logCSN, ps.configError)
	return ps
}

// ── Consistency checks ────────────────────────────────────────────────────────

func runChecks(sc *ldapv1alpha1.SlapdCluster, dbs []dbIdentity, rwPods, roPods []podState) []checkResult {
	checks := replicaCountChecks(sc)
	checks = append(checks, podReadinessCheck(rwPods, roPods))

	// Remaining checks require replication
	if !sc.Spec.Replication.Enabled {
		return checks
	}

	// ── namingContexts + per-database accesslog consistency (ADR-019) ──
	rwStates := accesslogStates(rwPods, false)
	roStates := accesslogStates(roPods, true)
	allStates := append(rwStates, roStates...)
	checks = append(checks,
		checkNamingContexts(dbs, allStates),
		checkAccesslogConsistency(dbs, allStates, externalPeerNeedles(sc)),
	)

	// ── Suffix-entry health: glue detection + entryUUID agreement (ADR-025) ──
	// RW and RO pods alike: a consumer that initial-synced from a glued
	// provider replicates the glue (measured live 2026-09-13).
	suffixPods := append(append([]podState{}, rwPods...), roPods...)
	checks = append(checks,
		checkSuffixVisibility(dbs, suffixPods),
		checkSuffixUUIDAgreement(dbs, suffixPods),
	)

	// ── contextCSN convergence, per database ──
	// The verdict lives in a pure seam (csncheck.go) keyed by suffix: a
	// contextCSN vector belongs to one database on one pod (ADR-008 amendment
	// 2026-09-14), so the check reports per database and the cluster verdict
	// is the worst of them.
	allPods := append(rwPods, roPods...)
	var csnReadings []csnPodReading
	for _, ps := range allPods {
		if ps.err != "" {
			continue // unreachable pods are pod-readiness's problem
		}
		csnReadings = append(csnReadings, csnPodReading{Pod: ps.name, BySuffix: ps.contextCSN})
	}
	checks = append(checks, checkCSNConvergence(csnReadings))

	// ── ITS#9398: accesslog minCSN sids tracked in contextCSN ──
	// RW pods only: read-only replicas carry no accesslog.
	var logReadings []logCSNReading
	for _, ps := range rwPods {
		if ps.err != "" {
			continue // unreachable pods are pod-readiness's problem
		}
		logReadings = append(logReadings, ps.logCSN...)
	}
	checks = append(checks, checkAccesslogMinCSN(logReadings))

	// ── syncRepl stanza count ──
	expectedRW := int(sc.Spec.Replicas-1) + expectedExternalStanzas(sc)
	expectedRO := int(sc.Spec.Replicas)

	// The four checks below judge PER DATABASE (syncreplcheck.go). They used to
	// read whichever data DB came first out of cn=config and report its verdict
	// as the pod's — so on a two-database cluster they covered db1 and were
	// blind to db2, rid-uniqueness most damagingly of all, since a RID
	// collision is BETWEEN databases by nature.
	// Ahead of every check that reads cn=config, because it explains them.
	checks = append(checks, checkConfigReadable(configReadFailures(rwPods, roPods)))

	readings := syncreplReadings(rwPods, roPods)
	checks = append(checks, checkSyncreplStanzaCount(dbs, readings, expectedRW, expectedRO))
	checks = append(checks, checkSyncreplSkipSelf(readings, sc.Name+"-headless"))
	if sc.Spec.Replicas > 1 {
		checks = append(checks, checkMultiProviderPerDB(dbs, readings))
	}
	checks = append(checks, checkRIDUniqueness(readings))

	if len(sc.Spec.Replication.ExternalPeers) > 0 {
		checks = append(checks, externalPeerChecks(sc)...)
		checks = append(checks, externalStanzaCheck(sc, dbs, rwPods))
		if c, ok := crossSiteCSNCheck(sc); ok {
			checks = append(checks, c)
		}
	}

	return checks
}

// replicaCountChecks compares ready replicas with the spec, for the RW fleet
// and — when there is one — the read-only fleet.
func replicaCountChecks(sc *ldapv1alpha1.SlapdCluster) []checkResult {
	var checks []checkResult
	if sc.Status.ReadyReplicas == sc.Spec.Replicas {
		checks = append(checks, checkResult{Name: "rw-replica-count", Status: checkPass,
			Detail: fmt.Sprintf("%d/%d ready", sc.Status.ReadyReplicas, sc.Spec.Replicas)})
	} else {
		checks = append(checks, checkResult{Name: "rw-replica-count", Status: checkFail,
			Detail: fmt.Sprintf("%d/%d ready (want %d)", sc.Status.ReadyReplicas, sc.Status.Replicas, sc.Spec.Replicas)})
	}
	if sc.Spec.ReadReplicas > 0 {
		if sc.Status.ReadOnlyReadyReplicas == sc.Spec.ReadReplicas {
			checks = append(checks, checkResult{Name: "ro-replica-count", Status: checkPass,
				Detail: fmt.Sprintf("%d/%d ready", sc.Status.ReadOnlyReadyReplicas, sc.Spec.ReadReplicas)})
		} else {
			checks = append(checks, checkResult{Name: "ro-replica-count", Status: checkFail,
				Detail: fmt.Sprintf("%d/%d ready (want %d)",
					sc.Status.ReadOnlyReadyReplicas, sc.Status.ReadOnlyReplicas, sc.Spec.ReadReplicas)})
		}
	}
	return checks
}

// podReadinessCheck names every pod, RW or RO, that is not running and ready.
func podReadinessCheck(rwPods, roPods []podState) checkResult {
	var notReady []string
	for _, ps := range append(rwPods, roPods...) {
		if !ps.ready {
			notReady = append(notReady, ps.name)
		}
	}
	if len(notReady) == 0 {
		return checkResult{Name: "pod-readiness", Status: checkPass, Detail: "all pods running and ready"}
	}
	return checkResult{Name: "pod-readiness", Status: checkFail,
		Detail: fmt.Sprintf("not ready: %s", strings.Join(notReady, ", "))}
}

// formationLine renders status.formedAt for the header. It is information,
// not a check: having formed once says nothing about the cluster now, and not
// having formed yet is what a new cluster is (ADR-061).
func formationLine(formedAt *metav1.Time) string {
	if formedAt == nil {
		return "not yet formed"
	}
	return "formed " + formedAt.UTC().Format(time.RFC3339)
}

// expectedExternalStanzas is how many cross-site stanzas each RW pod should
// carry per database: one per URI-mode ExternalPeer, and min(replicasPerPeer,
// len(addresses)) per podAddresses or discovery peer.
func expectedExternalStanzas(sc *ldapv1alpha1.SlapdCluster) int {
	n := 0
	for _, ep := range sc.Spec.Replication.ExternalPeers {
		var addrCount int
		if ep.Discovery != nil {
			for _, eps := range sc.Status.ExternalPeerStatuses {
				if eps.Name == ep.Name {
					addrCount = len(eps.DiscoveredProviders)
					break
				}
			}
		} else if len(ep.PodAddresses) > 0 {
			addrCount = len(ep.PodAddresses)
		} else {
			n++
			continue
		}
		if addrCount == 0 {
			continue
		}
		rpp := 1
		if ep.ReplicasPerPeer != nil && int(*ep.ReplicasPerPeer) > 1 {
			rpp = int(*ep.ReplicasPerPeer)
		}
		n += min(rpp, addrCount)
	}
	return n
}

// configReadFailures lists the reachable pods whose cn=config could not be read.
func configReadFailures(rwPods, roPods []podState) []configReadFailure {
	var failures []configReadFailure
	for _, ps := range append(append([]podState{}, rwPods...), roPods...) {
		if ps.err == "" && ps.configError != "" {
			failures = append(failures, configReadFailure{Pod: ps.name, Err: ps.configError})
		}
	}
	return failures
}

// externalPeersCheck is the name the external peer connectivity checks report under.
const externalPeersCheck = "external-peers"

// externalPeerChecks reports external peer connectivity. Peers using
// podAddresses or discovery are on a replication network that the operator
// (and slctl) cannot reach directly, so only URI-based peers are checked for
// connectivity; discovery peers report what was discovered.
func externalPeerChecks(sc *ldapv1alpha1.SlapdCluster) []checkResult {
	var uriPeerCount, multusPeerCount, discoveryPeerCount int
	for _, ep := range sc.Spec.Replication.ExternalPeers {
		if ep.Discovery != nil {
			discoveryPeerCount++
		} else if len(ep.PodAddresses) > 0 {
			multusPeerCount++
		} else if ep.URI != "" {
			uriPeerCount++
		}
	}

	var checks []checkResult
	if uriPeerCount > 0 {
		checks = append(checks, uriPeerConnectivityCheck(sc, uriPeerCount))
	}
	if discoveryPeerCount > 0 {
		checks = append(checks, discoveryPeersCheck(sc, discoveryPeerCount))
	}
	if multusPeerCount > 0 && uriPeerCount == 0 && discoveryPeerCount == 0 {
		checks = append(checks, checkResult{Name: externalPeersCheck, Status: checkPass,
			Detail: fmt.Sprintf("all %d external peers use Multus podAddresses (connectivity not testable from operator)",
				multusPeerCount)})
	}
	return checks
}

// uriPeerConnectivityCheck reports every URI peer the operator saw disconnected.
func uriPeerConnectivityCheck(sc *ldapv1alpha1.SlapdCluster, uriPeerCount int) checkResult {
	var epIssues []string
	for _, ep := range sc.Status.ExternalPeerStatuses {
		if len(ep.DiscoveredProviders) > 0 {
			continue // discovery peer — skip connectivity check
		}
		if !ep.Connected {
			detail := ep.Name + ": disconnected"
			if ep.LastError != "" {
				detail += " (" + ep.LastError + ")"
			}
			epIssues = append(epIssues, detail)
		}
	}
	if len(epIssues) == 0 {
		return checkResult{Name: externalPeersCheck, Status: checkPass,
			Detail: fmt.Sprintf("all %d URI peers connected", uriPeerCount)}
	}
	return checkResult{Name: externalPeersCheck, Status: checkFail, Detail: strings.Join(epIssues, "; ")}
}

// discoveryPeersCheck reports, per discovery peer, which remote pods were found.
func discoveryPeersCheck(sc *ldapv1alpha1.SlapdCluster, discoveryPeerCount int) checkResult {
	var details []string
	for _, ep := range sc.Spec.Replication.ExternalPeers {
		if ep.Discovery == nil {
			continue
		}
		for _, eps := range sc.Status.ExternalPeerStatuses {
			if eps.Name == ep.Name {
				if len(eps.DiscoveredProviders) > 0 {
					details = append(details, fmt.Sprintf("%s: pod(s) %s discovered",
						ep.Name, providerOrdinalList(eps.DiscoveredProviders)))
				} else {
					details = append(details, fmt.Sprintf("%s: no providers discovered",
						ep.Name))
				}
				break
			}
		}
	}
	// Do not name a transport here: peer discovery is used by BOTH
	// pod-routed (ADR-016) and multus (ADR-007), and which one is in
	// play is spec.replication.network.mode, not the peer shape. This
	// line used to claim "Multus" for every discovery peer, which was
	// simply wrong on a pod-routed mesh.
	return checkResult{Name: externalPeersCheck, Status: checkPass,
		Detail: fmt.Sprintf("all %d peers resolved by discovery (%s)",
			discoveryPeerCount, strings.Join(details, ", "))}
}

// externalPeerNeedlesFor is what a stanza must contain to point at ep: its
// URI (single-endpoint), its podAddresses (static Multus), or its
// DiscoveredProviders (discovery mode, from status).
func externalPeerNeedlesFor(sc *ldapv1alpha1.SlapdCluster, ep ldapv1alpha1.ExternalPeer) []string {
	if ep.Discovery != nil {
		for _, eps := range sc.Status.ExternalPeerStatuses {
			if eps.Name == ep.Name {
				return providerAddressList(eps.DiscoveredProviders)
			}
		}
		return nil
	}
	if len(ep.PodAddresses) > 0 {
		return ep.PodAddresses
	}
	if ep.URI != "" {
		return []string{ep.URI}
	}
	return nil
}

// externalStanzaCheck verifies that, on each RW pod, every replicated database
// carries at least one stanza for every ExternalPeer.
func externalStanzaCheck(sc *ldapv1alpha1.SlapdCluster, dbs []dbIdentity, rwPods []podState) checkResult {
	evaluated := false
	var issues []string
	for _, ep := range sc.Spec.Replication.ExternalPeers {
		needles := externalPeerNeedlesFor(sc, ep)

		// Per database: a peer is reached from EVERY replicated database,
		// each with its own stanza (its own ridSegment, its own logbase —
		// ADR-003, ADR-019 R9). Reading one database's stanzas here meant a
		// database whose cross-site wiring was missing entirely reported
		// clean as long as another database's was present.
		for _, ps := range rwPods {
			// Same rule as everywhere else here: no readable cn=config is
			// no evidence, not a missing stanza.
			if ps.err != "" || ps.configError != "" {
				continue
			}
			evaluated = true
			bySuffix := ps.syncReplBySuffix()
			for _, db := range replicatedDBs(dbs) {
				if !anyStanzaContains(bySuffix[db.Suffix], needles) {
					issues = append(issues,
						fmt.Sprintf("%s/%s: missing stanza for %s", ps.name, db.Suffix, ep.Name))
				}
			}
		}
	}
	switch {
	case !evaluated:
		return notEvaluated("external-syncrepl")
	case len(issues) == 0:
		return checkResult{Name: "external-syncrepl", Status: checkPass,
			Detail: fmt.Sprintf("every replicated database on every RW pod has stanzas for all %d external peers",
				len(sc.Spec.Replication.ExternalPeers))}
	default:
		return checkResult{Name: "external-syncrepl", Status: checkFail, Detail: strings.Join(issues, "; ")}
	}
}

// anyStanzaContains reports whether any stanza contains any needle.
func anyStanzaContains(stanzas, needles []string) bool {
	for _, sr := range stanzas {
		for _, needle := range needles {
			if strings.Contains(sr, needle) {
				return true
			}
		}
	}
	return false
}

// crossSiteCSNCheck summarises the operator's per-peer CSN verdicts. ok is
// false when no peer has reported one yet, and then there is no check to show.
// Lagging (data is flowing, just delayed) and PartiallyVerified warn;
// Unreachable (can't reach remote pods) fails.
func crossSiteCSNCheck(sc *ldapv1alpha1.SlapdCluster) (c checkResult, ok bool) {
	var csnIssues []string
	anyCSNData := false
	for _, eps := range sc.Status.ExternalPeerStatuses {
		switch eps.ReplicationState {
		case ldapv1alpha1.ReplicationSynced:
			anyCSNData = true
		case ldapv1alpha1.ReplicationLagging:
			anyCSNData = true
			detail := eps.Name + ": Lagging"
			if eps.LagSeconds != "" {
				detail += fmt.Sprintf(" (%ss)", eps.LagSeconds)
			}
			csnIssues = append(csnIssues, detail)
		case ldapv1alpha1.ReplicationPartiallyVerified:
			// The peer answered, and everything that could be read is
			// current — but at least one database yielded no evidence.
			// Surfaced rather than swallowed: a state nobody renders is a
			// state that silently reads as healthy.
			anyCSNData = true
			detail := eps.Name + ": PartiallyVerified"
			if eps.LastError != "" {
				detail += " (" + eps.LastError + ")"
			}
			csnIssues = append(csnIssues, detail)
		case ldapv1alpha1.ReplicationUnreachable:
			anyCSNData = true
			csnIssues = append(csnIssues, eps.Name+": Unreachable")
		}
	}
	if !anyCSNData {
		return checkResult{}, false
	}
	if len(csnIssues) == 0 {
		return checkResult{Name: "cross-site-csn", Status: checkPass, Detail: "all external peers report Synced"}, true
	}
	status := checkWarn
	for _, issue := range csnIssues {
		if strings.Contains(issue, string(ldapv1alpha1.ReplicationUnreachable)) {
			status = checkFail
			break
		}
	}
	return checkResult{Name: "cross-site-csn", Status: status, Detail: strings.Join(csnIssues, "; ")}, true
}

// ── Output ────────────────────────────────────────────────────────────────────

func printInspectResult(result inspectJSON) {
	fmt.Printf("SlapdCluster: %s/%s\n", result.Namespace, result.Name)
	fmt.Printf("Formation:    %s\n", formationLine(result.FormedAt))
	// Where the external peer set came from, for a mesh-driven cluster only —
	// a non-mesh cluster's output is unchanged. It sits above the separator
	// because it qualifies everything that follows.
	if result.ExternalPeerSource != "" {
		fmt.Printf("Mesh:         %s", result.MeshRef)
		if result.ExternalPeerSource != string(peerSourceMesh) {
			fmt.Print("  (UNRESOLVED)")
		}
		fmt.Println()
		for _, line := range wrapNote(result.MeshNote, 76) {
			fmt.Printf("  %s\n", line)
		}
	}
	printSeparator()

	if !shortOutput {
		for _, pod := range result.Pods {
			printPodDetail(pod, result.ExternalPeers)
		}
		printExternalPeers(result.ExternalPeers)
		fmt.Println()
	}

	// Always print checks
	fmt.Println("Checks:")
	for _, c := range result.Checks {
		var symbol string
		switch c.Status {
		case checkPass:
			symbol = "OK"
		case checkWarn:
			symbol = "WARN"
		case checkFail:
			symbol = "FAIL"
		}
		fmt.Printf("  [%-4s] %-24s %s\n", symbol, c.Name, c.Detail)
	}

	fmt.Printf("\n%s\n", result.Summary)
}

// printPodDetail prints one pod's section of the long inspect output.
func printPodDetail(pod podJSON, peers []externalPeerInfo) {
	fmt.Printf("\n  Pod: %s  [%s", pod.Name, pod.Phase)
	if pod.Ready {
		fmt.Print(", ready")
	}
	fmt.Println("]")

	if pod.Error != "" {
		fmt.Printf("    Error: %s\n", pod.Error)
		return
	}

	if len(pod.NamingContexts) > 0 {
		fmt.Printf("    namingContexts: %s\n", strings.Join(pod.NamingContexts, ", "))
	}

	// One section per database: two databases' vectors differ by
	// construction, so an unlabelled list of CSNs invites exactly the
	// cross-database comparison ADR-008 rules out.
	for _, suffix := range sortedKeys(pod.ContextCSNBySuffix) {
		csns := pod.ContextCSNBySuffix[suffix]
		if len(csns) == 0 {
			fmt.Printf("    contextCSN (%s): none readable\n", suffix)
			continue
		}
		fmt.Printf("    contextCSN (%s):\n", suffix)
		for _, csn := range csns {
			fmt.Printf("      %s\n", csn)
		}
	}

	// Per data suffix, matching the contextCSN block above:
	// olcSyncRepl lives on one olcDatabase={N}mdb entry, so a pod
	// serving two databases has two independent stanza sets. This used
	// to print the first one and label it as the pod's.
	for _, suffix := range sortedKeysOf(pod.SyncReplBySuffix) {
		inCluster, crossSite := classifyStanzas(pod.SyncReplBySuffix[suffix], peers)
		if len(inCluster) > 0 {
			fmt.Printf("    syncRepl (%s, in-cluster):\n", suffix)
			for _, sr := range inCluster {
				fmt.Printf("      %s\n", sr)
			}
		}
		if len(crossSite) > 0 {
			fmt.Printf("    syncRepl (%s, cross-site):\n", suffix)
			for _, sr := range crossSite {
				fmt.Printf("      %s\n", sr)
			}
		}
	}
	for _, suffix := range sortedKeysOfString(pod.MultiProviderBySuffix) {
		fmt.Printf("    multiProvider (%s): %s\n", suffix, pod.MultiProviderBySuffix[suffix])
	}
	if pod.ConfigQueryError != "" {
		fmt.Printf("    cn=config:    %s\n", pod.ConfigQueryError)
	}
}

// classifyStanzas splits stanzas into in-cluster and cross-site, the latter
// labelled with the peer they point at. A stanza is cross-site when it
// contains the peer's URI (NodePort), one of its podAddresses (static
// Multus) or one of its DiscoveredProviders (discovery mode). Both lists are
// truncated for display.
func classifyStanzas(stanzas []string, peers []externalPeerInfo) (inCluster, crossSite []string) {
	for _, sr := range stanzas {
		if peer, ok := stanzaPeer(sr, peers); ok {
			if len(sr) > 100 {
				sr = sr[:100] + "..."
			}
			crossSite = append(crossSite, fmt.Sprintf("[%s] ", peer)+sr)
			continue
		}
		if len(sr) > 120 {
			sr = sr[:120] + "..."
		}
		inCluster = append(inCluster, sr)
	}
	return inCluster, crossSite
}

// stanzaPeer names the first external peer the stanza points at.
func stanzaPeer(sr string, peers []externalPeerInfo) (string, bool) {
	for _, ep := range peers {
		var needles []string
		if len(ep.DiscoveredProviders) > 0 {
			needles = providerAddressList(ep.DiscoveredProviders)
		} else if ep.Multus {
			needles = ep.PodAddresses
		} else {
			needles = []string{ep.URI}
		}
		for _, needle := range needles {
			if needle != "" && strings.Contains(sr, needle) {
				return ep.Name, true
			}
		}
	}
	return "", false
}

// printExternalPeers prints the external peers summary, if there are any.
func printExternalPeers(peers []externalPeerInfo) {
	if len(peers) == 0 {
		return
	}
	fmt.Println("\n  External Peers:")
	for _, ep := range peers {
		if replStr := externalPeerReplication(ep); replStr != "" {
			fmt.Printf("    %-20s %s  %s\n", ep.Name, ep.URI, replStr)
		} else {
			fmt.Printf("    %-20s %s\n", ep.Name, ep.URI)
		}
	}
}

// externalPeerReplication renders a peer's replication state for the
// summary, or "" when there is nothing to say.
func externalPeerReplication(ep externalPeerInfo) string {
	var replStr string
	switch ep.ReplicationState {
	case string(ldapv1alpha1.ReplicationSynced):
		replStr = string(ldapv1alpha1.ReplicationSynced)
	case string(ldapv1alpha1.ReplicationLagging):
		if ep.LagSeconds != "" {
			replStr = fmt.Sprintf("Lagging (%ss)", ep.LagSeconds)
		} else {
			replStr = string(ldapv1alpha1.ReplicationLagging)
		}
	case string(ldapv1alpha1.ReplicationPartiallyVerified):
		replStr = string(ldapv1alpha1.ReplicationPartiallyVerified)
		if ep.LastError != "" {
			replStr += " (" + ep.LastError + ")"
		}
	case string(ldapv1alpha1.ReplicationUnreachable):
		replStr = string(ldapv1alpha1.ReplicationUnreachable)
		if ep.LastError != "" {
			replStr += " (" + ep.LastError + ")"
		}
	default:
		if ep.Connected != nil && !*ep.Connected {
			replStr = "disconnected"
			if ep.LastError != "" {
				replStr += " (" + ep.LastError + ")"
			}
		}
	}
	return replStr
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func readSecretKey(ctx context.Context, coreClient kubernetes.Interface, ns, secretName, key string) (string, error) {
	secret, err := coreClient.CoreV1().Secrets(ns).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	val, ok := secret.Data[key]
	if !ok {
		return "", fmt.Errorf("key %q not found in secret %s", key, secretName)
	}
	return strings.TrimSpace(string(val)), nil
}

func isPodReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func normalizeCSN(csns []string) string {
	sorted := make([]string, len(csns))
	copy(sorted, csns)
	sort.Strings(sorted)
	return strings.Join(sorted, "|")
}

func uniqueStrings(ss []string) []string {
	seen := make(map[string]bool)
	var result []string
	for _, s := range ss {
		if !seen[s] {
			seen[s] = true
			result = append(result, s)
		}
	}
	return result
}

// parseCSNTime extracts the timestamp from a contextCSN value.
// Format: YYYYMMDDHHMMSS.µsZ#count#serverID#modcount
func parseCSNTime(csn string) (time.Time, error) {
	// Take everything before the first '#'
	parts := strings.SplitN(csn, "#", 2)
	if len(parts) == 0 {
		return time.Time{}, fmt.Errorf("invalid CSN: %s", csn)
	}
	ts := strings.TrimSuffix(parts[0], "Z")
	return time.Parse("20060102150405.000000", ts)
}

// NOTE: there is deliberately no "first data suffix" helper any more. A
// cluster has as many data suffixes as it has SlapdDatabase CRs, and every
// per-database quantity (contextCSN, the ADR-025 suffix probe, accesslog
// layout) must be gathered for all of them. Picking the first one is what
// made this file's CSN check blind to db2 for 19 days.

// formatDuration produces a human-friendly duration string.
func formatDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%.1fm", d.Minutes())
	default:
		return fmt.Sprintf("%.1fh", d.Hours())
	}
}

// ── Per-database accesslog plumbing (ADR-019) ─────────────────────────────────

// clusterDatabases reduces the cluster's SlapdDatabase CRs to the intent the
// accesslog checks verify against. WantLog mirrors the operator's own gating:
// the cluster needs an accesslog at all (NeedsAccesslog — false for a
// single-pod cluster with no external peers, and for a consumer-only one) and
// this database uses delta-syncrepl.
func clusterDatabases(
	ctx context.Context, k8sClient client.Client, sc *ldapv1alpha1.SlapdCluster,
) ([]dbIdentity, error) {
	list := &ldapv1alpha1.SlapdDatabaseList{}
	if err := k8sClient.List(ctx, list, client.InNamespace(sc.Namespace)); err != nil {
		return nil, fmt.Errorf("list SlapdDatabases in %s: %w", sc.Namespace, err)
	}
	var out []dbIdentity
	for i := range list.Items {
		sd := &list.Items[i]
		if sd.Spec.ClusterRef != sc.Name {
			continue
		}
		out = append(out, dbIdentity{
			Name:            sd.Name,
			Suffix:          sd.Spec.Suffix,
			WantLog:         sc.NeedsAccesslog() && sd.DeltaSyncEnabled(),
			ExternalLogBase: ldapv1alpha1.ExternalLogBase(sd),
			// Mirrors the operator's own gate on writing stanzas at all
			// (slapddatabase_controller.go step 10).
			Replicated: sc.Spec.Replication.Enabled && sd.ReplicationEnabled(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// accesslogStates projects gathered pod state onto the pure checks' input.
// A pod that could not be reached is marked Skip: pod-readiness reports it, and
// the accesslog checks must not turn an unreachable pod into a config verdict.
func accesslogStates(pods []podState, ro bool) []podAccesslogState {
	out := make([]podAccesslogState, 0, len(pods))
	for _, ps := range pods {
		out = append(out, podAccesslogState{
			Name: ps.name,
			RO:   ro,
			// Same rule as syncreplReadings: a pod whose cn=config could not be
			// read has no databases to compare, and counting it as "0 pairs,
			// all consistent" is a vacuous pass.
			Skip:           ps.err != "" || ps.configError != "",
			NamingContexts: ps.namingContexts,
			DBs:            ps.dbs,
		})
	}
	return out
}

// meshResolutionCheck turns the peer-set provenance into a check, so the fact
// that a mesh could not be resolved reaches CI and the exit code rather than
// only a human reading the header.
//
// It FAILS on an unresolved mesh. The alternative — a warning — was rejected:
// when the operator is not deriving the wiring, every cross-site check below
// ran against an unknown or stale peer set, so a green run would be a false
// all-clear on exactly the question the tool was reached for.
func meshResolutionCheck(peers peerResolution) checkResult {
	if !peers.OK() {
		return checkResult{
			Name:   "mesh-resolution",
			Status: checkFail,
			Detail: peers.Note,
		}
	}
	return checkResult{
		Name:   "mesh-resolution",
		Status: checkPass,
		Detail: fmt.Sprintf("%d external peer(s) derived from SlapdMesh %q",
			len(peers.Peers), peers.MeshRef),
	}
}

// externalPeerNeedles returns the strings that identify a cross-site syncrepl
// stanza — the peer's URI, its static Multus podAddresses, or its discovered
// addresses. Same match the per-pod display uses to label stanzas cross-site.
func externalPeerNeedles(sc *ldapv1alpha1.SlapdCluster) []string {
	var needles []string
	for _, ep := range sc.Spec.Replication.ExternalPeers {
		switch {
		case ep.Discovery != nil:
			for _, eps := range sc.Status.ExternalPeerStatuses {
				if eps.Name == ep.Name {
					needles = append(needles, providerAddressList(eps.DiscoveredProviders)...)
					break
				}
			}
		case len(ep.PodAddresses) > 0:
			needles = append(needles, ep.PodAddresses...)
		case ep.URI != "":
			needles = append(needles, ep.URI)
		}
	}
	return needles
}

// dnHasParent reports whether child is a direct-or-deeper descendant of parent,
// case-insensitively — DN comparison in cn=config is case-insensitive.
func dnHasParent(child, parent string) bool {
	return len(child) > len(parent)+1 &&
		strings.EqualFold(child[len(child)-len(parent):], parent) &&
		child[len(child)-len(parent)-1] == ','
}

// dataDBs is the pod's DATA databases — every olcMdbConfig entry whose suffix
// is not a cn=… internal one (the accesslog databases, and the node-local auth
// database of ADR-027). Sorted by suffix so output is stable between runs.
func (ps podState) dataDBs() []observedDB {
	var out []observedDB
	for _, db := range ps.dbs {
		if strings.HasPrefix(db.Suffix, "cn=") {
			continue
		}
		out = append(out, db)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Suffix < out[j].Suffix })
	return out
}

// syncReplBySuffix projects the pod's data databases onto the per-suffix map
// the checks and the JSON output consume.
func (ps podState) syncReplBySuffix() map[string][]string {
	out := map[string][]string{}
	for _, db := range ps.dataDBs() {
		if len(db.SyncRepl) > 0 {
			out[db.Suffix] = db.SyncRepl
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// syncreplReadings projects gathered pod state onto the pure checks' input.
// Unreachable pods are dropped: pod-readiness reports them, and a pod that
// could not be queried must not become a config verdict.
func syncreplReadings(rwPods, roPods []podState) []syncreplPodReading {
	var out []syncreplPodReading
	add := func(pods []podState, ro bool) {
		for _, ps := range pods {
			// An unreachable pod contributes nothing (pod-readiness reports
			// it), and neither does one whose cn=config refused the bind: there
			// is no evidence there, and a check that treats "could not look" as
			// "found nothing" reports a configuration defect that does not
			// exist. cn-config-readable is what reports the bind failure.
			if ps.err != "" || ps.configError != "" {
				continue
			}
			bySuffix := map[string]syncreplDBReading{}
			for _, db := range ps.dataDBs() {
				bySuffix[db.Suffix] = syncreplDBReading{
					Stanzas:       db.SyncRepl,
					MultiProvider: db.MultiProvider,
				}
			}
			out = append(out, syncreplPodReading{Pod: ps.name, RO: ro, BySuffix: bySuffix})
		}
	}
	add(rwPods, false)
	add(roPods, true)
	return out
}

// sortedKeysOf and sortedKeysOfString keep per-database output in a stable
// order, so two runs differ only where the cluster does.
func sortedKeysOf(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedKeysOfString(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// providerAddressList flattens discovered providers to their addresses, for
// the checks that match a stanza's provider= against what discovery found.
func providerAddressList(providers []ldapv1alpha1.DiscoveredProvider) []string {
	out := make([]string, 0, len(providers))
	for _, p := range providers {
		out = append(out, p.Address)
	}
	return out
}
