// SPDX-License-Identifier: MIT
// Copyright (c) 2026 eshu-hq

package cutovercontract

import (
	"context"
	"errors"
	"time"
)

// ErrRunNotFound reports a missing workflow run on the read plane
// (HTTP 404 or protocol code not_found).
var ErrRunNotFound = errors.New("cutovercontract: run not found")

// RunStatus is the host read-subset of workflow.v1 GetRunStatusResponse:
// the run identity, lifecycle state, requested scope set payload, collector
// identity hints, and timestamps.
type RunStatus struct {
	RunID               string
	TriggerKind         string
	State               string
	RequestedScopeSet   string
	RequestedCollector  string
	CollectorKind       string
	CollectorInstanceID string
	CreatedAt           time.Time
	UpdatedAt           time.Time
	FinishedAt          time.Time
	AsOf                time.Time
}

// RunSummary is the host read-subset of one workflow.v1 RunSummary row
// returned by ListRuns.
type RunSummary struct {
	RunID              string
	TriggerKind        string
	State              string
	RequestedScopeSet  string
	RequestedCollector string
	CreatedAt          time.Time
	UpdatedAt          time.Time
	FinishedAt         time.Time
}

// ListRunsRequest mirrors workflow.v1 ListRunsRequest: optional status
// filter, page size limit, and pagination cursor.
type ListRunsRequest struct {
	Status string `json:"status,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// ListRunsPage is one page of workflow.v1 ListRunsResponse summaries.
type ListRunsPage struct {
	Runs       []RunSummary
	NextCursor string
	AsOf       time.Time
}

// CollectorInstance is the host read-subset of one durable workflow.v1
// CollectorInstance row returned by ListCollectorInstances.
type CollectorInstance struct {
	InstanceID     string
	CollectorKind  string
	Mode           string
	Enabled        bool
	Bootstrap      bool
	ClaimsEnabled  bool
	DisplayName    string
	Configuration  string
	LastObservedAt time.Time
	DeactivatedAt  time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// RunStatusReader is the optional workflow.v1 read seam used by the worker
// to inspect run metadata (such as requested_scope_set for derived targets
// and sharded slot scopes) without widening the required ClaimPlane interface.
type RunStatusReader interface {
	GetRunStatus(ctx context.Context, runID string) (RunStatus, error)
}
