// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Import boundary for the extension host: the host must not import the
// in-tree monorepo or any claim-plane-capable dependency. Postgres, graph,
// cloud, parser, cross-collector, and JWT libraries would each be a
// claim-flow or data-plane foothold, so their presence fails the
// build. The only external surface is the published SDK telemetry and
// wire-contract stack: eshu-sdk/{otel,collector,runtimecontract,workflowv1}
// plus the OTEL and Prometheus client APIs those modules expose. Every
// other dotted import still fails closed.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var bannedImportPrefixes = []string{
	"github.com/eshu-hq/eshu/",           // in-tree monorepo: cutover uses published contracts, never internal handles
	"github.com/eshu-hq/eshu-collector-", // cross-collector implementations stay child processes, never imports
	"github.com/eshu-hq/eshu-parser",     // parsers stay core/satellite-owned
	"github.com/jackc/",                  // Postgres: the host opens no database
	"github.com/neo4j/",                  // graph writes stay core-owned
	"github.com/aws/aws-sdk-go-v2",       // cloud SDKs belong to child collectors
	"github.com/golang-jwt/",             // the host stdlib-minter needs no JWT library
	"github.com/lib/pq",                  // database drivers stay out in every spelling
	"go.mongodb.org/",                    // database drivers stay out in every spelling
}

func moduleGoFiles(t *testing.T) []string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Dir(thisFile)
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatal("go.mod not found above the test file")
		}
		root = parent
	}
	var files []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(path, ".go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no Go files found under the module root")
	}
	return files
}

func TestImportBoundaryRejectsClaimPlaneImports(t *testing.T) {
	fset := token.NewFileSet()
	for _, path := range moduleGoFiles(t) {
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			for _, banned := range bannedImportPrefixes {
				if strings.HasPrefix(p, banned) {
					t.Fatalf("%s imports banned %q (prefix %q)", path, p, banned)
				}
			}
		}
	}
}

// isStdlibImport reports whether p is a standard-library import path.
// Every stdlib first segment is dotless (fmt, net/http); every module
// path has a dotted first segment (github.com/..., go.opentelemetry.io).
// This predicate stays pure stdlib: the own-module carve-out lives in
// isAllowedModuleImport below so this guard keeps its exact meaning.
func isStdlibImport(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return !strings.Contains(first, ".")
}

// ownModulePrefix is this module itself. It is allowlisted so
// internal/worker can depend on the cutovercontract seam without tripping
// the whole-module guard.
// Matching is exact-or-slash (see hasModuleRoot): lookalike roots such
// as github.com/eshu-hq/eshu-extension-hostile/ stay outside.
const ownModulePrefix = "github.com/eshu-hq/eshu-extension-host/"

// allowedExternalRoots are the only external module roots a source
// file in this module may import: the four published SDK modules
// (collector, otel, runtimecontract, and stdlib-only workflowv1), the
// OTEL API/SDK package tree, and the Prometheus client. Transitive
// dependencies of those modules (gRPC, protobuf, procfs, and friends)
// may appear in the build closure — the CI boundary lane allowlists
// them there — but no source file here imports them directly.
var allowedExternalRoots = []string{
	"github.com/eshu-hq/eshu-sdk/collector",
	"github.com/eshu-hq/eshu-sdk/otel",
	"github.com/eshu-hq/eshu-sdk/runtimecontract",
	"github.com/eshu-hq/eshu-sdk/workflowv1",
	"go.opentelemetry.io/otel",
	"github.com/prometheus/client_golang",
}

// hasModuleRoot reports whether p is root itself or a package under it.
func hasModuleRoot(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+"/")
}

// isAllowedModuleImport reports whether p may appear in this module:
// the standard library, this module itself, or one of the narrow
// SDK-telemetry roots above. Everything else — the in-tree monorepo,
// other eshu-sdk modules (factschema and friends), every
// claim-plane-capable dependency — still reads as disallowed. The
// banned-prefix test above stays the first lock; this is the second.
func isAllowedModuleImport(p string) bool {
	if isStdlibImport(p) || strings.HasPrefix(p, ownModulePrefix) {
		return true
	}
	for _, root := range allowedExternalRoots {
		if hasModuleRoot(p, root) {
			return true
		}
	}
	return false
}

func TestImportBoundaryListIsNonEmpty(t *testing.T) {
	// A boundary test with an empty ban list passes vacuously. This guard
	// pins the list shape: the banned set only grows by deliberate edit.
	if len(bannedImportPrefixes) < 5 {
		t.Fatalf("banned list has %d entries, want at least 5", len(bannedImportPrefixes))
	}
}

func TestIsStdlibImportRejectsClaimPlanePaths(t *testing.T) {
	// The predicate is the load-bearing half of the stdlib-only guard:
	// every claim-plane-capable path a later leaf could reach for must
	// read as non-stdlib, including paths outside the six-prefix ban
	// list (lib/pq-style drivers, other JWT/Otel/pubsub clients).
	for _, p := range []string{"fmt", "net/http", "go/parser", "strings"} {
		if !isStdlibImport(p) {
			t.Errorf("isStdlibImport(%q) = false, want true", p)
		}
	}
	for _, p := range []string{
		"github.com/eshu-hq/eshu/go/internal/ifa",
		"github.com/jackc/pgx/v5",
		"github.com/neo4j/neo4j-go-driver/v5/neo4j",
		"go.opentelemetry.io/otel",
		"github.com/aws/aws-sdk-go-v2/service/ec2",
		"github.com/golang-jwt/jwt/v5",
		"github.com/lib/pq",
		"go.uber.org/zap",
	} {
		if isStdlibImport(p) {
			t.Errorf("isStdlibImport(%q) = true, want false", p)
		}
	}
}

func TestOwnModuleAllowlistIsNarrow(t *testing.T) {
	// This module itself is carved out of the stdlib-only module test so
	// internal/worker can depend on the cutovercontract seam, and
	// observability parity adds exactly the SDK telemetry roots. Any other
	// dotted path, including lookalike org paths and sibling SDK modules,
	// still reads as disallowed.
	for _, p := range []string{
		"github.com/eshu-hq/eshu-extension-host/internal/worker",
		"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract",
		"github.com/eshu-hq/eshu-extension-host/cmd/extension-host",
		"github.com/eshu-hq/eshu-sdk/collector",
		"github.com/eshu-hq/eshu-sdk/otel",
		"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract",
		"github.com/eshu-hq/eshu-sdk/workflowv1",
		"go.opentelemetry.io/otel",
		"go.opentelemetry.io/otel/metric",
		"go.opentelemetry.io/otel/sdk/trace",
		"github.com/prometheus/client_golang/prometheus",
	} {
		if !isAllowedModuleImport(p) {
			t.Errorf("isAllowedModuleImport(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"fmt", "net/http"} {
		if !isAllowedModuleImport(p) {
			t.Errorf("isAllowedModuleImport(%q) = false, want true", p)
		}
	}
	for _, p := range []string{
		"github.com/eshu-hq/eshu/go/internal/ifa",
		"github.com/eshu-hq/eshu-extension-hostile/internal/worker",
		"github.com/eshu-hq/eshu-extension-host-evil",
		"github.com/eshu-hq/eshu-sdk/factschema",
		"github.com/eshu-hq/eshu-sdk/workflowv1x",
		"github.com/eshu-hq/eshu-sdk/collectorx",
		"github.com/eshu-hq/eshu-collector-aws-cloud/internal/live",
		"github.com/eshu-hq/eshu-parser/parser",
		"github.com/jackc/pgx/v5",
		"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp",
		"go.opentelemetry.io/proto/otlp",
		"github.com/prometheus/client_model/go",
		"google.golang.org/grpc",
	} {
		if isAllowedModuleImport(p) {
			t.Errorf("isAllowedModuleImport(%q) = true, want false", p)
		}
	}
}

func TestModuleImportsAreAllowlisted(t *testing.T) {
	// Whole-module invariant behind the boundary contract: every import
	// is stdlib, own-module, or one of the narrow SDK-telemetry roots,
	// so no claim-plane-capable dependency can enter under an unlisted
	// path.
	// The own-module carve-out permits internal package imports (see
	// isAllowedModuleImport and TestOwnModuleAllowlistIsNarrow); the ban
	// list above is unchanged.
	// (An unlisted path added to go.mod breaks `go mod tidy -diff` and
	// the lint-lane `go list -m` check first; this test is the second
	// lock on the same door.)
	fset := token.NewFileSet()
	for _, filePath := range moduleGoFiles(t) {
		f, err := parser.ParseFile(fset, filePath, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", filePath, err)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if !isAllowedModuleImport(p) {
				t.Errorf("%s imports disallowed %q", filePath, p)
			}
		}
	}
}

const (
	otelExportersImportRoot = "go.opentelemetry.io/otel/exporters"
	otelSDKTraceImport      = "go.opentelemetry.io/otel/sdk/trace"
	otelSDKMetricImport     = "go.opentelemetry.io/otel/sdk/metric"
)

// otelSDKBoundaryViolations reports direct OTEL exporter imports and
// direct sdktrace.NewTracerProvider / sdkmetric.NewMeterProvider
// references in a single parsed non-test Go source file. Production
// telemetry setup must go exclusively through eshu-sdk/otel.
func otelSDKBoundaryViolations(fset *token.FileSet, filePath string, f *ast.File) []string {
	var violations []string
	traceAliases := map[string]bool{}
	metricAliases := map[string]bool{}
	var traceDot, metricDot bool

	for _, imp := range f.Imports {
		importPath := strings.Trim(imp.Path.Value, `"`)
		if hasModuleRoot(importPath, otelExportersImportRoot) {
			pos := fset.Position(imp.Pos())
			violations = append(violations, fmt.Sprintf("%s:%d: forbidden non-test import %q (route exporters through eshu-sdk/otel)", filePath, pos.Line, importPath))
			continue
		}
		localName := path.Base(importPath)
		if imp.Name != nil {
			localName = imp.Name.Name
		}
		switch importPath {
		case otelSDKTraceImport:
			if localName == "." {
				traceDot = true
			} else if localName != "_" {
				traceAliases[localName] = true
			}
		case otelSDKMetricImport:
			if localName == "." {
				metricDot = true
			} else if localName != "_" {
				metricAliases[localName] = true
			}
		}
	}

	if len(traceAliases) == 0 && len(metricAliases) == 0 && !traceDot && !metricDot {
		return violations
	}

	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			ident, ok := node.X.(*ast.Ident)
			if !ok {
				return true
			}
			if traceAliases[ident.Name] && node.Sel.Name == "NewTracerProvider" {
				pos := fset.Position(node.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d: direct %s.NewTracerProvider construction forbidden in non-test code (use eshu-sdk/otel)", filePath, pos.Line, ident.Name))
			}
			if metricAliases[ident.Name] && node.Sel.Name == "NewMeterProvider" {
				pos := fset.Position(node.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d: direct %s.NewMeterProvider construction forbidden in non-test code (use eshu-sdk/otel)", filePath, pos.Line, ident.Name))
			}
		case *ast.Ident:
			if traceDot && node.Name == "NewTracerProvider" {
				pos := fset.Position(node.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d: direct NewTracerProvider construction via dot-import forbidden in non-test code (use eshu-sdk/otel)", filePath, pos.Line))
			}
			if metricDot && node.Name == "NewMeterProvider" {
				pos := fset.Position(node.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d: direct NewMeterProvider construction via dot-import forbidden in non-test code (use eshu-sdk/otel)", filePath, pos.Line))
			}
		}
		return true
	})

	return violations
}

func TestImportBoundaryRejectsDirectOTELSDKAndExporters(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0
	for _, filePath := range moduleGoFiles(t) {
		if strings.HasSuffix(filePath, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, filePath, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filePath, err)
		}
		for _, v := range otelSDKBoundaryViolations(fset, filePath, f) {
			t.Error(v)
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one non-test Go file under module root")
	}
}

func TestImportBoundaryOTELGuardDetectsViolations(t *testing.T) {
	t.Parallel()

	badCases := map[string]string{
		"prometheus_exporter_import": `package p
import _ "go.opentelemetry.io/otel/exporters/prometheus"
`,
		"otlp_exporter_import": `package p
import "go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
var _ = otlptracegrpc.New
`,
		"aliased_tracer_provider": `package p
import sdktrace "go.opentelemetry.io/otel/sdk/trace"
func f() { _ = sdktrace.NewTracerProvider() }
`,
		"default_tracer_provider": `package p
import "go.opentelemetry.io/otel/sdk/trace"
func f() { _ = trace.NewTracerProvider() }
`,
		"aliased_meter_provider": `package p
import sdkmetric "go.opentelemetry.io/otel/sdk/metric"
func f() { _ = sdkmetric.NewMeterProvider() }
`,
		"default_meter_provider": `package p
import "go.opentelemetry.io/otel/sdk/metric"
func f() { _ = metric.NewMeterProvider() }
`,
		"dot_import_providers": `package p
import . "go.opentelemetry.io/otel/sdk/trace"
import . "go.opentelemetry.io/otel/sdk/metric"
func f() { _ = NewTracerProvider(); _ = NewMeterProvider() }
`,
	}
	for name, src := range badCases {
		t.Run("rejects_"+name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, name+".go", src, 0)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := otelSDKBoundaryViolations(fset, name+".go", f); len(got) == 0 {
				t.Fatalf("otelSDKBoundaryViolations(%s) = empty, want violation", name)
			}
		})
	}

	goodCases := map[string]string{
		"eshu_sdk_otel_bootstrap": `package p
import sdkotel "github.com/eshu-hq/eshu-sdk/otel"
var _ = sdkotel.BootstrapService
`,
		"otel_api_only": `package p
import (
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)
var _ metric.Meter
var _ trace.Tracer
`,
		"unrelated_helper_name": `package p
func NewTracerProvider() {}
func f() { NewTracerProvider() }
`,
	}
	for name, src := range goodCases {
		t.Run("allows_"+name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, name+".go", src, 0)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := otelSDKBoundaryViolations(fset, name+".go", f); len(got) > 0 {
				t.Fatalf("otelSDKBoundaryViolations(%s) = %v, want none", name, got)
			}
		})
	}
}
