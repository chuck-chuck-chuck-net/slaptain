/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"fmt"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// Who the replication path authenticates as, in one place (ADR-027).
//
// Three surfaces name a bind identity and they must never disagree: the
// syncrepl stanza that PRESENTS the credential, the olcAccess rule that lets
// the bound identity READ, and the olcLimits value that decides HOW MUCH it may
// read. A DN that appears in two of the three is a silent replication defect —
// this project has already paid for that twice, once as an ACL nobody granted
// and once as a 500-entry limit nobody set (ADR-020's 2026-09-12 amendment). So
// every spelling of every identity originates here.
//
// There is exactly one identity: the node-local cn=repl-<db>,cn=slaptain-auth,
// converged on every pod from the database's Secret (ADR-027 decision 2).
//
// The replicated-tree entry cn=replication,<suffix> that preceded it was
// retired at ADR-027 migration step 4: the operator neither creates it nor
// grants it anything. On a cluster that predates step 4 the ENTRY remains —
// deleting it is a write into replicated data the operator does not own
// (ADR-026 R2) — but without a grant it can read nothing, so it is inert. That
// matters because it is create-only: rotating the Secret never changed its
// password, so while it was granted, a leaked replication password stayed a
// working read credential over the whole tree and its journal.
//
// A foreign provider with its own bind account (ADR-011) is reached through
// externalPeers[].bindDN, which wins verbatim in the stanza and, since step 4,
// in the operator's CSN monitoring of that peer too (peerCSNIdentity).

// replicationBindDN is the identity every syncrepl stanza and the operator's
// own CSN monitoring bind as: this database's node-local entry inside the
// per-pod authentication database.
//
// Delegates to the API package rather than re-spelling the DN: the derivation
// is observable contract (ADR-027 amendment 6), and a controller-local copy is
// exactly the drift this file exists to prevent.
func replicationBindDN(dbName string) string {
	return ldapv1alpha1.AuthIdentityDN(dbName)
}

// replicationACL is the operator-owned olcAccess rule prepended to a replicated
// data database: read on everything for the replication identity, then
// `by * break`, which is what lets the user's own spec.acls see the request at
// all.
func replicationACL(dbName string) string {
	return fmt.Sprintf(`to * by dn.exact="%s" read by * break`, replicationBindDN(dbName))
}

// accesslogACL is the single olcAccess rule an accesslog database carries
// (ADR-020 R1): read for the replication identity of the database it journals,
// nothing for anyone else.
//
// `by * none` rather than `by * break`, unchanged: a journal with no matching
// rule falls through to the frontend default of *read*, and a change journal
// carries the attribute values the data DB's own ACLs deny — the bypass was
// captured live before ADR-020 (an anonymous read returned a reqMod with a
// userPassword the data DB hides).
//
// No explicit rootDN grant (ADR-020 R3): olcRootDN is cn=admin,cn=config and a
// rootDN bypasses ACLs, so an ACL line restating that is noise a later reader
// mistakes for a requirement.
//
// Offline paths are unaffected (ADR-020 R4): slapcat/slapadd read the LMDB
// files directly and never evaluate ACLs.
func accesslogACL(dbName string) string {
	return fmt.Sprintf(`to * by dn.exact="%s" read by * none`, replicationBindDN(dbName))
}

// csnBindDNs returns the identities the operator's CSN monitoring of its OWN
// pods tries, in order, to read a database's contextCSN (ADR-008): the
// node-local identity, which every pod this operator manages carries. A list
// because doCSNQuery reports every candidate it tried; a cross-site peer is read
// through peerCSNIdentity instead.
func csnBindDNs(dbName string) []string {
	return []string{replicationBindDN(dbName)}
}

// peerCSNIdentity is the identity the operator reads an EXTERNAL peer's
// contextCSN as: exactly the one this cluster's syncrepl stanza for that peer
// binds as (externalBindIdentity), so monitoring and replication can never
// disagree about who is asking. Without overrides that is the derived
// node-local identity with the database's own password; with them, the peer's
// bindDN and the password from its bindPasswordSecretName (peerPassword) — the
// ADR-011 foreign-source case.
//
// Before step 4 the monitor tried the node-local DN and then guessed
// cn=replication,<suffix>, always with the LOCAL password. Against a foreign
// source that read the peer only when its replication password happened to
// equal ours.
func peerCSNIdentity(ep *ldapv1alpha1.ExternalPeer, peerPassword string, db databaseCSNInfo) ([]string, string) {
	dn, pw := externalBindIdentity(ep.BindDN, ep.BindPasswordSecretName, peerPassword, db.name, db.bindPW)
	return []string{dn}, pw
}

// ── The ordering gate ───────────────────────────────────────────────────────

// authIdentityState summarises one pass of identity convergence across a
// cluster's pods: whether every pod of each fleet now carries this database's
// entry in its node-local auth database.
type authIdentityState struct {
	// AllRWPodsConverged — every read-write pod's identity entry is present and
	// matches the Secret.
	AllRWPodsConverged bool
	// AllROPodsConverged — same for the read-only fleet. Recorded, but not part
	// of the gate; see below.
	AllROPodsConverged bool
}

// authIdentityReadyForStanzas decides whether syncrepl stanzas may be written
// this pass — the failure-semantics revision ADR-027's amendment (deviation 3)
// scheduled for exactly this milestone.
//
// While nothing bound as the node-local identity, failing to write it was
// harmless and the step was deliberately best-effort so it could never withhold
// a stanza. That posture inverts the moment a stanza names it: a provider
// without the entry rejects every consumer binding as it with err=49, and the
// link stays dead until the entry appears. So the entry must exist on every pod
// that acts as a PROVIDER before any consumer is told to bind as it.
//
// In an in-cluster mesh every RW pod is provider and consumer at once, which
// collapses the ordering requirement to a single fleet-wide predicate: write no
// stanzas at all until every RW pod carries the entry. Withholding is safe in
// both directions — on an upgrade the pods keep the stanzas they already have,
// which still name the legacy identity and still work; on a fresh cluster there
// are no stanzas yet, so the only cost is a requeue.
//
// The read-only fleet is excluded on purpose. Nothing ever binds TO an RO pod,
// so its entry is provisioning uniformity (ADR-027 amendment 2), not a
// precondition for anyone's stanza. Including it would let one unreachable RO
// replica withhold the entire mesh's replication configuration — a deadlock on
// a pod that is not on the path.
//
// What this does NOT cover, and cannot: an EXTERNAL peer. The operator has no
// authority over a remote site's auth database and no way to observe it, so a
// cross-site stanza is retry-only — the consumer binds, fails, and syncrepl
// retries until the remote site upgrades. That is the migration window ADR-027
// documents, and externalPeers[].bindDN is the handle for shortening it.
func authIdentityReadyForStanzas(s authIdentityState) bool {
	return s.AllRWPodsConverged
}

// resolveReplicasPerPeer picks the cross-site fan-out for one peer.
//
// Two levels, narrowest wins: the peer's own value, else the cluster-wide
// default, else 1. The cluster-wide level exists because a mesh cluster cannot
// reach the per-peer one — externalPeers is derived under meshRef and setting
// it is refused — so before it was added, every mesh was pinned at 1
// (ADR-028 amendment, 2026-09-28). Making it the default for hand-declared
// peers too keeps one field meaning one thing on both paths, instead of a
// mesh-only concept nobody would find from the other direction.
//
// Values below 1 are treated as unset rather than honoured: zero connections to
// a peer is not a fan-out, it is a peer that silently does not replicate, and
// the CRD's Minimum=1 already refuses it at admission. This is the belt for a
// value that predates the validation.
func resolveReplicasPerPeer(clusterDefault, peerOverride *int32) int32 {
	for _, v := range []*int32{peerOverride, clusterDefault} {
		if v != nil && *v > 1 {
			return *v
		}
	}
	return 1
}
