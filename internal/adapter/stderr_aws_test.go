// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package adapter

import (
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-extension-host/internal/cutovercontract"
)

func TestAWSScannerAggregatesServiceAndPostureReads(t *testing.T) {
	t.Parallel()
	scanner := newAWSTimingStderrScanner()
	lines := []string{
		`{"time":"2026-01-01T00:00:00Z","level":"INFO","msg":"service read","service":"ec2","duration_ms":120,"account_id":"123","region":"us-east-1","pass":"full","outcome":"ok","sdk_retries":1}`,
		`{"msg":"service read","service":"ec2","duration_ms":30}`,
		`{"msg":"service read","service":"s3","duration_ms":45}`,
		`{"msg":"unrelated log","service":"ec2","duration_ms":999}`,
		`{"msg":"posture read","service":"inspector2","duration_ms":500,"coverage_pages":4,"finding_pages":9,"rows":77,"region":"us-east-1","outcome":"ok","cycle_complete":true}`,
		`{"msg":"posture read","duration_ms":100,"coverage_pages":1,"finding_pages":2}`,
	}
	// Feed in two chunks split mid-line to prove streaming behavior.
	joined := strings.Join(lines, "\n") + "\n"
	if _, err := scanner.Write([]byte(joined[:40])); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := scanner.Write([]byte(joined[40:])); err != nil {
		t.Fatalf("Write: %v", err)
	}
	timings := scanner.Timings()
	if timings == nil {
		t.Fatal("Timings = nil, want aggregated timings")
	}
	if len(timings.Services) != 2 {
		t.Fatalf("Services = %+v, want ec2 and s3", timings.Services)
	}
	// Sorted ascending by canonical service name.
	if timings.Services[0].Service != "ec2" || timings.Services[0].DurationMS != 150 {
		t.Errorf("Services[0] = %+v, want ec2/150", timings.Services[0])
	}
	if timings.Services[1].Service != "s3" || timings.Services[1].DurationMS != 45 {
		t.Errorf("Services[1] = %+v, want s3/45", timings.Services[1])
	}
	if timings.Posture == nil {
		t.Fatal("Posture = nil, want summed posture figures")
	}
	if timings.Posture.DurationMS != 600 || timings.Posture.CoveragePages != 5 ||
		timings.Posture.FindingPages != 11 || timings.Posture.Rows != 77 {
		t.Errorf("Posture = %+v, want 600/5/11/77", *timings.Posture)
	}
	if timings.DroppedRecords != 0 || timings.Truncated {
		t.Errorf("dropped=%d truncated=%v, want 0/false", timings.DroppedRecords, timings.Truncated)
	}
}

func TestAWSScannerDropsHostileRecords(t *testing.T) {
	t.Parallel()
	hostile := []string{
		`{"msg":"service read","service":"not-a-service","duration_ms":10}`,
		`{"msg":"service read","service":"ec2","duration_ms":-5}`,
		`{"msg":"service read","service":"ec2","duration_ms":1.5}`,
		`{"msg":"service read","service":"ec2","duration_ms":"10"}`,
		`{"msg":"service read","service":"ec2","duration_ms":10,"duration_ms":11}`,
		`{"msg":"service read","service":"ec2","duration_ms":10,"token":"secret"}`,
		`{"msg":"service read","service":"ec2"}`,
		`{"msg":"service read","service":"ec2","duration_ms":10,"coverage_pages":1}`,
		`{"msg":"posture read","service":"ec2","duration_ms":10,"coverage_pages":1,"finding_pages":1}`,
		`{"msg":"posture read","duration_ms":10,"coverage_pages":1}`,
		`{"msg":"posture read","duration_ms":010,"coverage_pages":1,"finding_pages":1}`,
		`{"msg":"posture read","duration_ms":10,"coverage_pages":1,"finding_pages":1} trailing`,
		`{"msg":"service read","service":"ec2","duration_ms":10,"pass":42}`,
	}
	scanner := newAWSTimingStderrScanner()
	for _, line := range hostile {
		if _, err := scanner.Write([]byte(line + "\n")); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	// One valid line proves hostile lines never poison valid ones.
	if _, err := scanner.Write([]byte(`{"msg":"service read","service":"iam","duration_ms":5}` + "\n")); err != nil {
		t.Fatalf("Write valid: %v", err)
	}
	timings := scanner.Timings()
	if timings == nil {
		t.Fatal("Timings = nil, want dropped count plus the valid record")
	}
	if timings.DroppedRecords != int64(len(hostile)) {
		t.Errorf("DroppedRecords = %d, want %d", timings.DroppedRecords, len(hostile))
	}
	if len(timings.Services) != 1 || timings.Services[0].Service != "iam" || timings.Services[0].DurationMS != 5 {
		t.Errorf("Services = %+v, want only iam/5", timings.Services)
	}
	if strings.Contains(timings.Services[0].Service, "secret") {
		t.Fatal("satellite string leaked into timings")
	}
}

func TestAWSScannerBoundsAndTrailingLine(t *testing.T) {
	t.Parallel()
	scanner := newBoundedAWSTimingStderrScanner(120, 10)
	line := `{"msg":"service read","service":"ec2","duration_ms":10}` + "\n"
	if _, err := scanner.Write([]byte(strings.Repeat(line, 5))); err != nil {
		t.Fatalf("Write: %v", err)
	}
	timings := scanner.Timings()
	if timings == nil || !timings.Truncated {
		t.Fatalf("Timings = %+v, want truncated=true past the byte cap", timings)
	}

	lines := newBoundedAWSTimingStderrScanner(1<<20, 2)
	if _, err := lines.Write([]byte("noise\nnoise\n" + `{"msg":"service read","service":"ec2","duration_ms":10}` + "\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	lt := lines.Timings()
	if lt == nil || !lt.Truncated {
		t.Fatalf("line-cap Timings = %+v, want truncated=true past the line cap", lt)
	}

	// An unterminated trailing line still finalizes at Timings time.
	trailing := newAWSTimingStderrScanner()
	if _, err := trailing.Write([]byte(`{"msg":"service read","service":"rds","duration_ms":9}`)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	tt := trailing.Timings()
	if tt == nil || len(tt.Services) != 1 || tt.Services[0].DurationMS != 9 {
		t.Fatalf("trailing Timings = %+v, want rds/9", tt)
	}
	// Writes after Timings are no-ops (sealed snapshot).
	if n, err := trailing.Write([]byte("more\n")); err != nil || n != 5 {
		t.Errorf("sealed Write = (%d, %v), want (5, nil)", n, err)
	}
}

func TestAWSScannerOversizeLineDroppedWhenPrefilterMatches(t *testing.T) {
	t.Parallel()
	scanner := newAWSTimingStderrScanner()
	oversize := `{"msg":"service read","service":"ec2","duration_ms":10,"pad":"` + strings.Repeat("x", 5000) + `"}` + "\n"
	if _, err := scanner.Write([]byte(oversize)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	timings := scanner.Timings()
	if timings == nil || timings.DroppedRecords != 1 || len(timings.Services) != 0 {
		t.Fatalf("Timings = %+v, want one dropped oversize record and no services", timings)
	}
}

func TestMergeAWSReadTimings(t *testing.T) {
	t.Parallel()
	dst := &AWSReadTimings{
		Services:       []AWSServiceReadTiming{{Service: "ec2", DurationMS: 10}},
		DroppedRecords: 1,
	}
	src := &AWSReadTimings{
		Services:  []AWSServiceReadTiming{{Service: "ec2", DurationMS: 5}, {Service: "s3", DurationMS: 7}},
		Posture:   &AWSPostureReadFigures{DurationMS: 100, CoveragePages: 1, FindingPages: 2, Rows: 3},
		Truncated: true,
	}
	merged := cutovercontract.MergeAWSReadTimings(dst, src)
	if len(merged.Services) != 2 || merged.Services[0].DurationMS != 15 {
		t.Errorf("merged services = %+v, want ec2/15 + s3/7", merged.Services)
	}
	if merged.Posture == nil || merged.Posture.DurationMS != 100 || !merged.Truncated || merged.DroppedRecords != 1 {
		t.Errorf("merged = %+v, want posture copied, truncated, dropped=1", merged)
	}
	if got := cutovercontract.MergeAWSReadTimings(nil, src); got == nil || got.Posture == nil {
		t.Errorf("merge into nil = %+v, want clone of src", got)
	}
	if got := cutovercontract.MergeAWSReadTimings(dst, nil); got != dst {
		t.Errorf("merge nil src changed dst")
	}
}

func TestCanonicalAWSServiceVocabulary(t *testing.T) {
	t.Parallel()
	for _, svc := range []string{"ec2", "inspector2", "ssm_host_inventory", "trustedadvisor", "xray"} {
		if canon, ok := canonicalAWSService(svc); !ok || canon != svc {
			t.Errorf("canonicalAWSService(%q) = (%q, %v), want itself/true", svc, canon, ok)
		}
	}
	if _, ok := canonicalAWSService("EC2"); ok {
		t.Error("canonicalAWSService(EC2) accepted a case variant")
	}
	if len(knownAWSServices) < 100 {
		t.Errorf("vocabulary has %d services, want the full canonical superset", len(knownAWSServices))
	}
}
