package e2e_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// A slapd that crashes is restarted by the kubelet in place, comes back on its
// own, and looks healthy by the time anything looks again; what the suite used
// to see was a symptom minutes later (CSNsDiverged). So the suite fails as soon
// as any slapd container in the test namespace has restarted: once at the end
// of BeforeSuite (a crash during bring-up), after every spec, and in
// AfterSuite. Every pod with a container named "slapd" counts, which covers the
// read-write and read-only fleets and any further cluster a spec creates
// (slapd-restore). A pod that was deleted and recreated has a new UID and is
// judged against zero restarts, as a new container starts at zero.
//
// A spec that restarts the slapd container on purpose (not by deleting the
// pod) carries this label; its restarts are logged, not failed.
const restartsSlapdLabel = "restarts-slapd"

// slapdRestartsSeen holds the restart count already accounted for, per pod
// UID; nil until BeforeSuite has run the first check.
var (
	slapdRestartsSeen  map[types.UID]int32
	slapdRestartsSince string
)

var _ = AfterEach(func(ctx SpecContext) {
	if slapdRestartsSeen == nil {
		return
	}
	r := CurrentSpecReport()
	checkSlapdRestarts(ctx, "spec "+r.FullText(), slices.Contains(r.Labels(), restartsSlapdLabel))
})

// slapdRestart is one slapd container whose restart count went up.
type slapdRestart struct {
	pod          string
	uid          types.UID
	before, now  int32
	lastTerminal string
}

// checkSlapdRestarts fails the current node when any slapd container in the
// namespace restarted since the previous check, unless exempt, and records the
// counts as the new baseline either way. checkpoint names what ran since the
// previous check, for the message.
func checkSlapdRestarts(ctx context.Context, checkpoint string, exempt bool) {
	pods, err := k8sClient.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		// Not a restart: say so rather than read an unreadable list as "none".
		Fail(fmt.Sprintf("slapd restart check after %s: listing pods: %v", checkpoint, err))
	}
	seen := map[types.UID]int32{}
	var restarted []slapdRestart
	for _, p := range pods.Items {
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name != "slapd" {
				continue
			}
			seen[p.UID] = cs.RestartCount
			if before := slapdRestartsSeen[p.UID]; cs.RestartCount > before {
				r := slapdRestart{pod: p.Name, uid: p.UID, before: before, now: cs.RestartCount, lastTerminal: "last termination not recorded"}
				if t := cs.LastTerminationState.Terminated; t != nil {
					r.lastTerminal = fmt.Sprintf("last exit %d (%s, signal %d) at %s",
						t.ExitCode, t.Reason, t.Signal, t.FinishedAt.UTC().Format(time.RFC3339))
				}
				restarted = append(restarted, r)
			}
		}
	}
	since := slapdRestartsSince
	slapdRestartsSeen, slapdRestartsSince = seen, checkpoint
	if len(restarted) == 0 {
		return
	}

	var b strings.Builder
	names := make([]string, 0, len(restarted))
	for _, r := range restarted {
		names = append(names, r.pod)
	}
	verb := "slapd container restarted"
	if exempt {
		verb = "slapd container restarted (expected: spec is labelled " + restartsSlapdLabel + ")"
	}
	fmt.Fprintf(&b, "%s on %s during %s", verb, strings.Join(names, ", "), checkpoint)
	if since != "" {
		fmt.Fprintf(&b, " (counted since %s)", since)
	}
	b.WriteString("\n")
	for _, r := range restarted {
		fmt.Fprintf(&b, "  %s (uid %s): restarts %d -> %d, %s\n", r.pod, r.uid, r.before, r.now, r.lastTerminal)
	}
	if exempt {
		fmt.Fprint(GinkgoWriter, b.String())
		return
	}
	fmt.Fprintf(&b, "  slapd logs, the crashed container's included: %s", saveSlapdLogs(ctx, "slapd-restart", names))
	Fail(b.String())
}
