/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package controller

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// dialSites lists, per non-test file of this package, the functions that open
// a network connection themselves: a call to ldap.Dial*/ldap.DialURL or
// tls.Dial*. It is a source scan, and it sees exactly that much — WHICH
// functions dial, not WHAT they dial.
func dialSites(t *testing.T) map[string][]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string][]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if (pkg.Name == "ldap" || pkg.Name == "tls") && strings.HasPrefix(sel.Sel.Name, "Dial") &&
					!strings.HasPrefix(sel.Sel.Name, "DialWith") {
					out[fn.Name.Name] = append(out[fn.Name.Name], fset.Position(call.Pos()).String())
				}
				if pkg.Name == "tls" && sel.Sel.Name == "DialWithDialer" {
					out[fn.Name.Name] = append(out[fn.Name.Name], fset.Position(call.Pos()).String())
				}
				return true
			})
		}
	}
	return out
}

// TestOnlyTheControlChannelHelperDialsOwnPods pins ADR-058 decision 3: one dial
// helper decides scheme, port and TLS for the operator's connections to its
// own pods, so a call site cannot choose plaintext on its own.
//
// What the scan proves: no function outside the allowlist opens a connection.
// What it cannot prove: that the two cross-site functions are never handed a
// same-cluster pod's address. That half is held by their call sites, which
// take addresses only from external peers (dialCSN via queryContextCSN,
// queryContextCSNFromURI and readWitness's remote branch;
// testExternalPeerConnectivity via spec.replication.externalPeers[].uri).
func TestOnlyTheControlChannelHelperDialsOwnPods(t *testing.T) {
	allowed := map[string]string{
		"dialPod":                      "ADR-058: the operator's connection to a pod of the cluster it manages",
		"dialCSN":                      "cross-site contextCSN reads (ADR-007 posture, unchanged)",
		"testExternalPeerConnectivity": "cross-site reachability check of an external peer URI",
	}
	var offenders []string
	for fn, positions := range dialSites(t) {
		if _, ok := allowed[fn]; ok {
			continue
		}
		for _, p := range positions {
			offenders = append(offenders, fn+" at "+p)
		}
	}
	sort.Strings(offenders)
	if len(offenders) > 0 {
		t.Errorf("%d connection(s) opened outside the control-channel helper; route them through dialPod:\n  %s",
			len(offenders), strings.Join(offenders, "\n  "))
	}
	if _, ok := dialSites(t)["dialPod"]; !ok {
		t.Error("dialPod opens no connection: the scan's anchor is gone, so it would pass on anything")
	}
}
