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

// parseNonTest parses the non-test Go files matching glob.
func parseNonTest(t *testing.T, glob string) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	files, err := filepath.Glob(glob)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]*ast.File{}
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
		out[f] = file
	}
	return fset, out
}

// storeFunctions are the exported functions of package backup that talk to
// the object store: those whose body opens a client (newStore). Derived from
// the source, so a new network function is covered without editing this test.
func storeFunctions(t *testing.T) map[string]bool {
	t.Helper()
	_, files := parseNonTest(t, "../backup/*.go")
	out := map[string]bool{}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv != nil || !fn.Name.IsExported() {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "newStore" {
						out[fn.Name.Name] = true
					}
				}
				return true
			})
		}
	}
	return out
}

// storeCallSites maps "<file>:<function>" in this package to the backup store
// functions it calls (calls and references alike: a function value assigned
// and called later talks to the store just the same).
func storeCallSites(t *testing.T, store map[string]bool) map[string][]string {
	t.Helper()
	fset, files := parseNonTest(t, "*.go")
	out := map[string][]string{}
	for name, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			site := name + ":" + fn.Name.Name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "backup" && store[sel.Sel.Name] {
					out[site] = append(out[site], sel.Sel.Name+" at "+fset.Position(sel.Pos()).String())
				}
				return true
			})
		}
	}
	return out
}

// TestRestorePathMakesNoStoreCall pins ADR-014's amendment of 2026-12-14,
// decision 3: the restore preflight runs in a Job, so the operator pod talks
// to the object store nowhere on the restore path. The scan sees which
// functions of this package call a store function of package backup, and
// nothing else: it does not see a store reached some other way (no other
// package here holds an S3 client today).
//
// The allowlist is what is left outside the restore path; each entry is a
// call the decision says should move into a Job too, and is not yet built.
func TestRestorePathMakesNoStoreCall(t *testing.T) {
	store := storeFunctions(t)
	for _, anchor := range []string{"Preflight", "Download", "FetchManifest", "DeleteSet"} {
		if !store[anchor] {
			t.Fatalf("backup.%s is not recognised as a store function: the scan's anchor is gone, so it would pass on anything (found %v)", anchor, store)
		}
	}
	allowed := map[string]string{
		"slapdbackup_controller.go:Reconcile":                 "a completed backup's sizeBytes, read from its manifest",
		"slapdscheduledbackup_controller.go:enforceRetention": "retention deletes",
	}
	var offenders []string
	for site, calls := range storeCallSites(t, store) {
		if _, ok := allowed[site]; ok {
			continue
		}
		for _, c := range calls {
			offenders = append(offenders, site+": backup."+c)
		}
	}
	sort.Strings(offenders)
	if len(offenders) > 0 {
		t.Errorf("%d object-store call(s) from the operator outside the allowlist; the restore path runs them in its preflight Job:\n  %s",
			len(offenders), strings.Join(offenders, "\n  "))
	}
}
