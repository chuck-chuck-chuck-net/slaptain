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
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// forceWritableRetry is how soon a Pending request looks again.
const forceWritableRetry = 15 * time.Second

// SlapdForceWritableReconciler honours SlapdForceWritable requests (ADR-036
// decision 5, amendment of 2026-12-03). It reads every held pod of every named
// database before releasing any, because NoPriorHistory is all-or-nothing,
// and it writes only olcReadOnly: FALSE, the gate's own release value, on the
// connection that read the pod's local contextCSN.
type SlapdForceWritableReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Gate reads the evidence exactly as the authorship gate does: the same
	// witnesses, the same identities, the same PVC lookups.
	Gate     *SlapdDatabaseReconciler
	Recorder events.EventRecorder
}

// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdforcewritables,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdforcewritables/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// heldCopy is one held database on one pod, with the connection its local
// value was read on, kept open until the release is written.
type heldCopy struct {
	target forceTarget
	conn   *ldap.Conn
	dataDN string
	host   string
}

func (r *SlapdForceWritableReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	sfw := &ldapv1alpha1.SlapdForceWritable{}
	if err := r.Get(ctx, req.NamespacedName, sfw); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if sfw.IsTerminal() {
		return ctrl.Result{}, nil
	}

	pending := func(reason, msg string) (ctrl.Result, error) {
		return ctrl.Result{RequeueAfter: forceWritableRetry},
			r.setStatus(ctx, sfw, ldapv1alpha1.ForceWritablePending, reason, msg, nil, false)
	}

	sc := &ldapv1alpha1.SlapdCluster{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: sfw.Namespace, Name: sfw.Spec.ClusterRef}, sc); err != nil {
		if apierrors.IsNotFound(err) {
			return pending("ClusterNotFound", fmt.Sprintf("SlapdCluster %q does not exist", sfw.Spec.ClusterRef))
		}
		return ctrl.Result{}, err
	}
	if err := resolveMeshWiring(ctx, r.Client, sc, r.Gate.SiteName); err != nil {
		return pending("MeshUnresolved", err.Error())
	}
	if sc.IsConsumerOnly() {
		return r.decide(ctx, sfw, forceDecision{Reason: "ConsumerOnly",
			Message: "the cluster is consumer-only: its databases are read-only by mode, not held by the gate"}, nil)
	}

	dbs, missing, err := r.namedDatabases(ctx, sfw, sc)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(missing) > 0 {
		return pending("DatabaseNotFound", "no SlapdDatabase of cluster "+sc.Name+" named "+strings.Join(missing, ", "))
	}

	configPW, err := r.Gate.getClusterConfigPassword(ctx, sc)
	if err != nil {
		return pending("CredentialsUnreadable", err.Error())
	}

	var held []heldCopy
	var unassessed []string
	defer func() {
		for _, h := range held {
			closeConn(ctx, h.conn)
		}
	}()
	for i := range dbs {
		sd := &dbs[i]
		rootPW, err := r.Gate.getDatabaseRootPassword(ctx, sd)
		if err != nil {
			return pending("CredentialsUnreadable", err.Error())
		}
		for ordinal := range declaredReplicas(sc) {
			h, waiting, err := r.readCopy(ctx, sc, sd, ordinal, configPW, rootPW)
			if err != nil {
				// Not released, and not waited for: a pod that cannot be read
				// is what a lost node or a partition looks like, the cases
				// this request exists for.
				pod := fmt.Sprintf("%s-%d (%s)", sc.Name, ordinal, sd.Name)
				log.Info("SlapdForceWritable: a copy could not be read and is not assessed",
					"request", sfw.Name, "pod", pod, "err", err)
				unassessed = append(unassessed, pod)
				continue
			}
			if waiting != "" {
				return pending("DatabaseNotOnPod", waiting)
			}
			if h != nil {
				held = append(held, *h)
			}
		}
	}

	targets := make([]forceTarget, len(held))
	for i, h := range held {
		targets[i] = h.target
	}
	d := decideForceWritable(string(sfw.Spec.Assertion), targets, unassessed)
	if !d.Honour {
		return r.decide(ctx, sfw, d, targets)
	}

	// Recorded before the first write: once a copy is released, nothing else
	// remembers what it was released over.
	evidence := forceEvidence(targets)
	if err := r.setStatus(ctx, sfw, ldapv1alpha1.ForceWritablePending, "Releasing",
		"releasing "+fmt.Sprint(len(held))+" held database copies", evidence, true); err != nil {
		return ctrl.Result{}, err
	}
	for i, h := range held {
		mod := ldap.NewModifyRequest(h.dataDN, nil)
		mod.Replace("olcReadOnly", []string{olcFalse})
		if err := guardedModify(h.conn, mod); err != nil {
			// Released copies read FALSE on the next pass and are no longer
			// held; their records are kept (mergeEvidence).
			return pending("ReleaseFailed", fmt.Sprintf("release %s at %s: %v", h.target.Database, h.host, err))
		}
		evidence[i].Released = true
		log.Info("released a held database by SlapdForceWritable (ADR-036)",
			"request", sfw.Name, "assertion", sfw.Spec.Assertion, "database", h.target.Database, "pod", h.target.Pod)
	}
	return r.decide(ctx, sfw, d, nil, evidence...)
}

// namedDatabases returns the cluster's SlapdDatabases the request names (all
// of them when it names none), sorted, and the names that matched nothing.
func (r *SlapdForceWritableReconciler) namedDatabases(
	ctx context.Context, sfw *ldapv1alpha1.SlapdForceWritable, sc *ldapv1alpha1.SlapdCluster,
) ([]ldapv1alpha1.SlapdDatabase, []string, error) {
	list := &ldapv1alpha1.SlapdDatabaseList{}
	if err := r.List(ctx, list, client.InNamespace(sfw.Namespace)); err != nil {
		return nil, nil, err
	}
	byName := map[string]ldapv1alpha1.SlapdDatabase{}
	for _, sd := range list.Items {
		if sd.Spec.ClusterRef == sc.Name {
			byName[sd.Name] = sd
		}
	}
	names := sfw.Spec.Databases
	if len(names) == 0 {
		for name := range byName {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var dbs []ldapv1alpha1.SlapdDatabase
	var missing []string
	for _, name := range names {
		sd, ok := byName[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		dbs = append(dbs, sd)
	}
	return dbs, missing, nil
}

// readCopy reads one database on one read-write pod. It returns the copy when
// the gate holds it, nil when the pod does not exist or the copy is not held,
// and a non-empty waiting message when the database is not on the pod yet.
func (r *SlapdForceWritableReconciler) readCopy(
	ctx context.Context, sc *ldapv1alpha1.SlapdCluster, sd *ldapv1alpha1.SlapdDatabase,
	ordinal int32, configPW, rootPW string,
) (*heldCopy, string, error) {
	podName := fmt.Sprintf("%s-%d", sc.Name, ordinal)
	if err := r.Get(ctx, client.ObjectKey{Namespace: sc.Namespace, Name: podName}, &corev1.Pod{}); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, "", nil // no pod, nothing held
		}
		return nil, "", err
	}
	host := fmt.Sprintf("%s.%s-headless.%s.svc.%s", podName, sc.Name, sc.Namespace, r.Gate.ClusterDomain)
	conn, err := ldap.DialURL(fmt.Sprintf("%s://%s:%d", schemeLDAP, host, ldapContainerPort),
		ldap.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}))
	if err != nil {
		return nil, "", fmt.Errorf("dial %s: %w", host, err)
	}
	keep := false
	defer func() {
		if !keep {
			closeConn(ctx, conn)
		}
	}()
	conn.SetTimeout(ldapRequestTimeout)
	if err := conn.Bind(configAdminDN, configPW); err != nil {
		return nil, "", fmt.Errorf("bind cn=admin,cn=config at %s: %w", host, err)
	}
	dataDN, err := findDataDBDNOptional(conn, sd.Spec.Suffix)
	if err != nil {
		return nil, "", fmt.Errorf("find %s at %s: %w", sd.Spec.Suffix, host, err)
	}
	if dataDN == "" {
		return nil, fmt.Sprintf("database %s is not on %s yet", sd.Name, podName), nil
	}
	sr, err := conn.Search(ldap.NewSearchRequest(dataDN, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		1, 0, false, "(objectClass=*)", []string{"olcReadOnly"}, nil))
	if err != nil || len(sr.Entries) == 0 {
		return nil, "", fmt.Errorf("read olcReadOnly of %s at %s: %v", sd.Name, host, err)
	}
	if !strings.EqualFold(sr.Entries[0].GetEqualFoldAttributeValue("olcReadOnly"), olcTrue) {
		return nil, "", nil
	}
	ev, err := r.Gate.authorshipEvidenceFor(ctx, conn, host, configPW, rootPW, sd, sc, ordinal)
	if err != nil {
		return nil, "", err
	}
	v := decideAuthorship(ev)
	if v.Release {
		// The gate releases this one itself on its next pass.
		return nil, "", nil
	}
	keep = true
	return &heldCopy{
		target: forceTarget{Database: sd.Name, Pod: podName, Evidence: ev, Verdict: v},
		conn:   conn, dataDN: dataDN, host: host,
	}, "", nil
}

// decide records a terminal outcome: Honoured with evidence, or Refused with
// the evidence the refusal rested on.
func (r *SlapdForceWritableReconciler) decide(
	ctx context.Context, sfw *ldapv1alpha1.SlapdForceWritable, d forceDecision,
	targets []forceTarget, evidence ...ldapv1alpha1.ForceWritableEvidence,
) (ctrl.Result, error) {
	phase := ldapv1alpha1.ForceWritableRefused
	eventType := corev1.EventTypeWarning
	if d.Honour {
		phase = ldapv1alpha1.ForceWritableHonoured
		eventType = corev1.EventTypeNormal
	}
	if evidence == nil && targets != nil {
		evidence = forceEvidence(targets)
	}
	if r.Recorder != nil {
		r.Recorder.Eventf(sfw, nil, eventType, d.Reason, "ForceWritable", "%s (%s: %q)",
			d.Message, sfw.Spec.Assertion, sfw.Spec.Reason)
	}
	return ctrl.Result{}, r.setStatus(ctx, sfw, phase, d.Reason, d.Message, evidence, true)
}

func (r *SlapdForceWritableReconciler) setStatus(
	ctx context.Context, sfw *ldapv1alpha1.SlapdForceWritable, phase ldapv1alpha1.ForceWritablePhase,
	reason, msg string, evidence []ldapv1alpha1.ForceWritableEvidence, setEvidence bool,
) error {
	if setEvidence {
		sfw.Status.Evidence = mergeEvidence(sfw.Status.Evidence, evidence)
	}
	sfw.Status.Phase, sfw.Status.Reason, sfw.Status.Message = phase, reason, msg
	if phase != ldapv1alpha1.ForceWritablePending {
		now := metav1.Now()
		sfw.Status.DecidedAt = &now
	}
	return r.Status().Update(ctx, sfw)
}

// mergeEvidence keeps the records of copies a previous pass released, which a
// later pass no longer sees as held, and takes the rest from this pass.
func mergeEvidence(prev, cur []ldapv1alpha1.ForceWritableEvidence) []ldapv1alpha1.ForceWritableEvidence {
	key := func(e ldapv1alpha1.ForceWritableEvidence) string { return e.Database + "/" + e.Pod }
	seen := map[string]bool{}
	for _, e := range cur {
		seen[key(e)] = true
	}
	out := slices.Clone(cur)
	for _, e := range prev {
		if e.Released && !seen[key(e)] {
			out = append(out, e)
		}
	}
	return out
}

// forceEvidence turns the gate's readings into the status record: for each
// held copy, every witness asked and its value under that pod's serverID.
func forceEvidence(targets []forceTarget) []ldapv1alpha1.ForceWritableEvidence {
	out := make([]ldapv1alpha1.ForceWritableEvidence, 0, len(targets))
	for _, t := range targets {
		ev := t.Evidence
		reading := func(w witnessReading) ldapv1alpha1.ForceWritableReading {
			v, _ := sidValue(w.ContextCSN, ev.OwnSID)
			return ldapv1alpha1.ForceWritableReading{Witness: w.Name, Answered: w.Answered, ContextCSN: v}
		}
		local, _ := sidValue(ev.Local, ev.OwnSID)
		rec := ldapv1alpha1.ForceWritableEvidence{
			Database: t.Database, Pod: t.Pod, ServerID: int32(ev.OwnSID), //nolint:gosec // serverIDs are below 4096
			HoldReason: t.Verdict.Reason, LocalContextCSN: local,
		}
		for _, w := range ev.LocalWitnesses {
			rec.Readings = append(rec.Readings, reading(w))
		}
		for _, site := range ev.Sites {
			if len(site.Pods) == 0 {
				rec.Readings = append(rec.Readings, ldapv1alpha1.ForceWritableReading{Witness: site.Site})
			}
			for _, w := range site.Pods {
				rec.Readings = append(rec.Readings, reading(w))
			}
		}
		for _, w := range ev.ReadOnly {
			rec.Readings = append(rec.Readings, reading(w))
		}
		out = append(out, rec)
	}
	return out
}

// SetupWithManager sets up the controller with the Manager.
func (r *SlapdForceWritableReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&ldapv1alpha1.SlapdForceWritable{}).
		Named("slapdforcewritable").
		Complete(r)
}
