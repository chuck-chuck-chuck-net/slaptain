/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/go-ldap/ldap/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The operator's control channel (ADR-058).
//
// Every connection the operator opens to a pod of the cluster it manages —
// the cn=config admin bind, the replication stanzas it writes, the seed, the
// contextCSN and suffix reads — goes through dialPod. With a certificate
// (spec.ldap.tls.enabled) that is ldaps on 1025 verified against the TLS
// Secret's ca.crt, or the system trust store when the Secret has none. Without
// one it is ldap on 1024, and the SlapdCluster says so on
// ControlChannelEncrypted.
//
// Cross-site reads (dialCSN, testExternalPeerConnectivity) keep ADR-007's
// posture and do not come through here.

const (
	controlChannelCondition       = "ControlChannelEncrypted"
	reasonControlChannelVerified  = "VerifiedTLS"
	reasonControlChannelPlaintext = "TLSDisabled"
)

// podConnection decides how the operator reaches one pod of sc: the URL, and
// the TLS configuration (nil when TLS is off). host is the pod's headless FQDN,
// which is what is dialled. caPEM is the TLS Secret's ca.crt; empty means the
// system trust store.
//
// The server name verified is the client Service FQDN
// (<name>.<ns>.svc.<domain>, a SAN docs/TLS.md already requires), for
// read-write and read-only pods alike. All pods share one TLS Secret, so a
// per-pod name never proved which pod answered; what is verified is that the
// peer holds this cluster's certificate, chained to ca.crt. Per-pod
// verification becomes meaningful only with per-pod certificates (ADR-029's
// issuing work), and is then a one-line change of ServerName.
func podConnection(sc *ldapv1alpha1.SlapdCluster, clusterDomain, host string, caPEM []byte) (string, *tls.Config, error) {
	if !sc.Spec.LDAP.TLS.Enabled {
		return fmt.Sprintf("%s://%s:%d", schemeLDAP, host, ldapContainerPort), nil, nil
	}
	serviceFQDN := fmt.Sprintf("%s.%s.svc.%s", sc.Name, sc.Namespace, clusterDomain)
	cfg := &tls.Config{ServerName: serviceFQDN, MinVersion: tls.VersionTLS12}
	if len(caPEM) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return "", nil, fmt.Errorf("ca.crt of Secret %q holds no PEM certificate", sc.Spec.LDAP.TLS.SecretName)
		}
		cfg.RootCAs = pool
	}
	return fmt.Sprintf("%s://%s:%d", schemeLDAPS, host, ldapsContainerPort), cfg, nil
}

// controlChannelVerdict is the ControlChannelEncrypted condition for sc. It
// states the posture podConnection implements; a verification failure is
// reported by the call site that hit it, not here.
func controlChannelVerdict(tlsEnabled bool) (status metav1.ConditionStatus, reason, message string) {
	if tlsEnabled {
		return metav1.ConditionTrue, reasonControlChannelVerified,
			"the operator connects to every pod over ldaps on 1025 and verifies it holds this cluster's certificate, by the client Service name"
	}
	return metav1.ConditionFalse, reasonControlChannelPlaintext,
		"spec.ldap.tls.enabled is false: the operator's configuration traffic to the pods " +
			"(the cn=config admin bind and the replication credentials it writes) is plaintext on the pod network"
}

// readTLSSecret reads the Secret spec.ldap.tls.secretName names. found=false
// with a nil error is "does not exist"; any other read failure is returned.
// The certificate gate (ADR-029) and dialPod share it.
func readTLSSecret(ctx context.Context, c client.Reader, sc *ldapv1alpha1.SlapdCluster) (found bool, data map[string][]byte, err error) {
	secret := &corev1.Secret{}
	err = c.Get(ctx, client.ObjectKey{Namespace: sc.Namespace, Name: sc.Spec.LDAP.TLS.SecretName}, secret)
	switch {
	case err == nil:
		return true, secret.Data, nil
	case apierrors.IsNotFound(err):
		return false, nil, nil
	default:
		return false, nil, err
	}
}

// errNoTLSSecret is dialPod's answer when TLS is on and there is no Secret to
// verify against. Never answered by falling back to ldap://.
var errNoTLSSecret = errors.New("TLS is enabled but its Secret does not exist")

// dialPod opens the operator's connection to one pod of sc (ADR-058). host is
// the pod's headless FQDN. The CA is read per connection, so a rotated ca.crt
// is used from the next connection on.
func dialPod(ctx context.Context, c client.Reader, sc *ldapv1alpha1.SlapdCluster, clusterDomain, host string) (*ldap.Conn, error) {
	var caPEM []byte
	if sc.Spec.LDAP.TLS.Enabled {
		found, data, err := readTLSSecret(ctx, c, sc)
		if err != nil {
			return nil, fmt.Errorf("dial %s: reading TLS Secret %q: %w", host, sc.Spec.LDAP.TLS.SecretName, err)
		}
		if !found {
			return nil, fmt.Errorf("dial %s: %w: %q", host, errNoTLSSecret, sc.Spec.LDAP.TLS.SecretName)
		}
		caPEM = data[corev1.ServiceAccountRootCAKey] // "ca.crt"
	}
	url, cfg, err := podConnection(sc, clusterDomain, host, caPEM)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", host, err)
	}
	opts := []ldap.DialOpt{ldap.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second})}
	if cfg != nil {
		opts = append(opts, ldap.DialWithTLSConfig(cfg))
	}
	conn, err := ldap.DialURL(url, opts...)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", url, err)
	}
	conn.SetTimeout(ldapRequestTimeout)
	return conn, nil
}
