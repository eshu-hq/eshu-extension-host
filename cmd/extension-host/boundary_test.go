// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

// Import boundary for the extension host (eshu-hq/eshu#8877 Leaf 2,
// template eshu-hq/eshu#6710; observability parity
// eshu-hq/eshu-extension-host#48): the host must not import the in-tree
// monorepo or any claim-plane-capable dependency. Postgres, graph,
// cloud, parser, cross-collector, and JWT libraries would each be a
// claim-flow or data-plane foothold, so their presence fails the
// build. The only external surface is the published SDK telemetry
// stack: eshu-sdk/{otel,collector,runtimecontract} plus the OTEL and
// Prometheus client APIs those modules expose. Every other dotted
// import still fails closed.
package main

import (
	"go/parser"
	"go/token"
	"os"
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

// ownModulePrefix is this module itself. The worker-loop lane
// (eshu-hq/eshu#8877 Lane C) added it so internal/worker can depend on
// the cutovercontract seam without tripping the whole-module guard.
// Matching is exact-or-slash (see hasModuleRoot): lookalike roots such
// as github.com/eshu-hq/eshu-extension-hostile/ stay outside.
const ownModulePrefix = "github.com/eshu-hq/eshu-extension-host/"

// allowedExternalRoots are the only external module roots a source
// file in this module may import (observability parity, #48): the
// three published SDK modules the telemetry stack is built on, the
// OTEL API/SDK package tree, and the Prometheus client. Transitive
// dependencies of those modules (gRPC, protobuf, procfs, and friends)
// may appear in the build closure — the CI boundary lane allowlists
// them there — but no source file here imports them directly.
var allowedExternalRoots = []string{
	"github.com/eshu-hq/eshu-sdk/collector",
	"github.com/eshu-hq/eshu-sdk/otel",
	"github.com/eshu-hq/eshu-sdk/runtimecontract",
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
	// The worker-loop lane (eshu-hq/eshu#8877 Lane C) carves this module
	// itself out of the stdlib-only module test so internal/worker can
	// depend on the cutovercontract seam, and observability parity (#48)
	// adds exactly the SDK telemetry roots. Any other dotted path,
	// including lookalike org paths and sibling SDK modules, still
	// reads as disallowed.
	for _, p := range []string{
		"github.com/eshu-hq/eshu-extension-host/internal/worker",
		"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract",
		"github.com/eshu-hq/eshu-extension-host/cmd/extension-host",
		"github.com/eshu-hq/eshu-sdk/collector",
		"github.com/eshu-hq/eshu-sdk/otel",
		"github.com/eshu-hq/eshu-sdk/runtimecontract/telemetrycontract",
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
		"github.com/eshu-hq/eshu-sdk/workflowv1",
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
	// The worker-loop lane (eshu-hq/eshu#8877 Lane C) opened the
	// own-module carve-out (see isAllowedModuleImport and
	// TestOwnModuleAllowlistIsNarrow); the ban list above is unchanged.
	// (An unlisted path added to go.mod breaks `go mod tidy -diff` and
	// the lint-lane `go list -m` check first; this test is the second
	// lock on the same door.)
	fset := token.NewFileSet()
	for _, path := range moduleGoFiles(t) {
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if !isAllowedModuleImport(p) {
				t.Errorf("%s imports disallowed %q", path, p)
			}
		}
	}
}
