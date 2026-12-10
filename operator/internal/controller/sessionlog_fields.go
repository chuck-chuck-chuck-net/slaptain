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
	"strings"

	ldapv1alpha1 "github.com/chuck-chuck-chuck-net/slaptain/operator/api/v1alpha1"
)

// reasonSessionlogSourceUnavailable is the TunablesConverged reason for a
// session-log value admission now refuses (ADR-056 decision 4).
const reasonSessionlogSourceUnavailable = "SessionlogSourceUnavailable"

// sessionlogFieldsUnavailable names the session-log values this database
// carries that ADR-056 no longer offers, or returns "" when it carries none.
// Pure.
//
// Only an object stored before the restriction can hold one. Nothing acts on
// it: the operator writes no session log, and the init container gives a
// delta-syncrepl database its journal whatever the CR says.
func sessionlogFieldsUnavailable(sd *ldapv1alpha1.SlapdDatabase) string {
	var refused []string
	if src := sd.Spec.Replication.SyncprovSessionlogSource; src != "" &&
		src != ldapv1alpha1.SyncprovSessionlogSourceAccesslog {
		refused = append(refused, fmt.Sprintf("spec.replication.syncprovSessionlogSource %s", src))
	}
	if n := sd.Spec.Replication.SyncprovSessionlog; n != nil {
		refused = append(refused, fmt.Sprintf("spec.replication.syncprovSessionlog %d", *n))
	}
	if len(refused) == 0 {
		return ""
	}
	return fmt.Sprintf("%s is not applied: a delta-syncrepl database takes its session log "+
		"from its own journal, and slapd cannot change a session log on a running server. "+
		"Clear the field; the other values return when slapd can (ADR-056)",
		strings.Join(refused, " and "))
}
