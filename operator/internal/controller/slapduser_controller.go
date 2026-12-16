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
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

const (
	userFieldManager = "slapduser-controller"
	kindSlapdUser    = "SlapdUser"

	// ppolicy's cn=config vocabulary (slapo-ppolicy(5), servers/slapd/overlays/ppolicy.c).
	// Rules are not attributes of the overlay entry: each is a child entry of
	// it, of class olcPPolicyScopedRule or olcPPolicyRegexRule.
	ocPPolicyConfig        = "olcPPolicyConfig"
	attrOlcPPolicyDefault  = "olcPPolicyDefault"
	filterPPolicyRuleEntry = "(|(objectClass=olcPPolicyScopedRule)(objectClass=olcPPolicyRegexRule))"
	attrPwdMustChange      = "pwdMustChange"
)

// SlapdUserReconciler converges SlapdUser entries at this site (ADR-060).
type SlapdUserReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// ClusterDomain builds pod FQDNs (ADR-015).
	ClusterDomain string
	// SiteName is this operator's site in a mesh; resolveMeshWiring reads the
	// site's serverIDBase from the SlapdMesh with it (ADR-028).
	SiteName string
}

// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdusers,verbs=get;list;watch
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdusers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapddatabases,verbs=get;list;watch
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdclusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=ldap.chuck-chuck-chuck.net,resources=slapdmeshes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile is one pass of ADR-060 "Convergence at one site". It always
// requeues: there is no Secret watch (ADR-044), so the resync floor is how a
// rotation is picked up.
func (r *SlapdUserReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	su := &ldapv1alpha1.SlapdUser{}
	if err := r.Get(ctx, req.NamespacedName, su); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	requeue, err := r.reconcileUser(ctx, su)
	if err != nil {
		r.setCond(su, conditionReady, userCond{metav1.ConditionFalse, reasonReconcileError, err.Error()})
	}
	su.Status.ObservedGeneration = su.Generation
	if serr := r.applyStatus(ctx, su); serr != nil {
		if apierrors.IsNotFound(serr) {
			// Deleted while this pass ran (the cache served it after the API
			// server let it go): nothing is left to report on or requeue.
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, errors.Join(err, serr)
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

// reconcileUser runs the gates that need no LDAP, then converges. It sets
// conditions on su and returns when to look again.
func (r *SlapdUserReconciler) reconcileUser(ctx context.Context, su *ldapv1alpha1.SlapdUser) (time.Duration, error) {
	sd := &ldapv1alpha1.SlapdDatabase{}
	err := r.Get(ctx, client.ObjectKey{Namespace: su.Namespace, Name: su.Spec.DatabaseRef}, sd)
	switch {
	case apierrors.IsNotFound(err):
		r.setCond(su, conditionReady, userCond{metav1.ConditionFalse, reasonDatabaseNotReady,
			fmt.Sprintf("SlapdDatabase %q not found", su.Spec.DatabaseRef)})
		return databaseResyncInterval, nil
	case err != nil:
		return 0, fmt.Errorf("read SlapdDatabase %q: %w", su.Spec.DatabaseRef, err)
	case sd.Status.Phase != ldapv1alpha1.DatabasePhaseRunning:
		r.setCond(su, conditionReady, userCond{metav1.ConditionFalse, reasonDatabaseNotReady,
			fmt.Sprintf("SlapdDatabase %q is %q, not Running", sd.Name, sd.Status.Phase)})
		return databaseResyncInterval, nil
	}

	if err := validateUserDN(su.Spec.DN, sd.Spec.Suffix, dataRootDN(sd)); err != nil {
		r.setCond(su, conditionReady, userCond{metav1.ConditionFalse, reasonInvalidDN, err.Error()})
		return databaseResyncInterval, nil
	}

	others, err := r.otherClaimants(ctx, su)
	if err != nil {
		return 0, err
	}
	dup := duplicateCondition(su.Spec.DN, others)
	r.setCond(su, conditionDuplicateDN, dup)
	if dup.Status == metav1.ConditionTrue {
		r.setCond(su, conditionReady, userCond{metav1.ConditionFalse, reasonDuplicateDN, dup.Message})
		return databaseResyncInterval, nil
	}

	return r.converge(ctx, su, sd)
}

// otherClaimants are the SlapdUsers of the same database naming su's DN
// (ADR-060 step 1), computed from the current set.
func (r *SlapdUserReconciler) otherClaimants(ctx context.Context, su *ldapv1alpha1.SlapdUser) ([]string, error) {
	var list ldapv1alpha1.SlapdUserList
	if err := r.List(ctx, &list, client.InNamespace(su.Namespace)); err != nil {
		return nil, fmt.Errorf("list SlapdUsers: %w", err)
	}
	var claims []userDNClaim
	for i := range list.Items {
		if list.Items[i].Spec.DatabaseRef == su.Spec.DatabaseRef {
			claims = append(claims, userDNClaim{Name: list.Items[i].Name, DN: list.Items[i].Spec.DN})
		}
	}
	return duplicateDNs(claims)[su.Name], nil
}

// converge picks the write pod, connects, and runs the pass there. Reads and
// writes go to that one pod; an error ends the pass rather than moving on.
func (r *SlapdUserReconciler) converge(ctx context.Context, su *ldapv1alpha1.SlapdUser, sd *ldapv1alpha1.SlapdDatabase) (time.Duration, error) {
	sc := &ldapv1alpha1.SlapdCluster{}
	if err := r.Get(ctx, client.ObjectKey{Namespace: sd.Namespace, Name: sd.Spec.ClusterRef}, sc); err != nil {
		return 0, fmt.Errorf("read SlapdCluster %q: %w", sd.Spec.ClusterRef, err)
	}
	// Before serverIDBase is read: a mesh site's base comes from the SlapdMesh.
	if err := resolveMeshWiring(ctx, r.Client, sc, r.SiteName); err != nil {
		return 0, fmt.Errorf("resolve mesh wiring of %q: %w", sc.Name, err)
	}

	ordinal, ok, err := r.writePod(ctx, sc)
	if err != nil {
		return 0, err
	}
	if !ok {
		r.setCond(su, conditionReady, userCond{metav1.ConditionFalse, reasonNoWritePod,
			fmt.Sprintf("no read-write pod of SlapdCluster %q is eligible for writes", sc.Name)})
		return userRetryInterval, nil
	}
	host := fmt.Sprintf("%s.%s-headless.%s.svc.%s",
		statefulSetPodName(sc.Name, ordinal), sc.Name, sc.Namespace, r.ClusterDomain)

	pw := userPasswordInput{}
	if su.Spec.Password != nil && su.Spec.Ensure != ldapv1alpha1.EnsureAbsent {
		if pw, err = r.readPasswords(ctx, su); err != nil {
			return 0, err
		}
	}
	rootPW, err := databaseRootPassword(ctx, r.Client, sd)
	if err != nil {
		return 0, err
	}

	conn, err := dialPod(ctx, r.Client, sc, r.ClusterDomain, host)
	if err != nil {
		return 0, err
	}
	defer closeConn(ctx, conn)

	var pp ppolicyState
	if pw.Managed && pw.Blocked == "" {
		configPW, err := clusterConfigPassword(ctx, r.Client, sc)
		if err != nil {
			return 0, err
		}
		if err := conn.Bind(configAdminDN, configPW); err != nil {
			return 0, fmt.Errorf("bind %s at %s: %w", configAdminDN, host, err)
		}
		if pp, err = readPPolicy(conn, sd.Spec.Suffix); err != nil {
			return 0, fmt.Errorf("read ppolicy at %s: %w", host, err)
		}
	}
	rootDN := dataRootDN(sd)
	if err := conn.Bind(rootDN, rootPW); err != nil {
		return 0, fmt.Errorf("bind %s at %s: %w", rootDN, host, err)
	}

	lo, hi := ownSIDBlock(int(sc.Spec.Replication.ServerIDBase), int(sc.Spec.Replicas))
	p := userPass{conn: conn, host: host, su: su, pw: pw, pp: pp, lo: lo, hi: hi}
	plan, err := p.run(ctx)
	if errors.Is(err, errUserEntryAppeared) {
		// ADR-060 step 2: ALREADY_EXISTS is success; re-read and continue,
		// once, on the same pod.
		plan, err = p.run(ctx)
	}
	if errors.Is(err, errUserParentMissing) {
		r.setCond(su, conditionReady, userCond{metav1.ConditionFalse, reasonParentMissing,
			fmt.Sprintf("the parent of %s does not exist at %s; the operator never creates it", su.Spec.DN, host)})
		return userRetryInterval, nil
	}
	if err != nil {
		return 0, err
	}

	r.setCond(su, conditionReady, plan.Ready)
	if plan.Password != nil {
		r.setCond(su, conditionPasswordInSync, *plan.Password)
	} else {
		meta.RemoveStatusCondition(&su.Status.Conditions, conditionPasswordInSync)
	}
	// No Kubernetes Event: PasswordInSync's OverwroteForeignWrite, naming the
	// serverID, is the signal (as every gate here reports; see tls_gate.go).
	if plan.OverwroteSID != 0 {
		logf.FromContext(ctx).Info("overwrote a foreign userPassword write",
			"dn", su.Spec.DN, "foreignServerID", plan.OverwroteSID, "host", host)
	}
	return plan.RequeueAfter, nil
}

// writePod reads ADR-060's write target: the single writer's pod, else the
// lowest-ordinal eligible read-write pod (writePodOrdinal).
func (r *SlapdUserReconciler) writePod(ctx context.Context, sc *ldapv1alpha1.SlapdCluster) (int32, bool, error) {
	_, ready, held := readWriteEligibility(ctx, r.Client, sc)
	single := sc.Spec.SingleWriter.Enabled != nil && *sc.Spec.SingleWriter.Enabled
	var writer *int32
	if single {
		svc := &corev1.Service{}
		err := r.Get(ctx, client.ObjectKey{Namespace: sc.Namespace, Name: writeServiceName(sc.Name)}, svc)
		switch {
		case err == nil:
			writer = currentWriterOrdinal(svc.Spec.Selector, sc.Name)
		case !apierrors.IsNotFound(err):
			return 0, false, fmt.Errorf("read Service %s: %w", writeServiceName(sc.Name), err)
		}
	}
	ordinal, ok := writePodOrdinal(single, writer, sc.Spec.Replicas, eligibleForWrites(ready, held))
	return ordinal, ok, nil
}

// readPasswords reads the user's Secret through the cache-fallback client:
// the cache holds only operator-labelled Secrets (ADR-044).
func (r *SlapdUserReconciler) readPasswords(ctx context.Context, su *ldapv1alpha1.SlapdUser) (userPasswordInput, error) {
	ref := su.Spec.Password.SecretRef
	secret := &corev1.Secret{}
	err := r.Get(ctx, client.ObjectKey{Namespace: su.Namespace, Name: ref.Name}, secret)
	switch {
	case apierrors.IsNotFound(err):
		return userPasswordInput{Managed: true, Blocked: reasonSecretNotFound,
			BlockedMessage: fmt.Sprintf("Secret %q not found; userPassword is left alone", ref.Name)}, nil
	case err != nil:
		return userPasswordInput{}, fmt.Errorf("read Secret %q: %w", ref.Name, err)
	}
	return secretPasswords(secret.Data, ref), nil
}

var (
	errUserEntryAppeared = errors.New("entry appeared between read and add")
	errUserParentMissing = errors.New("parent entry missing")
)

// userPass is one read-decide-write over an open connection bound as the
// data rootDN.
type userPass struct {
	conn   *ldap.Conn
	host   string
	su     *ldapv1alpha1.SlapdUser
	pw     userPasswordInput
	pp     ppolicyState
	lo, hi int
}

func (p userPass) run(ctx context.Context) (userPlan, error) {
	spec := p.su.Spec
	entry, err := readUserEntry(p.conn, spec.DN, spec.Attributes)
	if err != nil {
		return userPlan{}, fmt.Errorf("read %s at %s: %w", spec.DN, p.host, err)
	}
	pw := p.pw
	if pw.Managed && pw.Blocked == "" && p.pp.Present {
		p.gate(&pw, entry)
	}
	plan := planUser(userPlanInput{
		Ensure: spec.Ensure, DN: spec.DN, Entry: entry,
		ObjectClasses: spec.ObjectClasses, Attributes: spec.Attributes,
		Password: pw, Now: time.Now(), SIDLo: p.lo, SIDHi: p.hi, Resync: databaseResyncInterval,
	})
	if err := p.write(ctx, plan); err != nil {
		return plan, err
	}
	// A write that carried the listed attributes is re-read on the same pod:
	// one that did not stick as written would be rewritten on every pass.
	if plan.Op == userOpAdd || (plan.Op == userOpModify && len(plan.Changes) > 0) {
		reread, err := readUserEntry(p.conn, spec.DN, spec.Attributes)
		if err != nil {
			return plan, fmt.Errorf("re-read %s at %s: %w", spec.DN, p.host, err)
		}
		if c := attributesUnstable(reread, spec.ObjectClasses, spec.Attributes); c != nil {
			plan.Ready = *c
		}
	}
	return plan, nil
}

// gate applies ADR-060 "ppolicy" to pw: the overlay is present, so a
// requested overlap, an undeterminable policy or pwdMustChange blocks the
// password write.
func (p userPass) gate(pw *userPasswordInput, entry userEntry) {
	policy, determinable := effectivePolicy(
		policySubentry(p.su.Spec.Attributes, entry.PolicySubentry), p.pp.Default, p.pp.RulesConfigured)
	mustChange := false
	if determinable && policy != "" {
		mustChange, determinable = readMustChange(p.conn, policy)
	}
	reason := passwordGate(true, pw.Overlap, determinable, mustChange)
	switch reason {
	case "":
		return
	case reasonOverlapUnavailable:
		pw.BlockedMessage = "the database has the ppolicy overlay, which allows one userPassword value; remove previousKey to write the new password"
	case reasonPolicyUndetermined:
		if policy == "" {
			pw.BlockedMessage = "ppolicy rules are configured and the entry names no pwdPolicySubentry; list pwdPolicySubentry in attributes"
		} else {
			pw.BlockedMessage = fmt.Sprintf("password policy %s could not be read, so pwdMustChange is unknown", policy)
		}
	case reasonMustChangePolicy:
		pw.BlockedMessage = fmt.Sprintf("password policy %s has pwdMustChange: TRUE; an administrator's write would set pwdReset", policy)
	}
	pw.Blocked = reason
}

// write issues the plan's one write, if any.
func (p userPass) write(ctx context.Context, plan userPlan) error {
	log := logf.FromContext(ctx).WithValues("host", p.host, "dn", p.su.Spec.DN)
	var hashes []string
	if plan.WritePassword {
		for _, pw := range p.pw.Desired {
			h, err := generateSSHAHash(pw)
			if err != nil {
				return fmt.Errorf("hash password: %w", err)
			}
			hashes = append(hashes, h)
		}
	}
	spec := p.su.Spec
	switch plan.Op {
	case userOpNone:
		return nil
	case userOpDelete:
		log.Info("deleting service account entry")
		err := p.conn.Del(ldap.NewDelRequest(spec.DN, nil))
		if err != nil && !ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
			return fmt.Errorf("delete %s at %s: %w", spec.DN, p.host, err)
		}
		return nil
	case userOpAdd:
		log.Info("creating service account entry", "password", plan.WritePassword)
		err := p.conn.Add(userAddRequest(spec.DN, spec.ObjectClasses, spec.Attributes, hashes))
		switch {
		case ldap.IsErrorWithCode(err, ldap.LDAPResultEntryAlreadyExists):
			return errUserEntryAppeared
		case ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject):
			return errUserParentMissing
		case err != nil:
			return fmt.Errorf("add %s at %s: %w", spec.DN, p.host, err)
		}
		return nil
	case userOpModify:
		log.Info("converging service account entry", "changes", len(plan.Changes), "password", plan.WritePassword)
		if err := p.conn.Modify(userModifyRequest(spec.DN, plan.Changes, hashes)); err != nil {
			return fmt.Errorf("modify %s at %s: %w", spec.DN, p.host, err)
		}
		return nil
	}
	return fmt.Errorf("unknown plan op %d", plan.Op)
}

// readUserEntry base-reads dn with the attributes the spec lists and those
// the decisions need; operational attributes are not returned by "*", so all
// are named. ManageDsaIT makes slapd 2.7 return the STORED pwdPolicySubentry
// rather than the policy it computes (ppolicy_operational). NO_SUCH_OBJECT is
// an absent entry, not an error.
func readUserEntry(conn *ldap.Conn, dn string, listed map[string][]string) (userEntry, error) {
	attrs := make([]string, 0, 4+len(listed))
	attrs = append(attrs, attrObjectClass, attrUserPassword, attrEntryCSN, attrPwdPolicySubentry)
	for name := range listed {
		attrs = append(attrs, name)
	}
	slices.Sort(attrs)
	res, err := conn.Search(ldap.NewSearchRequest(
		dn, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 0, false,
		"(objectClass=*)", slices.Compact(attrs), []ldap.Control{ldap.NewControlManageDsaIT(false)},
	))
	if ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
		return userEntry{}, nil
	}
	if err != nil {
		return userEntry{}, err
	}
	if len(res.Entries) == 0 {
		return userEntry{}, nil
	}
	e := res.Entries[0]
	out := userEntry{
		Exists:         true,
		ObjectClasses:  e.GetEqualFoldAttributeValues(attrObjectClass),
		UserPassword:   e.GetEqualFoldAttributeValues(attrUserPassword),
		EntryCSN:       e.GetEqualFoldAttributeValue(attrEntryCSN),
		PolicySubentry: e.GetEqualFoldAttributeValue(attrPwdPolicySubentry),
		Attrs:          map[string][]string{},
	}
	for _, a := range e.Attributes {
		out.Attrs[a.Name] = a.Values
	}
	return out, nil
}

// ppolicyState is what cn=config says about the data database's ppolicy
// overlay.
type ppolicyState struct {
	Present         bool
	Default         string
	RulesConfigured bool
}

// readPPolicy reads the ppolicy overlay under the data database's cn=config
// entry, bound as cn=config's admin. The database DN is positional ({N}), so
// it is resolved by suffix on every pass.
func readPPolicy(conn *ldap.Conn, suffix string) (ppolicyState, error) {
	dbDN, err := findDataDBDN(conn, suffix)
	if err != nil {
		return ppolicyState{}, err
	}
	res, err := conn.Search(ldap.NewSearchRequest(
		dbDN, ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 0, false,
		"(objectClass="+ocPPolicyConfig+")", []string{attrOlcPPolicyDefault}, nil,
	))
	if err != nil {
		return ppolicyState{}, fmt.Errorf("search overlays under %s: %w", dbDN, err)
	}
	if len(res.Entries) == 0 {
		return ppolicyState{}, nil
	}
	overlay := res.Entries[0]
	rules, err := conn.Search(ldap.NewSearchRequest(
		overlay.DN, ldap.ScopeSingleLevel, ldap.NeverDerefAliases, 0, 0, false,
		filterPPolicyRuleEntry, []string{"1.1"}, nil,
	))
	if err != nil {
		return ppolicyState{}, fmt.Errorf("search ppolicy rules under %s: %w", overlay.DN, err)
	}
	return ppolicyState{
		Present:         true,
		Default:         overlay.GetEqualFoldAttributeValue(attrOlcPPolicyDefault),
		RulesConfigured: len(rules.Entries) > 0,
	}, nil
}

// readMustChange reads pwdMustChange from the policy entry, bound as the data
// rootDN. ok=false when the entry cannot be read: unreadable evidence is
// never a good verdict (ADR-008), so the gate then reports PolicyUndetermined.
func readMustChange(conn *ldap.Conn, policyDN string) (mustChange, ok bool) {
	res, err := conn.Search(ldap.NewSearchRequest(
		policyDN, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 0, false,
		"(objectClass=*)", []string{attrPwdMustChange}, nil,
	))
	if err != nil || len(res.Entries) == 0 {
		return false, false
	}
	return strings.EqualFold(res.Entries[0].GetEqualFoldAttributeValue(attrPwdMustChange), olcTrue), true
}

// setCond upserts one condition, stamped with su's generation.
func (r *SlapdUserReconciler) setCond(su *ldapv1alpha1.SlapdUser, condType string, c userCond) {
	setCondition(&su.Status.Conditions, userCondition(condType, c, su.Generation))
}

// applyStatus server-side applies su's status under the controller's field
// manager.
func (r *SlapdUserReconciler) applyStatus(ctx context.Context, su *ldapv1alpha1.SlapdUser) error {
	patch := &ldapv1alpha1.SlapdUser{
		APIVersion: ldapv1alpha1.GroupVersion.String(),
		Kind:       kindSlapdUser,
		Name:       su.Name,
		Namespace:  su.Namespace,
	}
	patch.Status = su.Status
	ac, err := applyConfiguration(patch)
	if err != nil {
		return err
	}
	if err := r.Status().Apply(ctx, ac, client.ForceOwnership, client.FieldOwner(userFieldManager)); err != nil {
		return fmt.Errorf("apply SlapdUser status: %w", err)
	}
	return nil
}

// usersOfDatabase maps a SlapdDatabase to the SlapdUsers that reference it.
func (r *SlapdUserReconciler) usersOfDatabase(ctx context.Context, ns, database string) []ctrl.Request {
	var list ldapv1alpha1.SlapdUserList
	if err := r.List(ctx, &list, client.InNamespace(ns)); err != nil {
		return nil
	}
	var reqs []ctrl.Request
	for i := range list.Items {
		if list.Items[i].Spec.DatabaseRef == database {
			reqs = append(reqs, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
	}
	return reqs
}

// SetupWithManager watches SlapdUsers and the SlapdDatabases they reference.
// A SlapdUser event also wakes the other SlapdUsers of its database, so a
// duplicate DN is reported, and cleared, on both claimants at once. No Secret
// watch: the cache holds only operator-labelled Secrets (ADR-044), and the
// resync floor picks up a rotation (ADR-060).
func (r *SlapdUserReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&ldapv1alpha1.SlapdUser{}).
		Watches(&ldapv1alpha1.SlapdDatabase{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, obj client.Object) []ctrl.Request {
				return r.usersOfDatabase(ctx, obj.GetNamespace(), obj.GetName())
			},
		)).
		Watches(&ldapv1alpha1.SlapdUser{}, handler.EnqueueRequestsFromMapFunc(
			func(ctx context.Context, obj client.Object) []ctrl.Request {
				su, ok := obj.(*ldapv1alpha1.SlapdUser)
				if !ok {
					return nil
				}
				return r.usersOfDatabase(ctx, su.Namespace, su.Spec.DatabaseRef)
			},
		)).
		Named("slapduser").
		Complete(r)
}
