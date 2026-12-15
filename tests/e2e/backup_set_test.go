package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// Backup sets (ADR-014 amendment 2026-12-14): a backup is
// <prefix>/<cluster>/<database>/<timestamp>/{part-NNNN.ldif.gz,manifest.json}.
// These helpers read and alter sets inside the versitygw POSIX backend through
// an ephemeral busybox container, like putVersitygwObjectGzip: the e2e module
// carries no S3 client, and busybox's own sha256sum and gzip are a second
// instrument against the operator's.

// setManifest is decoded here from the JSON, not from the operator's type, so
// a renamed field fails this check rather than moving both sides together.
type setManifest struct {
	FormatVersion    int      `json:"formatVersion"`
	Cluster          string   `json:"cluster"`
	Database         string   `json:"database"`
	Suffix           string   `json:"suffix"`
	Timestamp        string   `json:"timestamp"`
	SourcePod        string   `json:"sourcePod"`
	SourceContextCSN []string `json:"sourceContextCSN"`
	Databases        []string `json:"databases"`
	EntryCount       int64    `json:"entryCount"`
	LDIFBytes        int64    `json:"ldifBytes"`
	Parts            []struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	} `json:"parts"`
}

// versitygwShell runs script in an ephemeral busybox container on the
// versitygw pod, with the backend's /data mounted, and returns its exit code
// and output.
func versitygwShell(ctx context.Context, script string) (int32, string) {
	GinkgoHelper()
	pods, err := k8sClient.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/name=versitygw",
	})
	Expect(err).NotTo(HaveOccurred(), "list versitygw pods")
	var podName string
	for _, p := range pods.Items {
		if p.Status.Phase == corev1.PodRunning {
			podName = p.Name
			break
		}
	}
	Expect(podName).NotTo(BeEmpty(), "no Running versitygw pod")

	ecName := fmt.Sprintf("set-sh-%d", time.Now().UnixNano()%1000000)
	pod, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred(), "get versitygw pod")
	pod.Spec.EphemeralContainers = append(pod.Spec.EphemeralContainers, corev1.EphemeralContainer{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{
			Name:         ecName,
			Image:        "busybox:stable",
			Command:      []string{"sh", "-c", script},
			VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
		},
	})
	_, err = k8sClient.CoreV1().Pods(namespace).UpdateEphemeralContainers(ctx, podName, pod, metav1.UpdateOptions{})
	Expect(err).NotTo(HaveOccurred(), "attach %s to %s", ecName, podName)

	var code int32 = -1
	Eventually(ctx, func() bool {
		p, err := k8sClient.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
		if err != nil {
			return false
		}
		for _, st := range p.Status.EphemeralContainerStatuses {
			if st.Name == ecName && st.State.Terminated != nil {
				code = st.State.Terminated.ExitCode
				return true
			}
		}
		return false
	}).WithTimeout(2*time.Minute).WithPolling(3*time.Second).Should(BeTrue(), "%s never terminated", ecName)

	raw, err := k8sClient.CoreV1().Pods(namespace).GetLogs(podName, &corev1.PodLogOptions{Container: ecName}).DoRaw(ctx)
	Expect(err).NotTo(HaveOccurred(), "logs of %s", ecName)
	return code, string(raw)
}

// setDir is the backend directory holding the set whose manifest key is key.
func setDir(bucket, manifestKey string) string {
	return "/data/" + bucket + "/" + path.Dir(manifestKey)
}

// assertBackupSet reads a completed backup's set out of the bucket and checks
// it against what ADR-014 promises: a manifest naming the backup, every part
// within maxPart, every part's size and sha256 as the manifest records them
// (by busybox's sha256sum, not the operator's), and the concatenated parts one
// gzip stream holding manifest.entryCount entries. Returns the manifest.
func assertBackupSet(ctx context.Context, bucket string, sb *ldapv1alpha1.SlapdBackup, maxPart int64) setManifest {
	GinkgoHelper()
	Expect(sb.Status.Path).To(HaveSuffix("/manifest.json"), "status.path must name the set's manifest")
	dir := setDir(bucket, sb.Status.Path)

	code, out := versitygwShell(ctx, fmt.Sprintf(`set -e
cd %q
cat manifest.json
echo '---SUMS---'
for f in part-*.ldif.gz; do echo "$f $(wc -c < "$f") $(sha256sum "$f" | cut -d' ' -f1)"; done
echo '---ENTRIES---'
cat part-*.ldif.gz | gzip -dc | grep -c '^dn:'`, dir))
	Expect(code).To(BeZero(), "reading the set in %s failed:\n%s", dir, out)

	manifestJSON, rest, ok := strings.Cut(out, "---SUMS---")
	Expect(ok).To(BeTrue(), out)
	sums, entries, ok := strings.Cut(rest, "---ENTRIES---")
	Expect(ok).To(BeTrue(), out)

	var m setManifest
	Expect(json.Unmarshal([]byte(manifestJSON), &m)).To(Succeed(), "manifest.json:\n%s", manifestJSON)
	fmt.Fprintf(GinkgoWriter, "backup set %s: %d part(s), %d entries, %d LDIF bytes, contextCSN %v\n",
		sb.Status.Path, len(m.Parts), m.EntryCount, m.LDIFBytes, m.SourceContextCSN)

	// status.sourceContextCSN is the source's live position, read before the
	// Job existed, so the dump holds everything up to it: the manifest's
	// position may be ahead of it per serverID, never behind. The suffix
	// entry's persisted contextCSN alone is behind until syncprov's next
	// checkpoint, which a freshly written database has not reached.
	manifestBySID := map[string]string{}
	for _, c := range m.SourceContextCSN {
		if f := strings.Split(c, "#"); len(f) == 4 {
			manifestBySID[f[2]] = c
		}
	}
	for _, c := range sb.Status.SourceContextCSN {
		f := strings.Split(c, "#")
		Expect(f).To(HaveLen(4), "status.sourceContextCSN %q is not a CSN", c)
		Expect(manifestBySID).To(HaveKey(f[2]), "manifest position %v lacks serverID %s of status %v",
			m.SourceContextCSN, f[2], sb.Status.SourceContextCSN)
		Expect(manifestBySID[f[2]] >= c).To(BeTrue(), "manifest position %s is behind the source's live position %s",
			manifestBySID[f[2]], c)
	}

	Expect(m.FormatVersion).To(Equal(1))
	Expect(m.Cluster).To(Equal("slapd"))
	Expect(m.Database).To(Equal(sb.Spec.DatabaseRef))
	Expect(m.Databases).To(ContainElement(sb.Spec.DatabaseRef), "the manifest lists the cluster's databases")
	Expect(m.SourcePod).To(Equal(sb.Status.SourcePod))
	Expect(m.Suffix).NotTo(BeEmpty())
	Expect(m.Parts).NotTo(BeEmpty())

	onDisk := map[string][2]string{}
	for _, line := range strings.Split(strings.TrimSpace(sums), "\n") {
		f := strings.Fields(line)
		Expect(f).To(HaveLen(3), "sum line %q", line)
		onDisk[f[0]] = [2]string{f[1], f[2]}
	}
	Expect(onDisk).To(HaveLen(len(m.Parts)), "the bucket holds exactly the parts the manifest names")
	var total int64
	for i, p := range m.Parts {
		Expect(p.Name).To(Equal(fmt.Sprintf("part-%04d.ldif.gz", i+1)))
		got, ok := onDisk[p.Name]
		Expect(ok).To(BeTrue(), "part %s named by the manifest is not in the bucket", p.Name)
		size, err := strconv.ParseInt(got[0], 10, 64)
		Expect(err).NotTo(HaveOccurred())
		Expect(size).To(Equal(p.Size), "part %s size", p.Name)
		Expect(size).To(BeNumerically("<=", maxPart), "part %s exceeds partSize", p.Name)
		Expect(got[1]).To(Equal(p.SHA256), "part %s sha256 (busybox) against the manifest", p.Name)
		total += size
	}
	Expect(sb.Status.SizeBytes).To(Equal(total), "status.sizeBytes is the sum of the parts")

	n, err := strconv.ParseInt(strings.TrimSpace(entries), 10, 64)
	Expect(err).NotTo(HaveOccurred(), "entry count %q", entries)
	Expect(n).To(Equal(m.EntryCount), "cat part-* | gunzip holds the entries the manifest counts")
	return m
}

// copyBackupSet copies the set named by srcKey under a new prefix and returns
// the copy's manifest key.
func copyBackupSet(ctx context.Context, bucket, srcKey, prefix string) string {
	GinkgoHelper()
	dstKey := prefix + "/" + srcKey
	code, out := versitygwShell(ctx, fmt.Sprintf(`set -e
mkdir -p %q
cp %q/* %q/`, setDir(bucket, dstKey), setDir(bucket, srcKey), setDir(bucket, dstKey)))
	Expect(code).To(BeZero(), "copy set %s to %s:\n%s", srcKey, dstKey, out)
	return dstKey
}
