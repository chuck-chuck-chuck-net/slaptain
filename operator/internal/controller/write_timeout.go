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
	"strconv"
	"strings"
	"time"

	ldap "github.com/go-ldap/ldap/v3"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// spec.tuning.writeTimeout → olcWriteTimeout on cn=config, converged live on
// every pod, read-write and read-only (ADR-056 decision 5, ADR-024 R1).

const attrOlcWriteTimeout = "olcWriteTimeout"

// configWriteOp is what one converged attribute needs on one pod.
type configWriteOp int

const (
	configNoop configWriteOp = iota
	configReplace
	configDelete
)

func (o configWriteOp) String() string {
	return [...]string{"noop", "replace", "delete"}[o]
}

// desiredWriteTimeout resolves spec.tuning.writeTimeout to olcWriteTimeout, in
// seconds. Pure.
//
// value "" means unset: slapd's default 0. problem is set when the field holds
// something that is not a whole number of seconds of 1 or more. Admission
// refuses those, so one only arrives with validation off; it is then not
// written, never rounded into a value nobody asked for.
func desiredWriteTimeout(sc *ldapv1alpha1.SlapdCluster) (value, problem string) {
	wt := sc.Spec.Tuning.WriteTimeout
	if wt == nil {
		return "", ""
	}
	d := wt.Duration
	if d < time.Second || d%time.Second != 0 {
		return "", fmt.Sprintf("spec.tuning.writeTimeout %s is not a whole number of seconds, "+
			"1s or more", d)
	}
	return strconv.FormatInt(int64(d/time.Second), 10), ""
}

// planWriteTimeout decides the one write, if any, that brings a pod's live
// olcWriteTimeout to want. Pure. want "" is unset: slaptest writes slapd's
// default 0 into every configuration it bootstraps, so a lone "0" and absence
// are one state and neither is touched; any other value is deleted.
func planWriteTimeout(want string, current []string) (configWriteOp, string) {
	single := ""
	if len(current) == 1 {
		single = strings.TrimSpace(current[0])
	}
	if want == "" {
		if len(current) == 0 || (len(current) == 1 && single == "0") {
			return configNoop, ""
		}
		return configDelete, ""
	}
	if len(current) == 1 && single == want {
		return configNoop, ""
	}
	return configReplace, want
}

// ensureWriteTimeout reads olcWriteTimeout on one pod and writes what
// planWriteTimeout decides.
func ensureWriteTimeout(ctx context.Context, conn *ldap.Conn, host string, sc *ldapv1alpha1.SlapdCluster) error {
	log := logf.FromContext(ctx)
	want, problem := desiredWriteTimeout(sc)
	if problem != "" {
		log.Info("olcWriteTimeout left as it is", "host", host, "reason", problem)
		return nil
	}
	current, err := readConfigAttr(conn, configDN, attrOlcWriteTimeout)
	if err != nil {
		return err
	}
	op, value := planWriteTimeout(want, current)
	mod := ldap.NewModifyRequest(configDN, nil)
	switch op {
	case configNoop:
		return nil
	case configReplace:
		mod.Replace(attrOlcWriteTimeout, []string{value})
	case configDelete:
		mod.Delete(attrOlcWriteTimeout, nil)
	}
	log.Info("aligning olcWriteTimeout", "host", host, "op", op, "from", current, "to", value)
	if err := conn.Modify(mod); err != nil {
		return fmt.Errorf("%s olcWriteTimeout on %s at %s: %w", op, configDN, host, err)
	}
	return nil
}
