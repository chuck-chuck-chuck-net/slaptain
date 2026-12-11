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
	"fmt"
	"sort"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The session log restart (ADR-056 decision 8).
//
// The init container sets a journal-backed data database's session log source
// at every pod start, from the pod's own slapd.d (decision 2). A database the
// operator creates on a running pod, which is every database of a new cluster,
// is not in slapd.d when the init container runs, and slapd cannot take the
// source live. So the operator restarts such a pod: it deletes it, the
// StatefulSet recreates it on the same volumes, and the init container sets the
// source. One pod at a time, only while the read-write fleet is Ready and
// settled. Everything is derived from this pass's readings; nothing is stored.

// journalSourceReading is one journal-backed data database on one pod, as that
// pod's cn=config shows it.
type journalSourceReading struct {
	Database string    // the data database's DN in cn=config
	Journal  string    // its accesslog overlay's olcAccessLogDB
	Sourced  bool      // its syncprov overlay sources the session log from Journal
	Created  time.Time // the syncprov overlay's createTimestamp; zero when unread
	ReadOnly bool      // the data database reads olcReadOnly TRUE: an ADR-036 hold
}

// sessionlogPodState is what one pass knows about one read-write pod.
type sessionlogPodState struct {
	Name         string
	Ready        bool
	Terminating  bool
	InitFinished time.Time // when the pod's init container finished; zero when unknown
	Read         bool      // its cn=config was read this pass
	Journals     []journalSourceReading
}

// sessionlogRestartGate is the cluster-wide state the restart waits on.
type sessionlogRestartGate struct {
	Restoring bool  // a restore of any kind is in progress
	Rolling   bool  // the StatefulSet is rolling out a new revision
	Replicas  int32 // declared read-write replicas
	// Journals are the journals every read-write pod should carry: one per
	// journal-backed SlapdDatabase of the cluster. A pod is restarted only
	// once all of them are in its cn=config, so it restarts once, not once
	// per database.
	Journals []string
	// AuthorshipHeld names the pods some SlapdDatabase of the cluster holds
	// read-only (ADR-036). Such a pod restarts after the hold is released: a
	// restart now would cost it its refill.
	AuthorshipHeld map[string]bool
}

// authorshipHeldPods names every pod any SlapdDatabase of the cluster lists
// in status.authorshipHolds. Pure.
func authorshipHeldPods(dbs []ldapv1alpha1.SlapdDatabase, sc *ldapv1alpha1.SlapdCluster) map[string]bool {
	held := map[string]bool{}
	for i := range dbs {
		if dbs[i].Spec.ClusterRef != sc.Name {
			continue
		}
		for _, h := range dbs[i].Status.AuthorshipHolds {
			held[h.Pod] = true
		}
	}
	return held
}

// sessionlogRestart names a pod that needs a restart and why.
type sessionlogRestart struct {
	Pod    string
	Reason string
	Stuck  bool // a restart would not help; named, never restarted
	Held   bool // a declared database is not on the pod yet; named, restarted later
}

// declaredJournals lists the journal every read-write pod of the cluster
// should carry, one per journal-backed SlapdDatabase of it: the same predicate
// the SlapdDatabase controller creates the accesslog by (replication on, not
// consumer-only, delta-sync on the database). A database being deleted is not
// declared. Pure.
func declaredJournals(dbs []ldapv1alpha1.SlapdDatabase, sc *ldapv1alpha1.SlapdCluster) []string {
	if !sc.Spec.Replication.Enabled || sc.IsConsumerOnly() {
		return nil
	}
	var out []string
	for i := range dbs {
		sd := &dbs[i]
		if sd.Spec.ClusterRef != sc.Name || sd.DeletionTimestamp != nil || !sd.DeltaSyncEnabled() {
			continue
		}
		out = append(out, ldapv1alpha1.AccesslogSuffix(sd.Name))
	}
	sort.Strings(out)
	return out
}

// anyReadOnly reports whether one of a pod's journal-backed databases reads
// olcReadOnly TRUE. ADR-036 makes olcReadOnly the hold itself, and the pod's
// own cn=config shows it before any SlapdDatabase status does. Pure.
func anyReadOnly(journals []journalSourceReading) bool {
	for _, j := range journals {
		if j.ReadOnly {
			return true
		}
	}
	return false
}

// missingJournals lists the declared journals a pod's cn=config does not show
// yet. Pure.
func missingJournals(p sessionlogPodState, declared []string) []string {
	var missing []string
	for _, want := range declared {
		found := false
		for _, j := range p.Journals {
			if sameDN(j.Journal, want) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, want)
		}
	}
	return missing
}

// sameDN compares two DNs as DNs, case and spacing aside, falling back to a
// case-insensitive string comparison for a value that does not parse.
func sameDN(a, b string) bool {
	da, errA := ldap.ParseDN(a)
	db, errB := ldap.ParseDN(b)
	if errA != nil || errB != nil {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	return da.EqualFold(db)
}

// parentDN strips an overlay's own RDN. An overlay RDN (olcOverlay={N}name)
// never carries a comma.
func parentDN(dn string) string {
	_, parent, _ := strings.Cut(dn, ",")
	return parent
}

// readJournalSources reads the journal-backed data databases out of one pod's
// cn=config entries: every database, syncprov overlay and accesslog overlay,
// with olcSuffix, olcReadOnly, olcAccessLogDB, olcSpSessionlogSource and
// createTimestamp.
//
// A database is reported only where the init container would act on it: one
// accesslog overlay naming a journal that is a configured database, and one
// syncprov overlay. Anything else the init container refuses, so a restart
// could not help, and the database is left out. Pure.
func readJournalSources(entries []*ldap.Entry) []journalSourceReading {
	var suffixes []string
	syncprov := map[string][]*ldap.Entry{}
	accesslog := map[string][]*ldap.Entry{}
	var databases []string
	readOnly := map[string]bool{}
	for _, e := range entries {
		rdn, _, _ := strings.Cut(e.DN, ",")
		rdn = strings.ToLower(rdn)
		switch {
		case strings.HasPrefix(rdn, "olcoverlay=") && strings.HasSuffix(rdn, "syncprov"):
			key := strings.ToLower(parentDN(e.DN))
			syncprov[key] = append(syncprov[key], e)
		case strings.HasPrefix(rdn, "olcoverlay=") && strings.HasSuffix(rdn, "accesslog"):
			key := strings.ToLower(parentDN(e.DN))
			accesslog[key] = append(accesslog[key], e)
		case strings.HasPrefix(rdn, "olcdatabase="):
			databases = append(databases, e.DN)
			readOnly[strings.ToLower(e.DN)] = strings.EqualFold(
				strings.TrimSpace(e.GetEqualFoldAttributeValue("olcReadOnly")), "TRUE")
			suffixes = append(suffixes, e.GetEqualFoldAttributeValues("olcSuffix")...)
		}
	}
	configured := func(suffix string) bool {
		for _, s := range suffixes {
			if sameDN(s, suffix) {
				return true
			}
		}
		return false
	}
	var out []journalSourceReading
	for _, db := range databases {
		key := strings.ToLower(db)
		logs, provs := accesslog[key], syncprov[key]
		if len(logs) != 1 || len(provs) != 1 {
			continue
		}
		journals := logs[0].GetEqualFoldAttributeValues("olcAccessLogDB")
		if len(journals) != 1 || !configured(journals[0]) {
			continue
		}
		journal := strings.TrimSpace(journals[0])
		sources := provs[0].GetEqualFoldAttributeValues("olcSpSessionlogSource")
		reading := journalSourceReading{
			Database: db,
			Journal:  journal,
			Sourced:  len(sources) == 1 && sameDN(sources[0], journal),
			ReadOnly: readOnly[key],
		}
		if ts := provs[0].GetEqualFoldAttributeValue("createTimestamp"); ts != "" {
			if t, err := time.Parse("20060102150405Z", ts); err == nil {
				reading.Created = t
			}
		}
		out = append(out, reading)
	}
	return out
}

// sessionlogRestartReason says why a read-write pod needs a restart to take a
// session log source, or "" when it does not. A restart helps only for a
// database whose syncprov overlay was created after the pod's init container
// ran: an overlay the init container saw and still left without a source was
// refused, or the init image predates ADR-056, and restarting again would loop.
// Unknown times decide nothing. Pure.
func sessionlogRestartReason(p sessionlogPodState) string {
	if !p.Read || p.InitFinished.IsZero() {
		return ""
	}
	var missing []string
	for _, j := range p.Journals {
		if j.Sourced || j.Created.Before(p.InitFinished) { // a zero Created is before anything
			continue
		}
		missing = append(missing, j.Database)
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("%s was created after the pod started and has no session log "+
		"until its journal is set at the next start (ADR-056)", strings.Join(missing, ", "))
}

// sessionlogStuckReason says why a read-write pod lacks a session log source
// that a restart would not bring, or "" when it does not: a database whose
// syncprov overlay already existed when the pod's init container ran, and
// still has no source. The init container declined (refused on doubt) or
// predates ADR-056. Pure.
func sessionlogStuckReason(p sessionlogPodState) string {
	if !p.Read { // an unknown InitFinished is zero, and nothing is before it
		return ""
	}
	var stuck []string
	for _, j := range p.Journals {
		if !j.Sourced && j.Created.Before(p.InitFinished) {
			stuck = append(stuck, j.Database)
		}
	}
	if len(stuck) == 0 {
		return ""
	}
	return fmt.Sprintf("%s lacks the journal session log source; its init container did not set it "+
		"(pinned pre-ADR-056 image, or refused on doubt: see the init container's log); not restarted",
		strings.Join(stuck, ", "))
}

// planSessionlogRestart picks at most one read-write pod to restart this pass,
// and lists every pod that needs one, and every pod a restart would not help
// (Stuck: named, never restarted). It restarts only when every declared
// read-write pod exists, is Ready and is not terminating, no restore is in
// progress and the StatefulSet is not rolling; a pod is restarted only once
// every declared journal is in its cn=config and no ADR-036 authorship hold is
// on it (Held until then), so a pod born without its databases restarts once,
// after its refill; otherwise every qualifying pod
// waits for a later pass. The first qualifying pod by name goes first. Pure.
func planSessionlogRestart(pods []sessionlogPodState, gate sessionlogRestartGate) (string, []sessionlogRestart) {
	var waiting []sessionlogRestart
	settled := !gate.Restoring && !gate.Rolling && int32(len(pods)) == gate.Replicas
	for _, p := range pods {
		if !p.Ready || p.Terminating {
			settled = false
		}
		if reason := sessionlogRestartReason(p); reason != "" {
			if gate.AuthorshipHeld[p.Name] || anyReadOnly(p.Journals) {
				waiting = append(waiting, sessionlogRestart{Pod: p.Name, Held: true, Reason: "waiting for its " +
					"authorship hold to be released before its session-log restart (ADR-036, ADR-056)"})
			} else if missing := missingJournals(p, gate.Journals); len(missing) > 0 {
				waiting = append(waiting, sessionlogRestart{Pod: p.Name, Held: true, Reason: fmt.Sprintf(
					"waiting for %s to be created before its session-log restart (ADR-056)",
					strings.Join(missing, ", "))})
			} else {
				waiting = append(waiting, sessionlogRestart{Pod: p.Name, Reason: reason})
			}
		} else if reason := sessionlogStuckReason(p); reason != "" {
			waiting = append(waiting, sessionlogRestart{Pod: p.Name, Reason: reason, Stuck: true})
		}
	}
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].Pod < waiting[j].Pod })
	if !settled {
		return "", waiting
	}
	for _, w := range waiting {
		if !w.Stuck && !w.Held {
			return w.Pod, waiting
		}
	}
	return "", waiting
}

// restartForSessionlog builds this pass's pod states from the readings the
// tunables pass made, decides with planSessionlogRestart, and deletes at most
// one read-write pod. It returns every pod that needs a restart, for the Ready
// condition. Read-only pods are never read and never restarted: they carry no
// journal. A failed delete is logged and retried on a later pass.
func (r *SlapdClusterReconciler) restartForSessionlog(
	ctx context.Context,
	sc *ldapv1alpha1.SlapdCluster,
	sts *appsv1.StatefulSet,
	databases []ldapv1alpha1.SlapdDatabase,
	journals map[string][]journalSourceReading,
) []sessionlogRestart {
	log := logf.FromContext(ctx)
	if len(journals) == 0 {
		return nil
	}
	podList := &corev1.PodList{}
	if err := r.List(ctx, podList,
		client.InNamespace(sc.Namespace),
		client.MatchingLabels(selectorLabels(sc.Name)),
	); err != nil {
		log.Info("could not list the read-write pods; no session log restart this pass", "err", err)
		return nil
	}
	replicas := sc.Spec.Replicas
	if replicas == 0 {
		replicas = 1
	}
	byName := map[string]*corev1.Pod{}
	for i := range podList.Items {
		byName[podList.Items[i].Name] = &podList.Items[i]
	}
	var pods []sessionlogPodState
	for o := range replicas {
		name := statefulSetPodName(sc.Name, o)
		p := byName[name]
		if p == nil {
			continue
		}
		readings, read := journals[name]
		pods = append(pods, sessionlogPodState{
			Name:         name,
			Ready:        podReportsReady(p),
			Terminating:  p.DeletionTimestamp != nil,
			InitFinished: initFinished(p),
			Read:         read,
			Journals:     readings,
		})
	}
	gate := sessionlogRestartGate{
		Restoring: sc.Status.Restore != nil || sc.Status.Phase == ldapv1alpha1.PhaseRestoring,
		Rolling:   sts.Status.CurrentRevision != sts.Status.UpdateRevision,
		Replicas:  replicas,
		Journals:  declaredJournals(databases, sc),
		// A courtesy, not a guard: a held pod restarted now would refill.
		AuthorshipHeld: authorshipHeldPods(databases, sc),
	}
	restart, waiting := planSessionlogRestart(pods, gate)
	if restart == "" {
		return waiting
	}
	reason := ""
	for _, w := range waiting {
		if w.Pod == restart {
			reason = w.Reason
		}
	}
	pod := byName[restart]
	if err := r.Delete(ctx, pod, client.Preconditions{UID: &pod.UID}); err != nil && !apierrors.IsNotFound(err) {
		log.Info("could not restart the pod for its session log; will retry", "pod", restart, "err", err)
		return waiting
	}
	log.Info("restarted a read-write pod so its init container sets the session log source",
		"pod", restart, "reason", reason)
	return waiting
}

// initFinished is when the pod's init container last finished, or zero.
func initFinished(p *corev1.Pod) time.Time {
	for _, cs := range p.Status.InitContainerStatuses {
		if cs.Name == "init" && cs.State.Terminated != nil {
			return cs.State.Terminated.FinishedAt.Time
		}
	}
	return time.Time{}
}

// noteSessionlogWaiting names the pods waiting for their session log restart on
// the Ready condition, which setReadyPhase has just written.
func noteSessionlogWaiting(sc *ldapv1alpha1.SlapdCluster, waiting []sessionlogRestart) {
	clause := sessionlogWaitingMessage(waiting)
	if clause == "" {
		return
	}
	if c := meta.FindStatusCondition(sc.Status.Conditions, conditionReady); c != nil {
		c.Message += clause
	}
}

// sessionlogWaitingMessage is the clause the Ready condition carries while a
// read-write pod waits for its session log restart.
func sessionlogWaitingMessage(waiting []sessionlogRestart) string {
	if len(waiting) == 0 {
		return ""
	}
	var restarting, stuck []string
	for _, w := range waiting {
		if w.Stuck || w.Held {
			stuck = append(stuck, w.Pod+" ("+w.Reason+")")
		} else {
			restarting = append(restarting, w.Pod)
		}
	}
	out := ""
	if len(restarting) > 0 {
		out += "; restarting one at a time so the init container sets the session log source " +
			"(ADR-056): " + strings.Join(restarting, ", ")
	}
	if len(stuck) > 0 {
		out += "; not restarting (ADR-056): " + strings.Join(stuck, "; ")
	}
	return out
}
