/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"fmt"
	"maps"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
	"github.com/chuck-chuck-chuck-net/slaptain/operator/internal/backup"
)

const (
	backupStagingPath = "/staging"
	// The backup Job's init containers share the operator binary through this
	// volume: the cutter runs in slapcat's container, on slapcat's stdout.
	volumeTools     = "tools"
	backupToolsPath = "/tools"
	backupCutter    = backupToolsPath + operatorBinary
	// operatorBinary is the operator image's entrypoint; its subcommands run
	// the Jobs' S3 steps.
	operatorBinary = "/manager"
	// argKey is the S3 steps' flag naming a backup's key.
	argKey = "--key"
)

// backupPartSize resolves storage.s3.partSize: unset is 1Gi, below 1Ki is
// refused (ADR-014 amendment 2026-12-14).
func backupPartSize(st ldapv1alpha1.S3StorageSpec) (int64, error) {
	if st.PartSize == nil {
		return backup.DefaultPartSize, nil
	}
	n := st.PartSize.Value()
	if n < backup.MinPartSize {
		return 0, fmt.Errorf("storage.partSize %s is below the minimum 1Ki", st.PartSize.String())
	}
	return n, nil
}

// stagingVolume is the emptyDir the backup and restore Jobs stage the
// compressed dump in, bounded by storage.s3.stagingSizeLimit when set.
func stagingVolume(st ldapv1alpha1.S3StorageSpec) corev1.Volume {
	return corev1.Volume{Name: volumeStaging, EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: st.StagingSizeLimit}}
}

// backupPodSecurityContext mirrors the StatefulSet's pod security context so the
// backup Job can read the slapd-owned PVC files (fsGroup) and stays admissible
// to PSA "restricted" namespaces.
func backupPodSecurityContext(sc *ldapv1alpha1.SlapdCluster) *corev1.PodSecurityContext {
	if sc.Spec.SecurityContext != nil {
		return sc.Spec.SecurityContext
	}
	return defaultJobPodSecurityContext()
}

// defaultJobPodSecurityContext is the StatefulSet's default pod security
// context: UID/GID 1024, non-root, RuntimeDefault seccomp.
func defaultJobPodSecurityContext() *corev1.PodSecurityContext {
	uid := int64(1024)
	gid := int64(1024)
	nonRoot := true
	return &corev1.PodSecurityContext{
		RunAsUser:      &uid,
		RunAsGroup:     &gid,
		FSGroup:        &gid,
		RunAsNonRoot:   &nonRoot,
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

// buildBackupJob constructs the backup Job (ADR-014; the set layout is the
// amendment of 2026-12-14). Three steps, in order:
//
//   - "tools" (operator image) copies the operator binary into a shared
//     emptyDir, because the cutter is Go and the slapd-init image is not;
//   - "slapcat" (slapd-init image) pipes `slapcat` into that binary's
//     `backup-cut`, which writes the parts and manifest.json into staging;
//   - "upload" (operator image) puts every part with one request, the
//     manifest last.
//
// Dump and upload stay sequential, so staging holds the whole compressed dump.
// The Job is co-located with pod-0 (required PodAffinity) so it can mount that
// pod's ReadWriteOnce config/data PVCs while slapd holds them (RWO permits
// same-node co-mount; slapcat is safe online on back-mdb — see ADR-014).
//
// manifestKey is the set's manifest key (backupManifestKey); databases are the
// cluster's databases at the time, recorded in the manifest.
func buildBackupJob(sb *ldapv1alpha1.SlapdBackup, sd *ldapv1alpha1.SlapdDatabase, sc *ldapv1alpha1.SlapdCluster, initImage, operatorImage, manifestKey string, databases []string) *batchv1.Job {
	st := sb.Spec.Storage
	// The controller refuses an invalid partSize before it builds the Job.
	partSize, err := backupPartSize(st)
	if err != nil {
		partSize = backup.DefaultPartSize
	}
	configPVC := "config-" + sc.Name + "-0"
	dataPVC := "data-" + sc.Name + "-0"

	noEsc := false
	dropAll := &corev1.Capabilities{Drop: []corev1.Capability{capabilityAll}}

	// slapcat (-F) loads the entire cn=config, which on a replicated cluster
	// references the accesslog DB's olcDbDirectory (/accesslog). That path must
	// exist or slapcat aborts at config-load ("bad configuration directory"),
	// even though we only dump the data DB. Mount the accesslog PVC when present.
	mounts := mountsWithAccesslog(sc, []corev1.VolumeMount{
		{Name: volumeConfig, MountPath: configMountPath, ReadOnly: true},
		{Name: volumeData, MountPath: dataMountPath},
		{Name: volumeStaging, MountPath: backupStagingPath},
	})
	mounts = append(mounts, corev1.VolumeMount{Name: volumeTools, MountPath: backupToolsPath, ReadOnly: true})
	volumes := volumesWithAccesslog(sc, []corev1.Volume{
		pvcVolume("config", configPVC),
		pvcVolume("data", dataPVC),
		stagingVolume(st),
		{Name: volumeTools, EmptyDir: &corev1.EmptyDirVolumeSource{}},
	})

	tools := corev1.Container{
		Name:            "tools",
		Image:           operatorImage,
		Command:         []string{operatorBinary},
		Args:            []string{"copy-binary", "--to", backupCutter},
		VolumeMounts:    []corev1.VolumeMount{{Name: volumeTools, MountPath: backupToolsPath}},
		SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &noEsc, Capabilities: dropAll},
	}

	// slapcat → cutter into staging. bash + pipefail so a slapcat failure isn't
	// masked by the cutter's exit 0. Config is read-only; data is RW because
	// LMDB registers a reader slot in the lock file even for a read
	// transaction. The names are Kubernetes object names, so they need no
	// quoting; the suffix travels in the environment.
	cut := fmt.Sprintf(`set -eo pipefail
slapcat -F /config/slapd.d -b "$SUFFIX" | %s backup-cut --dir %s --part-size %d \
  --cluster %s --database %s --suffix "$SUFFIX" --source-pod %s \
  --timestamp %s --databases %s`,
		backupCutter, backupStagingPath, partSize, sc.Name, sd.Name, backupSourcePod(sc),
		sb.CreationTimestamp.UTC().Format(time.RFC3339), strings.Join(databases, ","))
	env := []corev1.EnvVar{{Name: "SUFFIX", Value: sd.Spec.Suffix}}
	// The source's live contextCSN, recorded before this Job exists, is the
	// floor under the manifest's position: the dump holds everything up to it,
	// and it is the only record of a delete since syncprov's last checkpoint
	// (neither the suffix entry nor any entry shows one). Without a record the
	// Job is unchanged.
	if len(sb.Status.SourceContextCSN) > 0 {
		cut += ` --floor-csn "$FLOOR_CSN"`
		env = append(env, corev1.EnvVar{Name: "FLOOR_CSN", Value: strings.Join(sb.Status.SourceContextCSN, ",")})
	}
	slapcat := corev1.Container{
		Name:            "slapcat",
		Image:           initImage,
		ImagePullPolicy: sc.Spec.Images.Init.PullPolicy,
		Command:         []string{jobShell, "-c", cut},
		Env:             env,
		VolumeMounts:    mounts,
		SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &noEsc, Capabilities: dropAll},
	}

	uploadArgs := append([]string{"backup-upload",
		"--set-prefix", backup.SetPrefix(manifestKey), "--dir", backupStagingPath}, s3StoreArgs(st)...)
	upload := corev1.Container{
		Name:    uploadContainerName,
		Image:   operatorImage,
		Command: []string{operatorBinary},
		Args:    uploadArgs,
		Env:     s3CredentialEnv(st),
		VolumeMounts: []corev1.VolumeMount{
			{Name: volumeStaging, MountPath: backupStagingPath, ReadOnly: true},
		},
		SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &noEsc, Capabilities: dropAll},
	}

	backoff := int32(2)
	ttl := int32(600)
	job := &batchv1.Job{
		Name:      sb.Name + "-backup",
		Namespace: sb.Namespace,
		Labels: withOperatorLabels(sc.Name, map[string]string{
			labelName:                           appName,
			labelInstance:                       sc.Name,
			labelComponent:                      "backup",
			"ldap.chuck-chuck-chuck.net/backup": sb.Name,
		}),
		Spec: batchv1.JobSpec{
			// ADR-018 R4: backstop only. The SlapdBackup controller reaps this Job
			// once the backup reaches a terminal phase; this bounds the lease its
			// pod holds on pod-0's PVCs if the operator dies in between. Before
			// ADR-018 there was no TTL at all, so a retained SlapdBackup pinned
			// pod-0's PVCs for as long as the record was kept.
			TTLSecondsAfterFinished: &ttl,
			BackoffLimit:            &backoff,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: withOperatorLabels(sc.Name, nil)},
				Spec: corev1.PodSpec{
					RestartPolicy:    corev1.RestartPolicyNever,
					SecurityContext:  backupPodSecurityContext(sc),
					ImagePullSecrets: sc.Spec.ImagePullSecrets,
					InitContainers:   []corev1.Container{tools, slapcat},
					Containers:       []corev1.Container{upload},
					Volumes:          volumes,
				},
			},
		},
	}

	// Co-locate with pod-0's node so the RWO PVCs are mountable (mariadb-operator
	// PhysicalBackup pattern). Tunable off via spec.podAffinity for clusters that
	// forbid co-scheduling onto data nodes.
	if sb.PodAffinityEnabled() {
		job.Spec.Template.Spec.Affinity = &corev1.Affinity{
			PodAffinity: &corev1.PodAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
					LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
						labelInstance:                        sc.Name,
						"statefulset.kubernetes.io/pod-name": sc.Name + "-0",
					}},
					TopologyKey: "kubernetes.io/hostname",
				}},
			},
		}
	}

	return withStoreIdentity(job, st)
}

// s3StoreArgs are the store flags every S3 step of the operator binary takes
// after its own: bucket, endpoint, region, TLS, and the credential source,
// addressing and encryption, each only when set to other than its default, so
// an unset storage renders the arguments it always did.
func s3StoreArgs(st ldapv1alpha1.S3StorageSpec) []string {
	args := []string{"--bucket", st.Bucket}
	if st.Endpoint != "" {
		args = append(args, "--endpoint", st.Endpoint)
	}
	if st.Region != "" {
		args = append(args, "--region", st.Region)
	}
	if st.InsecureTLS {
		args = append(args, "--insecure-tls")
	}
	if !storeUsesSecret(st) {
		args = append(args, "--credentials-source", st.CredentialsSource)
	}
	if st.Addressing != "" {
		args = append(args, "--addressing", st.Addressing)
	}
	if sse := st.ServerSideEncryption; sse != nil {
		args = append(args, "--sse", sse.Mode)
		if sse.KMSKeyID != "" {
			args = append(args, "--sse-kms-key-id", sse.KMSKeyID)
		}
	}
	return args
}

// storeUsesSecret: the credential source is secret, which unset means.
func storeUsesSecret(st ldapv1alpha1.S3StorageSpec) bool {
	return st.CredentialsSource == "" || st.CredentialsSource == backup.CredentialsSecret
}

// withStoreIdentity gives a Job that talks to the store the identity its
// storage names: the ServiceAccount, the extra pod labels and the pod
// annotations, which is what pod-identity schemes bind to. The operator's
// labels win over the user's (admission refuses those keys already).
func withStoreIdentity(job *batchv1.Job, st ldapv1alpha1.S3StorageSpec) *batchv1.Job {
	tmpl := &job.Spec.Template
	if st.ServiceAccountName != "" {
		tmpl.Spec.ServiceAccountName = st.ServiceAccountName
	}
	if len(st.PodLabels) > 0 {
		labels := maps.Clone(st.PodLabels)
		maps.Copy(labels, tmpl.Labels)
		tmpl.Labels = labels
	}
	if len(st.PodAnnotations) > 0 {
		annotations := maps.Clone(st.PodAnnotations)
		maps.Copy(annotations, tmpl.Annotations)
		tmpl.Annotations = annotations
	}
	return job
}

// s3CredentialEnv hands the storage's static keys to an S3 step, from the
// Secret storage.credentialsSecretName names. Any other source sets none: the
// step finds the pod's identity itself.
func s3CredentialEnv(st ldapv1alpha1.S3StorageSpec) []corev1.EnvVar {
	if !storeUsesSecret(st) {
		return nil
	}
	secretRef := func(key string) *corev1.EnvVarSource {
		return &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			Name: st.CredentialsSecretName,
			Key:  key,
		}}
	}
	return []corev1.EnvVar{
		{Name: "AWS_ACCESS_KEY_ID", ValueFrom: secretRef("access-key-id")},
		{Name: "AWS_SECRET_ACCESS_KEY", ValueFrom: secretRef("secret-access-key")},
	}
}

// pvcVolume builds a PVC-backed pod volume.
func pvcVolume(name, claim string) corev1.Volume {
	return corev1.Volume{
		Name:                  name,
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
	}
}

// mountsWithAccesslog appends an /accesslog mount when the cluster provisions
// the accesslog PVC (replicated clusters). slapcat/slapadd load the whole
// cn=config and validate every olcDbDirectory — including the accesslog DB's —
// so that path must exist even when only the data DB is dumped/loaded.
func mountsWithAccesslog(sc *ldapv1alpha1.SlapdCluster, base []corev1.VolumeMount) []corev1.VolumeMount {
	if sc.NeedsAccesslogVolume() {
		base = append(base, corev1.VolumeMount{Name: volumeAccesslog, MountPath: ldapv1alpha1.AccesslogRoot})
	}
	return base
}

// volumesWithAccesslog appends the accesslog PVC volume to match mountsWithAccesslog.
func volumesWithAccesslog(sc *ldapv1alpha1.SlapdCluster, base []corev1.Volume) []corev1.Volume {
	if sc.NeedsAccesslogVolume() {
		base = append(base, pvcVolume("accesslog", "accesslog-"+sc.Name+"-0"))
	}
	return base
}
