// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package cutovercontract

import (
	"math"
	"testing"
)

func TestMergeAWSReadTimingsSumsSortsAndSaturates(t *testing.T) {
	t.Parallel()
	dst := &AWSReadTimings{
		Services:       []AWSServiceReadTiming{{Service: "s3", DurationMS: math.MaxInt64 - 1}, {Service: "ec2", DurationMS: 10}},
		Posture:        &AWSPostureReadFigures{DurationMS: 100, CoveragePages: 1},
		DroppedRecords: 2,
	}
	src := &AWSReadTimings{
		Services:       []AWSServiceReadTiming{{Service: "s3", DurationMS: 10}, {Service: "ec2", DurationMS: 5}},
		Posture:        &AWSPostureReadFigures{DurationMS: 50, FindingPages: 3, Rows: 7},
		DroppedRecords: 1,
		Truncated:      true,
	}
	merged := MergeAWSReadTimings(dst, src)
	if len(merged.Services) != 2 || merged.Services[0].Service != "ec2" || merged.Services[0].DurationMS != 15 {
		t.Fatalf("merged services = %+v, want sorted ec2/15 first", merged.Services)
	}
	if merged.Services[1].DurationMS != math.MaxInt64 {
		t.Fatalf("saturated s3 = %d, want MaxInt64", merged.Services[1].DurationMS)
	}
	if merged.Posture.DurationMS != 150 || merged.Posture.CoveragePages != 1 || merged.Posture.FindingPages != 3 || merged.Posture.Rows != 7 {
		t.Fatalf("merged posture = %+v", merged.Posture)
	}
	if merged.DroppedRecords != 3 || !merged.Truncated {
		t.Fatalf("merged dropped/truncated = %d/%v, want 3/true", merged.DroppedRecords, merged.Truncated)
	}
}

func TestMergeAWSReadTimingsNilAndCloneAndEmpty(t *testing.T) {
	t.Parallel()
	src := &AWSReadTimings{
		Services: []AWSServiceReadTiming{{Service: "ec2", DurationMS: 4}},
		Posture:  &AWSPostureReadFigures{Rows: 2},
	}
	if got := MergeAWSReadTimings(src, nil); got != src {
		t.Fatal("merge nil src changed dst")
	}
	clone := MergeAWSReadTimings(nil, src)
	if clone == nil || clone == src || clone.Posture == src.Posture || len(clone.Services) != 1 {
		t.Fatalf("merge into nil = %+v, want deep clone", clone)
	}
	clone.Services[0].DurationMS = 99
	if src.Services[0].DurationMS != 4 {
		t.Fatal("clone shares services with src")
	}
	if got := CloneAWSReadTimings(nil); got != nil {
		t.Fatalf("Clone(nil) = %+v, want nil", got)
	}
	empty := MergeAWSReadTimings(&AWSReadTimings{}, &AWSReadTimings{})
	if empty.Services != nil || empty.Posture != nil {
		t.Fatalf("empty merge = %+v, want nil services/posture", empty)
	}
	onlyDstPosture := MergeAWSReadTimings(
		&AWSReadTimings{Posture: &AWSPostureReadFigures{DurationMS: 3}},
		&AWSReadTimings{},
	)
	if onlyDstPosture.Posture == nil || onlyDstPosture.Posture.DurationMS != 3 {
		t.Fatalf("dst-only posture lost: %+v", onlyDstPosture)
	}
}
