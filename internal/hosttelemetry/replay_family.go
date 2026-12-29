// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package hosttelemetry

import (
	"strings"
	"unicode"
)

// prometheusFamilyName renders the Prometheus metric-family name the
// OTEL Prometheus exporter (otlptranslator, underscore escaping with
// suffixes) assigns an instrument: name tokens joined with "_", the
// translated unit suffix appended unless already a token, and
// "_total" moved to the end for monotonic counters. Two distinct
// replay instruments resolving to the same family would make every
// /metrics scrape fail, so replay locks families to one instrument.
func prometheusFamilyName(name, unit string, monotonic bool) string {
	tokens := strings.FieldsFunc(name, func(r rune) bool {
		return !isPromMetricChar(r)
	})
	mainUnit, perUnit := promUnitSuffixes(unit)
	tokens = addPromUnitTokens(tokens, cleanPromUnit(mainUnit), cleanPromUnit(perUnit))
	if monotonic {
		kept := make([]string, 0, len(tokens))
		for _, tok := range tokens {
			if tok != "total" {
				kept = append(kept, tok)
			}
		}
		tokens = append(kept, "total")
	}
	family := strings.Join(tokens, "_")
	if family != "" && unicode.IsDigit(rune(family[0])) {
		family = "_" + family
	}
	return family
}

// isPromMetricChar mirrors otlptranslator's compliant metric char set.
func isPromMetricChar(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') || r == ':'
}

// promUnitMap and promPerUnitMap mirror otlptranslator's UCUM tables.
var promUnitMap = map[string]string{
	"d": "days", "h": "hours", "min": "minutes", "s": "seconds",
	"ms": "milliseconds", "us": "microseconds", "ns": "nanoseconds",
	"By": "bytes", "KiBy": "kibibytes", "MiBy": "mebibytes",
	"GiBy": "gibibytes", "TiBy": "tibibytes", "KBy": "kilobytes",
	"MBy": "megabytes", "GBy": "gigabytes", "TBy": "terabytes",
	"m": "meters", "V": "volts", "A": "amperes", "J": "joules",
	"W": "watts", "g": "grams", "Cel": "celsius", "Hz": "hertz",
	"1": "", "%": "percent",
}

var promPerUnitMap = map[string]string{
	"s": "second", "m": "minute", "h": "hour", "d": "day",
	"w": "week", "mo": "month", "y": "year",
}

// promUnitSuffixes mirrors otlptranslator buildUnitSuffixes.
func promUnitSuffixes(unit string) (string, string) {
	parts := strings.SplitN(unit, "/", 2)
	var mainUnit, perUnit string
	if main := strings.TrimSpace(parts[0]); main != "" && !strings.ContainsAny(main, "{}") {
		mainUnit = main
		if mapped, ok := promUnitMap[main]; ok {
			mainUnit = mapped
		}
	}
	if len(parts) > 1 {
		if per := strings.TrimSpace(parts[1]); per != "" && !strings.ContainsAny(per, "{}") {
			perUnit = per
			if mapped, ok := promPerUnitMap[per]; ok {
				perUnit = mapped
			}
			perUnit = "per_" + perUnit
		}
	}
	return mainUnit, perUnit
}

// cleanPromUnit mirrors otlptranslator cleanUpUnit: invalid metric
// chars become "_", underscore runs collapse, one leading "_" drops.
func cleanPromUnit(unit string) string {
	mapped := strings.Map(func(r rune) rune {
		if isPromMetricChar(r) {
			return r
		}
		return '_'
	}, unit)
	var b strings.Builder
	prevUnderscore := false
	for _, r := range mapped {
		if r == '_' {
			if prevUnderscore {
				continue
			}
			prevUnderscore = true
		} else {
			prevUnderscore = false
		}
		b.WriteRune(r)
	}
	return strings.TrimPrefix(b.String(), "_")
}

// addPromUnitTokens mirrors otlptranslator addUnitTokens.
func addPromUnitTokens(tokens []string, mainUnit, perUnit string) []string {
	contains := func(want string) bool {
		for _, tok := range tokens {
			if tok == want {
				return true
			}
		}
		return false
	}
	if contains(mainUnit) {
		mainUnit = ""
	}
	if perUnit == "per_" {
		perUnit = ""
	} else {
		perUnit = strings.TrimSuffix(perUnit, "_")
		if contains(perUnit) {
			perUnit = ""
		}
	}
	if perUnit != "" {
		mainUnit = strings.TrimSuffix(mainUnit, "_")
	}
	if mainUnit != "" {
		tokens = append(tokens, mainUnit)
	}
	if perUnit != "" {
		tokens = append(tokens, perUnit)
	}
	return tokens
}

// normalizeLabelKey renders a label key the way otlptranslator's
// LabelNamer (no UTF8, no preserved underscore runs) does: invalid
// chars and underscores collapse into single "_" separators, a
// leading digit gains a "key_" prefix, and a __reserved__ spelling
// keeps its double-underscore frame.
func normalizeLabelKey(key string) string {
	reserved := len(key) >= 4 && strings.HasPrefix(key, "__") && strings.HasSuffix(key, "__")
	body := key
	if reserved {
		body = key[2 : len(key)-2]
	}
	var b strings.Builder
	prevUnderscore := false
	for _, r := range body {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteRune('_')
			prevUnderscore = true
		}
	}
	normalized := b.String()
	if reserved {
		normalized = "__" + normalized + "__"
	}
	if normalized != "" && unicode.IsDigit(rune(normalized[0])) {
		normalized = "key_" + normalized
	}
	return normalized
}

// normalizeLabels returns labels keyed by their Prometheus label
// names, or ok=false when two distinct raw keys collapse to one
// normalized key or a key normalizes to nothing but underscores
// (the exporter would reject the series at scrape time).
func normalizeLabels(labels map[string]string) (map[string]string, bool) {
	if len(labels) == 0 {
		return labels, true
	}
	out := make(map[string]string, len(labels))
	for k, v := range labels {
		normalized := normalizeLabelKey(k)
		if strings.Trim(normalized, "_") == "" {
			return nil, false
		}
		if _, exists := out[normalized]; exists {
			return nil, false
		}
		out[normalized] = v
	}
	return out, true
}
