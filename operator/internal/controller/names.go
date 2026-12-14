/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"maps"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// The vocabulary the controllers build objects from: names that must be
// spelled identically wherever they appear, because a pod template, a Job
// that mounts the same PVCs, and a selector all refer to one another by them.

// Recommended Kubernetes labels and the values slaptain stamps into them.
const (
	labelName      = "app.kubernetes.io/name"
	labelInstance  = "app.kubernetes.io/instance"
	labelComponent = "app.kubernetes.io/component"

	// appName is the app.kubernetes.io/name of every slaptain-managed pod.
	appName = "slapd"

	labelManagedBy = "app.kubernetes.io/managed-by"
	managedBy      = "slaptain"

	// LabelCluster names the SlapdCluster an object belongs to, and is the
	// operator's cache filter (ADR-044): a Secret, ConfigMap, Service,
	// StatefulSet, Job or Pod without it is invisible to the cached client.
	LabelCluster = "ldap.chuck-chuck-chuck.net/cluster"
	// clusterMulti is LabelCluster's value on an object several clusters
	// share. The underscore keeps it out of reach of any cluster name.
	clusterMulti = "multi_cluster"
)

// withOperatorLabels returns labels plus managed-by and the cluster label, for
// an object the operator creates for cluster. Never pass it a selector:
// StatefulSet selectors are immutable, and a Service needs none of these to
// find its pods.
func withOperatorLabels(cluster string, labels map[string]string) map[string]string {
	out := make(map[string]string, len(labels)+2)
	maps.Copy(out, labels)
	out[labelManagedBy] = managedBy
	out[LabelCluster] = clusterLabelValue(cluster)
	return out
}

// clusterLabelValue fits a cluster name into a label value, which holds 63
// characters and must end in a letter or digit.
func clusterLabelValue(name string) string {
	if len(name) > validation.LabelValueMaxLength {
		name = name[:validation.LabelValueMaxLength]
	}
	return strings.TrimRight(name, "-.")
}

// Containers, ports and volumes of the slapd pod — and of the Jobs that mount
// its PVCs (ADR-018), which must use the same volume names and mount paths.
const (
	slapdContainerName = "slapd"
	initContainerName  = "init"

	portNameLDAP  = "ldap"
	portNameLDAPS = "ldaps"

	volumeConfig    = "config"
	volumeData      = "data"
	volumeAccesslog = "accesslog"
	volumeStaging   = "staging"
	volumeTLS       = "tls"
	// volumeRun is the emptyDir holding slapd's ldapi socket, shared with the
	// exporter sidecar.
	volumeRun = "run"

	configMountPath = "/config"
	dataMountPath   = "/data"
	runMountPath    = "/run/openldap"

	// jobShell runs the inline scripts of the operator's Jobs.
	jobShell = "bash"

	// envTrue is how a boolean reads in a container environment variable.
	envTrue = "true"
)

// capabilityAll is the capability set every container drops.
const capabilityAll corev1.Capability = "ALL"

// Kinds and API versions for the TypeMeta of server-side-applied objects.
const (
	apiVersionAppsV1  = "apps/v1"
	kindService       = "Service"
	kindStatefulSet   = "StatefulSet"
	kindSlapdDatabase = "SlapdDatabase"
)

// Keys of the operator-managed credential Secrets.
const (
	secretKeyRootPassword        = "root-password"
	secretKeyReplicationPassword = "replication-password"
)

// URL schemes the operator dials slapd on.
const (
	schemeLDAP  = "ldap"
	schemeLDAPS = "ldaps"
)

// cn=config vocabulary: object classes, attributes and values the operator
// reads and writes. Spelled as slapd spells them.
const (
	configDN = "cn=config"
	// configAdminDN is cn=config's rootDN, which the operator binds as and
	// makes the rootDN of every database it creates outside the data tree.
	configAdminDN = "cn=admin,cn=config"

	backendMDB = "mdb"

	overlayAccesslog = "accesslog"
	overlaySyncprov  = "syncprov"

	ocDatabaseConfig       = "olcDatabaseConfig"
	ocMdbConfig            = "olcMdbConfig"
	ocOverlayConfig        = "olcOverlayConfig"
	ocSyncProvConfig       = "olcSyncProvConfig"
	ocAccessLogConfig      = "olcAccessLogConfig"
	ocOrganizationalRole   = "organizationalRole"
	ocSimpleSecurityObject = "simpleSecurityObject"

	attrObjectClass     = "objectClass"
	attrEntryCSN        = "entryCSN"
	attrUserPassword    = "userPassword"
	attrOlcAccess       = "olcAccess"
	attrOlcPasswordHash = "olcPasswordHash"
	attrOlcOverlay      = "olcOverlay"
	attrOlcSpCheckpoint = "olcSpCheckpoint"
	// attrOlcAccessLogPurge carries "<age> <interval>", and a third "<phase>"
	// value on an image built with the accesslog-purge-phase patch (ADR-037).
	attrOlcAccessLogPurge = "olcAccessLogPurge"

	// olcTrue and olcFalse are cn=config's boolean syntax.
	olcTrue  = "TRUE"
	olcFalse = "FALSE"

	// aclDenyAll is the closing rule that denies everything not granted above.
	aclDenyAll = "to * by * none"

	// tlsReqcertAllow relaxes a syncrepl stanza's certificate check for
	// IP-addressed peers, whose certificates cannot name them (ADR-007).
	tlsReqcertAllow = " tls_reqcert=allow"
)

// Condition types shared across the operator's resources.
const (
	conditionReady   = "Ready"
	conditionApplied = "Applied"
)

// reasonConverged is the True reason for every condition whose question is
// "does the live cn=config match what the CR declares", so a reader moving
// between them does not have to check whether the word is spelled the same.
const reasonConverged = "Converged"

// retiredStartupConfigCondition is the condition an operator before ADR-056
// published on both SlapdCluster and SlapdDatabase. The startup-only class it
// reported on is retired (ADR-056 decision 6), so each controller removes it.
const retiredStartupConfigCondition = "StartupConfigConverged"

// replicationModeConsumerOnly is spec.replication.mode for a cluster that only
// pulls from its external peers (ADR-010).
const replicationModeConsumerOnly = "consumer-only"
