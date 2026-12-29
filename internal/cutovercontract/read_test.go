// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package cutovercontract

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type stubRunStatusReader struct {
	status RunStatus
	err    error
}

func (s stubRunStatusReader) GetRunStatus(_ context.Context, _ string) (RunStatus, error) {
	return s.status, s.err
}

func TestReadContractTypesAndSentinel(t *testing.T) {
	if !errors.Is(ErrRunNotFound, ErrRunNotFound) {
		t.Fatal("ErrRunNotFound should match itself via errors.Is")
	}

	var reader RunStatusReader = stubRunStatusReader{
		status: RunStatus{
			RunID:               "run-1",
			TriggerKind:         "scheduled",
			State:               "running",
			RequestedScopeSet:   `{"scopes":["tempo"]}`,
			RequestedCollector:  "tempo",
			CollectorKind:       "tempo",
			CollectorInstanceID: "tempo-cx-qa",
			CreatedAt:           time.Unix(1700000000, 0).UTC(),
		},
	}
	got, err := reader.GetRunStatus(context.Background(), "run-1")
	if err != nil {
		t.Fatalf("GetRunStatus() error = %v", err)
	}
	if got.RunID != "run-1" || got.CollectorInstanceID != "tempo-cx-qa" {
		t.Fatalf("GetRunStatus() = %+v, want run-1 / tempo-cx-qa", got)
	}

	req := ListRunsRequest{Status: "running", Limit: 25, Cursor: "cur-1"}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal ListRunsRequest: %v", err)
	}
	var decoded ListRunsRequest
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal ListRunsRequest: %v", err)
	}
	if decoded != req {
		t.Fatalf("ListRunsRequest round-trip = %+v, want %+v", decoded, req)
	}

	emptyRaw, err := json.Marshal(ListRunsRequest{})
	if err != nil {
		t.Fatalf("marshal empty ListRunsRequest: %v", err)
	}
	if string(emptyRaw) != `{}` {
		t.Fatalf("empty ListRunsRequest JSON = %s, want {}", emptyRaw)
	}

	page := ListRunsPage{
		Runs:       []RunSummary{{RunID: "run-1", State: "running"}},
		NextCursor: "cur-2",
		AsOf:       time.Unix(1700000100, 0).UTC(),
	}
	if len(page.Runs) != 1 || page.NextCursor != "cur-2" {
		t.Fatalf("unexpected ListRunsPage: %+v", page)
	}

	inst := CollectorInstance{
		InstanceID:    "tempo-cx-qa",
		CollectorKind: "tempo",
		Enabled:       true,
		ClaimsEnabled: true,
	}
	if !inst.Enabled || !inst.ClaimsEnabled {
		t.Fatalf("unexpected CollectorInstance: %+v", inst)
	}

	lease := Lease{
		ClaimID:      "claim-1",
		RunID:        "run-1",
		LeaseID:      "lease-1",
		FencingToken: 7,
	}
	if lease.ClaimID != "claim-1" || lease.RunID != "run-1" || lease.FencingToken != 7 {
		t.Fatalf("unexpected Lease: %+v", lease)
	}
}
