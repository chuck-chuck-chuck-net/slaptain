package controller

import (
	"context"
	"fmt"
	"maps"
	"net"
	"sort"
	"strings"
	"sync"

	"github.com/go-ldap/ldap/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The cn=config write guard (ADR-052): an experimental mitigation of slapd's
// pause behaviour. See SlapdClusterSpec.ConfigWriteGuard.

// monitorConnection is one entry under cn=Connections,cn=Monitor.
type monitorConnection struct {
	Mask    string // monitorConnectionMask: "w" while a thread waits to write
	Peer    string // monitorConnectionPeerAddress: "IP=<addr>:<port>"
	AuthzDN string // monitorConnectionAuthzDN
}

// vanishedWriters returns, sorted and once each, the peer addresses of the
// replication connections that wait to write ("w" in the mask) to an address
// no living peer has. Only connections bound as a node-local replication
// identity (cn=repl-<db>,cn=slaptain-auth, ADR-027) are judged: a slow
// application client is not a peer, and a live but slow peer holds a pause
// only for the one change being sent (syncprov sends one at a time).
func vanishedWriters(conns []monitorConnection, alive map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range conns {
		if !strings.Contains(c.Mask, "w") || !isReplicationIdentity(c.AuthzDN) {
			continue
		}
		ip := peerIP(c.Peer)
		if ip == "" || alive[ip] || seen[ip] {
			continue
		}
		seen[ip] = true
		out = append(out, ip)
	}
	sort.Strings(out)
	return out
}

// isReplicationIdentity reports whether dn is a node-local replication
// identity, cn=repl-<db>,cn=slaptain-auth.
func isReplicationIdentity(dn string) bool {
	d := strings.ToLower(strings.ReplaceAll(dn, " ", ""))
	return strings.HasPrefix(d, "cn=repl-") && strings.HasSuffix(d, ",cn=slaptain-auth")
}

// peerIP extracts the address from cn=Monitor's "IP=<addr>:<port>" (IPv6 in
// brackets); "" when it is not that shape.
func peerIP(peer string) string {
	rest, ok := strings.CutPrefix(peer, "IP=")
	if !ok {
		return ""
	}
	host, _, err := net.SplitHostPort(rest)
	if err != nil || net.ParseIP(host) == nil {
		return ""
	}
	return host
}

// errConfigWritesHeld is returned by a per-pod pass that skipped its
// cn=config writes because the guard holds them. Callers treat it like any
// other per-pod skip: the pod is retried on the next pass.
type errConfigWritesHeld struct {
	pod   string
	peers []string
}

func (e *errConfigWritesHeld) Error() string {
	return fmt.Sprintf("cn=config writes held on %s: replication connections wait to write to %s, "+
		"which no living peer has; writing now would pause slapd behind them (ADR-052)",
		e.pod, strings.Join(e.peers, ", "))
}

// readMonitorConnections lists cn=Connections,cn=Monitor on a connection
// bound as the config admin.
func readMonitorConnections(conn *ldap.Conn) ([]monitorConnection, error) {
	res, err := conn.Search(ldap.NewSearchRequest("cn=Connections,cn=Monitor",
		ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 10, false, "(objectClass=*)",
		[]string{"monitorConnectionMask", "monitorConnectionPeerAddress", "monitorConnectionAuthzDN"}, nil))
	if err != nil {
		return nil, err
	}
	out := make([]monitorConnection, 0, len(res.Entries))
	for _, e := range res.Entries {
		out = append(out, monitorConnection{
			Mask:    e.GetAttributeValue("monitorConnectionMask"),
			Peer:    e.GetAttributeValue("monitorConnectionPeerAddress"),
			AuthzDN: e.GetAttributeValue("monitorConnectionAuthzDN"),
		})
	}
	return out, nil
}

// livePeerAddresses is every address a replication peer of sc may connect
// from: the cluster's own pods (read-write and read-only, every pod IP and the
// replication-network IPs), and each external peer's discovered or declared
// provider addresses.
func livePeerAddresses(ctx context.Context, c client.Reader, sc *ldapv1alpha1.SlapdCluster) (map[string]bool, error) {
	alive := map[string]bool{}
	pods := &corev1.PodList{}
	if err := c.List(ctx, pods, client.InNamespace(sc.Namespace),
		client.MatchingLabels{LabelCluster: sc.Name}); err != nil {
		return nil, err
	}
	for _, p := range pods.Items {
		for _, ip := range p.Status.PodIPs {
			alive[ip.IP] = true
		}
	}
	for _, ip := range sc.Status.ReplicationNetworkIPs {
		alive[ip] = true
	}
	for _, ps := range sc.Status.ExternalPeerStatuses {
		for _, dp := range ps.DiscoveredProviders {
			alive[dp.Address] = true
		}
	}
	for _, ep := range sc.Spec.Replication.ExternalPeers {
		for _, a := range ep.PodAddresses {
			alive[a] = true
		}
	}
	return alive, nil
}

// checkConfigWrites is called on a connection bound as the config admin,
// before a pass writes cn=config on pod. It returns *errConfigWritesHeld when
// the guard holds the writes, and nil otherwise, including whenever the guard
// is off or its evidence cannot be read: an experimental mitigation fails
// open and never stops the operator on its own doubt.
func checkConfigWrites(ctx context.Context, c client.Reader, conn *ldap.Conn,
	sc *ldapv1alpha1.SlapdCluster, pod string) error {
	if !sc.Spec.ConfigWriteGuard.Enabled {
		return nil
	}
	log := logf.FromContext(ctx)
	conns, err := readMonitorConnections(conn)
	if err != nil {
		log.V(1).Info("config write guard: cn=Monitor unreadable, not holding", "pod", pod, "err", err)
		return nil
	}
	alive, err := livePeerAddresses(ctx, c, sc)
	if err != nil {
		log.V(1).Info("config write guard: peer addresses unreadable, not holding", "pod", pod, "err", err)
		return nil
	}
	if dead := vanishedWriters(conns, alive); len(dead) > 0 {
		if h, ok := ctx.Value(heldWritesKey{}).(*heldWrites); ok {
			h.record(pod, dead)
		}
		log.Info("config write guard: holding cn=config writes (ADR-052)", "pod", pod, "deadPeers", dead)
		return &errConfigWritesHeld{pod: pod, peers: dead}
	}
	return nil
}

// podFromHost is the pod name in a per-pod address, the first DNS label of
// "<pod>.<headless>.<ns>.svc.<domain>[:port]".
func podFromHost(host string) string {
	name, _, _ := strings.Cut(host, ".")
	name, _, _ = strings.Cut(name, ":")
	return name
}

// conditionConfigWritesHeld names the read-write pods whose cn=config writes
// the guard held this pass, and the dead peer addresses that held them. Present
// only while the guard is on.
const conditionConfigWritesHeld = "ConfigWritesHeld"

func configWritesHeldCondition(held map[string][]string) metav1.Condition {
	if len(held) == 0 {
		return metav1.Condition{Type: conditionConfigWritesHeld, Status: metav1.ConditionFalse,
			Reason: "NotHeld", Message: "no pod's cn=config writes were held this pass",
			LastTransitionTime: metav1.Now()}
	}
	pods := make([]string, 0, len(held))
	for p := range held {
		pods = append(pods, p)
	}
	sort.Strings(pods)
	parts := make([]string, 0, len(pods))
	for _, p := range pods {
		parts = append(parts, fmt.Sprintf("%s (waiting to write to %s)", p, strings.Join(held[p], ", ")))
	}
	return metav1.Condition{Type: conditionConfigWritesHeld, Status: metav1.ConditionTrue, Reason: "Held",
		LastTransitionTime: metav1.Now(),
		Message: "cn=config writes held on " + strings.Join(parts, "; ") +
			": replication connections wait to write to addresses no living peer has, and a write " +
			"now would pause slapd behind them; it lands once those connections are gone (ADR-052)"}
}

// heldWrites collects, for one reconcile pass, the pods whose writes the guard
// held and why. It travels in the context, so that every site that checks
// records into the same pass.
type heldWrites struct {
	mu   sync.Mutex
	pods map[string][]string
}

type heldWritesKey struct{}

func withHeldWrites(ctx context.Context) (context.Context, *heldWrites) {
	h := &heldWrites{pods: map[string][]string{}}
	return context.WithValue(ctx, heldWritesKey{}, h), h
}

func (h *heldWrites) record(pod string, peers []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pods[pod] = peers
}

func (h *heldWrites) snapshot() map[string][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string][]string, len(h.pods))
	maps.Copy(out, h.pods)
	return out
}
