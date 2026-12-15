package e2e_test

import (
	"sync"
	"testing"
)

// Unit coverage for the address mapping dialAs uses to reach a pod's ldaps
// port (helpers_test.go). A plain Go test, not a Ginkgo spec: it needs no
// cluster and runs offline with
//
//	go test -run TestLdapsAddr ./...

func resetTLSNodePorts(t *testing.T, env map[string]string) {
	t.Helper()
	for _, k := range []string{
		"E2E_POD_NODEPORT_BASE", "E2E_POD_TLS_NODEPORT_BASE",
		"E2E_RO_POD_NODEPORT_BASE", "E2E_RO_POD_TLS_NODEPORT_BASE",
		"E2E_LDAP_NODEPORT", "E2E_LDAPS_NODEPORT",
	} {
		t.Setenv(k, env[k])
	}
	tlsNodePortsOnce = sync.Once{}
	tlsNodePorts = nil
	t.Cleanup(func() { tlsNodePortsOnce = sync.Once{}; tlsNodePorts = nil })
}

func TestLdapsAddr(t *testing.T) {
	resetTLSNodePorts(t, map[string]string{
		"E2E_POD_NODEPORT_BASE": "30400", "E2E_POD_TLS_NODEPORT_BASE": "30420",
		"E2E_RO_POD_NODEPORT_BASE": "30410", "E2E_RO_POD_TLS_NODEPORT_BASE": "30430",
		"E2E_LDAP_NODEPORT": "30389", "E2E_LDAPS_NODEPORT": "30636",
	})
	registerTLSNodePort(31007, 31512)

	for in, want := range map[string]string{
		"192.0.2.10:30400":   "192.0.2.10:30420",   // RW pod 0
		"192.0.2.10:30402":   "192.0.2.10:30422",   // RW pod 2
		"192.0.2.10:30411":   "192.0.2.10:30431",   // RO pod 1
		"198.51.100.7:30401": "198.51.100.7:30421", // another site, same NodePort numbers
		"192.0.2.10:30389":   "192.0.2.10:30636",   // slapd-external
		"192.0.2.10:31007":   "192.0.2.10:31512",   // a Service a spec exposed
	} {
		got, err := ldapsAddr(in)
		if err != nil || got != want {
			t.Errorf("ldapsAddr(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"192.0.2.10:30440", "192.0.2.10:12345", "no-port"} {
		if got, err := ldapsAddr(in); err == nil {
			t.Errorf("ldapsAddr(%q) = %q, want an error: no ldaps port is known beside it", in, got)
		}
	}
}

func TestNeedsTLS(t *testing.T) {
	for _, c := range []struct {
		dn    string
		tlsOn bool
		want  bool
	}{
		{configAdminDN, true, true},
		{"CN=Admin,CN=Config", true, true},
		{configAdminDN, false, false},
		{"cn=admin,dc=example,dc=net", true, false},
		{"", true, false},
	} {
		if got := needsTLS(c.dn, c.tlsOn); got != c.want {
			t.Errorf("needsTLS(%q, %v) = %v, want %v", c.dn, c.tlsOn, got, c.want)
		}
	}
}
