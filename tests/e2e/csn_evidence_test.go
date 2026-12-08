package e2e_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
	. "github.com/onsi/ginkgo/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// captureCSNEvidence prints, for every RW and RO pod and every replicated
// database, what each pod itself holds of that database's replication state,
// and saves every pod's full slapd log. It is for the moment a convergence
// verdict fails: later specs restart pods, so the logs of that moment exist
// only if something takes them then.
//
// Everything is read as the database's node-local replication identity
// (ADR-027), which may read the data tree, the database's own journal
// (ADR-020) and cn=Monitor (ADR-033). The stanzas are read as the config admin
// only when cn=Monitor shows no syncrepl instance for the database. Every read
// that fails is printed as a failure: an empty line must never read as "no
// value".
func captureCSNEvidence(ctx SpecContext) {
	var b strings.Builder
	rw := statefulSetPodNames(ctx, "slapd")
	ro := statefulSetPodNames(ctx, "slapd-readonly")

	for _, sd := range clusterDatabases(ctx) {
		if sd.Spec.Replication.Enabled != nil && !*sd.Spec.Replication.Enabled {
			continue
		}
		secret := sd.Name + "-credentials"
		if sd.Spec.Credentials.SecretName != "" {
			secret = sd.Spec.Credentials.SecretName
		}
		s, err := k8sClient.CoreV1().Secrets(namespace).Get(ctx, secret, metav1.GetOptions{})
		if err != nil {
			fmt.Fprintf(&b, "database %s: secret %s: %v\n", sd.Name, secret, err)
			continue
		}
		dn, pw := ldapv1alpha1.AuthIdentityDN(sd.Name), string(s.Data["replication-password"])
		fmt.Fprintf(&b, "── database %s (%s), read as %s\n", sd.Name, sd.Spec.Suffix, dn)
		for _, pod := range append(append([]string{}, rw...), ro...) {
			podCSNEvidence(&b, pod, sd, dn, pw, !strings.Contains(pod, "-readonly-"))
		}
	}
	fmt.Fprintf(GinkgoWriter, "\n=== CSN evidence at failure (%s) ===\n%s", time.Now().UTC().Format(time.RFC3339), b.String())

	dir := saveSlapdLogs(ctx, "csn-evidence", append(rw, ro...))
	fmt.Fprintf(GinkgoWriter, "slapd logs saved under %s\n", dir)
}

func podCSNEvidence(b *strings.Builder, pod string, sd ldapv1alpha1.SlapdDatabase, dn, pw string, rw bool) {
	conn, err := tryDialAnyPod(pod, dn, pw)
	if err != nil {
		fmt.Fprintf(b, "  %s: %v\n", pod, err)
		return
	}
	defer conn.Close() //nolint:errcheck // read-only

	fmt.Fprintf(b, "  %s\n", pod)
	fmt.Fprintf(b, "    data      %s\n", baseAttrs(conn, sd.Spec.Suffix, "contextCSN", "entryCSN"))
	if rw {
		fmt.Fprintf(b, "    accesslog %s\n", baseAttrs(conn, ldapv1alpha1.AccesslogSuffix(sd.Name), "contextCSN", "minCSN"))
	}

	insts, err := monitorSyncrepl(conn, sd.Spec.Suffix)
	if err == nil && len(insts) > 0 {
		for _, l := range insts {
			fmt.Fprintf(b, "    monitor   %s\n", l)
		}
		return
	}
	fmt.Fprintf(b, "    monitor   no syncrepl instance for %s (err=%v); stanzas from cn=config:\n", sd.Spec.Suffix, err)
	cfg, err := tryDialAnyPod(pod, "cn=admin,cn=config", rootPW)
	if err != nil {
		fmt.Fprintf(b, "    olcSyncrepl: %v\n", err)
		return
	}
	defer cfg.Close() //nolint:errcheck // read-only
	res, err := cfg.Search(ldap.NewSearchRequest("cn=config", ldap.ScopeSingleLevel, ldap.NeverDerefAliases,
		0, 10, false, fmt.Sprintf("(olcSuffix=%s)", ldap.EscapeFilter(sd.Spec.Suffix)), []string{"olcSyncrepl"}, nil))
	if err != nil {
		fmt.Fprintf(b, "    olcSyncrepl: %v\n", err)
		return
	}
	for _, e := range res.Entries {
		for _, v := range e.GetEqualFoldAttributeValues("olcSyncrepl") {
			fmt.Fprintf(b, "    olcSyncrepl %s\n", redactCredentials(v))
		}
	}
}

// baseAttrs reads attrs off one entry and renders every value of each.
func baseAttrs(conn *ldap.Conn, base string, attrs ...string) string {
	res, err := conn.Search(ldap.NewSearchRequest(base, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		0, 10, false, "(objectClass=*)", attrs, nil))
	if err != nil {
		return fmt.Sprintf("%s: %v", base, err)
	}
	if len(res.Entries) != 1 {
		return fmt.Sprintf("%s: %d entries", base, len(res.Entries))
	}
	parts := []string{base}
	for _, a := range attrs {
		parts = append(parts, fmt.Sprintf("%s=%v", a, res.Entries[0].GetEqualFoldAttributeValues(a)))
	}
	return strings.Join(parts, " ")
}

// monitorSyncrepl returns one line per syncrepl consumer instance cn=Monitor
// lists under the monitor entry of the database serving suffix.
func monitorSyncrepl(conn *ldap.Conn, suffix string) ([]string, error) {
	res, err := conn.Search(ldap.NewSearchRequest("cn=Databases,cn=Monitor", ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases, 0, 10, false, "(|(objectClass=olmSyncReplInstance)(namingContexts=*))",
		[]string{"*", "+"}, nil))
	if err != nil {
		return nil, err
	}
	parent := ""
	for _, e := range res.Entries {
		for _, nc := range e.GetEqualFoldAttributeValues("namingContexts") {
			if strings.EqualFold(nc, suffix) {
				parent = e.DN
			}
		}
	}
	if parent == "" {
		return nil, fmt.Errorf("no monitor entry with namingContexts %s", suffix)
	}
	var out []string
	for _, e := range res.Entries {
		if !strings.HasSuffix(strings.ToLower(e.DN), ","+strings.ToLower(parent)) {
			continue
		}
		var kv []string
		for _, a := range e.Attributes {
			if strings.HasPrefix(strings.ToLower(a.Name), "olmsr") {
				kv = append(kv, fmt.Sprintf("%s=%v", a.Name, a.Values))
			}
		}
		sort.Strings(kv)
		out = append(out, e.DN+" "+strings.Join(kv, " "))
	}
	return out, nil
}

// statefulSetPodNames is rwPodNames without the assertion: an absent
// StatefulSet (no read-only fleet) is no pods, not a failure of the capture.
func statefulSetPodNames(ctx context.Context, sts string) []string {
	s, err := k8sClient.AppsV1().StatefulSets(namespace).Get(ctx, sts, metav1.GetOptions{})
	if err != nil || s.Spec.Replicas == nil {
		return nil
	}
	var names []string
	for i := int32(0); i < *s.Spec.Replicas; i++ {
		names = append(names, fmt.Sprintf("%s-%d", sts, i))
	}
	return names
}

// saveSlapdLogs prints each pod's slapd restart count and last exit, and
// writes its full slapd log — and, after a restart, the previous container's —
// to E2E_ARTIFACT_DIR, or to e2e-debug/ at the repository root, which the CI
// workflow uploads on failure, in a subdirectory named after kind and the
// time. Returns the directory.
func saveSlapdLogs(ctx context.Context, kind string, pods []string) string {
	root := os.Getenv("E2E_ARTIFACT_DIR")
	if root == "" {
		root = filepath.Join("..", "..", "e2e-debug")
	}
	dir := filepath.Join(root, kind+"-"+time.Now().UTC().Format("20060102T150405Z"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(GinkgoWriter, "slapd logs: %v\n", err)
		return dir
	}
	for _, pod := range pods {
		p, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, pod, metav1.GetOptions{})
		if err != nil {
			fmt.Fprintf(GinkgoWriter, "pod %s: %v\n", pod, err)
			continue
		}
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name != "slapd" {
				continue
			}
			// A slapd that crashed and came back looks healthy by now; its
			// previous container's log is the only record of why.
			fmt.Fprintf(GinkgoWriter, "pod %s (uid %s): slapd restarts=%d", pod, p.UID, cs.RestartCount)
			if t := cs.LastTerminationState.Terminated; t != nil {
				fmt.Fprintf(GinkgoWriter, " last exit=%d (%s) at %s", t.ExitCode, t.Reason, t.FinishedAt.UTC().Format(time.RFC3339))
			}
			fmt.Fprintln(GinkgoWriter)
			if cs.RestartCount > 0 {
				saveContainerLog(ctx, dir, pod, true)
			}
		}
		saveContainerLog(ctx, dir, pod, false)
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return dir
}

// saveContainerLog writes one pod's slapd log, the current container's or
// (previous) the one before its last restart.
func saveContainerLog(ctx context.Context, dir, pod string, previous bool) {
	name := pod + ".slapd.log"
	if previous {
		name = pod + ".slapd.previous.log"
	}
	err := func() error {
		stream, err := k8sClient.CoreV1().Pods(namespace).GetLogs(pod,
			&corev1.PodLogOptions{Container: "slapd", Timestamps: true, Previous: previous}).Stream(ctx)
		if err != nil {
			return err
		}
		defer stream.Close() //nolint:errcheck // read-only stream
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck // written once
		_, err = io.Copy(f, stream)
		return err
	}()
	if err != nil {
		fmt.Fprintf(GinkgoWriter, "%s: %v\n", name, err)
	}
}
