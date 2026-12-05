package controller

import (
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ADR-052: the cn=config write guard holds a pod's writes while a replication
// connection waits to write to an address no living peer has. A live peer that
// is merely slow also shows the w, and must not hold anything: a pause waits
// only for the one change being sent to it.
func TestVanishedWriters(t *testing.T) {
	const (
		maskWaiting = "rwx"
		repl        = "cn=repl-example-db,cn=slaptain-auth"
		repl2       = "CN=Repl-Example-DB2,cn=slaptain-auth"
		dead        = "192.0.2.66"
		live        = "198.51.100.30"
	)
	alive := map[string]bool{live: true, "192.0.2.91": true, "2001:db8::5": true}
	cases := []struct {
		name  string
		conns []monitorConnection
		want  []string
	}{
		{"nothing waits", []monitorConnection{{Mask: "rx", Peer: "IP=" + dead + ":4592", AuthzDN: repl}}, nil},
		{"a live peer waiting is not held",
			[]monitorConnection{{Mask: maskWaiting, Peer: "IP=" + live + ":35632", AuthzDN: repl}}, nil},
		{"a vanished peer waiting is held",
			[]monitorConnection{{Mask: maskWaiting, Peer: "IP=" + dead + ":45920", AuthzDN: repl}}, []string{dead}},
		{"the identity matches case-insensitively",
			[]monitorConnection{{Mask: "wx", Peer: "IP=" + dead + ":1", AuthzDN: repl2}}, []string{dead}},
		{"an application client is never judged",
			[]monitorConnection{{Mask: maskWaiting, Peer: "IP=" + dead + ":1", AuthzDN: "cn=app,dc=example,dc=org"}}, nil},
		{"the config admin is never judged",
			[]monitorConnection{{Mask: maskWaiting, Peer: "IP=" + dead + ":1", AuthzDN: "cn=admin,cn=config"}}, nil},
		{"an IPv6 peer parses",
			[]monitorConnection{{Mask: "rw", Peer: "IP=[2001:db8::9]:1025", AuthzDN: repl},
				{Mask: "rw", Peer: "IP=[2001:db8::5]:1025", AuthzDN: repl}}, []string{"2001:db8::9"}},
		{"several connections to one dead peer report it once, sorted",
			[]monitorConnection{
				{Mask: maskWaiting, Peer: "IP=203.0.113.9:2", AuthzDN: repl},
				{Mask: maskWaiting, Peer: "IP=" + dead + ":1", AuthzDN: repl},
				{Mask: maskWaiting, Peer: "IP=" + dead + ":2", AuthzDN: repl2},
			}, []string{dead, "203.0.113.9"}}, // sorted as text
		{"an unreadable peer address is never held",
			[]monitorConnection{{Mask: maskWaiting, Peer: "unknown", AuthzDN: repl}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := vanishedWriters(tc.conns, alive); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("vanishedWriters = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConfigWritesHeldCondition(t *testing.T) {
	held := configWritesHeldCondition(map[string][]string{
		"slapd-2": {"198.51.100.9"}, "slapd-1": {"198.51.100.7", "198.51.100.8"},
	})
	if held.Status != "True" || held.Reason != "Held" {
		t.Fatalf("held: %+v", held)
	}
	for _, want := range []string{"slapd-1", "198.51.100.7", "198.51.100.8", "slapd-2", "198.51.100.9"} {
		if !strings.Contains(held.Message, want) {
			t.Errorf("message %q does not name %s", held.Message, want)
		}
	}
	if strings.Index(held.Message, "slapd-1") > strings.Index(held.Message, "slapd-2") {
		t.Errorf("pods are not in order: %q", held.Message)
	}
	clear := configWritesHeldCondition(nil)
	if clear.Status != "False" || clear.Reason != "NotHeld" {
		t.Errorf("nothing held: %+v", clear)
	}
	// The CRD requires lastTransitionTime; a condition without one makes the
	// API server reject the whole status patch, every condition with it. Seen
	// on the mesh: with the guard on, the SlapdDatabase status stopped updating.
	for _, c := range []metav1.Condition{held, clear} {
		if c.LastTransitionTime.IsZero() {
			t.Errorf("%s/%s has no lastTransitionTime", c.Type, c.Reason)
		}
	}
}
