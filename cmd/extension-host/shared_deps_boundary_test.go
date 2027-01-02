// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	deprecatedAPIContractImport = "github.com/eshu-hq/eshu-sdk/apicontract"
	eshuParserImportPrefix      = "github.com/eshu-hq/eshu-parser"
	otelExportersImportPrefix   = "go.opentelemetry.io/otel/exporters"
	otelSDKMetricImportPath     = "go.opentelemetry.io/otel/sdk/metric"
	otelSDKTraceImportPath      = "go.opentelemetry.io/otel/sdk/trace"

	sharedDepsAllowTreeSitter = false
	sharedDepsAllowEshuParser = false
)

type sharedDepsViolationKind int

const (
	violationAPIContract sharedDepsViolationKind = iota + 1
	violationOTELExporter
	violationOTELProvider
	violationTreeSitter
	violationEshuParser
)

type sharedDepsViolation struct {
	kind sharedDepsViolationKind
	msg  string
}

// TestSharedDepsBoundary prevents cross-repo wheel-reinvention in non-test Go
// code by banning deprecated eshu-sdk/apicontract imports, direct OTEL exporter
// imports or custom sdk{metric,trace}.New*Provider construction outside
// eshu-sdk/otel, direct tree-sitter/go-sitter-forest imports outside
// eshu-parser, and CGO eshu-parser imports in pure-Go repositories.
func TestSharedDepsBoundary(t *testing.T) {
	t.Parallel()

	modRoot := sharedDepsModuleRoot(t, 2)

	otelProviderRatchet := map[string]int{}
	treeSitterRatchet := map[string]int{}
	gotOTELProviderCounts := make(map[string]int, len(otelProviderRatchet))
	gotTSCounts := make(map[string]int, len(treeSitterRatchet))

	var (
		scanned    int
		violations []string
	)
	err := filepath.WalkDir(modRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if path != modRoot && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			switch name {
			case "vendor", "testdata", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) // #nosec G304 -- test walks repository Go files
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(modRoot, path)
		if err != nil {
			rel = path
		}
		rel = filepath.ToSlash(rel)
		scanned++

		fileViolations, err := checkSharedDepsSource(rel, src, sharedDepsAllowTreeSitter, sharedDepsAllowEshuParser)
		if err != nil {
			return err
		}
		for _, v := range fileViolations {
			switch v.kind {
			case violationOTELProvider:
				if _, ok := otelProviderRatchet[rel]; ok {
					gotOTELProviderCounts[rel]++
					continue
				}
			case violationTreeSitter:
				if _, ok := treeSitterRatchet[rel]; ok {
					gotTSCounts[rel]++
					continue
				}
			}
			violations = append(violations, v.msg)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk module for shared-deps boundary check: %v", err)
	}
	if scanned == 0 {
		t.Fatalf("incomplete shared-deps boundary scan under %s: scanned 0 non-test Go files", modRoot)
	}
	for _, v := range violations {
		t.Error(v)
	}
	for rel, want := range otelProviderRatchet {
		got := gotOTELProviderCounts[rel]
		if got > want {
			t.Errorf("%s: OTEL provider violation count grew from %d to %d; use github.com/eshu-hq/eshu-sdk/otel.{BootstrapService,BootstrapCollector} instead", rel, want, got)
		} else if got < want {
			t.Errorf("%s: OTEL provider violation count dropped from %d to %d; tighten or remove its otelProviderRatchet entry", rel, want, got)
		}
	}
	for rel, want := range treeSitterRatchet {
		got := gotTSCounts[rel]
		if got > want {
			t.Errorf("%s: tree-sitter import count grew from %d to %d; migrate to github.com/eshu-hq/eshu-parser instead", rel, want, got)
		} else if got < want {
			t.Errorf("%s: tree-sitter import count dropped from %d to %d; tighten or remove its treeSitterRatchet entry", rel, want, got)
		}
	}
}

// sharedDepsModuleRoot resolves the Go module root from os.Getwd (safe under
// -trimpath) by walking up the expected package depth and verifying go.mod.
func sharedDepsModuleRoot(t *testing.T, depth int) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	for range depth {
		dir = filepath.Dir(dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		t.Fatalf("expected go.mod at %s (depth=%d): %v", dir, depth, err)
	}
	return dir
}

// TestSharedDepsBoundaryDetectsSeededViolations verifies the AST checker catches
// deprecated apicontract, direct OTEL exporters/providers (including aliased and
// dot imports), direct tree-sitter/go-sitter-forest imports, and CGO eshu-parser
// imports while accepting canonical SDK and OTEL API usage.
func TestSharedDepsBoundaryDetectsSeededViolations(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		src       string
		wantMatch string
		wantKind  sharedDepsViolationKind
	}{
		{
			name: "allowed_canonical_sdk_and_otel_api",
			src: `package sample
import (
	sdkotel "github.com/eshu-hq/eshu-sdk/otel"
	"github.com/eshu-hq/eshu-sdk/wirecontract/httpwire"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)
var _ = sdkotel.DefaultGoMemLimitMetricName
var _ = httpwire.EnvelopeMIME
var _ metric.MeterProvider
var _ trace.TracerProvider
var _ = noop.NewTracerProvider()
`,
			wantMatch: "",
		},
		{
			name:      "forbidden_deprecated_apicontract",
			src:       "package sample\nimport _ \"github.com/eshu-hq/eshu-sdk/apicontract\"\n",
			wantMatch: "wirecontract/httpwire.EnvelopeMIME",
			wantKind:  violationAPIContract,
		},
		{
			name:      "forbidden_otel_exporter_import",
			src:       "package sample\nimport _ \"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc\"\n",
			wantMatch: "eshu-sdk/otel",
			wantKind:  violationOTELExporter,
		},
		{
			name: "forbidden_sdkmetric_NewMeterProvider",
			src: `package sample
import sdkmetric "go.opentelemetry.io/otel/sdk/metric"
func f() { _ = sdkmetric.NewMeterProvider() }
`,
			wantMatch: "eshu-sdk/otel",
			wantKind:  violationOTELProvider,
		},
		{
			name: "forbidden_sdktrace_NewTracerProvider_default_alias",
			src: `package sample
import "go.opentelemetry.io/otel/sdk/trace"
func f() { _ = trace.NewTracerProvider() }
`,
			wantMatch: "eshu-sdk/otel",
			wantKind:  violationOTELProvider,
		},
		{
			name: "forbidden_dot_import_otel_sdk_metric",
			src: `package sample
import . "go.opentelemetry.io/otel/sdk/metric"
var _ = NewMeterProvider
`,
			wantMatch: "eshu-sdk/otel",
			wantKind:  violationOTELProvider,
		},
		{
			name: "forbidden_dot_import_otel_sdk_trace",
			src: `package sample
import . "go.opentelemetry.io/otel/sdk/trace"
var _ = NewTracerProvider
`,
			wantMatch: "eshu-sdk/otel",
			wantKind:  violationOTELProvider,
		},
		{
			name:      "forbidden_direct_tree_sitter_import",
			src:       "package sample\nimport _ \"github.com/tree-sitter/go-tree-sitter\"\n",
			wantMatch: "eshu-sdk/parsercontract",
			wantKind:  violationTreeSitter,
		},
		{
			name:      "forbidden_go_sitter_forest_import",
			src:       "package sample\nimport _ \"github.com/alexaandru/go-sitter-forest/sql\"\n",
			wantMatch: "eshu-sdk/parsercontract",
			wantKind:  violationTreeSitter,
		},
		{
			name:      "forbidden_cgo_eshu_parser_in_pure_go_repo",
			src:       "package sample\nimport _ \"github.com/eshu-hq/eshu-parser\"\n",
			wantMatch: "eshu-sdk/parsercontract",
			wantKind:  violationEshuParser,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := checkSharedDepsSource("seeded.go", []byte(tc.src), sharedDepsAllowTreeSitter, sharedDepsAllowEshuParser)
			if err != nil {
				t.Fatalf("checkSharedDepsSource error: %v", err)
			}
			if tc.wantMatch == "" {
				if len(got) != 0 {
					t.Fatalf("expected no violations, got %v", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("expected exactly 1 violation (kind=%d), got %d: %v", tc.wantKind, len(got), got)
			}
			if got[0].kind != tc.wantKind {
				t.Fatalf("expected violation kind %d, got %d (%s)", tc.wantKind, got[0].kind, got[0].msg)
			}
			if !strings.Contains(got[0].msg, tc.wantMatch) {
				t.Fatalf("expected violation containing %q, got %q", tc.wantMatch, got[0].msg)
			}
		})
	}
}

func checkSharedDepsSource(rel string, src []byte, allowTreeSitter, allowEshuParser bool) ([]sharedDepsViolation, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", rel, err)
	}

	var (
		violations    []sharedDepsViolation
		metricAliases = map[string]bool{}
		traceAliases  = map[string]bool{}
	)

	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("unquote import in %s: %w", rel, err)
		}
		line := fset.Position(imp.Pos()).Line
		if importPath == deprecatedAPIContractImport || strings.HasPrefix(importPath, deprecatedAPIContractImport+"/") {
			violations = append(violations, sharedDepsViolation{
				kind: violationAPIContract,
				msg: fmt.Sprintf(
					"%s:%d: forbidden deprecated import %q; use github.com/eshu-hq/eshu-sdk/wirecontract/httpwire.EnvelopeMIME instead",
					rel, line, importPath,
				),
			})
		}
		if importPath == otelExportersImportPrefix || strings.HasPrefix(importPath, otelExportersImportPrefix+"/") {
			violations = append(violations, sharedDepsViolation{
				kind: violationOTELExporter,
				msg: fmt.Sprintf(
					"%s:%d: forbidden direct OTEL exporter import %q; use github.com/eshu-hq/eshu-sdk/otel.{BootstrapService,BootstrapCollector} instead",
					rel, line, importPath,
				),
			})
		}
		if !allowTreeSitter && (strings.Contains(importPath, "tree-sitter") || strings.Contains(importPath, "treesitter") || strings.Contains(importPath, "go-sitter-forest")) {
			violations = append(violations, sharedDepsViolation{
				kind: violationTreeSitter,
				msg: fmt.Sprintf(
					"%s:%d: forbidden direct tree-sitter import %q; use pure-Go github.com/eshu-hq/eshu-sdk/parsercontract (or move CGO parsing to github.com/eshu-hq/eshu-parser) instead",
					rel, line, importPath,
				),
			})
		}
		if !allowEshuParser && (importPath == eshuParserImportPrefix || strings.HasPrefix(importPath, eshuParserImportPrefix+"/")) {
			violations = append(violations, sharedDepsViolation{
				kind: violationEshuParser,
				msg: fmt.Sprintf(
					"%s:%d: forbidden CGO eshu-parser import %q in pure-Go repo; use pure-Go github.com/eshu-hq/eshu-sdk/parsercontract or github.com/eshu-hq/eshu-sdk/terraformschema instead",
					rel, line, importPath,
				),
			})
		}
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		switch importPath {
		case otelSDKMetricImportPath:
			switch alias {
			case "":
				metricAliases["metric"] = true
			case ".":
				violations = append(violations, sharedDepsViolation{
					kind: violationOTELProvider,
					msg: fmt.Sprintf(
						"%s:%d: forbidden dot-import of %q; use github.com/eshu-hq/eshu-sdk/otel.{BootstrapService,BootstrapCollector} instead",
						rel, line, importPath,
					),
				})
			case "_":
			default:
				metricAliases[alias] = true
			}
		case otelSDKTraceImportPath:
			switch alias {
			case "":
				traceAliases["trace"] = true
			case ".":
				violations = append(violations, sharedDepsViolation{
					kind: violationOTELProvider,
					msg: fmt.Sprintf(
						"%s:%d: forbidden dot-import of %q; use github.com/eshu-hq/eshu-sdk/otel.{BootstrapService,BootstrapCollector} instead",
						rel, line, importPath,
					),
				})
			case "_":
			default:
				traceAliases[alias] = true
			}
		}
	}

	if len(metricAliases) == 0 && len(traceAliases) == 0 {
		return violations, nil
	}

	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if sel.Sel.Name == "NewMeterProvider" && metricAliases[id.Name] {
			line := fset.Position(sel.Pos()).Line
			violations = append(violations, sharedDepsViolation{
				kind: violationOTELProvider,
				msg: fmt.Sprintf(
					"%s:%d: forbidden direct sdkmetric.NewMeterProvider construction; use github.com/eshu-hq/eshu-sdk/otel.{BootstrapService,BootstrapCollector} instead",
					rel, line,
				),
			})
		}
		if sel.Sel.Name == "NewTracerProvider" && traceAliases[id.Name] {
			line := fset.Position(sel.Pos()).Line
			violations = append(violations, sharedDepsViolation{
				kind: violationOTELProvider,
				msg: fmt.Sprintf(
					"%s:%d: forbidden direct sdktrace.NewTracerProvider construction; use github.com/eshu-hq/eshu-sdk/otel.{BootstrapService,BootstrapCollector} instead",
					rel, line,
				),
			})
		}
		return true
	})

	return violations, nil
}
