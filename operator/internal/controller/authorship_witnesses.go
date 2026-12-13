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
	"errors"
	"fmt"
	"strings"

	"github.com/go-ldap/ldap/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// The authorship gate's I/O (ADR-036): reading the local value on the
// connection the release is written on, assembling the witnesses, and the one
// write of olcReadOnly. The decisions are in authorship_gate.go.

// authorshipObservation is one read-write pod's outcome of this pass:
// whether its olcReadOnly was read at all, and its hold if it is held.
type authorshipObservation struct {
	pod      string
	assessed bool
	hold     *ldapv1alpha1.AuthorshipHold
}

// authorshipOutcome splits one pass's observations into the holds to publish
// and the pods whose olcReadOnly could not be read.
func authorshipOutcome(obs []authorshipObservation) (holds []ldapv1alpha1.AuthorshipHold, unassessed []string) {
	for _, o := range obs {
		switch {
		case !o.assessed:
			unassessed = append(unassessed, o.pod)
		case o.hold != nil:
			holds = append(holds, *o.hold)
		}
	}
	return holds, unassessed
}

// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get

// convergeReadOnly reads the data database's olcReadOnly on one read-write pod
// and writes what readOnlyWrite decides; a release also lifts the hold clause
// and restores the declared noSync, in the same modify (releaseModify). A held database in peer mode is
// evaluated first; the verdict is bound to the incarnation it describes by
// reading the local contextCSN and writing the release on the same connection,
// which a rebuilt pod's new slapd process would have broken.
//
// conn arrives bound as the config admin and is returned bound as it.
func (r *SlapdDatabaseReconciler) convergeReadOnly(
	ctx context.Context,
	conn *ldap.Conn,
	host, dataDN, configPW, rootPW string,
	sd *ldapv1alpha1.SlapdDatabase,
	sc *ldapv1alpha1.SlapdCluster,
	ordinal int32,
	obs *authorshipObservation,
) error {
	log := logf.FromContext(ctx)

	sr, err := conn.Search(ldap.NewSearchRequest(
		dataDN, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		1, 0, false, "(objectClass=*)", []string{"olcReadOnly", attrOlcAccess, "olcDbNoSync"}, nil,
	))
	if err != nil {
		return fmt.Errorf("read olcReadOnly: %w", err)
	}
	if len(sr.Entries) == 0 {
		return fmt.Errorf("no entry at %s", dataDN)
	}
	entry := sr.Entries[0]
	current := entry.GetEqualFoldAttributeValue("olcReadOnly")
	obs.assessed = true

	consumerOnly := sc.IsConsumerOnly()
	var verdict *authorshipVerdict
	if authorshipHeld(consumerOnly, current) {
		v, err := r.evaluateAuthorship(ctx, conn, host, configPW, rootPW, sd, sc, ordinal)
		if err != nil {
			return err
		}
		verdict = &v
		if !v.Release {
			sid := sc.Spec.Replication.ServerIDBase + ordinal + 1
			obs.hold = &ldapv1alpha1.AuthorshipHold{
				Pod: obs.pod, Ordinal: ordinal, ServerID: sid,
				Reason: v.Reason, WaitingFor: v.WaitingFor, ReportedBy: v.ReportedBy, Missing: v.Missing,
			}
		}
	}

	want := readOnlyWrite(consumerOnly, current, verdict)
	if want == "" {
		return nil
	}
	if want == olcFalse {
		// The release lifts the hold clause and restores the declared noSync
		// in the same modify (releaseModify).
		log.Info("authorship recovered: releasing the data database for writes (ADR-036)",
			"host", host, "suffix", sd.Spec.Suffix)
		return conn.Modify(releaseModify(dataDN, declaredDataACLs(sd, sc),
			entry.GetEqualFoldAttributeValues(attrOlcAccess), desiredNoSync(sd, sc),
			entry.GetEqualFoldAttributeValue("olcDbNoSync")))
	}
	log.Info("aligning olcReadOnly", "host", host, "from", current, "to", want)
	mod := ldap.NewModifyRequest(dataDN, nil)
	mod.Replace("olcReadOnly", []string{want})
	return conn.Modify(mod)
}

// readAuthorshipHeld reads whether a data database is held by the gate
// (authorshipHeld). The ACL list and olcDbNoSync of the same pass follow it.
func readAuthorshipHeld(conn *ldap.Conn, dataDN string, consumerOnly bool) (bool, error) {
	sr, err := conn.Search(ldap.NewSearchRequest(
		dataDN, ldap.ScopeBaseObject, ldap.NeverDerefAliases,
		1, 0, false, "(objectClass=*)", []string{"olcReadOnly"}, nil,
	))
	if err != nil {
		return false, err
	}
	if len(sr.Entries) == 0 {
		return false, fmt.Errorf("no entry at %s", dataDN)
	}
	return authorshipHeld(consumerOnly, sr.Entries[0].GetEqualFoldAttributeValue("olcReadOnly")), nil
}

// evaluateAuthorship gathers the evidence for one held database on one pod and
// decides. The local contextCSN is read on conn, rebound as the data rootDN,
// and conn is rebound as the config admin before returning.
func (r *SlapdDatabaseReconciler) evaluateAuthorship(
	ctx context.Context,
	conn *ldap.Conn,
	host, configPW, rootPW string,
	sd *ldapv1alpha1.SlapdDatabase,
	sc *ldapv1alpha1.SlapdCluster,
	ordinal int32,
) (authorshipVerdict, error) {
	rootDN := dataRootDN(sd)
	if err := conn.Bind(rootDN, rootPW); err != nil {
		return authorshipVerdict{}, fmt.Errorf("bind %s at %s for the authorship gate: %w", rootDN, host, err)
	}
	local, readErr := searchContextCSN(conn, sd.Spec.Suffix)
	if err := conn.Bind(configAdminDN, configPW); err != nil {
		return authorshipVerdict{}, fmt.Errorf("rebind cn=admin,cn=config at %s: %w", host, err)
	}
	if readErr != nil {
		return authorshipVerdict{}, fmt.Errorf("read the local contextCSN at %s: %w", host, readErr)
	}

	ev := authorshipEvidence{
		OwnSID: int(sc.Spec.Replication.ServerIDBase + ordinal + 1),
		Local:  local,
	}
	// A database that does not replicate has no witness: nothing can bring
	// its history back, and nothing can suppress it either.
	if sc.Spec.Replication.Enabled && sd.ReplicationEnabled() {
		r.gatherWitnesses(ctx, &ev, sd, sc, ordinal, rootDN, rootPW)
	}
	return decideAuthorship(ev), nil
}

// gatherWitnesses fills the witness lists of ev (ADR-036 decision 3, as
// amended 2026-12-02).
func (r *SlapdDatabaseReconciler) gatherWitnesses(
	ctx context.Context,
	ev *authorshipEvidence,
	sd *ldapv1alpha1.SlapdDatabase,
	sc *ldapv1alpha1.SlapdCluster,
	ordinal int32,
	rootDN, rootPW string,
) {
	suffix := sd.Spec.Suffix
	// Local witnesses are pods of this cluster: the control channel (ADR-058).
	readLocal := func(name, headless string) witnessReading {
		host := fmt.Sprintf("%s.%s.%s.svc.%s", name, headless, sc.Namespace, r.ClusterDomain)
		conn, err := dialPod(ctx, r.Client, sc, r.ClusterDomain, host)
		if err != nil {
			return witnessReading{Name: name}
		}
		defer closeConn(ctx, conn)
		return readWitnessOnConn(conn, name, host, suffix, []string{rootDN}, rootPW)
	}

	// Local: every other ordinal below spec.replicas whose data PVC exists. A
	// PVC that does not exist holds no history; one created later is empty.
	for k := range declaredReplicas(sc) {
		if k == ordinal {
			continue
		}
		name := fmt.Sprintf("%s-%d", sc.Name, k)
		exists, err := r.dataPVCExists(ctx, sc.Namespace, "data-"+name)
		if err != nil {
			ev.LocalWitnesses = append(ev.LocalWitnesses, witnessReading{Name: name})
			continue
		}
		if !exists {
			continue
		}
		ev.LocalWitnesses = append(ev.LocalWitnesses, readLocal(name, sc.Name+"-headless"))
	}

	// Read-only pods: positive evidence only.
	for k := int32(0); k < sc.Spec.ReadReplicas; k++ {
		name := fmt.Sprintf("%s-readonly-%d", sc.Name, k)
		ev.ReadOnly = append(ev.ReadOnly, readLocal(name, sc.Name+"-readonly-headless"))
	}

	// Remote: one entry per declared peer site, read as exactly the identity
	// this cluster's stanza for it binds as.
	if len(sc.Spec.Replication.ExternalPeers) == 0 {
		return
	}
	replPassword, replErr := r.getDatabaseReplPassword(ctx, sd)
	for i := range sc.Spec.Replication.ExternalPeers {
		ep := &sc.Spec.Replication.ExternalPeers[i]
		site := siteReadings{Site: ep.Name}
		password, err := externalPeerPassword(ctx, r.Client, sc.Namespace, ep.BindPasswordSecretName)
		if err != nil || replErr != nil {
			ev.Sites = append(ev.Sites, site) // no pods: missing
			continue
		}
		bindDN, bindPW := externalBindIdentity(ep.BindDN, ep.BindPasswordSecretName, password, sd.Name, replPassword)
		uris := externalPeerURIs(ep, providerAddresses(externalPeerProviders(sc, ep)), sc.Spec.LDAP.TLS.Enabled)
		for _, uri := range uris {
			site.Pods = append(site.Pods, readWitness(ctx, ep.Name+" "+uri, uri, suffix, []string{bindDN}, bindPW))
		}
		ev.Sites = append(ev.Sites, site)
	}
}

// witnessFrom turns a contextCSN read into a reading. noSuchObject is an
// answer: the database or its suffix entry does not exist there, so that copy
// holds nothing. Any other failure is no answer.
func witnessFrom(name string, csns []string, err error) witnessReading {
	switch {
	case err == nil:
		return witnessReading{Name: name, Answered: true, ContextCSN: csns}
	case ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject):
		return witnessReading{Name: name, Answered: true}
	default:
		return witnessReading{Name: name}
	}
}

// dataPVCExists reads a PVC straight from the API server. PVCs are made by the
// StatefulSet from volumeClaimTemplates, which carry no cluster label, so the
// cache could only hold them unfiltered and cluster-wide (ADR-044); this read
// happens only while a database is held.
func (r *SlapdDatabaseReconciler) dataPVCExists(ctx context.Context, ns, name string) (bool, error) {
	if r.APIReader == nil {
		return false, errors.New("no API reader configured")
	}
	err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &corev1.PersistentVolumeClaim{})
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsNotFound(err):
		return false, nil
	default:
		return false, err
	}
}

// searchContextCSN reads contextCSN from the suffix entry on an already bound
// connection. A missing suffix entry (an empty or rebuilt database) holds
// nothing and is not an error.
func searchContextCSN(conn *ldap.Conn, suffix string) ([]string, error) {
	res, err := conn.Search(ldap.NewSearchRequest(
		suffix, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 0, 5, false,
		"(objectClass=*)", []string{"contextCSN"}, nil,
	))
	if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(res.Entries) == 0 {
		return nil, nil
	}
	return res.Entries[0].GetEqualFoldAttributeValues("contextCSN"), nil
}

// dataRootDN is the data database's rootDN: spec.rootDN, else cn=admin,<suffix>.
func dataRootDN(sd *ldapv1alpha1.SlapdDatabase) string {
	if sd.Spec.RootDN != "" {
		return sd.Spec.RootDN
	}
	return "cn=admin," + sd.Spec.Suffix
}

// readWitness asks one witness for its contextCSN of suffix. It first reads
// the rootDSE anonymously: a pod that does not serve the suffix has no such
// database, so it holds no history for it, and the bind is never tried — on a
// mesh, a database being added exists at one site before the others, and its
// replication identity with it, so a failed bind there could not be told from
// a wrong password. Only a pod that serves the suffix is bound to and read.
//
// readWitness dials a remote (cross-site) witness by URI; a local witness is
// dialled over the control channel and read with readWitnessOnConn.
func readWitness(ctx context.Context, name, uri, suffix string, bindDNs []string, bindPW string) witnessReading {
	conn, err := dialCSN(uri, strings.HasPrefix(uri, schemeLDAPS+"://"))
	if err != nil {
		return witnessReading{Name: name}
	}
	defer closeConn(ctx, conn)
	return readWitnessOnConn(conn, name, uri, suffix, bindDNs, bindPW)
}

// readWitnessOnConn is readWitness on an open connection; where names the
// server in error text.
func readWitnessOnConn(conn *ldap.Conn, name, where, suffix string, bindDNs []string, bindPW string) witnessReading {
	root, err := conn.Search(ldap.NewSearchRequest(
		"", ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 5, false,
		"(objectClass=*)", []string{"namingContexts"}, nil,
	))
	if err != nil || len(root.Entries) == 0 {
		return witnessReading{Name: name}
	}
	if !servesSuffix(root.Entries[0].GetEqualFoldAttributeValues("namingContexts"), suffix) {
		return witnessReading{Name: name, Answered: true}
	}
	csns, err := readCSNOnConn(conn, where, suffix, bindDNs, bindPW)
	return witnessFrom(name, csns, err)
}

// servesSuffix reports whether a rootDSE's namingContexts include suffix,
// compared as DNs. A parent or child suffix is a different database.
func servesSuffix(namingContexts []string, suffix string) bool {
	want, err := ldap.ParseDN(suffix)
	if err != nil {
		return false
	}
	for _, nc := range namingContexts {
		have, err := ldap.ParseDN(nc)
		if err == nil && have.EqualFold(want) {
			return true
		}
	}
	return false
}
