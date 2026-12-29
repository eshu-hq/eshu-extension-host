// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package hosttelemetry

import (
	"math"
	"net"
	"regexp"
	"strings"
	"unicode"

	"github.com/eshu-hq/eshu-sdk/collector"
)

// normalizeReplayName renders a metric name the way the Prometheus
// exporter does (dots become underscores, lower-cased) so reserved
// and cross-kind checks cannot be bypassed by dot spellings such as
// eshu.dp.component.extension.results.total.
func normalizeReplayName(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), ".", "_")
}

// reservedReplayPrefixes are metric namespaces the host itself owns,
// in normalized (underscore) form.
var reservedReplayPrefixes = []string{
	"eshu_dp_component_extension_",
	"extension_host_",
	"extension_host",
	"go_",
	"process_",
	"promhttp_",
	"otel_scope_",
	"target_info",
}

// reservedReplayName reports whether name falls in a host-owned
// namespace after dot normalization. The replay drops counter itself
// (MetricReplayDrops) is covered by the component-extension prefix
// and named explicitly so it stays reserved if the prefix ever moves.
func reservedReplayName(name string) bool {
	normalized := normalizeReplayName(name)
	if normalized == normalizeReplayName(MetricReplayDrops) {
		return true
	}
	for _, prefix := range reservedReplayPrefixes {
		if strings.HasPrefix(normalized, prefix) {
			return true
		}
	}
	return false
}

// blockedLabelKeyTokens are identifier, PII, secret, and OTEL-reserved
// name classes. A label key is rejected when any underscore/dot/hyphen
// separated token names one of these classes, when the whole key is in
// blockedLabelKeys, or when it ends in a blocked suffix. Class-based
// matching means unlisted synonyms and long forms (customer_identifier,
// repo_url, target_host) are rejected too, not passed through.
var blockedLabelKeyTokens = map[string]struct{}{
	"id": {}, "identifier": {}, "ids": {}, "identifiers": {},
	"url": {}, "uri": {}, "endpoint": {}, "host": {}, "hostname": {},
	"email": {}, "ip": {}, "address": {}, "path": {}, "arn": {}, "sha": {},
	"cookie": {}, "session": {}, "jwt": {}, "oauth": {}, "token": {},
	"secret": {}, "password": {}, "credential": {}, "credentials": {},
	"principal": {}, "tenant": {}, "account": {}, "user": {}, "username": {},
	"scope": {}, "claim": {}, "trace": {}, "span": {},
}

var blockedLabelKeys = map[string]struct{}{
	"scope_id": {}, "work_item_id": {}, "claim_id": {}, "instance_id": {},
	"service_instance_id": {}, "tenant_id": {}, "workspace_id": {},
	"account_id": {}, "repository_id": {}, "principal_id": {},
	"project_id": {}, "trace_id": {}, "span_id": {}, "commit_sha": {},
	"commit": {}, "namespace": {}, "repository": {}, "repo": {},
	"workspace": {}, "project": {}, "instance": {}, "private_key": {},
	"le": {}, "quantile": {}, "service_name": {}, "service_namespace": {},
	"service_version": {}, "job": {}, "instance_name": {},
	"otel_scope_name": {}, "otel_scope_version": {}, "otel_scope_schema_url": {},
	"url": {}, "uri": {}, "endpoint": {}, "host": {}, "email": {},
	"user": {}, "ip": {}, "path": {}, "arn": {}, "cookie": {},
	"session": {}, "jwt": {}, "oauth": {},
}

var blockedLabelKeySuffixes = []string{
	"_id", "_ids", "_identifier", "_identifiers", "_arn", "_arns",
	"_sha", "_url", "_urls", "_uri", "_uris", "_email", "_emails",
	"_endpoint", "_host", "_hostname", "_ip", "_path", "_token", "_key_id",
}

// replayLabelKeyRejected reports whether a label key belongs to a
// rejected class: sensitive names (SDK predicate), exact blocked names,
// any blocked class token, blocked suffixes, or OTEL/exporter-reserved
// namespaces (service_*, otel_*).
func replayLabelKeyRejected(key string) bool {
	if key == "" || collector.IsSensitiveKeyName(key) {
		return true
	}
	normalized := strings.NewReplacer(".", "_", "-", "_").Replace(strings.ToLower(key))
	if _, blocked := blockedLabelKeys[normalized]; blocked {
		return true
	}
	if strings.HasPrefix(normalized, "otel_") || strings.HasPrefix(normalized, "otel_scope_") ||
		strings.HasPrefix(normalized, "service_") {
		return true
	}
	for _, suffix := range blockedLabelKeySuffixes {
		if strings.HasSuffix(normalized, suffix) {
			return true
		}
	}
	for _, token := range strings.Split(normalized, "_") {
		if token == "" {
			continue
		}
		if _, blocked := blockedLabelKeyTokens[token]; blocked {
			return true
		}
	}
	return false
}

var (
	replayUUIDPattern     = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	replayHostnamePattern = regexp.MustCompile(`(?i)^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}(:[0-9]{1,5})?$`)
	replayHexPattern      = regexp.MustCompile(`(?i)^[0-9a-f]{32,}$`)
	replayEmailPattern    = regexp.MustCompile(`(?i)^[^@\s]+@[^@\s]+\.[^@\s]+$`)
)

// replayLabelValueRejected reports whether a label value has a shape
// that must never become an unbounded/identifying series label: URLs,
// emails, IP addresses (including with ports/CIDR), hostnames, ARNs,
// filesystem/URL paths, UUIDs, long hex digests, JWT-shaped tokens, or
// any whitespace/control characters.
func replayLabelValueRejected(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == 0x7f {
			return true
		}
	}
	lower := strings.ToLower(value)
	switch {
	case strings.Contains(value, "://"), strings.ContainsAny(value, `/\`),
		strings.HasPrefix(value, "~"), strings.HasPrefix(value, "arn:"),
		strings.Contains(value, ":arn:"), strings.Contains(lower, "-----begin"),
		strings.HasPrefix(lower, "eyj") && strings.Count(value, ".") >= 2,
		strings.HasPrefix(lower, "www."):
		return true
	case replayUUIDPattern.MatchString(value),
		replayEmailPattern.MatchString(value),
		replayHostnamePattern.MatchString(value),
		replayHexPattern.MatchString(value):
		return true
	}
	if ip := net.ParseIP(value); ip != nil {
		return true
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		if net.ParseIP(host) != nil || replayHostnamePattern.MatchString(host) {
			return true
		}
	}
	return false
}

// replayLabelsRejected reports whether any label key or value in the
// set is rejected. Defense in depth beyond the SDK validator, which
// only rejects sensitive key names and secret-shaped values.
func replayLabelsRejected(labels map[string]string) bool {
	for k, v := range labels {
		if replayLabelKeyRejected(k) || replayLabelValueRejected(v) {
			return true
		}
	}
	return false
}

// histogramValueRejected reports whether a histogram delta carries a
// negative or non-finite sum, a negative or non-finite bound, or a
// bucket representative (for a bucket that would be recorded) that is
// negative, NaN, or +Inf, including the MaxFloat64 overflow bucket
// whose Nextafter representative is +Inf.
func histogramValueRejected(h collector.HistogramDelta) bool {
	if math.IsNaN(h.Sum) || math.IsInf(h.Sum, 0) || h.Sum < 0 {
		return true
	}
	for _, bound := range h.Bounds {
		if math.IsNaN(bound) || math.IsInf(bound, 0) || bound < 0 {
			return true
		}
	}
	for bucket, count := range h.BucketCounts {
		if count == 0 {
			continue
		}
		rep := bucketRepresentative(h.Bounds, bucket)
		if math.IsNaN(rep) || math.IsInf(rep, 0) || rep < 0 {
			return true
		}
	}
	return false
}
