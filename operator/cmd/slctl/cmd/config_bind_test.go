package cmd

import (
	"bytes"
	"net"
	"testing"
	"time"
)

// startTLSOID is the LDAP StartTLS extended operation (RFC 4511 §4.14).
const startTLSOID = "1.3.6.1.4.1.1466.20037"

// firstMessage accepts one connection and returns the first bytes the client
// sends, then hangs up.
func firstMessage(t *testing.T) (addr string, got <-chan []byte) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	ch := make(chan []byte, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- nil
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 512)
		n, _ := c.Read(buf)
		ch <- buf[:n]
	}()
	return ln.Addr().String(), ch
}

// On a TLS cluster slapd refuses the config admin's plaintext bind (ADR-058),
// so inspect and debug dump negotiate TLS on the same tunnel before binding:
// the password must never be the first thing on the wire.
func TestBindConfigAdminNegotiatesTLSFirst(t *testing.T) {
	addr, got := firstMessage(t)
	_, _ = bindConfigAdmin(addr, true, "s3cret")
	msg := <-got
	if !bytes.Contains(msg, []byte(startTLSOID)) {
		t.Fatalf("first message is not StartTLS: %q", msg)
	}
	if bytes.Contains(msg, []byte("s3cret")) {
		t.Fatalf("password sent before TLS: %q", msg)
	}
}

func TestBindConfigAdminPlaintextWithoutTLS(t *testing.T) {
	addr, got := firstMessage(t)
	_, _ = bindConfigAdmin(addr, false, "s3cret")
	msg := <-got
	if !bytes.Contains(msg, []byte(configAdminDN)) {
		t.Fatalf("first message is not the config admin bind: %q", msg)
	}
}
